package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/monsterxx03/tachi/agent/hooks"
	"github.com/monsterxx03/tachi/agent/systemreminder"
	"github.com/monsterxx03/tachi/agent/tools"
	"github.com/monsterxx03/tachi/config"
	"github.com/monsterxx03/tachi/llm"
	"github.com/monsterxx03/tachi/pkg/container"
	"github.com/monsterxx03/tachi/pkg/logger"
	"github.com/monsterxx03/tachi/pkg/strutil"
	"github.com/monsterxx03/tachi/session"
)

type RunResult struct {
	Response       string
	IterationsUsed int
	Duration       time.Duration // total wall-clock duration of the turn (excludes subagent internal iterations)
	ExitReason     string
	Error          error
	Usage          *llm.Usage // optional: token usage from the final turn
	// TurnCost / TurnCredit 是本回合（主循环各次 API 调用）的累计花费与
	// credit，口径同 usage 账本；0 = 该项未产生（模型未计价 / 未配置
	// credit_rate），前端据此决定是否在回合 footer 里展示。
	TurnCost   float64
	TurnCredit float64
	TraceID    string // trace ID for this turn, for log correlation
}

// FormatTurnSummary returns a concise human-readable turn summary string
// suitable for appending to the assistant's response. It includes the number
// of iterations (API calls), wall-clock duration, this turn's spend (cost in
// CNY and credit — shown only when billed), and optionally the trace ID.
// Cost keeps trimTrailingZeros' extra precision (a single turn can cost far
// less than ¥0.01); credit is normalized to a fixed 2 decimals so every
// frontend shows the same amount (see creditDisplayDecimals).
// Returns empty string when all values are zero/empty.
func FormatTurnSummary(result *RunResult) string {
	if result == nil {
		return ""
	}
	var parts []string
	if result.IterationsUsed > 0 {
		parts = append(parts, fmt.Sprintf("%d 次迭代", result.IterationsUsed))
	}
	if result.Duration > 0 {
		parts = append(parts, formatTurnDuration(result.Duration))
	}
	if result.TurnCost > 0 {
		parts = append(parts, "¥"+trimTrailingZeros(result.TurnCost))
	}
	if result.TurnCredit > 0 {
		parts = append(parts, formatCredit(result.TurnCredit)+" credit")
	}
	if result.TraceID != "" {
		parts = append(parts, fmt.Sprintf("trace: %s", result.TraceID))
	}
	if len(parts) == 0 {
		return ""
	}
	return fmt.Sprintf("\n\n*(回合: %s)*", strings.Join(parts, ", "))
}

// trimTrailingZeros renders a billing float with up to 4 decimals and no
// trailing zeros ("0.0123", "1.5") — turn costs are typically small, so a
// fixed %.2f would round them away, while %g can yield exponent notation.
// Falls back to the shortest exact form for values below the 4-decimal floor.
func trimTrailingZeros(v float64) string {
	s := strings.TrimRight(strconv.FormatFloat(v, 'f', 4, 64), "0")
	s = strings.TrimSuffix(s, ".")
	if s == "" || s == "0" {
		return strconv.FormatFloat(v, 'f', -1, 64)
	}
	return s
}

// creditDisplayDecimals is the fixed precision for every user-facing credit
// display (turn footers here, the desktop status bar / message footer, the web
// console usage views). Credit is an accounting unit, so a fixed precision
// both keeps the same amount readable identically across frontends and hides
// the float noise of summing per-call snapshots. Cost is deliberately NOT
// normalized this way — see trimTrailingZeros.
const creditDisplayDecimals = 2

// formatCredit renders a credit amount with a fixed 2 decimals ("4.20").
func formatCredit(v float64) string {
	return strconv.FormatFloat(v, 'f', creditDisplayDecimals, 64)
}

// formatTurnDuration formats a time.Duration as a concise human-readable string
// without parentheses (unlike the display-oriented variant in tui/chatview.go).
func formatTurnDuration(d time.Duration) string {
	if d < time.Millisecond {
		return "<1ms"
	}
	if d < time.Second {
		return fmt.Sprintf("%.0fms", float64(d.Microseconds())/1000)
	}
	if d < time.Minute {
		return fmt.Sprintf("%.1fs", d.Seconds())
	}
	minutes := int(d.Minutes())
	seconds := d.Seconds() - float64(minutes*60)
	return fmt.Sprintf("%dm%.0fs", minutes, seconds)
}

const (
	AgentEventTextDelta        = "text_delta"
	AgentEventThinkingDelta    = "thinking_delta"
	AgentEventToolCallStart    = "tool_call_start"
	AgentEventToolCallArgs     = "tool_call_args"
	AgentEventToolConfirmation = "tool_confirmation"
	AgentEventToolResult       = "tool_result"
	AgentEventTurnComplete     = "turn_complete"
	AgentEventError            = "error"
	AgentEventAskUser          = "ask_user_question"
	AgentEventSessionTitle     = "session_title"
	AgentEventSubagentStart    = "subagent_start"
	AgentEventSubagentDone     = "subagent_done"
	AgentEventSteerCheck       = "steer_check"        // agent requests TUI to check for pending input
	AgentEventUsage            = "usage"              // incremental usage update after each API call
	AgentEventAutoCompactStart = "auto_compact_start" // agent is about to begin auto-compaction
	AgentEventAutoCompactDone  = "auto_compact_done"  // agent completed auto-compaction
	AgentEventSubagentToolCall = "subagent_tool_call" // real-time subagent internal tool call
	AgentEventPlanUpdated      = "plan_updated"       // external agent updated the session plan
)

type AgentEvent struct {
	Type             string
	TextDelta        string
	ThinkingDelta    string
	ToolName         string
	ToolID           string
	ToolArgs         string
	ToolResult       string
	ToolIsError      bool
	ToolDiff         string
	ToolDuration     time.Duration    // Wall-clock duration of tool execution
	Questions        []tools.Question // For AskUserQuestion tool
	Result           *RunResult
	Messages         []llm.Message
	Usage            *llm.Usage
	Title            string // For AgentEventSessionTitle
	CompactSummary   string // For AgentEventAutoCompactDone: LLM-generated summary
	OldMsgCount      int    // For AgentEventAutoCompactDone: message count before compact
	IterCount        int    // For AgentEventSubagentDone: sub-agent iteration count
	SubagentToolName string // For AgentEventSubagentToolCall: internal tool name
	SubagentToolDone bool   // For AgentEventSubagentToolCall: true if tool completed
	// ToolAutoExpand is a display hint for frontends: the tool call was
	// requested DIRECTLY by the user (a frontend slash command such as the
	// desktop's /sh) rather than decided by the model, so its output is what the
	// user asked for and should be shown rather than folded away. Only set by
	// such callers; everything else leaves it false and gets the usual collapsed
	// card.
	ToolAutoExpand bool
	// CheckpointTurn is the checkpoint this turn was recorded as (see
	// agent_checkpoint.go); 0 when the turn has none (checkpoints off, a one-off
	// run, or the record failed). A frontend needs it to name the turn its own
	// user bubble started — the bubble is assembled live on that side, so it never
	// sees the record index a reload would give it, and "回退到这里" would have no
	// turn to point at without this.
	//
	// It rides EVERY terminal event, not just AgentEventTurnComplete: a stopped or
	// failed turn ends through AgentEventError, has a checkpoint all the same (Begin
	// runs at the turn start, so its boundary is recorded before anything can go
	// wrong), and is exactly the turn a reader most wants to go back to.
	CheckpointTurn int
}

// Exit reasons for RunResult.ExitReason — the terminal-outcome protocol
// shared with frontends (TUI, ACP, CLI exit codes). Compare against these
// constants rather than literals.
const (
	ExitReasonStop            = "stop"
	ExitReasonError           = "error"
	ExitReasonInterrupted     = "interrupted"
	ExitReasonCancelled       = "cancelled"
	ExitReasonBudgetExhausted = "budget_exhausted"
	ExitReasonLengthExhausted = "length_exhausted"
)

// Finish reasons reported by providers on stream completion, as normalized
// per provider (OpenAI / Anthropic variants listed together).
const (
	finishReasonToolCalls = "tool_calls" // OpenAI
	finishReasonToolUse   = "tool_use"   // Anthropic
	finishReasonMaxTokens = "max_tokens" // Anthropic
	finishReasonLength    = "length"     // OpenAI
)

var (
	errCancelled                  = fmt.Errorf("edit cancelled by user")
	errParallelConfirmUnsupported = fmt.Errorf("tool requiring confirmation cannot run in parallel group")
	errParallelAskUserUnsupported = fmt.Errorf("tool requiring user input cannot run in parallel group")
)

// usageToSession converts an llm.Usage to a session.Usage for persistence.
func usageToSession(u *llm.Usage) *session.Usage {
	if u == nil {
		return nil
	}
	return &session.Usage{
		InputTokens:              u.InputTokens,
		OutputTokens:             u.OutputTokens,
		CacheCreationInputTokens: u.CacheCreationInputTokens,
		CacheReadInputTokens:     u.CacheReadInputTokens,
	}
}

