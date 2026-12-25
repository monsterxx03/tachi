package agent

import (
	"context"
	"errors"
	"os"
	"time"

	"github.com/monsterxx03/tachi/agent/hooks"
	"github.com/monsterxx03/tachi/agent/mcp"
	"github.com/monsterxx03/tachi/agent/memory"
	"github.com/monsterxx03/tachi/agent/systemreminder"
	"github.com/monsterxx03/tachi/agent/tools"
	"github.com/monsterxx03/tachi/browser"
	"github.com/monsterxx03/tachi/config"
	"github.com/monsterxx03/tachi/llm"
)

// deferredToolProviderAdapter adapts mcp.DeferredPool to the
// systemreminder.DeferredToolProvider interface.
type deferredToolProviderAdapter struct {
	a    *AIAgent
	pool *mcp.DeferredPool
}

// The reminder asks this per run (DeferredToolGate) and silently falls back to "yes" when the
// provider cannot answer, so a rename here would quietly stop silencing the block for runs that
// cannot use MCP. Checked at compile time for that reason.
var (
	_ systemreminder.DeferredToolGate         = (*deferredToolProviderAdapter)(nil)
	_ systemreminder.DeferredToolServerFilter = (*deferredToolProviderAdapter)(nil)
)

// Summaries is the per-server half of the reminder, offered only while the
// search reads sentences (the Jev matcher). Under the keyword matcher a reader
// needs the tool NAMES — they are what it matches on — so the reminder keeps
// the per-tool catalog and this returns nil.
func (a *deferredToolProviderAdapter) Summaries() []systemreminder.DeferredToolSummary {
	if !a.a.mcpSearchUsesJev() {
		return nil
	}
	summaries := a.a.mcpSummarizer(a.pool).Summaries()
	out := make([]systemreminder.DeferredToolSummary, 0, len(summaries))
	for _, s := range summaries {
		out = append(out, systemreminder.DeferredToolSummary{Server: s.Server, Text: s.Text, Source: s.Source})
	}
	return out
}

func (a *deferredToolProviderAdapter) All() []systemreminder.DeferredToolRecord {
	tools := a.pool.All()
	records := make([]systemreminder.DeferredToolRecord, len(tools))
	for i, t := range tools {
		records[i] = systemreminder.DeferredToolRecord{
			Name:        t.Name,
			Description: t.Description,
		}
	}
	return records
}

// AdmitsDeferredTools answers the run's half of the reminder (systemreminder.DeferredToolGate):
// may the run this block is being built for use MCP at all?
//
// The run's tool view is the answer, and it is read from the CONTEXT because that is where a run's
// view lives — this adapter belongs to the agent, which serves restricted runs (a /commit, a
// remote turn) and ordinary conversations alike. Both halves are required and that is one question
// here: the search tool loads a deferred tool and the loaded tool is only reachable through it, so
// advertising the pool to a run holding one half would be advertising a mechanism it cannot
// finish (toolView.admitsMCP states the same thing where the rule lives).
func (a *deferredToolProviderAdapter) AdmitsDeferredTools(ctx context.Context) bool {
	return toolViewFrom(ctx).admitsMCP()
}

func (a *deferredToolProviderAdapter) AdmitsMCPServer(ctx context.Context, server string) bool {
	return toolViewFrom(ctx).admitsMCPServer(server)
}

