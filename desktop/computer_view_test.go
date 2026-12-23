package main

import (
	"bytes"
	"context"
	"encoding/json"
	"image/jpeg"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/monsterxx03/tachi/computer"
)

func TestComputerViewHostRejectsWrongToken(t *testing.T) {
	h, err := newComputerViewHost()
	if err != nil {
		t.Fatalf("newComputerViewHost: %v", err)
	}
	defer h.close()

	httpURL := strings.Replace(h.url, "ws://", "http://", 1)
	httpURL = strings.Split(httpURL, "?")[0] + "?token=wrong"
	resp, err := http.Get(httpURL)
	if err != nil {
		t.Fatalf("http.Get: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", resp.StatusCode)
	}
}

func TestComputerViewHostStreamsFrames(t *testing.T) {
	if !computer.VirtualDisplayAvailable() || !computer.DisplayCaptureAvailable() {
		t.Skip("virtual desktop view is not available on this machine")
	}
	if !computer.Status().ScreenCapture {
		t.Skip("screen recording is not granted on this machine")
	}
	h, err := newComputerViewHost()
	if err != nil {
		t.Fatalf("newComputerViewHost: %v", err)
	}
	defer h.close()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	ws := dialComputerView(t, ctx, h.url)

	data := waitBinaryFrame(t, ws, time.Now().Add(8*time.Second), 0, 0)
	if len(data) < 2 || data[0] != 0xFF || data[1] != 0xD8 {
		t.Fatalf("first binary message is not a JPEG frame (len=%d)", len(data))
	}
	if cfg, err := jpeg.DecodeConfig(bytes.NewReader(data)); err != nil || cfg.Width != computerViewProfiles[computerViewProfileStandard].Width {
		t.Fatalf("default frame: %+v err=%v, want %d wide", cfg, err, computerViewProfiles[computerViewProfileStandard].Width)
	}

	// The host holds a virtual display + capture while this viewer is connected.
	h.mu.Lock()
	held := h.vd != nil && h.capture != nil
	h.mu.Unlock()
	if !held {
		t.Fatalf("the host should hold a virtual display and a capture while a viewer is connected")
	}

	// A second frame should arrive within a couple of seconds too.
	_ = waitBinaryFrame(t, ws, time.Now().Add(5*time.Second), 0, 0)

	_ = ws.Close(websocket.StatusNormalClosure, "")
	// Closing the last viewer stops the capture and releases the virtual display.
	deadline := time.Now().Add(5 * time.Second)
	for {
		h.mu.Lock()
		released := h.vd == nil && h.capture == nil
		h.mu.Unlock()
		if released {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the host did not release the virtual display after the last viewer left")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestComputerViewHostSwitchesProfile(t *testing.T) {
	if !computer.VirtualDisplayAvailable() || !computer.DisplayCaptureAvailable() {
		t.Skip("virtual desktop view is not available on this machine")
	}
	if !computer.Status().ScreenCapture {
		t.Skip("screen recording is not granted on this machine")
	}
	h, err := newComputerViewHost()
	if err != nil {
		t.Fatalf("newComputerViewHost: %v", err)
	}
	defer h.close()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	ws := dialComputerView(t, ctx, h.url)
	defer ws.Close(websocket.StatusNormalClosure, "")

	std := computerViewProfiles[computerViewProfileStandard]
	hd := computerViewProfiles[computerViewProfileHD]
	_ = waitBinaryFrame(t, ws, time.Now().Add(8*time.Second), std.Width, std.Height)

	// Switch to HD: the server restarts the capture at 1920×1080 and frames change size.
	if err := ws.Write(ctx, websocket.MessageText, []byte(`{"type":"quality","level":"hd"}`)); err != nil {
		t.Fatalf("send quality: %v", err)
	}
	_ = waitBinaryFrame(t, ws, time.Now().Add(12*time.Second), hd.Width, hd.Height)

	// A bogus level comes back as an error text frame and leaves the profile alone.
	if err := ws.Write(ctx, websocket.MessageText, []byte(`{"type":"quality","level":"bogus"}`)); err != nil {
		t.Fatalf("send bogus quality: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	gotErr := false
	for time.Now().Before(deadline) {
		rctx, rcancel := context.WithDeadline(context.Background(), deadline)
		typ, data, rerr := ws.Read(rctx)
		rcancel()
		if rerr != nil {
			break
		}
		if typ != websocket.MessageText {
			continue
		}
		var msg struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		}
		if json.Unmarshal(data, &msg) == nil && msg.Type == "error" && strings.Contains(msg.Message, "bogus") {
			gotErr = true
			break
		}
	}
	if !gotErr {
		t.Fatalf("no error text frame for an unknown quality level")
	}
	h.mu.Lock()
	profile := h.profile
	h.mu.Unlock()
	if profile != computerViewProfileHD {
		t.Errorf("profile = %q, want hd still after the bogus request", profile)
	}
}

// waitBinaryFrame reads until a binary JPEG frame shows up (text control frames are skipped).
// wantW/wantH of 0 accepts any frame; otherwise frames of other sizes (queued from before a
// quality switch) are skipped until a matching one arrives or the deadline passes.
func waitBinaryFrame(t *testing.T, ws *websocket.Conn, deadline time.Time, wantW, wantH int) []byte {
	t.Helper()
	for {
		ctx, cancel := context.WithDeadline(context.Background(), deadline)
		typ, data, err := ws.Read(ctx)
		cancel()
		if err != nil {
			t.Fatalf("read frame: %v", err)
		}
		if typ != websocket.MessageBinary {
			continue
		}
		if wantW == 0 {
			return data
		}
		if cfg, derr := jpeg.DecodeConfig(bytes.NewReader(data)); derr == nil && cfg.Width == wantW && cfg.Height == wantH {
			return data
		}
		if time.Now().After(deadline) {
			t.Fatalf("no %dx%d frame arrived before the deadline", wantW, wantH)
		}
	}
}

// dialComputerView dials the view stream the way the Wails webview does: with an Origin header
// of wails://localhost (not the 127.0.0.1 host). The server accepts it through
// InsecureSkipVerify — drop that and this handshake turns into a 403.
func dialComputerView(t *testing.T, ctx context.Context, url string) *websocket.Conn {
	t.Helper()
	ws, _, err := websocket.Dial(ctx, url, &websocket.DialOptions{
		HTTPHeader: http.Header{"Origin": []string{"wails://localhost"}},
	})
	if err != nil {
		t.Fatalf("websocket.Dial with Wails Origin: %v", err)
	}
	ws.SetReadLimit(4 << 20)
	return ws
}
