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
	"errors"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/monsterxx03/tachi/browser"
	"github.com/monsterxx03/tachi/pkg/logger"
)

const browserStateEventName = "agent:browser_state"

const (
	browserInputTimeout          = 30 * time.Second
	browserInspectHoverTimeout   = 2 * time.Second
	browserWSReadLimit           = 1 << 20 // input messages are small JSON; refuse huge ones
	browserWriteTimeout          = 10 * time.Second
	browserFrameMaxInFlight      = 2               // cap unacked frames in flight so slow webviews never fill TCP buffers
	browserFrameAckSafetyTimeout = 2 * time.Second // safety valve if a client misses an ack
	browserInputQueueSize        = 64
	browserSlowOpLogThreshold    = 500 * time.Millisecond
)

type browserStreamServer struct {
	mgr          *browser.Manager
	resolveScope func(string) string
	persistMode  func(browser.Mode)
	ln           net.Listener
	token        string
	url          string
	srv          *http.Server
	nextID       atomic.Int64

	mu    sync.Mutex
	conns map[*browserWSConn]struct{}
}

type browserWSConn struct {
	id      int64
	ws      *websocket.Conn
	stateCh chan browser.State // size 1, latest state wins
	hoverCh chan []byte        // size 1, latest inspect_hover preview wins (never crowds msgCh)
	msgCh   chan []byte        // discrete JSON control messages (status/loading/error/clipboard/pong/inspect_pick)
	ackCh   chan struct{}      // frame ack notifications from the panel

	scopeMu sync.RWMutex
	scope   string
}

func (c *browserWSConn) getScope() string {
	c.scopeMu.RLock()
	defer c.scopeMu.RUnlock()
	return c.scope
}

func (c *browserWSConn) setScope(s string) {
	c.scopeMu.Lock()
	c.scope = strings.TrimSpace(s)
	c.scopeMu.Unlock()
}

// sendLatest delivers v on a 1-buffered channel, dropping any older unread
// value so the consumer always sees the freshest snapshot.
func sendLatest[T any](ch chan T, v T) {
	select {
	case ch <- v:
	default:
		select {
		case <-ch:
		default:
		}
		select {
		case ch <- v:
		default:
		}
	}
}

func (c *browserWSConn) pushState(st browser.State) {
	sendLatest(c.stateCh, st)
}

func (c *browserWSConn) pushHover(v any) {
	data, err := json.Marshal(v)
	if err != nil {
		return
	}
	sendLatest(c.hoverCh, data)
}

func (c *browserWSConn) sendJSON(v any) {
	data, err := json.Marshal(v)
	if err != nil {
		return
	}
	select {
	case c.msgCh <- data:
	default:
	}
}

// sendJSONReliable delivers a discrete response (such as an inspect_pick result)
// without silent drop, cancelling only when ctx ends. Must not be called from
// the WS read loop if msgCh could stall; inspect_pick runs in its own goroutine.
func (c *browserWSConn) sendJSONReliable(ctx context.Context, v any) {
	data, err := json.Marshal(v)
	if err != nil {
		return
	}
	select {
	case c.msgCh <- data:
	case <-ctx.Done():
	}
}

func (c *browserWSConn) notifyAck() {
	select {
	case c.ackCh <- struct{}{}:
	default:
	}
}

func randomToken() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func newBrowserStreamServer(mgr *browser.Manager) (*browserStreamServer, error) {
	return newBrowserStreamServerWithResolver(mgr, nil)
}

