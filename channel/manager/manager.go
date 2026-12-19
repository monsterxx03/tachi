package manager

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/monsterxx03/tachi/agent"
	cmds "github.com/monsterxx03/tachi/agent/commands"
	"github.com/monsterxx03/tachi/agent/mcp"
	"github.com/monsterxx03/tachi/agent/skill"
	"github.com/monsterxx03/tachi/agent/tasks"
	"github.com/monsterxx03/tachi/agent/tools"
	"github.com/monsterxx03/tachi/config"
	"github.com/monsterxx03/tachi/cron"
	"github.com/monsterxx03/tachi/llm"
	"github.com/monsterxx03/tachi/node"
	"github.com/monsterxx03/tachi/pkg/channel"
	"github.com/monsterxx03/tachi/pkg/logger"
	"github.com/monsterxx03/tachi/pkg/syncx"
	"github.com/monsterxx03/tachi/session"
)

// Manager orchestrates Channel implementations and bridges them to agent instances.
//
// # Responsibilities
//
//   - Channel lifecycle: starts/stops multiple Channel goroutines via Start().
//   - Message processing: on each incoming message, looks up (or builds) a
//     per-thread cached AIAgent, loads or creates a per-thread session, runs
//     one agent turn with auto-confirm semantics, and returns the response.
//
// # Agent Lifecycle
//
// Each ThreadID maps to a long-lived *AIAgent stored in the agent pool
// (`m.agents`, see agent_pool.go). The cached
// agent is reused for every subsequent message on the same thread, so state
// that is meaningful to accumulate across turns — MCP discoveredSet, skill
// activations, lastInputTokens for token-warning reminders, etc. — survives
// without being reset on every message. Per-turn ephemeral tools (CronTool,
// SendFileTool) are attached to the individual run via a per-run tool view
// (agent.WithExtraTools), so they never enter the cached agent's registry and
// cannot leak into the next turn.
//
// The cached agent is rebuilt or evicted in these cases:
//   - /new on a thread → that thread's cached agent is dropped and its
//     per-thread provider override (from /model) is cleared, so the next
//     message starts cleanly with the global default provider.
//   - /model on a thread → stores a per-thread provider override and evicts
//     only that thread's cached agent. Other threads are unaffected.
//   - /compact runs a one-off summarization against a throwaway agent (under a
//     no-tools run view) so the cached agent's tool set isn't disturbed.
//
// All cached agents share a single *mcp.Manager + DeferredPool + DiscoveredSet
// (see initSharedMCP). MCP servers connect once at first use and are torn down
// in Manager.Close(); they are NOT reconnected per message.
//
// # Session Model
//
// Each ThreadID maps to a persistent session backed by session.Manager and
// stored on disk under ~/.tachi/session/. The mapping uses the Session.ThreadID
// field for reliable lookup.
//
// # Confirmation Strategy
//
// Channels are non-interactive by default (PermissionModeSkip):
//   - all EditFile edits auto-approved (no user prompt).
//   - AskUserQuestion tool is unregistered → LLM never uses it in channel mode.
//   - If a confirmation or AskUser event somehow fires, drainEvents handles
//     it gracefully (auto-confirm / auto-reject).
//
// Channels that implement the InteractiveChannel interface and return true
// from Interactive() keep AskUserQuestion registered, enabling interactive
// forms when the platform supports them.
//
// # Concurrency & Steer
//
// Cross-thread isolation comes from per-ThreadID cached agents (separate map
// entries) and per-thread sessions on disk. Same-thread serialization is
// enforced at two layers: the threadActivation gate prevents two handler
// goroutines from running concurrently on one thread (the second message is
// queued via steer instead), and cachedAgent.mu adds a defense-in-depth lock
// so paths that bypass threadActivation (e.g. cron triggers landing on the
// same thread as a regular message) cannot race on the same *AIAgent.
//
// When a message arrives for a thread that already has an active agent turn,
// it is injected via the steer mechanism: the message is queued and delivered
// to the agent at the next tool-call boundary, allowing the user to refine
// instructions mid-turn without waiting for the current turn to finish.
type Manager struct {
	cfg *config.Config
	// delegator is this machine's sending side for delegated work, kept in step with the peers
	// config. It carries its own lock (node.DelegatorCache), so the turn goroutines can ask it
	// without touching the manager's guard — the nesting rule this package follows is one lock
	// at a time.
	delegator *node.DelegatorCache
	// ownsDelegator is whether Close may close it. A manager built by the standalone channel entry
	// built this cache and is the only holder, so it closes it; a manager handed the HOST's cache
	// (NewWith) must not, because that cache is the process's one sending side and closing it is
	// terminal — the host's own turns would lose delegation for the rest of the run.
	ownsDelegator bool
	// skipDream is set when THIS PROCESS already runs the memory pass, in another runtime it owns
	// (the headless host's desktopApp, see main_headless.go). Two passes would not corrupt anything
	// — dream.AcquireLock serializes them per memory root — but the second one is a full grouping
	// pass over every session for a pass that is skipped anyway.
	skipDream bool

	// defaultResolvedProvider is the eagerly-resolved default provider, set
	// once in New and immutable after construction (per-thread /model
	// overrides live in session meta, never here), so reads need no lock.
	// New returns an error when resolution fails, so a constructed Manager
	// always has a non-nil defaultResolvedProvider — callers can dereference
	// it directly without nil checks.
	defaultResolvedProvider *llm.ResolvedProvider

	// Session store override (nil = use default ~/.tachi/session).
	sessionStore session.Store

	mu       sync.Mutex
	channels []channel.Channel

	// Cron scheduler (only active in channel mode when enabled).
	scheduler *cron.Scheduler

	// notifyGate judges a when_relevant cron result; nil = the agent's [SILENT]
	// marker decides alone. Built once in initCron (see notify_gate.go).
	notifyGate *notifyGate

	// System-level scheduler for background tasks (AutoDream, etc.).
	// Completely isolated from the user-facing cron scheduler.
	systemScheduler *cron.SystemScheduler

	// skillStore provides skill listing and activation for /skill command.
	skillStore *skill.Store

	// Running one-off commands (/commit, /review) per thread, so /stop and
	// /new can cancel them (they don't create a thread activation).
	oneoffMu      sync.Mutex
	oneoffCancels map[string]context.CancelFunc

	// Global concurrency cap for one-off LLM commands. A sudden burst of
	// /review N runs could otherwise saturate provider quotas (each round
	// is a full fork × up to 200 iterations). Full → commands reject with a
	// hint instead of silently queueing behind ca.mu.
	oneoffSem *syncx.Semaphore

	// Shared ProcessManager for background processes across all agent turns.
	// Per-turn AIAgent instances are ephemeral, but background processes must
	// survive across turns. The Manager owns and cleans up this shared PM.
	processManager *tools.ProcessManager

	// taskMu guards the per-thread task queues and the conversation → thread
	// mapping (taskwake.go). One shared ProcessManager serves every thread, so a
	// finished process's event has to be routed by CONVERSATION to the thread that
	// started it — not to whichever agent happened to bind the manager's sink.
	taskMu      sync.Mutex
	taskQueues  map[string]*tasks.Queue
	taskThreads map[string]string
	taskCtx     context.Context
	taskCancel  context.CancelFunc

	// --- Per-thread AIAgent cache (B-full) ---
	//
	// One long-lived *AIAgent per ThreadID, so the state worth keeping across a
	// thread's turns (skill activation, MCP discoveredSet, reminder cadence)
	// survives them while threads stay isolated. The pool owns its own locking
	// and the ONE lock order it takes — see agent_pool.go before touching it.
	agents *agentPool

	// --- Per-thread state (channel, session defaults, the live turn) ---
	//
	// One record per thread behind ONE lock — see thread_state.go for why three containers and
	// three lock styles were one too many for one subject. Written on the thread's first message
	// (the channel) and by /new (the defaults); the live turn is created and dropped per turn.
	threads *threadTable

	// --- Shared MCP backend ---
	//
	// All cached agents share a single *mcp.Manager. The manager owns the
	// DeferredPool, DiscoveredSet, and init-done channel — see agent/mcp/
	// for details. This avoids per-turn reconnection of MCP servers and
	// preserves "tools the LLM has discovered via MCPSearchTools" across
	// turns and across threads. Lazily initialized on first agent acquisition.
	sharedMCPOnce sync.Once
	sharedMCPMu   sync.RWMutex
	sharedMCPMgr  *mcp.Manager

	logger *logger.Logger

	// group tracks running channel goroutines. Done() returns a channel that
	// closes when all channel goroutines have exited.
	group *syncx.Group
}

