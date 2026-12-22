package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/stretchr/testify/require"

	"github.com/monsterxx03/tachi/session"
)

func TestTerminalStream_WatchDiffPlainAndListDedup(t *testing.T) {
	d, store := cronTestApp(t)
	t.Cleanup(d.closeAllUserTerminals)

	workDir := t.TempDir()
	addSession(t, store, &session.Session{ID: "s-stream", Title: "stream test", WorkingDir: workDir})

	svc := &AgentService{desk: d}
	started := svc.StartSessionShell("s-stream")
	require.Empty(t, started.Error)
	name := started.Name

	// WatchSessionTerminal returns initial full frame with version >= 1 and no plain text.
	initial := svc.WatchSessionTerminal("s-stream", name)
	require.NotNil(t, initial)
	require.True(t, initial.Full)
	require.GreaterOrEqual(t, initial.Version, uint64(1))
	require.NotNil(t, initial.Style)
	require.NotNil(t, initial.RowHTML)

	// Typing updates the terminal and produces a valid plain text on demand.
	require.Equal(t, "ok", svc.WriteSessionTerminal("s-stream", name, "echo STREAM_DIFF_OK\r"))
	require.Eventually(t, func() bool {
		return strings.Contains(svc.GetTerminalPlain("s-stream", name), "STREAM_DIFF_OK")
	}, 5*time.Second, 25*time.Millisecond)

	// Unwatching clears local watch cleanly.
	require.Nil(t, svc.WatchSessionTerminal("", ""))
	require.False(t, d.hasTermWatchers("s-stream", name))
}

func TestMobileWS_TermWatchPushDiffAndBackpressureIsolation(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	d, sm := newMobileApp(t)
	t.Cleanup(d.closeAllUserTerminals)
	s, err := sm.New("", t.TempDir())
	require.NoError(t, err)
	_, ts := mobileTestServer(t, d)

	svc := &AgentService{desk: d}
	started := svc.StartSessionShell(s.ID)
	require.Empty(t, started.Error)
	name := started.Name

	// Dial real WS as a mobile client.
	wsURL := strings.Replace(ts.URL, "http://", "ws://", 1) + "/v1/ws?token=secret"
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ws, _, err := websocket.Dial(ctx, wsURL, nil)
	require.NoError(t, err)
	defer ws.CloseNow()

	writeWS := func(v any) {
		b, merr := json.Marshal(v)
		require.NoError(t, merr)
		require.NoError(t, ws.Write(ctx, websocket.MessageText, b))
	}

	// Subscribe to session and watch the shell terminal.
	writeWS(map[string]any{"type": mobileCmdOpen, "sessionId": s.ID})
	writeWS(map[string]any{"type": mobileCmdTermWatch, "sessionId": s.ID, "name": name})

	readFrame := func(timeout time.Duration) *TerminalFrameVO {
		rctx, rcancel := context.WithTimeout(ctx, timeout)
		defer rcancel()
		for {
			_, data, rerr := ws.Read(rctx)
			require.NoError(t, rerr)
			var env struct {
				Type  string           `json:"type"`
				Frame *TerminalFrameVO `json:"frame"`
			}
			require.NoError(t, json.Unmarshal(data, &env))
			if env.Type == mobileEvTermFrame && env.Frame != nil {
				return env.Frame
			}
		}
	}

	// First frame after term_watch is always Full.
	f1 := readFrame(5 * time.Second)
	require.True(t, f1.Full)
	require.Equal(t, name, f1.Name)
	require.GreaterOrEqual(t, f1.Version, uint64(1))
	require.NotNil(t, f1.Style)

	// Send input over WS and expect an incremental diff frame chained onto f1.Version.
	writeWS(map[string]any{
		"type":      mobileCmdTermInput,
		"sessionId": s.ID,
		"name":      name,
		"data":      "echo WS_PUSH_OK\r",
	})

	var sawDiff bool
	var sawOutput bool
	lastVer := f1.Version
	rows := append([]string(nil), f1.RowHTML...)

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && !sawOutput {
		f := readFrame(time.Until(deadline))
		if !f.Full {
			require.Equal(t, lastVer, f.BaseVersion)
			sawDiff = true
			if f.DropTop > 0 {
				if f.DropTop >= len(rows) {
					rows = nil
				} else {
					rows = rows[f.DropTop:]
				}
			}
			if len(rows) > f.TotalRows {
				rows = rows[:f.TotalRows]
			}
			for len(rows) < f.TotalRows {
				rows = append(rows, "")
			}
			for _, p := range f.Patches {
				rows[p.Index] = p.HTML
			}
		} else {
			rows = append([]string(nil), f.RowHTML...)
		}
		lastVer = f.Version
		if strings.Contains(strings.Join(rows, "\n"), "WS_PUSH_OK") {
			sawOutput = true
		}
	}
	require.True(t, sawOutput, "expected WS_PUSH_OK in pushed terminal frames")
	require.True(t, sawDiff, "expected at least one incremental diff frame")

	// On-demand plain endpoint returns clean plain text.
	req, err := http.NewRequest(http.MethodGet, ts.URL+"/v1/sessions/"+s.ID+"/terminals/"+name+"/plain", nil)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer secret")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	var plainOut struct {
		Plain string `json:"plain"`
	}
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&plainOut))
	require.Contains(t, plainOut.Plain, "WS_PUSH_OK")

	// Dismissing the watched terminal emits term_closed.
	require.Equal(t, "ok", svc.DismissSessionTerminal(s.ID, name))
	rctx, rcancel := context.WithTimeout(ctx, 5*time.Second)
	defer rcancel()
	sawClosed := false
	for !sawClosed {
		_, data, rerr := ws.Read(rctx)
		require.NoError(t, rerr)
		var env struct {
			Type string `json:"type"`
			Name string `json:"name"`
		}
		require.NoError(t, json.Unmarshal(data, &env))
		if env.Type == mobileEvTermClosed && env.Name == name {
			sawClosed = true
		}
	}
	require.True(t, sawClosed)
}

