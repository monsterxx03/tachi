package main

// Managed-browser stream server (PoC).
//
// The browser runs as a headless Chrome driven by package browser. The desktop
// panel cannot embed a page (Wails uses the system webview), so it draws JPEG
// frames from Chrome's screencast on a canvas and forwards mouse/keyboard back.
// This file is the bridge:
//
//	frontend canvas  <-- binary JPEG frames --  loopback WS  <--  browser.Manager
//	frontend canvas  -- JSON input messages ->  loopback WS  -->  browser.Manager
//
// The WS server listens on 127.0.0.1 with a random port and requires a random
// per-launch token in the query string; the frontend gets the full URL from the
// AgentService.BrowserStreamURL binding. State changes (url/title/tabs) are
// pushed as JSON text frames and also emitted as the Wails event
// agent:browser_state so the panel can auto-open when the agent uses it.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/monsterxx03/tachi/browser"
)

const browserStateEventName = "agent:browser_state"

const (
	browserInputTimeout = 30 * time.Second
	browserWSReadLimit  = 1 << 20 // input messages are small JSON; refuse huge ones
	browserWriteTimeout = 10 * time.Second
)

type browserStreamServer struct {
	ln    net.Listener
	token string
	url   string
	srv   *http.Server

	mu    sync.Mutex
	conns map[*browserWSConn]struct{}
}

type browserWSConn struct {
	ws      *websocket.Conn
	stateCh chan browser.State // size 1, latest state wins
}

func (c *browserWSConn) pushState(st browser.State) {
	select {
	case c.stateCh <- st:
	default:
		select {
		case <-c.stateCh:
		default:
		}
		select {
		case c.stateCh <- st:
		default:
		}
	}
}

func randomToken() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func newBrowserStreamServer() (*browserStreamServer, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	token, err := randomToken()
	if err != nil {
		_ = ln.Close()
		return nil, err
	}
	s := &browserStreamServer{
		ln:    ln,
		token: token,
		url:   "ws://" + ln.Addr().String() + "/ws?token=" + token,
		conns: map[*browserWSConn]struct{}{},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/ws", s.handleWS)
	s.srv = &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = s.srv.Serve(ln) }()
	// Every state change (navigation, title, tabs) is pushed to connected panels. The
	// listener lives as long as the process, like the server itself.
	browser.Default().AddStateListener(func(st browser.State) {
		s.broadcastState(st)
	})
	return s, nil
}

// broadcastState pushes the state to every connected panel.
func (s *browserStreamServer) broadcastState(st browser.State) {
	s.mu.Lock()
	conns := make([]*browserWSConn, 0, len(s.conns))
	for c := range s.conns {
		conns = append(conns, c)
	}
	s.mu.Unlock()
	for _, c := range conns {
		c.pushState(st)
	}
}

func (s *browserStreamServer) register(c *browserWSConn) {
	s.mu.Lock()
	s.conns[c] = struct{}{}
	s.mu.Unlock()
}

func (s *browserStreamServer) unregister(c *browserWSConn) {
	s.mu.Lock()
	delete(s.conns, c)
	s.mu.Unlock()
}

func (s *browserStreamServer) handleWS(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("token") != s.token {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	ws.SetReadLimit(browserWSReadLimit)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	conn := &browserWSConn{ws: ws, stateCh: make(chan browser.State, 1)}
	s.register(conn)
	frames, unsub := browser.Default().SubscribeFrames()
	defer func() {
		unsub()
		s.unregister(conn)
		_ = ws.Close(websocket.StatusNormalClosure, "")
	}()

	// Single writer goroutine: binary frames and JSON text messages.
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case frame, ok := <-frames:
				if !ok {
					return
				}
				wctx, wcancel := context.WithTimeout(ctx, browserWriteTimeout)
				err := ws.Write(wctx, websocket.MessageBinary, frame)
				wcancel()
				if err != nil {
					cancel()
					return
				}
			case st := <-conn.stateCh:
				payload, err := json.Marshal(map[string]any{"type": "state", "state": st})
				if err != nil {
					continue
				}
				wctx, wcancel := context.WithTimeout(ctx, browserWriteTimeout)
				err = ws.Write(wctx, websocket.MessageText, payload)
				wcancel()
				if err != nil {
					cancel()
					return
				}
			}
		}
	}()

	conn.pushState(browser.Default().State())

	// Reader: panel input messages.
	for {
		typ, data, err := ws.Read(ctx)
		if err != nil {
			break
		}
		if typ != websocket.MessageText {
			continue
		}
		handleBrowserPanelInput(ctx, data)
	}
}