// Done returns a channel that is closed when all registered channel goroutines
// have exited. Useful for runChannels to know when to stop waiting.
func (m *Manager) Done() <-chan struct{} {
	return m.group.Done()
}

// threadActivation holds the state for an active agent turn on a thread.
// When a new message arrives for a thread that already has a running agent,
// the message is queued in pending and injected via steer.
type threadActivation struct {
	mu          sync.Mutex
	steerRespCh chan agent.SteerInput // agent reads steer input from this
	resultCh    chan handlerResult    // agent sends final result here
	pending     []pendingSteerMsg     // queued steer messages
	ctx         context.Context       // agent context for cancellation
	cancel      context.CancelFunc    // cancels the agent turn
	cancelled   atomic.Bool           // true when this turn was cancelled externally
	isCompact   bool                  // true when this turn is a /compact operation

	// --- AskUser state ---
	//
	// When the agent invokes AskUserQuestion, drainEvents creates
	// askUserRespCh and blocks on it. The handler routes the user's
	// next reply into this channel instead of the steer queue.
	askUserRespCh   chan tools.AskUserResult // non-nil when waiting for AskUser answer
	askUserThreadID string                   // ThreadID for sending questions
	askUserReplyID  string                   // MessageID for sendToThread replyTo

	// --- Whisper ambient state (only active when groupChat=true) ---

	groupChat      bool               // whether this thread is in group chat mode (set once)
	ambientPending []ambientMsg       // buffered non-directed messages
	ambientHistory []ambientMsg       // in-memory history of previous ambient messages + LLM replies (never persisted to session)
	ambientTimer   *time.Timer        // batch window timer (nil when inactive)
	ambientCancel  context.CancelFunc // cancels the running ambient turn (nil when no ambient turn is active)
	lastAmbient    time.Time          // when the last ambient turn ended
	silenceCount   atomic.Int32       // consecutive [SILENT] replies (drives batch-window backoff)
}

