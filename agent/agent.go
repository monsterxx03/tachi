package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/monsterxx03/tachi/agent/checkpoint"
	cmds "github.com/monsterxx03/tachi/agent/commands"
	"github.com/monsterxx03/tachi/agent/hooks"
	"github.com/monsterxx03/tachi/agent/mcp"
	"github.com/monsterxx03/tachi/agent/memory"
	"github.com/monsterxx03/tachi/agent/permission"
	"github.com/monsterxx03/tachi/agent/systemreminder"
	"github.com/monsterxx03/tachi/agent/tasks"
	"github.com/monsterxx03/tachi/agent/tools"
	"github.com/monsterxx03/tachi/config"
	"github.com/monsterxx03/tachi/llm"
	"github.com/monsterxx03/tachi/pkg/channel"
	"github.com/monsterxx03/tachi/pkg/jev"
	"github.com/monsterxx03/tachi/pkg/logger"
	"github.com/monsterxx03/tachi/pkg/strutil"
	"github.com/monsterxx03/tachi/session"
)

type IterationBudget struct {
	Remaining int
	Unlimited bool // When true, consume() always returns true.
	Parent    *IterationBudget
}

func (b *IterationBudget) consume() bool {
	if b.Unlimited {
		return true
	}
	if b.Remaining > 0 {
		b.Remaining--
		return true
	}
	if b.Parent != nil {
		return b.Parent.consume()
	}
	return false
}

// NewIterationBudget creates a new iteration budget. When maxIterations is 0,
// the budget is unlimited (conversation mode). Otherwise it has a fixed cap.
func NewIterationBudget(maxIterations int) *IterationBudget {
	if maxIterations == 0 {
		return &IterationBudget{Unlimited: true}
	}
	return &IterationBudget{Remaining: maxIterations}
}

// PermissionMode controls how tool confirmation requests are handled.
type PermissionMode int

const (
	// PermissionModeTUI emits events and blocks on confirmRespCh (interactive TUI).
	PermissionModeTUI PermissionMode = iota
	// PermissionModeSkip auto-approves all confirmations (subagent, channel, tachi run).
	PermissionModeSkip
	// PermissionModeExternal delegates to an external handler (ACP).
	PermissionModeExternal
)

// PermissionHandler is called by PermissionModeExternal to decide tool execution.
// It receives the tool name, tool call ID, diff preview, and raw args.
// Returns (approved, error).
type PermissionHandler func(ctx context.Context, toolName, toolID, diff, args string) (bool, error)

// ConfirmResponse is the user's answer to a tool confirmation request.
type ConfirmResponse int

const (
	// ConfirmDeny rejects the pending tool call.
	ConfirmDeny ConfirmResponse = iota
	// ConfirmAllowOnce approves this call only.
	ConfirmAllowOnce
	// ConfirmAllowSession approves this call AND stops the frontend asking about
	// bash policy `ask` rules for the rest of the session (the "stop asking me"
	// choice — 「本会话全部允许」 / `a`). Only meaningful for Bash policy asks;
	// other tools treat it as AllowOnce. Deny rules are unaffected: they are
	// decided before an ask is ever raised.
	ConfirmAllowSession
)

type AIAgent struct {
	// Config 是构造期/Configure 期初始化的配置聚合。多数字段只读；
	// 少数经对应 Setter 运行时修改（Logger、PermissionMode、PermissionPolicy、
	// SessionManager、ReminderCollector、ProcessManager、MCPManager、
	// CompactStrategy）。标注"构造输入"的字段（TitleGenEnabled、AutoApprove*、
	// ACPFileMode、PlanToolEnabled）在构造期被消费，运行时值分别存于
	// titleGenEnabled / PermState / Frontend——改 Config 里的这些字段无效。
	Config    AgentConfig
	Frontend  FrontendConfig   // 前端模式（纯只读）
	Channels  RuntimeChannels  // 通信通道（agent 生命周期，只读）
	PermState *PermissionState // 可变权限（session 级）

	// 构造结果（Setup 解析后只读）
	titleModelProvider llm.Provider
	titleGenEnabled    bool

	// memoryReminder 是注册进 collector 的那个 reminder 实例（见 agent_reload.go）：
	// collector 只能追加、不能替换，所以 memory.* 改了要换的是它指向的对象，而不是容器。
	memoryReminder *systemreminder.MemoryRecallReminder

	// subagentInjected 记录 SubagentRunner 是前端通过 AgentConfig 注入的（true）：重建
	// executor 只能动 configure() 自己建的那个。
	subagentInjected bool

	// hooksInjected 记录 HookDispatcher 是前端通过 AgentConfig 注入的（true），还是本该由
	// configure() 按 config.yaml 建（false，哪怕最后没建成——配置里一条 hook 都没有时它也是
	// nil）。运行时重建只能动后者：注入的那个属于调用方，换了就是我们替它做了决定；而"没有"
	// 恰恰是必须重建的一种状态（用户刚在设置页加了第一条 hook）。见 agent_reload.go。
	hooksInjected bool

	// ⏳ 暂留（待后续步骤迁移）
	activeSkills           map[string]bool
	deferredToolReminder   *systemreminder.DeferredToolReminder
	skillListReminder      *systemreminder.SkillListReminder
	peersReminder          *systemreminder.PeersReminder
	runningTasksReminder   *systemreminder.RunningTasksReminder
	browserStateReminder   *systemreminder.BrowserStateReminder
	userTerminalsReminder  *systemreminder.UserTerminalsReminder
	projectContextReminder systemreminder.ProjectContextReminder
	gitReminder            systemreminder.GitReminder
	lastOneoffPath         atomic.Pointer[string] // 由 run goroutine 写、前端并发读（oneoff 侧车路径）
	mcpInitErrors          []error
	mcpOwned               bool       // Configure 前由 Config.MCPManager==nil 设定；Close 据此决定是否销毁
	mcpSwitchMu            sync.Mutex // 串行化 MCP profile 切换（TryLock：并发切换直接失败）

	// deferredMu 保护 deferredToolReminder 的惰性创建与注册。MCP 工具的
	// 出现路径不止一条、且分属不同 goroutine（agent loop 的刷新回调、
	// 前端的启用按钮），两个同时到达就会各建一个 reminder，注册进
	// collector 的那个未必是后续 MarkDirty 摸到的那个。
	deferredMu sync.Mutex

	conv       *convState   // 会话级滚动状态（token 估算、compact 冷却、消息日期）
	currentRun *RunState    // 当前运行的实时状态（loop 写，外部并发读）
	mu         sync.RWMutex // 保护 currentRun

	// notices 是留给「下一轮」的一次性消息（见 systemreminder.NoticeBox）：来自对话之外、
	// 但关于这个对话的新闻（/commit 提交了什么）。零值可用；按逻辑对话分桶，因为一个 agent
	// 可能跨多个会话（TUI）。
	notices systemreminder.NoticeBox

	// ckpt 是当前会话的检查点管理器（见 agent_checkpoint.go）。它按「会话 +
	// 根集合」惰性构建、变更时重建；ckptMu 只保护这次替换，快照本身由管理器
	// 自己的锁串行化。
	ckptMu  sync.Mutex
	ckpt    *checkpoint.Manager
	ckptKey string

	// Vision fallback（懒构建，mutex 保护）：当当前模型不支持图片时，用
	// 配置中第一个支持图片的 provider 描述图片。Once 保证每个 agent 只
	// 解析一次；err 为 nil 时 delegate 才可用（无可用 provider 也会缓存）。
	visionDelegateOnce sync.Once
	visionDelegate     llm.Provider

	// jevSearchDegraded is set when the MCP tool search fell back to keywords
	// (agent_jev.go): the reminder's shape follows it, because per-server
	// summaries only help a matcher that reads sentences.
	jevSearchDegraded atomic.Bool

	// askJudgeMu guards the permission gate's evaluation client
	// (agent_permission_jev.go). It is built lazily and KEPT across commands: the
	// client owns an http.Client, and rebuilding it per command would drop
	// connection pooling and pay a fresh handshake every time — most of the
	// latency this gate costs. askJudgeKey is the block it was built from, so a
	// settings change rebuilds it without a push.
	askJudgeMu  sync.Mutex
	askJudge    jev.Judge
	askJudgeKey string
	// askJudgeOverride（仅测试）replaces the client entirely, so a judgment can be
	// answered without a service.
	askJudgeOverride jev.Judge

	// MCP server summaries for the deferred-tools reminder (agent_jev.go): the
	// generator holds the in-flight/given-up state for background generations,
	// so it lives as long as the agent does.
	summaryGenOnce    sync.Once
	summaryGen        *mcp.SummaryGenerator
	visionDelegateErr error
	// visionDelegateOverride（仅测试）直接替换 config 解析的 delegate，
	// 用于单测描述转换逻辑而不触发真实 provider 构建。
	visionDelegateOverride llm.Provider

	// acp is the external ACP agent process behind a `type: "acp"` provider (agent_acp.go).
	// Started on the first turn, replaced when the provider's launch spec changes, closed with
	// the agent.
	acp acpBackend
}

