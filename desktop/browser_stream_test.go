package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/monsterxx03/tachi/browser"
)

func TestBrowserStreamServerAuthAndErrorFeedback(t *testing.T) {
	mgr := browser.New(t.TempDir())
	// Point to a non-existent binary so the test stays fast, offline, and never
	// touches the user's real Chrome profile while also exercising startup error reporting.
	mgr.SetChromePath("/nonexistent-tachi-chrome-binary")
	defer mgr.Close()

	srv, err := newBrowserStreamServer(mgr)
	if err != nil {
		t.Fatalf("newBrowserStreamServer: %v", err)
	}
	defer srv.close()

	// Missing/wrong token must be rejected with 403.
	badURL := strings.Replace(srv.url, "ws://", "http://", 1)
	badURL = strings.Split(badURL, "?")[0] + "?token=wrong"
	resp, err := http.Get(badURL)
	if err != nil {
		t.Fatalf("http.Get: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", resp.StatusCode)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	ws, _, err := websocket.Dial(ctx, srv.url, nil)
	if err != nil {
		t.Fatalf("websocket.Dial: %v", err)
	}
	defer ws.Close(websocket.StatusNormalClosure, "")

	// Sending a disallowed scheme must return a JSON error message instead of
	// being swallowed silently, and ping must be answered with pong immediately.
	if err := ws.Write(ctx, websocket.MessageText, []byte(`{"type":"ping"}`)); err != nil {
		t.Fatalf("ws.Write ping: %v", err)
	}
	if err := ws.Write(ctx, websocket.MessageText, []byte(`{"type":"nav","url":"file:///etc/passwd"}`)); err != nil {
		t.Fatalf("ws.Write: %v", err)
	}
	gotState := false
	gotStartErr := false
	gotNavErr := false
	gotPong := false
	for !gotState || !gotStartErr || !gotNavErr || !gotPong {
		typ, data, err := ws.Read(ctx)
		if err != nil {
			t.Fatalf("ws.Read (gotState=%v gotStartErr=%v gotNavErr=%v gotPong=%v): %v", gotState, gotStartErr, gotNavErr, gotPong, err)
		}
		if typ != websocket.MessageText {
			continue
		}
		var msg struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		}
		if json.Unmarshal(data, &msg) != nil {
			continue
		}
		switch msg.Type {
		case "state":
			gotState = true
		case "pong":
			gotPong = true
		case "error":
			if strings.Contains(msg.Message, "unsupported url scheme") {
				gotNavErr = true
			}
			if strings.Contains(msg.Message, "start chrome") {
				gotStartErr = true
			}
		}
	}
}

func TestBrowserStreamServerScopeSwitching(t *testing.T) {
	mgr := browser.New(t.TempDir())
	mgr.SetChromePath("/nonexistent-tachi-chrome-binary")
	defer mgr.Close()

	// Simulate compaction: session "leaf-a" resolves to logical conversation "conv-a".
	resolve := func(id string) string {
		if id == "leaf-a" {
			return "conv-a"
		}
		return id
	}
	srv, err := newBrowserStreamServerWithResolver(mgr, resolve)
	if err != nil {
		t.Fatalf("newBrowserStreamServerWithResolver: %v", err)
	}
	defer srv.close()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	ws, _, err := websocket.Dial(ctx, srv.url+"&scope=leaf-a", nil)
	if err != nil {
		t.Fatalf("websocket.Dial: %v", err)
	}
	defer ws.Close(websocket.StatusNormalClosure, "")

	readScope := func(want string) {
		t.Helper()
		for {
			typ, data, err := ws.Read(ctx)
			if err != nil {
				t.Fatalf("ws.Read waiting for scope %q: %v", want, err)
			}
			if typ != websocket.MessageText {
				continue
			}
			var msg struct {
				Type  string        `json:"type"`
				State browser.State `json:"state"`
			}
			if json.Unmarshal(data, &msg) == nil && msg.Type == "state" && msg.State.Scope == want {
				return
			}
		}
	}

	readScope("conv-a")

	if err := ws.Write(ctx, websocket.MessageText, []byte(`{"type":"scope","scope":"conv-b"}`)); err != nil {
		t.Fatalf("ws.Write scope: %v", err)
	}
	readScope("conv-b")
}

