package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// The remote terminal panel's data source, driven against the REAL mobile interface in one
// process: the same terminal endpoints a desktop speaks to when the terminal lives on another
// machine (start shell, list, snapshot, resize, typing, mouse, privacy, stop, dismiss). A fake
// host would prove only the client's reading; this proves both halves agree on shapes and codes.
func TestRemoteTerminalAgainstTheRealInterface(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	d, sm := newMobileApp(t)
	s, err := sm.New("", t.TempDir())
	require.NoError(t, err)
	_, ts := mobileTestServer(t, d)

	client := &desktopApp{}
	require.NoError(t, client.saveRemoteHosts([]remoteHost{{ID: "h1", Name: "nas", URLs: []string{ts.URL}, Token: "secret"}}))
	t.Cleanup(func() { client.closeRemoteConn("") })
	svc := &AgentService{desk: client}

	// The auxiliary shell is a small script: it asks for SGR mouse reporting and records every
	// byte it then receives into a file (raw mode, so bytes arrive without a newline).
	outFile := filepath.Join(t.TempDir(), "in.bin")
	shell := filepath.Join(t.TempDir(), "shell.sh")
	body := fmt.Sprintf("#!/bin/sh\nprintf '\\033[?1000h\\033[?1006h'\nstty raw -echo\nexec cat > %q\n", outFile)
	require.NoError(t, os.WriteFile(shell, []byte(body), 0o755))
	t.Setenv("SHELL", shell)

	res, why := svc.RemoteStartShell("h1", s.ID)
	require.Empty(t, why)
	require.NotEmpty(t, res.Name)
	name := res.Name
	t.Cleanup(func() { _ = svc.RemoteDismissTerminal("h1", s.ID, name) })

	// The list shows it running, and the snapshot says the program asked for mouse reporting.
	require.Eventually(t, func() bool {
		list, why := svc.RemoteListTerminals("h1", s.ID)
		if why != "" || len(list) != 1 || list[0].Name != name || !list[0].Running {
			return false
		}
		snap, why := svc.RemoteTerminalSnapshot("h1", s.ID, name)
		return why == "" && snap != nil && snap.Running && snap.MouseTracking
	}, 5*time.Second, 25*time.Millisecond)

	// Resize reaches the host's PTY grid.
	require.Equal(t, "ok", svc.RemoteResizeTerminal("h1", s.ID, name, 120, 40))
	require.Eventually(t, func() bool {
		snap, why := svc.RemoteTerminalSnapshot("h1", s.ID, name)
		return why == "" && snap != nil && snap.Cols == 120 && snap.Rows == 40
	}, 5*time.Second, 25*time.Millisecond)

	// Typed bytes go straight in (no permission prompt on that machine either).
	require.Equal(t, "ok", svc.RemoteWriteTerminal("h1", s.ID, name, "ping"))
	require.Eventually(t, func() bool {
		b, err := os.ReadFile(outFile)
		return err == nil && strings.Contains(string(b), "ping")
	}, 5*time.Second, 25*time.Millisecond)

	// A mouse press is encoded by the host's terminal engine for the mode the program enabled
	// (cells are 8x16 px here; cell (5,2) is the centre of "\x1b[<0;6;3M").
	require.Equal(t, "ok", svc.RemoteSendTerminalMouse("h1", s.ID, name, 0, 1, 0, 5, 2, 8, 16))
	require.Eventually(t, func() bool {
		b, err := os.ReadFile(outFile)
		return err == nil && strings.Contains(string(b), "\x1b[<0;6;3M")
	}, 5*time.Second, 25*time.Millisecond)

	// Privacy is a field on the snapshot both screens read.
	require.Equal(t, "ok", svc.RemoteSetTerminalPrivacy("h1", s.ID, name, true))
	require.Eventually(t, func() bool {
		snap, why := svc.RemoteTerminalSnapshot("h1", s.ID, name)
		return why == "" && snap != nil && snap.Privacy
	}, 5*time.Second, 25*time.Millisecond)

	// Over HTTP fallback (before WS is connected), a refusal stays the protocol's own word.
	require.Equal(t, "terminal_failed", svc.RemoteWriteTerminal("h1", s.ID, "nope", "x"))
	if _, why := svc.RemoteTerminalSnapshot("h1", s.ID, "nope"); why != "no_terminal" {
		t.Fatalf("snapshot of unknown terminal = %q, want no_terminal", why)
	}

	// RemoteWatchTerminal connects over WS and subscribes; RemoteWriteTerminal then
	// travels over that live WS (zero HTTP round-trip).
	require.Equal(t, "ok", svc.RemoteWatchTerminal("h1", s.ID, name))
	require.Equal(t, "ok", svc.RemoteWriteTerminal("h1", s.ID, name, "ws-key"))
	require.Eventually(t, func() bool {
		b, err := os.ReadFile(outFile)
		return err == nil && strings.Contains(string(b), "ws-key")
	}, 5*time.Second, 25*time.Millisecond)
	require.Equal(t, "ok", svc.RemoteWatchTerminal("h1", "", ""))

	// RemoteTerminalPlain fetches clean plain text on demand.
	_, plainWhy := svc.RemoteTerminalPlain("h1", s.ID, name)
	require.Empty(t, plainWhy)
	if _, why := svc.RemoteTerminalPlain("h1", s.ID, "nope"); why != "no_terminal" {
		t.Fatalf("plain of unknown terminal = %q, want no_terminal", why)
	}

	// Stop removes a running auxiliary shell from the list; dismissing is idempotent; afterwards
	// the snapshot endpoint answers no_terminal instead of a stale screen.
	require.Equal(t, "ok", svc.RemoteStopTerminal("h1", s.ID, name))
	require.Eventually(t, func() bool {
		list, why := svc.RemoteListTerminals("h1", s.ID)
		return why == "" && len(list) == 0
	}, 5*time.Second, 25*time.Millisecond)
	require.Equal(t, "ok", svc.RemoteDismissTerminal("h1", s.ID, name))
	if _, why := svc.RemoteTerminalSnapshot("h1", s.ID, name); why != "no_terminal" {
		t.Fatalf("snapshot after stop = %q, want no_terminal", why)
	}
}