// NewAIAgentWithConfig creates an AIAgent from a structured config.
// This is the recommended constructor — it replaces the pattern of
// NewAIAgent + multiple Set*/Setup* calls.
func NewAIAgentWithConfig(ctx context.Context, cfg AgentConfig) (*AIAgent, *mcp.Manager, error) {
	// The agent always owns a non-nil Resolved (the "no nil Resolved"
	// invariant — reads can dereference it directly):
	//   - caller-provided: copied here so SetResolvedProvider / SetThinking /
	//     SetContextWindow mutate a private object (the caller's original
	//     *ResolvedProvider neither sees those writes nor leaks its own
	//     post-construction mutations into the agent);
	//   - nil: resolved from FullConfig's default provider, so callers that
	//     only need the default provider skip the build dance entirely;
	//   - nil + no FullConfig: an empty ResolvedProvider (no main provider —
	//     bare agents like Fork / dream always pass one explicitly).
	if cfg.Resolved == nil {
		if cfg.FullConfig != nil {
			rp, err := llm.DefaultProvider(cfg.FullConfig)
			if err != nil {
				return nil, nil, err
			}
			cfg.Resolved = rp
		} else {
			cfg.Resolved = &llm.ResolvedProvider{}
		}
	} else {
		r := *cfg.Resolved
		cfg.Resolved = &r
	}

	a := &AIAgent{
		Config: AgentConfig{
			Resolved:        cfg.Resolved,
			MaxIterations:   cfg.MaxIterations,
			ToolRegistry:    tools.NewRegistry(),
			ProcessManager:  tools.NewProcessManager(),
			CompactStrategy: &llmCompactStrategy{provider: cfg.Resolved.Provider},
		},
		Channels: RuntimeChannels{
			ConfirmResp: make(chan ConfirmResponse, 1),
			AskUserResp: make(chan tools.AskUserResult, 1),
		},
		PermState:       &PermissionState{},
		conv:            newConvState(),
		titleGenEnabled: true,
	}

	// Usage billing: wrap every provider so all LLM calls are recorded into
	// the ledger. MUST run before a.Config = cfg so derived providers
	// (CompactStrategy, Setup*Provider, keyword extractor) all receive the
	// wrapped instances — wrapping after would silently miss call sites.
	rec := cfg.UsageRecorder
	if rec == nil {
		rec = getGlobalUsageRecorder()
	}
	wrapUsageProviders(&cfg, rec)

	// Adopt the caller's config wholesale, then restore NewAIAgent defaults
	// for fields the caller left nil. Wholesale assignment keeps this
	// maintenance-free: newly added AgentConfig fields need no copy here.
	a.Config = cfg
	if a.Config.ToolRegistry == nil {
		a.Config.ToolRegistry = tools.NewRegistry()
	}
	if a.Config.ProcessManager == nil {
		a.Config.ProcessManager = tools.NewProcessManager()
	}
	if a.Config.TaskQueue == nil {
		a.Config.TaskQueue = tasks.New()
	}
	// The manager announces natural exits to this conversation's queue. BindSink is
	// first-wins: a forked child shares the parent's manager (SetProcessManager runs
	// after construction) and must not move the parent conversation's news to its own
	// throwaway queue.
	a.Config.ProcessManager.BindSink(a.Config.TaskQueue.Post)
	if a.Config.CompactStrategy == nil {
		a.Config.CompactStrategy = &llmCompactStrategy{provider: cfg.Resolved.Provider}
	}

	// MCP ownership — an injected manager is owned elsewhere (e.g.
	// channel.Manager) and must not be torn down by Close.
	a.mcpOwned = cfg.MCPManager == nil

	// Dedicated providers (resolution is the caller's responsibility).
	// When a dedicated provider is nil but FullConfig is available, fall back
	// to the config-based Setup*Provider methods which resolve from provider names.
	hasCfg := cfg.FullConfig != nil

	if cfg.TitleProvider != nil {
		a.titleModelProvider = cfg.TitleProvider
	} else if hasCfg {
		a.SetupTitleProvider(cfg.FullConfig)
	}
	if cfg.CommitProvider != nil {
		a.Config.CommitProvider = cfg.CommitProvider
	} else if hasCfg {
		a.SetupCommitProvider(cfg.FullConfig)
	}
	if cfg.ReviewProvider != nil {
		a.Config.ReviewProvider = cfg.ReviewProvider
	} else if hasCfg {
		a.SetupReviewProvider(cfg.FullConfig)
	}
	// Adversarial review providers: models + judge are one Setup unit — the
	// caller either pre-resolves BOTH (config-based resolution is skipped,
	// matching the sibling providers' precedence) or neither (names are
	// resolved from FullConfig here). SetupAdversarialProviders resets first,
	// so an explicit re-setup can never accumulate duplicate entries.
	if cfg.AdversarialModels != nil {
		a.Config.AdversarialModels = cfg.AdversarialModels
		a.Config.AdversarialJudge = cfg.AdversarialJudge
	} else if hasCfg {
		a.SetupAdversarialProviders(cfg.FullConfig)
	}
	// Adversarial providers — whether caller-pre-resolved or resolved from
	// config here — are wrapped AFTER the Setup section, so the pre-resolved
	// pointers survive construction (see wrapUsageProviders) while both paths
	// still get /review billing.
	wrapResolvedAdversarial(&a.Config, rec, cfg.FullConfig)
	if cfg.RunProvider != nil {
		a.Config.RunProvider = cfg.RunProvider
	} else if hasCfg {
		a.SetupRunProvider(cfg.FullConfig)
	}
	if cfg.SubagentProvider != nil {
		a.Config.SubagentProvider = cfg.SubagentProvider
	} else if hasCfg {
		a.SetupSubagentProvider(cfg.FullConfig)
	}

	// TitleGenEnabled override: apply to a.titleGenEnabled (the field
	// generateTitle() actually checks). SetupTitleProvider may have already
	// set it from FullConfig; this takes final precedence when cfg provides
	// an explicit value.
	if cfg.TitleGenEnabled != nil {
		a.titleGenEnabled = *cfg.TitleGenEnabled
	}

	// PermState initialization
	a.PermState = &PermissionState{}

	// Frontend config
	a.Frontend = FrontendConfig{
		ACPFileMode:          cfg.ACPFileMode,
		ACPReadMode:          cfg.ACPReadMode,
		ACPTerminalBash:      cfg.ACPTerminalBash,
		PlanToolEnabled:      cfg.PlanToolEnabled,
		BrowserToolsEnabled:  cfg.BrowserToolsEnabled,
		ComputerToolsEnabled: cfg.ComputerToolsEnabled,
	}

	// Store full config reference for subsystems that need it
	if cfg.FullConfig != nil {
		a.Config.FullConfig = cfg.FullConfig
	}

	// Configure with the extracted system config. SkipConfigure keeps the
	// agent "bare" (no built-in tools / skills / reminder collector / subagent
	// tool — see AgentConfig.SkipConfigure); NewAIAgentWithConfig never
	// returns an error on that path.
	var mcpMgr *mcp.Manager
	var err error
	if !cfg.SkipConfigure {
		mcpMgr, err = a.configure(ctx, cfg.SystemConfig)
		if err != nil {
			a.Close()
			return nil, nil, err
		}
	}

	// Wire Jev memory relevance matcher when Jev is configured.
	if cfg.FullConfig != nil {
		a.wireMemoryJevMatcher(cfg.FullConfig)
	}

	// Post-configure: SkipMemoryRecall must be set after configure
	// because configure initializes a.Config.Memory
	if cfg.SkipMemoryRecall {
		a.SetSkipMemoryRecall(true)
	}

	// Unregister AskUser when not interactive (channel/-p mode default).
	// Interactive modes (TUI, ACP) keep it registered; in ACP sessions the
	// elicitation capability check (supportsElicitation) decides separately
	// whether the tool stays usable, and AskUserEnabled forces it on for
	// interactive frontends that run with skipped permissions (desktop).
	a.applyAskUserGating()

	// Return mcpMgr only when we own it (caller should Close it)
	if a.mcpOwned {
		return a, mcpMgr, nil
	}
	return a, nil, nil
}

