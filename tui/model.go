package tui

import (
	"context"
	"fmt"
	"strings"
	"time"

	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"

	"github.com/monsterxx03/tachi/agent"
	cmds "github.com/monsterxx03/tachi/agent/commands"
	"github.com/monsterxx03/tachi/agent/mcp"
	"github.com/monsterxx03/tachi/agent/tools"
	"github.com/monsterxx03/tachi/config"
	"github.com/monsterxx03/tachi/dream"
	"github.com/monsterxx03/tachi/llm"
	"github.com/monsterxx03/tachi/node"
	"github.com/monsterxx03/tachi/pkg/logger"
	"github.com/monsterxx03/tachi/pkg/strutil"
	"github.com/monsterxx03/tachi/session"
)

type state int

const (
	stateIdle state = iota
	stateWaiting
	stateStreaming
	stateSelectingModel
	stateAwaitingConfirmation
	stateAskUserQuestion
	stateSelectingSession
	stateManagingMCP
)

// turnRunning reports whether a TURN is in flight: stateWaiting (the message was submitted, the
// first delta has not arrived) or stateStreaming (tokens arriving). Everything keyed on "the user
// may still type" or "how does a submit behave" asks THIS, never the two states spelled out again.
//
// stateWaiting was the hole: the key handler had no case for it and the input was disabled, so
// every keystroke between Enter and the first token was dropped on the floor — silently, and for
// as long as the provider takes to start answering. It is the SAME span as streaming (a turn is
// running), so it gets the same treatment: typing stays enabled and the text is queued for the
// next turn. Found by a CI failure whose race the window made reachable: the itest driver polls
// the SCREEN, and a request can reach the mock before the busy frame is painted, so it may type
// in exactly this window.
func turnRunning(st state) bool { return st == stateWaiting || st == stateStreaming }

type toolCallDisplay struct {
	Name              string
	ID                string
	Args              string
	Preview           string
	Result            string
	IsError           bool
	IsSubagent        bool
	Done              bool
	StartedAt         time.Time
	Duration          time.Duration
	IterCount         int            // sub-agent iteration count
	SubagentToolCalls map[string]int // real-time subagent internal tool call counts
}

type pendingConfirm struct {
	toolName string
	toolID   string
	toolArgs string
	diff     string
}

type chatMessage struct {
	Role         string
	Content      string
	ProcessSteps []processStep // populated when Role == "process_group"

	// The /btw note (Role == "btw"): the question its header shows, the tool calls it made
	// (one dim line each — a note is a glance, not a turn), and whether it is still writing.
	// Content is the answer and is the only part rendered as markdown.
	BtwQuestion string
	BtwTools    []string
	BtwRunning  bool
	BtwError    string
}

// pendingSwitchProvider stores the target provider name when switching to a
// smaller-context model that needs compaction first. The switch is deferred
// until after compaction completes, so the old (wider-context) provider can
// be used for the LLM summarization call. applyPendingSwitch re-resolves the
// name via the agent's FullConfig (SetResolvedProvider), so no pre-built
// provider instance or resolved config fields need to be carried across the
// compact run.
type pendingSwitchProvider struct {
	providerName string // config provider name; re-resolved by applyPendingSwitch
	providerInfo string // display string for statusbar/chatview
}

// reviewOrch tracks an in-flight /review run (single or multi-round).
// Non-nil reviewOrch + isReviewing=true means the orchestrator is between
// round 1 and the final round's TurnComplete. The orchestrator owns the
// report directory, every round's exact output path (written into the prompt
// before the round starts, verified with os.Stat after it ends) and the
// round/providers/reports bookkeeping — the TUI only drives Next()/Complete()
// and renders. See agent/commands/review.go.

// switchProviderMsg is sent by compactForModelSwitch's no-compaction early
// return path. Since tea.Cmd closures run in a separate goroutine, they
// MUST NOT mutate Model fields directly — instead they return a message
// that the Update function handles synchronously.
type switchProviderMsg struct {
	providerName string // config provider name; re-resolved by applyPendingSwitch
	providerInfo string // display string for statusbar/chatview
}

