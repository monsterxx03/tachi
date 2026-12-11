package agent

import (
	"context"

	"github.com/monsterxx03/tachi/agent/mcp"
	"github.com/monsterxx03/tachi/agent/tools"
	"github.com/monsterxx03/tachi/llm"
	"github.com/monsterxx03/tachi/pkg/logger"
)

// forkTool creates a suitable copy of a tool for a child agent.
// Most tools can be shared by pointer, but tools with per-instance
// mutable state (like ReadTool's file cache) need a fresh instance
// to prevent subagent reads from polluting the parent's cache.
func forkTool(t tools.Tool, tracker *tools.FileTracker) tools.Tool {
	switch t.(type) {
	case *tools.ReadTool:
		rt := tools.NewReadTool()
		rt.SetTracker(tracker)
		return rt
	case *tools.WriteTool:
		wt := tools.NewWriteTool()
		wt.SetTracker(tracker)
		return wt
	case *tools.EditTool:
		et := tools.NewEditTool()
		et.SetTracker(tracker)
		return et
	}
	return t
}

// extraForkTools returns the tools a fork gets on top of its parent's whitelist. Kept
// as a pure function so the rule is testable without building an agent.
func extraForkTools(cfg ForkConfig) []tools.Tool {
	if cfg.ForReview {
		return []tools.Tool{tools.ReportFindingTool{}}
	}
	return nil
}

// ForkConfig controls child agent creation from a parent AIAgent.
type ForkConfig struct {
	Provider      llm.Provider // required — LLM provider
	MaxIterations int          // 0 = unlimited
	MaxTokens     int          // 0 = default (4096)
	AllowedTools  []string     // empty = copy all parent tools
	// ForReview marks a code-review fork. It gets tools.ReportFindingTool on top of
	// the whitelist — the tool that records a finding as a session record. It is
	// deliberately NOT in the main registry: the agent has no business declaring
	// findings about its own work, and a review fork is the only place that output is
	// consumed.
	ForReview bool
	NoMCP     bool           // true = don't inherit shared MCP Manager
	Logger    *logger.Logger // nil = use parent logger
	SessionID string         // logging hint
}

// ForkedAgent wraps a restricted child AIAgent created by Fork().
// Close() only cleans up the child's own resources — it does NOT
// kill shared ProcessManager or close shared MCP Manager, which
// remain owned by the parent.
type ForkedAgent struct {
	agent     *AIAgent
	sharedPM  *tools.ProcessManager
	sharedMCP *mcp.Manager
}

// Agent returns the internal AIAgent for configuration before running.
func (f *ForkedAgent) Agent() *AIAgent {
	return f.agent
}

// Close cleans up the child agent's own resources. It does NOT kill
// the shared ProcessManager or close the shared MCP Manager.
// Safe to call multiple times.
func (f *ForkedAgent) Close() {
	if f.agent == nil {
		return
	}
	f.agent.ClearToolRegistry()
	f.agent = nil
}

// Fork creates a restricted child AIAgent from the parent.
//
// The child shares the parent's MCP Manager and ProcessManager
// (Close on the child skips them), has its own tool registry
// filtered by AllowedTools, and does NOT inherit session manager,
// memory or the reminder collector.
func (a *AIAgent) Fork(cfg ForkConfig) *ForkedAgent {
	logger := cfg.Logger
	if logger == nil {
		logger = a.Config.Logger
	}
	// Bare child: SkipConfigure skips built-in tools / skills / reminders so
	// the child ends up with exactly the parent's (filtered) tool set below.
	// SkipConfigure guarantees no error, so the third return is ignored.
	resolved := &llm.ResolvedProvider{Provider: cfg.Provider}
	// Carry the resolved capability metadata so the child's vision fallback
	// (describeImagesIfNeeded) knows whether its model sees images natively,
	// and can pick a different configured provider as the description
	// delegate when it does not. FullConfig is passed along so the child can
	// resolve that delegate; the dedicated-provider Setup section in
	// NewAIAgentWithConfig is a no-op for typical configs (empty names).
	if name := cfg.Provider.ProviderName(); name != "" {
		resolved.Name = name
		if a.Config.FullConfig != nil {
			if pCfg := a.Config.FullConfig.ProviderConfig(name); pCfg != nil {
				resolved.SupportsVision = llm.ProviderConfigSupportsVision(pCfg)
			}
		}
	}
	child, _, _ := NewAIAgentWithConfig(context.Background(), AgentConfig{
		Resolved:       resolved,
		FullConfig:     a.Config.FullConfig,
		MaxIterations:  cfg.MaxIterations,
		Logger:         logger,
		PermissionMode: PermissionModeSkip, // sub-agents are non-interactive
		SkipConfigure:  true,
	})

	// Register allowed tools from parent, with a fresh per-child FileTracker
	// so subagent reads/edits never collide with the parent's cache or tracker.
	childTracker := tools.NewFileTracker()
	if len(cfg.AllowedTools) == 0 {
		// No whitelist — copy all parent tools.
		for _, name := range a.Config.ToolRegistry.GetToolNames() {
			if tool := a.Config.ToolRegistry.GetTool(name); tool != nil {
				child.Config.ToolRegistry.Register(forkTool(tool, childTracker))
			}
		}
	} else {
		// Whitelist mode.
		allowSet := make(map[string]bool, len(cfg.AllowedTools))
		for _, name := range cfg.AllowedTools {
			allowSet[name] = true
		}
		for _, name := range a.Config.ToolRegistry.GetToolNames() {
			if allowSet[name] {
				if tool := a.Config.ToolRegistry.GetTool(name); tool != nil {
					child.Config.ToolRegistry.Register(forkTool(tool, childTracker))
				}
			}
		}
	}

	// Review-only tools, added AFTER the whitelist copy so they do not have to appear
	// in DefaultReviewAllowedTools (which lists what the reviewer may READ).
	for _, t := range extraForkTools(cfg) {
		child.Config.ToolRegistry.Register(t)
	}

	child.SetReminderCollector(nil)

	// Share heavy resources with parent — Close won't tear them down.
	// Skip MCP sharing when NoMCP is set (e.g. ambient turns that
	// should only use the whitelisted tools without MCP).
	child.SetProcessManager(a.Config.ProcessManager)
	if a.Config.MCPManager != nil && !cfg.NoMCP {
		child.SetSharedMCP(a.Config.MCPManager)
	}

	// Share the bash permission policy (rules are read-only; session-scoped
	// "always allow" approvals propagate back to the parent's policy).
	child.SetPermissionPolicy(a.Config.PermissionPolicy)

	return &ForkedAgent{
		agent:     child,
		sharedPM:  a.Config.ProcessManager,
		sharedMCP: a.Config.MCPManager,
	}
}

// LoadSessionHistory loads all messages from the current session and
// converts them to LLM message format. Returns nil history when there
// is no active session or the session has no messages.
func (a *AIAgent) LoadSessionHistory() ([]llm.Message, error) {
	sm := a.SessionManager()
	if sm == nil {
		return nil, nil
	}

	sess := sm.Current()
	if sess == nil {
		return nil, nil
	}

	msgs, err := sm.LoadMessages()
	if err != nil {
		return nil, err
	}

	if len(msgs) == 0 {
		return nil, nil
	}

	return ConvertSessionToLLMMessages(msgs, a.Provider().Name(), sm)
}