// SetLogger overrides the agent's logger. Channel callers use this to inject
// a channel-specific logger so debug output is tagged with the correct source.
func (a *AIAgent) SetLogger(l *logger.Logger) {
	a.Config.Logger = l
}

// Logger returns the agent's debug logger.
func (a *AIAgent) Logger() *logger.Logger {
	return a.Config.Logger
}

// RespondToAskUser is called by TUI to respond to an AskUserQuestion request
func (a *AIAgent) RespondToAskUser(answers map[string]string, annotations map[string]string) {
	select {
	case a.Channels.AskUserResp <- tools.AskUserResult{Answers: answers, Annotations: annotations}:
	default:
		// Channel already has a value or is not waiting
	}
}

// TryRespondToAskUser is RespondToAskUser with the answer's fate reported: false means no
// loop was waiting, so the answer reached nobody and the question is NOT answered.
//
// The silent drop in RespondToAskUser is right for a frontend taking a keystroke on a
// question that is already gone, and wrong for a caller that was told its answer would
// continue an execution: there, "nobody waiting" is a fact the caller has to be able to
// report instead of pretending the work resumed.
func (a *AIAgent) TryRespondToAskUser(answers map[string]string, annotations map[string]string) bool {
	select {
	case a.Channels.AskUserResp <- tools.AskUserResult{Answers: answers, Annotations: annotations}:
		return true
	default:
		return false
	}
}

// DiscardPendingAskUserAnswer empties the answer channel.
//
// The channel holds one value and does not say WHICH question that value answers
// (agent_loop's AskUserResponse carries no request id), so a value left over from a
// question nobody ever answered would be handed to the NEXT question — a stale answer
// arriving as the answer to something else. A caller that publishes a question somewhere
// other than the local UI (the node's remote face) empties the channel before doing so,
// which makes "empty when the caller can see the question" the state its answer can rely on.
func (a *AIAgent) DiscardPendingAskUserAnswer() {
	select {
	case <-a.Channels.AskUserResp:
	default:
	}
}

// ConfirmTool is called by TUI to respond to a confirmation request
func (a *AIAgent) ConfirmTool(resp ConfirmResponse) {
	select {
	case a.Channels.ConfirmResp <- resp:
	default:
		// Channel already has a value or is not waiting
	}
}

// SetResolvedProvider switches the main provider wholesale to the named provider's
// full resolved config (provider instance, context window, thinking
// defaults) in one step. The name is resolved through the agent's FullConfig
// (config.BuildProvider; empty name = the default provider), so callers pass
// a provider config name instead of a pre-built *llm.ResolvedProvider.
//
// Unlike SetContextWindow + SetThinking — which only change the dimensions a
// caller explicitly passes, leaving the rest from the old provider —
// SetResolvedProvider replaces every dimension together, so a wholesale
// provider switch (e.g. tachi -p with a configured run provider) picks up
// the target's resolved ContextWindow / Thinking / ThinkingEffort without
// per-field overrides. The compact strategy is re-pointed too
// (rebindCompactStrategy) — it holds a provider of its own, so a switch that
// skipped it would leave /compact summarising through the model the user just
// left. The provider is re-wrapped for usage billing (so post-switch calls
// stay on the ledger; the ledger row's provider name comes from the provider
// itself — config-resolved providers carry it via NewNamedProvider). The
// applied ResolvedProvider is returned for callers that need display metadata
// (Type / Model / MaxTokens); it is the caller's copy — the agent owns a
// detached one.
func (a *AIAgent) SetResolvedProvider(providerName string) (*llm.ResolvedProvider, error) {
	if a.Config.FullConfig == nil {
		return nil, errors.New("SetResolvedProvider: no FullConfig to resolve provider from")
	}
	rp, err := llm.BuildProvider(a.Config.FullConfig, providerName)
	if err != nil {
		return nil, err
	}
	c := *rp // detach: the agent owns its Resolved (see AgentConfig.Resolved)
	c.Provider = wrapForUsage(c.Provider, a.usageRecorder(), a.Config.FullConfig)
	a.Config.Resolved = &c
	a.rebindCompactStrategy()
	a.syncACPBackend()
	return rp, nil
}

// SetThinking updates the agent-level default thinking config (switch +
// effort). Used when switching models at runtime (/model): the target
// provider's thinking_level may differ from the current one, and without
// this the runLoop would keep applying the old model's defaults.
//
// An effort the provider's endpoint doesn't accept is DROPPED here (the
// provider/model default applies instead, with a warning). A level outlives
// the provider it was chosen for — a session can be moved onto an endpoint that
// rejects it by /model, or resume with one after the config changed — and the
// endpoint rejects the whole request rather than the setting (see
// config.ModelSpec.ThinkingEfforts). The frontends refuse such a level when it
// is picked; this is what keeps a stale one from being sent at all.
func (a *AIAgent) SetThinking(thinking *bool, effort string) {
	if effort != "" && !cmds.IsThinkingLevelSupported(effort, a.Config.Resolved.ThinkingEfforts) {
		lg := a.Config.Logger
		if lg == nil {
			lg = logger.New("agent")
		}
		lg.Warn(context.Background(), "thinking effort is not accepted by the provider's endpoint; falling back to the provider default",
			"provider", a.Config.Resolved.Name, "model", a.Config.Resolved.Model, "effort", effort,
			"thinking_efforts", strings.Join(a.Config.Resolved.ThinkingEfforts, ","))
		effort = ""
	}
	a.Config.Resolved.Thinking = thinking
	a.Config.Resolved.ThinkingEffort = effort
}

// SetPendingSessionThinking records a per-session thinking override to apply
// to the session that will be created on the next turn (used by /thinking
// when no session is active yet, e.g. right after startup). Empty clears it.
// The override is written into the new session's meta on first use (see
// ensureSessionAndRecordUser) and only affects that session.
func (a *AIAgent) SetPendingSessionThinking(level string) {
	a.Config.PendingSessionThinking = level
}

// PendingSessionThinking returns the pending per-session thinking override,
// or "" when none is set.
func (a *AIAgent) PendingSessionThinking() string {
	return a.Config.PendingSessionThinking
}

// Model returns the current model name.
func (a *AIAgent) Model() string {
	if a.Config.Resolved.Provider == nil {
		return ""
	}
	return a.Config.Resolved.Provider.Model()
}

// Provider returns the main LLM provider for conversation turns.
// Resolved is never nil on a constructed agent (see AgentConfig.Resolved);
// Provider itself may be nil on bare agents with no main provider.
func (a *AIAgent) Provider() llm.Provider {
	return a.Config.Resolved.Provider
}

// SetPermissionMode sets how tool confirmation requests are handled.
func (a *AIAgent) SetPermissionMode(mode PermissionMode) {
	a.Config.PermissionMode = mode
}

// SetPermissionHandler sets the external permission handler for PermissionModeExternal.
func (a *AIAgent) SetPermissionHandler(h PermissionHandler) {
	a.PermState.PermissionHandler = h
}

// SetComputerApprover installs the desktop's answer path for computer-use asks (see
// ComputerApprover in agent_computer.go).
func (a *AIAgent) SetComputerApprover(h ComputerApprover) {
	a.PermState.ComputerApprover = h
}

// SetPermissionPolicy installs the bash permission policy (allow/ask/deny
// rules). nil disables policy checks (everything allowed, pre-feature behavior).
func (a *AIAgent) SetPermissionPolicy(p *permission.Policy) {
	a.Config.PermissionPolicy = p
}

// SetPermissionTrees rebuilds the permission policy for EVERY tree this session
// works in, and installs it.
//
// primary is the session's own working directory (what ReloadSkillsIn takes, so
// a caller that re-points one re-points the other with the same value);
// additional are the other workspace roots the session may work in — the
// desktop's extra roots, ACP's additionalDirectories. Each is resolved to its
// own project root and its .tachi/permissions.yaml is read, because a session
// that spans two repositories has to honour BOTH repositories' tripwires: with
// only the primary's file loaded, the second repository's deny/ask rules were
// silently absent. An empty primary means "no project", i.e. the global rules
// alone.
//
// It exists because the project half of the rules is per TREE while one process
// can host several trees: the default build (configure) resolves the root from
// the PROCESS working directory, which for a GUI app is "/" — so the file it
// looked for was /.tachi/permissions.yaml, and a project's own rules were
// silently absent. Frontends that know which trees a conversation is in call
// this instead of relying on that default.
//
// The session-scoped approvals carry over (InheritSessionApprovals): a user who
// answered 「本会话全部允许」 is not asked again merely because the conversation
// moved, or because the frontend re-resolved the same tree. The RULES do not
// carry over — they are exactly what changes, and deny is decided before any
// ask, so the inherited approval can never resurrect a forbidden command.
//
// No FullConfig (bare agents, sub-agents) leaves the policy untouched.
func (a *AIAgent) SetPermissionTrees(ctx context.Context, primary string, additional []string) {
	if a.Config.FullConfig == nil {
		return
	}
	trees := config.ProjectRootsFrom(primary, additional)
	built := NewPermissionPolicyFromConfig(a.Config.FullConfig, trees, a.Config.Logger)
	built.InheritSessionApprovals(a.Config.PermissionPolicy)
	a.Config.PermissionPolicy = built
	a.Config.PermissionTrees = trees
	// PermissionRoot keeps naming the tree the session's own working directory is
	// in (trees[0]) — the primary one, which is what the judgment gate's state
	// reports. Every tree in the list contributed rules.
	if len(trees) > 0 {
		a.Config.PermissionRoot = trees[0]
	} else {
		a.Config.PermissionRoot = ""
	}
	a.Config.Logger.Debug(ctx, "Agent: permission policy rebuilt",
		"dir", primary, "trees", strings.Join(trees, ","))
}