func newBrowserStreamServerWithResolver(mgr *browser.Manager, resolveScope func(string) string) (*browserStreamServer, error) {
	if mgr == nil {
		mgr = browser.Default()
	}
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
		mgr:          mgr,
		resolveScope: resolveScope,
		ln:           ln,
		token:        token,
		url:          "ws://" + ln.Addr().String() + "/ws?token=" + token,
		conns:        map[*browserWSConn]struct{}{},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/ws", s.handleWS)
	s.srv = &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = s.srv.Serve(ln) }()
	// Every state change (navigation, title, tabs) is pushed to connected panels,
	// filtered to each panel's active conversation scope. The listener lives as
	// long as the process, like the server itself.
	mgr.AddStateListener(func(st browser.State) {
		s.broadcastState(st)
	})
	mgr.AddActionListener(func(cue browser.ActionCue) {
		s.broadcastActionCue(cue)
	})
	return s, nil
}

func (s *browserStreamServer) resolve(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if s.resolveScope != nil {
		if resolved := strings.TrimSpace(s.resolveScope(raw)); resolved != "" {
			return resolved
		}
	}
	return raw
}

// broadcastState pushes each connected panel's scoped view of the browser state.
func (s *browserStreamServer) broadcastState(_ browser.State) {
	s.mu.Lock()
	conns := make([]*browserWSConn, 0, len(s.conns))
	for c := range s.conns {
		conns = append(conns, c)
	}
	s.mu.Unlock()
	for _, c := range conns {
		c.pushState(s.mgr.StateForScope(c.getScope()))
	}
}

func (s *browserStreamServer) broadcastActionCue(cue browser.ActionCue) {
	s.mu.Lock()
	conns := make([]*browserWSConn, 0, len(s.conns))
	for c := range s.conns {
		conns = append(conns, c)
	}
	s.mu.Unlock()
	payload := map[string]any{"type": "cue", "cue": cue}
	for _, c := range conns {
		cs := c.getScope()
		if cs != "" && cue.Scope != "" && cs != cue.Scope {
			continue
		}
		c.sendJSON(payload)
	}
}

func (s *browserStreamServer) register(c *browserWSConn) int {
	s.mu.Lock()
	s.conns[c] = struct{}{}
	n := len(s.conns)
	s.mu.Unlock()
	return n
}

func (s *browserStreamServer) unregister(c *browserWSConn) int {
	s.mu.Lock()
	delete(s.conns, c)
	n := len(s.conns)
	s.mu.Unlock()
	return n
}

// latestSlot holds a single coalesced latest-value message plus a 1-buffered
// wakeup signal so high-frequency pointer streams never build a backlog.
type latestSlot[T any] struct {
	mu  sync.Mutex
	val *T
	ch  chan struct{}
}

func newLatestSlot[T any]() latestSlot[T] {
	return latestSlot[T]{ch: make(chan struct{}, 1)}
}

func (s *latestSlot[T]) set(v T) {
	s.mu.Lock()
	s.val = &v
	s.mu.Unlock()
	select {
	case s.ch <- struct{}{}:
	default:
	}
}

func (s *latestSlot[T]) merge(fn func(cur *T) T) {
	s.mu.Lock()
	next := fn(s.val)
	s.val = &next
	s.mu.Unlock()
	select {
	case s.ch <- struct{}{}:
	default:
	}
}

func (s *latestSlot[T]) pop() *T {
	s.mu.Lock()
	v := s.val
	s.val = nil
	s.mu.Unlock()
	return v
}

// browserInputQueue serializes pointer/keyboard/resize messages off the WS read
// loop so ws.Read never stalls waiting on browser.Manager's opMu. High-frequency
// mouse moves are coalesced (latest wins) so a brief pause never builds a backlog.
type browserInputQueue struct {
	mgr    *browser.Manager
	conn   *browserWSConn
	events chan browserInputMsg
	move   latestSlot[browserInputMsg]
	wheel  latestSlot[browserInputMsg]
	hover  latestSlot[browserInputMsg]
}

func newBrowserInputQueue(mgr *browser.Manager, conn *browserWSConn) *browserInputQueue {
	return &browserInputQueue{
		mgr:    mgr,
		conn:   conn,
		events: make(chan browserInputMsg, browserInputQueueSize),
		move:   newLatestSlot[browserInputMsg](),
		wheel:  newLatestSlot[browserInputMsg](),
		hover:  newLatestSlot[browserInputMsg](),
	}
}

