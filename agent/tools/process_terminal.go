package tools

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/monsterxx03/tachi/agent/wdctx"
	"github.com/monsterxx03/tachi/pkg/termvt"
)

// termPromptState holds manual privacy mode and prompt-answer suppression
// state for a live PTY terminal. Shared by pointer across foreground-to-
// background adoption so toggles and pending suppressions are never lost.
type termPromptState struct {
	privacy     atomic.Bool
	mu          sync.Mutex
	answerPlain string
	answerAt    time.Time
}

func (s *termPromptState) markAnswered(plain string) {
	if s == nil {
		return
	}
	capped := strings.TrimSpace(capRecentString(plain))
	s.mu.Lock()
	s.answerPlain = capped
	s.answerAt = time.Now()
	s.mu.Unlock()
}

func (s *termPromptState) evalInputState(rawEchoOff bool, plain string) (echoOff, waiting bool, reason string) {
	trimmed := strings.TrimSpace(capRecentString(plain))
	if s == nil {
		w, r := detectWaitingInputState(rawEchoOff, trimmed)
		return rawEchoOff, w, r
	}
	s.mu.Lock()
	ansPlain := s.answerPlain
	ansAt := s.answerAt
	if ansPlain != "" && trimmed != ansPlain {
		// New visible output arrived after the user submitted input — clear the
		// previous-prompt suppression so a retry prompt ("Sorry, try again. Password:")
		// triggers waiting immediately.
		s.answerPlain = ""
		s.answerAt = time.Time{}
		ansPlain = ""
		ansAt = time.Time{}
	}
	s.mu.Unlock()

	return evalAnsweredPrompt(rawEchoOff, trimmed, ansPlain, ansAt)
}

func exitStatusFromErr(err error) ProcessStatus {
	if err == nil {
		return ProcessExited
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return ProcessExited
	}
	return ProcessError
}

const (
	defaultTermCols        uint16 = 100
	defaultTermRows        uint16 = 30
	maxTerminalArchive            = 20
	terminalOutputCoalesce        = 40 * time.Millisecond
	adoptedPollInterval           = 250 * time.Millisecond
	postSubmitGrace               = 1500 * time.Millisecond
	postSubmitRecheckDelay        = 300 * time.Millisecond

	privacyRedactedNotice = "[terminal output hidden by user privacy mode]"
)

// TerminalEntry is a lightweight summary of one running or recently finished
// terminal managed by a conversation's ProcessManager.
type TerminalEntry struct {
	Name          string        `json:"name"`
	Command       string        `json:"command"`
	Status        ProcessStatus `json:"status"`
	Running       bool          `json:"running"`
	Interactive   bool          `json:"interactive"`
	ExitCode      int           `json:"exitCode"`
	StartedAt     string        `json:"startedAt"`
	FinishedAt    string        `json:"finishedAt,omitempty"`
	Title         string        `json:"title,omitempty"`
	Foreground    string        `json:"foreground,omitempty"`
	EchoOff       bool          `json:"echoOff,omitempty"`
	Privacy       bool          `json:"privacy,omitempty"`
	WaitingInput  bool          `json:"waitingInput,omitempty"`
	WaitingReason string        `json:"waitingReason,omitempty"`
}

// TerminalSnapshot captures both the styled HTML screen for desktop rendering
// and the clean plain-text screen for AI consumption.
type TerminalSnapshot struct {
	Name           string        `json:"name"`
	Command        string        `json:"command"`
	Status         ProcessStatus `json:"status"`
	Running        bool          `json:"running"`
	Interactive    bool          `json:"interactive"`
	ExitCode       int           `json:"exitCode"`
	StartedAt      string        `json:"startedAt"`
	FinishedAt     string        `json:"finishedAt,omitempty"`
	Title          string        `json:"title,omitempty"`
	Foreground     string        `json:"foreground,omitempty"`
	Cols           uint16        `json:"cols"`
	Rows           uint16        `json:"rows"`
	CursorX        uint16        `json:"cursorX"`
	CursorY        uint16        `json:"cursorY"`
	CursorVisible  bool          `json:"cursorVisible"`
	ScrollbackRows uint32        `json:"scrollbackRows"`
	Plain          string        `json:"plain"`
	HTML           string        `json:"html"`
	EchoOff        bool          `json:"echoOff,omitempty"`
	Privacy        bool          `json:"privacy,omitempty"`
	WaitingInput   bool          `json:"waitingInput,omitempty"`
	WaitingReason  string        `json:"waitingReason,omitempty"`
	MouseTracking  bool          `json:"mouseTracking,omitempty"`
	MouseAnyMotion bool          `json:"mouseAnyMotion,omitempty"`
}