// PermissionPolicy returns the installed policy, or nil.
func (a *AIAgent) PermissionPolicy() *permission.Policy {
	return a.Config.PermissionPolicy
}

// EnablePlanTool enables registration of the SavePlan tool. Must be called
// before Configure()/RegisterTools(). Currently only ACP sessions enable it,
// since only ACP clients render the structured plan card UI.
func (a *AIAgent) EnablePlanTool() {
	a.Frontend.PlanToolEnabled = true
}

// SetSkipMemoryRecall suppresses memory recall for non-interactive modes like "tachi run".
func (a *AIAgent) SetSkipMemoryRecall(skip bool) {
	if a.Config.Memory != nil {
		a.Config.Memory.SkipRecall = skip
	}
}

func (a *AIAgent) SetSessionManager(sm SessionManager) {
	a.Config.SessionManager = sm
	a.wireMemorySessionProvider(sm)
}

// wireMemorySessionProvider points the current memory backend's past-chat
// search at sm. Shared by SetSessionManager and ReloadMemory.
func (a *AIAgent) wireMemorySessionProvider(sm SessionManager) {
	if sm == nil || a.Config.Memory == nil {
		return
	}
	lb, ok := a.Config.Memory.Backend.(*memory.LocalBackend)
	if !ok || lb == nil {
		return
	}
	lb.SetSessionSearcher(&localSessionSearcher{manager: sm})
	a.Config.Logger.Info(context.Background(), "Memory: session searcher wired for local backend")
}

// wireMemoryJevMatcher attaches (or clears) the optional Jev relevance judge
// on the current LocalBackend. Safe to call after settings saves.
func (a *AIAgent) wireMemoryJevMatcher(cfg *config.Config) {
	if a.Config.Memory == nil {
		return
	}
	lb, ok := a.Config.Memory.Backend.(*memory.LocalBackend)
	if !ok || lb == nil {
		return
	}
	if cfg == nil || !cfg.Jev.Configured() {
		lb.SetJevMatcher(nil)
		return
	}
	judge := newJevJudge(cfg, a.Config.Logger)
	if judge == nil {
		lb.SetJevMatcher(nil)
		return
	}
	lb.SetJevMatcher(memory.NewJevMatcher(judge, cfg, a.usageRecorder(), a.sessionID, cfg.Memory.Timeout, a.Config.Logger))
}

// RefreshMemoryJev refreshes the Jev relevance matcher on a live agent after
// `jev.*` settings change.
func (a *AIAgent) RefreshMemoryJev(cfg *config.Config) {
	a.wireMemoryJevMatcher(cfg)
}

// localSessionSearcher adapts SessionManager to memory.SessionSearcher so
// MemoryRecall(source="sessions") can search past conversation transcripts
// without polluting long-term memory.
type localSessionSearcher struct {
	manager SessionManager
}

const (
	sessionSearchMaxSnippets = 3
	sessionSearchSnippetLen  = 220
)

func (p *localSessionSearcher) SearchSessions(_ context.Context, query string, days int, limit int) ([]memory.SessionHit, error) {
	sessions, err := p.manager.List()
	if err != nil {
		return nil, err
	}

	sort.SliceStable(sessions, func(i, j int) bool {
		return sessions[i].UpdatedAt.After(sessions[j].UpdatedAt)
	})

	// Never return the conversation currently being served (including its
	// compaction siblings).
	currentID, currentConv := "", ""
	if cur := p.manager.Current(); cur != nil {
		currentID = cur.ID
		currentConv = cur.LogicalConversationID()
	}

	var cutoff time.Time
	if days > 0 {
		cutoff = time.Now().AddDate(0, 0, -days)
	}

	q := strings.ToLower(strings.TrimSpace(query))
	terms := strings.Fields(q)

	hits := make([]memory.SessionHit, 0, limit)
	for _, s := range sessions {
		if len(hits) >= limit {
			break
		}
		if s.ID == currentID {
			continue
		}
		if currentConv != "" && s.LogicalConversationID() == currentConv {
			continue
		}
		if !cutoff.IsZero() && s.UpdatedAt.Before(cutoff) {
			continue
		}

		msgs, loadErr := p.manager.LoadSessionMessages(s.ID)
		if q == "" {
			// Empty query: list recent conversations with their last 2 user messages.
			var snips []string
			if loadErr == nil {
				for j := len(msgs) - 1; j >= 0 && len(snips) < 2; j-- {
					if msgs[j].Type == session.MessageTypeUser && strings.TrimSpace(msgs[j].Content) != "" {
						snips = append(snips, strutil.TruncateFitted(msgs[j].Content, sessionSearchSnippetLen))
					}
				}
			}
			hits = append(hits, memory.SessionHit{
				SessionID: s.ID,
				Title:     s.Title,
				UpdatedAt: s.UpdatedAt,
				Snippets:  snips,
			})
			continue
		}

		// Keyword query: match title or message contents.
		titleMatched := matchesQueryTerms(strings.ToLower(s.Title), q, terms)
		var snips []string
		if loadErr == nil {
			for j := len(msgs) - 1; j >= 0 && len(snips) < sessionSearchMaxSnippets; j-- {
				if msgs[j].Type != session.MessageTypeUser && msgs[j].Type != session.MessageTypeAssistant {
					continue
				}
				body := strings.TrimSpace(msgs[j].Content)
				if body == "" {
					continue
				}
				if matchesQueryTerms(strings.ToLower(body), q, terms) {
					prefix := "User: "
					if msgs[j].Type == session.MessageTypeAssistant {
						prefix = "Assistant: "
					}
					snips = append(snips, prefix+strutil.TruncateFitted(body, sessionSearchSnippetLen))
				}
			}
		}
		if !titleMatched && len(snips) == 0 {
			continue
		}
		if len(snips) == 0 && loadErr == nil {
			for j := len(msgs) - 1; j >= 0 && len(snips) < 2; j-- {
				if msgs[j].Type == session.MessageTypeUser && strings.TrimSpace(msgs[j].Content) != "" {
					snips = append(snips, "User: "+strutil.TruncateFitted(msgs[j].Content, sessionSearchSnippetLen))
				}
			}
		}
		hits = append(hits, memory.SessionHit{
			SessionID: s.ID,
			Title:     s.Title,
			UpdatedAt: s.UpdatedAt,
			Snippets:  snips,
		})
	}
	return hits, nil
}

func matchesQueryTerms(lowerText, fullQuery string, terms []string) bool {
	if strings.Contains(lowerText, fullQuery) {
		return true
	}
	if len(terms) <= 1 {
		return false
	}
	for _, t := range terms {
		if !strings.Contains(lowerText, t) {
			return false
		}
	}
	return true
}

// SetContextWindow sets the model's context window size for token-warning reminders.
func (a *AIAgent) SetContextWindow(window int64) {
	a.Config.Resolved.ContextWindow = window
}

// LastInputEstimate returns the context size to report for the most recent API call: the REAL
// prompt size the provider billed, scaled by how much the local estimate has moved since (see
// convState.contextEstimate). With no completed call yet it is the local estimate itself.
//
// ONE accessor on purpose. The character estimate is biased by content — it under-counts mixed
// CJK/JSON by ~18% — so the number is anchored on what was actually billed, and everyone who
// DISPLAYS a context size reads THIS (the TUI's statusbar/warnings, the desktop's cost event and
// its context popover). Two accessors for one fact is how the ring and its own popover came to
// disagree — `ctx-ring` caught exactly that.
func (a *AIAgent) LastInputEstimate() int64 {
	return a.conv.contextEstimate()
}

