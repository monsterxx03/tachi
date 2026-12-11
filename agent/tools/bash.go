package tools

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	acp "github.com/coder/acp-go-sdk"
	"github.com/monsterxx03/tachi/agent/acpctx"
	"github.com/monsterxx03/tachi/agent/wdctx"
	"github.com/monsterxx03/tachi/pkg/container"
	"github.com/monsterxx03/tachi/pkg/fileutil"
)

const (
	maxOutputSize = 1 << 20 // 1MB

	// defaultForegroundWindow is how long a foreground command may run before
	// it is automatically moved to the background (see BashTool).
	defaultForegroundWindow = 15 * time.Second

	// defaultWaitStep bounds ONE `wait_name` call — what the model sets no
	// `timeout` is capped to, and a larger `timeout` cannot widen it. Waiting
	// is done in steps so the turn regains control every step at worst: a
	// single call blocked on a model-chosen bound of minutes would leave the
	// screen silent with no output and no way to change plan, while a step
	// returns the process's output and lets the model wait again. Matches the
	// foreground window so "how long may one call block" has one answer.
	defaultWaitStep = 15 * time.Second

	// maxWindowMs is the largest `timeout` value the schema accepts — a
	// foreground window. A wait step is capped at defaultWaitStep instead, so
	// a larger value here only narrows nothing.
	maxWindowMs = 600_000

	// drainTimeout bounds waiting for a killed process to exit. SIGKILL
	// cannot terminate D-state (uninterruptible sleep) processes, so an
	// unbounded wait could hang the tool call forever.
	drainTimeout = 5 * time.Second
)

type BashResult struct {
	Stdout       string `json:"stdout,omitempty"`
	Stderr       string `json:"stderr,omitempty"`
	ExitCode     int    `json:"exitCode"`
	Interrupted  bool   `json:"interrupted,omitempty"`
	Truncated    bool   `json:"truncated,omitempty"`
	Backgrounded bool   `json:"backgrounded,omitempty"`
	BgName       string `json:"bgName,omitempty"`
}

type bashArgs struct {
	Command    string `json:"command"`
	Timeout    *int   `json:"timeout,omitempty"`
	Background bool   `json:"background,omitempty"`
	BgName     string `json:"bg_name,omitempty"`
	StopName   string `json:"stop_name,omitempty"`
	ListBg     bool   `json:"list_bg,omitempty"`
	WaitName   string `json:"wait_name,omitempty"`
}

// bashWaitResult is the `wait_name` payload: the waited-on process's snapshot
// plus WHY the wait returned. The snapshot alone cannot say it — a wait can end
// with the process still running (bound elapsed, or the turn was cancelled).
// backgroundStart is what `background: true` returns: the process snapshot plus
// what to do next. The snapshot type itself stays free of guidance — list_bg and
// stop_name return it too, and repeating the same sentence in each would be noise.
type backgroundStart struct {
	ManagedProcessInfo
	Note string `json:"note,omitempty"`
}

type bashWaitResult struct {
	ManagedProcessInfo
	WaitedMs     int64  `json:"waitedMs"`
	StillRunning bool   `json:"stillRunning,omitempty"`
	Note         string `json:"note,omitempty"`
}

type BashTool struct {
	processManager *ProcessManager
	resultBaseDir  string // dir for oversized output files (default: ~/.tachi/tool_results)
	maxResultChars int    // max runes of output returned to the LLM; 0 = no spill (1MB buffer cap still applies)

	// foregroundWindow is how long a foreground command may run before being
	// automatically moved to the background. 0 = defaultForegroundWindow.
	// Exposed as a field for tests.
	foregroundWindow time.Duration

	// waitStep caps one `wait_name` call. 0 = defaultWaitStep. Exposed as a
	// field for tests — a bounded step must be observable without waiting
	// the real fifteen seconds.
	waitStep time.Duration

	// acpMode routes execution through the ACP client's terminal API
	// (terminal/create + wait_for_exit + kill + release) when a connection is
	// available, instead of running the command locally. Enabled only for ACP
	// sessions whose client declares the terminal capability; other entry
	// modes (tui/channel/-p) keep the local implementation.
	acpMode bool
}

// SetACPMode enables ACP terminal delegation. In ACP mode ExecuteContext
// executes commands via the client's terminal API (real-time output in the
// editor) instead of locally. The permission policy (checkBashPermission) is
// unaffected — it gates on the tool name, not the execution backend.
func (t *BashTool) SetACPMode(v bool) { t.acpMode = v }