// EnableTerminal opts this ProcessManager into libghostty-vt backed terminal
// sessions for background commands and adopted long-running commands.
func (pm *ProcessManager) EnableTerminal(cols, rows uint16) {
	if pm == nil {
		return
	}
	if cols == 0 {
		cols = defaultTermCols
	}
	if rows == 0 {
		rows = defaultTermRows
	}
	pm.termMu.Lock()
	pm.termEnabled = true
	pm.termCols = cols
	pm.termRows = rows
	pm.termMu.Unlock()
}

func (pm *ProcessManager) terminalConfig() (bool, uint16, uint16) {
	if pm == nil {
		return false, 0, 0
	}
	pm.termMu.Lock()
	enabled, cols, rows := pm.termEnabled, pm.termCols, pm.termRows
	pm.termMu.Unlock()
	return enabled, cols, rows
}

func (pm *ProcessManager) terminalEnabled() bool {
	enabled, _, _ := pm.terminalConfig()
	return enabled
}

// BindTerminalOutput registers a coalesced callback fired whenever a terminal's
// visible output or status changes. A later bind replaces the earlier one.
func (pm *ProcessManager) BindTerminalOutput(fn func(name string)) {
	if pm == nil {
		return
	}
	pm.termMu.Lock()
	pm.onTermOutput = fn
	pm.termMu.Unlock()
}

func (pm *ProcessManager) terminalCoalescer(name string) *termvt.Coalescer {
	pm.termMu.Lock()
	defer pm.termMu.Unlock()
	if pm.onTermOutput == nil {
		return nil
	}
	if pm.termCoalescers == nil {
		pm.termCoalescers = make(map[string]*termvt.Coalescer)
	}
	if c, ok := pm.termCoalescers[name]; ok {
		return c
	}
	c := termvt.NewCoalescer(terminalOutputCoalesce, func() {
		pm.termMu.Lock()
		fn := pm.onTermOutput
		pm.termMu.Unlock()
		if fn != nil {
			fn(name)
		}
	})
	pm.termCoalescers[name] = c
	return c
}

func (pm *ProcessManager) stopAllTerminalCoalescers() {
	pm.termMu.Lock()
	all := pm.termCoalescers
	pm.termCoalescers = nil
	pm.termMu.Unlock()
	for _, c := range all {
		c.Stop()
	}
}

// scheduleTerminalOutput fires immediately on the leading edge after idle and
// coalesces bursts of terminal output into at most one notification per
// terminalOutputCoalesce window (trailing edge preserved).
func (pm *ProcessManager) scheduleTerminalOutput(name string) {
	if pm == nil {
		return
	}
	if c := pm.terminalCoalescer(name); c != nil {
		c.Trigger()
	}
}

// emitTerminalOutputNow bypasses any remaining cooldown and fires the output
// callback serialized with any in-flight emission (used on exit/stop/privacy).
func (pm *ProcessManager) emitTerminalOutputNow(name string) {
	if pm == nil {
		return
	}
	if c := pm.terminalCoalescer(name); c != nil {
		c.TriggerNow()
	}
}

func (pm *ProcessManager) archiveTerminal(snap *TerminalSnapshot) {
	if pm == nil || snap == nil {
		return
	}
	copied := *snap
	pm.termMu.Lock()
	defer pm.termMu.Unlock()
	// Replace any older archive entry with the same name so names stay unique.
	filtered := pm.termArchive[:0]
	for _, item := range pm.termArchive {
		if item.Name != copied.Name {
			filtered = append(filtered, item)
		}
	}
	clear(pm.termArchive[len(filtered):])
	pm.termArchive = append(filtered, &copied)
	if len(pm.termArchive) > maxTerminalArchive {
		drop := len(pm.termArchive) - maxTerminalArchive
		clear(pm.termArchive[:drop])
		pm.termArchive = pm.termArchive[drop:]
	}
}

func watchTerminalExit(mp *ManagedProcess, sess *termvt.Session) {
	go func() {
		_, waitErr := sess.Wait()
		mp.recordExit(waitErr)
		_ = sess.Close()
	}()
}

