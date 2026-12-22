package agent

import (
	"testing"

	"github.com/monsterxx03/tachi/agent/tools"
	"github.com/monsterxx03/tachi/config"
)

// TestBrowserToolsGating pins the two conditions for the managed-browser tools: the frontend
// must be the desktop (its panel is the interface) AND config.browser.enabled must be on
// (default off). ReloadTools must also take them away when the switch is turned off, since
// RegisterTools only ever adds.
func TestBrowserToolsGating(t *testing.T) {
	names := []string{
		tools.ToolNameBrowserOpen,
		tools.ToolNameBrowserSnapshot,
		tools.ToolNameBrowserAct,
		tools.ToolNameBrowserTabs,
		tools.ToolNameBrowserWait,
		tools.ToolNameBrowserEval,
	}
	has := func(a *AIAgent) bool {
		for _, n := range names {
			if a.Config.ToolRegistry.GetTool(n) == nil {
				return false
			}
		}
		return true
	}

	mk := func(frontend, enabled bool) *AIAgent {
		a := newTestAgent(t, &mockStreamProvider{name: "anthropic"})
		a.Config.FullConfig = &config.Config{}
		a.Config.FullConfig.Browser.Enabled = enabled
		a.Frontend.BrowserToolsEnabled = frontend
		a.RegisterTools()
		return a
	}

	if has(mk(false, true)) {
		t.Error("non-desktop frontend must never get browser tools, even with browser.enabled")
	}
	if has(mk(true, false)) {
		t.Error("desktop with browser.enabled=false (the default) must not get browser tools")
	}
	a := mk(true, true)
	if !has(a) {
		t.Fatal("desktop + browser.enabled=true should register all browser tools")
	}
	// Turning the switch off must drop them from a live agent.
	a.Config.FullConfig.Browser.Enabled = false
	if err := a.ReloadTools(); err != nil {
		t.Fatalf("ReloadTools: %v", err)
	}
	if has(a) {
		t.Error("ReloadTools must unregister browser tools once browser.enabled is off")
	}
}