// recordAssistantTurn persists an assistant response (text, usage, thinking
// blocks) to the session store. Safe to call with zero values.
func (a *AIAgent) recordAssistantTurn(rs *RunState, text string, usage *llm.Usage, thinkBlocks []llm.ThinkingBlock) {
	// Accumulate the run's billing — called exactly once per completed API
	// call, so rs.TurnCost/TurnCredit converge to the turn's total using the
	// same per-call rules as the usage ledger (see turnBilling).
	if usage != nil {
		if cost, credit := a.turnBilling(usage); cost > 0 || credit > 0 {
			rs.TurnCost += cost
			rs.TurnCredit += credit
		}
		// Anchor the reported context size on what this call actually billed, together with the
		// estimate that was made for it (see convState): the estimate's own bias is already known
		// by then, and the next turns only need its DELTA. a.conv.tokens() is still this call's
		// estimate — the next one is taken at the top of the next iteration.
		//
		// One-off runs are skipped for the same reason the estimate write below is: they share
		// this agent's convState but never touch its estimate (EstimateAndUpdateTokens returns
		// early, see shouldAutoCompact's note), so anchoring on a side-channel prompt would pair
		// it with the MAIN conversation's estimate and collapse the ring to the side-channel's
		// number until the main conversation's next call.
		if p := a.Provider(); p != nil && !rs.SkipSessionWrites {
			a.conv.setPromptAnchor(llm.PromptTokens(usage, p.Name()), a.conv.tokens())
		}
	}
	for _, tb := range thinkBlocks {
		a.recordSession(rs, &session.Message{
			Type:      session.MessageTypeThinking,
			Content:   tb.Thinking,
			Signature: tb.Signature,
			Iteration: rs.APICalls, // the API call that produced this thinking
			Seq:       rs.Seq,      // session-wide request number (same as api_requests record)
		})
	}
	if text != "" || usage != nil {
		su := usageToSession(usage)
		if su != nil {
			// One-off runs never update the conversation estimate —
			// leave 0 rather than attributing the main conversation's
			// estimate to a sidecar transcript.
			if !rs.SkipSessionWrites {
				su.EstimatedInputTokens = a.conv.tokens()
			}
		}
		a.recordSession(rs, &session.Message{
			Type:      session.MessageTypeAssistant,
			Content:   text,
			Usage:     su,
			Iteration: rs.APICalls, // the API call that produced this text
			Seq:       rs.Seq,      // session-wide request number (same as api_requests record)
		})
	}
}

// turnBilling computes one API call's cost (CNY) and credit with the SAME
// rules as the usage ledger (RecordingProvider.record): per-call price
// snapshot (time-of-use bands pinned to now), cache-miss input normalization
// per provider family, and credit via the model spec's credit_rate over the
// normalized total token count. Keeping both frontends (statusbar / turn
// footer) and the ledger on one arithmetic path is what makes the numbers
// cross-checkable against /usage.
//
// Returns 0, 0 when there is nothing to bill: bare agents without a provider
// or config (unit tests), unpriced models, or models without credit_rate.
func (a *AIAgent) turnBilling(u *llm.Usage) (cost, credit float64) {
	if u == nil {
		return 0, 0
	}
	p := a.Provider()
	if p == nil {
		return 0, 0
	}
	cfg := a.Config.FullConfig
	providerName := p.ProviderName()
	if rp := llm.ResolveModelPriceAt(cfg, providerName, p.Model(), time.Now()); rp.HasPrice() {
		cost = llm.CostForUsage(u, &rp.Price, p.Name())
	}
	if cfg != nil {
		if rate := llm.ResolveCreditRate(cfg, providerName, p.Model()); rate > 0 {
			input := llm.NormalizeCacheMissInput(u.InputTokens, u.CacheReadInputTokens, p.Name())
			total := input + u.OutputTokens + u.CacheReadInputTokens + u.CacheCreationInputTokens
			credit = llm.ComputeCredit(total, rate)
		}
	}
	return cost, credit
}

func (a *AIAgent) RunConversation(ctx context.Context, userMessage string, systemPrompt string, opts llm.ChatOptions) *RunResult {
	ch := a.RunConversationStream(ctx, nil, userMessage, systemPrompt, opts)
	var result *RunResult
	for event := range ch {
		switch event.Type {
		case AgentEventTurnComplete:
			result = event.Result
		case AgentEventError:
			result = event.Result
		case AgentEventToolConfirmation:
			a.ConfirmTool(ConfirmAllowOnce)
		}
	}
	if result == nil {
		result = &RunResult{ExitReason: ExitReasonError, Error: fmt.Errorf("no result received")}
	}
	return result
}

// RunOneOffStream runs a single-turn streaming conversation with a clean
// history (no inherited messages) using the given provider. No session
// recording is performed — this is for one-off tasks like /commit or /init.
// If provider is nil, falls back to a.Provider().
//
// meta controls the one-off transcript sidecar (empty Kind = no recording):
// the run's full execution is written to a sidecar JSONL file, keeping it
// out of the main session history while leaving a trail for troubleshooting.
// See docs/2026-07-24-oneoff-transcript-design.md.
// ropts optionally restrict the tool set for this run (e.g. WithToolSet for
// /commit). The registry itself is untouched; see agent/toolview.go.
func (a *AIAgent) RunOneOffStream(
	ctx context.Context,
	provider llm.Provider,
	systemPrompt string,
	userMessage string,
	opts llm.ChatOptions,
	ropts ...RunOption,
) <-chan AgentEvent {
	ch := make(chan AgentEvent, 64)

	// Same refusal as RunConversationStream, and for the same reason: a one-off run writes
	// to the session too (sidecar recorder, history), so it must not be the door left open.
	if err := a.managedSessionRefusal(ctx); err != nil {
		a.refuseManagedSession(ctx, ch, err)
		return ch
	}

	go func() {
		defer close(ch)

		params := applyRunOptions(ropts)

		// The run's tool view goes on the context HERE rather than only in runLoop, because the
		// reminders below are generated before the loop starts — and a reminder must know what
		// this run may actually call (a restricted run is not told about deferred MCP tools it
		// cannot use; see DeferredToolGate). runLoop applies the same view again, which is a
		// no-op: one value, set twice from the same params.
		ctx = withToolView(ctx, buildToolView(params))

		// The same context, marked once, is how every reminder generated during this run knows it
		// is not part of the conversation (see withOneOff): news meant for the conversation must
		// stay quiet in a run nobody will reread.
		ctx = withOneOff(ctx)

		if provider == nil {
			provider = a.Provider()
		}

		if opts.MaxTokens <= 0 {
			opts.MaxTokens = config.DefaultMaxTokens
		}

		acpSpec := llm.ACPSpecOf(provider)
		if acpSpec == nil && a.IsACP() && (provider == nil || provider.Name() == config.ProviderTypeACP) {
			acpSpec = a.Config.Resolved.ACP
		}
		useACP := acpSpec != nil

		var (
			messages       []llm.Message
			reminderPieces []systemreminder.Piece
		)
		if useACP {
			var initial []llm.Message
			if params != nil {
				initial = params.initialHistory
			}
			messages = make([]llm.Message, 0, len(initial)+1)
			messages = append(messages, initial...)
			messages = append(messages, llm.Message{Role: "user", Content: userMessage})
		} else {
			// Fresh history by default — one-off runs only inherit messages when the caller asked
			// (WithInitialHistory, used by the /btw side question). One-off runs never delegate:
			// they have no conversation to file work under, and the command templates that use
			// them (/commit, /review) are not the user asking for remote work. Nil here is that
			// decision, made where the run is.
			var initial []llm.Message
			if params != nil {
				initial = params.initialHistory
			}
			messages, reminderPieces = a.prepareTurnMessages(ctx, nil, initial, userMessage, systemPrompt)
		}
		reminderBlock := systemreminder.RenderPieces(reminderPieces)

		// Create RunState with SkipSessionWrites=true. One-off runs never
		// publish their RunState to a.currentRun — the main conversation's
		// state (messages, token estimate) stays untouched.
		rs := &RunState{
			Budget:            NewIterationBudget(a.Config.MaxIterations),
			SkipSessionWrites: true,
		}

		// Set up one-off recorder via WithOneOffMeta when the caller wants
		// a sidecar transcript (e.g. /commit, /review, dream).
		if params != nil && params.oneoffMeta != nil {
			params.oneoffMeta.SystemPrompt = systemPrompt
			rs.OneoffRec = a.startOneoffRecorder(ctx, *params.oneoffMeta, provider)
			// Usage billing: tag the run's calls with the one-off kind and
			// anchor them via the same three-level resolution the recorder
			// uses (meta.SessionID → current session → global), so ambient
			// and /review forks (no SessionManager) land in the right
			// session's ledger rows.
			ctx = llm.WithUsageKind(ctx, params.oneoffMeta.Kind)
			if sid := a.resolveOneoffSessionID(*params.oneoffMeta); sid != "" {
				ctx = llm.WithSessionID(ctx, sid)
			}
		}
		defer func() {
			if rs.OneoffRec != nil {
				a.stopOneoffRecorder(ctx, rs)
			}
		}()

		traceID := logger.NewTraceID()
		rs.begin(traceID)
		// What this turn's first injection already told the model — the loop must not
		// repeat it after every tool round.
		rs.seedReminders(reminderPieces)
		ctx = logger.WithTraceID(ctx, traceID)
		ctx = logger.WithLogger(ctx, a.Config.Logger)

		// Record the user turn to the sidecar (no-op without a recorder —
		// rs.SkipSessionWrites is always true here, so this never touches
		// the main session history). A one-off prompt is a command's own template,
		// never an @-reference the user typed, so there is nothing to display-ify
		// and nothing multi-modal to keep either (a one-off run takes no pending
		// images; the ambient path that does goes through RunConversationStream).
		a.recordUserTurn(rs, userMessage, "", reminderBlock, nil)

		// Fire turn_start hook (paired with turn_complete/turn_truncated in runLoop)
		a.dispatchEvent(ctx, hooks.EventTurnStart, hooks.Payload{
			UserMessage: userMessage,
		})

		run := &runInput{
			Provider: provider,
			ACPSpec:  acpSpec,
			Messages: messages,
			Opts:     opts,
			Params:   params,
		}
		if useACP {
			a.runACPLoop(ctx, rs, run, ch)
		} else {
			a.runLoop(ctx, rs, run, ch)
		}
	}()

	return ch
}