// browserInputMsg is one JSON message from the browser panel.
type browserInputMsg struct {
	Type   string  `json:"type"`   // resize | mouse | key | text | nav | back | forward | reload | tab
	Action string  `json:"action"` // mouse: move/down/up/wheel; tab: new/select/close
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
	DeltaX float64 `json:"deltaX"`
	DeltaY float64 `json:"deltaY"`
	Button string  `json:"button"`
	Key    string  `json:"key"`
	Text   string  `json:"text"`
	URL    string  `json:"url"`
	Width  int     `json:"width"`
	Height int     `json:"height"`
	DPR    float64 `json:"dpr"`
	ID     string  `json:"id"`
}

func handleBrowserPanelInput(parent context.Context, data []byte) {
	var msg browserInputMsg
	if json.Unmarshal(data, &msg) != nil {
		return
	}
	m := browser.Default()
	ctx, cancel := context.WithTimeout(parent, browserInputTimeout)
	defer cancel()
	switch msg.Type {
	case "resize":
		m.SetViewport(msg.Width, msg.Height, msg.DPR)
	case "mouse":
		button := msg.Button
		if button == "" {
			button = "left"
		}
		switch msg.Action {
		case "move":
			m.MouseMove(msg.X, msg.Y)
		case "down":
			m.MouseMove(msg.X, msg.Y)
			m.MouseDown(msg.X, msg.Y, button)
		case "up":
			m.MouseUp(msg.X, msg.Y, button)
		case "wheel":
			m.Wheel(msg.X, msg.Y, msg.DeltaX, msg.DeltaY)
		}
	case "key":
		m.KeyPress(msg.Key)
	case "text":
		m.InsertText(msg.Text)
	case "nav":
		_, _ = m.Open(ctx, msg.URL, false)
	case "back":
		_ = m.Back(ctx)
	case "forward":
		_ = m.Forward(ctx)
	case "reload":
		_ = m.Reload(ctx)
	case "tab":
		switch msg.Action {
		case "new":
			_, _ = m.NewTab(ctx)
		case "select":
			_ = m.SelectTab(ctx, msg.ID)
		case "close":
			_ = m.CloseTab(ctx, msg.ID)
		}
	}
}

// initBrowser registers the desktop as a state listener so any navigation or
// tab change is pushed to the window (which opens/updates the browser panel).
// Panels connected over the loopback WS are served by the listener registered
// in newBrowserStreamServer; broadcasting here too would send every state twice.
func (d *desktopApp) initBrowser() {
	browser.Default().AddStateListener(func(st browser.State) {
		d.emit(browserStateEventName, st)
	})
}

// browserStreamURL lazily starts the loopback stream server and returns its
// websocket URL (with this launch's token).
func (d *desktopApp) browserStreamURL() (string, error) {
	d.browserSrvMu.Lock()
	defer d.browserSrvMu.Unlock()
	if d.browserSrv == nil {
		srv, err := newBrowserStreamServer()
		if err != nil {
			return "", err
		}
		d.browserSrv = srv
	}
	return d.browserSrv.url, nil
}

// BrowserStreamURL is the Wails binding the browser panel calls to open its
// websocket to this desktop process.
func (s *AgentService) BrowserStreamURL() (string, error) {
	return s.desk.browserStreamURL()
}
