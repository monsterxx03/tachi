package subagent

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/monsterxx03/tachi/agent/tools"
	"github.com/monsterxx03/tachi/config"
	"github.com/monsterxx03/tachi/llm"
	"github.com/monsterxx03/tachi/pkg/logger"
	"github.com/monsterxx03/tachi/pkg/strutil"
	"github.com/monsterxx03/tachi/pkg/syncx"
	"github.com/monsterxx03/tachi/session"
)

// Executor implements tools.SubagentRunner by creating and running child
// agents. It also manages the concurrency semaphore for parallel execution.
type Executor struct {
	agent       Agent
	cfg         config.SubagentConfig
	sem         *syncx.Semaphore // concurrency semaphore
	worktreeMgr *WorktreeManager

	// runs is the set of background sub-agents that have not finished yet,
	// keyed by the id StartSubagent returned. It exists because a background run
	// outlives the turn that dispatched it: without a record of it, nothing can
	// list what is still running and nothing can abandon one (the run is
	// deliberately detached from the turn's cancellation).
	runsMu sync.Mutex
	runs   map[string]*runningSubagent

	// changeMu guards onChange, which an entry point binds to learn that the set
	// above changed. A later bind replaces the earlier one (see BindChange).
	changeMu sync.Mutex
	onChange func()
}

// runningSubagent is one dispatched background run: what it was asked to do,
// when it started, and the handle that abandons it.
type runningSubagent struct {
	info   tools.RunningSubagentInfo
	cancel context.CancelFunc
}

// runningPromptRunes bounds the prompt kept for display. A panel listing work
// needs a label, not the whole task — and the full prompt is already in the
// sub-agent's own session record.
const runningPromptRunes = 160

// NewExecutor creates a new Executor bound to the given parent agent.
func NewExecutor(a Agent, cfg config.SubagentConfig) *Executor {
	maxConc := cfg.MaxConcurrency
	if maxConc <= 0 {
		maxConc = DefaultMaxConcurrency
	}
	return &Executor{
		agent: a,
		cfg:   cfg,
		sem:   syncx.NewSemaphore(maxConc),
		runs:  make(map[string]*runningSubagent),
	}
}

// EnableWorktree creates and attaches a WorktreeManager from config.
func (e *Executor) EnableWorktree(logger *logger.Logger) {
	e.worktreeMgr = NewWorktreeManager(e.cfg, logger)
}

// AvailableToolNames returns all tool names the sub-agent can use.
// Excludes AskUserQuestion and SubAgent (which sub-agents cannot use).
func (e *Executor) AvailableToolNames() []string {
	allNames := e.agent.ToolNames()
	names := make([]string, 0, len(allNames))
	for _, name := range allNames {
		if name == tools.ToolNameAskUser || name == tools.ToolNameSubAgent {
			continue
		}
		names = append(names, name)
	}
	return names
}

// MaxOutputChars returns the configured output truncation threshold.
func (e *Executor) MaxOutputChars() int {
	if e.cfg.MaxOutputChars > 0 {
		return e.cfg.MaxOutputChars
	}
	return DefaultMaxOutputChars
}

// RunSubagent creates and runs a child agent to execute the given task.
// It blocks until the child completes or the context is cancelled.
// Returns the SubagentResult which includes output, statistics, and tool call summary.
func (e *Executor) RunSubagent(
	ctx context.Context,
	args tools.SubagentArgs,
) (string, string, *tools.SubagentResult, error) {
	// Acquire concurrency semaphore
	if err := e.sem.Acquire(ctx); err != nil {
		return "", "", nil, err
	}
	defer e.sem.Release()

	shortID := strutil.ShortUUID(8)
	result, stats, err := e.runTask(ctx, shortID, args)
	return result, shortID, stats, err
}