// BashToolConfig carries the tool's construction options.
type BashToolConfig struct {
	ProcessManager *ProcessManager
	ResultBaseDir  string // Dir for oversized output files (e.g. config tool_result.file_dir)
	MaxResultChars int    // Max runes of output passed to the LLM; 0 = no limit
}

// NewBashTool creates a BashTool with an optional ProcessManager for
// background process support. Pass nil to disable background operations.
// ResultBaseDir/MaxResultChars enable the oversized-output spill (same
// policy as WebFetch); when MaxResultChars <= 0 or ResultBaseDir is empty,
// outputs are only bounded by the 1MB buffer cap.
func NewBashTool(cfg BashToolConfig) *BashTool {
	return &BashTool{
		processManager: cfg.ProcessManager,
		resultBaseDir:  cfg.ResultBaseDir,
		maxResultChars: cfg.MaxResultChars,
	}
}

func (t BashTool) Name() string { return ToolNameBash }

// waitStepOrDefault is the cap on ONE wait_name call: the test override when
// set, defaultWaitStep otherwise.
func (t BashTool) waitStepOrDefault() time.Duration {
	if t.waitStep > 0 {
		return t.waitStep
	}
	return defaultWaitStep
}

func (t *BashTool) Description() string {
	desc := "Executes a shell command and returns its output. " +
		"Each command starts in the workspace directory (cd does not persist across separate calls). " +
		"Use for running build commands, tests, git operations, and other shell tasks. " +
		// Only the rule that is Bash's own; WHY ReadFile is better (paging,
		// images) is stated once, in ReadFile's own description.
		"To read a file, prefer " + ToolNameRead + " — reach for a shell reader only when the " +
		"content has to be transformed in a pipeline, or when many files are read at once. "
	if t.processManager != nil && !t.acpMode {
		desc += "Commands still running after the foreground window (~15s, or the timeout value if shorter) " +
			"are automatically moved to the background. **A background process that ends on its own is " +
			"reported to you automatically when it finishes — continue with other work or end your turn " +
			"instead of polling; pass `wait_name` only when you cannot do anything else until that result " +
			"arrives.** To manage them, call this tool again with the `list_bg` parameter set to true " +
			"(lists running background processes) or the `stop_name` parameter set to the process name " +
			"(stops one). `list_bg` and `stop_name` are JSON parameters of this tool — not shell commands. " +
			"Never wait with a shell `sleep`, which is itself a foreground command and gets backgrounded too."
	}
	return desc
}
func (t *BashTool) Properties() map[string]PropertySchema {
	// ACP terminal mode: the command runs client-side and the client owns the
	// process lifecycle — there is no local backgrounding. The timeout is a
	// hard kill deadline and may WIDEN the default window, so long-running
	// commands (builds/tests) must set it explicitly. Background management
	// params are dropped entirely.
	timeoutDesc := "Hard kill deadline in milliseconds — the command is killed after this duration (default 15000, max 600000). Set it explicitly for long-running builds/tests."
	if !t.acpMode {
		timeoutDesc = fmt.Sprintf("Foreground window in milliseconds — commands still running after it are moved to the background (default %d, max %d). With wait_name it bounds ONE wait step instead (default %d, and only a SMALLER value shortens it): waiting is done in steps, so a wait that ends while the process is still running returns its output and you can wait again.",
			defaultForegroundWindow.Milliseconds(), maxWindowMs, defaultWaitStep.Milliseconds())
		if t.processManager == nil {
			timeoutDesc = fmt.Sprintf("Optional timeout in milliseconds before the command is killed (max %d)", maxWindowMs)
		}
	}
	props := map[string]PropertySchema{
		"command": {Type: "string", Description: "The bash command to execute"},
		"timeout": {Type: "integer", Description: timeoutDesc, Minimum: new(1.0), Maximum: new(float64(maxWindowMs)), Default: int(defaultForegroundWindow.Milliseconds())},
	}
	if !t.acpMode {
		props["background"] = PropertySchema{Type: "boolean", Description: "Set true to run this command in the background. Requires bg_name."}
		props["bg_name"] = PropertySchema{Type: "string", Description: "A unique name for this background process. Required when background=true. Reference this name later via the stop_name parameter."}
		props["stop_name"] = PropertySchema{Type: "string", Description: "When set, stops the background process with this bg_name instead of executing a command. This is a JSON parameter of this tool, not a shell command."}
		props["list_bg"] = PropertySchema{Type: "boolean", Description: "When set to true, lists all running background processes instead of executing a command. This is a JSON parameter of this tool, not a shell command."}
		props["wait_name"] = PropertySchema{Type: "string", Description: fmt.Sprintf("When set, waits for the background process with this bg_name for at most one step (%dms) and returns its status and recent output. When the process is still running at the end of the step the result carries stillRunning — call wait_name again to keep waiting. Do NOT wait with a shell `sleep`: it is a foreground command of its own and gets backgrounded too.", defaultWaitStep.Milliseconds())}
	}
	return props
}
func (t BashTool) Required() []string { return []string{"command"} }

