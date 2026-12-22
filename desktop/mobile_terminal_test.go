package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/monsterxx03/tachi/agent"
	"github.com/monsterxx03/tachi/agent/tools"
)

func mobileJSONReq(t *testing.T, handler http.Handler, method, path, token string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatalf("encode body: %v", err)
		}
	}
	req := httptest.NewRequest(method, path, &buf)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestMobileTerminalEndpoints(t *testing.T) {
	d, sm := newMobileApp(t)
	s, err := sm.New("p", t.TempDir())
	if err != nil {
		t.Fatalf("new session: %v", err)
	}

	pm := tools.NewProcessManager()
	t.Cleanup(pm.KillAll)
	a := &agent.AIAgent{Config: agent.AgentConfig{ProcessManager: pm}}
	d.mu.Lock()
	r := d.getRun(s.ID)
	r.agent = a
	d.mu.Unlock()
	d.bindTaskChange(a, sm, s.ID)

	m := newMobileServer(d, "tok")
	h := m.handler()

	// Empty session returns empty slice (not null).
	rec := mobileJSONReq(t, h, "GET", "/v1/sessions/"+s.ID+"/terminals", "tok", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"terminals":[]`) {
		t.Fatalf("empty list = (%d, %s)", rec.Code, rec.Body.String())
	}

	// Missing session returns 404.
	rec = mobileJSONReq(t, h, "GET", "/v1/sessions/missing/terminals", "tok", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing session = %d, want 404", rec.Code)
	}

	// Start interactive task waiting for input.
	if _, err := pm.Start(context.Background(), "ask", `printf 'Continue (yes/no)? '; read ans; printf 'GOT:%s\n' "$ans"`); err != nil {
		t.Fatalf("pm.Start: %v", err)
	}

	deadline := time.Now().Add(5 * time.Second)
	for {
		rec = mobileJSONReq(t, h, "GET", "/v1/sessions/"+s.ID+"/terminals/ask", "tok", nil)
		if rec.Code == http.StatusOK && strings.Contains(rec.Body.String(), `"waitingInput":true`) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for waitingInput, last=(%d,%s)", rec.Code, rec.Body.String())
		}
		time.Sleep(25 * time.Millisecond)
	}

	// Toggle privacy on.
	rec = mobileJSONReq(t, h, "POST", "/v1/sessions/"+s.ID+"/terminals/ask/privacy", "tok", map[string]any{"enabled": true})
	if rec.Code != http.StatusOK {
		t.Fatalf("privacy = (%d,%s)", rec.Code, rec.Body.String())
	}

	// Resize.
	rec = mobileJSONReq(t, h, "POST", "/v1/sessions/"+s.ID+"/terminals/ask/resize", "tok", map[string]any{"cols": 90, "rows": 26})
	if rec.Code != http.StatusOK {
		t.Fatalf("resize = (%d,%s)", rec.Code, rec.Body.String())
	}

	// Mouse reporting endpoint: accepted while the terminal is alive, refused when it is gone
	// or the body is malformed.
	rec = mobileJSONReq(t, h, "POST", "/v1/sessions/"+s.ID+"/terminals/ask/mouse", "tok",
		map[string]any{"action": 0, "button": 1, "mods": 0, "col": 5, "row": 2, "cellW": 8, "cellH": 16})
	if rec.Code != http.StatusOK {
		t.Fatalf("mouse = (%d,%s)", rec.Code, rec.Body.String())
	}
	rec = mobileJSONReq(t, h, "POST", "/v1/sessions/"+s.ID+"/terminals/nope/mouse", "tok",
		map[string]any{"action": 0, "button": 1, "col": 0, "row": 0})
	if rec.Code != http.StatusConflict {
		t.Fatalf("mouse on missing terminal = %d, want 409", rec.Code)
	}
	rec = mobileJSONReq(t, h, "POST", "/v1/sessions/"+s.ID+"/terminals/ask/mouse", "tok", "not-an-object")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("mouse with bad body = %d, want 400", rec.Code)
	}

	// Send input over HTTP.
	rec = mobileJSONReq(t, h, "POST", "/v1/sessions/"+s.ID+"/terminals/ask/input", "tok", map[string]any{"data": "yes\r"})
	if rec.Code != http.StatusOK {
		t.Fatalf("input = (%d,%s)", rec.Code, rec.Body.String())
	}

	deadline = time.Now().Add(5 * time.Second)
	for {
		rec = mobileJSONReq(t, h, "GET", "/v1/sessions/"+s.ID+"/terminals/ask", "tok", nil)
		if rec.Code == http.StatusOK && strings.Contains(rec.Body.String(), `GOT:yes`) && strings.Contains(rec.Body.String(), `"running":false`) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for task output, last=(%d,%s)", rec.Code, rec.Body.String())
		}
		time.Sleep(25 * time.Millisecond)
	}

	// On-demand plain text endpoint returns clean plain text without HTML.
	rec = mobileJSONReq(t, h, "GET", "/v1/sessions/"+s.ID+"/terminals/ask/plain", "tok", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `GOT:yes`) {
		t.Fatalf("plain = (%d,%s)", rec.Code, rec.Body.String())
	}

	// Dismiss finished tab.
	rec = mobileJSONReq(t, h, "DELETE", "/v1/sessions/"+s.ID+"/terminals/ask", "tok", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("dismiss = (%d,%s)", rec.Code, rec.Body.String())
	}
	rec = mobileJSONReq(t, h, "GET", "/v1/sessions/"+s.ID+"/terminals/ask", "tok", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("after dismiss = %d, want 404", rec.Code)
	}
	rec = mobileJSONReq(t, h, "GET", "/v1/sessions/"+s.ID+"/terminals/ask/plain", "tok", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("plain after dismiss = %d, want 404", rec.Code)
	}
}