func (q *browserInputQueue) enqueue(msg browserInputMsg) {
	switch {
	case msg.Type == "mouse" && msg.Action == "move":
		q.move.set(msg)
		return
	case msg.Type == "mouse" && msg.Action == "wheel":
		q.wheel.merge(func(cur *browserInputMsg) browserInputMsg {
			if cur == nil {
				return msg
			}
			merged := *cur
			merged.X = msg.X
			merged.Y = msg.Y
			merged.DeltaX += msg.DeltaX
			merged.DeltaY += msg.DeltaY
			return merged
		})
		return
	case msg.Type == "inspect_hover":
		q.hover.set(msg)
		return
	}
	select {
	case q.events <- msg:
	default:
		// Drop rather than stalling ws.Read if the queue is saturated.
	}
}

func (q *browserInputQueue) run(ctx context.Context) {
	for {
		if ctx.Err() != nil {
			return
		}
		// Drain discrete events (clicks, keys, resize) ahead of coalesced moves/wheels/hovers.
		select {
		case <-ctx.Done():
			return
		case msg := <-q.events:
			q.apply(ctx, msg)
			continue
		default:
		}
		select {
		case <-ctx.Done():
			return
		case msg := <-q.events:
			q.apply(ctx, msg)
		case <-q.wheel.ch:
			if w := q.wheel.pop(); w != nil {
				q.mgr.WheelContext(ctx, w.X, w.Y, w.DeltaX, w.DeltaY)
			}
		case <-q.move.ch:
			if m := q.move.pop(); m != nil {
				q.mgr.MouseMoveButtonsContext(ctx, m.X, m.Y, m.Buttons)
			}
		case <-q.hover.ch:
			if h := q.hover.pop(); h != nil {
				hctx, hcancel := context.WithTimeout(browser.WithScope(ctx, q.conn.getScope()), browserInspectHoverTimeout)
				preview, _ := q.mgr.HoverElement(hctx, h.X, h.Y)
				hcancel()
				if ctx.Err() == nil {
					q.conn.pushHover(map[string]any{"type": "inspect_hover", "preview": preview})
				}
			}
		}
	}
}

