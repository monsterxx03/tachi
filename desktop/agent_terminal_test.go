package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/monsterxx03/tachi/agent"
	"github.com/monsterxx03/tachi/agent/tools"
	"github.com/monsterxx03/tachi/config"
	"github.com/monsterxx03/tachi/pkg/termvt"
	"github.com/monsterxx03/tachi/session"
	"github.com/stretchr/testify/require"
)

func TestTerminalBindings_EmptyAndLiveAndArchived(t *testing.T) {
	d := newDesktopApp()
	svc := &AgentService{desk: d}

	got := svc.ListSessionTerminals("missing")
	require.NotNil(t, got)
	require.Empty(t, got)
	require.Nil(t, svc.GetTerminalSnapshot("missing", "dev"))

	pm := tools.NewProcessManager()
	t.Cleanup(pm.KillAll)

	a := &agent.AIAgent{Config: agent.AgentConfig{ProcessManager: pm}}
	d.mu.Lock()
	r := d.getRun("s1")
	r.agent = a
	d.mu.Unlock()
	d.bindTaskChange(a, nil, "s1")

	_, err := pm.Start(context.Background(), "dev", `printf '\033[32mready :5173\033[0m\n'; sleep 30`)
	require.NoError(t, err)

	require.Eventually(t, func() bool {
		snap := svc.GetTerminalSnapshot("s1", "dev")
		return snap != nil && snap.Running && strings.Contains(snap.Plain, "ready :5173")
	}, 5*time.Second, 25*time.Millisecond)

	entries := svc.ListSessionTerminals("s1")
	require.Len(t, entries, 1)
	require.Equal(t, "dev", entries[0].Name)
	require.True(t, entries[0].Running)

	require.Equal(t, "ok", svc.ResizeSessionTerminal("s1", "dev", 120, 40))

	snap := svc.GetTerminalSnapshot("s1", "dev")
	require.NotNil(t, snap)
	require.Equal(t, 120, snap.Cols)
	require.Equal(t, 40, snap.Rows)
	require.Contains(t, snap.HTML, "ready :5173")

	// Stopping removes it from running tasks, while preserving the final snapshot.
	require.Equal(t, "已停止 dev", svc.StopBackgroundTask("s1", bgKindProcess, "dev"))
	archived := svc.GetTerminalSnapshot("s1", "dev")
	require.NotNil(t, archived)
	require.False(t, archived.Running)
	require.Equal(t, string(tools.ProcessKilled), archived.Status)
	require.Contains(t, archived.Plain, "ready :5173")
	// A finished task closes its own tab: the panel stops listing it the moment it is
	// no longer running, while the final screen stays in the archive for the AI's reads.
	require.Empty(t, svc.ListSessionTerminals("s1"))

	// Dismissing clears the finished tab.
	require.Equal(t, "ok", svc.DismissSessionTerminal("s1", "dev"))
	require.Empty(t, svc.ListSessionTerminals("s1"))
	require.Nil(t, svc.GetTerminalSnapshot("s1", "dev"))
}

func TestTerminalPanelWidthBounds(t *testing.T) {
	config.SetBaseDir(t.TempDir())
	svc := &AgentService{}

	svc.SetTerminalPanelWidth(480)
	require.Equal(t, 480, svc.GetUIState().TerminalPanelWidth)

	for _, bad := range []int{0, 100, terminalPanelMinWidth - 1, terminalPanelMaxWidth + 1, -10} {
		svc.SetTerminalPanelWidth(bad)
		require.Equal(t, 480, svc.GetUIState().TerminalPanelWidth)
	}
	svc.SetTerminalPanelWidth(terminalPanelMinWidth)
	require.Equal(t, terminalPanelMinWidth, svc.GetUIState().TerminalPanelWidth)
	svc.SetTerminalPanelWidth(terminalPanelMaxWidth)
	require.Equal(t, terminalPanelMaxWidth, svc.GetUIState().TerminalPanelWidth)
}