type Model struct {
	statusbar StatusBar
	chatview  ChatView
	planView  PlanView
	input     InputArea

	width  int
	height int

	agent        *agent.AIAgent
	systemPrompt string // system prompt sent with every turn
	chatOpts     llm.ChatOptions
	history      []llm.Message

	state        state
	thinkingMode bool
	// wakePaused is set when the user stops a turn (Ctrl+C) and cleared when they
	// next submit or steer. Automatic wake turns are held meanwhile: "stop" must
	// not be followed by the agent continuing on its own a second later.
	wakePaused bool
	// wakeTurn marks the run this terminal started on its own, from finished
	// tasks. Its success is not announced (the user may be away and the result is
	// already in the transcript); its failure still is.
	wakeTurn     bool
	thinkingView ThinkingView
	copyMode     bool
	cancelFunc   context.CancelFunc
	eventCh      <-chan agent.AgentEvent
	steerCh      chan agent.SteerInput // agent → TUI: steer check requests read pending input from here
	// steerCh 无需在 TurnComplete/Error 时置 nil：事件顺序处理，旧 turn 的
	// loop 退出后不会再有 SteerCheck；新 turn 会在 sendMessage 里重建 channel。
	// channel 为缓冲 1，且 agent 侧有 steer 超时兜底：即使旧 turn 的
	// SteerCheck 与重建后的新 channel 错配，旧 turn 也会在超时后继续，
	// 不会永久挂死（见 agent.applySteer 的 defaultSteerTimeout）。
	totalUsage     llm.Usage
	sessionCost    float64 // cumulative session cost in CNY (per-call incremental)
	pendingConfirm *pendingConfirm
	askUserView    *AskUserView
	termTakeover   *termTakeoverState
	dismissedTerm  string

	savedHistory  []llm.Message            // conversation history saved before a one-off run (e.g. /commit)
	isCompacting  bool                     // true during compact LLM call (distinct from savedHistory)
	isResearching bool                     // true during deep research (blocks user input)
	isReviewing   bool                     // true during a review run (single or multi-round; blocks user input)
	reviewOrch    *cmds.ReviewOrchestrator // non-nil while a review is running (see reviewOrch doc above)
	forkedAgent   *agent.ForkedAgent       // active forked agent (e.g. /review), closed on TurnComplete/error
	// autoCompacted records that the run in flight already compacted on its own
	// (AgentEventAutoCompactDone, success). It is what keeps a /compact turn from being compacted
	// twice when the loop got there first: the savedHistory rollback belongs to the compaction that
	// this run has already performed (see the isOneOff guard in model_events.go). Set by the event,
	// cleared at turn start and when it is consumed.
	autoCompacted bool
	// researchReminder / reviewReminder: pending artifact reminder blocks
	// awaiting splice into m.history. research is written by the research
	// goroutine (safe via happens-before through the status channel) and
	// spliced in researchDoneMsg; review is set by appendReviewArtifact and
	// spliced after the one-off savedHistory restore (splicing earlier would
	// be wiped by m.history = m.savedHistory).
	researchReminder string
	reviewReminder   string

	pendingQueue     []string // messages queued during streaming for auto-send on TurnComplete
	streamGen        int      // incremented on each new stream; used to ignore stale events
	streamFlushArmed bool     // true while a 16ms streamFlushMsg timer is in flight

	// The /btw side question runs on its OWN stream, generation and cancel handle, kept apart
	// from eventCh/streamGen so neither side mistakes the other's events for its own. It never
	// touches the turn's state: the session can be idle or busy while a note is being written,
	// and the note is not part of the conversation.
	btwCh      <-chan agent.AgentEvent
	btwGen     int
	btwCancel  context.CancelFunc
	btwRunning bool

	// pendingSwitchProvider stores provider switch info when switching to a
	// smaller-context model that needs compaction first. When non-nil, the
	// switch is deferred until after the compaction completes.
	pendingSwitchProvider *pendingSwitchProvider
	// compactForSwitch is true when a compaction was triggered by an
	// auto-switch-to-smaller-model flow (rather than the /compact command).
	compactForSwitch bool

	cfg *config.Config
	// tailnet is the embedded Tailscale network, when this process joined one (nil
	// otherwise); the sending side falls back to it for peers the host network cannot
	// reach.
	tailnet node.Tailnet
	// delegators is this machine's sending side for delegated work (peers + the records of what
	// was delegated). It is built on the first ask — the '#' picker's wiring at startup and a user
	// turn are both that ask — and stays nil while this machine has nothing to delegate to (no
	// peers configured and discovery off, so there is no sending side to build).
	// Only the Update goroutine touches it (see delegator()).
	delegators *node.DelegatorCache

	// The /model picker's state. providerItems is the whole configured list (what /model read from
	// the config), while providerShown is what the reader is looking at — the same list narrowed by
	// providerFilter. Everything the picker does by index (the highlight, Enter, the visible window)
	// is in terms of providerShown, because that is the list on screen; providerItems is only ever
	// re-filtered.
	//
	// Why the split exists: this machine's config holds seventy providers and a terminal shows about
	// twenty lines, so the list has both too much to scroll through and too much to fit. The filter
	// answers the first, the window (providerScrollOff) the second.
	providerItems     []config.ProviderConfig
	providerShown     []config.ProviderConfig
	providerFilter    string
	providerSelIdx    int
	providerScrollOff int // first visible row of providerShown

	mcpManager      *mcp.Manager
	mcpServers      []config.MCPServerConfig
	mcpView         MCPView // overlay for /mcp management
	subcommandInput string  // raw input text for subcommand parsing (e.g. "/mcp list")

	sessionList      []*session.Session // for /sessions selection
	sessionSelIdx    int
	sessionScrollOff int // scroll offset for session list

	notifyOnComplete bool // whether to send terminal notification on turn complete

	mcpReady bool // whether MCP background init has completed

	// mcpSwitching is true while a /mcp profile switch goroutine is in
	// flight. Set on the main goroutine when the switch starts, cleared when
	// mcpProfileSwitchedMsg arrives. Guards re-entrant /mcp mutations
	// (profile / toggle / reconnect / auth) whose effects a concurrent
	// switch would silently clobber.
	mcpSwitching bool

	dreamOrch *dream.Orchestrator // active dream orchestrator (nil when idle)

	logger *logger.Logger
}

// MCPReadyMsg is sent to the TUI when MCP background initialization completes.
type MCPReadyMsg struct{}

type ModelConfig struct {
	Agent              *agent.AIAgent
	SystemPrompt       string
	ChatOpts           llm.ChatOptions
	ProviderInfo       string
	Config             *config.Config
	ContextWindow      int64
	InitialHistory     []llm.Message
	InitialSessionMsgs []session.Message
	InitialSessionList []*session.Session // for --resume: show session selection UI on startup
	MCPManager         *mcp.Manager
	MCPServers         []config.MCPServerConfig
	Tailnet            node.Tailnet
}