// startWithTerminal launches a background command inside a real PTY backed by
// libghostty-vt so programs emit full colors and progress bars cleanly.
func (pm *ProcessManager) startWithTerminal(ctx context.Context, name, command string, cols, rows uint16) (*ManagedProcessInfo, error) {
	if _, loaded := pm.processes.Load(name); loaded {
		return nil, fmt.Errorf("background process '%s' already exists; stop it first or use a different name", name)
	}

	sess, err := termvt.Start(context.Background(), termvt.StartOptions{
		Command:      "bash",
		Args:         []string{"-c", command},
		Dir:          wdctx.Dir(ctx),
		Env:          os.Environ(),
		Cols:         cols,
		Rows:         rows,
		DisablePager: true,
		OnUpdate: func() {
			pm.scheduleTerminalOutput(name)
		},
	})
	if err != nil {
		return nil, fmt.Errorf("failed to start terminal process '%s': %w", name, err)
	}

	mp := &ManagedProcess{
		Name:         name,
		Command:      command,
		PID:          sess.PID(),
		StartedAt:    time.Now(),
		termSess:     sess,
		termState:    &termPromptState{},
		pm:           pm,
		conversation: LogicalConversation(ctx),
		done:         make(chan struct{}),
	}
	if !pm.register(mp, false) {
		_ = sess.Close()
		return nil, fmt.Errorf("background process '%s' already exists; stop it first or use a different name", name)
	}

	watchTerminalExit(mp, sess)
	pm.emitTerminalOutputNow(name)
	return mp.toInfo(), nil
}

// adoptLiveTerminal promotes an in-flight foreground PTY terminal into a
// managed background process without interrupting the running process or its
// screen state.
func (pm *ProcessManager) adoptLiveTerminal(fg *fgTerminal, conversation string) error {
	mp := &ManagedProcess{
		Name:         fg.name,
		Command:      fg.command,
		PID:          fg.sess.PID(),
		StartedAt:    fg.startedAt,
		termSess:     fg.sess,
		termState:    fg.state,
		pm:           pm,
		conversation: conversation,
		done:         make(chan struct{}),
	}
	if !pm.register(mp, false) {
		return fmt.Errorf("background process '%s' already exists", fg.name)
	}
	// Delete from fgTerms AFTER registering in pm.processes so TerminalSnapshot
	// never observes a gap across the handoff.
	pm.fgTerms.Delete(fg.name)

	watchTerminalExit(mp, fg.sess)
	pm.emitTerminalOutputNow(fg.name)
	return nil
}

// watchAdoptedOutput emits coalesced terminal update notifications while an
// auto-backgrounded pipe process continues producing output.
func (pm *ProcessManager) watchAdoptedOutput(mp *ManagedProcess) {
	go func() {
		ticker := time.NewTicker(adoptedPollInterval)
		defer ticker.Stop()

		var lastOut, lastErr int
		if mp.stdoutBuf != nil {
			lastOut = mp.stdoutBuf.Written()
		}
		if mp.stderrBuf != nil {
			lastErr = mp.stderrBuf.Written()
		}
		pm.emitTerminalOutputNow(mp.Name)

		for {
			select {
			case <-mp.done:
				return
			case <-ticker.C:
				var curOut, curErr int
				if mp.stdoutBuf != nil {
					curOut = mp.stdoutBuf.Written()
				}
				if mp.stderrBuf != nil {
					curErr = mp.stderrBuf.Written()
				}
				if curOut != lastOut || curErr != lastErr {
					lastOut, lastErr = curOut, curErr
					pm.scheduleTerminalOutput(mp.Name)
				}
			}
		}
	}()
}