// RunConversationStream runs a streaming agent conversation loop.
// It accepts existing message history for multi-turn support.
// Returns a channel of AgentEvents that the TUI consumes.
//
// ropts optionally restrict the tool set for this run (e.g. WithNoTools for
// /compact). The registry itself is untouched; see agent/toolview.go.
func (a *AIAgent) RunConversationStream(ctx context.Context, history []llm.Message, userMessage string, systemPrompt string, opts llm.ChatOptions, ropts ...RunOption) <-chan AgentEvent {
	ch := make(chan AgentEvent, 64)

	// The managed-session check runs HERE, before the goroutine and therefore before any
	// side effect (see agent/managed.go): a refused turn must not have written a user
	// record, generated a title or taken a checkpoint first.
	if err := a.managedSessionRefusal(ctx); err != nil {
		a.refuseManagedSession(ctx, ch, err)
		return ch
	}

	go func() {
		defer close(ch)

		params := applyRunOptions(ropts)

		// The run's tool view goes on the context before the reminders are built — see the
		// comment in RunOneOffStream. This is the path /commit and /review take, i.e. exactly the
		// restricted runs that must not be told about MCP tools they cannot call.
		ctx = withToolView(ctx, buildToolView(params))

		if opts.MaxTokens <= 0 {
			opts.MaxTokens = config.DefaultMaxTokens
		}

		var (
			messages       []llm.Message
			reminderPieces []systemreminder.Piece
		)
		if a.IsACP() {
			// An external agent has its own system prompt, tools and reminders: handing it
			// Tachi's (which name tools it does not have) would only confuse it. The turn is
			// the plain history plus the user's message (see agent_acp.go).
			messages = append(append(make([]llm.Message, 0, len(history)+1), history...),
				llm.Message{Role: "user", Content: userMessage})
		} else {
			messages, reminderPieces = a.prepareTurnMessages(ctx, params.delegatorForRun(), history, userMessage, systemPrompt)
		}
		reminderBlock := systemreminder.RenderPieces(reminderPieces)

		// Attach pending images from params as multi-modal content parts
		// on the trailing user message, so providers can format them correctly (e.g.
		// Anthropic image blocks, OpenAI multi-content arrays).
		//
		// The trailing message's parts are ALSO what this turn's user record keeps (below): they
		// are what the model was given, text part included, so a history reloaded from disk
		// rebuilds this request rather than a text-only shadow of it.
		if params != nil && len(params.pendingImages) > 0 {
			userMsg := &messages[len(messages)-1]
			// Fitted on the way in, the same as a tool's image: a pasted retina
			// screenshot is 4MB of PNG, and what the model needs is the picture, not
			// the resolution it cannot resolve anyway.
			images := llm.FittedImageParts(params.pendingImages)
			parts := make([]llm.ContentPart, 0, 1+len(images))
			parts = append(parts, llm.ContentPart{
				Type: llm.ContentPartText,
				Text: userMsg.Content,
			})
			parts = append(parts, images...)
			userMsg.ContentParts = parts
		}
		userRecordParts := RecordParts(messages[len(messages)-1].ContentParts)

		rs := &RunState{
			Budget: NewIterationBudget(a.Config.MaxIterations),
		}

		// WithOneOffMeta (channel ambient turns): the run is recorded to a
		// sidecar transcript and kept out of the main session history.
		// Set up BEFORE ensureSessionAndRecordUser so the user turn lands
		// in the sidecar too.
		if params != nil && params.oneoffMeta != nil {
			params.oneoffMeta.SystemPrompt = systemPrompt
			rs.OneoffRec = a.startOneoffRecorder(ctx, *params.oneoffMeta, a.Provider())
			rs.SkipSessionWrites = true
			// Usage billing: tag calls with the one-off kind and anchor via
			// resolveOneoffSessionID (see RunOneOffStream).
			ctx = llm.WithUsageKind(ctx, params.oneoffMeta.Kind)
			if sid := a.resolveOneoffSessionID(*params.oneoffMeta); sid != "" {
				ctx = llm.WithSessionID(ctx, sid)
			}
		}
		defer func() {
			if rs.OneoffRec != nil {
				a.stopOneoffRecorder(ctx, rs)
			}
		}()
		// The turn is over when this goroutine leaves, whatever path got here. A rewind
		// refuses while this is unset (see RunState.finished) — so it belongs on the MAIN
		// turn path: a one-off run never publishes currentRun, and nothing reads its flag.
		defer rs.markFinished()

		traceID := logger.NewTraceID()
		rs.begin(traceID)
		// What this turn's first injection already told the model — the loop must not
		// repeat it after every tool round.
		rs.seedReminders(reminderPieces)
		ctx = logger.WithTraceID(ctx, traceID)
		ctx = logger.WithLogger(ctx, a.Config.Logger)

		a.mu.Lock()
		a.currentRun = rs
		a.mu.Unlock()

		// Continue the session-wide request counter from what's already on
		// disk (messages or api_requests), so Seq stays monotonic across turns
		// and process restarts; the same scan returns the checkpoint boundary.
		// Both must arrive after ensureSessionAndRecordUser (which may create
		// the session) and before the loop's first API call.
		displayUserMessage := ""
		if params != nil {
			displayUserMessage = params.displayUserMessage
		}
		boundary := a.ensureSessionAndRecordUser(ctx, rs, userMessage, displayUserMessage, reminderBlock, userRecordParts, ch)
		rs.Seq = boundary.Seq
		// Which conversation this run belongs to, in the form that survives compaction. It is set
		// HERE because the session may have just been created by the call above — and it travels
		// on the context so a tool that files things per conversation (delegation) reads the same
		// identity the reminder and the session store use, instead of being handed one at
		// construction that could be stale or missing.
		if sm := a.Config.SessionManager; sm != nil {
			if cur := sm.Current(); cur != nil {
				ctx = tools.WithLogicalConversation(ctx, cur.LogicalConversationID())
			}
		}
		a.beginCheckpointTurn(ctx, rs, userMessage, boundary)

		// Fire turn_start hook before entering agent loop
		a.dispatchEvent(ctx, hooks.EventTurnStart, hooks.Payload{
			UserMessage: userMessage,
		})

		a.EstimateAndUpdateTokens(rs, messages)
		var acpSpec *llm.ACPBackendSpec
		if a.IsACP() {
			acpSpec = a.Config.Resolved.ACP
		}
		run := &runInput{
			Provider: a.Provider(),
			ACPSpec:  acpSpec,
			Messages: messages,
			Opts:     opts,
			Params:   params,
			UserText: userMessage,
		}
		if acpSpec != nil {
			a.runACPLoop(ctx, rs, run, ch)
		} else {
			a.runLoop(ctx, rs, run, ch)
		}

		// The turn is over, however it ended — completed, stopped, or errored: record where
		// its writes left the workspace. That is what makes this turn's changes readable
		// afterwards as `git diff start end` instead of inferred from what the tool calls
		// said they were about to do (which cannot see a shell command). A stopped turn
		// wrote files just the same, so it gets one too.
		a.endCheckpointTurn(ctx, rs)
	}()

	return ch
}

// historyHasReminder reports whether the history contains evidence that
// first-message-only reminders (project context, git status, date) were
// already injected, so they aren't re-injected after a session reload.
// A <system-reminder> prefix on a user message WITH real user content counts
// as evidence; a STANDALONE reminder block (no content after
// </system-reminder>) does not — e.g. an artifact reminder spliced as the
// thread's first message, where the real conversation hasn't started yet.
func historyHasReminder(history []llm.Message) bool {
	for _, msg := range history {
		if msg.Role != "user" {
			continue
		}
		if strings.HasPrefix(msg.Content, systemreminder.ReminderBlockOpen) {
			if isReminderOnly(msg.Content) {
				continue // standalone reminder block — not evidence of a past first turn
			}
			return true
		}
	}
	return false
}

// isReminderOnly reports whether content is just a <system-reminder> block
// with no real user content after the closing tag.
func isReminderOnly(content string) bool {
	end := strings.Index(content, systemreminder.ReminderBlockClose)
	if end < 0 {
		return false
	}
	return strings.TrimSpace(content[end+len(systemreminder.ReminderBlockClose):]) == ""
}