// configure wires up all agent sub-systems from the extracted system config.
// This is the internal implementation called by NewAIAgentWithConfig.
func (a *AIAgent) configure(ctx context.Context, sysCfg AgentSystemConfig) (*mcp.Manager, error) {
	// --- Memory backend (before skills — buildReminderCollector reads a.Config.Memory) ---
	if sysCfg.Memory.Type != "" {
		if err := a.initMemoryBackend(ctx, sysCfg.Memory); err != nil {
			a.Config.Logger.Error(ctx, "Memory: failed to init backend", err, "type", sysCfg.Memory.Type)
		}
	}

	// --- Skill system ---
	if a.Config.DisableSkills {
		// Non-interactive modes (e.g. `tachi -p`) skip skill discovery:
		// no skill store scan, no Skill tool registration, no skill
		// list reminder. The SkillListReminder stays nil — code paths
		// referencing it must nil-check (see buildReminderCollectorFrom).
		a.Config.Logger.Info(ctx, "Skills: disabled (non-interactive mode)")
	} else {
		a.initSkills()
	}

	// --- Bash permission policy (global config + project .tachi/permissions.yaml) ---
	// Caller should set permission policy via AgentConfig or SetPermissionPolicy before Configure.
	if a.Config.PermissionPolicy == nil && a.Config.FullConfig != nil {
		// The process's own tree — a frontend that knows better re-points it with
		// SetPermissionTrees before the first turn.
		a.Config.PermissionTrees = config.ProjectRootsFrom(config.FindProjectRoot(), nil)
		if len(a.Config.PermissionTrees) > 0 {
			a.Config.PermissionRoot = a.Config.PermissionTrees[0]
		}
		a.SetPermissionPolicy(NewPermissionPolicyFromConfig(a.Config.FullConfig, a.Config.PermissionTrees, a.Config.Logger))
	}

	// --- Reminder collector (after memory + skills, before MCP) ---
	if a.Config.DisableSystemReminders {
		// Non-interactive modes (e.g. `tachi -p`) want zero system reminders:
		// no date/git/project context, no skills catalog, no memory recall.
		// The no-op collector keeps later AddReminder calls (deferred MCP
		// tools, plan reminders) inert and safe.
		a.Config.Logger.Info(ctx, "System reminders: disabled (non-interactive mode)")
		a.Config.ReminderCollector = disabledReminderCollector{}
	} else {
		a.buildReminderCollectorFrom(SystemReminderConfig{
			GitReminder:         sysCfg.SystemReminder.GitReminder,
			MemoryRecallLimit:   sysCfg.Memory.RecallLimit,
			MemoryRecallTimeout: sysCfg.Memory.Timeout,
			Pprof:               &sysCfg.Debug.PPROF,
		})
	}

	// --- built-in tools + web search ---
	a.RegisterTools()

	// --- MCP servers (async) ---
	var mgr *mcp.Manager
	if a.Config.DisableMCP {
		// Non-interactive modes (e.g. `tachi -p`) skip MCP entirely:
		// no server connection, no MCPSearchTools registration, no
		// DeferredToolReminder. MCPManager stays nil — WaitForMCP /
		// MCPReady / DeferredPool / discoveredSet all nil-check.
		a.Config.Logger.Info(ctx, "MCP: disabled (non-interactive mode)")
	} else if !a.mcpOwned {
		// Shared MCP was injected via SetSharedMCP — reuse it. The owner
		// (e.g. channel.Manager) is responsible for ConnectAll/Close, so we
		// return nil here to keep the caller's `defer mgr.Close()` a no-op.
		// We still register the search tool and DeferredToolReminder so this
		// agent can use the shared deferred pool for tool discovery.
		a.attachSharedMCPReminder()
		searchTool := tools.NewMCPSearchToolsTool(a.mcpSearcher(a.DeferredPool()), a.Config.MCPManager)
		a.RegisterTool(searchTool)
	} else if len(sysCfg.MCPServers) > 0 {
		var err error
		mgr, err = a.initMCPAsync(ctx, sysCfg)
		if err != nil {
			a.Config.Logger.Error(ctx, "MCP: failed to start async init", err)
		}
	}

	// --- SubAgent tool ---
	if a.Config.SubagentRunner == nil {
		if a.Config.FullConfig != nil {
			a.SetupSubagentProvider(a.Config.FullConfig)
		}
		executor := a.newSubagentExecutor(sysCfg.Subagent)
		a.Config.SubagentRunner = executor
		a.RegisterTool(a.newSubagentTool(executor, sysCfg.ToolResult.ResultFileDir()))
	} else {
		// Custom SubagentRunner provided via AgentConfig — register the tool anyway, and
		// remember it is not ours to replace (see ReloadSubagent).
		a.subagentInjected = true
		a.RegisterTool(a.newSubagentTool(a.Config.SubagentRunner, sysCfg.ToolResult.ResultFileDir()))
	}

	// Hook system (after tools, so user command hooks can reference them).
	// An externally injected dispatcher (AgentConfig.HookDispatcher) wins —
	// skip parsing config hooks entirely in that case.
	if a.Config.HookDispatcher == nil {
		a.initHookSystemFrom(&sysCfg)
	} else {
		a.hooksInjected = true // the frontend's own dispatcher: not ours to replace
	}

	return mgr, nil
}