// ListTerminalEntries returns running background terminals first (newest
// first), followed by recently finished terminal snapshots (newest first).
func (pm *ProcessManager) ListTerminalEntries() []TerminalEntry {
	if pm == nil {
		return nil
	}
	runningNames := make(map[string]struct{})
	var running []TerminalEntry
	pm.processes.Range(func(_, value any) bool {
		mp := value.(*ManagedProcess)
		runningNames[mp.Name] = struct{}{}
		isRunning := mp.status.Load() == _psRunning
		entry := TerminalEntry{
			Name:        mp.Name,
			Command:     mp.Command,
			Status:      psString(mp.status.Load()),
			Running:     isRunning,
			Interactive: isRunning && mp.termSess != nil,
			ExitCode:    int(mp.exitCode.Load()),
			StartedAt:   mp.StartedAt.Format(time.RFC3339),
			Privacy:     mp.isPrivacyEnabled(),
		}
		if mp.termSess != nil && isRunning {
			if st, err := mp.termSess.LiveState(); err == nil && st.Running {
				echoOff, waiting, reason := mp.evalInputState(st.EchoOff, st.Plain)
				entry.EchoOff = echoOff
				entry.WaitingInput = waiting
				entry.WaitingReason = reason
				entry.Title = st.Title
				entry.Foreground = st.Foreground
			}
		}
		running = append(running, entry)
		return true
	})
	pm.fgTerms.Range(func(_, value any) bool {
		fg := value.(*fgTerminal)
		if !fg.exposed.Load() {
			return true
		}
		if _, alreadyBg := runningNames[fg.name]; alreadyBg {
			return true
		}
		runningNames[fg.name] = struct{}{}
		running = append(running, fg.entry())
		return true
	})
	sort.Slice(running, func(i, j int) bool {
		if running[i].StartedAt != running[j].StartedAt {
			return running[i].StartedAt > running[j].StartedAt
		}
		return running[i].Name < running[j].Name
	})

	pm.termMu.Lock()
	archived := make([]TerminalEntry, 0, len(pm.termArchive))
	for i := len(pm.termArchive) - 1; i >= 0; i-- {
		snap := pm.termArchive[i]
		if _, isRunning := runningNames[snap.Name]; isRunning {
			continue
		}
		archived = append(archived, TerminalEntry{
			Name:       snap.Name,
			Command:    snap.Command,
			Status:     snap.Status,
			Running:    false,
			ExitCode:   snap.ExitCode,
			StartedAt:  snap.StartedAt,
			FinishedAt: snap.FinishedAt,
			Title:      snap.Title,
		})
	}
	pm.termMu.Unlock()

	return append(running, archived...)
}

// TerminalPlain returns only the clean plain text of a live or archived
// terminal without rendering HTML (for on-demand copy / quote-to-AI).
func (pm *ProcessManager) TerminalPlain(name string) (string, bool) {
	if pm == nil || name == "" {
		return "", false
	}
	if v, ok := pm.fgTerms.Load(name); ok {
		fg := v.(*fgTerminal)
		if plain, err := fg.sess.PlainText(); err == nil {
			return plain, true
		}
	}
	if v, ok := pm.processes.Load(name); ok {
		mp := v.(*ManagedProcess)
		mp.snapMu.Lock()
		final := mp.finalSnap
		mp.snapMu.Unlock()
		if final != nil {
			return final.Plain, true
		}
		if mp.termSess != nil {
			if plain, err := mp.termSess.PlainText(); err == nil {
				return plain, true
			}
		}
		if snap := buildAdoptedTerminalSnapshot(mp, psString(mp.status.Load()), int(mp.exitCode.Load()), time.Time{}); snap != nil {
			return snap.Plain, true
		}
	}
	pm.termMu.Lock()
	defer pm.termMu.Unlock()
	for i := len(pm.termArchive) - 1; i >= 0; i-- {
		if pm.termArchive[i].Name == name {
			return pm.termArchive[i].Plain, true
		}
	}
	return "", false
}

// TerminalEntryByName returns the lightweight live entry for one running
// terminal without rendering HTML, or false if not currently running.
func (pm *ProcessManager) TerminalEntryByName(name string) (TerminalEntry, bool) {
	if pm == nil || name == "" {
		return TerminalEntry{}, false
	}
	if v, ok := pm.fgTerms.Load(name); ok {
		fg := v.(*fgTerminal)
		if fg.exposed.Load() {
			return fg.entry(), true
		}
	}
	if v, ok := pm.processes.Load(name); ok {
		mp := v.(*ManagedProcess)
		isRunning := mp.status.Load() == _psRunning
		if !isRunning {
			return TerminalEntry{}, false
		}
		entry := TerminalEntry{
			Name:        mp.Name,
			Command:     mp.Command,
			Status:      psString(mp.status.Load()),
			Running:     true,
			Interactive: mp.termSess != nil,
			ExitCode:    int(mp.exitCode.Load()),
			StartedAt:   mp.StartedAt.Format(time.RFC3339),
			Privacy:     mp.isPrivacyEnabled(),
		}
		if mp.termSess != nil {
			if st, err := mp.termSess.LiveState(); err == nil && st.Running {
				echoOff, waiting, reason := mp.evalInputState(st.EchoOff, st.Plain)
				entry.EchoOff = echoOff
				entry.WaitingInput = waiting
				entry.WaitingReason = reason
				entry.Title = st.Title
				entry.Foreground = st.Foreground
			}
		}
		return entry, true
	}
	return TerminalEntry{}, false
}

