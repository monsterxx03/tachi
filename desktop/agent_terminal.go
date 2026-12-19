package main

// Session terminal read/resize bindings and live output event routing.
//
// Each desktop session enables libghostty-vt on its ProcessManager so running
// background commands and auto-backgrounded long commands render live colored
// HTML for the right-side terminal panel while giving the AI clean plain text.
// Finished terminals stay viewable via the bounded archive in ProcessManager
// until the session's agent is closed.

import (
	"github.com/monsterxx03/tachi/agent"
	"github.com/monsterxx03/tachi/agent/tools"
	"github.com/monsterxx03/tachi/session"
)

const (
	terminalUpdatedEvent = "agent:terminal_updated"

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

// ListSessionTerminals returns running terminals first (AI commands and user
// auxiliary shells), then recently finished snapshots of session id. Never returns nil.
func (s *AgentService) ListSessionTerminals(id string) []TerminalEntryVO {
	out := make([]TerminalEntryVO, 0)
	if a, _ := s.desk.agentOf(id); a != nil && a.Config.ProcessManager != nil {
		for _, e := range a.Config.ProcessManager.ListTerminalEntries() {
			out = append(out, TerminalEntryVO{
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
				EchoOff:       e.EchoOff,
				Privacy:       e.Privacy,
				WaitingInput:  e.WaitingInput,
				WaitingReason: e.WaitingReason,
			})
		}
	}
	shells := s.desk.listUserShells(id)
	// Place running AI tasks first, then finished AI tasks, and append user shells
	// chronologically on the right so newly opened shells always land at the rightmost tab.
	var runningTasks, finishedTasks []TerminalEntryVO
	for _, e := range out {
		if e.Running {
			runningTasks = append(runningTasks, e)
		} else {
			finishedTasks = append(finishedTasks, e)
		}
	}
	merged := make([]TerminalEntryVO, 0, len(runningTasks)+len(finishedTasks)+len(shells))
	merged = append(merged, runningTasks...)
	merged = append(merged, finishedTasks...)
	merged = append(merged, shells...)
	return merged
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
		return "ok"
	}
	a, _ := s.desk.agentOf(id)
	if a == nil || a.Config.ProcessManager == nil {
		return "没有在跑的会话"
	}
	if err := a.Config.ProcessManager.ResizeTerminal(name, uint16(cols), uint16(rows)); err != nil {
		return err.Error()
	}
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
func (s *AgentService) DismissSessionTerminal(id, name string) string {
	if removed, found := s.desk.dismissUserShell(id, name); found {
		if !removed {
			return "终端仍在运行"
		}
		return "ok"
	}
	a, _ := s.desk.agentOf(id)
	if a == nil || a.Config.ProcessManager == nil {
		return "没有在跑的会话"
	}
	if !a.Config.ProcessManager.DismissTerminal(name) {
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
		s.desk.scheduleUserTermUpdate(id, name)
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

// SetInputMethod switches the OS keyboard input source ("en" for English/ASCII,
// "zh" for Chinese) when the desktop window is active. No-op in headless mode
// or on platforms without native IME switching.
func (s *AgentService) SetInputMethod(mode string) {
	if s.desk == nil || !s.desk.terminalCapable() {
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
	if !d.terminalCapable() || a == nil || a.Config.ProcessManager == nil {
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
		d.emit(terminalUpdatedEvent, map[string]any{
			"sessionId": sid,
			"name":      name,
		})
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

// Ensure tools import is used cleanly across builds.
var _ = (*tools.ProcessManager)(nil)