func (q *browserInputQueue) apply(ctx context.Context, msg browserInputMsg) {
	m := q.mgr
	switch msg.Type {
	case "scope":
		m.SetViewScope(msg.Scope)
		q.conn.pushState(m.StateForScope(q.conn.getScope()))
	case "resize":
		m.SetViewport(msg.Width, msg.Height, msg.DPR)
	case "mouse":
		button := msg.Button
		if button == "" {
			button = "left"
		}
		count := msg.ClickCount
		if count <= 0 {
			count = 1
		}
		switch msg.Action {
		case "down":
			q.move.pop()
			m.MouseMoveButtonsContext(ctx, msg.X, msg.Y, 0)
			// A left press on a native <select> is reported instead of dispatched: its popup is
			// browser UI (invisible headless, window-raising in the user's own Chrome), so the
			// panel draws its own dropdown and answers with select_choose.
			if info := m.PanelMouseDown(ctx, msg.X, msg.Y, button, count, msg.Buttons); info != nil {
				q.conn.sendJSON(map[string]any{"type": "select_open", "x": msg.X, "y": msg.Y, "options": info.Options})
			}
		case "up":
			if mv := q.move.pop(); mv != nil {
				m.MouseMoveButtonsContext(ctx, mv.X, mv.Y, mv.Buttons)
			}
			m.MouseUpAtContext(ctx, msg.X, msg.Y, button, count, msg.Buttons)
		case "wheel":
			m.WheelContext(ctx, msg.X, msg.Y, msg.DeltaX, msg.DeltaY)
		}
	case "select_choose":
		if err := m.ChooseSelectOption(ctx, msg.X, msg.Y, msg.Index); err != nil {
			q.conn.sendJSON(map[string]any{"type": "error", "message": err.Error()})
		}
	case "key":
		if len(msg.Modifiers) > 0 {
			m.KeyPressMods(msg.Key, msg.Modifiers)
		} else {
			m.KeyPress(msg.Key)
		}
	case "text":
		m.InsertText(msg.Text)
	case "copy", "cut":
		if text, err := m.CopySelection(msg.Type == "cut"); err == nil && text != "" {
			q.conn.sendJSON(map[string]any{"type": "clipboard", "text": text})
		}
	}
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

	log := logger.New("desktop")
	connID := s.nextID.Add(1)
	startedAt := time.Now()
	initScope := s.resolve(r.URL.Query().Get("scope"))
	conn := &browserWSConn{
		id:      connID,
		ws:      ws,
		stateCh: make(chan browser.State, 1),
		hoverCh: make(chan []byte, 1),
		msgCh:   make(chan []byte, 32),
		ackCh:   make(chan struct{}, 8),
		scope:   initScope,
	}
	activeConns := s.register(conn)
	log.Info(ctx, "browser ws: connected", "conn_id", connID, "conns", activeConns)

	frames, unsub := s.mgr.SubscribeFramesOnly()
	var readErr error
	defer func() {
		cancel()
		unsub()
		rem := s.unregister(conn)
		_ = ws.Close(websocket.StatusNormalClosure, "")
		log.Info(context.Background(), "browser ws: disconnected",
			"conn_id", connID,
			"conns", rem,
			"duration", time.Since(startedAt).Round(time.Millisecond).String(),
			"err", readErr)
	}()

	// Single writer goroutine: control messages (state/pong/error/loading) always
	// take strict priority over binary JPEG frames, and frames use credit-based
	// flow control so a throttled/backgrounded webview never fills TCP buffers and
	// triggers a write timeout that kills the connection.
	go func() {
		writeMsg := func(typ websocket.MessageType, payload []byte) bool {
			wctx, wcancel := context.WithTimeout(ctx, browserWriteTimeout)
			err := ws.Write(wctx, typ, payload)
			wcancel()
			if err != nil {
				if ctx.Err() == nil {
					log.Warn(context.Background(), "browser ws: write failed", "conn_id", connID, "err", err)
				}
				cancel()
				return false
			}
			return true
		}
		writeState := func(st browser.State) bool {
			payload, err := json.Marshal(map[string]any{"type": "state", "state": st})
			if err != nil {
				return true
			}
			return writeMsg(websocket.MessageText, payload)
		}
		drainControl := func() bool {
			for {
				select {
				case <-ctx.Done():
					return false
				case st := <-conn.stateCh:
					if !writeState(st) {
						return false
					}
				case payload := <-conn.msgCh:
					if !writeMsg(websocket.MessageText, payload) {
						return false
					}
				case payload := <-conn.hoverCh:
					if !writeMsg(websocket.MessageText, payload) {
						return false
					}
				default:
					return true
				}
			}
		}

		var pendingFrame []byte
		inFlight := 0
		safetyTimer := time.NewTimer(browserFrameAckSafetyTimeout)
		safetyTimer.Stop()
		defer safetyTimer.Stop()
		safetyArmed := false
		resetSafety := func() {
			if !safetyTimer.Stop() && safetyArmed {
				select {
				case <-safetyTimer.C:
				default:
				}
			}
			safetyTimer.Reset(browserFrameAckSafetyTimeout)
			safetyArmed = true
		}
		stopSafety := func() {
			if !safetyTimer.Stop() && safetyArmed {
				select {
				case <-safetyTimer.C:
				default:
				}
			}
			safetyArmed = false
		}

		for {
			if !drainControl() {
				return
			}
			if pendingFrame != nil && inFlight < browserFrameMaxInFlight {
				frame := pendingFrame
				pendingFrame = nil
				if !writeMsg(websocket.MessageBinary, frame) {
					return
				}
				inFlight++
				resetSafety()
				continue
			}
			var safetyC <-chan time.Time
			if safetyArmed {
				safetyC = safetyTimer.C
			}
			select {
			case <-ctx.Done():
				return
			case st := <-conn.stateCh:
				if !writeState(st) {
					return
				}
			case payload := <-conn.msgCh:
				if !writeMsg(websocket.MessageText, payload) {
					return
				}
			case payload := <-conn.hoverCh:
				if !writeMsg(websocket.MessageText, payload) {
					return
				}
			case <-conn.ackCh:
				if inFlight > 0 {
					inFlight--
				}
				if inFlight == 0 {
					stopSafety()
				}
			case <-safetyC:
				safetyArmed = false
				if inFlight > 0 {
					inFlight--
				}
				if inFlight > 0 {
					resetSafety()
				}
			case frame, ok := <-frames:
				if !ok {
					return
				}
				pendingFrame = frame
			}
		}
	}()

	inputQ := newBrowserInputQueue(s.mgr, conn)
	go inputQ.run(ctx)

	var startMu sync.Mutex
	var startCancel context.CancelFunc
	startBrowser := func() {
		startMu.Lock()
		if startCancel != nil {
			startCancel()
		}
		sctx, scancel := context.WithCancel(ctx)
		startCancel = scancel
		startMu.Unlock()

		conn.sendJSON(map[string]any{"type": "status", "starting": true})
		go func() {
			defer scancel()
			if sc := conn.getScope(); sc != "" {
				s.mgr.SetViewScope(sc)
			}
			err := s.mgr.EnsureStartedContext(sctx)
			if ctx.Err() != nil || sctx.Err() != nil {
				return
			}
			conn.sendJSON(map[string]any{"type": "status", "starting": false})
			if err != nil {
				log.Warn(ctx, "browser ws: start chrome failed", "conn_id", connID, "mode", s.mgr.Mode(), "err", err)
				payload := map[string]any{"type": "error", "message": err.Error()}
				if errors.Is(err, browser.ErrAttachNotReady) {
					payload["code"] = "attach_not_ready"
				}
				conn.sendJSON(payload)
			}
		}()
	}

	initial := s.mgr.StateForScope(initScope)
	conn.pushState(initial)
	startBrowser()

	var navMu sync.Mutex
	var navCancel context.CancelFunc
	runNav := func(op string, fn func(context.Context) error) {
		navMu.Lock()
		if navCancel != nil {
			navCancel()
		}
		nctx, ncancel := context.WithTimeout(ctx, browserInputTimeout)
		navCancel = ncancel
		navMu.Unlock()

		go func() {
			defer ncancel()
			t0 := time.Now()
			conn.sendJSON(map[string]any{"type": "loading", "loading": true})
			err := fn(nctx)
			if ctx.Err() != nil {
				return
			}
			conn.sendJSON(map[string]any{"type": "loading", "loading": false})
			dur := time.Since(t0)
			if err != nil && nctx.Err() == nil && !strings.Contains(err.Error(), "no more history") {
				log.Warn(ctx, "browser ws: nav failed", "conn_id", connID, "op", op, "duration", dur.Round(time.Millisecond).String(), "err", err)
				conn.sendJSON(map[string]any{"type": "error", "message": err.Error()})
			} else if dur >= browserSlowOpLogThreshold {
				log.Info(ctx, "browser ws: slow nav", "conn_id", connID, "op", op, "duration", dur.Round(time.Millisecond).String())
			}
		}()
	}

	panel := &browserPanelSession{
		ctx:          ctx,
		mgr:          s.mgr,
		resolveScope: s.resolve,
		persistMode:  s.persistMode,
		conn:         conn,
		inputQ:       inputQ,
		startBrowser: startBrowser,
		runNav:       runNav,
		log:          log,
	}

	// Reader: dispatches every message without blocking on browser.Manager's opMu
	// so heartbeats, frame acks, tab switches and closes always land immediately.
	for {
		typ, data, err := ws.Read(ctx)
		if err != nil {
			readErr = err
			break
		}
		if typ != websocket.MessageText {
			continue
		}
		panel.handleInput(data)
	}
}