// TerminalSnapshot returns the live or archived terminal screen for name.
func (pm *ProcessManager) TerminalSnapshot(name string) (*TerminalSnapshot, bool) {
	if pm == nil || name == "" {
		return nil, false
	}
	if v, ok := pm.fgTerms.Load(name); ok {
		fg := v.(*fgTerminal)
		if snap := fg.snapshot(); snap != nil {
			return snap, true
		}
	}
	if v, ok := pm.processes.Load(name); ok {
		mp := v.(*ManagedProcess)
		if snap := mp.currentTerminalSnapshot(); snap != nil {
			return snap, true
		}
	}
	pm.termMu.Lock()
	defer pm.termMu.Unlock()
	for i := len(pm.termArchive) - 1; i >= 0; i-- {
		if pm.termArchive[i].Name == name {
			copied := *pm.termArchive[i]
			return &copied, true
		}
	}
	return nil, false
}

// ResizeTerminal updates the dimensions of a live PTY-backed terminal.
func (pm *ProcessManager) ResizeTerminal(name string, cols, rows uint16) error {
	if pm == nil {
		return fmt.Errorf("process manager unavailable")
	}
	if v, ok := pm.fgTerms.Load(name); ok {
		return v.(*fgTerminal).sess.Resize(cols, rows)
	}
	v, ok := pm.processes.Load(name)
	if !ok {
		return fmt.Errorf("terminal '%s' is not running", name)
	}
	mp := v.(*ManagedProcess)
	if mp.termSess == nil {
		return nil
	}
	return mp.termSess.Resize(cols, rows)
}

func (pm *ProcessManager) writeInputToSession(name string, sess *termvt.Session, state *termPromptState, data []byte) error {
	submitted := bytesContainSubmit(data)
	if submitted {
		plain := ""
		if st, err := sess.LiveState(); err == nil {
			plain = st.Plain
		}
		state.markAnswered(plain)
	}
	if _, err := sess.WriteInput(data); err != nil {
		return fmt.Errorf("写入终端失败：%w", err)
	}
	if submitted {
		pm.emitTerminalOutputNow(name)
		pm.schedulePostSubmitRecheck(name)
	}
	return nil
}

// WriteTerminalInput sends user keystrokes directly to a live PTY-backed terminal.
func (pm *ProcessManager) WriteTerminalInput(name string, data []byte) error {
	if pm == nil {
		return fmt.Errorf("process manager unavailable")
	}
	if v, ok := pm.fgTerms.Load(name); ok {
		fg := v.(*fgTerminal)
		return pm.writeInputToSession(name, fg.sess, fg.state, data)
	}
	v, ok := pm.processes.Load(name)
	if !ok {
		return fmt.Errorf("终端 %q 未在运行", name)
	}
	mp := v.(*ManagedProcess)
	if mp.status.Load() != _psRunning {
		return fmt.Errorf("终端 %q 已结束", name)
	}
	if mp.termSess == nil {
		return fmt.Errorf("终端 %q 不支持键盘输入", name)
	}
	return pm.writeInputToSession(name, mp.termSess, mp.termState, data)
}

// SendTerminalMouse forwards a pointer event to a live PTY terminal (a running
// background task, an adopted foreground command, or an in-flight foreground
// bash command). Unlike WriteTerminalInput it never marks a prompt answered:
// mouse events are not input submissions.
func (pm *ProcessManager) SendTerminalMouse(name string, ev termvt.MouseEvent) error {
	if pm == nil {
		return fmt.Errorf("process manager unavailable")
	}
	if v, ok := pm.fgTerms.Load(name); ok {
		fg := v.(*fgTerminal)
		_, err := fg.sess.SendMouse(ev)
		return err
	}
	v, ok := pm.processes.Load(name)
	if !ok {
		return fmt.Errorf("终端 %q 未在运行", name)
	}
	mp := v.(*ManagedProcess)
	if mp.status.Load() != _psRunning {
		return fmt.Errorf("终端 %q 已结束", name)
	}
	if mp.termSess == nil {
		return fmt.Errorf("终端 %q 不支持鼠标", name)
	}
	_, err := mp.termSess.SendMouse(ev)
	return err
}