// RequiredFor implements ArgRequirements: `list_bg`, `stop_name` and `wait_name` are
// CONTROL calls that carry no command at all — executeLocal answers them before it ever reads
// a.Command — so the flat required list would refuse the very calls the description invites
// ("call this tool again with the list_bg parameter set to true"). Everything else,
// `background: true` included (it is the shape that STARTS a process), still needs a command.
//
// Required() above deliberately keeps advertising `command` to the model: the schema rides in
// every request, and a tool-list change invalidates each session's prompt prefix, so the
// relaxation belongs to the validator alone. A model that sends a command next to list_bg /
// stop_name / wait_name is served exactly the same way it always was.
func (t BashTool) RequiredFor(argMap map[string]any) []string {
	if listBg, _ := argMap["list_bg"].(bool); listBg {
		return nil
	}
	if stopName, _ := argMap["stop_name"].(string); stopName != "" {
		return nil
	}
	if waitName, _ := argMap["wait_name"].(string); waitName != "" {
		return nil
	}
	return t.Required()
}

func (t BashTool) Parallel() bool { return false }

func (t BashTool) ExecuteContext(ctx context.Context, args string) (string, error) {
	var a bashArgs
	if err := parseArgs(args, &a); err != nil {
		return "", err
	}

	// ACP terminal delegation: execute via the client's terminal API so the
	// editor shows real-time output. Only active when the session enabled ACP
	// mode AND a connection is present (defensive — a stray flag without a
	// connection falls back to local execution below).
	if t.acpMode {
		// Background management belongs to local execution (ProcessManager).
		// Terminal mode has no such concept — the client owns the process
		// lifecycle — so reject these params explicitly instead of silently
		// ignoring them (the schema already omits them, but models may reuse
		// local-mode habits from other sessions).
		if a.Background || a.ListBg || a.StopName != "" || a.BgName != "" || a.WaitName != "" {
			return "", fmt.Errorf("background process management is not supported in ACP terminal mode")
		}
		if conn := acpctx.Conn(ctx); conn != nil {
			return t.executeTerminal(ctx, conn, &a)
		}
	}

	return t.executeLocal(ctx, &a)
}