func NewModel(cfg ModelConfig) *Model {
	m := &Model{
		statusbar:        NewStatusBar(cfg.ProviderInfo, cfg.ContextWindow),
		chatview:         NewChatView(),
		planView:         NewPlanView(),
		input:            NewInputArea(inputHistoryMax(cfg.Config), inputHistoryFilePath(), cfg.Agent.Logger()),
		agent:            cfg.Agent,
		systemPrompt:     cfg.SystemPrompt,
		chatOpts:         cfg.ChatOpts,
		state:            stateIdle,
		cfg:              cfg.Config,
		mcpManager:       cfg.MCPManager,
		mcpServers:       cfg.MCPServers,
		tailnet:          cfg.Tailnet,
		thinkingView:     NewThinkingView(),
		notifyOnComplete: cfg.Config.TUI.NotifyEnabled(),
	}

	if len(cfg.InitialHistory) > 0 {
		m.history = cfg.InitialHistory
		m.chatview.LoadHistory(cfg.InitialSessionMsgs)
		m.planView.LoadHistory(cfg.InitialSessionMsgs)
		m.rebuildTotalUsage(cfg.InitialSessionMsgs)
	}

	if len(cfg.InitialSessionList) > 0 {
		m.sessionList = cfg.InitialSessionList
		m.sessionSelIdx = 0
		m.clampSessionScroll()
		m.setState(stateSelectingSession)
	} else if cfg.InitialSessionList != nil {
		// --resume with no sessions available
		m.chatview.AddMessage(chatMessage{
			Role:    "assistant",
			Content: "No sessions found to resume.",
		})
	}

	// Sync session info to the statusbar if there's already a current session.
	m.syncSessionInfo()

	// The reference popup's namespaces read the same stores the agent does; wiring them here keeps
	// the store's memoized list as the one source of truth for both the picker and the expansion.
	// The node namespace resolves through this machine's own sending side, which is why it is wired
	// after the config is in place (and again whenever the config is reloaded).
	m.input.SetSessionSource(newSessionSource(m.agent))
	m.syncAgentSource()

	// Show the initial thinking level (provider config default until /thinking
	// or /model changes it).
	m.syncThinkingBadge()
	m.chatview.SetWelcomeInfo(buildWelcomeInfo(cfg.ProviderInfo, m.currentThinkingLevel()))

	// Start watching for MCP background init completion (async connect).
	// This returns immediately; the actual wait happens in the background.
	if len(m.mcpServers) > 0 || m.agent.MCPReady() != nil {
		m.statusbar.SetMCPEnabled(true)
	}
	m.waitForMCP()

	m.refreshSkillCompletions()
	m.enableTUITerminal()

	return m
}

func (m *Model) syncSessionInfo() {
	sm := m.agent.SessionManager()
	if sm == nil {
		return
	}
	if curr := sm.Current(); curr != nil {
		m.statusbar.SetSessionInfo(curr.Title, curr.ID)
		// The picker leaves the conversation you are in out of its list — but it
		// has to KNOW it, and this is the one place that tracks it (every load,
		// creation, compaction and title change lands here).
		m.input.SetCurrentSession(curr.ID)
	} else {
		m.statusbar.SetSessionInfo("", "")
		m.input.SetCurrentSession("")
	}
}

// syncThinkingBadge refreshes the statusbar's thinking-level indicator.
// It shows the USER-SELECTED level (raw, not model-normalized): the per-session
// override set via /thinking, else the provider's configured thinking_level,
// else "default". The agent's Config.Thinking/ThinkingEffort hold the
// normalized effective values (e.g. "max" degrades to "high" on models that
// don't support it) — those are what's actually sent to the API, but the
// statusbar reflects what the user configured.
func (m *Model) syncThinkingBadge() {
	level := m.currentThinkingLevel()
	m.statusbar.SetThinkingLevel(level)
	m.chatview.welcome.ThinkingLevel = level
}

// currentThinkingLevel resolves the user-facing thinking level for the current
// session: the per-session override (session.ThinkingLevel, set via /thinking)
// wins; otherwise the active provider's configured thinking_level is shown;
// "default" when neither is set.
//
// Reading the RAW spec value (pCfg.Spec.ThinkingLevel) is deliberate and
// differs from the ACP side (currentThinkingValue reads the agent's resolved
// config): the statusbar reflects what the USER configured, not the resolved
// runtime value. Since client-side normalization was removed, the two agree
// for concrete levels ("max" stays "max"); they only differ for "none"/""
// which the raw field expresses directly.
func (m *Model) currentThinkingLevel() string {
	sm := m.agent.SessionManager()
	if sm != nil {
		if curr := sm.Current(); curr != nil && curr.ThinkingLevel != "" {
			return curr.ThinkingLevel
		}
	}
	// No active session — reflect a pending override set via /thinking at
	// startup (before the first message creates a session).
	if m.agent.PendingSessionThinking() != "" {
		return m.agent.PendingSessionThinking()
	}
	// Fall back to the active provider's configured thinking_level (raw).
	if m.cfg != nil {
		providerName := ""
		if sm != nil {
			if curr := sm.Current(); curr != nil && curr.ProviderName != "" {
				providerName = curr.ProviderName
			}
		}
		// Empty name → default provider (ProviderConfig resolves it).
		if pCfg := m.cfg.ProviderConfig(providerName); pCfg != nil && pCfg.Spec.ThinkingLevel != "" {
			return pCfg.Spec.ThinkingLevel
		}
	}
	return "default"
}