// SetTerminalPrivacy toggles manual AI-visibility protection on a running terminal.
// While enabled, AI reads (list_bg, wait_name, exit events) receive a redaction
// placeholder instead of the screen contents.
func (pm *ProcessManager) SetTerminalPrivacy(name string, enabled bool) error {
	if pm == nil {
		return fmt.Errorf("process manager unavailable")
	}
	if v, ok := pm.fgTerms.Load(name); ok {
		v.(*fgTerminal).state.privacy.Store(enabled)
		pm.emitTerminalOutputNow(name)
		return nil
	}
	v, ok := pm.processes.Load(name)
	if !ok {
		return fmt.Errorf("终端 %q 未在运行", name)
	}
	mp := v.(*ManagedProcess)
	if mp.termState != nil {
		mp.termState.privacy.Store(enabled)
	}
	pm.emitTerminalOutputNow(name)
	return nil
}

// DismissTerminal removes a finished terminal snapshot from the session archive.
// Running terminals are left untouched and return false.
// TerminalKnown reports whether a terminal name is still tracked at all — running in the live
// table or kept in the archive. DismissTerminal folds "still running" and "never existed" into
// one false; callers that need to tell a refusal from an already-closed name ask this second.
func (pm *ProcessManager) TerminalKnown(name string) bool {
	if pm == nil || name == "" {
		return false
	}
	if _, running := pm.processes.Load(name); running {
		return true
	}
	pm.termMu.Lock()
	defer pm.termMu.Unlock()
	for _, item := range pm.termArchive {
		if item.Name == name {
			return true
		}
	}
	return false
}

func (pm *ProcessManager) DismissTerminal(name string) bool {
	if pm == nil || name == "" {
		return false
	}
	if _, running := pm.processes.Load(name); running {
		return false
	}
	pm.termMu.Lock()
	removed := false
	filtered := pm.termArchive[:0]
	for _, item := range pm.termArchive {
		if item.Name == name {
			removed = true
			continue
		}
		filtered = append(filtered, item)
	}
	clear(pm.termArchive[len(filtered):])
	pm.termArchive = filtered
	pm.termMu.Unlock()
	if removed {
		pm.emitTerminalOutputNow(name)
	}
	return removed
}

func (mp *ManagedProcess) isPrivacyEnabled() bool {
	return mp.termState != nil && mp.termState.privacy.Load()
}

func (mp *ManagedProcess) livePlainOutput() string {
	mp.snapMu.Lock()
	if mp.finalSnap != nil {
		s := mp.finalSnap.Plain
		mp.snapMu.Unlock()
		return capRecentString(s)
	}
	mp.snapMu.Unlock()

	if mp.termSess != nil {
		if st, err := mp.termSess.LiveState(); err == nil {
			return capRecentString(st.Plain)
		}
	}
	return ""
}

func (mp *ManagedProcess) currentTerminalSnapshot() *TerminalSnapshot {
	mp.snapMu.Lock()
	if mp.finalSnap != nil {
		copied := *mp.finalSnap
		mp.snapMu.Unlock()
		return &copied
	}
	mp.snapMu.Unlock()

	if mp.termSess != nil {
		if raw, err := mp.termSess.Snapshot(); err == nil {
			return terminalSnapshotFromVT(mp, raw, psString(mp.status.Load()), int(mp.exitCode.Load()), time.Time{})
		}
	}
	return buildAdoptedTerminalSnapshot(mp, psString(mp.status.Load()), int(mp.exitCode.Load()), time.Time{})
}

