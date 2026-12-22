package main

// Session terminal read/resize bindings and live output event routing.
//
// Each desktop session enables libghostty-vt on its ProcessManager so running
// background commands and auto-backgrounded long commands render live colored
// HTML for the right-side terminal panel while giving the AI clean plain text.
// The panel lists only LIVE terminals — running AI tasks (including ones waiting
// for input) and the user's auxiliary shells. A finished task is not a tab: it
// drops off the moment it exits. Its final screen still sits in ProcessManager's
// bounded archive, because the AI's own snapshot reads use that archive.

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/monsterxx03/tachi/agent"
	"github.com/monsterxx03/tachi/pkg/termvt"
	"github.com/monsterxx03/tachi/session"
)

const (
	defaultDesktopTermCols uint16 = 100
	defaultDesktopTermRows uint16 = 30

	minTermCols = 20
	maxTermCols = 400
	minTermRows = 5
	maxTermRows = 200

	terminalPanelMinWidth = 320
	terminalPanelMaxWidth = 1000
)

// TerminalEntryVO is one selectable terminal in a session's terminal panel.
type TerminalEntryVO struct {
	Name          string `json:"name"`
	Kind          string `json:"kind"`
	Dir           string `json:"dir,omitempty"`
	Command       string `json:"command"`
	Status        string `json:"status"`
	Running       bool   `json:"running"`
	Interactive   bool   `json:"interactive"`
	ExitCode      int    `json:"exitCode"`
	StartedAt     string `json:"startedAt"`
	FinishedAt    string `json:"finishedAt,omitempty"`
	Title         string `json:"title,omitempty"`
	Foreground    string `json:"foreground,omitempty"`
	EchoOff       bool   `json:"echoOff,omitempty"`
	Privacy       bool   `json:"privacy,omitempty"`
	WaitingInput  bool   `json:"waitingInput,omitempty"`
	WaitingReason string `json:"waitingReason,omitempty"`
}

// TerminalSnapshotVO carries both styled HTML (for the desktop right panel)
// and clean plain text (for copying / asking the AI) of one terminal.
type TerminalSnapshotVO struct {
	Name           string `json:"name"`
	Kind           string `json:"kind"`
	Dir            string `json:"dir,omitempty"`
	Command        string `json:"command"`
	Status         string `json:"status"`
	Running        bool   `json:"running"`
	Interactive    bool   `json:"interactive"`
	ExitCode       int    `json:"exitCode"`
	StartedAt      string `json:"startedAt"`
	FinishedAt     string `json:"finishedAt,omitempty"`
	Title          string `json:"title,omitempty"`
	Foreground     string `json:"foreground,omitempty"`
	Cols           int    `json:"cols"`
	Rows           int    `json:"rows"`
	CursorX        int    `json:"cursorX"`
	CursorY        int    `json:"cursorY"`
	CursorVisible  bool   `json:"cursorVisible"`
	ScrollbackRows int    `json:"scrollbackRows"`
	Plain          string `json:"plain"`
	HTML           string `json:"html"`
	EchoOff        bool   `json:"echoOff,omitempty"`
	Privacy        bool   `json:"privacy,omitempty"`
	WaitingInput   bool   `json:"waitingInput,omitempty"`
	WaitingReason  string `json:"waitingReason,omitempty"`
	MouseTracking  bool   `json:"mouseTracking,omitempty"`
	MouseAnyMotion bool   `json:"mouseAnyMotion,omitempty"`
}

// StartShellResultVO is returned by StartSessionShell.
type StartShellResultVO struct {
	Name  string `json:"name,omitempty"`
	Error string `json:"error,omitempty"`
}

// StartSessionShell opens a new interactive auxiliary shell in session id's
// working directory.
func (s *AgentService) StartSessionShell(id string) StartShellResultVO {
	name, errMsg := s.desk.startUserShell(id)
	if errMsg != "" {
		return StartShellResultVO{Error: errMsg}
	}
	return StartShellResultVO{Name: name}
}

