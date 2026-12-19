package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/monsterxx03/tachi/agent"
	"github.com/monsterxx03/tachi/agent/tools"
	"github.com/monsterxx03/tachi/config"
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