// startTurn prepares the Model for a new agent stream and returns the context
// that stream must run under.
//
// Every path that assigns m.eventCh has to call this first. It does two things
// that are easy to get wrong separately:
//
//  1. Cancels any in-flight turn. Without this the previous agent goroutine can
//     sit at a steer point waiting on the steer channel that the TUI has already
//     stopped reading, while the TUI waits on the replaced eventCh — a deadlock
//     with no error and no output.
//
//  2. Bumps streamGen, so late events from the cancelled stream are recognised
//     as stale and dropped (see the msg.gen checks in Update).
//
// These were previously open-coded at seven call sites; the cancel half was
// missing from all of them until it caused exactly the hang described above.
//
// Note /research is deliberately not a caller: it owns a WithTimeout context,
// streams progress over its own channel rather than eventCh, and is guarded by
// isResearching instead of streamGen.
func (m *Model) startTurn() context.Context {
	// Every turn is a user (or command) turn until a wake turn says otherwise
	// right after calling this.
	m.wakeTurn = false
	if m.cancelFunc != nil {
		m.cancelFunc()
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.cancelFunc = cancel
	m.streamGen++
	// A new turn starts with no compaction behind it: the flag describes the run
	// that is ending, not the one starting (see Model.autoCompacted).
	m.autoCompacted = false
	return ctx
}

// accumulateUsage merges an llm.Usage into totalUsage and refreshes the
// status bar and cost display. Called after each API call (tool-call rounds
// and TurnComplete) to keep the status bar in sync.
func (m *Model) accumulateUsage(u *llm.Usage) {
	if u == nil {
		return
	}
	m.totalUsage.InputTokens += u.InputTokens
	m.totalUsage.OutputTokens += u.OutputTokens
	m.totalUsage.CacheCreationInputTokens += u.CacheCreationInputTokens
	m.totalUsage.CacheReadInputTokens += u.CacheReadInputTokens
	// Session cost accumulates incrementally per call, billed at the price
	// effective when the call was made — the same per-call snapshot semantics
	// as the usage ledger (see costForUsage), so the statusbar stays in line
	// with /usage.
	m.sessionCost += m.costForUsage(u)
	m.statusbar.SetUsage(&m.totalUsage)
	m.statusbar.SetCost(m.sessionCost)
}

// costForUsage computes the CNY cost of a single API call, delegating the
// billing arithmetic to llm.CostForUsage — the SAME rules as the usage
// ledger (RecordingProvider.record + UsageRow.Cost): cache-miss input
// normalization per provider family and per-call price snapshots. This keeps
// the statusbar cost consistent with /usage.
// Returns 0 when no price is available (unknown model / no overrides, or a
// bare agent without a configured provider — e.g. unit tests).
func (m *Model) costForUsage(u *llm.Usage) float64 {
	if u == nil || m.agent == nil {
		return 0
	}
	p := m.agent.Provider()
	if p == nil {
		return 0
	}
	price := cmds.ResolveModelPrice(m.cfg, m.currentProviderName(), p.Model())
	if price == nil || (price.InputPrice == 0 && price.OutputPrice == 0) {
		return 0
	}
	return llm.CostForUsage(u, price, p.Name())
}

// currentProviderName returns the config provider name for cost resolution:
// the session's recorded provider (kept in sync on /model switch), falling
// back to the active config provider when no session is current yet.
func (m *Model) currentProviderName() string {
	if sm := m.agent.SessionManager(); sm != nil {
		if curr := sm.Current(); curr != nil && curr.ProviderName != "" {
			return curr.ProviderName
		}
	}
	if m.cfg != nil {
		return m.cfg.DefaultProviderName()
	}
	return ""
}

// waitForMCP starts a background goroutine that waits for MCP async init
// and sends an MCPReadyMsg to the TUI when complete. Does nothing if
// MCP isn't configured.
func (m *Model) waitForMCP() {
	if m.agent == nil {
		return
	}
	m.mcpReady = false

	// Use a tea.Cmd for proper lifecycle — Bubble Tea will run it in a goroutine.
	// But since we call waitForMCP from NewModel before the program starts,
	// we return a command via the Init() method instead.
}

// mcpReadyCmd returns a tea.Cmd that waits for MCP background init to complete.
func (m *Model) mcpReadyCmd() tea.Cmd {
	if m.agent == nil {
		return nil
	}
	readyCh := m.agent.MCPReady()
	return func() tea.Msg {
		<-readyCh
		return MCPReadyMsg{}
	}
}

// handleMCPReady is called when MCP background init completes.
// It updates the model state and logs completion.
func (m *Model) handleMCPReady() {
	m.mcpReady = true
	m.statusbar.SetMCPReady(true)
	if m.logger != nil {
		m.logger.Info(context.Background(), "TUI: MCP background init completed")
	}

	// Read MCP connection errors and display in status bar.
	if m.agent != nil {
		if errs := m.agent.MCPInitErrors(); len(errs) > 0 {
			msg := formatMCPInitErrors(errs)
			m.statusbar.SetMCPError(msg)
		}
	}
}

// formatMCPInitErrors formats MCP connection errors into a compact string
// suitable for the status bar. Single errors show a short summary; multiple
// errors show a count with the first server name.
func formatMCPInitErrors(errs []error) string {
	if len(errs) == 1 {
		msg := errs[0].Error()
		// Truncate to keep status bar compact
		if len(msg) > 40 {
			msg = strutil.Truncate(msg, 37)
		}
		return msg
	}
	return fmt.Sprintf("%d servers failed", len(errs))
}

// refreshSkillCompletions queries the agent's skill store and pushes skill
// names/descriptions into the input area for slash-command autocompletion.
func (m *Model) refreshSkillCompletions() {
	if m.agent == nil {
		m.input.SetSkills(nil, nil)
		return
	}
	store := m.agent.SkillStore()
	if store == nil {
		m.input.SetSkills(nil, nil)
		return
	}
	metas := store.List()
	names := make([]string, 0, len(metas))
	descs := make(map[string]string, len(metas))
	for _, meta := range metas {
		if !meta.Enabled {
			continue // disabled skills are not activatable — no completion
		}
		names = append(names, meta.Name)
		descs[meta.Name] = meta.Description
	}
	m.input.SetSkills(names, descs)
}

func (m *Model) Init() tea.Cmd {
	return tea.Batch(m.mcpReadyCmd())
}

func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		m.layout()
		return m, nil

	case MCPReadyMsg:
		m.handleMCPReady()
		return m, nil

	case taskWakeMsg:
		return m, m.tryWake()

	case termOutputMsg:
		m.syncTermTakeover()
		return m, nil

	case tea.KeyMsg:
		// In thinking mode, route scroll keys to the thinking view
		if m.thinkingMode {
			s := msg.String()
			if s == "pgup" || s == "pgdown" || s == "ctrl+u" || s == "ctrl+d" {
				var cmd tea.Cmd
				m.thinkingView, cmd = m.thinkingView.Update(msg)
				return m, cmd
			}
		}
		return m.handleKeyMsg(msg)

	case tea.MouseWheelMsg:
		if m.thinkingMode {
			var cmd tea.Cmd
			m.thinkingView, cmd = m.thinkingView.Update(msg)
			return m, cmd
		}
		var cmd tea.Cmd
		m.chatview, cmd = m.chatview.Update(msg)
		return m, cmd

	case InputSubmitMsg:
		text := string(msg)
		// The user is here again.
		m.wakePaused = false

		// During adversarial review: block ALL input BEFORE command/skill
		// resolution. Must be the first gate — streaming-time input would
		// otherwise enter pendingQueue and get injected into the running
		// review fork at the next steer check (breaking round isolation),
		// and /skill-style inputs would slip through while state ==
		// stateWaiting (round transitions), cancelling the round via
		// startTurn in sendSkillMessage.
		if m.isReviewing {
			m.chatview.AddMessage(chatMessage{
				Role:    "assistant",
				Content: "⚔️ 对抗式审查进行中，请等待完成",
			})
			return m, nil
		}

		cmd := findCommand(text)
		if cmd == nil {
			cmd = findCommandByPrefix(text)
		}

		// If no command matched but input starts with "/", try skill resolution.
		if cmd == nil && len(text) > 1 && text[0] == '/' {
			store := m.agent.SkillStore()
			if store != nil {
				// Extract skill name and extra args (e.g., "/code-review main.go")
				parts := strings.SplitN(text, " ", 2)
				skillName := strings.TrimPrefix(parts[0], "/")
				if name, found := store.ResolveCommand(skillName); found {
					extraArgs := ""
					if len(parts) > 1 {
						extraArgs = parts[1]
					}
					// During a running turn: can't activate skills mid-turn
					if turnRunning(m.state) {
						m.chatview.AddMessage(chatMessage{
							Role:    "assistant",
							Content: "请等待当前回合完成后再执行命令",
						})
						return m, nil
					}
					m.subcommandInput = text
					return m, m.sendSkillMessage(name, extraArgs)
				}
			}
		}

		// During deep research: block all user input
		if m.isResearching {
			m.chatview.AddMessage(chatMessage{
				Role:    "assistant",
				Content: "🔬 深度研究进行中，请等待完成后输入",
			})
			return m, nil
		}

		// During a running turn (streaming, or the gap before the first token): queue regular
		// messages, allow /new, block other commands.
		if turnRunning(m.state) {
			if cmd != nil && cmd.Name == "/new" {
				// /new during streaming: clear queue, cancel current stream, reset.
				m.pendingQueue = nil
				m.chatview.RemovePendingItems()
				m.statusbar.SetPendingCount(0)
				if m.cancelFunc != nil {
					m.cancelFunc()
				}
				m.subcommandInput = text
				return m, cmd.handler(m)
			}
			if cmd != nil {
				// Other slash commands: show a hint instead of queueing.
				m.chatview.AddMessage(chatMessage{
					Role:    "assistant",
					Content: "请等待当前回合完成后再执行命令",
				})
				return m, nil
			}
			// Queue regular text for auto-send after TurnComplete.
			if text == "" {
				return m, nil
			}
			m.pendingQueue = append(m.pendingQueue, text)
			m.chatview.AddPendingItem(text)
			m.statusbar.SetPendingCount(len(m.pendingQueue))
			return m, nil
		}

		// Normal (idle) state.
		if cmd != nil {
			m.subcommandInput = text
			return m, cmd.handler(m)
		}
		return m, m.sendMessage(text)

	case agentEventMsg:
		if msg.gen != m.streamGen {
			return m, nil // stale event from a previous stream
		}
		return m, m.withFlush(m.handleAgentEvent(msg.event))

	case agentEventBatchMsg:
		if msg.gen != m.streamGen {
			return m, nil // stale batch from a previous stream
		}
		var cmd tea.Cmd
		for _, ev := range msg.events {
			cmd = m.handleAgentEvent(ev)
			if cmd == nil {
				// Modal / terminal event paused or finished the stream — stop consuming.
				break
			}
		}
		return m, m.withFlush(cmd)

	case streamFlushMsg:
		m.streamFlushArmed = false
		if msg.gen == m.streamGen {
			m.chatview.FlushIfDirty()
		}
		return m, nil

	case btwEventMsg:
		if msg.gen != m.btwGen {
			return m, nil // stale event from a note that was abandoned
		}
		return m, m.withFlush(m.handleBtwEvent(msg.event))

	case btwDoneMsg:
		if msg.gen != m.btwGen {
			return m, nil
		}
		// The stream closed without a terminal event (a cancelled run, a dead provider).
		// The note still has to stop looking like it is writing.
		if m.btwRunning {
			m.finishBtw("")
		}
		return m, nil

	case tea.PasteMsg:
		if m.state == stateIdle || turnRunning(m.state) {
			// A paste carrying NOTHING means the clipboard held no text — which is exactly the case
			// in which a terminal cannot deliver an image: if the clipboard has one, that is what the
			// reader meant (see pasteClipboard). Terminals differ on whether they report such a
			// gesture at all, which is why ctrl+v exists as well.
			if msg.Content == "" {
				return m, m.pasteClipboard()
			}
			oldHeight := m.input.Height()
			var cmd tea.Cmd
			m.input, cmd = m.input.Update(msg)
			if m.input.Height() != oldHeight {
				m.layout()
			}
			return m, cmd
		}

	case clipboardPasteMsg:
		return m.handleClipboardPaste(msg)

	case spinner.TickMsg:
		if m.state == stateWaiting || m.state == stateStreaming {
			m.chatview.AdvanceSpinner()
			return m, m.statusbar.Update(msg)
		}

	case streamDoneMsg:
		if msg.gen != m.streamGen {
			return m, nil // stale stream-close from a previous stream
		}
		if m.state != stateIdle {
			m.pendingQueue = nil
			m.chatview.RemovePendingItems()
			m.statusbar.SetPendingCount(0)
			m.chatview.FinishStreaming()
			m.setState(stateIdle)
			m.cancelFunc = nil
			m.eventCh = nil
		}

	case mcpStatusMsg:
		m.chatview.AddMessage(chatMessage{
			Role:    "assistant",
			Content: msg.content,
		})
		if msg.nextCh != nil {
			return m, readNextMCPStatus(msg.nextCh)
		}

	case mcpProfileSwitchedMsg:
		// Profile switch finished (success or failure — done closes on all
		// paths) — re-sync the server snapshot from the config the agent
		// mutated and allow MCP mutations again.
		m.mcpSwitching = false
		m.mcpServers = m.cfg.MCPServers

	case dreamStatusMsg:
		// Sentinel: clean up orchestrator reference without displaying.
		if msg.content == dreamDoneSentinel {
			m.dreamOrch = nil
			if msg.nextCh != nil {
				return m, readNextDreamStatus(msg.nextCh)
			}
			return m, nil
		}
		m.chatview.AddMessage(chatMessage{
			Role:    "assistant",
			Content: msg.content,
		})
		if msg.nextCh != nil {
			return m, readNextDreamStatus(msg.nextCh)
		}

	case shDoneMsg:
		m.chatview.AddMessage(chatMessage{
			Role:    "assistant",
			Content: msg.content,
		})

	case researchStatusMsg:
		m.chatview.AddMessage(chatMessage{
			Role:    "assistant",
			Content: msg.content,
		})
		if msg.nextCh != nil {
			return m, readNextResearchStatus(msg.nextCh)
		}

	case researchDoneMsg:
		m.isResearching = false
		m.cancelFunc = nil
		// Splice the completed research's artifact reminder into the
		// in-memory history so follow-up turns can read the report.
		if m.researchReminder != "" {
			m.history = append(m.history, llm.Message{
				Role:    "user",
				Content: m.researchReminder,
			})
			m.researchReminder = ""
		}

	case switchProviderMsg:
		m.pendingSwitchProvider = &pendingSwitchProvider{
			providerName: msg.providerName,
			providerInfo: msg.providerInfo,
		}
		m.applyPendingSwitch()
		return m, nil

	case mcpOverlayMsg:
		if m.state == stateManagingMCP {
			m.mcpView.SetMessage(msg.content)
			m.refreshMCPServerItems()
			if msg.nextCh != nil {
				return m, readNextMCPOverlayMsg(msg.nextCh)
			}
		}
	}

	return m, nil
}