// ListSessionTerminals returns what the terminal panel shows: running AI commands
// (including the ones waiting for the user to type something), then the user's
// auxiliary shells. Finished tasks are left out on purpose — an exited command
// closes its own tab (see the file comment). Never returns nil.
func (s *AgentService) ListSessionTerminals(id string) []TerminalEntryVO {
	// Running AI tasks first, then user shells chronologically on the right so
	// newly opened shells always land at the rightmost tab.
	var runningTasks []TerminalEntryVO
	if a, _ := s.desk.agentOf(id); a != nil && a.Config.ProcessManager != nil {
		for _, e := range a.Config.ProcessManager.ListTerminalEntries() {
			if !e.Running {
				continue
			}
			runningTasks = append(runningTasks, TerminalEntryVO{
				Name:          e.Name,
				Kind:          termKindTask,
				Command:       e.Command,
				Status:        string(e.Status),
				Running:       e.Running,
				Interactive:   e.Interactive,
				ExitCode:      e.ExitCode,
				StartedAt:     e.StartedAt,
				FinishedAt:    e.FinishedAt,
				Title:         e.Title,
				Foreground:    e.Foreground,
				EchoOff:       e.EchoOff,
				Privacy:       e.Privacy,
				WaitingInput:  e.WaitingInput,
				WaitingReason: e.WaitingReason,
			})
		}
	}
	shells := s.desk.listUserShells(id)
	merged := make([]TerminalEntryVO, 0, len(runningTasks)+len(shells))
	merged = append(merged, runningTasks...)
	merged = append(merged, shells...)
	return merged
}

// WatchSessionTerminal subscribes the local desktop panel to live frame pushes
// for terminal name in session id and returns the initial full frame immediately.
// Passing an empty id or name unsubscribes.
func (s *AgentService) WatchSessionTerminal(id, name string) *TerminalFrameVO {
	return s.desk.watchLocalTerminal(id, name)
}

// GetTerminalPlain returns only the clean unwrapped plain text of terminal name
// without formatting HTML (used on demand for Copy and Quote-to-AI).
func (s *AgentService) GetTerminalPlain(id, name string) string {
	if name == "" {
		return ""
	}
	if ut := s.desk.findUserShell(id, name); ut != nil {
		return ut.plainText()
	}
	a, _ := s.desk.agentOf(id)
	if a == nil || a.Config.ProcessManager == nil {
		return ""
	}
	plain, _ := a.Config.ProcessManager.TerminalPlain(name)
	return plain
}

// GetTerminalSnapshot returns the live or archived screen for terminal name in
// session id, or nil if no such terminal exists.
func (s *AgentService) GetTerminalSnapshot(id, name string) *TerminalSnapshotVO {
	if name == "" {
		return nil
	}
	if ut := s.desk.findUserShell(id, name); ut != nil {
		return ut.snapshot()
	}
	a, _ := s.desk.agentOf(id)
	if a == nil || a.Config.ProcessManager == nil {
		return nil
	}
	snap, ok := a.Config.ProcessManager.TerminalSnapshot(name)
	if !ok || snap == nil {
		return nil
	}
	return &TerminalSnapshotVO{
		Name:           snap.Name,
		Kind:           termKindTask,
		Command:        snap.Command,
		Status:         string(snap.Status),
		Running:        snap.Running,
		Interactive:    snap.Interactive,
		ExitCode:       snap.ExitCode,
		StartedAt:      snap.StartedAt,
		FinishedAt:     snap.FinishedAt,
		Title:          snap.Title,
		Foreground:     snap.Foreground,
		Cols:           int(snap.Cols),
		Rows:           int(snap.Rows),
		CursorX:        int(snap.CursorX),
		CursorY:        int(snap.CursorY),
		CursorVisible:  snap.CursorVisible,
		ScrollbackRows: int(snap.ScrollbackRows),
		Plain:          snap.Plain,
		HTML:           snap.HTML,
		EchoOff:        snap.EchoOff,
		Privacy:        snap.Privacy,
		WaitingInput:   snap.WaitingInput,
		WaitingReason:  snap.WaitingReason,
		MouseTracking:  snap.MouseTracking,
		MouseAnyMotion: snap.MouseAnyMotion,
	}
}

// ResizeSessionTerminal updates a live terminal's grid size (clamped safely).
func (s *AgentService) ResizeSessionTerminal(id, name string, cols, rows int) string {
	cols = clampInt(cols, minTermCols, maxTermCols)
	rows = clampInt(rows, minTermRows, maxTermRows)
	if ut := s.desk.findUserShell(id, name); ut != nil {
		if !ut.running.Load() {
			return "终端已结束"
		}
		if err := ut.sess.Resize(uint16(cols), uint16(rows)); err != nil {
			return err.Error()
		}
		s.desk.emitUserTermUpdateNow(id, name)
		return "ok"
	}
	a, _ := s.desk.agentOf(id)
	if a == nil || a.Config.ProcessManager == nil {
		return "没有在跑的会话"
	}
	if err := a.Config.ProcessManager.ResizeTerminal(name, uint16(cols), uint16(rows)); err != nil {
		return err.Error()
	}
	s.desk.handleTerminalUpdate(id, name)
	return "ok"
}

