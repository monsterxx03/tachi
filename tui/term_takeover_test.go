package tui

import (
	"context"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/stretchr/testify/require"

	"github.com/monsterxx03/tachi/agent"
	"github.com/monsterxx03/tachi/agent/tools"
)

func TestTermTakeover_PasswordMaskingAndSubmit(t *testing.T) {
	pm := tools.NewProcessManager()
	pm.EnableTerminal(80, 24)
	t.Cleanup(pm.KillAll)

	m := testModel()
	m.agent = &agent.AIAgent{Config: agent.AgentConfig{ProcessManager: pm}}
	m.setState(stateStreaming)

	_, err := pm.Start(context.Background(), "sudo-job", `stty -echo; printf 'Password: '; read secret; stty echo; printf '\nDONE len=%d\n' "${#secret}"`)
	require.NoError(t, err)

	require.Eventually(t, func() bool {
		m.syncTermTakeover()
		return m.termTakeover != nil && m.termTakeover.echoOff
	}, 5*time.Second, 25*time.Millisecond)

	// Typing password characters must mask them in rendered output (never plaintext).
	for _, r := range "abc123" {
		m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	rendered := m.renderTermTakeover()
	require.Contains(t, rendered, "[密码已隐藏]")
	require.Contains(t, rendered, "••••••")
	require.NotContains(t, rendered, "abc123")

	// Pressing Enter delivers the secret and unblocks the command.
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})

	require.Eventually(t, func() bool {
		snap, ok := pm.TerminalSnapshot("sudo-job")
		return ok && !snap.Running && strings.Contains(snap.Plain, "DONE len=6")
	}, 5*time.Second, 25*time.Millisecond)

	// Once finished, syncTermTakeover closes the takeover card automatically.
	m.syncTermTakeover()
	require.Nil(t, m.termTakeover)
}

func TestTermTakeover_EscDismissesAndCtrlCInterrupts(t *testing.T) {
	pm := tools.NewProcessManager()
	pm.EnableTerminal(80, 24)
	t.Cleanup(pm.KillAll)

	m := testModel()
	m.agent = &agent.AIAgent{Config: agent.AgentConfig{ProcessManager: pm}}
	m.setState(stateStreaming)

	_, err := pm.Start(context.Background(), "ask-job", `printf 'Continue (yes/no)? '; read ans; echo "$ans"`)
	require.NoError(t, err)

	require.Eventually(t, func() bool {
		m.syncTermTakeover()
		return m.termTakeover != nil && m.termTakeover.name == "ask-job"
	}, 5*time.Second, 25*time.Millisecond)

	// Esc hides the prompt without killing the process.
	m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	require.Nil(t, m.termTakeover)
	require.Equal(t, "ask-job", m.dismissedTerm)

	// Re-open manually by clearing dismissedTerm, then verify Ctrl+C interrupts the command.
	m.dismissedTerm = ""
	m.syncTermTakeover()
	require.NotNil(t, m.termTakeover)

	m.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	require.Eventually(t, func() bool {
		snap, ok := pm.TerminalSnapshot("ask-job")
		return ok && !snap.Running
	}, 5*time.Second, 25*time.Millisecond)
}

func TestTermTakeover_IgnoresSpecialKeysAndForwardsCtrlD(t *testing.T) {
	pm := tools.NewProcessManager()
	pm.EnableTerminal(80, 24)
	t.Cleanup(pm.KillAll)

	m := testModel()
	m.agent = &agent.AIAgent{Config: agent.AgentConfig{ProcessManager: pm}}
	m.setState(stateStreaming)

	_, err := pm.Start(context.Background(), "eof-job", `printf 'Continue (yes/no)? '; cat >/dev/null`)
	require.NoError(t, err)

	require.Eventually(t, func() bool {
		m.syncTermTakeover()
		return m.termTakeover != nil && m.termTakeover.name == "eof-job"
	}, 5*time.Second, 25*time.Millisecond)

	// Non-printable navigation/function keys must not append literal names like "left" or "f1".
	for _, code := range []rune{tea.KeyLeft, tea.KeyRight, tea.KeyHome, tea.KeyEnd, tea.KeyDelete, tea.KeyF1} {
		m.Update(tea.KeyPressMsg{Code: code})
	}
	require.Empty(t, m.termTakeover.input)

	// Ctrl+D must reach the waiting terminal as EOF instead of scrolling the chatview.
	m.Update(tea.KeyPressMsg{Code: 'd', Mod: tea.ModCtrl})
	require.Eventually(t, func() bool {
		snap, ok := pm.TerminalSnapshot("eof-job")
		return ok && !snap.Running
	}, 5*time.Second, 25*time.Millisecond)
}