// ambientMsg represents a single non-directed message buffered for whisper processing.
type ambientMsg struct {
	content   string
	sender    string
	timestamp time.Time
}

// pendingSteerMsg is a user message queued for steer injection while an agent
// turn is already running on the thread. It keeps the message text together
// with its attachments — previously only the text was queued and any image or
// file attached to a mid-turn message was silently dropped, so a screenshot
// sent right after a question reached the LLM as a bare "[图片]" placeholder
// with no pixel data and no vision-fallback description.
type pendingSteerMsg struct {
	content     string
	attachments []channel.Attachment
}

// handlerResult is the internal result type sent from the agent goroutine
// back to the blocking handler.
type handlerResult struct {
	text        string
	err         error
	attachments []channel.OutgoingAttachment
}

// Dependencies are the things the PROCESS may already own, handed in so a second runtime in the
// same binary does not build a second one of each — see NewWith.
type Dependencies struct {
	// Delegator is the process's sending side. Nil means the manager builds its own and closes it,
	// which is the standalone channel entry: there it is the only sender in the process.
	Delegator *node.DelegatorCache
	// SkipDream says this process already runs the memory pass (the headless host's own loop). Two
	// passes are serialized per memory root by dream.AcquireLock, so this is about not paying for a
	// second grouping pass, not about safety.
	SkipDream bool
	// Tailnet is the embedded Tailscale network the manager's own sending side may fall back to
	// when this process has one and built its own delegator (the standalone channel entry). A
	// borrowed Delegator already carries its owner's tailnet; this is unused on that path.
	Tailnet node.Tailnet
}

// New creates a Manager and eagerly resolves the default provider from cfg.
// Returns an error when the provider cannot be resolved — the manager is
// not constructed, so callers must not proceed (don't Start, don't handle
// messages). Channels are interactive — the iteration budget is always
// unlimited (0).
func New(cfg *config.Config) (*Manager, error) {
	return NewWith(cfg, Dependencies{})
}