func TestTerminalBindings_WriteInputAndPrivacy(t *testing.T) {
	d := newDesktopApp()
	svc := &AgentService{desk: d}

	pm := tools.NewProcessManager()
	t.Cleanup(pm.KillAll)

	a := &agent.AIAgent{Config: agent.AgentConfig{ProcessManager: pm}}
	d.mu.Lock()
	r := d.getRun("s1")
	r.agent = a
	d.mu.Unlock()
	d.bindTaskChange(a, nil, "s1")

	_, err := pm.Start(context.Background(), "prompt", `printf 'Continue (yes/no)? '; read ans; printf 'GOT:%s\n' "$ans"`)
	require.NoError(t, err)

	require.Eventually(t, func() bool {
		snap := svc.GetTerminalSnapshot("s1", "prompt")
		return snap != nil && snap.Interactive && snap.WaitingInput
	}, 5*time.Second, 25*time.Millisecond)

	require.Equal(t, "ok", svc.SetSessionTerminalPrivacy("s1", "prompt", true))
	require.True(t, svc.GetTerminalSnapshot("s1", "prompt").Privacy)

	require.Equal(t, "ok", svc.WriteSessionTerminal("s1", "prompt", "yes\r"))

	require.Eventually(t, func() bool {
		snap := svc.GetTerminalSnapshot("s1", "prompt")
		return snap != nil && !snap.Running && strings.Contains(snap.Plain, "GOT:yes")
	}, 5*time.Second, 25*time.Millisecond)
}

func TestTerminalBindings_UserShellLifecycleAndIsolation(t *testing.T) {
	d, store := cronTestApp(t)
	t.Cleanup(d.closeAllUserTerminals)

	workDir := t.TempDir()
	addSession(t, store, &session.Session{ID: "s-shell", Title: "shell session", WorkingDir: workDir})

	svc := &AgentService{desk: d}

	// Works even before the session's agent is lazily created.
	started := svc.StartSessionShell("s-shell")
	require.Empty(t, started.Error)
	require.Equal(t, "shell-1", started.Name)

	// User shells must NEVER pollute AI background task lists.
	require.Empty(t, svc.ListBackgroundTasks("s-shell"))

	entries := svc.ListSessionTerminals("s-shell")
	require.Len(t, entries, 1)
	require.Equal(t, termKindShell, entries[0].Kind)
	require.True(t, entries[0].Running)
	require.Equal(t, workDir, entries[0].Dir)

	require.Equal(t, "ok", svc.WriteSessionTerminal("s-shell", "shell-1", "pwd; echo SHELL_OK\r"))
	require.Eventually(t, func() bool {
		snap := svc.GetTerminalSnapshot("s-shell", "shell-1")
		return snap != nil && strings.Contains(snap.Plain, "SHELL_OK") && strings.Contains(snap.Plain, workDir)
	}, 5*time.Second, 30*time.Millisecond)

	// An idle interactive shell (zsh/bash line editor) must NOT trigger EchoOff.
	liveSnap := svc.GetTerminalSnapshot("s-shell", "shell-1")
	require.NotNil(t, liveSnap)
	require.False(t, liveSnap.EchoOff, "interactive shell prompt must not falsely trigger password echo-off")

	// Opening a second shell appends it on the right (chronological tab order).
	started2 := svc.StartSessionShell("s-shell")
	require.Empty(t, started2.Error)
	require.Equal(t, "shell-2", started2.Name)
	entries2 := svc.ListSessionTerminals("s-shell")
	require.Len(t, entries2, 2)
	require.Equal(t, "shell-1", entries2[0].Name)
	require.Equal(t, "shell-2", entries2[1].Name)

	// Exiting a shell (e.g. Ctrl+D / exit) automatically closes its tab.
	require.Equal(t, "ok", svc.WriteSessionTerminal("s-shell", "shell-2", "exit\r"))
	require.Eventually(t, func() bool {
		list := svc.ListSessionTerminals("s-shell")
		return len(list) == 1 && list[0].Name == "shell-1"
	}, 5*time.Second, 30*time.Millisecond)
	require.Nil(t, svc.GetTerminalSnapshot("s-shell", "shell-2"))

	// Closing a still-running auxiliary shell stops and removes it in one step.
	require.Equal(t, "ok", svc.DismissSessionTerminal("s-shell", "shell-1"))
	require.Empty(t, svc.ListSessionTerminals("s-shell"))
	require.Nil(t, svc.GetTerminalSnapshot("s-shell", "shell-1"))

	// Closing is idempotent: a second close for the same (already gone) tab answers ok rather
	// than an error — the phone's fast double tap lands here, and the tab is closed either way.
	require.Equal(t, "ok", svc.DismissSessionTerminal("s-shell", "shell-1"))
}

func TestSetInputMethod_Safe(t *testing.T) {
	// Nil desktopApp and inactive test process must be clean no-ops.
	(&AgentService{}).SetInputMethod("en")
	svc := &AgentService{desk: newDesktopApp()}
	for _, mode := range []string{"en", "zh", "", "invalid"} {
		svc.SetInputMethod(mode)
	}
}