// browserInputMsg is one JSON message from the browser panel.
type browserInputMsg struct {
	Type       string   `json:"type"`   // ping | ack | scope | mode | mute | takeover | reconnect | refresh_stream | external_tabs | resize | mouse | key | text | copy | cut | inspect_hover | inspect_pick | inspect_marquee | select_choose | nav | back | forward | reload | tab | handoff | dialog | download
	Action     string   `json:"action"` // mouse: move/down/up/wheel; tab: new/select/close/claim; handoff: done/cancel; dialog: accept/dismiss; download: dismiss
	Scope      string   `json:"scope"`
	Mode       string   `json:"mode"`
	Muted      bool     `json:"muted"`
	Active     bool     `json:"active"`
	X          float64  `json:"x"`
	Y          float64  `json:"y"`
	DeltaX     float64  `json:"deltaX"`
	DeltaY     float64  `json:"deltaY"`
	Button     string   `json:"button"`
	Buttons    int      `json:"buttons"`
	ClickCount int      `json:"clickCount"`
	Key        string   `json:"key"`
	Modifiers  []string `json:"modifiers"`
	Text       string   `json:"text"`
	URL        string   `json:"url"`
	Width      int      `json:"width"`
	Height     int      `json:"height"`
	DPR        float64  `json:"dpr"`
	ID         string   `json:"id"`
	Index      int      `json:"index"` // select_choose: the option the panel's dropdown picked
}