// StopSessionTerminal stops a running auxiliary shell or AI background task.
// Stopping a user shell never emits a manual-stop reminder to the AI.
func (s *AgentService) StopSessionTerminal(id, name string) string {
	if msg, found := s.desk.stopUserShell(id, name); found {
		return msg
	}
	return s.StopBackgroundTask(id, bgKindProcess, name)
}

// DismissSessionTerminal removes a finished or stopped terminal tab from the
// session's archive so it no longer appears in the right-side terminal panel.
//
// Closing a tab is IDEMPOTENT: a name neither the user shells nor the process manager know is
// already closed (the same tap twice in quick succession, desktop and phone alike) and answers
// ok — the state the reader asked for is the state that holds.
func (s *AgentService) DismissSessionTerminal(id, name string) string {
	if removed, found := s.desk.dismissUserShell(id, name); found {
		if !removed {
			return "终端仍在运行"
		}
		return "ok"
	}
	a, _ := s.desk.agentOf(id)
	if a == nil || a.Config.ProcessManager == nil {
		// No agent means no AI background terminals; a user shell by this name is already gone.
		return "ok"
	}
	pm := a.Config.ProcessManager
	if !pm.DismissTerminal(name) && pm.TerminalKnown(name) {
		return "终端仍在运行或已关闭"
	}
	return "ok"
}

// WriteSessionTerminal sends user-typed input or control keys directly to a
// live terminal in session id without prompting for permission.
func (s *AgentService) WriteSessionTerminal(id, name, data string) string {
	if ut := s.desk.findUserShell(id, name); ut != nil {
		if !ut.running.Load() {
			return "终端已结束"
		}
		if _, err := ut.sess.WriteInput([]byte(data)); err != nil {
			return err.Error()
		}
		return "ok"
	}
	a, _ := s.desk.agentOf(id)
	if a == nil || a.Config.ProcessManager == nil {
		return "没有在跑的会话"
	}
	if err := a.Config.ProcessManager.WriteTerminalInput(name, []byte(data)); err != nil {
		return err.Error()
	}
	return "ok"
}

// SendSessionTerminalMouse forwards a pointer event (press / release / motion)
// to a live terminal in session id. Coordinates are 0-based grid cells; the
// terminal engine encodes them for whatever mouse reporting mode the running
// program enabled, so programs that never ask for mouse events simply ignore it.
func (s *AgentService) SendSessionTerminalMouse(id, name string, action, button, mods, col, row, cellW, cellH int) string {
	ev := termvt.MouseEvent{
		Action:  termvt.MouseAction(action),
		Button:  termvt.MouseButton(button),
		Mods:    termvt.MouseMods(mods),
		Col:     col,
		Row:     row,
		CellWPx: cellW,
		CellHPx: cellH,
	}
	if ut := s.desk.findUserShell(id, name); ut != nil {
		if !ut.running.Load() {
			return "终端已结束"
		}
		if _, err := ut.sess.SendMouse(ev); err != nil {
			return err.Error()
		}
		return "ok"
	}
	a, _ := s.desk.agentOf(id)
	if a == nil || a.Config.ProcessManager == nil {
		return "没有在跑的会话"
	}
	if err := a.Config.ProcessManager.SendTerminalMouse(name, ev); err != nil {
		return err.Error()
	}
	return "ok"
}

// SetSessionTerminalPrivacy turns manual AI-visibility protection on or off
// for a running terminal in session id.
func (s *AgentService) SetSessionTerminalPrivacy(id, name string, enabled bool) string {
	if ut := s.desk.findUserShell(id, name); ut != nil {
		ut.privacy.Store(enabled)
		s.desk.emitUserTermUpdateNow(id, name)
		return "ok"
	}
	a, _ := s.desk.agentOf(id)
	if a == nil || a.Config.ProcessManager == nil {
		return "没有在跑的会话"
	}
	if err := a.Config.ProcessManager.SetTerminalPrivacy(name, enabled); err != nil {
		return err.Error()
	}
	return "ok"
}

// ResolvedTerminalPathVO describes a terminal file path token resolved against
// the terminal's working directory and session workspace roots.
type ResolvedTerminalPathVO struct {
	Exists  bool   `json:"exists"`
	IsDir   bool   `json:"isDir"`
	AbsPath string `json:"absPath,omitempty"`
	Name    string `json:"name,omitempty"`
	Root    string `json:"root,omitempty"`
	Label   string `json:"label,omitempty"`
	Line    int    `json:"line,omitempty"`
}