// prepareTurnMessages builds the initial message slice for a turn: copies
// history, ensures the system prompt is present, collects the system-reminder
// block, and appends the reminder-wrapped user message. Returns the messages
// and the raw reminder block (for session recording, which stores the block
// separately from the user text).
func (a *AIAgent) prepareTurnMessages(
	ctx context.Context,
	delegator systemreminder.RemoteTaskProvider,
	history []llm.Message,
	userMessage string,
	systemPrompt string,
) (msgs []llm.Message, reminderPieces []systemreminder.Piece) {
	messages := make([]llm.Message, len(history))
	copy(messages, history)

	isFirstMessage := len(messages) == 0

	if systemPrompt != "" {
		if len(messages) == 0 {
			messages = append(messages, llm.Message{Role: "system", Content: systemPrompt})
		} else if messages[0].Role != "system" {
			// History loaded from disk (e.g. after channel mode agent eviction via /model)
			// doesn't include the ephemeral system prompt. Prepend it so the LLM receives
			// full context. When history already starts with a system message (cached agent
			// path), keep the existing one — it will be updated on next GetLastMessages.
			withSystem := make([]llm.Message, 1, 1+len(messages))
			withSystem[0] = llm.Message{Role: "system", Content: systemPrompt}
			messages = append(withSystem, messages...)
		}
	}

	// When resuming a session, date/project-context/git reminders were
	// not stored — they're ephemeral by design. Re-inject them into the
	// wrapped user message (not as a separate message, which would
	// violate the user/assistant alternation requirement of LLM APIs).
	// historyHasReminder prevents duplication on subsequent turns.
	reminderIsFirst := isFirstMessage || (len(history) > 0 && !historyHasReminder(history))

	rctx := a.buildReminderContext(ctx, reminderIsFirst, false)
	rctx.CurrentPrompt = userMessage
	// Which conversation this run is in, and whether it may delegate at all: both come from the
	// RUN, so a reminder that describes delegated work is silent on a turn that was not given a
	// sending side. The conversation may be empty here (a run that has no session yet, or none at
	// all): then there is nothing filed under it to describe, which is the honest answer rather
	// than a listing of some other conversation's work.
	rctx.Delegator = delegator
	rctx.LogicalConversation = a.logicalConversation()
	reminderPieces = a.collectReminderPieces(ctx, rctx)
	wrappedUser := userMessage
	if block := systemreminder.RenderPieces(reminderPieces); block != "" {
		wrappedUser = block + userMessage
	}
	a.conv.setMessageDate(rctx.Now.Format(strutil.TimeFormatDate))

	messages = append(messages, llm.Message{Role: "user", Content: wrappedUser})
	return messages, reminderPieces
}

// recordUserTurn persists the reminder block (if any) and the original user
// message to the session, in the same order the LLM sees them (reminder
// prepended to the user message). The original user text is stored without
// the system-reminder wrapper.
//
// display is the user's OWN text when the caller transformed the message before handing it
// over (@-file expansion); it is recorded only when it differs from what was sent, so a
// reloaded transcript shows `@path` rather than the inlined file. Empty display = the
// message went out as typed, and the two are the same thing.
//
// parts are the multi-modal parts the prompt was SENT with (nil for the ordinary turn with no
// image): they carry the text part this record's Content also holds, prefix and all, because
// they are a copy of what went on the wire rather than a re-derivation of it.
func (a *AIAgent) recordUserTurn(rs *RunState, userMessage, display, reminderBlock string, parts []session.Part) {
	if reminderBlock != "" {
		a.recordSession(rs, &session.Message{
			Type:    session.MessageTypeReminder,
			Content: reminderBlock,
		})
	}
	msg := &session.Message{
		Type:    session.MessageTypeUser,
		Content: userMessage,
		Parts:   parts,
	}
	if display != "" && display != userMessage {
		msg.DisplayContent = display
	}
	a.recordSession(rs, msg)
}

// ensureSessionAndRecordUser creates the session on first use (with
// session_start hook), records the user turn, and generates a title for
// brand-new sessions. No-op when no session manager is configured.
// ensureSessionAndRecordUser records the user's turn, creating the session first
// when there is none.
//
// It returns where the conversation stood BEFORE that message landed: the
// highest request Seq (what the turn's numbering continues from), and the record
// counts in messages.jsonl / api_requests.jsonl, as a turnBoundary. Both come
// from one scan of the two files, taken here because the counts must exclude the
// user message this call is about to append — a checkpoint records them as its
// cut point, so a rewind to this turn takes that message back out and hands it to
// the reader to edit and re-send (what Claude Code and Pi both do).
func (a *AIAgent) ensureSessionAndRecordUser(
	ctx context.Context,
	rs *RunState,
	userMessage string,
	displayUserMessage string,
	reminderBlock string,
	userParts []session.Part,
	ch chan<- AgentEvent,
) turnBoundary {
	if a.Config.SessionManager == nil {
		return turnBoundary{}
	}

	if !a.Config.SessionManager.HasCurrent() {
		providerName := a.Provider().Name()
		if a.Config.FullConfig != nil {
			// DefaultProviderName already normalizes provider_aliases — the
			// stored name is the real config provider name (session metadata
			// and /usage group by it).
			if pn := a.Config.FullConfig.DefaultProviderName(); pn != "" {
				providerName = pn
			}
		}
		wd, _ := os.Getwd()
		if _, err := a.Config.SessionManager.New(providerName, wd); err != nil {
			a.Config.Logger.Error(ctx, "Agent: failed to create session", err)
		}
		// Update logger with session ID for debug log tracking
		if cur := a.Config.SessionManager.Current(); cur != nil {
			a.Config.Logger = a.Config.Logger.With("session_id", cur.ID)

			// Inherit a pending per-session thinking override set via /thinking
			// before a session existed (e.g. right after startup): write it into
			// the new session's meta so the first turn uses it, then clear it.
			if p := a.Config.PendingSessionThinking; p != "" {
				cur.ThinkingLevel = p
				cur.UpdatedAt = time.Now()
				if err := a.Config.SessionManager.UpdateMeta(cur); err != nil {
					a.Config.Logger.Error(ctx, "Agent: failed to persist pending thinking override", err)
				}
				a.Config.PendingSessionThinking = ""
			}
		}

		// Fire session_start hook
		a.dispatchEvent(ctx, hooks.EventSessionStart, hooks.Payload{
			Provider: providerName,
		})
	}

	// One scan of the session's two history files serves both the boundary a
	// checkpoint stores and the Seq base the turn's requests continue from.
	boundary := a.sessionBoundary()

	a.recordUserTurn(rs, userMessage, displayUserMessage, reminderBlock, userParts)

	// Set title from first user message (LLM-generated or truncated)
	if curr := a.Config.SessionManager.Current(); curr != nil && curr.Title == "" {
		// The user's OWN words, not the transformed message: a turn that started with
		// `@README.md 看看` would otherwise title the session from the inlined file — a
		// garbage title AND a whole file's worth of tokens spent on it.
		titleSource := userMessage
		if displayUserMessage != "" {
			titleSource = displayUserMessage
		}
		title := a.generateTitle(ctx, titleSource)
		a.Config.SessionManager.SetTitle(title)
		// Notify TUI immediately so statusbar can refresh before LLM finishes
		ch <- AgentEvent{Type: AgentEventSessionTitle, Title: title}
	}
	return boundary
}

// runInput aggregates the per-run inputs of runLoop: the provider to call,
// the initial message slice, chat options, and the parsed RunOption set
// (tool view, pending images, steer channel, one-off meta).
type runInput struct {
	Provider llm.Provider
	ACPSpec  *llm.ACPBackendSpec
	Messages []llm.Message
	Opts     llm.ChatOptions
	Params   *runParams
	// UserText is this turn's message as the reader typed it. The history carries the
	// reminder-wrapped form instead, so anything that has to LABEL the turn after the fact —
	// the checkpoint's rewind card — needs it separately. Empty for runs nobody typed into
	// (a fork's continuation, a one-off command).
	UserText string
}