// executeLocal runs the command on the local machine. This is the original
// BashTool behavior, used by every entry mode (tui/channel/-p) and by ACP
// sessions whose client does not declare the terminal capability.
func (t BashTool) executeLocal(ctx context.Context, a *bashArgs) (string, error) {
	pm := t.processManager

	// Resolved once for every branch: the control calls below (list_bg,
	// stop_name, wait_name) do not need it, but Start/Wait and the foreground
	// path do, and a nil context there would be a latent panic.
	if ctx == nil {
		ctx = context.Background()
	}

	// list_bg: list background processes belonging to this conversation
	if a.ListBg {
		if pm == nil {
			return "", fmt.Errorf("background process management is not available (no ProcessManager configured)")
		}
		list := pm.ListFor(LogicalConversation(ctx))
		return marshalResult(list)
	}

	// wait_name: observe a background process for at most one step, returning
	// whether it finished. This is the alternative to a shell `sleep`: a sleep
	// is itself a foreground command, so it too gets backgrounded at the
	// window — leaving a stray process behind on every poll.
	//
	// The wait is a STEP, not a bound the model picks: a larger `timeout` is
	// capped at the step, a smaller one shortens it. Waiting out a model-chosen
	// bound of minutes in one call would hold the turn silent that long, with
	// nothing on screen and no point at which to change plan.
	if a.WaitName != "" {
		if pm == nil {
			return "", fmt.Errorf("background process management is not available (no ProcessManager configured)")
		}
		bound := t.waitStepOrDefault()
		if a.Timeout != nil && *a.Timeout > 0 {
			if d := time.Duration(*a.Timeout) * time.Millisecond; d < bound {
				bound = d
			}
		}
		start := time.Now()
		info, stillRunning, err := pm.Wait(ctx, a.WaitName, bound)
		if info == nil {
			// No snapshot means the name is not tracked — Wait pairs that with
			// its own "not found" error, which is widened here with what the
			// model should do about it.
			return "", fmt.Errorf("%v — it may have finished already (finished background tasks are reported to you automatically) or been stopped; list_bg shows what is still running", err)
		}
		result := bashWaitResult{
			ManagedProcessInfo: *info,
			WaitedMs:           time.Since(start).Milliseconds(),
			StillRunning:       stillRunning,
		}
		switch {
		case err != nil: // cancelled mid-wait — report the snapshot, not an error
			result.Note = fmt.Sprintf("Wait cancelled: %v", err)
		case stillRunning:
			result.Note = fmt.Sprintf("Still running after %s — its result will be reported to you automatically when it finishes, so you can do other work instead of waiting. To keep waiting anyway, call wait_name again; list_bg shows its output, stop_name terminates it. If it is meant to keep running (a server), stop waiting for it.", bound)
		}
		return marshalResult(result)
	}

	// stop_name: stop a background process by name
	if a.StopName != "" {
		if pm == nil {
			return "", fmt.Errorf("background process management is not available (no ProcessManager configured)")
		}
		info, err := pm.Stop(a.StopName)
		if err != nil {
			return "", err
		}
		return marshalResult(info)
	}

	// background: start a background process
	if a.Background {
		if pm == nil {
			return "", fmt.Errorf("background process management is not available (no ProcessManager configured)")
		}
		if a.Command == "" {
			return "", fmt.Errorf("command is required for background mode")
		}
		if a.BgName == "" {
			return "", fmt.Errorf("bg_name is required for background mode")
		}
		info, err := pm.Start(ctx, a.BgName, a.Command)
		if err != nil {
			return "", err
		}
		// The raw snapshot says nothing about what to do next, and a model that is
		// not told will poll. The report is automatic; waiting is the exception.
		return marshalResult(backgroundStart{
			ManagedProcessInfo: *info,
			Note: "Running in the background. Its result will be reported to you automatically when it finishes, " +
				"so continue with other work or end your turn; use wait_name only if you need it before you can continue.",
		})
	}

	// Default: foreground execution.
	if a.Command == "" {
		return "", fmt.Errorf("command is required")
	}

	// Foreground window: a command still running after this is automatically
	// moved to the background (managed via list_bg/stop_name) instead of
	// being killed — long builds/tests keep producing output the model can
	// inspect. The optional timeout narrows the window; it is no longer a
	// hard kill.
	window := t.foregroundWindow
	if window <= 0 {
		window = defaultForegroundWindow
	}
	if a.Timeout != nil {
		d := time.Duration(*a.Timeout) * time.Millisecond
		maxWin := time.Duration(maxWindowMs) * time.Millisecond
		if t.processManager == nil {
			// Legacy hard-kill mode (no backgrounding): allow timeout up to maxWindowMs.
			if d > 0 {
				if d > maxWin {
					d = maxWin
				}
				window = d
			}
		} else if d > 0 && d < window {
			window = d
		}
	}

	// Command runs detached from any tool-call deadline: cancellation is
	// handled via the select below (window / ctx.Done), and an adopted
	// background process must survive the turn.
	cmd := exec.Command("bash", "-c", a.Command)
	cmd.Dir = wdctx.Dir(ctx)
	// The askpass helper rides along so a command that needs a password can raise a dialog:
	// with no controlling terminal, SUDO_ASKPASS is the only way sudo can ask (askpass.go).
	cmd.Env = bashEnv()

	// Process group isolation: kill -pgid terminates the entire process tree
	// (bash + all children like python/wget/curl). Without this, killing
	// only the immediate bash process leaves orphan children running.
	//
	// Setsid creates a new session, detaching from the parent's controlling
	// terminal (/dev/tty). This prevents interactive commands (sudo, pass,
	// ssh -t, etc.) from hanging by reading the TUI's terminal directly.
	// Without Setsid, the child inherits the parent's controlling terminal
	// even when stdin is /dev/null, causing hangs when programs open /dev/tty.
	//
	// sudo is the one of those that still has a way in: with no terminal it asks
	// through SUDO_ASKPASS, which the env above supplies (askpass.go). pass and
	// ssh -t have no such helper and simply fail — granting them a TTY instead
	// would put the hang back.
	//
	// Setsid alone also makes the child a process group leader (PGID = PID),
	// so -PID process group kill still works — no separate Setpgid needed.
	// macOS cannot use both Setsid+Setpgid (setsid() fails if already PG leader).
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}

	// RingBuf captures output for both the foreground return and (on
	// auto-background) the managed process's recent-output view. Capacity
	// mirrors the previous 1MB buffer cap.
	stdoutBuf := container.NewRingBuf(maxOutputSize + 256)
	stderrBuf := container.NewRingBuf(maxOutputSize + 256)
	cmd.Stdout = stdoutBuf
	cmd.Stderr = stderrBuf

	start := time.Now()
	if err := cmd.Start(); err != nil {
		return "", fmt.Errorf("failed to execute command: %w", err)
	}

	// handoffMu synchronizes auto-background adoption with process exit so
	// mp.recordExit is invoked by exactly one side (either the wait goroutine
	// if adopted before exit, or the caller if the process already exited).
	// The wait goroutine remains the sole caller of cmd.Wait().
	var (
		handoffMu sync.Mutex
		exited    bool
		exitErr   error
		adoptedMP *ManagedProcess
	)
	waitCh := make(chan error, 1)
	go func() {
		err := cmd.Wait()
		handoffMu.Lock()
		exited = true
		exitErr = err
		mp := adoptedMP
		handoffMu.Unlock()
		if mp != nil {
			mp.recordExit(err)
		}
		waitCh <- err
	}()

	// finish renders the completed-command result (shared by the exit branch
	// and the boundary drains in the window/cancel branches).
	finish := func(err error) (string, error) {
		result := BashResult{}
		if err != nil {
			if exitErr, ok := err.(*exec.ExitError); ok {
				result.ExitCode = exitErr.ExitCode()
			} else {
				return "", fmt.Errorf("failed to execute command: %w", err)
			}
		}
		result.Stdout, result.Truncated = formatRingOutput(stdoutBuf)
		stderrStr, stderrTruncated := formatRingOutput(stderrBuf)
		result.Stderr = stderrStr
		result.Truncated = result.Truncated || stderrTruncated
		t.spillOversized(&result)
		return marshalResult(result)
	}

	// killAndDrain kills the process group and waits (bounded) for exit.
	killAndDrain := func() {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		select {
		case err := <-waitCh:
			// 已经被 SIGKILL：这次 wait 的错误没有可做的事，收下只为把它排空。
			_ = err
		case <-time.After(drainTimeout):
		}
	}

	// interrupted renders the killed-command result (shared by the legacy
	// timeout and cancel branches).
	interrupted := func(reason string) (string, error) {
		stdout, _ := formatRingOutput(stdoutBuf)
		result := BashResult{
			Stdout:      stdout,
			Stderr:      reason,
			ExitCode:    -1,
			Interrupted: true,
		}
		t.spillOversized(&result)
		return marshalResult(result)
	}

	select {
	case err := <-waitCh:
		return finish(err)

	case <-time.After(window):
		// Process may have exited right at the window boundary — drain first
		// so a successful command is not misreported as backgrounded.
		select {
		case err := <-waitCh:
			return finish(err)
		default:
		}
		// A cancelled turn must not background the command.
		if ctx.Err() != nil {
			killAndDrain()
			return interrupted(fmt.Sprintf("Command interrupted: %v", ctx.Err()))
		}
		if t.processManager != nil {
			bgName := fmt.Sprintf("bash-%d", time.Now().UnixNano())
			mp, err := t.processManager.Adopt(bgName, a.Command, cmd, start, stdoutBuf, stderrBuf, LogicalConversation(ctx))
			if err != nil {
				// Registration failed (name collision etc.) — kill to avoid
				// leaking a detached process.
				killAndDrain()
				return "", fmt.Errorf("failed to background command: %w", err)
			}
			// Handoff under handoffMu: exactly one side calls mp.recordExit, even
			// if the process exited right between the drain above and Adopt.
			handoffMu.Lock()
			adoptedMP = mp
			alreadyExited := exited
			doneErr := exitErr
			handoffMu.Unlock()
			if alreadyExited {
				mp.recordExit(doneErr)
			}
			stdout, _ := formatRingOutput(stdoutBuf)
			result := BashResult{
				Stdout: stdout,
				Stderr: fmt.Sprintf("Command still running after %s — continuing in background as %q. "+
					"Its result will be reported to you automatically when it finishes, so continue with other work or end your turn; "+
					"use wait_name only if you need it before you can continue, list_bg to check progress, or stop_name to terminate.", window, bgName),
				// Backgrounded commands have no exit code yet — 0 avoids
				// -1 being read as a crash/failure.
				ExitCode:     0,
				Backgrounded: true,
				BgName:       bgName,
			}
			t.spillOversized(&result)
			return marshalResult(result)
		}

		// No ProcessManager — legacy behavior: kill and report the timeout.
		killAndDrain()
		return interrupted(fmt.Sprintf("Command timed out after %s", window))

	case <-ctx.Done():
		// Process may have exited right at the cancel boundary — drain first.
		select {
		case err := <-waitCh:
			return finish(err)
		default:
		}
		killAndDrain()
		return interrupted(fmt.Sprintf("Command interrupted: %v", ctx.Err()))
	}
}

