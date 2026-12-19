package tools

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/monsterxx03/tachi/agent/tasks"
	"github.com/stretchr/testify/require"
)

func TestProcessManager_TerminalCleanOutputAndArchive(t *testing.T) {
	pm := NewProcessManager()
	pm.EnableTerminal(80, 24)
	t.Cleanup(pm.KillAll)

	var (
		mu      sync.Mutex
		events  []tasks.Event
		updates int
	)
	pm.BindSink(func(ev tasks.Event) {
		mu.Lock()
		events = append(events, ev)
		mu.Unlock()
	})
	pm.BindTerminalOutput(func(_ string) {
		mu.Lock()
		updates++
		mu.Unlock()
	})

	_, err := pm.Start(context.Background(), "build", `printf '\033[33mbuild 20%%\033[0m\r\033[2K\033[1;32mbuild ok 100%%\033[0m\n'`)
	require.NoError(t, err)

	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(events) == 1
	}, 5*time.Second, 25*time.Millisecond)

	mu.Lock()
	ev := events[0]
	gotUpdates := updates
	mu.Unlock()

	require.Greater(t, gotUpdates, 0)
	require.Equal(t, "build", ev.Name)
	require.Equal(t, 0, ev.ExitCode)
	require.Equal(t, "build ok 100%", strings.TrimSpace(ev.Stdout))
	require.NotContains(t, ev.Stdout, "20%")
	require.NotContains(t, ev.Stdout, "\x1b[")

	// Finished process must leave the active list, while remaining viewable in terminal archive.
	require.Empty(t, pm.List())

	entries := pm.ListTerminalEntries()
	require.Len(t, entries, 1)
	require.Equal(t, "build", entries[0].Name)
	require.False(t, entries[0].Running)
	require.Equal(t, ProcessExited, entries[0].Status)

	snap, ok := pm.TerminalSnapshot("build")
	require.True(t, ok)
	require.False(t, snap.Running)
	require.Equal(t, "build ok 100%", strings.TrimSpace(snap.Plain))
	require.Contains(t, snap.HTML, "build ok 100%")
	require.Contains(t, snap.HTML, "color: var(--vt-palette-")
}

func TestProcessManager_TerminalStopArchivesAndSuppressesEvent(t *testing.T) {
	pm := NewProcessManager()
	pm.EnableTerminal(80, 24)
	t.Cleanup(pm.KillAll)

	var (
		mu     sync.Mutex
		events []tasks.Event
	)
	pm.BindSink(func(ev tasks.Event) {
		mu.Lock()
		events = append(events, ev)
		mu.Unlock()
	})

	_, err := pm.Start(context.Background(), "dev", `printf '\033[36mserver listening :5173\033[0m\n'; sleep 30`)
	require.NoError(t, err)

	require.Eventually(t, func() bool {
		snap, ok := pm.TerminalSnapshot("dev")
		return ok && snap.Running && strings.Contains(snap.Plain, "server listening :5173")
	}, 5*time.Second, 25*time.Millisecond)

	_, err = pm.Stop("dev")
	require.NoError(t, err)
	require.Empty(t, pm.List())

	snap, ok := pm.TerminalSnapshot("dev")
	require.True(t, ok)
	require.False(t, snap.Running)
	require.Equal(t, ProcessKilled, snap.Status)
	require.Contains(t, snap.Plain, "server listening :5173")

	// Dismiss removes the finished snapshot from both entries and lookup.
	require.True(t, pm.DismissTerminal("dev"))
	require.False(t, pm.DismissTerminal("dev"))
	require.Empty(t, pm.ListTerminalEntries())
	_, ok = pm.TerminalSnapshot("dev")
	require.False(t, ok)

	time.Sleep(120 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	require.Empty(t, events)
}
