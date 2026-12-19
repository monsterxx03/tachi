package tui

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
)

const (
	tuiTermCols         uint16 = 100
	tuiTermRows         uint16 = 30
	termTakeoverMaxLine        = 4
)

// termOutputMsg notifies the TUI Update loop that a live terminal updated or
// finished, so it can show, refresh, or dismiss the interactive takeover card.
type termOutputMsg struct{}

// termTakeoverState holds the bottom interactive card shown when a running
// command (foreground or background) pauses waiting for human input (e.g. a
// sudo password, yes/no confirmation, or interactive CLI prompt).
type termTakeoverState struct {
	name    string
	command string
	reason  string
	echoOff bool
	lines   []string
	input   []rune
	errMsg  string
}

func (m *Model) enableTUITerminal() {
	if m.agent == nil || m.agent.Config.ProcessManager == nil {
		return
	}
	m.agent.Config.ProcessManager.EnableTerminal(tuiTermCols, tuiTermRows)
}

func (m *Model) bindTUITerminalWatcher(p *tea.Program) func() {
	if m.agent == nil || m.agent.Config.ProcessManager == nil {
		return func() {}
	}
	pm := m.agent.Config.ProcessManager
	// Never call p.Send from the terminal callback itself. The callback can fire
	// synchronously inside Update: submitting the takeover card (Enter) writes to
	// the PTY, and writeInputToSession emits the update before it returns. And
	// Program.Send blocks until the event loop reads the message — the very
	// goroutine that is still inside Update — which deadlocks the whole UI, spinner
	// included. So the callback only pokes a one-slot channel and a goroutine of
	// ours forwards the wake-up; bursts coalesce because the handler re-reads the
	// live terminal state anyway.
	wake := make(chan struct{}, 1)
	done := make(chan struct{})
	go func() {
		for {
			select {
			case <-done:
				return
			case <-wake:
				p.Send(termOutputMsg{})
			}
		}
	}()
	pm.BindTerminalOutput(func(_ string) {
		select {
		case wake <- struct{}{}:
		default:
		}
	})
	return func() {
		pm.BindTerminalOutput(nil)
		close(done)
	}
}

func (m *Model) canShowTermTakeover() bool {
	return m.state == stateIdle || turnRunning(m.state)
}

// syncTermTakeover inspects live terminals for any command waiting on human
// input and opens, updates, or closes m.termTakeover accordingly.
func (m *Model) syncTermTakeover() {
	if m.agent == nil || m.agent.Config.ProcessManager == nil {
		return
	}
	pm := m.agent.Config.ProcessManager
	entries := pm.ListTerminalEntries()

	var waitingName string
	for _, e := range entries {
		if e.Running && e.Interactive && e.WaitingInput {
			if e.Name == m.dismissedTerm {
				continue
			}
			waitingName = e.Name
			break
		}
	}

	if waitingName == "" {
		if m.termTakeover != nil {
			m.termTakeover = nil
			m.layout()
		}
		// Clear dismissedTerm once that terminal is no longer waiting/running.
		if m.dismissedTerm != "" {
			stillWaiting := false
			for _, e := range entries {
				if e.Name == m.dismissedTerm && e.Running && e.WaitingInput {
					stillWaiting = true
					break
				}
			}
			if !stillWaiting {
				m.dismissedTerm = ""
			}
		}
		return
	}

	snap, ok := pm.TerminalSnapshot(waitingName)
	if !ok || snap == nil || !snap.Running || !snap.WaitingInput {
		if m.termTakeover != nil {
			m.termTakeover = nil
			m.layout()
		}
		return
	}

	var prevInput []rune
	if m.termTakeover != nil && m.termTakeover.name == waitingName {
		prevInput = m.termTakeover.input
	}
	m.termTakeover = &termTakeoverState{
		name:    snap.Name,
		command: snap.Command,
		reason:  snap.WaitingReason,
		echoOff: snap.EchoOff,
		lines:   tailNonEmptyLines(snap.Plain, termTakeoverMaxLine),
		input:   prevInput,
	}
	m.layout()
}