// terminalConn abstracts the ACP client-side terminal API subset used by
// executeTerminal, so the terminal path can be unit-tested with a fake.
// *acp.AgentSideConnection satisfies it.
type terminalConn interface {
	CreateTerminal(ctx context.Context, req acp.CreateTerminalRequest) (acp.CreateTerminalResponse, error)
	KillTerminal(ctx context.Context, req acp.KillTerminalRequest) (acp.KillTerminalResponse, error)
	TerminalOutput(ctx context.Context, req acp.TerminalOutputRequest) (acp.TerminalOutputResponse, error)
	ReleaseTerminal(ctx context.Context, req acp.ReleaseTerminalRequest) (acp.ReleaseTerminalResponse, error)
	WaitForTerminalExit(ctx context.Context, req acp.WaitForTerminalExitRequest) (acp.WaitForTerminalExitResponse, error)
	SessionUpdate(ctx context.Context, n acp.SessionNotification) error
}

// clientCallCtx returns a detached short-lived context for client API calls
// that must survive the run context's cancellation (kill/output during
// interrupt, release). The SDK's waitForResponse sends a $/cancel_request and
// drops the response on ctx cancellation — issuing cleanup calls with the
// already-cancelled run ctx would make them no-ops. A fresh context avoids
// racing our own cleanup against the cancelled run.
func clientCallCtx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 5*time.Second)
}