// isCompactCooldown returns true if the token estimate has not grown
// significantly (>= 20%) since the last auto-compact. This prevents
// repeated compaction on the same session within a single conversation.
func (a *AIAgent) isCompactCooldown() bool {
	return a.conv.compactCooldown()
}

// setCompactCooldown records the current token estimate so that
// isCompactCooldown can prevent immediate re-compaction.
func (a *AIAgent) setCompactCooldown() {
	a.conv.setCompactEstimate(a.conv.tokens())
}

// ContextWindow returns the model's context window size.
func (a *AIAgent) ContextWindow() int64 {
	return a.Config.Resolved.ContextWindow
}

// SetReminderCollector replaces the default reminder collector. Useful for
// tests or when callers want full control over which reminders fire.
func (a *AIAgent) SetReminderCollector(c ReminderCollector) {
	a.Config.ReminderCollector = c
}

// SessionManager returns the session manager, or nil if none is set.
func (a *AIAgent) SessionManager() SessionManager {
	return a.Config.SessionManager
}

// SessionBaseDir reports the directory the current session's files live in — the store that holds
// the record names it (session.Manager.BaseDir) — or "" when there is no session or its store
// cannot name one.
//
// Everything a session keeps BESIDE its records resolves through this: checkpoints, pasted images,
// sub-agent transcripts, files received from another machine. A frontend asks the agent instead of
// resolving config.SessionDir() itself, so a conversation written through an explicit store (a
// node's per-context manager, a test's temp store) keeps its own files with it.
func (a *AIAgent) SessionBaseDir() string {
	return sessionBaseDir(a.Config.SessionManager)
}

// AllowAllAsksForSession records 「本会话全部允许」: from here this session is not asked about
// another command or file call — not by an ask rule, and not by either judgment gate.
//
// It is the answer-verb (a human just said yes to the whole session); SetAllowAllAsksForSession
// is the same switch as a mode, for the callers that set it from a stored preference.
func (a *AIAgent) AllowAllAsksForSession() { a.SetAllowAllAsksForSession(true) }

// SetAllowAllAsksForSession sets or clears the session-wide approval.
//
// It is the ONE setter, because the answer has two readers: the policy (which owns the rules half,
// and is the copy a forked child shares with its parent) and PermState (which owns the gates half,
// and is the only place that exists when a session has no policy at all). Flipping just one of them
// is exactly how the button came to keep asking.
//
// Deny rules are untouched, and are still decided before either reader is reached: "stop asking me"
// can never become "run what my rules forbid".
//
// false is not a retraction of anything the RULES say — it puts the session back in the asking
// mode, which is where every session starts.
func (a *AIAgent) SetAllowAllAsksForSession(allow bool) {
	if a.Config.PermissionPolicy != nil {
		if allow {
			a.Config.PermissionPolicy.AllowAllAsksForSession()
		} else {
			a.Config.PermissionPolicy.ResetSessionApprovals()
		}
	}
	// A hand-built agent has no session state at all (PermState is nil) — a fixture, not a
	// session — and there is nothing to switch on it: it has no gates and no handler.
	a.PermState.setAllowAllAsks(allow)
}

// ClearSession ends the current session so a new one will be created on the next message.
// Used by /new command to start a fresh session.
func (a *AIAgent) ClearSession() {
	if a.Config.SessionManager != nil {
		a.Config.SessionManager.EndCurrent()
	}
	// Clear skill activation state and reset one-shot reminders so the new
	// conversation receives fresh skill & deferred-MCP catalogs.
	a.resetRemindersForNewSession()
	// And the session-scoped permission approvals (both copies of the one answer): this
	// conversation is over, so a new one asks again. (The rules themselves are not state —
	// they still describe the same commands.)
	if a.Config.PermissionPolicy != nil {
		a.Config.PermissionPolicy.ResetSessionApprovals()
	}
	a.PermState.setAllowAllAsks(false)
	// The MCP search cost gate's session answers, for exactly the same reason: a refusal
	// recorded while answering THIS conversation must not silence the gate in the next one,
	// and neither must an 「本会话允许」. Without this the gate would be the one piece of
	// session state that outlives the session it belongs to — and a user who denied a search
	// and then changed their mind would have no way back short of a restart. The gate reads
	// these per call, so clearing them IS the reset: nothing cached it.
	a.PermState.MCPSearchBlocked = false
	a.PermState.MCPSearchAllowed = false
	// The computer-use per-app approvals are session state too: a new conversation asks again.
	a.PermState.resetComputerApps()
	// And the judgment gate's memo, for the same reason: it is a per-session
	// shortcut, and a new conversation is not the one whose commands were judged.
	a.ResetAskVerdicts()
	// Drop cached ReadFile hits so the new conversation always sees full file
	// contents instead of "unchanged since last read" hints from the prior session.
	a.clearReadToolCache()
}

// clearReadToolCache invalidates the registered ReadTool's in-memory cache so
// subsequent reads return full file contents after history leaves context
// (/compact, /trim, /rewind, /new).
func (a *AIAgent) clearReadToolCache() {
	if a.Config.ToolRegistry == nil {
		return
	}
	if rt, ok := a.Config.ToolRegistry.GetTool(tools.ToolNameRead).(*tools.ReadTool); ok {
		rt.ClearCache()
	}
}

// resetRemindersForNewSession resets per-conversation reminder state so a
// fresh or compacted session re-injects one-shot catalogs (skills, deferred
// MCP servers) and allows previously activated skills to be viewed again.
func (a *AIAgent) resetRemindersForNewSession() {
	a.activeSkills = nil
	if a.skillListReminder != nil {
		a.skillListReminder.MarkDirty()
	}
	if a.deferredToolReminder != nil {
		a.deferredToolReminder.MarkDirty()
	}
	if a.peersReminder != nil {
		a.peersReminder.Reset()
	}
	if a.runningTasksReminder != nil {
		a.runningTasksReminder.Reset()
	}
	if a.browserStateReminder != nil {
		a.browserStateReminder.Reset()
	}
	if a.userTerminalsReminder != nil {
		a.userTerminalsReminder.Reset()
	}
	a.projectContextReminder.Reset()
	a.gitReminder.Reset()
}

// GetTool retrieves a tool from the agent's registry by name.
func (a *AIAgent) GetTool(name string) tools.Tool {
	return a.Config.ToolRegistry.GetTool(name)
}

// recordSession persists a message to the session store. rs is the owning
// run's state: runs flagged SkipSessionWrites (one-off tasks like /commit,
// /review, ambient, dream) keep their messages out of the main session
// history, leaving a trail in the run's one-off transcript instead.
func (a *AIAgent) recordSession(rs *RunState, msg *session.Message) {
	if a.Config.SessionManager == nil || rs.SkipSessionWrites {
		// Side-channel execution: keep it out of the main session history,
		// but leave a trail in the one-off transcript if one is attached.
		if rs.OneoffRec != nil {
			rs.OneoffRec.record(msg)
		}
		return
	}
	if err := a.Config.SessionManager.AppendMessage(msg); err != nil {
		a.Config.Logger.Error(context.Background(), "Agent: failed to record session message", err)
	}
}

// --- Tool Registry ---