func (mp *ManagedProcess) finalizeTerminal(status ProcessStatus, exitCode int) {
	mp.snapMu.Lock()
	if mp.finalSnap != nil {
		mp.snapMu.Unlock()
		return
	}
	finishedAt := time.Now()
	var snap *TerminalSnapshot
	if mp.termSess != nil {
		if raw, err := mp.termSess.Snapshot(); err == nil {
			snap = terminalSnapshotFromVT(mp, raw, status, exitCode, finishedAt)
		}
	} else if mp.pm != nil && mp.pm.terminalEnabled() {
		snap = buildAdoptedTerminalSnapshot(mp, status, exitCode, finishedAt)
	}
	if snap == nil {
		snap = &TerminalSnapshot{
			Name:       mp.Name,
			Command:    mp.Command,
			Status:     status,
			Running:    false,
			ExitCode:   exitCode,
			StartedAt:  mp.StartedAt.Format(time.RFC3339),
			FinishedAt: finishedAt.Format(time.RFC3339),
		}
	}
	snap.Running = false
	snap.Interactive = false
	snap.EchoOff = false
	snap.WaitingInput = false
	snap.WaitingReason = ""
	snap.Status = status
	snap.ExitCode = exitCode
	snap.FinishedAt = finishedAt.Format(time.RFC3339)
	mp.finalSnap = snap
	mp.snapMu.Unlock()

	if mp.pm != nil && mp.pm.terminalEnabled() {
		mp.pm.archiveTerminal(snap)
		mp.pm.emitTerminalOutputNow(mp.Name)
	}
}

func buildTerminalSnapshot(name, command string, startedAt time.Time, raw termvt.Snapshot, status ProcessStatus, exitCode int, interactive bool, state *termPromptState, finishedAt time.Time) *TerminalSnapshot {
	isRunning := status == ProcessRunning && raw.Running
	var echoOff, waiting bool
	var reason string
	if isRunning {
		echoOff, waiting, reason = state.evalInputState(raw.EchoOff, raw.Plain)
	}
	snap := &TerminalSnapshot{
		Name:           name,
		Command:        command,
		Status:         status,
		Running:        isRunning,
		Interactive:    isRunning && interactive,
		ExitCode:       exitCode,
		StartedAt:      startedAt.Format(time.RFC3339),
		Title:          raw.Title,
		Foreground:     raw.Foreground,
		Cols:           raw.Cols,
		Rows:           raw.Rows,
		CursorX:        raw.Cursor.X,
		CursorY:        raw.Cursor.Y,
		CursorVisible:  isRunning && raw.Cursor.Visible,
		ScrollbackRows: raw.ScrollbackRows,
		Plain:          raw.Plain,
		HTML:           raw.HTML,
		EchoOff:        echoOff,
		Privacy:        state != nil && state.privacy.Load(),
		WaitingInput:   waiting,
		WaitingReason:  reason,
		MouseTracking:  isRunning && raw.MouseTracking,
		MouseAnyMotion: isRunning && raw.MouseAnyMotion,
	}
	if !finishedAt.IsZero() {
		snap.FinishedAt = finishedAt.Format(time.RFC3339)
	}
	return snap
}

func terminalSnapshotFromVT(mp *ManagedProcess, raw termvt.Snapshot, status ProcessStatus, exitCode int, finishedAt time.Time) *TerminalSnapshot {
	return buildTerminalSnapshot(mp.Name, mp.Command, mp.StartedAt, raw, status, exitCode, mp.termSess != nil, mp.termState, finishedAt)
}

func (mp *ManagedProcess) detectWaitingInput(plain string) (bool, string) {
	echoOff := mp.termSess != nil && mp.termSess.IsEchoOff()
	_, waiting, reason := mp.evalInputState(echoOff, plain)
	return waiting, reason
}

func (mp *ManagedProcess) evalInputState(rawEchoOff bool, plain string) (echoOff, waiting bool, reason string) {
	return mp.termState.evalInputState(rawEchoOff, plain)
}

func evalAnsweredPrompt(rawEchoOff bool, trimmedPlain, ansPlain string, ansAt time.Time) (echoOff, waiting bool, reason string) {
	if !ansAt.IsZero() && trimmedPlain == ansPlain {
		// The screen still shows the exact prompt the user just answered.
		// Suppress stale text-prompt matches indefinitely until new text arrives,
		// and suppress transient EchoOff during PAM/sudo auth for postSubmitGrace.
		if !rawEchoOff || time.Since(ansAt) < postSubmitGrace {
			return false, false, ""
		}
	}
	w, r := detectWaitingInputState(rawEchoOff, trimmedPlain)
	return rawEchoOff, w, r
}

func bytesContainSubmit(data []byte) bool {
	for _, b := range data {
		if b == '\r' || b == '\n' {
			return true
		}
	}
	return false
}