// initHookSystemFrom initialises the event hook dispatcher from an AgentSystemConfig.
func (a *AIAgent) initHookSystemFrom(sysCfg *AgentSystemConfig) {
	ctx := context.Background()

	if !sysCfg.Hooks.IsEnabled() {
		return
	}

	d := hooks.NewDispatcher(a.Config.Logger)

	// Load user-defined command hooks from config
	for event, cmds := range sysCfg.Hooks.Events {
		for _, cmd := range cmds {
			if cmd.Command == "" {
				continue
			}
			timeout := 5 * time.Second
			if cmd.Timeout != "" {
				if d, err := time.ParseDuration(cmd.Timeout); err == nil {
					timeout = d
				} else {
					a.Config.Logger.Warn(ctx, "Hooks: invalid command timeout, using default 5s", "timeout", cmd.Timeout, "error", err)
				}
			}
			async := true
			if cmd.Async != nil {
				async = *cmd.Async
			}
			d.RegisterCommand(event, hooks.Handler{
				Name:    cmd.Command,
				Command: cmd.Command,
				Timeout: timeout,
				Async:   async,
				Env:     cmd.Env,
			})
		}
	}

	// Auto-detect Herdr integration
	if sysCfg.Herdr.IsEnabled() && hooks.DetectHerdr() {
		handler := hooks.NewHerdrHandler()
		handler.SetLogger(a.Config.Logger)
		for event := range hooks.EventActions {
			evt := event
			d.RegisterCallback(evt, "herdr", func(ctx context.Context, e string, p []byte) {
				handler.Handle(ctx, e, p)
			})
		}
		a.Config.Logger.Info(ctx, "Hooks: Herdr integration enabled (auto-detected from HERDR_ENV)")
	}

	if len(d.Events()) > 0 {
		a.Config.HookDispatcher = d
		a.Config.Logger.Info(ctx, "Hooks: dispatcher initialized", "events", len(d.Events()))
	}
}

// attachSharedMCPReminder configures DeferredToolReminder for an agent
// that uses a shared deferred pool (injected via SetSharedMCP). Mirrors the
// final reminder-attach logic from connectMCPBackground, but skips the
// connection / discovery phase.
//
// It registers the reminder UNCONDITIONALLY — no "only when the pool already
// has tools" shortcut. The shared pool is populated in the background (see
// populateSharedMCP), so an agent built before the servers finished connecting
// would see an empty pool and never register; nothing would come back to
// register later. The reminder itself is the thing that copes with an empty
// pool (it stays silent until it has something to hint about), so registering
// it early is both correct and sufficient.
func (a *AIAgent) attachSharedMCPReminder() {
	a.ensureDeferredReminder()
}

// startMCPToolRefresher starts background tool list polling for HTTP MCP
// servers if enabled in config. The callback handles registry updates and
// system-reminder notification when tool changes are detected.
func (a *AIAgent) startMCPToolRefresher(ctx context.Context, cfg *config.Config) {
	if a.Config.MCPManager == nil {
		return
	}

	interval := cfg.MCPToolRefresh.RefreshInterval()
	if interval <= 0 {
		a.Config.Logger.Info(ctx, "MCP: tool list refresh disabled")
		return
	}

	// Only start if there are HTTP servers connected
	hasHTTPServer := false
	for _, srv := range cfg.MCPServers {
		if srv.Type == config.MCPTransportHTTP && srv.IsEnabled() {
			hasHTTPServer = true
			break
		}
	}
	if !hasHTTPServer {
		a.Config.Logger.Info(ctx, "MCP: no HTTP servers, skipping tool list refresher")
		return
	}

	a.Config.MCPManager.StartRefresher(ctx, interval, func(delta *mcp.ToolListDelta) {
		a.onMCPToolsRefreshed(delta)
	})
}