type browserPanelSession struct {
	ctx          context.Context
	mgr          *browser.Manager
	resolveScope func(string) string
	persistMode  func(browser.Mode)
	conn         *browserWSConn
	inputQ       *browserInputQueue
	startBrowser func()
	runNav       func(string, func(context.Context) error)
	log          *logger.Logger
}

func (p *browserPanelSession) handleInput(data []byte) {
	parent, m, conn := p.ctx, p.mgr, p.conn
	var msg browserInputMsg
	if json.Unmarshal(data, &msg) != nil {
		return
	}
	switch msg.Type {
	case "ping":
		conn.sendJSON(map[string]any{"type": "pong"})
	case "ack":
		conn.notifyAck()
	case "scope":
		resolved := strings.TrimSpace(msg.Scope)
		if p.resolveScope != nil {
			resolved = p.resolveScope(resolved)
		}
		conn.setScope(resolved)
		conn.pushState(m.StateForScope(resolved))
		msg.Scope = resolved
		p.inputQ.enqueue(msg)
	case "mode":
		mode := browser.ParseMode(msg.Mode)
		go func() {
			m.SetMode(mode)
			if p.persistMode != nil {
				p.persistMode(mode)
			}
			if parent.Err() != nil {
				return
			}
			p.startBrowser()
		}()
	case "reconnect":
		p.startBrowser()
	case "refresh_stream":
		go m.RefreshScreencast()
	case "mute":
		muted := msg.Muted
		go func() {
			mctx, mcancel := context.WithTimeout(parent, browserInputTimeout)
			defer mcancel()
			m.SetMuted(mctx, muted)
		}()
	case "external_tabs":
		go func() {
			tctx, tcancel := context.WithTimeout(parent, browserInputTimeout)
			defer tcancel()
			tabs, err := m.ListExternalTabs(tctx)
			if parent.Err() != nil {
				return
			}
			if err != nil {
				conn.sendJSON(map[string]any{"type": "error", "message": err.Error()})
				return
			}
			if tabs == nil {
				tabs = []browser.Tab{}
			}
			conn.sendJSON(map[string]any{"type": "external_tabs", "tabs": tabs})
		}()
	case "handoff":
		m.ResolveHandoffForScope(conn.getScope(), msg.Action == "done")
	case "takeover":
		m.SetTakeoverForScope(conn.getScope(), msg.Active)
	case "dialog":
		accept, text, scope := msg.Action == "accept", msg.Text, conn.getScope()
		go func() {
			dctx, dcancel := context.WithTimeout(browser.WithScope(parent, scope), browserInputTimeout)
			defer dcancel()
			if err := m.HandleDialog(dctx, accept, text); err != nil && parent.Err() == nil {
				p.log.Warn(parent, "browser ws: dialog action failed", "conn_id", conn.id, "accept", accept, "err", err)
				conn.sendJSON(map[string]any{"type": "error", "message": err.Error()})
			}
		}()
	case "download":
		if msg.Action == "dismiss" {
			m.DismissDownload(msg.ID)
		}
	case "resize", "mouse", "key", "text", "copy", "cut", "inspect_hover":
		p.inputQ.enqueue(msg)
	case "inspect_pick":
		x, y, scope := msg.X, msg.Y, conn.getScope()
		go func() {
			pctx, pcancel := context.WithTimeout(browser.WithScope(parent, scope), browserInputTimeout)
			defer pcancel()
			el, err := m.PickElement(pctx, x, y)
			if parent.Err() != nil {
				return
			}
			if err != nil {
				p.log.Warn(parent, "browser ws: inspect pick failed", "conn_id", conn.id, "err", err)
				conn.sendJSONReliable(parent, map[string]any{"type": "error", "message": err.Error()})
				return
			}
			conn.sendJSONReliable(parent, map[string]any{"type": "inspect_pick", "element": el})
		}()
	case "inspect_marquee":
		// A drag rectangle in CSS viewport pixels: the same single-pick path, applied to
		// every enclosed element the page's hit-testing yields (browser/inspect.go).
		rect := browser.ElementRect{X: msg.X, Y: msg.Y, Width: float64(msg.Width), Height: float64(msg.Height)}
		scope := conn.getScope()
		go func() {
			pctx, pcancel := context.WithTimeout(browser.WithScope(parent, scope), browserInputTimeout)
			defer pcancel()
			els, err := m.PickElementsInRect(pctx, rect)
			if parent.Err() != nil {
				return
			}
			if err != nil {
				p.log.Warn(parent, "browser ws: inspect marquee failed", "conn_id", conn.id, "err", err)
				conn.sendJSONReliable(parent, map[string]any{"type": "error", "message": err.Error()})
				return
			}
			conn.sendJSONReliable(parent, map[string]any{"type": "inspect_marquee", "elements": els})
		}()
	case "nav":
		url, scope := msg.URL, conn.getScope()
		p.runNav("nav", func(ctx context.Context) error {
			_, err := m.Open(browser.WithScope(ctx, scope), url, false)
			return err
		})
	case "back":
		scope := conn.getScope()
		p.runNav("back", func(ctx context.Context) error {
			return m.Back(browser.WithScope(ctx, scope))
		})
	case "forward":
		scope := conn.getScope()
		p.runNav("forward", func(ctx context.Context) error {
			return m.Forward(browser.WithScope(ctx, scope))
		})
	case "reload":
		scope := conn.getScope()
		p.runNav("reload", func(ctx context.Context) error {
			return m.Reload(browser.WithScope(ctx, scope))
		})
	case "tab":
		action, id, scope := msg.Action, msg.ID, conn.getScope()
		go func() {
			t0 := time.Now()
			tctx, tcancel := context.WithTimeout(browser.WithScope(parent, scope), browserInputTimeout)
			defer tcancel()
			var err error
			switch action {
			case "new":
				_, err = m.NewTab(tctx)
			case "select":
				err = m.SelectTab(tctx, id)
			case "close":
				err = m.CloseTab(tctx, id)
			case "claim":
				_, err = m.ClaimTab(tctx, id)
			}
			dur := time.Since(t0)
			if err != nil && parent.Err() == nil {
				p.log.Warn(parent, "browser ws: tab action failed", "conn_id", conn.id, "action", action, "tab_id", id, "duration", dur.Round(time.Millisecond).String(), "err", err)
				conn.sendJSON(map[string]any{"type": "error", "message": err.Error()})
			} else if dur >= browserSlowOpLogThreshold {
				p.log.Info(parent, "browser ws: slow tab action", "conn_id", conn.id, "action", action, "tab_id", id, "duration", dur.Round(time.Millisecond).String())
			}
		}()
	}
}