// NewWith is New for a caller that runs another runtime beside this one in a single process.
//
// The merged headless host is that caller: it hosts the desktop runtime (the phone's conversations)
// AND the IM channels, and both need a sending side and a memory pass. Built twice, those would be
// two discovery browsers, two sighting ledgers, and a gossip route answering from whichever
// registered last — node.md's "one browser per process" would quietly stop being true. So the host
// passes its own in and this manager borrows it.
func NewWith(cfg *config.Config, deps Dependencies) (*Manager, error) {
	resolved, err := llm.DefaultProvider(cfg)
	if err != nil {
		return nil, err
	}
	delegator := deps.Delegator
	ownsDelegator := delegator == nil
	if ownsDelegator {
		// Where this manager's conversations live: what a peer's returned file is written under, and
		// the one answer the agent wiring resolves per session anyway. Asked once, here, because the
		// store a test injects (m.sessionStore) is set AFTER construction — tests never exercise a
		// returned file, so the process's own session directory is both correct and all there is.
		sessionsDir, _ := config.SessionDir()
		delegator = node.NewDelegatorCache(cfg.Node.Name, node.DiscoveryOf(cfg), logger.New("channel"), nil, sessionsDir,
			node.WithCacheTailnet(deps.Tailnet))
	}
	taskCtx, taskCancel := context.WithCancel(context.Background())
	m := &Manager{
		taskCtx:                 taskCtx,
		taskCancel:              taskCancel,
		taskQueues:              make(map[string]*tasks.Queue),
		taskThreads:             make(map[string]string),
		cfg:                     cfg,
		delegator:               delegator,
		ownsDelegator:           ownsDelegator,
		skipDream:               deps.SkipDream,
		defaultResolvedProvider: resolved,
		skillStore:              skill.NewStore(config.FindProjectRoot()),
		agents:                  newAgentPool(),
		processManager:          tools.NewProcessManager(),
		logger:                  logger.New("channel"),
		group:                   syncx.NewGroup(),
		threads:                 newThreadTable(),
		oneoffCancels:           make(map[string]context.CancelFunc),
		oneoffSem:               syncx.NewSemaphore(maxOneoffConcurrency),
	}
	// The shared process manager reports a finished background process here, and
	// this router finds the thread whose conversation it belongs to. Bound before
	// any agent is built: the first agent to bind would otherwise capture ITS
	// queue, and every other thread's processes would report into one conversation.
	m.processManager.BindSink(m.postTaskEvent)
	// A standalone channel process owns its sending side, so it also watches
	// delegated tasks. In the merged host the cache is the desktop's and its sink
	// routes a channel conversation here via PostTask.
	if ownsDelegator && m.delegator != nil {
		m.delegator.SetTaskSink(func(_ string, e tasks.Event) { m.postTaskEvent(e) })
	}
	return m, nil
}

// Add registers a Channel. Must be called before Start().
func (m *Manager) Add(ch channel.Channel) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.channels = append(m.channels, ch)
}

// AddEnabled instantiates every channel the config has switched on and adds it to the manager.
//
// This is the ONE place `channel:` in config.yaml becomes running channels, for both entry points
// that have them: the standalone channel entry and the headless host (which serves the phone and the
// IM channels from one process). A copy of this loop per entry would drift on exactly the things it
// decides — which registry answers, what an unknown name means, how many added is "enough".
//
// Returned: the names added, and the names the config enables that no factory answers for (the
// plugin's package was not compiled into this binary). A factory error is returned as an error,
// with the channel's name in it — the caller decides whether that is fatal.
func (m *Manager) AddEnabled(cfg *config.Config) (added, missing []string, err error) {
	if cfg == nil {
		return nil, nil, nil
	}
	active := cfg.Channel.ActiveChannels()
	// ActiveChannels returns a map, so the order (and with it the log lines and which channel gets
	// built first) would otherwise change from run to run.
	names := make([]string, 0, len(active))
	for name := range active {
		names = append(names, name)
	}
	sort.Strings(names)

	registered := channel.ListRegistered()
	for _, name := range names {
		factory, ok := registered[name]
		if !ok {
			missing = append(missing, name)
			continue
		}
		ch, err := factory(active[name])
		if err != nil {
			return added, missing, fmt.Errorf("channel %q: create: %w", name, err)
		}
		m.Add(ch)
		added = append(added, name)
	}
	return added, missing, nil
}