// onMCPToolsRefreshed handles tool list changes detected by the background
// refresher. It updates the tool registry (for eagerly-registered tools) and
// marks the DeferredToolReminder dirty so the LLM is notified.
func (a *AIAgent) onMCPToolsRefreshed(delta *mcp.ToolListDelta) {
	// 1. Remove tools from the active registry if they were eagerly registered.
	// delta.Removed already carries full names ("mcp__<server>__<tool>").
	for _, fullName := range delta.Removed {
		if a.Config.ToolRegistry.GetTool(fullName) != nil {
			a.Config.ToolRegistry.Unregister(fullName)
			a.Config.Logger.Info(context.Background(), "MCP: refresh unregistered from tool registry", "tool", fullName)
		}
	}

	// 2. For modified tools that were eagerly registered, re-register with new schema.
	for _, t := range delta.Modified {
		fullName := t.Name()
		if a.Config.ToolRegistry.GetTool(fullName) != nil {
			a.Config.ToolRegistry.Unregister(fullName)
			a.RegisterTool(t)
			a.Config.Logger.Info(context.Background(), "MCP: refresh re-registered with updated schema", "tool", fullName)
		}
	}

	// 3. Notify the LLM about newly available tools
	if len(delta.Added) > 0 {
		a.NotifyDeferredToolsAdded()
	}

	// 4. Log summary
	totalChanges := len(delta.Added) + len(delta.Removed) + len(delta.Modified)
	if totalChanges > 0 {
		a.Config.Logger.Info(context.Background(), "MCP: refresh applied changes",
			"total", totalChanges, "server", delta.ServerName,
			"added", len(delta.Added), "removed", len(delta.Removed), "modified", len(delta.Modified))
	}
}

// initMCPAsync is the internal variant that takes AgentSystemConfig.
func (a *AIAgent) initMCPAsync(ctx context.Context, sysCfg AgentSystemConfig) (*mcp.Manager, error) {
	mgr := mcp.NewManager(ctx, a.Config.FullConfig, a.Config.Logger)
	a.Config.MCPManager = mgr

	// The roots answer must be in place BEFORE the background connect below: a server learns
	// whether this client supports roots during initialize and never asks again on its own, so
	// one that starts without the handler keeps the answer it was first given (or, with none,
	// falls back to its own default — the OS temp dir, for chrome-devtools).
	if a.Config.MCPRootsFunc != nil {
		mgr.SetRootsFunc(a.Config.MCPRootsFunc)
	}

	// Register MCPSearchTools immediately so the LLM can discover tools
	// as they come in. The pool is empty initially, so search returns
	// nothing until MCP servers finish connecting.
	searchTool := tools.NewMCPSearchToolsTool(a.mcpSearcher(mgr.Pool()), mgr)
	a.RegisterTool(searchTool)
	a.Config.Logger.Info(ctx, "MCP: registered MCPSearchTools tool (async init)", "servers", len(sysCfg.MCPServers))

	// Connect and discover tools in the background.
	go a.connectMCPBackground(ctx, a.Config.FullConfig)

	return mgr, nil
}