func (a *AIAgent) RegisterTools() {
	// ReadFile/WriteFile/EditFile route through the ACP client's file system
	// (fs/read_text_file, fs/write_text_file) when the client declares the
	// corresponding capability; Bash routes through the client's terminal API
	// when it declares the terminal capability. Other frontends (tui/channel/
	// -p) never set these flags and keep the fully local implementations.
	tracker := tools.NewFileTracker()

	readTool := tools.NewReadTool()
	readTool.SetTracker(tracker)
	if a.Frontend.ACPReadMode {
		readTool.SetACPMode(true)
	}
	a.Config.ToolRegistry.Register(readTool)

	writeTool := tools.NewWriteTool()
	writeTool.SetTracker(tracker)
	if a.Frontend.ACPFileMode {
		writeTool.SetACPMode(true)
	}
	a.Config.ToolRegistry.Register(writeTool)

	editTool := tools.NewEditTool()
	editTool.SetTracker(tracker)
	if a.Frontend.ACPFileMode {
		editTool.SetACPMode(true)
	}
	a.Config.ToolRegistry.Register(editTool)

	a.Config.ToolRegistry.Register(tools.GlobTool{})
	a.Config.ToolRegistry.Register(tools.GrepTool{})
	// Bash — spill oversized outputs to disk via the shared tool_result
	// config (same policy as WebFetch). FullConfig may be nil in bare
	// agents; those keep the plain 1MB-buffer behavior (no spill).
	bashCfg := tools.BashToolConfig{ProcessManager: a.Config.ProcessManager}
	if a.Config.FullConfig != nil {
		bashCfg.ResultBaseDir = a.Config.FullConfig.ToolResult.ResultFileDir()
		bashCfg.MaxResultChars = a.Config.FullConfig.ToolResult.MaxResultChars()
	}
	bashTool := tools.NewBashTool(bashCfg)
	if a.Frontend.ACPTerminalBash {
		bashTool.SetACPMode(true)
	}
	a.Config.ToolRegistry.Register(bashTool)
	a.Config.ToolRegistry.Register(tools.AskUserTool{})

	// WebSearch — only register if at least one provider + key is configured
	if a.Config.FullConfig != nil {
		ws := tools.NewWebSearchTool(webSearchToolConfig(a.Config.FullConfig))
		if ws.Configured() {
			a.Config.ToolRegistry.Register(ws)
		}

		// WebFetch — always registered; the built-in native backend needs no
		// API key (firecrawl providers fall back to native on reserved
		// targets or quota/rate-limit errors).
		a.Config.ToolRegistry.Register(tools.NewWebFetchTool(tools.WebFetchToolConfig{
			Providers:      a.Config.FullConfig.WebFetch.Providers,
			Timeout:        a.Config.FullConfig.WebFetch.Timeout,
			Proxy:          a.Config.FullConfig.WebFetch.Proxy,
			ResultBaseDir:  a.Config.FullConfig.ToolResult.ResultFileDir(),
			MaxReturnChars: a.Config.FullConfig.ToolResult.MaxResultChars(),
		}))

		// Managed browser tools: desktop only (its panel is the interface) and only when
		// config.browser.enabled is on (off by default).
		if a.Frontend.BrowserToolsEnabled && a.Config.FullConfig.Browser.Enabled {
			a.Config.ToolRegistry.Register(tools.BrowserOpenTool{})
			a.Config.ToolRegistry.Register(tools.BrowserSnapshotTool{})
			a.Config.ToolRegistry.Register(tools.BrowserActTool{})
			a.Config.ToolRegistry.Register(tools.BrowserTabsTool{})
			a.Config.ToolRegistry.Register(tools.BrowserWaitTool{})
			a.Config.ToolRegistry.Register(tools.BrowserEvalTool{})
		}
	}

	// RecordMemory / MemoryRecall — only when memory backend is configured (and dropped here
	// when it is not, so a ReloadTools after `memory.type` was cleared leaves no dead tools).
	a.registerMemoryTools()

	// ReadTerminal — read-only inspection of user-opened auxiliary terminals,
	// mounted only when the host frontend supplies a UserTerminalProvider (desktop).
	if a.Config.UserTerminals != nil {
		a.Config.ToolRegistry.Register(tools.NewReadTerminalTool(a.Config.UserTerminals))
	}

	// SavePlan — only registered for frontends with a plan card UI (ACP).
	// TUI/channel have no way to render the structured plan, so the tool
	// would just produce unseen JSON files.
	if a.Frontend.PlanToolEnabled {
		a.Config.ToolRegistry.Register(tools.SavePlanTool{})
	}

	// NotifyUser — mounted only when the local config names a channel that is
	// enabled, opted in as a notification tool (`notify: true`) and able to
	// deliver a direct message. The tool's presence is therefore the statement
	// that a route exists; see notifyTargets for why it can be resolved here.
	if set := a.notifyTargets(); !set.Empty() {
		a.Config.ToolRegistry.Register(tools.NewNotifyUserTool(set))
	}
}

// notifyTargets resolves the notification channels the live config justifies,
// and always returns a set (empty when the config justifies none).
//
// Resolving means calling the configured channels' factories — constructing a
// channel does not connect, so this has no network side effect and is cheap
// enough to run at mount time, on every ReloadTools. The alternative would be
// caching the set on the agent and invalidating it on reload, which is more
// moving parts than a map walk plus a few struct allocations.
//
// A failure inside one channel (a factory refusing its config, a channel that
// does not implement the interface) is that channel's problem and is logged, not
// an error: a missing notification route must never cost the user their agent.
func (a *AIAgent) notifyTargets() *channel.NotifierSet {
	if a.Config.FullConfig == nil {
		// No config is no routes — the same empty set the resolver returns for a
		// config that names nothing, so callers need no special case.
		return channel.NotifiersFromConfig(nil, nil)
	}
	return channel.NotifiersFromConfig(
		a.Config.FullConfig.Channel.ActiveChannels(),
		a.Config.Logger,
	)
}

// applyNotifyGating drops NotifyUser when the live config no longer justifies
// it — the same shape, and for the same reason, as the WebSearch drop in
// ReloadTools: the switch can be turned off (or the channel disabled) while the
// process runs, and RegisterTools only ADDS what the config justifies, so
// without this the model would keep a tool whose every call must fail.
//
// It exists as a function next to applyAskUserGating because ReloadTools is not
// the only thing that may need to re-state the rule.
func (a *AIAgent) applyNotifyGating() {
	if a.notifyTargets().Empty() {
		a.UnregisterTool(tools.ToolNameNotifyUser)
	}
}

func (a *AIAgent) RegisterTool(tool tools.Tool) {
	a.Config.ToolRegistry.Register(tool)
}

// UnregisterTool removes a tool from the agent's registry by name.
func (a *AIAgent) UnregisterTool(name string) {
	a.Config.ToolRegistry.Unregister(name)
}

// applyAskUserGating drops the AskUser tool for a frontend that cannot answer it (the
// non-interactive modes: channel, `tachi -p`, subagents). It reads the CONSTRUCT-TIME inputs
// (PermissionMode, AskUserEnabled), so it is safe to re-run — and it MUST be re-run after
// anything that rebuilds the registry from scratch.
//
// That is the whole reason it exists as a function: RegisterTools registers AskUser
// unconditionally, so ReloadTools (the settings page's rebuild) would otherwise resurrect the
// tool on an agent whose frontend was deliberately denied it — the construction-time gating and
// the reload path have to be the same statement.
func (a *AIAgent) applyAskUserGating() {
	if a.Config.PermissionMode == PermissionModeSkip && !a.Config.AskUserEnabled {
		a.UnregisterTool(tools.ToolNameAskUser)
	}
}

// UnregisterMCPServer removes all tools belonging to an MCP server from
// every data structure: the active tool registry, the deferred pool, and
// the discovered set. This ensures that disabling a server via /mcp toggle
// fully cleans up — no stale tool references remain in DeferredToolReminder
// or MCPSearchTools.
func (a *AIAgent) UnregisterMCPServer(serverName string) {
	prefix := fmt.Sprintf("mcp__%s__", serverName)

	// 1. Unregister from active tool registry
	for _, name := range a.Config.ToolRegistry.GetToolNames() {
		if strings.HasPrefix(name, prefix) {
			a.Config.ToolRegistry.Unregister(name)
			a.Config.Logger.Info(context.Background(), "MCP: unregistered tool from registry", "tool", name)
		}
	}

	pool := a.DeferredPool()

	// 2. Remove from deferred pool
	if pool != nil {
		removed := pool.RemoveByServer(serverName)
		if removed > 0 {
			a.Config.Logger.Info(context.Background(), "MCP: removed tools from deferred pool for server", "count", removed, "server", serverName)
		}
	}

	// 3. Remove from every per-session discovered set — disabling a server
	// is a global fact, so no session should keep its tools marked as loaded.
	if a.Config.MCPManager != nil {
		a.Config.MCPManager.EachDiscoveredSet(func(set *mcp.DiscoveredSet) {
			for _, name := range set.List() {
				if strings.HasPrefix(name, prefix) {
					set.Remove(name)
					a.Config.Logger.Info(context.Background(), "MCP: removed tool from discovered set", "tool", name)
				}
			}
		})
	}
}

// DeferredPool returns the MCP deferred pool owned by the agent's
// MCP manager, or nil if no manager is configured (i.e. MCP disabled).
func (a *AIAgent) DeferredPool() *mcp.DeferredPool {
	if a.Config.MCPManager == nil {
		return nil
	}
	return a.Config.MCPManager.Pool()
}

// SetMCPInitErrors stores per-server MCP connection errors from async init.
// Called by connectMCPBackground; read by the TUI after MCPReadyMsg.
func (a *AIAgent) SetMCPInitErrors(errs []error) {
	a.mcpInitErrors = errs
}

// MCPInitErrors returns per-server MCP connection errors, or nil if all
// servers connected successfully.
func (a *AIAgent) MCPInitErrors() []error {
	return a.mcpInitErrors
}