// Start resolves the provider and launches all registered channels in their
// own goroutines. Returns immediately; errors from channel goroutines are
// only logged.
//
// ctx governs the lifetime of all channels — cancelling it triggers graceful
// shutdown.
func (m *Manager) Start(ctx context.Context) error {
	// New already resolved the provider — reaching Start means it succeeded.

	// The sending side warms itself here, off the critical path (node.DelegatorCache.WarmUp): this
	// entry has no picker to read the directory, so what the round is for is the FIRST turn's
	// delegation reminder — a peer's identity only exists after a handshake, and nobody should have
	// to wait for one inside a turn.
	if m.cfg != nil && m.delegator != nil {
		m.delegator.WarmUp(ctx, m.cfg.Peers)
	}

	// Initialize cron scheduler if enabled.
	if m.cfg != nil && m.cfg.Cron.IsEnabled() {
		if err := m.initCron(ctx); err != nil {
			m.logger.Error(ctx, "channel: cron init failed", err)
			// Non-fatal: channels can still work without cron.
		}
	}

	m.mu.Lock()
	chans := make([]channel.Channel, len(m.channels))
	copy(chans, m.channels)
	m.mu.Unlock()

	cmdHandler := m.buildCommandHandler()
	baseHandler := m.buildHandler()

	for _, ch := range chans {
		// Wrap the shared handler with per-channel thread tracking so
		// buildAgent can later check whether the channel is interactive.
		handler := m.buildHandlerForChannel(ch, baseHandler)

		m.group.Go(func() {
			m.logger.Info(ctx, "channel: starting", "name", ch.Name())

			// Inject CommandHandler if this channel supports it.
			if cc, ok := ch.(channel.CommandChannel); ok {
				cc.SetCommandHandler(cmdHandler)
				m.logger.Info(ctx, "channel: received CommandHandler", "name", ch.Name())
			}
			// Inject ThreadDefaultsHandler if this channel supports it.
			if tc, ok := ch.(channel.ThreadDefaultsChannel); ok {
				tc.SetThreadDefaultsHandler(m.SetThreadDefaults)
				m.logger.Info(ctx, "channel: received ThreadDefaultsHandler", "name", ch.Name())
			}

			// Inject the title generator for channels that name their own
			// conversations (wave topics) — see TitleGeneratorChannel.
			if tg, ok := ch.(channel.TitleGeneratorChannel); ok {
				tg.SetTitleGenerator(m.titleGenerator())
				m.logger.Info(ctx, "channel: received TitleGenerator", "name", ch.Name())
			}

			// Inject provider names for slash command autocomplete.
			if ac, ok := ch.(channel.Autocompleter); ok {
				var names []string
				if m.cfg != nil {
					for _, p := range m.cfg.Providers {
						if p.Name != "" {
							names = append(names, p.Name)
						}
					}
				}
				ac.SetProviderNames(names)
				ac.SetThinkingLevels(cmds.ThinkingLevels)
				if len(names) > 0 {
					m.logger.Info(ctx, "channel: received provider names", "name", ch.Name(), "count", len(names))
				}
			}

			// Lifecycle: OnStart → Run.
			// OnStart gives the channel a chance to initialise before
			// entering its message loop. If it fails, the channel is
			// skipped entirely.
			if err := ch.OnStart(ctx); err != nil {
				m.logger.Error(ctx, "channel: OnStart error", err, "name", ch.Name())
				return
			}

			if err := ch.Run(ctx, handler); err != nil {
				m.logger.Error(ctx, "channel: exited with error", err, "name", ch.Name())
			} else {
				m.logger.Info(ctx, "channel: exited cleanly", "name", ch.Name())
			}
		})
	}

	// Wait for all channel goroutines to exit and signal Done().
	go m.group.Wait()

	// Start cron scheduler after channels are initialized.
	if m.scheduler != nil {
		if err := m.scheduler.Start(ctx); err != nil {
			m.logger.Error(ctx, "channel: cron scheduler start failed", err)
		}
	}

	// Start system-level scheduler (AutoDream, etc.) — fully isolated from user cron.
	// A host that runs another runtime beside this one owns the memory pass itself (SkipDream, see
	// NewWith): two schedulers would each build a grouping plan over every session, and only one of
	// the two would find the per-root lock free.
	if m.cfg != nil && m.cfg.Dream.Enabled && !m.skipDream {
		m.systemScheduler = cron.NewSystemScheduler(cron.SystemSchedulerConfig{
			Logger: m.logger,
		})
		if err := m.systemScheduler.Register(
			"auto-dream",
			m.cfg.Dream.Schedule,
			m.cfg.Dream.SubagentTimeout,
			m.executeDream,
		); err != nil {
			m.logger.Error(ctx, "channel: auto-dream registration failed", err)
		} else {
			m.systemScheduler.Start(ctx)
		}
	}

	return nil
}

// --- Provider resolution ---