// runLoop is the shared event loop used by both RunConversationStream
// and RunOneOffStream. It handles iteration budgets, streaming, tool
// execution, length continuation, and system-reminder injection.
//
// State lives at two levels: RunState (per-run; Messages is mu-guarded for
// concurrent readers, the rest is loop-goroutine only) and long-lived
// AIAgent fields (Config / conv / currentRun). Handlers emit their own
// terminal events; the loop itself only routes control flow via loopOutcome.
func (a *AIAgent) runLoop(
	ctx context.Context,
	rs *RunState,
	in *runInput,
	ch chan<- AgentEvent,
) {
	// Apply the per-run tool view (if any) before anything reads the tool set.
	// Carrying it on the context rather than on the agent keeps it immutable
	// and scoped to this goroutine — nothing to restore, nothing to race on.
	tv := buildToolView(in.Params)
	ctx = withToolView(ctx, tv)
	if tv != nil && tv.restrict && tv.mcp && len(tv.mcpServers) > 0 {
		ctx = tools.WithMCPServerFilter(ctx, tv.admitsMCPServer)
	}
	ctx = withForbidToolExec(ctx, in.Params != nil && in.Params.forbidToolExec)

	opts := in.Opts

	// Apply the agent-level default thinking config when the caller didn't
	// specify one explicitly. This makes the model's thinking_level config
	// (resolved into AgentConfig.Resolved.Thinking/ThinkingEffort) effective
	// across all frontends without touching every call site — while explicit
	// overrides (/commit disables thinking, /review opts) keep priority.
	// runLoop only runs on constructed agents, so Resolved is always non-nil.
	if opts.Thinking == nil {
		opts.Thinking = a.Config.Resolved.Thinking
	}
	if opts.ThinkingEffort == "" {
		opts.ThinkingEffort = a.Config.Resolved.ThinkingEffort
	}

	// A non-ACP turn advancing the main session diverges from any previous external ACP
	// session; clear the binding so switching back to ACP later seeds the updated history.
	if !rs.SkipSessionWrites {
		a.resetExternalSession(ctx)
	}

	// Inject the current session ID so it can be forwarded as the
	// x-tachi-session-id header on outgoing LLM API requests.
	if a.Config.SessionManager != nil && a.Config.SessionManager.Current() != nil {
		opts.SessionID = a.Config.SessionManager.Current().ID
		ctx = tools.WithSessionID(ctx, a.Config.SessionManager.Current().ID)
	}

	// Initialize rs.Messages with the initial conversation history so that
	// terminalError and other early-exit paths carry the message context.
	// Must hold rs.mu because GetLastMessages() reads via rs.mu.RLock()
	// from concurrent goroutines (channel mode).
	rs.mu.Lock()
	rs.Messages = in.Messages
	rs.mu.Unlock()

	for {
		if !rs.Budget.consume() {
			err := errors.New("iteration budget exhausted")
			// The budget runs out AFTER work, never before it: one iteration is consumed per API
			// call, so reaching the cap means the earlier ones already ran their tools. Handing the
			// frontend nothing here would lose them just as a rejected request would — the cap is a
			// statement about how much more this turn may do, not about what it did.
			ch <- a.terminalError(ctx, rs, ExitReasonBudgetExhausted, err, rs.partialHistory())
			return
		}

		select {
		case <-ctx.Done():
			ch <- a.terminalError(ctx, rs, ExitReasonInterrupted, ctx.Err(), rs.Messages)
			return
		default:
		}

		// ── Vision fallback (before any LLM call) ──
		// When the current model cannot see images and the conversation
		// carries image parts, describe them through a vision-capable
		// provider and replace the parts with text in-place on rs.Messages
		// (each image is described once per turn). Runs before auto-compact
		// AND the main call so neither sees raw image parts: the compact
		// provider is the main (possibly text-only) provider, and a raw
		// image would make its API call fail. No-op when the model supports
		// images or no images are present.
		a.describeImagesIfNeeded(ctx, rs, &opts)

		// 旧的电脑操作截图瘦身（screenshot_prune.go）：只留最近两张的图片 part，更早的
		// 只剩那条结果的文字。在自动压缩之前跑，压缩估计 token 时看到的也是瘦身后的。
		rs.mu.Lock()
		rs.Messages = pruneOldComputerScreenshots(rs.Messages)
		rs.mu.Unlock()

		// ── Auto-compact check (before LLM call) ──
		// Checked at the loop top so it fires regardless of the previous
		// iteration's finish reason (tool_calls, stop, length). When a
		// compaction was attempted (success or failure), skip straight to
		// the next iteration with the new (or original) history.
		if newCtx, compacted := a.maybeAutoCompact(ctx, rs, in, &opts, ch); compacted {
			// Compaction swaps the current session; carry the refreshed
			// context (new session ID) forward into subsequent iterations.
			rs.resetComputerFast()
			ctx = newCtx
			continue
		}

		rs.APICalls++
		// Seq advances in lockstep with APICalls: every API call is one
		// session-wide request, whatever its per-turn iteration number.
		// One-off runs leave the base at 0, so their sidecar transcripts
		// number requests 1, 2, 3, ... from the run's start.
		rs.Seq++

		// Rebuild tool schemas each iteration. When ToolSearch is active,
		// newly discovered MCP tools are added to the list, enabling the LLM
		// to call them. The tool list is monotonic (only grows), minimizing
		// prompt cache invalidations. A per-run tool view (if set) narrows
		// this to the run's allowed subset — one resolver serves both steps,
		// so "what this run sees" has a single answer.
		res := a.resolve(ctx)
		llmTools := buildLLMTools(a.filterActiveSchemas(tools.SessionIDFromCtx(ctx), res, res.schemas()))
		// Record the request start so the api_requests entry (written once the
		// stream finishes) can carry both its true start time and wall-clock
		// duration. Best-effort: failures are logged, never fatal.
		requestStart := time.Now()

		callOpts, fastComputer := a.computerChatOptionsForCall(rs, in.Provider, opts)
		if fastComputer {
			a.Config.Logger.Info(ctx, "Agent: computer mode fast thinking step",
				"iteration", rs.APICalls, "fastStep", rs.computerFastSteps, "thinking", requestThinking(callOpts))
		}

		streamCh, err := in.Provider.CreateChatStream(ctx, rs.Messages, llmTools, callOpts)
		if err != nil {
			// Request context + (near-zero) duration recorded now, since the
			// call never produced a stream to await.
			a.recordAPIRequest(ctx, rs, in.Provider, callOpts, llmTools, requestStart)
			// A request the provider REJECTS fails here rather than mid-stream — a 400 arrives as
			// an error from this call, before any stream exists. And "no stream was opened" is NOT
			// "this turn produced nothing": from the second iteration on, the turn has already run
			// tool calls that sit in rs.Messages AND in the session file, so a frontend left
			// holding its pre-turn history would send the next turn a conversation missing work
			// the model actually did (and repeat it). partialHistory draws that line — only the
			// first call of a turn has nothing to keep.
			ch <- a.terminalError(ctx, rs, ExitReasonError, fmt.Errorf("API call failed: %w", err), rs.partialHistory())
			return
		}

		// stream_start: fires when the LLM emits its first output delta
		// (thinking/text/tool-use), so integrations flip to "working" as soon
		// as generation begins — before any tool executes.
		//
		// Kept synchronous to preserve ordering (stream_start must precede
		// tool_call); hook commands default to Async: true, so the hot path
		// is not blocked unless a user explicitly configures async: false.
		acc, err := consumeStream(streamCh, ch, rs.APICalls, func() {
			a.dispatchEvent(ctx, hooks.EventStreamStart, hooks.Payload{})
		})
		// The call's duration is now known — record the request (with start
		// time + duration) once, on both success and stream error.
		a.recordAPIRequest(ctx, rs, in.Provider, callOpts, llmTools, requestStart)
		if err != nil {
			exitReason := ExitReasonError
			if ctx.Err() != nil {
				exitReason = ExitReasonInterrupted
			}
			ch <- a.terminalError(ctx, rs, exitReason, err, rs.Messages)
			return
		}

		if a.handleFinishReason(ctx, acc, rs, in.Params, ch) == outcomeStop {
			return
		}
	}
}

// terminalError fires the "error" hook and returns the terminal
// AgentEventError for the loop, unifying the error-exit sites.
//
// msgs is the turn's partial history, and EACH SITE decides whether it has one worth keeping —
// the rule is "did this turn produce anything yet?", not "was the failure hard":
//
//   - a stream that died mid-turn (a timeout, a dropped connection) hands over rs.Messages: the
//     tool calls it already ran are in there, complete with their results, and a frontend that
//     dropped them would send the next turn a history missing work the model actually did. The
//     request that failed for its own reasons is still a turn that RAN.
//   - an interrupt / cancellation hands it over so the next turn can continue from where the user
//     stopped it (both the tui and acp have always taken whatever arrives).
//   - the exits that fail BEFORE the model produced anything pass nil: there is no partial turn,
//     only the user's message, and a frontend that stored it would keep a question with no answer
//     it never got. WHICH exits those are is a question about the RUN, not about the failure: the
//     iteration budget and a request the provider rejects (a 400 — the one failure that arrives
//     without a stream) both land after whole iterations have already run, so those sites ASK the
//     run (RunState.partialHistory) rather than assume. On a turn that produced nothing — its
//     first call failing — asking answers nil, which is the shape this bullet describes.
//
// A frontend that only takes the partial history when ExitReason is Interrupted is therefore
// DROPPING the mid-turn failure case (desktop/agent_turn.go did, until issue #38).
func (a *AIAgent) terminalError(ctx context.Context, rs *RunState, exitReason string, err error, msgs []llm.Message) AgentEvent {
	a.dispatchEvent(ctx, hooks.EventError, hooks.Payload{
		ErrorMessage: err.Error(),
	})
	return AgentEvent{
		Type:           AgentEventError,
		Messages:       msgs,
		CheckpointTurn: rs.CheckpointTurn(),
		Result:         &RunResult{ExitReason: exitReason, IterationsUsed: rs.APICalls, Duration: rs.elapsed(), Error: err},
	}
}