func TestBrowserStreamServerModeSwitchToAttach(t *testing.T) {
	mgr := browser.New(t.TempDir())
	mgr.SetChromePath("/nonexistent-tachi-chrome-binary")
	// Point attach URL at an unreachable port so attach fails immediately with
	// ErrAttachNotReady and never touches the host machine's real Chrome.
	mgr.SetAttachURL("ws://127.0.0.1:1/devtools/browser/nonexistent")
	defer mgr.Close()

	var persisted []browser.Mode
	srv, err := newBrowserStreamServer(mgr)
	if err != nil {
		t.Fatalf("newBrowserStreamServer: %v", err)
	}
	srv.persistMode = func(m browser.Mode) { persisted = append(persisted, m) }
	defer srv.close()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	ws, _, err := websocket.Dial(ctx, srv.url+"&scope=conv-a", nil)
	if err != nil {
		t.Fatalf("websocket.Dial: %v", err)
	}
	defer ws.Close(websocket.StatusNormalClosure, "")

	if err := ws.Write(ctx, websocket.MessageText, []byte(`{"type":"mode","mode":"attach"}`)); err != nil {
		t.Fatalf("ws.Write mode: %v", err)
	}

	gotAttachState := false
	gotAttachNotReady := false
	for !gotAttachState || !gotAttachNotReady {
		typ, data, err := ws.Read(ctx)
		if err != nil {
			t.Fatalf("ws.Read (state=%v code=%v): %v", gotAttachState, gotAttachNotReady, err)
		}
		if typ != websocket.MessageText {
			continue
		}
		var msg struct {
			Type  string        `json:"type"`
			Code  string        `json:"code"`
			State browser.State `json:"state"`
		}
		if json.Unmarshal(data, &msg) != nil {
			continue
		}
		if msg.Type == "state" && msg.State.Mode == browser.ModeAttach {
			gotAttachState = true
		}
		if msg.Type == "error" && msg.Code == "attach_not_ready" {
			gotAttachNotReady = true
		}
	}
	if len(persisted) != 1 || persisted[0] != browser.ModeAttach {
		t.Errorf("persisted modes = %v, want [attach]", persisted)
	}
}

func TestBrowserStreamServerTakeoverToggle(t *testing.T) {
	mgr := browser.New(t.TempDir())
	mgr.SetChromePath("/nonexistent-tachi-chrome-binary")
	defer mgr.Close()

	srv, err := newBrowserStreamServer(mgr)
	if err != nil {
		t.Fatalf("newBrowserStreamServer: %v", err)
	}
	defer srv.close()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	ws, _, err := websocket.Dial(ctx, srv.url+"&scope=conv-a", nil)
	if err != nil {
		t.Fatalf("websocket.Dial: %v", err)
	}
	defer ws.Close(websocket.StatusNormalClosure, "")

	waitTakeover := func(want bool) {
		t.Helper()
		for {
			typ, data, err := ws.Read(ctx)
			if err != nil {
				t.Fatalf("ws.Read waiting for userTakeover=%v: %v", want, err)
			}
			if typ != websocket.MessageText {
				continue
			}
			var msg struct {
				Type  string        `json:"type"`
				State browser.State `json:"state"`
			}
			if json.Unmarshal(data, &msg) == nil && msg.Type == "state" && msg.State.UserTakeover == want {
				return
			}
		}
	}

	if err := ws.Write(ctx, websocket.MessageText, []byte(`{"type":"takeover","active":true}`)); err != nil {
		t.Fatalf("ws.Write takeover on: %v", err)
	}
	waitTakeover(true)

	if err := ws.Write(ctx, websocket.MessageText, []byte(`{"type":"takeover","active":false}`)); err != nil {
		t.Fatalf("ws.Write takeover off: %v", err)
	}
	waitTakeover(false)
}