// getProviderForThread returns the provider for the given thread by reading
// the session's ProviderName override (set by /model) from session meta.
// Falls back to the global provider when the session has no override or
// the override cannot be resolved.
//
// The session's per-session thinking override (set by /thinking) is applied
// on top of whichever provider wins, so future agent builds for this thread
// inherit it. The returned resolved config is a fresh copy — the global
// defaultResolvedProvider is never mutated.
func (m *Manager) getProviderForThread(threadID string) *llm.ResolvedProvider {
	var sess *session.Session
	if threadID != "" && m.cfg != nil {
		sm := m.newSessionManager()
		s, err := sm.FindByThreadID(threadID)
		if err == nil {
			sess = s
		}
	}

	resolved := m.defaultResolvedProvider

	// Session-level /model override wins over the global provider.
	if sess != nil && sess.ProviderName != "" {
		if rp, err := llm.BuildProvider(m.cfg, sess.ProviderName); err == nil {
			resolved = rp
		} else {
			m.logger.Warn(context.Background(), "channel: thread has ProviderName but could not resolve; falling back to global",
				"thread", threadID, "provider_name", sess.ProviderName, "error", err)
		}
	}

	// Per-session thinking override wins over the provider config default.
	// Copy before mutating: the global defaultResolvedProvider is shared state.
	if sess != nil && sess.ThinkingLevel != "" {
		cp := *resolved
		cp.Thinking, cp.ThinkingEffort = cmds.EffectiveThinking(sess.ThinkingLevel, cp)
		resolved = &cp
	}

	return resolved
}

// providerNameForThread returns the provider config name active for the
// given thread, preferring a session-level /model override over the global
// default.
func (m *Manager) providerNameForThread(threadID string) string {
	if threadID != "" && m.cfg != nil {
		sm := m.newSessionManager()
		sess, err := sm.FindByThreadID(threadID)
		if err == nil && sess != nil && sess.ProviderName != "" {
			return sess.ProviderName
		}
	}
	return m.defaultResolvedProvider.Name
}

// newSessionManager creates a session manager backed by m.sessionStore
// (if set) or the default ~/.tachi/session directory.
func (m *Manager) newSessionManager() *session.Manager {
	var sm *session.Manager
	if m.sessionStore != nil {
		sm = session.NewManagerWithStore(m.sessionStore, m.logger)
	} else {
		var err error
		sm, err = session.NewManager(m.logger)
		if err != nil {
			m.logger.Error(context.Background(), "channel: session manager fallback failed", err)
			return sm
		}
	}
	if m.cfg != nil {
		sm.SetMaxKeep(m.cfg.SessionCleanupMaxCount)
	}
	return sm
}

// --- Thread defaults ---

// SetThreadDefaults sets the default workdir / provider for a thread,
// applied when a new session is created for it. Empty workDir or
// providerName leave that dimension unchanged. Implemented for
// channel.ThreadDefaultsChannel; callers typically pass metadata parsed
// from user-editable platform state (e.g. a group announcement).
func (m *Manager) SetThreadDefaults(threadID, workDir, providerName string) {
	if threadID == "" {
		return
	}
	m.threads.setDefaults(threadID, threadDefaults{workDir: workDir, providerName: providerName})
	m.logger.Info(context.Background(), "channel: thread defaults set", "thread", threadID, "workdir", workDir, "provider", providerName)
}

// threadDefaultsFor returns the per-thread defaults, if any.
func (m *Manager) threadDefaultsFor(threadID string) (threadDefaults, bool) {
	return m.threads.defaults(threadID)
}

// resolveThreadDefaults returns the (providerName, workDir) pair to use
// when creating a FRESH session for the thread. Falls back to the given
// default provider name when the thread has no defaults or the configured
// provider name cannot be resolved.
func (m *Manager) resolveThreadDefaults(threadID, fallbackProvider string) (string, string) {
	td, ok := m.threadDefaultsFor(threadID)
	if !ok {
		return fallbackProvider, ""
	}
	providerName := td.providerName
	if providerName != "" && m.cfg != nil {
		if _, err := llm.BuildProvider(m.cfg, providerName); err != nil {
			// Unresolvable provider name → fall back to the default.
			providerName = ""
		}
	}
	if providerName == "" {
		providerName = fallbackProvider
	}
	return providerName, td.workDir
}

// --- Session helpers ---