// connectMCPBackground populates the manager's deferred pool, registers
// auto-load tools into the agent's registry, and attaches DeferredToolReminder.
// Runs in a background goroutine started by InitMCPAsync / initMCPAsync.
func (a *AIAgent) connectMCPBackground(ctx context.Context, cfg *config.Config) {
	defer a.Config.MCPManager.MarkInitDone()
	defer func() { a.Config.Logger.Info(ctx, "MCP: async init completed") }()

	autoLoad, all, errs := a.Config.MCPManager.PopulateFromConnect(ctx, cfg)
	for _, err := range errs {
		a.Config.Logger.Error(ctx, "MCP: load error", err)
	}
	a.SetMCPInitErrors(errs)
	if len(all) == 0 {
		a.Config.Logger.Info(ctx, "MCP: no tools discovered from any server")
		return
	}

	// Single-agent path: eagerly register auto-load tools so they are
	// visible to the agent's tool registry without going through the
	// lazy-register fallback. Channel mode skips this and relies on
	// AIAgent.lazyRegisterMCPTool at first invocation.
	for _, t := range autoLoad {
		a.RegisterTool(t)
	}
	if len(autoLoad) > 0 {
		a.Config.Logger.Info(ctx, "MCP: tools auto-registered async", "count", len(autoLoad))
	}

	pool := a.Config.MCPManager.Pool()
	total := pool.Len()

	// Attach DeferredToolReminder so the LLM learns about deferred tools via
	// the <system-reminder> block. It is registered unconditionally: the
	// reminder stays silent while the pool is empty and is marked dirty by
	// whatever adds tools later (a toggle, a profile switch, a refresh), so
	// gating registration on `total` here only creates a state nothing can
	// leave.
	a.ensureDeferredReminder()
	a.Config.Logger.Info(ctx, "MCP: DeferredToolReminder attached", "total", total)

	// Start background tool list refresher for HTTP MCP servers
	a.startMCPToolRefresher(ctx, cfg)
}

// WaitForMCP blocks until the background MCP initialization completes,
// or the context is cancelled / times out. Returns nil on success.
func (a *AIAgent) WaitForMCP(ctx context.Context) error {
	if a.Config.MCPManager == nil {
		return nil // MCP not configured
	}
	return a.Config.MCPManager.WaitInit(ctx)
}

// MCPReady returns a channel that's closed when MCP background init completes.
// If MCP is not configured, returns a pre-closed channel.
func (a *AIAgent) MCPReady() <-chan struct{} {
	if a.Config.MCPManager == nil {
		closed := make(chan struct{})
		close(closed)
		return closed
	}
	return a.Config.MCPManager.InitDone()
}

// runningTaskProvider adapts ProcessManager to
// systemreminder.RunningTaskProvider.
type runningTaskProvider struct {
	pm *tools.ProcessManager
}

func (p *runningTaskProvider) RunningTasks(conversation string) []systemreminder.RunningTask {
	if p.pm == nil {
		return nil
	}
	infos := p.pm.ListFor(conversation)
	out := make([]systemreminder.RunningTask, 0, len(infos))
	for _, info := range infos {
		out = append(out, systemreminder.RunningTask{Name: info.Name, Command: info.Command})
	}
	return out
}

// defaultBrowserStateProvider adapts browser.Default() to
// systemreminder.BrowserStateProvider without touching CDP or launching Chrome.
type defaultBrowserStateProvider struct{}

func (defaultBrowserStateProvider) BrowserTabs(scope string) []systemreminder.BrowserTab {
	st := browser.Default().StateForScope(scope)
	out := make([]systemreminder.BrowserTab, 0, len(st.Tabs))
	for _, t := range st.Tabs {
		out = append(out, systemreminder.BrowserTab{
			ID:     t.ID,
			Title:  t.Title,
			URL:    t.URL,
			Active: t.Active,
		})
	}
	return out
}

// userTerminalReminderProvider adapts tools.UserTerminalProvider to
// systemreminder.UserTerminalProvider.
type userTerminalReminderProvider struct {
	p tools.UserTerminalProvider
}

func (u *userTerminalReminderProvider) UserTerminals(sessionID string) []systemreminder.UserTerminal {
	if u.p == nil {
		return nil
	}
	list := u.p.ListUserTerminals(sessionID)
	out := make([]systemreminder.UserTerminal, 0, len(list))
	for _, item := range list {
		out = append(out, systemreminder.UserTerminal{
			Name:       item.Name,
			Dir:        item.Dir,
			Command:    item.Command,
			Foreground: item.Foreground,
			Running:    item.Running,
			Privacy:    item.Privacy,
			EchoOff:    item.EchoOff,
		})
	}
	return out
}