func tailNonEmptyLines(plain string, maxLines int) []string {
	raw := strings.Split(plain, "\n")
	nonEmpty := make([]string, 0, len(raw))
	for _, line := range raw {
		trimmed := strings.TrimRight(line, " \r\t")
		if strings.TrimSpace(trimmed) != "" {
			nonEmpty = append(nonEmpty, trimmed)
		}
	}
	if len(nonEmpty) > maxLines {
		nonEmpty = nonEmpty[len(nonEmpty)-maxLines:]
	}
	return nonEmpty
}

func (m *Model) handleKeyTermTakeover(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if m.termTakeover == nil {
		return m, nil
	}
	s := msg.String()
	// Keep chat scroll keys working while the takeover prompt is open.
	// Leave ctrl+d free so EOF can be sent to the waiting terminal below.
	if s == "pgup" || s == "pgdown" || s == "ctrl+u" {
		m.chatview, _ = m.chatview.Update(msg)
		return m, nil
	}

	pm := m.agent.Config.ProcessManager
	name := m.termTakeover.name

	switch s {
	case "ctrl+c":
		m.termTakeover.input = nil
		if err := pm.WriteTerminalInput(name, []byte("\x03")); err != nil {
			m.termTakeover.errMsg = err.Error()
		}
		return m, nil
	case "ctrl+d":
		if err := pm.WriteTerminalInput(name, []byte("\x04")); err != nil {
			m.termTakeover.errMsg = err.Error()
		}
		return m, nil
	case "esc":
		m.dismissedTerm = name
		m.termTakeover = nil
		m.layout()
		return m, nil
	case "enter":
		payload := string(m.termTakeover.input) + "\r"
		m.termTakeover.input = nil
		m.termTakeover.errMsg = ""
		if err := pm.WriteTerminalInput(name, []byte(payload)); err != nil {
			m.termTakeover.errMsg = err.Error()
		}
		return m, nil
	case "backspace":
		if n := len(m.termTakeover.input); n > 0 {
			m.termTakeover.input = m.termTakeover.input[:n-1]
		}
		return m, nil
	case "up":
		if len(m.termTakeover.input) == 0 {
			_ = pm.WriteTerminalInput(name, []byte("\x1b[A"))
		}
		return m, nil
	case "down":
		if len(m.termTakeover.input) == 0 {
			_ = pm.WriteTerminalInput(name, []byte("\x1b[B"))
		}
		return m, nil
	case "tab":
		if len(m.termTakeover.input) == 0 {
			_ = pm.WriteTerminalInput(name, []byte("\t"))
		}
		return m, nil
	case "space":
		m.termTakeover.input = append(m.termTakeover.input, ' ')
		return m, nil
	default:
		key := msg.Key()
		if key.Text != "" && key.Mod&(tea.ModCtrl|tea.ModAlt) == 0 {
			m.termTakeover.input = append(m.termTakeover.input, []rune(key.Text)...)
		}
		return m, nil
	}
}

func (m *Model) termTakeoverHeight() int {
	if m.termTakeover == nil {
		return 0
	}
	// Header + preview lines (at least 1) + input row + hint row.
	preview := max(len(m.termTakeover.lines), 1)
	return 1 + preview + 1 + 1
}

func (m *Model) renderTermTakeover() string {
	t := m.termTakeover
	if t == nil {
		return ""
	}
	var b strings.Builder

	reason := t.reason
	if reason == "" {
		reason = "等待输入"
	}
	header := fmt.Sprintf(" 终端等待输入 · %s (%s)", reason, t.name)
	if t.echoOff {
		header += "  [密码已隐藏]"
	}
	b.WriteString(confirmLabelStyle.Render(header))
	b.WriteByte('\n')

	if len(t.lines) == 0 {
		b.WriteString("  " + dimStyle.Render(t.command))
		b.WriteByte('\n')
	} else {
		for _, line := range t.lines {
			b.WriteString("  " + subtextStyle.Render(line))
			b.WriteByte('\n')
		}
	}

	shownInput := string(t.input)
	if t.echoOff {
		shownInput = strings.Repeat("•", len(t.input))
	}
	b.WriteString("  " + confirmKeyAllowStyle.Render(">") + " " + shownInput + "█")
	b.WriteByte('\n')

	hint := "  Enter 发送 · Ctrl+C 中止命令 · Esc 暂时隐藏"
	if t.errMsg != "" {
		hint = "  " + confirmKeyDenyStyle.Render(t.errMsg)
	} else {
		hint = dimStyle.Render(hint)
	}
	b.WriteString(hint)
	return b.String()
}