func TestMobileConn_TermSlotCoalescesAndPromotesToFull(t *testing.T) {
	// Unit-test the isolated per-connection slot directly without a real socket:
	// overwriting frames while writeLoop is busy must NEVER touch c.out or lagged,
	// and skipping intermediate versions must automatically promote to Full=true.
	c := newMobileConn(nil, nil)
	c.termMu.Lock()
	c.termWatchSess = "s1"
	c.termWatchName = "shell-1"
	c.termMu.Unlock()

	css := ".c{}"
	f1 := &TerminalFrameVO{SessionID: "s1", Name: "shell-1", Version: 1, Full: true, Style: &css, TotalRows: 1, RowHTML: []string{"a"}}
	c.enqueueTermFrame(f1, f1)
	b1 := c.popTermWrite()
	require.NotNil(t, b1)
	require.Contains(t, string(b1), `"full":true`)
	require.Empty(t, c.out, "terminal frames must never enter the chat queue")

	// Enqueue v2 (diff from 1->2), then overwrite with v3 (diff from 2->3) before pop:
	// pop must detect BaseVersion(2) != lastSentVer(1) and automatically send Full v3!
	f2Full := &TerminalFrameVO{SessionID: "s1", Name: "shell-1", Version: 2, Full: true, Style: &css, TotalRows: 1, RowHTML: []string{"ab"}}
	f2Diff := &TerminalFrameVO{SessionID: "s1", Name: "shell-1", Version: 2, BaseVersion: 1, Full: false, TotalRows: 1}
	f3Full := &TerminalFrameVO{SessionID: "s1", Name: "shell-1", Version: 3, Full: true, Style: &css, TotalRows: 1, RowHTML: []string{"abc"}}
	f3Diff := &TerminalFrameVO{SessionID: "s1", Name: "shell-1", Version: 3, BaseVersion: 2, Full: false, TotalRows: 1}
	c.enqueueTermFrame(f2Full, f2Diff)
	c.enqueueTermFrame(f3Full, f3Diff)

	b3 := c.popTermWrite()
	require.NotNil(t, b3)
	require.Contains(t, string(b3), `"version":3`)
	require.Contains(t, string(b3), `"full":true`)
	require.Empty(t, c.out)

	// Next consecutive v4 (BaseVersion=3 == lastSentVer=3) resumes compact diff!
	f4Full := &TerminalFrameVO{SessionID: "s1", Name: "shell-1", Version: 4, Full: true, Style: &css, TotalRows: 1, RowHTML: []string{"abcd"}}
	f4Diff := &TerminalFrameVO{SessionID: "s1", Name: "shell-1", Version: 4, BaseVersion: 3, Full: false, TotalRows: 1}
	c.enqueueTermFrame(f4Full, f4Diff)
	b4 := c.popTermWrite()
	require.NotNil(t, b4)
	require.Contains(t, string(b4), `"version":4`)
	require.Contains(t, string(b4), `"baseVersion":3`)
	require.NotContains(t, string(b4), `"full":true`)
}