func (m *Model) handleKeyMsg(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if m.termTakeover != nil && m.canShowTermTakeover() {
		return m.handleKeyTermTakeover(msg)
	}
	if msg.String() == "ctrl+c" {
		return m.handleCtrlC()
	}
	// Ctrl+O toggles thinking-only view anytime
	if msg.String() == "ctrl+o" {
		m.thinkingMode = !m.thinkingMode
		if !m.thinkingMode {
			// Return to chat; auto-scroll
			m.chatview.userScrolled = false
			m.chatview.refresh()
		}
		return m, nil
	}
	// Ctrl+E toggles expanded/folded view of multi-step tool process groups
	if msg.String() == "ctrl+e" && (m.state == stateIdle || turnRunning(m.state)) {
		m.chatview.ToggleToolsExpanded()
		return m, nil
	}
	switch m.state {
	case stateSelectingModel:
		return m.handleKeySelectingModel(msg)
	case stateSelectingSession:
		return m.handleKeySelectingSession(msg)
	case stateAwaitingConfirmation:
		return m.handleKeyConfirmation(msg)
	case stateAskUserQuestion:
		return m.handleKeyAskUser(msg)
	case stateManagingMCP:
		return m.handleKeyManagingMCP(msg)
	case stateIdle, stateStreaming, stateWaiting:
		// stateWaiting belongs here with the other two: a turn IS running, and its typing goes to
		// the same queue (see turnRunning). Leaving it out swallowed every key between Enter and
		// the first token.
		return m.handleKeyIdle(msg)
	}
	return m, nil
}