// schedulePostSubmitRecheck nudges the UI briefly after a user hits Enter so
// termios EchoOff transitions (e.g. sudo PAM finishing without printing text)
// always reach the frontend promptly.
func (pm *ProcessManager) schedulePostSubmitRecheck(name string) {
	if pm == nil {
		return
	}
	time.AfterFunc(postSubmitRecheckDelay, func() {
		if _, ok := pm.fgTerms.Load(name); ok {
			pm.emitTerminalOutputNow(name)
			return
		}
		if _, ok := pm.processes.Load(name); ok {
			pm.emitTerminalOutputNow(name)
		}
	})
}

func detectWaitingInputState(echoOff bool, plain string) (bool, string) {
	if echoOff {
		return true, "等待输入密码"
	}
	line := lastNonEmptyLine(plain)
	if line == "" {
		return false, ""
	}
	lower := strings.ToLower(line)
	for _, kw := range []string{
		"password:",
		"passphrase",
		"enter pin",
		"verification code",
		"one-time password",
		"otp:",
	} {
		if strings.Contains(lower, kw) {
			return true, "等待输入密码或验证码"
		}
	}
	for _, suffix := range []string{
		"(yes/no)?",
		"(yes/no/[fingerprint])?",
		"(y/n)?",
		"(y/n)",
		"[y/n]",
		"[y/n]:",
		"[y/n]?",
		"continue?",
		"proceed?",
		"confirm?",
		"press enter to continue",
		"press any key",
	} {
		if strings.HasSuffix(lower, suffix) {
			return true, "等待确认"
		}
	}
	if strings.HasPrefix(line, "? ") {
		return true, "等待交互选择"
	}
	return false, ""
}

func lastNonEmptyLine(s string) string {
	lines := strings.Split(s, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		trimmed := strings.TrimSpace(lines[i])
		if trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func buildAdoptedTerminalSnapshot(mp *ManagedProcess, status ProcessStatus, exitCode int, finishedAt time.Time) *TerminalSnapshot {
	_, cols, rows := mp.pm.terminalConfig()
	if cols == 0 {
		cols = defaultTermCols
	}
	if rows == 0 {
		rows = defaultTermRows
	}

	var combined strings.Builder
	if mp.stdoutBuf != nil {
		combined.WriteString(truncateRecent(mp.stdoutBuf))
	}
	if mp.stderrBuf != nil {
		errOut := truncateRecent(mp.stderrBuf)
		if errOut != "" {
			if combined.Len() > 0 && !strings.HasSuffix(combined.String(), "\n") {
				combined.WriteByte('\n')
			}
			combined.WriteString(errOut)
		}
	}

	plain := combined.String()
	htmlOut := ""
	if sc, err := termvt.NewScreen(cols, rows); err == nil {
		defer sc.Close()
		if _, werr := sc.Write([]byte(normalizeBareLF(plain))); werr == nil {
			if p, perr := sc.PlainText(); perr == nil {
				plain = p
			}
			if h, herr := sc.HTML(); herr == nil {
				htmlOut = h
			}
		}
	}

	snap := &TerminalSnapshot{
		Name:      mp.Name,
		Command:   mp.Command,
		Status:    status,
		Running:   status == ProcessRunning,
		ExitCode:  exitCode,
		StartedAt: mp.StartedAt.Format(time.RFC3339),
		Cols:      cols,
		Rows:      rows,
		Plain:     plain,
		HTML:      htmlOut,
	}
	if !finishedAt.IsZero() {
		snap.FinishedAt = finishedAt.Format(time.RFC3339)
	}
	return snap
}

// normalizeBareLF converts standalone '\n' into "\r\n" so pipe-captured output
// (which lacks a kernel PTY ONLCR layer) aligns at column 0 in a VT screen.
func normalizeBareLF(s string) string {
	if !strings.Contains(s, "\n") {
		return s
	}
	var b strings.Builder
	b.Grow(len(s) + 32)
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' && (i == 0 || s[i-1] != '\r') {
			b.WriteByte('\r')
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func capRecentString(s string) string {
	return capTailUTF8(s, false)
}

func capTailUTF8(s string, wrapped bool) string {
	if len(s) <= recentOutputCap && !wrapped {
		return s
	}
	const headDropMarker = "[HEAD DROPPED]\n"
	if len(s) <= recentOutputCap {
		return headDropMarker + s
	}
	maxBody := recentOutputCap - len(headDropMarker)
	if maxBody < 0 {
		maxBody = 0
	}
	start := len(s) - maxBody
	for start < len(s) && !utf8.RuneStart(s[start]) {
		start++
	}
	return headDropMarker + s[start:]
}
