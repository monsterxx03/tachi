package tools

import (
	"context"
	"errors"
	"os/exec"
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

func TestProcessManager_TerminalInteractiveTakeoverAndWaitingPrompt(t *testing.T) {
	pm := NewProcessManager()
	pm.EnableTerminal(80, 24)
	t.Cleanup(pm.KillAll)

	_, err := pm.Start(context.Background(), "ask", `printf 'Continue (yes/no)? '; read ans; printf 'RESULT:%s\n' "$ans"`)
	require.NoError(t, err)

	require.Eventually(t, func() bool {
		snap, ok := pm.TerminalSnapshot("ask")
		return ok && snap.Running && snap.Interactive && snap.WaitingInput && snap.WaitingReason == "等待确认"
	}, 5*time.Second, 25*time.Millisecond)

	// AI-facing ManagedProcessInfo also sees WaitingInput so it can ask the user to step in.
	info := pm.Get("ask")
	require.NotNil(t, info)
	require.True(t, info.WaitingInput)
	require.Equal(t, "等待确认", info.WaitingReason)

	require.NoError(t, pm.WriteTerminalInput("ask", []byte("yes\r")))

	require.Eventually(t, func() bool {
		snap, ok := pm.TerminalSnapshot("ask")
		return ok && !snap.Running && strings.Contains(snap.Plain, "RESULT:yes")
	}, 5*time.Second, 25*time.Millisecond)
}

func TestProcessManager_TerminalPrivacyRedactsAIOutput(t *testing.T) {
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

	_, err := pm.Start(context.Background(), "secret", `read go; printf 'TOKEN=supersecret-123\n'`)
	require.NoError(t, err)

	require.NoError(t, pm.SetTerminalPrivacy("secret", true))
	require.NoError(t, pm.WriteTerminalInput("secret", []byte("ok\r")))

	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(events) == 1
	}, 5*time.Second, 25*time.Millisecond)

	// AI exit event must NEVER see the secret while privacy mode is on.
	mu.Lock()
	ev := events[0]
	mu.Unlock()
	require.Equal(t, privacyRedactedNotice, ev.Stdout)
	require.NotContains(t, ev.Stdout, "supersecret-123")

	// Human viewer still sees the terminal screen locally.
	snap, ok := pm.TerminalSnapshot("secret")
	require.True(t, ok)
	require.True(t, snap.Privacy)
	require.Contains(t, snap.Plain, "TOKEN=supersecret-123")
}

func TestProcessManager_TerminalPasswordEchoOffWaiting(t *testing.T) {
	pm := NewProcessManager()
	pm.EnableTerminal(80, 24)
	t.Cleanup(pm.KillAll)

	_, err := pm.Start(context.Background(), "auth", `stty -echo; printf 'Password: '; read secret; stty echo; printf '\nAUTH_OK len=%d\n' "${#secret}"`)
	require.NoError(t, err)

	require.Eventually(t, func() bool {
		snap, ok := pm.TerminalSnapshot("auth")
		return ok && snap.Running && snap.EchoOff && snap.WaitingInput && snap.WaitingReason == "等待输入密码"
	}, 5*time.Second, 25*time.Millisecond)

	require.NoError(t, pm.WriteTerminalInput("auth", []byte("hunter2\r")))

	require.Eventually(t, func() bool {
		snap, ok := pm.TerminalSnapshot("auth")
		return ok && !snap.Running && strings.Contains(snap.Plain, "AUTH_OK len=7")
	}, 5*time.Second, 25*time.Millisecond)

	snap, ok := pm.TerminalSnapshot("auth")
	require.True(t, ok)
	require.NotContains(t, snap.Plain, "hunter2")
}

func TestExitStatusFromErr(t *testing.T) {
	require.Equal(t, ProcessExited, exitStatusFromErr(nil))
	require.Equal(t, ProcessExited, exitStatusFromErr(&exec.ExitError{}))
	require.Equal(t, ProcessError, exitStatusFromErr(errors.New("exec failed")))
}