func (m *Model) handleCtrlC() (tea.Model, tea.Cmd) {
	if m.state == stateSelectingModel {
		m.exitModelSelect("")
		return m, nil
	}
	if m.state == stateSelectingSession {
		m.exitSessionSelect("")
		return m, nil
	}
	if m.state == stateManagingMCP {
		m.exitMCPOverlay()
		return m, nil
	}
	if m.isResearching && m.cancelFunc != nil {
		m.cancelFunc()
		m.isResearching = false
		m.cancelFunc = nil
		m.chatview.AddMessage(chatMessage{
			Role:    "assistant",
			Content: "⏹️ 深度研究已取消",
		})
		return m, nil
	}
	if m.isReviewing && m.cancelFunc != nil {
		m.cancelFunc()
		// Key: do NOT restore savedHistory, do NOT setState(idle), do NOT clear
		// reviewOrch here. The cancelled stream tails an
		// AgentEventError(ExitReasonInterrupted); the error branch does the
		// full cleanup (savedHistory restore, fork close, reviewOrch clear,
		// setState(idle)). Restoring savedHistory early would let the trailing
		// event's m.history = event.Messages write the cancelled fork's
		// messages (git diff, tool calls) into the main history.
		m.pendingQueue = nil
		m.chatview.RemovePendingItems()
		m.statusbar.SetPendingCount(0)
		// Immediate visual feedback: mark in-progress tool calls as interrupted.
		m.chatview.MarkPendingToolsInterrupted()
		if m.planView.CancelPending() {
			m.layout()
		}
		// Clear modals — the review fork's toolset includes Bash, which can
		// trigger a permission confirmation modal; the error branch does not
		// clear modals, so leaving them would leave the UI dirty until the
		// next ToolConfirmation.
		m.pendingConfirm = nil
		m.askUserView = nil
		// The review fork shares the parent's ProcessManager; its tasks keep running,
		// like any other turn's (停止只停这一轮). Ctrl+X is the explicit "all stop".
		// Keep reading the event channel: the trailing AgentEventError needs
		// to be picked up by nextEvent to trigger the error branch cleanup.
		if m.eventCh != nil {
			return m, m.nextEvent()
		}
		return m, nil
	}
	if m.state != stateIdle && m.cancelFunc != nil {
		m.cancelFunc()
		// Stop ends THIS TURN, not the work it started: a build or a sub-agent keeps
		// running and reports when it finishes (that is the whole point of the task
		// queue). The wake is held until the user speaks again, so "stop" is not
		// followed by the agent continuing on its own; Ctrl+X is "stop everything".
		m.wakePaused = true
		m.pendingQueue = nil
		m.chatview.RemovePendingItems()
		m.statusbar.SetPendingCount(0)
		// Immediate visual feedback: mark in-progress tool calls as interrupted.
		m.chatview.MarkPendingToolsInterrupted()
		if m.planView.CancelPending() {
			m.layout()
		}
		// Dismiss any modal waiting on the agent (confirmation prompt,
		// AskUserQuestion form) — the turn is being cancelled and the
		// agent is about to emit AgentEventError.
		m.pendingConfirm = nil
		m.askUserView = nil
		// Keep reading the event channel: after cancellation the agent
		// emits AgentEventError (or closes the channel), and we need that
		// to reach handleAgentEvent so the UI returns to stateIdle.
		// Returning nil here leaves the UI stuck in a modal (or in
		// stateStreaming) because no nextEvent cmd is queued to receive
		// the terminal event.
		if m.eventCh != nil {
			return m, m.nextEvent()
		}
		return m, nil
	}
	// A note that is still being written may be what the reader is waiting on: Ctrl+C stops it
	// before it means "quit", so a stuck side question does not leave the app with no way out
	// but killing the process. The turn check above stays first — a real turn outranks a note.
	if m.btwRunning {
		m.cancelBtw()
		return m, nil
	}
	return m, tea.Quit
}