// buildReminderCollectorFrom builds the reminder collector with core reminders,
// using an explicit config instead of reading from a.Config.FullConfig.
func (a *AIAgent) buildReminderCollectorFrom(sysCfg SystemReminderConfig) {
	var reminders []systemreminder.Reminder

	a.runningTasksReminder = &systemreminder.RunningTasksReminder{
		Provider: &runningTaskProvider{pm: a.Config.ProcessManager},
		EnabledCtx: func(ctx context.Context) bool {
			return toolViewFrom(ctx).admits(tools.ToolNameBash)
		},
	}
	a.peersReminder = &systemreminder.PeersReminder{}
	notComputerMode := func(ctx context.Context) bool {
		return !toolViewFrom(ctx).isComputerMode()
	}
	a.projectContextReminder = systemreminder.NewProjectContextReminder(notComputerMode)
	a.gitReminder = systemreminder.NewGitReminder(a.gitReminderEnabled, notComputerMode)

	// Always-on reminders.
	reminders = append(reminders,
		systemreminder.DateReminder{},
		a.projectContextReminder,
		&systemreminder.BackgroundTaskReminder{
			Queue: a.Config.TaskQueue,
		},
		// News from outside the conversation that concerns it — a one-off /commit is the one
		// producer today. Registered unconditionally: with nothing in the box it says nothing.
		systemreminder.NoticeReminder{Box: &a.notices},
		a.runningTasksReminder,
		// Delegation's two reminders. Registered unconditionally because they read the RUN's
		// delegator and stay silent without one: a turn that was not given a sending side must
		// not be told which nodes exist or what is outstanding elsewhere (§10.2.1), and that gate
		// is the run's, not the collector's. Registered BY POINTER where they keep state (the
		// peers reminder remembers what each conversation was already told).
		a.peersReminder,
		systemreminder.RemoteTasksReminder{},
	)

	// Skill list reminder — only when skills are initialized (DisableSkills
	// leaves skillListReminder nil, and appending a nil Reminder would panic
	// on first Collect).
	if a.skillListReminder != nil {
		reminders = append(reminders, a.skillListReminder)
	}

	// Plan tracking reminder — only meaningful where SavePlan is available
	// (ACP sessions with a plan card UI).
	if a.Frontend.PlanToolEnabled {
		reminders = append(reminders, systemreminder.PlanTrackingReminder{
			EnabledCtx: func(ctx context.Context) bool {
				return toolViewFrom(ctx).admits(tools.ToolNameSavePlan)
			},
		})
	}

	// Built-in browser state reminder — only on frontends with a browser panel.
	// Checks config.browser.enabled dynamically because the toggle can flip live.
	if a.Frontend.BrowserToolsEnabled {
		provider := a.Config.BrowserStateProvider
		if provider == nil {
			provider = defaultBrowserStateProvider{}
		}
		a.browserStateReminder = &systemreminder.BrowserStateReminder{
			Provider: provider,
			EnabledCtx: func(ctx context.Context) bool {
				return a.Config.FullConfig != nil && a.Config.FullConfig.Browser.Enabled &&
					toolViewFrom(ctx).admits(tools.ToolNameBrowserOpen)
			},
		}
		reminders = append(reminders, a.browserStateReminder)
	}

	// User-opened auxiliary terminals reminder — only when the frontend exposes
	// user-managed terminals to the agent.
	if a.Config.UserTerminals != nil {
		a.userTerminalsReminder = &systemreminder.UserTerminalsReminder{
			Provider: &userTerminalReminderProvider{p: a.Config.UserTerminals},
			EnabledCtx: func(ctx context.Context) bool {
				return toolViewFrom(ctx).admits(tools.ToolNameReadTerminal)
			},
		}
		reminders = append(reminders, a.userTerminalsReminder)
	}

	// Git reminder — registered unconditionally, and it reads the config on every generation:
	// see GitReminder's own comment for why (the collector cannot remove a reminder, and
	// rebuilding it would cost every other reminder its runtime state).
	reminders = append(reminders, a.gitReminder)

	// Pprof debug reminder — one shot per agent instance, carrying the actual
	// bound port (bootstrap may have auto-incremented it) and the process PID.
	// Gated on Bash visibility so Computer Mode turns don't reference a hidden tool.
	if sysCfg.Pprof != nil && sysCfg.Pprof.Enabled {
		reminders = append(reminders, &systemreminder.PprofReminder{
			Enabled: sysCfg.Pprof.Enabled,
			Port:    sysCfg.Pprof.Port,
			PID:     os.Getpid(),
			EnabledCtx: func(ctx context.Context) bool {
				return toolViewFrom(ctx).admits(tools.ToolNameBash)
			},
		})
	}

	// Memory recall reminder (only when memory backend is enabled). The reminder is created
	// through the agent's own handle and appended BY POINTER: the collector keeps it for the
	// agent's life and cannot replace it, so a later memory.* change swaps its backend instead
	// (see ReloadMemory). register=false because the collector is being assembled from this very
	// slice, one line below.
	if a.Config.Memory != nil {
		limit := sysCfg.MemoryRecallLimit
		if limit <= 0 {
			limit = 5
		}
		r := a.memoryReminderFor(false)
		r.SetPolicy(limit, sysCfg.MemoryRecallTimeout)
		r.SetBackend(a.Config.Memory.Backend)
		reminders = append(reminders, r)
	}

	a.Config.ReminderCollector = systemreminder.NewCollector(reminders...)
}

