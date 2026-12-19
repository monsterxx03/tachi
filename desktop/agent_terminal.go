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
	Name          string `json:"name"`
	Command       string `json:"command"`
	Status        string `json:"status"`
	Running       bool   `json:"running"`
	Interactive   bool   `json:"interactive"`
	ExitCode      int    `json:"exitCode"`
	StartedAt     string `json:"startedAt"`
	FinishedAt    string `json:"finishedAt,omitempty"`
	Title         string `json:"title,omitempty"`
	Cols          int    `json:"cols"`
	Rows          int    `json:"rows"`
	Plain         string `json:"plain"`
	HTML          string `json:"html"`
	EchoOff       bool   `json:"echoOff,omitempty"`
	Privacy       bool   `json:"privacy,omitempty"`
	WaitingInput  bool   `json:"waitingInput,omitempty"`
	WaitingReason string `json:"waitingReason,omitempty"`
}

// ListSessionTerminals returns running terminals first, then recently finished
// terminal snapshots of session id. Never returns nil.
func (s *AgentService) ListSessionTerminals(id string) []TerminalEntryVO {
	a, _ := s.desk.agentOf(id)
	if a == nil || a.Config.ProcessManager == nil {
		return []TerminalEntryVO{}
	}
	entries := a.Config.ProcessManager.ListTerminalEntries()
	out := make([]TerminalEntryVO, 0, len(entries))
	for _, e := range entries {
		out = append(out, TerminalEntryVO{
			Name:          e.Name,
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
	return out
}

// GetTerminalSnapshot returns the live or archived screen for terminal name in
// session id, or nil if no such terminal exists.
func (s *AgentService) GetTerminalSnapshot(id, name string) *TerminalSnapshotVO {
	if name == "" {
		return nil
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
		Name:          snap.Name,
		Command:       snap.Command,
		Status:        string(snap.Status),
		Running:       snap.Running,
		Interactive:   snap.Interactive,
		ExitCode:      snap.ExitCode,
		StartedAt:     snap.StartedAt,
		FinishedAt:    snap.FinishedAt,
		Title:         snap.Title,
		Cols:          int(snap.Cols),
		Rows:          int(snap.Rows),
		Plain:         snap.Plain,
		HTML:          snap.HTML,
		EchoOff:       snap.EchoOff,
		Privacy:       snap.Privacy,
		WaitingInput:  snap.WaitingInput,
		WaitingReason: snap.WaitingReason,
	}
}

// ResizeSessionTerminal updates a live terminal's grid size (clamped safely).
func (s *AgentService) ResizeSessionTerminal(id, name string, cols, rows int) string {
	a, _ := s.desk.agentOf(id)
	if a == nil || a.Config.ProcessManager == nil {
		return "没有在跑的会话"
	}
	cols = clampInt(cols, minTermCols, maxTermCols)
	rows = clampInt(rows, minTermRows, maxTermRows)
	if err := a.Config.ProcessManager.ResizeTerminal(name, uint16(cols), uint16(rows)); err != nil {
		return err.Error()
	}
	return "ok"
}

// DismissSessionTerminal removes a finished or stopped terminal tab from the
// session's archive so it no longer appears in the right-side terminal panel.
func (s *AgentService) DismissSessionTerminal(id, name string) string {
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
	a, _ := s.desk.agentOf(id)
	if a == nil || a.Config.ProcessManager == nil {
		return "没有在跑的会话"
	}
	if err := a.Config.ProcessManager.SetTerminalPrivacy(name, enabled); err != nil {
		return err.Error()
	}
	return "ok"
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