// discoveredSetFor returns the MCP discovered set for the given session,
// lazily creating and restoring it via the manager. Returns nil when MCP is
// disabled or the session ID is empty. Internal helper.
func (a *AIAgent) discoveredSetFor(sessionID string) *mcp.DiscoveredSet {
	if a.Config.MCPManager == nil || sessionID == "" {
		return nil
	}
	return a.Config.MCPManager.SetFor(sessionID)
}

// currentSessionID returns the ID of the currently active session, or ""
// when no session manager/current session exists.
func (a *AIAgent) currentSessionID() string {
	if a.Config.SessionManager == nil {
		return ""
	}
	cur := a.Config.SessionManager.Current()
	if cur == nil {
		return ""
	}
	return cur.ID
}

// currentDiscoveredSet returns the discovered set of the currently active
// session, or nil when there is none. Internal helper.
func (a *AIAgent) currentDiscoveredSet() *mcp.DiscoveredSet {
	return a.discoveredSetFor(a.currentSessionID())
}

// AddDeferredMCPTools adds MCP tools to the deferred pool and marks the
// DeferredToolReminder as dirty so it fires on the next user message.
// This is used when a user manually enables an MCP server mid-session —
// tools are deferred (not immediately visible to the LLM) and hinted via
// the <system-reminder> deferred-tools block.
// Returns the number of tools added.
func (a *AIAgent) AddDeferredMCPTools(tools []mcp.MCPTool) int {
	pool := a.DeferredPool()
	if pool == nil {
		return 0
	}
	count := 0
	for _, t := range tools {
		dt := mcp.NewDeferredToolFromMCPTool(t, "")
		pool.Add(dt)
		count++
		a.Config.Logger.Info(context.Background(), "MCP: deferred tool (user toggle)", "tool", t.Name())
	}
	a.NotifyDeferredToolsAdded()
	a.Config.Logger.Info(context.Background(), "MCP: added tools to deferred pool from toggle", "count", count)
	return count
}

// sessionAwareDeferredTracker adapts the per-session discovered sets to the
// DeferredToolTracker interface. Contains checks the currently active
// session's set, so the deferred-tool reminder always reflects the session
// the user is talking to (TUI: the one session; channel: the per-thread
// session active when the reminder fires).
type sessionAwareDeferredTracker struct {
	a *AIAgent
}

func (t *sessionAwareDeferredTracker) Contains(name string) bool {
	set := t.a.currentDiscoveredSet()
	return set != nil && set.Contains(name)
}

// sessionAwareTracker returns a DeferredToolTracker backed by the current
// session's discovered set.
func (a *AIAgent) sessionAwareTracker() *sessionAwareDeferredTracker {
	return &sessionAwareDeferredTracker{a: a}
}

// ensureDeferredReminder creates the DeferredToolReminder on first use and
// registers it with the reminder collector exactly once, returning it (nil when
// MCP is not configured). The once-only registration matters because the
// collector's AddReminder only appends: calling it per notification would leave
// the same instance in the list N times.
func (a *AIAgent) ensureDeferredReminder() *systemreminder.DeferredToolReminder {
	a.deferredMu.Lock()
	defer a.deferredMu.Unlock()

	if a.deferredToolReminder != nil {
		return a.deferredToolReminder
	}
	pool := a.DeferredPool()
	if pool == nil {
		return nil
	}
	r := &systemreminder.DeferredToolReminder{
		Provider: &deferredToolProviderAdapter{a: a, pool: pool},
		Tracker:  a.sessionAwareTracker(),
	}
	a.deferredToolReminder = r
	a.Config.ReminderCollector.AddReminder(r)
	return r
}

// NotifyDeferredToolsAdded re-arms the DeferredToolReminder, so the LLM is told
// about the tool set again on the next user message. Safe to call even when the
// reminder hasn't been set up yet — it is created and registered here on first
// use.
//
// This is the ONE entry point for "what the reminder renders is no longer
// true", which is two situations:
//
//   - tools appeared mid-session (a server enabled by hand, an OAuth flow that
//     finished, a refresh that found new tools, a shared pool another session
//     filled). The tools must be in the pool BEFORE calling — see
//     AddDeferredMCPTools — because the reminder reads the pool when it renders.
//   - the SHAPE the block would use changed, with the same tools (the search
//     fell back from the Jev gate to keywords; see markJevSearchDegraded).
//
// A caller that only writes the pool leaves the reminder un-dirtied, and the
// once-per-session guard then keeps the model uninformed for the rest of the
// conversation.
func (a *AIAgent) NotifyDeferredToolsAdded() {
	r := a.ensureDeferredReminder()
	if r == nil {
		return
	}
	r.MarkDirty()

	a.Config.Logger.Info(context.Background(), "MCP: DeferredToolReminder marked dirty")
}

// ToolSchemas returns all tool schemas currently registered with the agent.
func (a *AIAgent) ToolSchemas() []tools.Schema {
	return a.Config.ToolRegistry.GetSchemas()
}

// ToolNames returns registered tool names without triggering Description() calls.
func (a *AIAgent) ToolNames() []string {
	return a.Config.ToolRegistry.GetToolNames()
}

// ClearToolRegistry removes all registered tools. Use when the LLM should
// produce a response without invoking any tools (e.g. /compact summarization).
func (a *AIAgent) ClearToolRegistry() {
	for _, name := range a.Config.ToolRegistry.GetToolNames() {
		a.Config.ToolRegistry.Unregister(name)
	}
}

// RestrictTools unregisters tools based on allowed/disallowed lists.
// When allowed is non-empty, only tools in the whitelist are kept (disallowed ignored).
// When only disallowed is non-empty, those tools are removed and everything else kept.
func (a *AIAgent) RestrictTools(allowed, disallowed []string) {
	if len(allowed) == 0 && len(disallowed) == 0 {
		return
	}

	if len(allowed) > 0 {
		// Whitelist mode: keep only tools in the set.
		keep := make(map[string]bool)
		for _, name := range allowed {
			keep[name] = true
		}
		for _, name := range a.ToolNames() {
			if !keep[name] {
				a.UnregisterTool(name)
			}
		}
		return
	}

	// Blacklist mode: remove only tools in the set.
	remove := make(map[string]bool)
	for _, name := range disallowed {
		remove[name] = true
	}
	for _, name := range a.ToolNames() {
		if remove[name] {
			a.UnregisterTool(name)
		}
	}
}

// SetProcessManager injects a ProcessManager for background process tracking.
// Used by channel Manager to share a single PM across per-turn AIAgent instances.
// Has no effect after RegisterTools() has already been called, so call it before
// Configure().
func (a *AIAgent) SetProcessManager(pm *tools.ProcessManager) {
	a.Config.ProcessManager = pm
}

// SetSharedMCP injects a pre-built MCP manager to be shared across multiple
// AIAgent instances (e.g. per-thread cached agents in channel mode). When
// called BEFORE Configure(), the MCP init step is skipped — the agent
// reuses the provided manager (which carries pool, discovered set, and
// initDone channel) instead of creating its own.
//
// Close() will not tear down shared MCP — the owner (channel.Manager) is
// responsible for closing the manager when the process exits.
func (a *AIAgent) SetSharedMCP(mgr *mcp.Manager) {
	a.Config.MCPManager = mgr
	a.mcpOwned = false
}

// GetLastMessages returns the final LLM message slice from the most recent
// RunConversationStream call. The slice includes every message exchanged
// during that turn: the prior history, the (wrapped) user message, and all
// assistant + tool-call + tool-result messages produced by the agent loop.
// It is safe to read only after the event channel returned by
// RunConversationStream has been fully drained (channel closed).
//
// RunOneOffStream does NOT publish its RunState to currentRun — messages
// from one-off runs (/commit, /review, ambient, dream) are NOT accessible
// via this method. Returns nil if no RunConversationStream has completed.
func (a *AIAgent) GetLastMessages() []llm.Message {
	a.mu.RLock()
	rs := a.currentRun
	a.mu.RUnlock()
	if rs != nil {
		return rs.snapshotMessages()
	}
	return nil
}

// TurnInFlight reports whether a conversation turn is still running.
//
// The RunState outlives its turn (currentRun is deliberately never reset — channel
// mode reads it between turns), so the pointer alone cannot answer this; the run's
// own finished flag does. Both halves are read under a.mu, like every other reader
// of currentRun.
//
// This is the ONE definition of "a turn is in flight": the rewind refusal and the
// integration driver's WaitIdle both wait on it. They need it because a turn's writes
// — its session records — land inside the run goroutine, so whoever must not race
// them has to know whether that goroutine is still there.
func (a *AIAgent) TurnInFlight() bool {
	a.mu.RLock()
	rs := a.currentRun
	a.mu.RUnlock()
	return rs != nil && !rs.isFinished()
}