func TestResolveTerminalPath(t *testing.T) {
	d, store := cronTestApp(t)
	root := t.TempDir()
	sub := root + "/pkg"
	require.NoError(t, os.MkdirAll(sub, 0o755))
	file := sub + "/main.go"
	require.NoError(t, os.WriteFile(file, []byte("package pkg\n"), 0o644))
	addSession(t, store, &session.Session{ID: "s-path", Title: "path test", WorkingDir: root})

	svc := &AgentService{desk: d}

	got := svc.ResolveTerminalPath("s-path", root, "pkg/main.go:42:7")
	require.True(t, got.Exists)
	require.False(t, got.IsDir)
	require.Equal(t, file, got.AbsPath)
	require.Equal(t, "main.go", got.Name)
	require.Equal(t, root, got.Root)
	require.Equal(t, 42, got.Line)

	gotHash := svc.ResolveTerminalPath("s-path", root, "./pkg/main.go#L12")
	require.True(t, gotHash.Exists)
	require.Equal(t, 12, gotHash.Line)

	gotDir := svc.ResolveTerminalPath("s-path", root, "pkg")
	require.True(t, gotDir.Exists)
	require.True(t, gotDir.IsDir)
	require.Equal(t, sub, gotDir.AbsPath)

	gotMissing := svc.ResolveTerminalPath("s-path", root, "nope/missing.go:9")
	require.False(t, gotMissing.Exists)
}

func TestTerminalBindings_MouseReporting(t *testing.T) {
	d := newDesktopApp()
	svc := &AgentService{desk: d}

	pm := tools.NewProcessManager()
	t.Cleanup(pm.KillAll)

	a := &agent.AIAgent{Config: agent.AgentConfig{ProcessManager: pm}}
	d.mu.Lock()
	r := d.getRun("s1")
	r.agent = a
	d.mu.Unlock()
	d.bindTaskChange(a, nil, "s1")

	// The program asks for SGR mouse reporting and records the bytes it receives.
	outFile := filepath.Join(t.TempDir(), "mouse.bin")
	cmd := fmt.Sprintf(`printf '\033[?1000h\033[?1006h'; stty raw -echo; cat > %q`, outFile)
	_, err := pm.Start(context.Background(), "mouse", cmd)
	require.NoError(t, err)

	require.Eventually(t, func() bool {
		snap := svc.GetTerminalSnapshot("s1", "mouse")
		return snap != nil && snap.Running && snap.MouseTracking
	}, 5*time.Second, 25*time.Millisecond)

	require.Equal(t, "ok", svc.SendSessionTerminalMouse("s1", "mouse",
		int(termvt.MouseActionPress), int(termvt.MouseButtonLeft), 0, 5, 2, 8, 16))

	require.Eventually(t, func() bool {
		b, rerr := os.ReadFile(outFile)
		return rerr == nil && string(b) == "\x1b[<0;6;3M"
	}, 5*time.Second, 25*time.Millisecond)
}

func TestDesktopUserTerminalProvider_ReadAndPrivacy(t *testing.T) {
	d := newDesktopApp()
	t.Cleanup(d.closeAllUserTerminals)
	svc := &AgentService{desk: d}

	res := svc.StartSessionShell("sess-user-term")
	require.Empty(t, res.Error)
	require.NotEmpty(t, res.Name)

	provider := d.userTerminalProvider()
	list := provider.ListUserTerminals("sess-user-term")
	require.Len(t, list, 1)
	require.Equal(t, res.Name, list[0].Name)
	require.True(t, list[0].Running)
	require.False(t, list[0].Privacy)

	require.Equal(t, "ok", svc.WriteSessionTerminal("sess-user-term", res.Name, "echo TACHI_USER_TERM_MARKER\n"))
	require.Eventually(t, func() bool {
		snap, err := provider.ReadUserTerminal("sess-user-term", res.Name)
		return err == nil && snap != nil && strings.Contains(snap.Plain, "TACHI_USER_TERM_MARKER")
	}, 5*time.Second, 50*time.Millisecond)

	// Privacy mode must block reading plain text immediately.
	require.Equal(t, "ok", svc.SetSessionTerminalPrivacy("sess-user-term", res.Name, true))
	snap, err := provider.ReadUserTerminal("sess-user-term", res.Name)
	require.NoError(t, err)
	require.True(t, snap.Privacy)
	require.Empty(t, snap.Plain)
}
