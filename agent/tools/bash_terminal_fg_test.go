package tools

import (
	"context"
	"encoding/json"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/monsterxx03/tachi/agent/wdctx"
	"github.com/stretchr/testify/require"
)

func TestBashForegroundTerminal_FastCommandStaysQuiet(t *testing.T) {
	pm := NewProcessManager()
	pm.EnableTerminal(80, 24)
	t.Cleanup(pm.KillAll)

	bt := NewBashTool(BashToolConfig{ProcessManager: pm})
	raw, err := bt.ExecuteContext(context.Background(), `{"command":"printf '\\033[32mhello\\033[0m\\n'"}`)
	require.NoError(t, err)

	var res BashResult
	require.NoError(t, json.Unmarshal([]byte(raw), &res))
	require.Equal(t, 0, res.ExitCode)
	require.Equal(t, "hello\n", res.Stdout)
	require.False(t, res.Backgrounded)
	// Fast command must not clutter the UI terminal list or archive.
	require.Empty(t, pm.ListTerminalEntries())
}

func TestBashForegroundTerminal_PasswordTakeoverCompletesInForeground(t *testing.T) {
	pm := NewProcessManager()
	pm.EnableTerminal(80, 24)
	t.Cleanup(pm.KillAll)

	bt := NewBashTool(BashToolConfig{ProcessManager: pm})
	bt.foregroundWindow = 300 * time.Millisecond // short window proves WaitingInput holds off auto-backgrounding

	type callResult struct {
		raw string
		err error
	}
	doneCh := make(chan callResult, 1)
	go func() {
		raw, err := bt.ExecuteContext(context.Background(), `{"command":"stty -echo; printf 'Password: '; read secret; stty echo; printf '\\nSUDO_OK len=%d\\n' \"${#secret}\""}`)
		doneCh <- callResult{raw: raw, err: err}
	}()

	var termName string
	require.Eventually(t, func() bool {
		for _, e := range pm.ListTerminalEntries() {
			if e.Running && e.WaitingInput && e.EchoOff {
				termName = e.Name
				return true
			}
		}
		return false
	}, 5*time.Second, 25*time.Millisecond)

	// Wait longer than the 300ms window to confirm it stays foreground while waiting for user input.
	time.Sleep(450 * time.Millisecond)
	require.Empty(t, pm.List(), "waiting foreground prompt must not auto-background while user is typing")

	require.NoError(t, pm.WriteTerminalInput(termName, []byte("mysecret\r")))

	got := <-doneCh
	require.NoError(t, got.err)
	var res BashResult
	require.NoError(t, json.Unmarshal([]byte(got.raw), &res))
	require.Equal(t, 0, res.ExitCode)
	require.False(t, res.Backgrounded)
	require.Contains(t, res.Stdout, "SUDO_OK len=8")
	require.NotContains(t, res.Stdout, "mysecret")

	// A command the user had to step in for keeps its last screen as a tab.
	entries := pm.ListTerminalEntries()
	require.Len(t, entries, 1)
	require.False(t, entries[0].Running)
}

func TestBashForegroundTerminal_SlowCommandLeavesNoTabAfterFinishing(t *testing.T) {
	pm := NewProcessManager()
	pm.EnableTerminal(80, 24)
	t.Cleanup(pm.KillAll)

	bt := NewBashTool(BashToolConfig{ProcessManager: pm})
	bt.foregroundExposeDelay = 100 * time.Millisecond
	bt.foregroundWindow = 5 * time.Second

	type callResult struct {
		raw string
		err error
	}
	doneCh := make(chan callResult, 1)
	go func() {
		raw, err := bt.ExecuteContext(context.Background(), `{"command":"sleep 0.4"}`)
		doneCh <- callResult{raw: raw, err: err}
	}()

	// Past the expose delay the running command is visible so the user can watch progress.
	require.Eventually(t, func() bool {
		for _, e := range pm.ListTerminalEntries() {
			if e.Running {
				return true
			}
		}
		return false
	}, 3*time.Second, 20*time.Millisecond)

	got := <-doneCh
	require.NoError(t, got.err)
	var res BashResult
	require.NoError(t, json.Unmarshal([]byte(got.raw), &res))
	require.Equal(t, 0, res.ExitCode)
	require.False(t, res.Backgrounded)
	// Finishing on its own must not leave a dead tab behind.
	require.Empty(t, pm.ListTerminalEntries(), "a slow foreground command must not leave a tab after finishing")
}

func TestBashForegroundTerminal_LongCommandPromotesToLiveBackgroundPTY(t *testing.T) {
	pm := NewProcessManager()
	pm.EnableTerminal(80, 24)
	t.Cleanup(pm.KillAll)

	bt := NewBashTool(BashToolConfig{ProcessManager: pm})
	bt.foregroundWindow = 250 * time.Millisecond

	raw, err := bt.ExecuteContext(context.Background(), `{"command":"printf 'working...\\n'; sleep 0.5; read ans; printf 'DONE:%s\\n' \"$ans\""}`)
	require.NoError(t, err)

	var res BashResult
	require.NoError(t, json.Unmarshal([]byte(raw), &res))
	require.True(t, res.Backgrounded)
	require.NotEmpty(t, res.BgName)

	// Promoted background process stays an interactive live PTY.
	require.Eventually(t, func() bool {
		snap, ok := pm.TerminalSnapshot(res.BgName)
		return ok && snap.Running && snap.Interactive && strings.Contains(snap.Plain, "working...")
	}, 5*time.Second, 25*time.Millisecond)

	require.NoError(t, pm.WriteTerminalInput(res.BgName, []byte("ok\r")))

	require.Eventually(t, func() bool {
		snap, ok := pm.TerminalSnapshot(res.BgName)
		return ok && !snap.Running && strings.Contains(snap.Plain, "DONE:ok")
	}, 5*time.Second, 25*time.Millisecond)
}