// maybeAutoCompact compacts the in-flight history when the token estimate
// crosses the configured threshold. It reports whether a compaction was
// attempted (success or failure) — in both cases the loop should continue
// to the next iteration rather than proceeding to an LLM call.
//
// One-off runs (rs.SkipSessionWrites) never compact: the estimate reflects
// the main conversation, and doCompact would swap the main session out from
// under a side-channel run.
//
// A COMPACT run (CompactRunOptions) never compacts either, and that one is not
// an optimisation: this run exists to produce the summary, and compacting it
// would swallow the instruction it was given (see CompactRunOptions).
//
// On success rs.Messages is replaced with the shorter history and the
// returned context carries the NEW session's ID (compaction swaps the
// current session); on failure the original history and ctx are kept and
// the next iteration retries — eventual success if the LLM responds before
// hitting the limit.
// maxAutoCompactFailures bounds consecutive auto-compact failures within a single
// turn. One transient failure retries once; repeated failures (e.g. history already
// exceeding the window or compact provider errors) stop retrying so an unlimited
// conversation loop cannot spin forever on compaction instead of proceeding.
const maxAutoCompactFailures = 2

func (a *AIAgent) maybeAutoCompact(ctx context.Context, rs *RunState, in *runInput, opts *llm.ChatOptions, ch chan<- AgentEvent) (context.Context, bool) {
	if rs.SkipSessionWrites {
		return ctx, false
	}
	if in.Params != nil && in.Params.noAutoCompact {
		return ctx, false
	}
	if rs.compactFailures >= maxAutoCompactFailures {
		return ctx, false
	}
	if !a.shouldAutoCompact() {
		return ctx, false
	}

	ch <- AgentEvent{Type: AgentEventAutoCompactStart}
	summary, newHistory, err := a.doCompact(ctx, rs, rs.Messages, *opts)
	if err != nil {
		rs.compactFailures++
		a.Config.Logger.Error(ctx, "Auto compact failed", err, "attempt", rs.compactFailures, "maxAttempts", maxAutoCompactFailures)
		ch <- AgentEvent{Type: AgentEventAutoCompactDone, Result: &RunResult{Error: err}}
		// Allow a single retry on transient failure; once the cap is hit, fall
		// through to the LLM call instead of spinning infinitely.
		return ctx, rs.compactFailures < maxAutoCompactFailures
	}
	rs.compactFailures = 0

	oldMsgCount := len(rs.Messages)
	rs.mu.Lock()
	rs.Messages = newHistory
	// The rewritten history is the loop's own product just as much as an appended message:
	// from here a later failure must hand it over, not fall back to the input.
	rs.produced = true
	rs.mu.Unlock()
	a.setCompactCooldown()
	// Compact swapped the current session — refresh session-scoped values
	// captured before the loop so subsequent LLM calls and tool executions
	// are associated with the NEW session.
	if a.Config.SessionManager != nil && a.Config.SessionManager.Current() != nil {
		opts.SessionID = a.Config.SessionManager.Current().ID
		ctx = tools.WithSessionID(ctx, a.Config.SessionManager.Current().ID)
		// The checkpoint binding is session-scoped in exactly the same way, and stale in the
		// same way: this turn's number was recorded in the OLD session's manifest. Left alone,
		// every write-capable tool for the rest of the turn is refused ("turn N was never
		// begun" — the new session has no such turn) until the next turn begins one.
		a.rebindCheckpointTurn(ctx, rs, in.UserText)
	}
	a.Config.Logger.Info(ctx, "Auto compact completed", "msgCount", len(rs.Messages))
	ch <- AgentEvent{
		Type:           AgentEventAutoCompactDone,
		CompactSummary: summary,
		OldMsgCount:    oldMsgCount,
	}
	return ctx, true
}

// loopOutcome tells runAgentLoop whether to continue iterating or stop.
// Handlers emit their own terminal events before returning outcomeStop, so
// the loop needs no error-vs-success distinction.
type loopOutcome int

const (
	outcomeContinue loopOutcome = iota // proceed to the next iteration
	outcomeStop                        // exit the loop (terminal event already emitted)
)

// handleFinishReason processes the LLM's finish reason and updates loop state
// accordingly.
func (a *AIAgent) handleFinishReason(
	ctx context.Context,
	acc *streamAccumulator,
	rs *RunState,
	params *runParams,
	ch chan<- AgentEvent,
) loopOutcome {
	switch acc.finishReason {
	case finishReasonToolCalls, finishReasonToolUse:
		return a.handleToolCallFinish(ctx, acc, rs, params, ch)
	case finishReasonMaxTokens, finishReasonLength:
		// Truncated: tool_use deltas may be incomplete (arguments cut off),
		// so never execute them — handleLengthFinish drops them and asks
		// the model to retry.
		return a.handleLengthFinish(ctx, acc, rs, params, ch)
	default:
		if len(acc.toolCalls) > 0 {
			// Some providers/models report "stop" (or leave it blank) on a
			// message that still carries tool_use deltas — e.g. OpenAI
			// Responses derives the finish reason from the LAST output item
			// only, so a reasoning model appending text after a function
			// call yields "stop" with pending tool calls. Dropping them
			// would end the turn without executing the tools (the pane
			// flips to idle while the user expects work to continue) —
			// execute them instead.
			return a.handleToolCallFinish(ctx, acc, rs, params, ch)
		}
		return a.handleStopFinish(ctx, acc, rs, ch)
	}
}

// handleToolCallFinish orchestrates a tool-call response through its phases:
// record the turn, execute tools, apply steer input, inject loop reminders.
// Each phase is a named method below.
func (a *AIAgent) handleToolCallFinish(
	ctx context.Context,
	acc *streamAccumulator,
	rs *RunState,
	params *runParams,
	ch chan<- AgentEvent,
) loopOutcome {
	a.recordToolCallTurn(acc, rs, ch)

	if outcome := a.executeAndAppendTools(ctx, acc, rs, ch); outcome == outcomeStop {
		return outcomeStop
	}

	if outcome := a.applySteer(ctx, rs, params, ch); outcome == outcomeStop {
		return outcomeStop
	}

	a.injectLoopReminders(ctx, acc, rs, params)
	return outcomeContinue
}

// recordToolCallTurn persists the assistant turn (text, usage, thinking) and
// appends the assistant message carrying the tool calls to the loop state.
// Also emits the incremental usage event so the TUI can update totalUsage
// and the status bar in real time.
func (a *AIAgent) recordToolCallTurn(acc *streamAccumulator, rs *RunState, ch chan<- AgentEvent) {
	a.recordAssistantTurn(rs, acc.text.String(), acc.usage, acc.thinkBlocks)

	rs.append(acc.assistantMessage())

	if acc.usage != nil {
		ch <- AgentEvent{Type: AgentEventUsage, Usage: acc.usage}
	}
}

// executeAndAppendTools runs the requested tool calls and appends their
// result messages. Returns outcomeStop when execution is cancelled — the
// error event is emitted before returning.
func (a *AIAgent) executeAndAppendTools(
	ctx context.Context,
	acc *streamAccumulator,
	rs *RunState,
	ch chan<- AgentEvent,
) loopOutcome {
	toolMsgs, err := a.executeToolCalls(ctx, rs, acc.toolCalls, ch)
	if err != nil {
		ch <- AgentEvent{
			Type:           AgentEventError,
			Messages:       rs.Messages,
			CheckpointTurn: rs.CheckpointTurn(),
			Result:         &RunResult{ExitReason: ExitReasonCancelled, Duration: rs.elapsed(), Error: err},
		}
		return outcomeStop
	}
	a.Config.Logger.Info(ctx, "Agent: executeToolCalls returned", "toolMsgCount", len(toolMsgs), "toolCallCount", len(acc.toolCalls))
	rs.append(toolMsgs...)
	rs.LengthRetries = 0
	updateComputerFastState(rs, acc.toolCalls, toolMsgs)
	return outcomeContinue
}

// defaultSteerTimeout bounds how long applySteer waits for the frontend to
// answer a SteerCheck. A healthy frontend replies within milliseconds; the
// timeout guards against a desynced or stuck frontend (e.g. a channel
// mismatch after a concurrent turn rebuilt the steer channel) permanently
// blocking the loop. Steer is an optional injection — continuing without it
// is always safe.
const defaultSteerTimeout = 5 * time.Second