func TestBrowserStreamServerInspectHoverAndPickWhenStopped(t *testing.T) {
	mgr := browser.New(t.TempDir())
	mgr.SetChromePath("/nonexistent-tachi-chrome-binary")
	defer mgr.Close()

	srv, err := newBrowserStreamServer(mgr)
	if err != nil {
		t.Fatalf("newBrowserStreamServer: %v", err)
	}
	defer srv.close()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	ws, _, err := websocket.Dial(ctx, srv.url+"&scope=conv-a", nil)
	if err != nil {
		t.Fatalf("websocket.Dial: %v", err)
	}
	defer ws.Close(websocket.StatusNormalClosure, "")

	if err := ws.Write(ctx, websocket.MessageText, []byte(`{"type":"inspect_hover","x":50,"y":50}`)); err != nil {
		t.Fatalf("ws.Write inspect_hover: %v", err)
	}
	if err := ws.Write(ctx, websocket.MessageText, []byte(`{"type":"inspect_pick","x":50,"y":50}`)); err != nil {
		t.Fatalf("ws.Write inspect_pick: %v", err)
	}

	gotHover := false
	gotPickErr := false
	for !gotHover || !gotPickErr {
		typ, data, err := ws.Read(ctx)
		if err != nil {
			t.Fatalf("ws.Read (hover=%v pickErr=%v): %v", gotHover, gotPickErr, err)
		}
		if typ != websocket.MessageText {
			continue
		}
		var msg struct {
			Type    string                  `json:"type"`
			Preview *browser.ElementPreview `json:"preview"`
			Message string                  `json:"message"`
		}
		if json.Unmarshal(data, &msg) != nil {
			continue
		}
		if msg.Type == "inspect_hover" && msg.Preview == nil {
			gotHover = true
		}
		if msg.Type == "error" && strings.Contains(msg.Message, "browser is not running") {
			gotPickErr = true
		}
	}
}

func TestBrowserInputQueueCoalescesWheel(t *testing.T) {
	q := newBrowserInputQueue(nil, nil)
	q.enqueue(browserInputMsg{Type: "mouse", Action: "wheel", X: 10, Y: 20, DeltaX: 5, DeltaY: 40})
	q.enqueue(browserInputMsg{Type: "mouse", Action: "wheel", X: 12, Y: 24, DeltaX: -2, DeltaY: 60})
	q.enqueue(browserInputMsg{Type: "mouse", Action: "wheel", X: 15, Y: 30, DeltaX: 0, DeltaY: 25})

	if len(q.events) != 0 {
		t.Fatalf("wheel events leaked into discrete queue: len=%d", len(q.events))
	}
	w := q.wheel.pop()
	if w == nil {
		t.Fatal("wheel.pop returned nil")
	}
	if w.X != 15 || w.Y != 30 || w.DeltaX != 3 || w.DeltaY != 125 {
		t.Fatalf("coalesced wheel = %+v, want x=15 y=30 dx=3 dy=125", *w)
	}
}

func TestBrowserWSConnHoverDoesNotCrowdReliablePick(t *testing.T) {
	conn := &browserWSConn{
		stateCh: make(chan browser.State, 1),
		hoverCh: make(chan []byte, 1),
		msgCh:   make(chan []byte, 1),
		ackCh:   make(chan struct{}, 1),
	}
	// Flooding hover previews must overwrite hoverCh (latest wins) and never touch msgCh.
	for i := 0; i < 10; i++ {
		conn.pushHover(map[string]any{"type": "inspect_hover", "seq": i})
	}
	if len(conn.msgCh) != 0 {
		t.Fatalf("hover previews leaked into msgCh: len=%d", len(conn.msgCh))
	}
	rawHover := <-conn.hoverCh
	if !strings.Contains(string(rawHover), `"seq":9`) {
		t.Fatalf("expected latest hover seq=9, got %s", rawHover)
	}

	// sendJSONReliable blocks until space opens instead of silently dropping.
	conn.msgCh <- []byte(`{"type":"status"}`)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() {
		conn.sendJSONReliable(ctx, map[string]any{"type": "inspect_pick", "ok": true})
		close(done)
	}()
	// Drain the blocking slot so sendJSONReliable completes.
	<-conn.msgCh
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("sendJSONReliable did not unblock after msgCh drained")
	}
	rawPick := <-conn.msgCh
	if !strings.Contains(string(rawPick), `"type":"inspect_pick"`) {
		t.Fatalf("unexpected msgCh payload: %s", rawPick)
	}
}
