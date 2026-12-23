package agent

import (
	"strings"
	"testing"

	"github.com/monsterxx03/tachi/agent/systemreminder"
	"github.com/monsterxx03/tachi/agent/tools"
	"github.com/monsterxx03/tachi/config"
	"github.com/monsterxx03/tachi/llm"
	"github.com/monsterxx03/tachi/pkg/logger"
)

type stubBrowserTabs struct {
	tabs map[string][]systemreminder.BrowserTab
}

func (s *stubBrowserTabs) BrowserTabs(scope string) []systemreminder.BrowserTab {
	return s.tabs[scope]
}

type stubAgentUserTerminals struct {
	list  map[string][]tools.UserTerminalInfo
	snaps map[string]*tools.UserTerminalSnapshot
}

func (s *stubAgentUserTerminals) ListUserTerminals(sessionID string) []tools.UserTerminalInfo {
	return s.list[sessionID]
}

func (s *stubAgentUserTerminals) ReadUserTerminal(sessionID, name string) (*tools.UserTerminalSnapshot, error) {
	return s.snaps[sessionID+":"+name], nil
}

func TestPanelContextRemindersAndReadTerminalWiring(t *testing.T) {
	browserTabs := &stubBrowserTabs{
		tabs: map[string][]systemreminder.BrowserTab{
			"conv-1": {
				{ID: "tab-1", Title: "Bilibili", URL: "https://www.bilibili.com/", Active: true},
			},
		},
	}
	userTerms := &stubAgentUserTerminals{
		list: map[string][]tools.UserTerminalInfo{
			"sess-1": {
				{Name: "shell-1", Dir: "/repo", Command: "zsh", Foreground: "vite", Running: true},
			},
		},
		snaps: map[string]*tools.UserTerminalSnapshot{
			"sess-1:shell-1": {
				UserTerminalInfo: tools.UserTerminalInfo{Name: "shell-1", Dir: "/repo", Command: "zsh", Foreground: "vite", Running: true},
				Plain:            "ERR_CONNECTION_REFUSED on :5173\n",
			},
		},
	}

	cfg := &config.Config{}
	cfg.Browser.Enabled = true

	a, _, err := NewAIAgentWithConfig(t.Context(), AgentConfig{
		Resolved:             &llm.ResolvedProvider{Provider: &mockStreamProvider{name: "anthropic"}},
		Logger:               logger.Default(),
		FullConfig:           cfg,
		SystemConfig:         SystemConfigFromConfig(cfg),
		BrowserToolsEnabled:  true,
		BrowserStateProvider: browserTabs,
		UserTerminals:        userTerms,
		DisableMCP:           true,
		DisableSkills:        true,
	})
	if err != nil {
		t.Fatalf("NewAIAgentWithConfig: %v", err)
	}
	t.Cleanup(a.Close)

	// ReadTerminal tool must be registered when UserTerminals is provided.
	readTool := a.GetTool(tools.ToolNameReadTerminal)
	if readTool == nil {
		t.Fatal("expected ReadTerminal tool to be registered")
	}
	out, err := readTool.ExecuteContext(tools.WithSessionID(t.Context(), "sess-1"), `{"name":"shell-1"}`)
	if err != nil {
		t.Fatalf("ReadTerminal execute: %v", err)
	}
	if !strings.Contains(out, "ERR_CONNECTION_REFUSED") {
		t.Fatalf("expected terminal output, got:\n%s", out)
	}

	// Both reminders fire on the first user turn with matching session/conversation.
	rctx := systemreminder.Context{
		SessionID:           "sess-1",
		LogicalConversation: "conv-1",
	}
	block := a.collectReminders(t.Context(), rctx)
	for _, want := range []string{
		"https://www.bilibili.com/",
		"BrowserSnapshot",
		`"shell-1"`,
		"running: vite",
		"ReadTerminal",
	} {
		if !strings.Contains(block, want) {
			t.Errorf("reminder block missing %q:\n%s", want, block)
		}
	}

	// Second turn with unchanged state stays silent for both panel reminders.
	block2 := a.collectReminders(t.Context(), rctx)
	if strings.Contains(block2, "bilibili.com") || strings.Contains(block2, "shell-1") {
		t.Errorf("unchanged panel state should not repeat:\n%s", block2)
	}

	// Turning off config.browser.enabled silences browser reminder even after reset.
	cfg.Browser.Enabled = false
	a.resetRemindersForNewSession()
	block3 := a.collectReminders(t.Context(), rctx)
	if strings.Contains(block3, "bilibili.com") {
		t.Errorf("disabled browser must not emit browser reminder:\n%s", block3)
	}
	if !strings.Contains(block3, "shell-1") {
		t.Errorf("reset should re-emit user terminal reminder:\n%s", block3)
	}
}

func TestReadTerminalAbsentWithoutProvider(t *testing.T) {
	a := newTestAgent(t, &mockStreamProvider{name: "anthropic"})
	a.RegisterTools()
	if a.GetTool(tools.ToolNameReadTerminal) != nil {
		t.Fatal("ReadTerminal must not be registered when UserTerminals is nil")
	}
}