// applySteer injects pending user input after tool results. Returns
// outcomeStop when the context is cancelled while waiting for the TUI's
// steer response. If no steer input arrives within the steer timeout
// (runParams.steerTimeout or defaultSteerTimeout), the loop continues as if
// nothing was steered and logs a warning so the desync is visible instead of
// hanging forever.
func (a *AIAgent) applySteer(ctx context.Context, rs *RunState, params *runParams, ch chan<- AgentEvent) loopOutcome {
	if params == nil || params.steerCh == nil {
		return outcomeContinue
	}
	timeout := params.steerTimeout
	if timeout == 0 {
		timeout = defaultSteerTimeout
	}
	ch <- AgentEvent{Type: AgentEventSteerCheck}
	select {
	case steerInput := <-params.steerCh:
		// Empty text AND no images = "nothing to steer" signal.
		if steerInput.Text == "" && len(steerInput.Images) == 0 {
			return outcomeContinue
		}
		msg := llm.Message{Role: llm.RoleSteer, Content: steerInput.Text}
		if len(steerInput.Images) > 0 {
			images := llm.FittedImageParts(steerInput.Images)
			msg.ContentParts = make([]llm.ContentPart, 0, 1+len(images))
			msg.ContentParts = append(msg.ContentParts, llm.ContentPart{Type: llm.ContentPartText, Text: steerInput.Text})
			msg.ContentParts = append(msg.ContentParts, images...)
		}
		rs.append(msg)
		rs.resetComputerFast()
		a.Config.Logger.Info(ctx, "Agent: steer: injected RoleSteer msg", "steerText", strutil.Truncate(steerInput.Text, 80))
		if steerInput.Text != "" {
			// The steer message is appended to rs.Messages, so it becomes the
			// next call's input — tag it with the upcoming request's
			// iteration/seq to keep it inside that request group.
			steerMsg := &session.Message{
				Type:      session.MessageTypeUser,
				Content:   steerInput.Text,
				Parts:     RecordParts(msg.ContentParts),
				Iteration: rs.APICalls + 1,
				Seq:       rs.Seq + 1,
			}
			// Same rule as the turn's own prompt: when the frontend expanded @-references
			// before handing the text over, the session keeps the user's own words for the
			// transcript while Content stays what the model received.
			if steerInput.Display != "" && steerInput.Display != steerInput.Text {
				steerMsg.DisplayContent = steerInput.Display
			}
			a.recordSession(rs, steerMsg)
		}
		return outcomeContinue
	case <-time.After(timeout):
		// No steer input in time — frontend may be desynced or stuck. Never
		// block the loop forever; log so the mismatch is diagnosable.
		a.Config.Logger.Warn(ctx, "Agent: steer: timed out waiting for steer response, continuing without steer", "timeout", timeout.String())
		return outcomeContinue
	case <-ctx.Done():
		ch <- AgentEvent{
			Type:           AgentEventError,
			Messages:       rs.Messages,
			CheckpointTurn: rs.CheckpointTurn(),
			Result:         &RunResult{ExitReason: ExitReasonInterrupted, Duration: rs.elapsed(), Error: ctx.Err()},
		}
		return outcomeStop
	}
}

// injectLoopReminders refreshes the token estimate and appends any active
// system reminders as a user message, so the next LLM call sees them.
func (a *AIAgent) injectLoopReminders(ctx context.Context, acc *streamAccumulator, rs *RunState, params *runParams) {
	a.EstimateAndUpdateTokens(rs, rs.Messages)
	rctx := a.buildReminderContext(ctx, false, true)
	// Same scope the turn-start collection uses: without it, mid-turn reminders
	// that describe THIS conversation (remote tasks, running processes) read the
	// sessionless scope and stay silent.
	rctx.LogicalConversation = a.logicalConversation()
	if params != nil {
		rctx.Delegator = params.delegatorForRun()
	}
	// Populate tool names so reminders can filter by tool.
	rctx.ToolNames = make([]string, 0, len(acc.toolCalls))
	for _, tc := range acc.toolCalls {
		rctx.ToolNames = append(rctx.ToolNames, tc.Function.Name)
	}
	if fresh := rs.freshReminders(a.collectReminderPieces(ctx, rctx)); len(fresh) > 0 {
		block := systemreminder.RenderPieces(fresh)
		rs.append(llm.Message{Role: "user", Content: block})
		a.Config.Logger.Info(ctx, "Agent: loop reminder injected", "block", strutil.Truncate(block, 200))
		// The reminder is appended to rs.Messages as a user message, so it
		// feeds the NEXT API call — tag it with the upcoming request's
		// iteration/seq (the loop increments both right before that call).
		// This keeps the reminder inside the request group it affects
		// instead of the turn's postlude.
		a.recordSession(rs, &session.Message{
			Type:      session.MessageTypeReminder,
			Content:   block,
			Iteration: rs.APICalls + 1,
			Seq:       rs.Seq + 1,
		})
	}
}

const maxLengthContinueRetries = 3

// handleLengthFinish processes a truncated (length/max_tokens) response:
// it records the partial output, then either stops (retries exhausted) or
// appends a continuation prompt for the next iteration.
func (a *AIAgent) handleLengthFinish(
	ctx context.Context,
	acc *streamAccumulator,
	rs *RunState,
	params *runParams,
	ch chan<- AgentEvent,
) loopOutcome {
	rs.LengthRetries++
	rs.resetComputerFast()
	a.Config.Logger.Info(ctx, "Agent: continuation", "text", acc.text.String(), "finishReason", acc.finishReason, "retry", rs.LengthRetries, "maxRetries", maxLengthContinueRetries)

	a.recordAssistantTurn(rs, acc.text.String(), acc.usage, acc.thinkBlocks)

	// Append the assistant message to history so it is preserved for
	// session resume — whether we continue or stop exhausted. A message that
	// carries nothing (a truncated response with no output yet) stays out of it:
	// it has no valid wire form (llm.Message.IsEmptyAssistant).
	msg := acc.assistantMessage()
	// API protocol requires every tool_use to be paired with a
	// tool_result; truncated tool calls that were never executed cannot
	// satisfy this constraint, so we drop them and guide the model to
	// retry via the context-aware continuation prompt below.
	if len(msg.ToolCalls) > 0 {
		msg.ToolCalls = nil
	}
	if !msg.IsEmptyAssistant() {
		rs.append(msg)
	}

	if rs.LengthRetries >= maxLengthContinueRetries {
		return a.lengthExhausted(ctx, acc, rs, ch)
	}
	a.appendLengthContinuation(ctx, acc, rs, params)
	return outcomeContinue
}

// lengthExhausted stops the loop after maxLengthContinueRetries truncated
// responses, delivering the partial output as a normal turn completion.
func (a *AIAgent) lengthExhausted(
	ctx context.Context,
	acc *streamAccumulator,
	rs *RunState,
	ch chan<- AgentEvent,
) loopOutcome {
	a.Config.Logger.Info(ctx, "Agent: length continuation exhausted", "maxRetries", maxLengthContinueRetries)

	// Return the partial output as a normal turn completion instead
	// of an error — the user already saw the text streaming, and
	// discarding it (or showing a red error) is worse than delivering
	// what we have with a note that it was truncated.
	a.emitTurnComplete(ctx, rs, ch, AgentEvent{
		Type:           AgentEventTurnComplete,
		CheckpointTurn: rs.CheckpointTurn(),
		Messages:       rs.Messages,
		Usage:          acc.usage,
		Result: &RunResult{
			Response:       acc.text.String(),
			IterationsUsed: rs.APICalls,
			Duration:       rs.elapsed(),
			ExitReason:     ExitReasonLengthExhausted,
			Error:          fmt.Errorf("response truncated after %d continuation attempts", maxLengthContinueRetries),
			Usage:          acc.usage,
			TurnCost:       rs.TurnCost,
			TurnCredit:     rs.TurnCredit,
			TraceID:        rs.trace(),
		},
	})

	// Fire turn_complete hook with error info so external integrations
	// know the turn ended (even if truncated). Without this, the hook
	// system may be stuck in "working" state.
	a.dispatchEvent(ctx, hooks.EventTurnComplete, hooks.Payload{
		TurnCount:    rs.APICalls,
		ErrorMessage: fmt.Sprintf("response truncated after %d continuation attempts", maxLengthContinueRetries),
	})

	return outcomeStop
}

// appendLengthContinuation records a context-aware continuation prompt and
// appends it (with only fresh mid-turn reminders, never firing DateReminder or
// synchronous MemoryRecall on the synthetic continuation text).
func (a *AIAgent) appendLengthContinuation(ctx context.Context, acc *streamAccumulator, rs *RunState, params *runParams) {
	continuationText := continuationPrompt(acc)

	// Mid-turn continuation: skip DateReminder, MemoryRecall, and unchanged
	// reminders; only surface newly completed background/remote tasks.
	rctx := a.buildReminderContext(ctx, false, true)
	rctx.SkipRecall = true
	rctx.LogicalConversation = a.logicalConversation()
	if params != nil {
		rctx.Delegator = params.delegatorForRun()
	}
	reminderBlock := systemreminder.RenderPieces(rs.freshReminders(a.collectReminderPieces(ctx, rctx)))
	// Record reminder before user message so session file order matches LLM
	// input. Both feed the NEXT API call, so they carry the upcoming
	// request's iteration/seq (the loop increments them before that call).
	if reminderBlock != "" {
		a.recordSession(rs, &session.Message{
			Type:      session.MessageTypeReminder,
			Content:   reminderBlock,
			Iteration: rs.APICalls + 1,
			Seq:       rs.Seq + 1,
		})
	}
	a.recordSession(rs, &session.Message{
		Type:      session.MessageTypeUser,
		Content:   continuationText,
		Iteration: rs.APICalls + 1,
		Seq:       rs.Seq + 1,
	})

	wrappedContinuation := continuationText
	if reminderBlock != "" {
		wrappedContinuation = reminderBlock + continuationText
	}

	rs.append(llm.Message{Role: "user", Content: wrappedContinuation})

	// Fire turn_truncated hook to indicate the turn is continuing
	a.dispatchEvent(ctx, hooks.EventTurnTruncated, hooks.Payload{
		TurnCount:   rs.LengthRetries,
		UserMessage: continuationText,
	})
}

// continuationPrompt picks the continuation instruction matching what was
// truncated, so the model knows how to recover. Pure decision, no effects.
func continuationPrompt(acc *streamAccumulator) string {
	switch {
	case len(acc.toolCalls) > 0:
		return "Your previous tool call was interrupted by the output token limit. Please retry the tool call."
	case len(acc.thinkBlocks) > 0 && acc.text.Len() == 0:
		return "Please continue with your response. Break your output into smaller chunks to avoid hitting the output token limit."
	default:
		return "Please continue where you left off. Break your output into smaller chunks to avoid hitting the output token limit."
	}
}