// executeTerminal runs the command through the ACP client's terminal API:
//
//  1. terminal/create spawns the command in the client environment (async)
//  2. the terminal is embedded in the tool call so the client streams output
//  3. terminal/wait_for_exit races a foreground window (kill on timeout)
//  4. terminal/release frees the client-side terminal on every exit path
//
// The command runs as `bash -c <command>` so the full shell string keeps its
// exact semantics (pipes, &&, redirection), matching local execution. ACP
// terminals expose a single merged output stream — stdout and stderr are
// reported together in BashResult.Stdout.
func (t BashTool) executeTerminal(ctx context.Context, conn terminalConn, a *bashArgs) (string, error) {
	if a.Command == "" {
		return "", fmt.Errorf("command is required")
	}

	sessionID := acpctx.SessionID(ctx)

	// ACP requires an absolute cwd. Session cwds are absolute by contract;
	// resolve defensively so a relative dir never reaches the client. An
	// empty cwd is rejected explicitly rather than silently falling back to
	// the agent process's local directory (wrong semantics on remote setups).
	cwd := wdctx.Dir(ctx)
	if cwd == "" {
		return "", fmt.Errorf("session working directory is not set; cannot run ACP terminal command")
	}
	if !filepath.IsAbs(cwd) {
		if abs, err := filepath.Abs(cwd); err == nil {
			cwd = abs
		}
	}

	createResp, err := conn.CreateTerminal(ctx, acp.CreateTerminalRequest{
		SessionId:       sessionID,
		Command:         "bash",
		Args:            []string{"-c", a.Command},
		Cwd:             &cwd,
		OutputByteLimit: acp.Ptr(maxOutputSize),
	})
	if err != nil {
		return "", fmt.Errorf("ACP terminal create failed: %w", err)
	}
	terminalID := createResp.TerminalId
	if terminalID == "" {
		// Nothing was created client-side — no release needed, but fail fast
		// instead of firing every subsequent request with an empty ID.
		return "", fmt.Errorf("ACP terminal create returned an empty terminalId")
	}

	// Release is mandatory and must survive ctx cancellation, so it runs on a
	// detached short-lived context. The deferred call makes every exit path
	// (normal exit, timeout, cancel, wait error) release exactly once.
	released := false
	release := func() {
		if released {
			return
		}
		released = true
		rctx, cancel := clientCallCtx()
		defer cancel()
		_, _ = conn.ReleaseTerminal(rctx, acp.ReleaseTerminalRequest{
			SessionId:  sessionID,
			TerminalId: terminalID,
		})
	}
	defer release()

	// Embed the terminal in the tool call so the client renders live output
	// inline and keeps it after release. Requires the executor to have
	// injected the tool call ID (tools.WithToolID); without it the terminal
	// still runs and streams in the client's terminal view.
	if toolID := ToolID(ctx); toolID != "" {
		_ = conn.SessionUpdate(ctx, acp.SessionNotification{
			SessionId: sessionID,
			Update: acp.UpdateToolCall(
				acp.ToolCallId(toolID),
				acp.WithUpdateContent([]acp.ToolCallContent{acp.ToolTerminalRef(terminalID)}),
			),
		})
	}

	// Kill deadline: ACP terminal mode has no backgrounding path, so the
	// timeout is a HARD kill deadline. Unlike local mode it may also WIDEN
	// the default window — long-running builds/tests must be able to set
	// timeout=300000 without being killed after the default 15s.
	window := t.foregroundWindow
	if window <= 0 {
		window = defaultForegroundWindow
	}
	if a.Timeout != nil && *a.Timeout > 0 {
		window = time.Duration(*a.Timeout) * time.Millisecond
	}

	// waitCtx bounds the wait_for_exit call: when the run context is
	// cancelled or the timeout fires, waitCancel() releases the goroutine
	// (and the SDK's pending entry) instead of leaving it hung until the
	// client happens to respond.
	waitCtx, waitCancel := context.WithCancel(ctx)
	defer waitCancel()
	waitResp := make(chan acp.WaitForTerminalExitResponse, 1)
	waitErr := make(chan error, 1)
	go func() {
		resp, err := conn.WaitForTerminalExit(waitCtx, acp.WaitForTerminalExitRequest{
			SessionId:  sessionID,
			TerminalId: terminalID,
		})
		if err != nil {
			waitErr <- err
			return
		}
		waitResp <- resp
	}()

	// fetchOutput retrieves the client-side terminal output.
	fetchOutput := func(ctx context.Context) (string, bool) {
		out, err := conn.TerminalOutput(ctx, acp.TerminalOutputRequest{
			SessionId:  sessionID,
			TerminalId: terminalID,
		})
		if err != nil {
			return "", false
		}
		return out.Output, out.Truncated
	}

	// interrupt kills the command and reports the partial output. Shared by
	// the timeout and cancel paths. Kill/output run on detached contexts: the
	// run ctx may already be cancelled here, and the SDK would turn
	// ctx-cancelled calls into no-ops (with a $/cancel_request) — the cleanup
	// must actually reach the client.
	interrupt := func(reason string) (string, error) {
		kctx, kcancel := clientCallCtx()
		_, _ = conn.KillTerminal(kctx, acp.KillTerminalRequest{
			SessionId:  sessionID,
			TerminalId: terminalID,
		})
		kcancel()
		octx, ocancel := clientCallCtx()
		out, truncated := fetchOutput(octx)
		ocancel()
		return marshalResult(BashResult{
			Stdout:      out,
			Stderr:      reason,
			ExitCode:    -1,
			Interrupted: true,
			Truncated:   truncated,
		})
	}

	// timer bounds the kill deadline; Stop() releases its resources as soon
	// as the command exits (a short-lived command would otherwise keep the
	// timer alive until the window elapses).
	timer := time.NewTimer(window)
	defer timer.Stop()

	select {
	case resp := <-waitResp:
		exitCode := 0
		if resp.ExitCode != nil {
			exitCode = *resp.ExitCode
		}
		out, truncated := fetchOutput(ctx)
		result := BashResult{
			Stdout:    out,
			ExitCode:  exitCode,
			Truncated: truncated,
		}
		if resp.Signal != nil {
			// Terminated by a signal — mirror local semantics where a
			// signal-killed command reports a non-zero exit.
			result.ExitCode = -1
			result.Stderr = fmt.Sprintf("terminated by signal %s", *resp.Signal)
		}
		return marshalResult(result)

	case err := <-waitErr:
		if ctx.Err() != nil {
			// The wait failed because the run context was cancelled —
			// report the interruption instead of a spurious wait error
			// (the client-side command is killed by the interrupt path).
			return interrupt(fmt.Sprintf("Command interrupted: %v", ctx.Err()))
		}
		// wait_for_exit failed (unsupported client, transport error) — kill
		// the command so nothing keeps running client-side.
		_, _ = conn.KillTerminal(ctx, acp.KillTerminalRequest{
			SessionId:  sessionID,
			TerminalId: terminalID,
		})
		release()
		return "", fmt.Errorf("ACP terminal wait_for_exit failed: %w", err)

	case <-timer.C:
		return interrupt(fmt.Sprintf("Command killed after %s (client-side terminal timeout)", window))

	case <-ctx.Done():
		return interrupt(fmt.Sprintf("Command interrupted: %v", ctx.Err()))
	}
}