// loadThreadSession looks up a session by ThreadID (via session.ThreadID field).
// If found, returns the session manager loaded with that session and the
// converted LLM message history. If not found, creates a new session manager
// with a fresh session and returns nil history.
func (m *Manager) loadThreadSession(threadID string, resolved *llm.ResolvedProvider) (*session.Manager, []llm.Message, error) {
	var sm *session.Manager
	if m.sessionStore != nil {
		sm = session.NewManagerWithStore(m.sessionStore, m.logger)
	} else {
		var err error
		sm, err = session.NewManager(m.logger)
		if err != nil {
			return nil, nil, fmt.Errorf("session manager: %w", err)
		}
	}

	// Try to find an existing session for this ThreadID.
	sess, err := sm.FindByThreadID(threadID)
	if err != nil {
		// Non-fatal — we'll start a fresh session.
		m.logger.Warn(context.Background(), "channel: find session", "thread", threadID, "error", err)
		return sm, nil, nil
	}

	if sess == nil {
		// No existing session → create a new one now. The agent will
		// record the first message. Apply per-thread defaults (set by
		// channels, e.g. parsed from a group announcement) so a fresh
		// session starts in the configured directory with the configured
		// provider instead of the process CWD + global default.
		providerName, wd := m.resolveThreadDefaults(threadID, resolved.Name)
		if _, err := sm.New(providerName, wd); err != nil {
			return sm, nil, fmt.Errorf("create session: %w", err)
		}
		sm.SetThreadID(threadID)
		return sm, nil, nil
	}

	// Existing session — convert its messages to LLM format for history.
	sessionMsgs, err := sm.LoadMessages()
	if err != nil {
		return sm, nil, fmt.Errorf("load messages: %w", err)
	}

	if len(sessionMsgs) == 0 {
		return sm, nil, nil
	}

	llmMsgs, err := agent.ConvertSessionToLLMMessages(sessionMsgs, resolved.Type, sm)
	if err != nil {
		return sm, nil, fmt.Errorf("convert messages: %w", err)
	}

	m.logger.Info(context.Background(), "channel: session loaded", "session", sess.ID, "thread", threadID, "session_msgs", len(sessionMsgs), "llm_msgs", len(llmMsgs))

	return sm, llmMsgs, nil
}

// sendToThread delivers an intermediate progress message to the channel for
// the given ThreadID. Used for intermediate progress messages like auto-compact
// notifications. This is best-effort — failures are logged but not propagated.
func (m *Manager) sendToThread(ctx context.Context, threadID, text, replyTo string) {
	m.mu.Lock()
	chans := make([]channel.Channel, len(m.channels))
	copy(chans, m.channels)
	m.mu.Unlock()

	for _, ch := range chans {
		sender, ok := ch.(channel.MessageSender)
		if !ok {
			continue
		}
		if err := sender.Send(ctx, channel.OutgoingMessage{
			ThreadID: threadID,
			Content:  text,
			ReplyTo:  replyTo,
		}); err != nil {
			m.logger.Error(ctx, "channel: sendToThread failed", err, "name", ch.Name())
			return
		}
		m.logger.Info(ctx, "channel: progress sent", "name", ch.Name(), "thread", threadID)
		return
	}
	m.logger.Warn(ctx, "channel: sendToThread — no channel accepted thread", "thread", threadID)
}

// persistThreadWorkDir persists the thread's working directory to its session
// metadata so it survives restarts. Errors are logged but not returned since
// the in-memory cache has already been updated — persistence is best-effort.
func (m *Manager) persistThreadWorkDir(threadID, workDir string) {
	sm := m.newSessionManager()
	if sm == nil {
		return
	}
	sess, err := sm.FindByThreadID(threadID)
	if err != nil || sess == nil {
		return
	}
	sm.SetCurrent(sess)
	sess.WorkingDir = workDir
	sess.UpdatedAt = time.Now()
	if err := sm.UpdateMeta(sess); err != nil {
		m.logger.Error(context.Background(), "channel: persist workDir", err, "thread", threadID)
	}
}