// emitTurnComplete emits the terminal event of a COMPLETED turn, recording where the turn's
// writes left the workspace first (see endCheckpointTurn).
//
// The order is the whole point: the event's reader fills the transcript's footer from the
// turn's change summary, and a snapshot taken after the event would arrive too late — the
// footer would silently fall back to the narrower tool-call numbers, which is exactly the
// thing the checkpoint's exact numbers are supposed to replace. The loop's other exits
// (error, cancel — AgentEventError) are covered by the caller once runLoop returns; the call
// is idempotent, so a turn never pays for two snapshots.
func (a *AIAgent) emitTurnComplete(ctx context.Context, rs *RunState, ch chan<- AgentEvent, ev AgentEvent) {
	a.endCheckpointTurn(ctx, rs)
	ch <- ev
}

// handleStopFinish processes a normal stop response: records the assistant
// turn, emits TurnComplete, and stores turn-level memory.
func (a *AIAgent) handleStopFinish(
	ctx context.Context,
	acc *streamAccumulator,
	rs *RunState,
	ch chan<- AgentEvent,
) loopOutcome {
	rs.LengthRetries = 0
	msg := acc.assistantMessage()
	// handleFinishReason routes any stop response carrying tool calls to
	// handleToolCallFinish, so a stop reaching here carries none; the nil
	// assignment stays as a defensive drop so the recorded history never
	// holds unpaired tool_use blocks.
	msg.ToolCalls = nil
	// A stop can carry NOTHING — no text, no thinking, no tool call (an upstream that
	// answers with an empty message). Appending that would put a message with no block at
	// all into the turn's history, and the next request's wire form drops the field the API
	// requires, so this conversation then fails every turn with 「missing field content」
	// (see llm.Message.IsEmptyAssistant). The record side already leaves it out
	// (recordAssistantTurn writes nothing without text and usage) — which is why reloading
	// the session from disk cures it and only the in-memory history stays broken.
	if msg.IsEmptyAssistant() {
		a.Config.Logger.Warn(ctx, "Agent: empty assistant response, not added to history",
			"iteration", rs.APICalls)
	} else {
		rs.append(msg)
	}

	a.recordAssistantTurn(rs, acc.text.String(), acc.usage, acc.thinkBlocks)

	a.emitTurnComplete(ctx, rs, ch, AgentEvent{
		Type: AgentEventTurnComplete, Messages: rs.Messages, Usage: acc.usage, CheckpointTurn: rs.CheckpointTurn(),
		Result: &RunResult{Response: acc.text.String(), IterationsUsed: rs.APICalls, Duration: rs.elapsed(), ExitReason: ExitReasonStop, Usage: acc.usage, TurnCost: rs.TurnCost, TurnCredit: rs.TurnCredit, TraceID: rs.trace()},
	})

	// Fire turn_complete hook
	a.dispatchEvent(ctx, hooks.EventTurnComplete, hooks.Payload{
		TurnCount: rs.APICalls,
	})

	return outcomeStop
}

// filterActiveSchemas filters tool schemas for the LLM API call.
//
// MCP ToolSearch: when the deferred MCP pool is non-empty, only
// discovered MCP tools for the given session (plus all built-ins) are
// included. Each session has its own discovered-tool set, so sessions
// don't leak tool selections into each other.
//
// When ToolSearch is not active (no MCP manager, e.g. no MCP servers),
// every schema is returned unchanged.
//
// res is the run's resolver, and it is consulted for BOTH directions of this
// filter. A run that does not admit MCP (a /commit run, a remote turn before this
// rule existed) must not be handed MCP schemas whose tools it cannot call: the
// model would spend a turn on a tool that answers "unknown tool", and the request's
// tool list — the cacheable prefix — would carry a name that changes nothing.
func (a *AIAgent) filterActiveSchemas(sessionID string, res toolResolver, schemas []tools.Schema) []tools.Schema {
	// MCP ToolSearch filtering
	pool := a.DeferredPool()
	set := a.discoveredSetFor(sessionID)
	if pool == nil || pool.Len() == 0 {
		return schemas
	}

	active := make([]tools.Schema, 0, len(schemas))
	seen := container.NewSet[string]()

	for _, s := range schemas {
		name := s.Name
		if !res.admits(name) {
			continue
		}
		switch {
		case !tools.IsMCPSchema(name):
			active = append(active, s)
			seen.Add(name)
		case tools.IsMCPSearchTool(name):
			active = append(active, s)
			seen.Add(name)
		case set != nil && set.Contains(name):
			active = append(active, s)
			seen.Add(name)
		default:
		}
	}

	if set != nil {
		for _, name := range set.List() {
			// The view is asked HERE too, and this is the loop that made the rule worth
			// stating: these schemas come straight out of the pool rather than out of the
			// already-filtered list above, so a check missing here is a run being handed
			// tools its own view hides.
			if seen.Has(name) || !res.admits(name) {
				continue
			}
			dt := pool.Get(name)
			if dt != nil {
				active = append(active, dt.Schema)
				seen.Add(name)
			}
		}
	}

	return active
}

// buildLLMTools converts tool schemas from the agent's registry into the
// llm.Tool format understood by provider APIs.
func buildLLMTools(toolSchemas []tools.Schema) []llm.Tool {
	llmTools := make([]llm.Tool, 0, len(toolSchemas))
	for _, schema := range toolSchemas {
		props := make(map[string]llm.ToolParameterProperty, len(schema.Parameters.Properties))
		for name, prop := range schema.Parameters.Properties {
			props[name] = llm.ToolParameterProperty{
				Type:        prop.Type,
				Description: prop.Description,
				Enum:        prop.Enum,
				Format:      prop.Format,
				Minimum:     prop.Minimum,
				Maximum:     prop.Maximum,
				Default:     prop.Default,
				Items:       prop.Items,
			}
		}
		llmTools = append(llmTools, llm.NewTool(schema.Name, schema.Description, props, schema.Parameters.Required))
	}
	return llmTools
}

// buildReminderContext constructs the systemreminder.Context used when
// generating reminders for a user message (or loop injection).
//
// ctx is the running turn's context, and only two facts are read from it: whether the run is a
// one-off (see withOneOff) — news meant for the conversation is silent there.
func (a *AIAgent) buildReminderContext(ctx context.Context, isFirstMessage bool, isToolResult bool) systemreminder.Context {
	return systemreminder.Context{
		IsFirstMessage:  isFirstMessage,
		IsOneOff:        isOneOff(ctx),
		Now:             time.Now(),
		LastMessageDate: a.conv.messageDate(),
		IsToolResult:    isToolResult,
		SkipRecall:      (a.Config.Memory != nil && a.Config.Memory.SkipRecall) || toolViewFrom(ctx).isComputerMode(),
		SessionID:       a.sessionID(),
		Logger:          a.Config.Logger,
	}
}

// ParentSessionID returns the current session's ID, or empty string if
// no session is active. This satisfies the subagent.Agent interface.
func (a *AIAgent) ParentSessionID() string {
	return a.sessionID()
}

// collectReminders calls Collect on the reminder collector. Returns empty
// string when the collector is nil (safer than panicking on nil interface).
func (a *AIAgent) collectReminders(ctx context.Context, rctx systemreminder.Context) string {
	if a.Config.ReminderCollector == nil {
		return ""
	}
	return a.Config.ReminderCollector.Collect(ctx, rctx)
}

// collectReminderPieces is the same collection, unrendered and per reminder — what the
// loop needs to tell "the model already has this" from "this changed".
func (a *AIAgent) collectReminderPieces(ctx context.Context, rctx systemreminder.Context) []systemreminder.Piece {
	if a.Config.ReminderCollector == nil {
		return nil
	}
	return a.Config.ReminderCollector.CollectPieces(ctx, rctx)
}

// logicalConversation is the conversation this agent's current session belongs to, in the form
// that survives local compaction — empty when there is no session.
//
// It is read at reminder time, which is BEFORE the session is ensured for this turn: a run that
// is about to create a session has no conversation yet, and correctly has nothing filed under
// one either. Every turn after the first sees it.
func (a *AIAgent) logicalConversation() string {
	if a.Config.SessionManager == nil || a.Config.SessionManager.Current() == nil {
		return ""
	}
	return a.Config.SessionManager.Current().LogicalConversationID()
}

// PostNotice queues a one-shot note delivered to the model as a system
// reminder on the conversation's next turn (see systemreminder.NoticeBox).
// It never wakes an idle conversation on its own.
func (a *AIAgent) PostNotice(note string) {
	if a == nil || note == "" {
		return
	}
	a.notices.Add(a.logicalConversation(), note)
}

// TakeNotices drains and returns any pending one-shot notices for the current
// conversation. Intended for tests verifying external notice delivery.
func (a *AIAgent) TakeNotices() []string {
	if a == nil {
		return nil
	}
	return a.notices.Take(a.logicalConversation())
}

// sessionID returns the current session's ID, or empty string if no session.
func (a *AIAgent) sessionID() string {
	if a.Config.SessionManager != nil && a.Config.SessionManager.Current() != nil {
		return a.Config.SessionManager.Current().ID
	}
	return ""
}