func (s *browserStreamServer) close() {
	if s == nil {
		return
	}
	if s.srv != nil {
		_ = s.srv.Close()
	}
	if s.ln != nil {
		_ = s.ln.Close()
	}
}

func (d *desktopApp) closeBrowserServer() {
	d.browserSrvMu.Lock()
	srv := d.browserSrv
	d.browserSrv = nil
	d.browserSrvMu.Unlock()
	srv.close()
}

type desktopBrowserWait struct {
	Scope        string `json:"scope"`
	SessionID    string `json:"sessionId,omitempty"`
	SessionTitle string `json:"sessionTitle,omitempty"`
	Kind         string `json:"kind"`
	Prompt       string `json:"prompt"`
}

type desktopBrowserState struct {
	browser.State
	WaitingSessions []desktopBrowserWait `json:"waitingSessions,omitempty"`
}

// resolveBrowserScope maps a desktop session ID to its logical conversation ID
// (which survives local compaction) so tabs follow the conversation across
// compactions and match what agent browser tools pass via LogicalConversation.
func (d *desktopApp) resolveBrowserScope(sessionID string) string {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return ""
	}
	if sess := d.sessionRecord(sessionID); sess != nil {
		if id := sess.LogicalConversationID(); id != "" {
			return id
		}
	}
	return sessionID
}