// StartSubagent registers a background run and returns immediately with the id
// the outcome will be reported under (implements tools.AsyncSubagentRunner).
//
// Concurrency is still bounded by the same semaphore, but the WAIT happens in
// the goroutine: a dispatch must never block the turn. The work is detached from
// the turn's cancellation with WithoutCancel — a sub-agent belongs to the
// conversation, and the whole reason it runs in the background is that it
// outlives the turn that started it. Context VALUES survive (working directory,
// session, usage kind), which is what the child needs to run where it should.
func (e *Executor) StartSubagent(
	ctx context.Context,
	args tools.SubagentArgs,
	done func(tools.SubagentOutcome),
) (string, error) {
	shortID := strutil.ShortUUID(8)
	// Detached from the TURN (WithoutCancel keeps the values the child needs —
	// working directory, session, usage kind) but not from an explicit stop:
	// the entry point that dispatched it may abandon it long after the turn is
	// over, and that decision needs a handle of its own.
	bg, cancel := context.WithCancel(context.WithoutCancel(ctx))
	e.register(shortID, args.Prompt, cancel)
	go func() {
		defer cancel()
		// Safety net if runTask panics; the normal paths below unregister BEFORE
		// calling done so whoever the outcome wakes never finds this run still
		// listed as running (unregister is idempotent).
		defer e.unregister(shortID)
		if err := e.sem.Acquire(bg); err != nil {
			e.unregister(shortID)
			done(tools.SubagentOutcome{ID: shortID, Err: err})
			return
		}
		defer e.sem.Release()
		result, stats, err := e.runTask(bg, shortID, args)
		e.unregister(shortID)
		done(tools.SubagentOutcome{ID: shortID, Result: result, Stats: stats, Err: err})
	}()
	return shortID, nil
}

// register records a dispatched run so it can be listed and stopped.
func (e *Executor) register(id, prompt string, cancel context.CancelFunc) {
	e.runsMu.Lock()
	e.runs[id] = &runningSubagent{
		info: tools.RunningSubagentInfo{
			ID:        id,
			Prompt:    strutil.Truncate(prompt, runningPromptRunes),
			StartedAt: time.Now(),
		},
		cancel: cancel,
	}
	e.runsMu.Unlock()
	e.notifyChange()
}

// unregister forgets a finished run. A run that was never registered (a
// dispatch that failed before this point) changes nothing and stays quiet.
func (e *Executor) unregister(id string) {
	e.runsMu.Lock()
	_, tracked := e.runs[id]
	delete(e.runs, id)
	e.runsMu.Unlock()
	if tracked {
		e.notifyChange()
	}
}

// RunningSubagents returns a snapshot of the background runs still in flight.
// It implements tools.BackgroundSubagentLister.
func (e *Executor) RunningSubagents() []tools.RunningSubagentInfo {
	e.runsMu.Lock()
	defer e.runsMu.Unlock()
	out := make([]tools.RunningSubagentInfo, 0, len(e.runs))
	for _, r := range e.runs {
		out = append(out, r.info)
	}
	return out
}

// StopSubagent abandons one running background sub-agent. The run's own
// goroutine still reports its outcome — a stop is a decision the model should
// hear about, not a silent disappearance — so the completion event arrives as
// usual, carrying the cancellation as its error.
func (e *Executor) StopSubagent(id string) error {
	e.runsMu.Lock()
	r, ok := e.runs[id]
	e.runsMu.Unlock()
	if !ok {
		return fmt.Errorf("no running sub-agent with id %q", id)
	}
	r.cancel()
	return nil
}

// BindChange points the executor at the callback fired whenever the set of
// running background sub-agents changes. A later call replaces the earlier one:
// the entry point owns this notification, and a forked child sharing the
// parent's executor must not take it over.
func (e *Executor) BindChange(fn func()) {
	e.changeMu.Lock()
	e.onChange = fn
	e.changeMu.Unlock()
}

func (e *Executor) notifyChange() {
	e.changeMu.Lock()
	fn := e.onChange
	e.changeMu.Unlock()
	if fn != nil {
		fn()
	}
}

