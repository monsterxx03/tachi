package tools

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/monsterxx03/tachi/agent/wdctx"
	"github.com/monsterxx03/tachi/pkg/termvt"
)

const (
	// fgExposeDelay is how long a foreground terminal runs quietly before
	// appearing in the UI's terminal list. Fast commands finish before this
	// and never clutter the terminal tabs; prompts waiting for input bypass
	// this delay immediately. A slow command that finishes on its own is removed
	// from the list again — only one the user had to step in for (waiting for
	// input) keeps its last screen as a tab.
	fgExposeDelay = 1500 * time.Millisecond

	// fgWaitCheckInterval polls whether a foreground terminal that hit its
	// normal window is still waiting for interactive user input.
	fgWaitCheckInterval = 250 * time.Millisecond
)

// fgTerminal tracks an in-flight foreground command running in a live PTY so
// the UI can observe progress (after fgExposeDelay) or take over immediately
// when the command waits for interactive input (password, confirmation, menu).
type fgTerminal struct {
	name      string
	command   string
	startedAt time.Time
	sess      *termvt.Session
	state     *termPromptState
	exposed   atomic.Bool
	// waitedInput is set once the command stops for human input (password,
	// confirmation, ...). Such a command keeps its last screen as a tab after
	// it finishes; one that merely ran past fgExposeDelay does not.
	waitedInput atomic.Bool
}

func (f *fgTerminal) isWaitingInput() bool {
	st, err := f.sess.LiveState()
	if err != nil || !st.Running {
		return false
	}
	_, waiting, _ := f.state.evalInputState(st.EchoOff, st.Plain)
	return waiting
}

func (f *fgTerminal) snapshot() *TerminalSnapshot {
	raw, err := f.sess.Snapshot()
	if err != nil {
		return nil
	}
	return buildTerminalSnapshot(f.name, f.command, f.startedAt, raw, ProcessRunning, raw.ExitCode, true, f.state, time.Time{})
}

func (f *fgTerminal) entry() TerminalEntry {
	var echoOff, waiting bool
	var reason, title, fg string
	if st, err := f.sess.LiveState(); err == nil && st.Running {
		echoOff, waiting, reason = f.state.evalInputState(st.EchoOff, st.Plain)
		title = st.Title
		fg = st.Foreground
	}
	return TerminalEntry{
		Name:          f.name,
		Command:       f.command,
		Status:        ProcessRunning,
		Running:       true,
		Interactive:   true,
		StartedAt:     f.startedAt.Format(time.RFC3339),
		Title:         title,
		Foreground:    fg,
		EchoOff:       echoOff,
		Privacy:       f.state.privacy.Load(),
		WaitingInput:  waiting,
		WaitingReason: reason,
	}
}

