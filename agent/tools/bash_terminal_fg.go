package tools

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/monsterxx03/tachi/agent/wdctx"
	"github.com/monsterxx03/tachi/pkg/termvt"
)

const (
	// fgExposeDelay is how long a foreground terminal runs quietly before
	// appearing in the UI's terminal list. Fast commands finish before this
	// and never clutter the terminal tabs; prompts waiting for input bypass
	// this delay immediately.
	fgExposeDelay = 1500 * time.Millisecond

	// fgWaitCheckInterval polls whether a foreground terminal that hit its
	// normal window is still waiting for interactive user input.
	fgWaitCheckInterval = 250 * time.Millisecond
)

// fgTerminal tracks an in-flight foreground command running in a live PTY so
// the UI can observe progress (after fgExposeDelay) or take over immediately
// when the command waits for interactive input (password, confirmation, menu).
type fgTerminal struct {
	name        string
	command     string
	startedAt   time.Time
	sess        *termvt.Session
	exposed     atomic.Bool
	privacy     atomic.Bool
	answerMu    sync.Mutex
	answerPlain string
	answerAt    time.Time
}

func (f *fgTerminal) markAnswered() {
	plain := ""
	if raw, err := f.sess.Snapshot(); err == nil {
		plain = strings.TrimSpace(raw.Plain)
	}
	f.answerMu.Lock()
	f.answerPlain = plain
	f.answerAt = time.Now()
	f.answerMu.Unlock()
}

func (f *fgTerminal) evalInputState(rawEchoOff bool, plain string) (echoOff, waiting bool, reason string) {
	f.answerMu.Lock()
	ansPlain := f.answerPlain
	ansAt := f.answerAt
	trimmed := strings.TrimSpace(plain)
	if ansPlain != "" && trimmed != ansPlain {
		f.answerPlain = ""
		f.answerAt = time.Time{}
		ansPlain = ""
		ansAt = time.Time{}
	}
	f.answerMu.Unlock()

	return evalAnsweredPrompt(rawEchoOff, trimmed, ansPlain, ansAt)
}

func (f *fgTerminal) snapshot() *TerminalSnapshot {
	raw, err := f.sess.Snapshot()
	if err != nil {
		return nil
	}
	var echoOff, waiting bool
	var reason string
	if raw.Running {
		echoOff, waiting, reason = f.evalInputState(raw.EchoOff, raw.Plain)
	}
	return &TerminalSnapshot{
		Name:           f.name,
		Command:        f.command,
		Status:         ProcessRunning,
		Running:        raw.Running,
		Interactive:    raw.Running,
		ExitCode:       raw.ExitCode,
		StartedAt:      f.startedAt.Format(time.RFC3339),
		Title:          raw.Title,
		Foreground:     raw.Foreground,
		Cols:           raw.Cols,
		Rows:           raw.Rows,
		CursorX:        raw.Cursor.X,
		CursorY:        raw.Cursor.Y,
		CursorVisible:  raw.Running && raw.Cursor.Visible,
		ScrollbackRows: raw.ScrollbackRows,
		Plain:          raw.Plain,
		HTML:           raw.HTML,
		EchoOff:        echoOff,
		Privacy:        f.privacy.Load(),
		WaitingInput:   waiting,
		WaitingReason:  reason,
	}
}

func (f *fgTerminal) entry() TerminalEntry {
	var echoOff, waiting bool
	var reason, title, fg string
	if raw, err := f.sess.Snapshot(); err == nil && raw.Running {
		echoOff, waiting, reason = f.evalInputState(raw.EchoOff, raw.Plain)
		title = raw.Title
		fg = raw.Foreground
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
		Privacy:       f.privacy.Load(),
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
	var fgReady sync.Once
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
			if snap := fg.snapshot(); snap != nil && snap.WaitingInput {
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
	}
	pm.fgTerms.Store(fgName, fg)
	fgReady.Do(func() { close(readyCh) })

	// Expose slow foreground commands after fgExposeDelay so the user can watch
	// live progress even before the 15s auto-background threshold.
	exposeTimer := time.AfterFunc(fgExposeDelay, func() {
		if _, alive := pm.fgTerms.Load(fgName); !alive {
			return
		}
		if fg.exposed.CompareAndSwap(false, true) {
			pm.emitTerminalOutputNow(fgName)
		}
	})
	defer exposeTimer.Stop()

	finishForeground := func(exitCode int, waitErr error) (string, error) {
		exposeTimer.Stop()
		snap := fg.snapshot()
		plain := ""
		if snap != nil {
			plain = snap.Plain
		}
		wasExposed := fg.exposed.Load()
		privacyOn := fg.privacy.Load()

		pm.fgTerms.Delete(fgName)

		if wasExposed && snap != nil {
			snap.Running = false
			snap.Interactive = false
			snap.EchoOff = false
			snap.WaitingInput = false
			snap.WaitingReason = ""
			snap.ExitCode = exitCode
			snap.Status = ProcessExited
			if waitErr != nil && exitCode < 0 {
				snap.Status = ProcessError
			}
			snap.FinishedAt = time.Now().Format(time.RFC3339)
			pm.archiveTerminal(snap)
			pm.emitTerminalOutputNow(fgName)
		}
		_ = sess.Close()

		if privacyOn {
			plain = privacyRedactedNotice
		}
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
			exposeTimer.Stop()
			snap := fg.snapshot()
			plain := ""
			if snap != nil {
				plain = snap.Plain
			}
			wasExposed := fg.exposed.Load()
			privacyOn := fg.privacy.Load()
			pm.fgTerms.Delete(fgName)
			if wasExposed && snap != nil {
				snap.Running = false
				snap.Interactive = false
				snap.EchoOff = false
				snap.WaitingInput = false
				snap.WaitingReason = ""
				snap.Status = ProcessKilled
				snap.ExitCode = -1
				snap.FinishedAt = time.Now().Format(time.RFC3339)
				pm.archiveTerminal(snap)
				pm.emitTerminalOutputNow(fgName)
			}
			_ = sess.Close()
			if privacyOn {
				plain = privacyRedactedNotice
			}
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
			if snap := fg.snapshot(); snap != nil && snap.WaitingInput {
				if fg.exposed.CompareAndSwap(false, true) {
					pm.emitTerminalOutputNow(fgName)
				}
				windowTimer.Reset(fgWaitCheckInterval)
				continue
			}

			// Promote the exact same live PTY session to a managed background process.
			exposeTimer.Stop()
			snap := fg.snapshot()
			stdout := ""
			if snap != nil {
				stdout = snap.Plain
			}
			if fg.privacy.Load() {
				stdout = privacyRedactedNotice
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