// runTask is the shared setup both entry points use: the provider, the iteration
// budget, and the worktree branch. One place, so a background run cannot drift
// from a blocking one.
func (e *Executor) runTask(ctx context.Context, shortID string, args tools.SubagentArgs) (string, *tools.SubagentResult, error) {
	provider := e.agent.SubagentProvider()

	maxIterations := e.cfg.MaxIterations
	if maxIterations <= 0 {
		maxIterations = DefaultMaxIterations
	}

	thinking := e.cfg.Thinking
	branch := args.WorktreeBranch

	// If worktree is enabled, delegate to WorktreeManager
	if e.worktreeMgr != nil {
		return e.worktreeMgr.Create(ctx, branch, func(worktreeCtx context.Context, wtPath string) (string, *tools.SubagentResult, error) {
			e.agent.Logger().Info(worktreeCtx, "[subagent] worktree created", "id", shortID, "path", wtPath, "branch", fallbackIfEmpty(branch, "detached"))
			return e.run(worktreeCtx, shortID, args, provider, maxIterations, thinking, branch, wtPath)
		})
	}

	return e.run(ctx, shortID, args, provider, maxIterations, thinking, "", "")
}

// run is the internal method that creates and runs the child agent.
func (e *Executor) run(
	ctx context.Context,
	shortID string,
	args tools.SubagentArgs,
	provider llm.Provider,
	maxIterations int,
	thinking bool,
	branch string,
	worktreePath string,
) (string, *tools.SubagentResult, error) {
	// Usage billing: subagent calls flow through child.RunOneOffStream which
	// has no one-off meta — tag the kind here so ledger rows are grouped
	// under subagent (and the composite session ID is normalized to the
	// parent session by RecordingProvider).
	ctx = llm.WithUsageKind(ctx, llm.UsageKindSubagent)
	subagentSessionID := shortID
	if parentID := e.agent.ParentSessionID(); parentID != "" {
		subagentSessionID = parentID + ":" + shortID
	}

	childLogger := e.agent.Logger().With("session_id", subagentSessionID).With("prefix", fmt.Sprintf("[subagent:%s]", shortID))

	// Build allowed tools list — exclude AskUserQuestion and SubAgent
	allowedTools := buildAllowedTools(e, args.AllowedTools)

	child := e.agent.NewChildAgent(childLogger, provider, maxIterations, allowedTools, subagentSessionID)
	childLogger.Info(ctx, "starting", "promptLen", len(args.Prompt), "tools", len(allowedTools), "maxIters", maxIterations, "thinking", thinking, "worktree", worktreePath != "", "sessionID", subagentSessionID)

	// Build system prompt
	systemPrompt := SystemPrompt
	if worktreePath != "" {
		source := branch
		if source == "" {
			source = "HEAD"
		}
		systemPrompt += fmt.Sprintf(WorktreePromptFmt, source)
	}

	// Set up recorder for persisting execution details
	var rec *recorder
	if parentID := e.agent.ParentSessionID(); parentID != "" {
		var recErr error
		rec, recErr = newRecorder(e.agent.SessionBaseDir(), parentID, shortID, childLogger)
		if recErr != nil {
			childLogger.Error(ctx, "failed to create recorder", recErr)
		} else {
			defer func() {
				if err := rec.close(); err != nil {
					childLogger.Error(ctx, "subagent: failed to close recorder", err)
				}
			}()
			if err := rec.record(&session.Message{
				Type:    session.MessageTypeUser,
				Content: args.Prompt,
			}); err != nil {
				childLogger.Error(ctx, "subagent: failed to record user prompt", err)
			}
		}
	}

	// Leave MaxTokens unset (0) so ChildAgent.Run applies config.DefaultSubagentMaxTokens
	// instead of capping subagent responses at a small hardcoded ceiling.
	ch := child.Run(ctx, provider, systemPrompt, args.Prompt, llm.ChatOptions{
		Thinking:  &thinking,
		SessionID: subagentSessionID,
	})

	// Consume events, collect result + stats
	var sb strings.Builder
	var thinkingBuf strings.Builder
	var finalResult string // accumulated text result returned at end
	startTime := time.Now()
	iterCount := 0
	toolCalls := make(tools.ToolCallCount)

	// Extract event sink for forwarding internal tool calls to parent TUI.
	eventSink := tools.GetSubagentEventSink(ctx)

	flushThinking := func() {
		if rec == nil || thinkingBuf.Len() == 0 {
			return
		}
		if err := rec.record(&session.Message{
			Type:    session.MessageTypeThinking,
			Content: thinkingBuf.String(),
		}); err != nil {
			childLogger.Error(ctx, "subagent: failed to record thinking", err)
		}
		thinkingBuf.Reset()
	}

	flushText := func() {
		if rec == nil || sb.Len() == 0 {
			return
		}
		if err := rec.record(&session.Message{
			Type:    session.MessageTypeAssistant,
			Content: sb.String(),
		}); err != nil {
			childLogger.Error(ctx, "subagent: failed to record assistant text", err)
		}
	}

	for event := range ch {
		switch event.Type {
		case StreamEventThinkingDelta:
			thinkingBuf.WriteString(event.ThinkingDelta)

		case StreamEventTextDelta:
			flushThinking()
			sb.WriteString(event.TextDelta)

		case StreamEventToolCallArgs:
			flushThinking()
			flushText()
			sb.Reset()
			if rec != nil {
				if err := rec.record(&session.Message{
					Type:       session.MessageTypeToolCall,
					Name:       event.ToolName,
					Args:       event.ToolArgs,
					ToolCallID: event.ToolID,
				}); err != nil {
					childLogger.Error(ctx, "subagent: failed to record tool call", err)
				}
			}

		case StreamEventToolResult:
			// Forward to parent event sink for real-time TUI display.
			if eventSink != nil {
				eventSink.SendToolResultEvent(event.ToolName, event.ToolResult, event.ToolIsError)
			}
			if rec != nil {
				if err := rec.record(&session.Message{
					Type:       session.MessageTypeToolResult,
					Name:       event.ToolName,
					Result:     event.ToolResult,
					IsError:    event.ToolIsError,
					ToolCallID: event.ToolID,
				}); err != nil {
					childLogger.Error(ctx, "subagent: failed to record tool result", err)
				}
			}
			toolCalls.Add(event.ToolName)
			iterCount++

		case StreamEventTurnComplete:
			flushThinking()
			if rec != nil && (sb.Len() > 0 || event.Usage != nil) {
				if err := rec.record(&session.Message{
					Type:    session.MessageTypeAssistant,
					Content: sb.String(),
					Usage:   usageToSession(event.Usage),
				}); err != nil {
					childLogger.Error(ctx, "subagent: failed to record final assistant text", err)
				}
			}
			finalResult = sb.String()
			sb.Reset()

		case StreamEventError:
			flushThinking()
			flushText()

			duration := time.Since(startTime)
			var errVal error
			if event.Error != nil {
				errVal = event.Error
			}
			childLogger.Info(ctx, "completed with error", "iters", iterCount, "duration", duration, "outputLen", len(finalResult), "toolCalls", toolCalls.String(), "err", errVal)
			stats := &tools.SubagentResult{
				Output:          finalResult,
				ShortID:         shortID,
				IterCount:       iterCount,
				Duration:        duration,
				ToolCallSummary: toolCalls,
			}
			if errVal != nil {
				return finalResult, stats, errVal
			}
			return finalResult, stats, fmt.Errorf("sub-agent error")
		}
	}

	flushThinking()
	flushText()

	duration := time.Since(startTime)
	stats := &tools.SubagentResult{
		Output:          finalResult,
		ShortID:         shortID,
		IterCount:       iterCount,
		Duration:        duration,
		ToolCallSummary: toolCalls,
	}
	childLogger.Info(ctx, "completed", "iters", iterCount, "duration", duration, "outputLen", len(finalResult), "toolCalls", toolCalls.String())

	return finalResult, stats, nil
}

// buildAllowedTools builds the list of allowed tool names, always excluding
// AskUserQuestion and SubAgent (which sub-agents cannot use).
func buildAllowedTools(e *Executor, allowList []string) []string {
	if len(allowList) == 0 {
		// No explicit filter → use all available tool names
		return e.AvailableToolNames()
	}
	// Filter the provided list, excluding disallowed tools
	result := make([]string, 0, len(allowList))
	for _, name := range allowList {
		if name == tools.ToolNameAskUser || name == tools.ToolNameSubAgent {
			continue
		}
		result = append(result, name)
	}
	return result
}

// usageToSession converts an llm.Usage to a session.Usage for persistence.
func usageToSession(u *llm.Usage) *session.Usage {
	if u == nil {
		return nil
	}
	return &session.Usage{
		InputTokens:  u.InputTokens,
		OutputTokens: u.OutputTokens,
	}
}