// dispatchEvent sends an event to the hook dispatcher, if initialised.
// It is a no-op when the hook system is disabled or has no handlers for
// the given event. The payload is populated with the current session ID
// and any extra fields passed via opts.
func (a *AIAgent) dispatchEvent(ctx context.Context, event string, opts hooks.Payload) {
	if a.Config.HookDispatcher == nil {
		return
	}
	if a.Config.SessionManager != nil && a.Config.SessionManager.Current() != nil {
		opts.SessionID = a.Config.SessionManager.Current().ID
	}
	if wd, err := os.Getwd(); err == nil && opts.WorkspaceDir == "" {
		opts.WorkspaceDir = wd
	}
	opts.Event = event
	a.Config.HookDispatcher.Dispatch(ctx, event, opts)
}

// dispatchPermissionResult reports a permission decision to the hook system.
// The only varying field is Approved, so the boilerplate lives here. Shared by
// the bash ask flow (agent_permission.go) and the ConfirmationTool flow
// (tool_executor.go).
func (a *AIAgent) dispatchPermissionResult(ctx context.Context, tc llm.ToolCall, approved bool) {
	a.dispatchEvent(ctx, hooks.EventPermissionResult, hooks.Payload{
		ToolName: tc.Function.Name,
		ToolID:   tc.ID,
		Approved: approved,
	})
}

// KillBackgroundProcesses terminates all tracked background processes
// (ProcessManager). Called when the user interrupts a turn with Ctrl+C so
// that long-running background tasks started during the turn (e.g. an http
// server launched with background=true) do not outlive the cancellation.
// Safe to call on a nil agent.
func (a *AIAgent) KillBackgroundProcesses() {
	if a == nil || a.Config.ProcessManager == nil {
		return
	}
	a.Config.ProcessManager.KillAll()
}

// --- Usage billing ledger wiring ---
// See docs/2026-08-05-usage-billing.md. Every LLM call (loop turns, one-off
// runs, direct CreateChat calls) is recorded by a RecordingProvider wrapped
// around each provider at construction time.

// usageDirFn returns the ledger directory; injectable for tests (mirrors the
// oneoffHomeDirFn pattern in oneoff_recorder.go).
var usageDirFn = config.UsageDir

var (
	globalUsageRecorderOnce sync.Once
	globalUsageRecorder     *llm.UsageRecorder
)

// getGlobalUsageRecorder returns the process-wide usage ledger recorder,
// created lazily from <home>/usage/. Constructing it has no side effects —
// the directory is created only on the first Record. AgentConfig
// UsageRecorder injection (tests, per-process managers) takes precedence.
func getGlobalUsageRecorder() *llm.UsageRecorder {
	globalUsageRecorderOnce.Do(func() {
		globalUsageRecorder = llm.NewUsageRecorder(usageDirFn())
	})
	return globalUsageRecorder
}

// usageRecorder returns the agent's ledger recorder: the injected one wins,
// else the process-wide singleton.
func (a *AIAgent) usageRecorder() *llm.UsageRecorder {
	if a.Config.UsageRecorder != nil {
		return a.Config.UsageRecorder
	}
	return getGlobalUsageRecorder()
}

// UsageRecorder returns the agent's usage billing ledger recorder (the
// injected one, or the process-wide singleton). Frontends pass it to
// ComputeSessionUsage for /usage. Always non-nil in practice — the recorder
// is constructed without side effects and cannot fail; ComputeSessionUsage
// still tolerates nil defensively.
func (a *AIAgent) UsageRecorder() *llm.UsageRecorder {
	return a.usageRecorder()
}

// WrapProviderForUsage wraps p with the process-wide usage ledger recorder,
// resolving price snapshots via cfg. Idempotent — an already-wrapped provider
// passes through unchanged. This is the escape hatch for bare-agent call
// sites (dream runner, channel /model compact) that construct
// providers outside NewAIAgentWithConfig: wrapping here keeps their LLM calls
// billed even though kind/session tagging happens at RunOneOffStream. The
// ledger row's provider name comes from the provider itself.
func WrapProviderForUsage(p llm.Provider, cfg *config.Config) llm.Provider {
	return wrapForUsage(p, getGlobalUsageRecorder(), cfg)
}

// GlobalUsageRecorder returns the process-wide usage ledger recorder (the
// same instance NewAIAgentWithConfig uses when no recorder is injected).
// Channel/ACP/bot frontends use it for /usage and one-off provider wrapping.
func GlobalUsageRecorder() *llm.UsageRecorder {
	return getGlobalUsageRecorder()
}

// wrapForUsage wraps p with rec for usage billing, resolving price snapshots
// via cfg. Idempotent (WrapRecordingProvider); nil p passes through
// untouched.
//
// The ledger row's provider name is taken from the provider itself
// (Provider.ProviderName): config-resolved providers carry their config name
// via NewNamedProvider (through the decorator chain), so callers never pass
// or think about names. Bare providers (test mocks, ad-hoc construction)
// return "" and fall back to the type name.
//
// rec is always non-nil at every call site (injected recorder, or
// usageRecorder/getGlobalUsageRecorder which never return nil); WrapRecording
// Provider still guards nil defensively.
func wrapForUsage(p llm.Provider, rec *llm.UsageRecorder, cfg *config.Config) llm.Provider {
	if p == nil {
		return p
	}
	return llm.WrapRecordingProvider(p, rec,
		func(provider llm.Provider, model string) llm.ResolvedPrice {
			return llm.ResolveModelPriceAt(cfg, provider.ProviderName(), model, time.Now())
		},
		func(provider llm.Provider, model string) float64 {
			return llm.ResolveCreditRate(cfg, provider.ProviderName(), model)
		})
}

// wrapUsageProviders wraps every provider in cfg with usage-ledger recording.
// Must run BEFORE the config is adopted so all derived providers
// (CompactStrategy, Setup*Provider, keyword extractor) see wrapped instances.
// rec == nil disables wrapping (no recording, no overhead).
func wrapUsageProviders(cfg *AgentConfig, rec *llm.UsageRecorder) {
	if rec == nil {
		return
	}
	// Provider names come from the providers themselves (NewNamedProvider);
	// nothing to thread through here.
	cfg.Resolved.Provider = wrapForUsage(cfg.Resolved.Provider, rec, cfg.FullConfig)
	cfg.TitleProvider = wrapForUsage(cfg.TitleProvider, rec, cfg.FullConfig)
	cfg.CommitProvider = wrapForUsage(cfg.CommitProvider, rec, cfg.FullConfig)
	cfg.ReviewProvider = wrapForUsage(cfg.ReviewProvider, rec, cfg.FullConfig)
	cfg.RunProvider = wrapForUsage(cfg.RunProvider, rec, cfg.FullConfig)
	cfg.SubagentProvider = wrapForUsage(cfg.SubagentProvider, rec, cfg.FullConfig)
	// Adversarial providers are intentionally NOT wrapped here: pre-resolved
	// pointers must survive construction untouched (tests pin this contract).
	// They are wrapped once after the Setup section via wrapResolvedAdversarial.
}

// wrapResolvedAdversarial wraps the adversarial providers (whether
// caller-pre-resolved in cfg or resolved by SetupAdversarialProviders from
// config) with usage billing. It runs after the Setup section — before that,
// the pre-resolved pointers must stay untouched (see wrapUsageProviders) and
// the config-resolved ones do not exist yet. WrapRecordingProvider's
// idempotence makes this safe even if a provider was already wrapped.
//
// The loop iterates the actual list (not the config), so caller-pre-resolved
// providers are covered even when config resolution has nothing to wrap;
// names come from the providers themselves, falling back to the type name.
func wrapResolvedAdversarial(cfg *AgentConfig, rec *llm.UsageRecorder, full *config.Config) {
	if rec == nil || cfg == nil {
		return
	}
	for i := range cfg.AdversarialModels {
		cfg.AdversarialModels[i] = wrapForUsage(cfg.AdversarialModels[i], rec, full)
	}
	cfg.AdversarialJudge = wrapForUsage(cfg.AdversarialJudge, rec, full)
}

// Close releases resources held by the agent, including killing all tracked
// background processes. Safe to call on a nil agent.
func (a *AIAgent) Close() {
	// Fire session_end hook before tearing down, so integrations (e.g. Herdr)
	// can mark the agent as idle before the process exits.
	a.dispatchEvent(context.Background(), hooks.EventSessionEnd, hooks.Payload{})

	a.closeACP()

	if a.Config.ProcessManager != nil {
		a.Config.ProcessManager.KillAll()
	}
}