// spillOversized replaces oversized stdout/stderr with a compact pointer to a
// spill file on disk, instead of dumping hundreds of thousands of tokens into
// the context window. Same policy as WebFetch: the 1MB buffer cap bounds
// memory, maxResultChars bounds what the LLM receives. ReadFile can page
// through the spill file with the limit/offset parameters.
//
// No-op when spill is disabled (no ResultBaseDir or maxResultChars <= 0).
// Spill failures degrade silently to the already-truncated output.
func (t *BashTool) spillOversized(r *BashResult) {
	if t.maxResultChars <= 0 || t.resultBaseDir == "" {
		return
	}
	if rc := utf8.RuneCountInString(r.Stdout); rc > t.maxResultChars {
		if p, err := t.spillBashOutput(r.Stdout, "out"); err == nil {
			r.Stdout = formatBashSpill("stdout", rc, t.maxResultChars, p)
			r.Truncated = true
		}
	}
	if rc := utf8.RuneCountInString(r.Stderr); rc > t.maxResultChars {
		if p, err := t.spillBashOutput(r.Stderr, "err"); err == nil {
			r.Stderr = formatBashSpill("stderr", rc, t.maxResultChars, p)
			r.Truncated = true
		}
	}
}

// spillBashOutput writes content to a timestamped file under resultBaseDir.
func (t *BashTool) spillBashOutput(content, kind string) (string, error) {
	filename := fmt.Sprintf("bash_%s_%d.txt", kind, time.Now().UnixNano())
	fp := filepath.Join(t.resultBaseDir, filename)
	if err := fileutil.WriteFilePrivate(fp, []byte(content)); err != nil {
		return "", err
	}
	return fp, nil
}