// initBrowser applies the configured browser mode and registers the desktop as
// a state listener so any navigation or tab change is pushed to the window
// (which opens/updates the browser panel). Panels connected over the loopback
// WS are served by the listener registered in newBrowserStreamServer;
// broadcasting here too would send every state twice.
func (d *desktopApp) initBrowser() {
	if cfg := d.config(); cfg != nil {
		browser.Default().SetMode(browser.ParseMode(cfg.Browser.Mode))
	}
	browser.Default().AddStateListener(func(st browser.State) {
		payload := desktopBrowserState{State: st}
		if len(st.Waiting) > 0 {
			leaves := d.leafSessionsByLogical()
			for _, w := range st.Waiting {
				item := desktopBrowserWait{
					Scope:  w.Scope,
					Kind:   w.Kind,
					Prompt: w.Prompt,
				}
				if sess := leaves[w.Scope]; sess != nil {
					item.SessionID = sess.ID
					item.SessionTitle = strings.TrimSpace(sess.Title)
				} else if w.Scope != "" {
					item.SessionID = w.Scope
				}
				payload.WaitingSessions = append(payload.WaitingSessions, item)
			}
		}
		d.emit(browserStateEventName, payload)
	})
}

// browserStreamURL lazily starts the loopback stream server and returns its
// websocket URL (with this launch's token).
func (d *desktopApp) browserStreamURL() (string, error) {
	d.browserSrvMu.Lock()
	defer d.browserSrvMu.Unlock()
	if d.browserSrv == nil {
		srv, err := newBrowserStreamServerWithResolver(browser.Default(), d.resolveBrowserScope)
		if err != nil {
			return "", err
		}
		srv.persistMode = func(mode browser.Mode) {
			(&AgentService{desk: d}).SaveSettings(map[string]any{"browser.mode": string(mode)}, nil, nil)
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