// executeForegroundTerminal runs a foreground bash command inside a live
// libghostty-vt PTY when ProcessManager has terminal mode enabled (Desktop GUI
// and TUI). Fast commands complete silently; interactive prompts expose
// immediately for user takeover; long-running commands promote seamlessly into
// background processes while keeping the exact same live PTY.
func (t *BashTool) executeForegroundTerminal(ctx context.Context, a *bashArgs, window time.Duration) (string, error) {
	pm := t.processManager
	_, cols, rows := pm.terminalConfig()
	if cols == 0 {
		cols = defaultTermCols
	}
	if rows == 0 {
		rows = defaultTermRows
	}

	fgName := fmt.Sprintf("bash-%d", time.Now().UnixNano())
	startedAt := time.Now()

	var fg *fgTerminal
	readyCh := make(chan struct{})

	sess, err := termvt.Start(context.Background(), termvt.StartOptions{
		Command:      "bash",
		Args:         []string{"-c", a.Command},
		Dir:          wdctx.Dir(ctx),
		Env:          os.Environ(),
		Cols:         cols,
		Rows:         rows,
		DisablePager: true,
		OnUpdate: func() {
			<-readyCh
			if fg == nil {
				return
			}
			if fg.exposed.Load() {
				pm.scheduleTerminalOutput(fgName)
				return
			}
			// Expose immediately as soon as the command waits for user input
			// (e.g. sudo password, yes/no prompt, interactive selector).
			if fg.isWaitingInput() {
				fg.waitedInput.Store(true)
				if fg.exposed.CompareAndSwap(false, true) {
					pm.emitTerminalOutputNow(fgName)
				}
			}
		},
	})
	if err != nil {
		return "", fmt.Errorf("failed to execute command: %w", err)
	}

	fg = &fgTerminal{
		name:      fgName,
		command:   a.Command,
		startedAt: startedAt,
		sess:      sess,
		state:     &termPromptState{},
	}
	pm.fgTerms.Store(fgName, fg)
	close(readyCh)

	// Expose slow foreground commands after fgExposeDelay so the user can watch
	// live progress even before the 15s auto-background threshold.
	exposeDelay := t.foregroundExposeDelay
	if exposeDelay <= 0 {
		exposeDelay = fgExposeDelay
	}
	exposeTimer := time.AfterFunc(exposeDelay, func() {
		if _, alive := pm.fgTerms.Load(fgName); !alive {
			return
		}
		if fg.exposed.CompareAndSwap(false, true) {
			pm.emitTerminalOutputNow(fgName)
		}
	})
	defer exposeTimer.Stop()

	archiveAndClose := func(status ProcessStatus, exitCode int) string {
		exposeTimer.Stop()
		snap := fg.snapshot()
		plain := ""
		if snap != nil {
			plain = snap.Plain
		}
		wasExposed := fg.exposed.Load()
		privacyOn := fg.state.privacy.Load()

		pm.fgTerms.Delete(fgName)

		if wasExposed && snap != nil {
			snap.Running = false
			snap.Interactive = false
			snap.EchoOff = false
			snap.WaitingInput = false
			snap.WaitingReason = ""
			snap.ExitCode = exitCode
			snap.Status = status
			snap.FinishedAt = time.Now().Format(time.RFC3339)
			// Only a command the user had to step in for keeps its last screen as
			// a tab. One that merely ran past the expose delay disappears when it
			// finishes — otherwise every slow build or install leaves a dead tab
			// behind and the strip fills up.
			if fg.waitedInput.Load() {
				pm.archiveTerminal(snap)
			}
			pm.emitTerminalOutputNow(fgName)
		}
		_ = sess.Close()

		if privacyOn {
			return privacyRedactedNotice
		}
		return plain
	}

	finishForeground := func(exitCode int, waitErr error) (string, error) {
		plain := archiveAndClose(exitStatusFromErr(waitErr), exitCode)
		result := BashResult{
			Stdout:   strings.TrimRight(plain, "\n"),
			ExitCode: exitCode,
		}
		if result.Stdout != "" {
			result.Stdout += "\n"
		}
		t.spillOversized(&result)
		return marshalResult(result)
	}

	windowTimer := time.NewTimer(window)
	defer windowTimer.Stop()

	for {
		select {
		case <-sess.Done():
			code, waitErr := sess.Wait()
			return finishForeground(code, waitErr)

		case <-ctx.Done():
			plain := archiveAndClose(ProcessKilled, -1)
			result := BashResult{
				Stdout:      plain,
				Stderr:      fmt.Sprintf("Command interrupted: %v", ctx.Err()),
				ExitCode:    -1,
				Interrupted: true,
			}
			t.spillOversized(&result)
			return marshalResult(result)

		case <-windowTimer.C:
			// Drain exit first so a command finishing right on the boundary is not
			// misreported as backgrounded.
			select {
			case <-sess.Done():
				code, waitErr := sess.Wait()
				return finishForeground(code, waitErr)
			default:
			}
			// If the command is actively waiting for human input (password, confirmation),
			// keep it in the foreground so the user can finish typing without breaking the turn.
			if fg.isWaitingInput() {
				fg.waitedInput.Store(true)
				if fg.exposed.CompareAndSwap(false, true) {
					pm.emitTerminalOutputNow(fgName)
				}
				windowTimer.Reset(fgWaitCheckInterval)
				continue
			}

			// Promote the exact same live PTY session to a managed background process.
			exposeTimer.Stop()
			stdout := ""
			if fg.state.privacy.Load() {
				stdout = privacyRedactedNotice
			} else if st, err := fg.sess.LiveState(); err == nil {
				stdout = st.Plain
			}
			if err := pm.adoptLiveTerminal(fg, LogicalConversation(ctx)); err != nil {
				pm.fgTerms.Delete(fgName)
				_ = sess.Close()
				return "", fmt.Errorf("failed to background command: %w", err)
			}
			result := BashResult{
				Stdout: stdout,
				Stderr: fmt.Sprintf("Command still running after %s — continuing in background as %q. "+
					"Its result will be reported to you automatically when it finishes, so continue with other work or end your turn; "+
					"use wait_name only if you need it before you can continue, list_bg to check progress, or stop_name to terminate.", window, fgName),
				ExitCode:     0,
				Backgrounded: true,
				BgName:       fgName,
			}
			t.spillOversized(&result)
			return marshalResult(result)
		}
	}
}