// gitReminderEnabled reports whether the git reminder should fire. It reads the LIVE config on
// every generation — the reminder is registered unconditionally (see buildReminderCollectorFrom)
// and asks this per call, which is what makes the switch hot.
func (a *AIAgent) gitReminderEnabled() bool {
	cfg := a.Config.FullConfig
	return cfg == nil || cfg.SystemReminder.GitReminder == nil || *cfg.SystemReminder.GitReminder
}

// resolveKeywordProvider resolves the configured KeywordProvider from config
// and wires it into the TopicBackend's keyword extractor. This must be called
// AFTER configure() creates the memory backend.
//
// It is safe to call when memory is not configured or when no topic backend
// is in use — it checks a.Config.Memory before doing anything.
func (a *AIAgent) resolveKeywordProvider(cfg *config.Config) {
	if a.Config.Memory == nil || a.Provider() == nil {
		return
	}
	tb, ok := a.Config.Memory.Backend.(*memory.TopicBackend)
	if !ok {
		return
	}

	kpName := cfg.Memory.KeywordProvider
	if kpName == "" {
		return // no dedicated keyword provider configured; main provider is already set
	}

	resolved, err := llm.BuildProvider(cfg, kpName)
	if errors.Is(err, llm.ErrProviderNotFound) {
		a.Config.Logger.Info(context.Background(), "Memory: keyword_provider not found, falling back to main provider", "provider", kpName)
		return
	}
	if err != nil {
		a.Config.Logger.Error(context.Background(), "Memory: failed to resolve keyword provider, falling back to main provider", err, "provider", kpName)
		return
	}

	// Wrap the dedicated provider for usage billing (main provider is
	// already wrapped at construction), and anchor extraction to the
	// current session. The row's provider name comes from the provider
	// itself (BuildProvider-resolved).
	sp := wrapForUsage(resolved.Provider, a.usageRecorder(), cfg)
	ext := NewLLMKeywordExtractor(sp, resolved.Model, keywordExtractionBudget(cfg.Memory), a.Config.Logger)
	ext.SetSessionIDResolver(a.sessionID)
	tb.SetKeywordExtractor(ext)
	a.Config.Logger.Info(context.Background(), "Memory: keyword extractor re-wired with dedicated provider", "provider", kpName, "type", resolved.Type, "model", resolved.Model)
}