// formatBashSpill builds the compact pointer message returned to the LLM
// instead of the full oversized output. Note the saved file holds the ring
// buffer's retained tail (the head may have been dropped).
func formatBashSpill(stream string, chars, limit int, path string) string {
	return fmt.Sprintf(
		"[BASH OUTPUT TOO LARGE] %s: %d chars exceeds limit (%d chars).\n"+
			"Buffered output saved to:\n  %s\n"+
			"Use ReadFile with limit=500 (and offset to page) to read the full output.",
		stream, chars, limit, path)
}

func trimAndTruncate(b []byte) (string, bool) {
	b = bytes.TrimSpace(b)
	if len(b) > maxOutputSize {
		return string(b[:maxOutputSize]) + "\n... (output truncated)", true
	}
	return string(b), false
}

// formatRingOutput renders a ring buffer for the LLM: truncated to the 1MB
// cap, with a head-dropped flag when the buffer wrapped (the oldest output
// is gone — the retained content is the tail).
func formatRingOutput(buf *container.RingBuf) (string, bool) {
	s, truncated := trimAndTruncate([]byte(buf.String()))
	if buf.Wrapped() {
		s = "[HEAD DROPPED — output exceeded buffer]\n" + s
		truncated = true
	}
	return s, truncated
}

var (
	workingDir   string
	workingDirMu sync.RWMutex
)

func getWorkingDir() string {
	workingDirMu.RLock()
	dir := workingDir
	workingDirMu.RUnlock()
	if dir != "" {
		return dir
	}
	cwd, err := os.Getwd()
	if err != nil {
		return "."
	}
	return cwd
}

func SetWorkingDir(dir string) {
	workingDirMu.Lock()
	workingDir = dir
	workingDirMu.Unlock()
}

func init() {
	wdctx.SetFallbackDir(getWorkingDir)
}