func TestBashForegroundTerminal_ClearsWaitingAfterPasswordSubmitAndRetriggersOnRetry(t *testing.T) {
	pm := NewProcessManager()
	pm.EnableTerminal(80, 24)
	t.Cleanup(pm.KillAll)

	// Simulate sudo:
	// 1. Prompt Password: with echo off
	// 2. First attempt fails -> prints "Sorry, try again.\nPassword: " (must re-trigger waiting!)
	// 3. Second attempt succeeds -> restores echo, prints only newline, runs quietly for 0.4s (must NOT stay stuck in waiting!), then prints DONE.
	script := `stty -echo; printf 'Password: '; read p1; printf '\r\nSorry, try again.\r\nPassword: '; read p2; printf '\r\n'; stty echo; sleep 0.4; printf 'DONE\n'`
	bt := NewBashTool(BashToolConfig{ProcessManager: pm})

	doneCh := make(chan error, 1)
	go func() {
		_, err := bt.ExecuteContext(context.Background(), `{"command":"`+script+`"}`)
		doneCh <- err
	}()

	var termName string
	require.Eventually(t, func() bool {
		for _, e := range pm.ListTerminalEntries() {
			if e.Running && e.WaitingInput && e.EchoOff {
				termName = e.Name
				return true
			}
		}
		return false
	}, 5*time.Second, 20*time.Millisecond)

	// First (wrong) password -> clears immediately, then re-triggers on "Sorry, try again.\nPassword:".
	require.NoError(t, pm.WriteTerminalInput(termName, []byte("wrong\r")))
	require.Eventually(t, func() bool {
		snap, ok := pm.TerminalSnapshot(termName)
		return ok && snap.Running && snap.WaitingInput && strings.Contains(snap.Plain, "Sorry, try again.")
	}, 5*time.Second, 20*time.Millisecond)

	// Second (correct) password -> waiting and echoOff clear immediately and STAY clear while command runs silently.
	require.NoError(t, pm.WriteTerminalInput(termName, []byte("right\r")))
	snap, ok := pm.TerminalSnapshot(termName)
	require.True(t, ok)
	require.False(t, snap.WaitingInput, "waiting indicator must clear right after submitting password")
	require.False(t, snap.EchoOff, "echoOff banner must clear right after submitting password")

	// Still clear halfway through the silent sleep after Password: + newline.
	time.Sleep(200 * time.Millisecond)
	snap, ok = pm.TerminalSnapshot(termName)
	require.True(t, ok)
	require.True(t, snap.Running)
	require.False(t, snap.WaitingInput, "stale Password: line must not re-trigger waiting while command runs")
	require.False(t, snap.EchoOff)

	require.NoError(t, <-doneCh)
	archived, ok := pm.TerminalSnapshot(termName)
	require.True(t, ok)
	require.False(t, archived.Running)
	require.False(t, archived.WaitingInput)
	require.False(t, archived.EchoOff)
	require.Contains(t, archived.Plain, "DONE")
}

func TestBashTool_DescriptionMentionsInteractiveTakeoverOnlyWhenEnabled(t *testing.T) {
	pmOff := NewProcessManager()
	btOff := NewBashTool(BashToolConfig{ProcessManager: pmOff})
	require.NotContains(t, btOff.Description(), "Interactive terminal takeover")

	pmOn := NewProcessManager()
	pmOn.EnableTerminal(80, 24)
	btOn := NewBashTool(BashToolConfig{ProcessManager: pmOn})
	require.Contains(t, btOn.Description(), "Interactive terminal takeover")
	require.Contains(t, btOn.Description(), "sudo passwords")

	btOn.SetACPMode(true)
	require.NotContains(t, btOn.Description(), "Interactive terminal takeover")
}

func TestBashForegroundTerminal_GitLogDoesNotHangInPager(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	dir := t.TempDir()
	setup := exec.Command("sh", "-c", `
		set -e
		git init -q
		git config user.email test@example.com
		git config user.name tester
		git config core.pager less
		for i in $(seq 1 35); do
			git commit --allow-empty -q -m "commit-$i"
		done
	`)
	setup.Dir = dir
	out, err := setup.CombinedOutput()
	require.NoError(t, err, string(out))

	// Simulate a shell where user exported PAGER/GIT_PAGER=less.
	t.Setenv("PAGER", "less")
	t.Setenv("GIT_PAGER", "less")

	pm := NewProcessManager()
	pm.EnableTerminal(80, 24)
	t.Cleanup(pm.KillAll)

	bt := NewBashTool(BashToolConfig{ProcessManager: pm})
	bt.foregroundWindow = 5 * time.Second

	ctx := wdctx.WithDir(context.Background(), dir)
	raw, err := bt.ExecuteContext(ctx, `{"command":"git log --oneline"}`)
	require.NoError(t, err)

	var res BashResult
	require.NoError(t, json.Unmarshal([]byte(raw), &res))
	require.Equal(t, 0, res.ExitCode)
	require.False(t, res.Backgrounded, "git log must not hang in pager and auto-background")
	require.Contains(t, res.Stdout, "commit-1")
	require.Contains(t, res.Stdout, "commit-35")
}