var (
	termPathLineColRe = regexp.MustCompile(`^(.*?):(\d+)(?::(\d+))?$`)
	termPathHashLRe   = regexp.MustCompile(`^(.*?)#L(\d+)(?:C\d+)?$`)
)

func splitTerminalPathAndLine(raw string) (path string, line int) {
	s := strings.TrimSpace(raw)
	if m := termPathLineColRe.FindStringSubmatch(s); m != nil && m[1] != "" {
		n, _ := strconv.Atoi(m[2])
		return m[1], n
	}
	if m := termPathHashLRe.FindStringSubmatch(s); m != nil && m[1] != "" {
		n, _ := strconv.Atoi(m[2])
		return m[1], n
	}
	return s, 0
}

// ResolveTerminalPath resolves a path clicked in the terminal (supporting `~/`,
// absolute paths, relative paths, and `:line[:col]` / `#Lline` suffixes).
func (s *AgentService) ResolveTerminalPath(sessionID, termDir, rawPath string) ResolvedTerminalPathVO {
	path, line := splitTerminalPathAndLine(rawPath)
	if path == "" {
		return ResolvedTerminalPathVO{}
	}
	if strings.HasPrefix(path, "~/") {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			path = filepath.Join(home, path[2:])
		}
	}

	var primary string
	var additional []string
	if s.desk != nil && sessionID != "" {
		primary, additional = s.desk.sessionRoots(sessionID)
	}
	labels := rootLabels(primary, additional)

	var candidates []string
	if filepath.IsAbs(path) {
		candidates = []string{filepath.Clean(path)}
	} else {
		if termDir != "" {
			candidates = append(candidates, filepath.Join(termDir, path))
		}
		if primary != "" && primary != termDir {
			candidates = append(candidates, filepath.Join(primary, path))
		}
		for _, r := range additional {
			if r != "" && r != termDir && r != primary {
				candidates = append(candidates, filepath.Join(r, path))
			}
		}
	}

	for _, cand := range candidates {
		abs, err := filepath.Abs(cand)
		if err != nil {
			continue
		}
		info, err := os.Stat(abs)
		if err != nil {
			continue
		}
		root := ""
		label := ""
		checkRoots := make([]string, 0, 1+len(additional))
		if primary != "" {
			checkRoots = append(checkRoots, primary)
		}
		checkRoots = append(checkRoots, additional...)
		for _, r := range checkRoots {
			if r == "" {
				continue
			}
			cleanR := filepath.Clean(r)
			prefix := cleanR + string(os.PathSeparator)
			if cleanR == string(os.PathSeparator) {
				prefix = cleanR
			}
			if abs == cleanR || strings.HasPrefix(abs, prefix) {
				root = cleanR
				label = labels[r]
				break
			}
		}
		return ResolvedTerminalPathVO{
			Exists:  true,
			IsDir:   info.IsDir(),
			AbsPath: abs,
			Name:    filepath.Base(abs),
			Root:    root,
			Label:   label,
			Line:    line,
		}
	}
	return ResolvedTerminalPathVO{}
}

// SetInputMethod switches the OS keyboard input source ("en" for English/ASCII,
// "zh" for Chinese) when the desktop window is active. No-op in headless mode
// or on platforms without native IME switching.
func (s *AgentService) SetInputMethod(mode string) {
	if s.desk == nil || !s.desk.hasUI() {
		return
	}
	platformSetInputMethod(mode)
}

func validTerminalPanelWidth(px int) bool {
	return px >= terminalPanelMinWidth && px <= terminalPanelMaxWidth
}

// SetTerminalPanelWidth remembers the right-side terminal panel width in
// desktop_ui.json, refusing out-of-bounds values.
func (s *AgentService) SetTerminalPanelWidth(px int) {
	if !validTerminalPanelWidth(px) {
		return
	}
	updateUIState(func(st *uiState) bool {
		if st.TerminalPanelWidth == px {
			return false
		}
		st.TerminalPanelWidth = px
		return true
	})
}

func (d *desktopApp) bindTerminalUpdates(a *agent.AIAgent, sm *session.Manager, fallbackID string) {
	if a == nil || a.Config.ProcessManager == nil {
		return
	}
	pm := a.Config.ProcessManager
	pm.EnableTerminal(defaultDesktopTermCols, defaultDesktopTermRows)
	pm.BindTerminalOutput(func(name string) {
		sid := fallbackID
		if sm != nil {
			if cur := sm.Current(); cur != nil && cur.ID != "" {
				sid = cur.ID
			}
		}
		d.handleTerminalUpdate(sid, name)
	})
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