func (m *Model) handleKeyConfirmation(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "y", "Y", "enter":
		m.agent.ConfirmTool(agent.ConfirmAllowOnce)
	case "a", "A":
		// Always(session) — the label the prompt has always shown. For Bash
		// policy asks this stops the asking for the rest of the session (deny
		// rules keep applying); for other tools it behaves as allow-once.
		m.agent.ConfirmTool(agent.ConfirmAllowSession)
	case "n", "N", "esc":
		m.agent.ConfirmTool(agent.ConfirmDeny)
	default:
		return m, nil
	}
	m.pendingConfirm = nil
	m.setState(stateStreaming)
	m.layout()
	return m, m.nextEvent()
}

func (m *Model) handleKeyAskUser(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if m.askUserView == nil {
		m.setState(stateStreaming)
		return m, nil
	}
	// Forward scroll keys to chatview so the user can read context
	// messages that may have been pushed up by the AskUser form.
	s := msg.String()
	if s == "pgup" || s == "pgdown" || s == "ctrl+u" || s == "ctrl+d" {
		m.chatview, _ = m.chatview.Update(msg)
		return m, nil
	}
	submit, cancelled := m.askUserView.HandleKey(s)
	if cancelled {
		m.agent.RespondToAskUser(nil, nil)
	} else if submit {
		m.agent.RespondToAskUser(m.askUserView.GetAnswers(), nil)
	} else {
		return m, nil
	}
	m.askUserView = nil
	m.setState(stateStreaming)
	m.layout()
	return m, m.nextEvent()
}

func (m *Model) handleKeyIdle(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	oldHeight := m.input.Height()
	switch msg.String() {
	case "ctrl+s":
		m.copyMode = !m.copyMode
		m.statusbar.SetCopyMode(m.copyMode)
		return m, nil
	case "ctrl+x":
		// 「全停」: Ctrl+C only stops the current turn now, so terminating every
		// background task needs its own gesture. It also holds automatic wakes
		// (m.wakePaused): a deliberate stop should not be followed by the agent
		// picking the work up again on its own.
		if m.agent != nil {
			running := m.agent.Config.ProcessManager.List()
			m.agent.KillBackgroundProcesses()
			m.wakePaused = true
			m.chatview.AddMessage(chatMessage{
				Role:    "assistant",
				Content: fmt.Sprintf("⏹️ 已停止 %d 个后台任务", len(running)),
			})
		}
		return m, nil
	case "ctrl+m":
		return m, m.enterMCPOverlay()
	case "ctrl+v":
		// The TUI's own paste: the terminal's Cmd+V can only deliver TEXT, so an image on the
		// clipboard is read here instead (see pasteClipboard) — and text goes through the same
		// handler, so this key is a working paste in terminals that never bound ctrl+v either.
		return m, m.pasteClipboard()
	case "esc":
		if m.copyMode {
			m.copyMode = false
			m.statusbar.SetCopyMode(false)
			return m, nil
		}
	case "pgup", "pgdown", "ctrl+u", "ctrl+d":
		var cmd tea.Cmd
		m.chatview, cmd = m.chatview.Update(msg)
		return m, cmd
	case "end":
		if m.chatview.userScrolled {
			m.chatview.ScrollToBottom()
			return m, nil
		}
	}
	var cmd tea.Cmd
	m.input, cmd = m.input.Update(msg)
	if m.input.Height() != oldHeight {
		m.layout()
	}
	return m, cmd
}

func (m *Model) layout() {
	const (
		dividerHeight = 1
		statusHeight  = 1
		minChatHeight = 3
	)

	// Set widths first — Height() depends on textarea width for wrapping
	m.statusbar.SetWidth(m.width)
	m.input.SetWidth(m.width)

	inputHeight := m.input.Height()

	switch m.state {
	case stateManagingMCP:
		// Overlay uses full screen — just set its size
		m.mcpView.SetSize(m.width, m.height)
		return
	case stateSelectingModel:
		// +1 for the picker's title line; cap matches providerVisibleRows.
		inputHeight = min(max(len(m.providerShown), 1)+1, max(m.height/2, 2))
	case stateSelectingSession:
		inputHeight = min(max(len(m.sessionList), 1)+1, max(m.height/2, 2))
	case stateAwaitingConfirmation:
		// Diff card renders in chatview; the bottom prompt bar is 1 line.
		inputHeight = 1
	case stateAskUserQuestion:
		if m.askUserView != nil {
			inputHeight = min(m.askUserView.Height(), max(m.height/2, 4))
		}
	default:
		if m.termTakeover != nil {
			inputHeight = min(m.termTakeoverHeight(), max(m.height/2, 4))
		} else {
			// Dynamically cap textarea height so divider + statusbar stay anchored
			// at the bottom. Content that doesn't fit scrolls internally inside textarea.
			maxInputHeight := max(m.height-dividerHeight-statusHeight-minChatHeight, 1)
			m.input.SetMaxHeight(maxInputHeight)
			inputHeight = m.input.Height()
		}
	}

	avail := m.height - inputHeight - dividerHeight - statusHeight
	planHeight := 0
	if m.planView.Active() && avail >= minChatHeight+planCardMinHeight {
		maxPlanH := min(avail-minChatHeight, max(m.height/3, 5))
		planHeight = m.planView.SetLayout(m.width, maxPlanH)
	} else {
		m.planView.SetLayout(m.width, 0)
	}

	chatHeight := max(avail-planHeight, minChatHeight)

	m.chatview.SetSize(m.width, chatHeight)
}