// presentQuestionsToChannel delivers structured AskUser questions to the
// channel that owns the given thread. Interactive channels receive the
// questions via PresentQuestions; non-interactive channels should never
// reach this path (AskUser is unregistered for them).
func (m *Manager) presentQuestionsToChannel(threadID, replyID string, questions []channel.Question) {
	ch, ok := m.threads.channelFor(threadID)
	if !ok {
		m.logger.Warn(context.Background(), "channel: presentQuestionsToChannel — no channel for thread", "thread", threadID)
		return
	}

	ic, ok := ch.(channel.InteractiveChannel)
	if !ok {
		m.logger.Warn(context.Background(), "channel: presentQuestionsToChannel — channel is not interactive, questions dropped", "name", ch.Name())
		return
	}

	if err := ic.PresentQuestions(context.Background(), threadID, replyID, questions); err != nil {
		m.logger.Error(context.Background(), "channel: PresentQuestions failed", err, "name", ch.Name())
	}
}

// acknowledgeAskUserSettled notifies the channel that owns the given thread
// that an AskUserQuestion prompt has been answered (via UI or fallback text)
// or cancelled, so it can retire the pending UI state (disable buttons, drop
// the registry entry) and prevent stale clicks from starting an unintended
// second turn. Interactive channels that don't implement AskUserAcknowledger
// simply skip this.
func (m *Manager) acknowledgeAskUserSettled(threadID string) {
	ch, ok := m.threads.channelFor(threadID)
	if !ok {
		return
	}
	if ack, ok := ch.(channel.AskUserAcknowledger); ok {
		ack.AcknowledgeAskUser(threadID)
	}
}

// Close releases all resources held by the Manager, including killing all
// tracked background processes, evicting cached agents, and tearing down
// the shared MCP manager. Safe to call multiple times.
func (m *Manager) Close() {
	// Wake watchers die with the manager; the queues themselves are in-memory.
	if m.taskCancel != nil {
		m.taskCancel()
	}
	// Stop system scheduler first (may have in-flight jobs).
	if m.systemScheduler != nil {
		m.systemScheduler.Stop()
	}
	// The discovery browser holds UDP sockets and a goroutine of its own; it is stopped with the
	// manager rather than left to the process teardown (node/delegatorcache.go Close) — but only
	// when this manager built it. A borrowed cache belongs to the host, and closing one is terminal.
	if m.delegator != nil && m.ownsDelegator {
		m.delegator.Close()
	}

	m.evictAllAgents()

	m.sharedMCPMu.Lock()
	mgr := m.sharedMCPMgr
	m.sharedMCPMgr = nil
	m.sharedMCPMu.Unlock()
	if mgr != nil {
		mgr.Close()
	}

	if m.processManager != nil {
		m.processManager.KillAll()
	}
}

// --- Channel-tracking helpers ---

// buildHandlerForChannel wraps the shared base handler with per-channel
// thread tracking. When an incoming message arrives, the handler records
// the channel→threadID mapping so buildAgent can later determine whether
// the channel supports interactive tools.
//
// Channels implementing channel.MCPTokenUserChannel also get their per-user
// MCP token key tagged onto the turn context here, so MCP HTTP calls made
// during the turn present the participant's own token (falling back to the
// server-level token when the participant has none).
func (m *Manager) buildHandlerForChannel(ch channel.Channel, base channel.MessageHandler) channel.MessageHandler {
	if base == nil {
		base = m.buildHandler()
	}
	return func(ctx context.Context, msg channel.IncomingMessage) channel.HandlerResult {
		m.setThreadChannel(msg.ThreadID, ch)
		if mcpChan, ok := ch.(channel.MCPTokenUserChannel); ok {
			if key, ok2 := mcpChan.MCPTokenKey(msg); ok2 && key != "" {
				ctx = mcp.WithMCPTokenUser(ctx, key)
			}
		}
		return base(ctx, msg)
	}
}

// setThreadChannel records the channel that owns a given thread.
func (m *Manager) setThreadChannel(threadID string, ch channel.Channel) {
	m.threads.setChannel(threadID, ch)
}

// isThreadChannelInteractive checks whether the channel for the given
// thread implements InteractiveChannel and reports itself as interactive.
func (m *Manager) isThreadChannelInteractive(threadID string) bool {
	ch := m.channelForThread(threadID)
	if ch == nil {
		return false
	}
	ic, ok := ch.(channel.InteractiveChannel)
	return ok && ic.Interactive()
}

// channelForThread returns the channel that owns the given thread, or nil
// when the mapping is unknown (e.g. a thread that never received a message).
func (m *Manager) channelForThread(threadID string) channel.Channel {
	ch, _ := m.threads.channelFor(threadID)
	return ch
}