func (m *Model) setState(st state) {
	m.state = st
	m.statusbar.SetState(st)
	m.chatview.SetStreaming(st == stateStreaming)
	m.input.SetBusy(turnRunning(st))
	m.input.SetEnabled(st == stateIdle || turnRunning(st))
}

func (m *Model) renderConfirmPrompt() string {
	var title string
	denyLabel := "拒绝"
	switch {
	case m.pendingConfirm != nil && m.pendingConfirm.toolName == tools.ToolNameBash:
		title = "执行此命令？"
	case m.pendingConfirm != nil && m.pendingConfirm.toolName == tools.ToolNameMCPSearchTools:
		title = "加载 MCP 工具？"
	case m.pendingConfirm != nil && (m.pendingConfirm.toolName == tools.ToolNameRead ||
		m.pendingConfirm.toolName == tools.ToolNameWrite ||
		m.pendingConfirm.toolName == tools.ToolNameEdit):
		title = "允许文件访问？"
	default:
		title = "应用此编辑？"
	}
	return " " +
		confirmLabelStyle.Render(title) + "  " +
		confirmKeyAllowStyle.Render("y") + " " + subtextStyle.Render("允许一次") + "  " +
		confirmKeyAlwaysStyle.Render("a") + " " + subtextStyle.Render("本会话允许") + "  " +
		confirmKeyDenyStyle.Render("n") + " " + subtextStyle.Render(denyLabel)
}

func (m *Model) renderAskUserPrompt() string {
	if m.askUserView == nil {
		return ""
	}
	return m.askUserView.Render()
}

func (m *Model) View() tea.View {
	if m.width == 0 {
		return tea.NewView("Loading...")
	}

	if m.state == stateManagingMCP {
		// Overlay fills the whole screen — no input/statusbar below
		v := tea.NewView(m.mcpView.View())
		v.AltScreen = true
		return v
	}

	inputSection := m.input.View()
	switch m.state {
	case stateSelectingModel:
		inputSection = m.renderProviderSelection()
	case stateSelectingSession:
		inputSection = m.renderSessionSelection()
	case stateAwaitingConfirmation:
		inputSection = m.renderConfirmPrompt()
	case stateAskUserQuestion:
		inputSection = m.renderAskUserPrompt()
	default:
		if m.termTakeover != nil {
			inputSection = m.renderTermTakeover()
		}
	}
	inputSection = strings.TrimRight(inputSection, "\n")

	var content strings.Builder

	if m.thinkingMode {
		// Thinking-only view: replaces chat with full thinking output using exact chatHeight.
		thinkH := max(m.chatview.height, 3)
		if m.thinkingView.width != m.width || m.thinkingView.height != thinkH {
			m.thinkingView.SetSize(m.width, thinkH)
		}
		tvOut := m.thinkingView.ViewString()
		if tvOut == "" {
			header := thinkingViewHeaderStyle.Width(m.width).Render("✦ Thinking — 当前回合思考过程  (Ctrl+O 返回)")
			empty := "\n  " + dimStyle.Render("暂无思考内容")
			tvOut = padOrClipHeight(header+empty, thinkH)
		}
		content.WriteString(tvOut)
	} else {
		content.WriteString(m.chatview.View())
	}
	if planCard := m.planView.View(); planCard != "" {
		content.WriteByte('\n')
		content.WriteString(planCard)
	}
	content.WriteByte('\n')
	content.WriteString(m.renderInputDivider())
	content.WriteByte('\n')
	content.WriteString(inputSection)
	content.WriteByte('\n')
	content.WriteString(m.statusbar.View())

	v := tea.NewView(content.String())
	v.AltScreen = true
	if !m.copyMode {
		v.MouseMode = tea.MouseModeCellMotion
	}
	return v
}

func inputHistoryMax(c *config.Config) int {
	if c == nil {
		return 10
	}
	return c.TUI.InputHistoryLimit
}

func inputHistoryFilePath() string {
	if p, err := config.InputHistoryPath(); err == nil {
		return p
	}
	return ""
}

func Run(cfg ModelConfig) error {
	m := NewModel(cfg)
	p := tea.NewProgram(m)
	// The task queue's idle consumer: a finished background process, sub-agent or
	// remote task starts a turn here while the terminal sits unused. Cancelled when
	// the program exits, so nothing is left sending into a dead program.
	taskCtx, stopTasks := context.WithCancel(context.Background())
	go m.watchTaskQueue(taskCtx, p)
	unbindTerm := m.bindTUITerminalWatcher(p)
	_, err := p.Run()
	unbindTerm()
	stopTasks()
	// The sending side's discovery browser holds a UDP socket and a goroutine of its own, and both
	// outlive every sender (node/delegatorcache.go Close): the entry point that built the cache is the
	// one that stops it. Nil when this run never asked for a sender — a machine with no peers and
	// discovery off — which is why it is guarded rather than assumed.
	if m.delegators != nil {
		m.delegators.Close()
	}
	return err
}
