// Package systemreminder provides a mechanism for injecting dynamic
// <system-reminder> tags at the top of user messages. These carry
// transient contextual information (current date, token usage warnings,
// iteration budget) that's not suitable for the static system prompt.
package systemreminder

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/monsterxx03/tachi/agent/wdctx"
	"github.com/monsterxx03/tachi/pkg/logger"
)

// workDir is the directory a contextual reminder describes: the TURN's working
// directory (wdctx), never the process's.
//
// It has to come from the context because a reminder is generated per turn inside a
// process that may host many sessions in different trees — and because a GUI's own
// working directory is meaningless (macOS hands a Finder-launched app "/", so a
// process-cwd reminder would describe the filesystem root). Single-session
// frontends are unaffected: wdctx falls back to the process working directory, which
// for the CLI/TUI is the directory it was started in.
//
// Any reminder that reads a file or runs a command relative to a project (project
// context, git status, plan tracking) must go through this instead of os.Getwd.
func workDir(ctx context.Context) string {
	return wdctx.Dir(ctx)
}

// Context carries the dynamic state available when generating reminders.
// All fields are zero-valued when not applicable; individual reminders
// decide which fields to examine.
type Context struct {
	// IsFirstMessage is true when this is the first user message in a
	// brand-new conversation (no prior messages except the system prompt).
	IsFirstMessage bool

	// Now is the current time, provided by the caller so tests can
	// inject a deterministic clock.
	Now time.Time

	// LastMessageDate is the calendar date (YYYY-MM-DD) of the most recent
	// user message that was processed. It's empty for brand-new conversations.
	// Used by reminders that need to know when a new day has started.
	LastMessageDate string

	// IsToolResult is true when the reminder block is being injected after
	// tool results in the agent loop (not attached to a real user message).
	// Reminders that are only meaningful for user-facing messages (e.g.,
	// DateReminder) can skip when this is set.
	IsToolResult bool

	// IsOneOff is true when the block is being built for a one-off run: a command's own
	// prompt (/commit, /review, dream, titling) whose transcript is a sidecar file rather
	// than the conversation. A reminder that carries news FOR the conversation must stay
	// silent here — the note would be read by nobody and, being one-shot, spent.
	IsOneOff bool

	// CurrentPrompt is the current user input. Set by WrapUserMessage before
	// calling Collect so MemoryRecallReminder can use it as a search query.
	CurrentPrompt string

	// SkipRecall prevents memory recall (e.g. "tachi run" non-interactive mode).
	SkipRecall bool

	// ToolNames lists the names of tools that were executed in the current
	// turn (in order of execution). Empty when the reminder is not being
	// injected at a tool-result boundary. Reminders that only apply to
	// specific tool invocations can inspect this field.
	ToolNames []string

	// SessionID is the current session's ID. Used by PlanTrackingReminder
	// to filter plan files belonging to the current session.
	SessionID string

	// LogicalConversation is the conversation this run belongs to, in the form that survives
	// local compaction (session.Session.LogicalConversationID). Anything scoped to "this
	// conversation" rather than to one session — delegated work, for one — is filed under it.
	//
	// Empty means there is no conversation: a run with no session at all (the pipe entry), and
	// then a reminder that files by conversation has nothing to say.
	LogicalConversation string

	// Delegator is this machine's sending side, present only on a run that was given one
	// (agent.WithDelegation). A reminder must treat its absence as "this run cannot delegate" and
	// stay silent — that is the per-run gate (§10.2.1), not a reason to describe anything.
	Delegator RemoteTaskProvider

	// Logger is the logger for this reminder generation cycle.
	// When nil, uses logger.Default().
	Logger *logger.Logger
}

// Reminder generates one or more reminder lines given the current context.
// It returns nil or an empty slice when no reminder is needed.
type Reminder interface {
	Generate(ctx context.Context, rctx Context) []string
}

// Piece is one reminder's contribution to a block, kept separate from the rest so a
// caller can tell what actually changed since the last injection. The agent loop
// re-injects its reminder block after every tool round; without this, an unchanged
// reminder is repeated verbatim into a growing context (tokens spent, nothing learned).
type Piece struct {
	// Name is the reminder's type name — stable within a build, which is all the
	// dedup needs.
	Name string
	// Lines are what the reminder generated, in registration order.
	Lines []string
}

// Collector aggregates a set of Reminders and formats active ones into a
// single <system-reminder>...</system-reminder> block. All reminders share
// the same wrapper tag so downstream consumers (message stripping, session
// parsing, model prompts) only ever need to handle one tag shape.
type Collector struct {
	// mu guards reminders. Collection runs on the agent's turn goroutine while
	// AddReminder can arrive from a frontend's own goroutine (the user enabling
	// an MCP server mid-session registers a deferred-tools reminder). An
	// unguarded slice would race on append-while-iterate, and could also hand
	// the collector a torn view of the slice header.
	mu        sync.RWMutex
	reminders []Reminder
}

// NewCollector creates a Collector that consults the given reminders.
// When called with no arguments the collector always produces empty output.
func NewCollector(reminders ...Reminder) *Collector {
	return &Collector{reminders: reminders}
}

// AddReminder appends a reminder to the collector without rebuilding.
// Safe to call while another goroutine collects.
func (c *Collector) AddReminder(r Reminder) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reminders = append(c.reminders, r)
}

// CollectPieces queries every registered reminder and returns one Piece per reminder
// that fired, in registration order. Empty when none did (or c is nil).
func (c *Collector) CollectPieces(ctx context.Context, rctx Context) []Piece {
	if c == nil {
		return nil
	}

	// Snapshot under the lock, then generate outside it: a reminder's Generate
	// does real work (git, memory recall) and must not block AddReminder, nor
	// hold the collector's lock while calling back into a reminder.
	c.mu.RLock()
	reminders := make([]Reminder, len(c.reminders))
	copy(reminders, c.reminders)
	c.mu.RUnlock()

	var pieces []Piece
	var firedName string

	for _, r := range reminders {
		generated := r.Generate(ctx, rctx)
		if len(generated) == 0 {
			continue
		}
		name := fmt.Sprintf("%T", r)
		pieces = append(pieces, Piece{Name: name, Lines: generated})
		if firedName == "" {
			firedName = name
		} else {
			firedName += ", " + name
		}
	}
	if len(pieces) == 0 {
		return nil
	}

	rctx.Info(ctx, "systemreminder: firing reminder(s)", "names", firedName)
	return pieces
}

// ReminderBlockOpen / ReminderBlockClose delimit the single block every reminder
// rides in. Defined once: the wrapper is a wire format (the model and
// historyHasReminder both read it), so writing it and unwrapping it must not drift.
const (
	ReminderBlockOpen  = "<system-reminder>"
	ReminderBlockClose = "</system-reminder>"
)

// RenderPieces wraps pieces into the single <system-reminder> block every consumer
// expects. Empty input renders "", so "nothing to say" and "say nothing" stay the same
// thing.
//
// Pieces are separated by one blank line. Without it the last line of one reminder
// butts against the first line of the next — `Git status: clean` immediately followed
// by `- Pprof debug server: …`, or a skill list followed by `Git branch: main` — and
// two adjacent lists read as one block with a stray line in it. The separator is one
// newline per reminder, and it costs nothing in cache terms: a block is stored as the
// text that was SENT (session.MessageTypeReminder), so only the block being built now
// renders differently, and that block is at the tail anyway.
func RenderPieces(pieces []Piece) string {
	if len(pieces) == 0 {
		return ""
	}

	var sb strings.Builder
	sb.WriteString(ReminderBlockOpen + "\n")
	for i, p := range pieces {
		if i > 0 {
			sb.WriteByte('\n')
		}
		for _, line := range p.Lines {
			sb.WriteString(line)
			sb.WriteByte('\n')
		}
	}
	sb.WriteString(ReminderBlockClose + "\n")
	return sb.String()
}

// Collect returns the block as one string: CollectPieces plus RenderPieces. Callers
// with nothing to compare against (a turn's first injection, a one-off run) want this
// shape; the loop uses the pieces.
func (c *Collector) Collect(ctx context.Context, rctx Context) string {
	return RenderPieces(c.CollectPieces(ctx, rctx))
}

// UnwrapUserMessage removes the <system-reminder> block WrapUserMessage prepended,
// returning the user's own text.
//
// It exists for callers that MOVE a wrapped message into another turn — the desktop's
// interrupted-turn merge, which folds a trailing user message into the next one so the
// provider never sees two consecutive user messages. A block describes the turn it was
// built for, so carrying one forward makes the model read an old plan id, old
// diagnostics or an old branch as if they were current, and the block then gets
// re-recorded with the new message and walks through the session from there. The
// receiving turn builds its own block for the current state.
//
// No prefix, or an opening tag with no closing tag, returns content unchanged: a
// malformed block is the caller's text as far as this function knows. A block with
// nothing after it returns "".
func UnwrapUserMessage(content string) string {
	if !strings.HasPrefix(content, ReminderBlockOpen) {
		return content
	}
	if end := strings.Index(content, ReminderBlockClose); end >= 0 {
		return strings.TrimPrefix(content[end+len(ReminderBlockClose):], "\n")
	}
	return content
}

// WrapUserMessage prepends the <system-reminder> block (if any) to the
// given user message content. This is a convenience helper so callers
// don't need to manually check emptiness. Safe to call on a nil Collector.
func (c *Collector) WrapUserMessage(ctx context.Context, userMessage string, rctx Context) string {
	if c == nil {
		return userMessage
	}
	// Inject current prompt so MemoryRecallReminder can use it as search query
	rctx.CurrentPrompt = userMessage
	block := c.Collect(ctx, rctx)
	if block == "" {
		return userMessage
	}
	return block + userMessage
}

// Info logs at INFO level through the context's logger, falling back to Default().
func (c Context) Info(ctx context.Context, msg string, attrs ...any) {
	l := c.Logger
	if l == nil {
		l = logger.Default()
	}
	l.Info(ctx, msg, attrs...)
}

// Error logs at ERROR level through the context's logger, falling back to Default().
func (c Context) Error(ctx context.Context, msg string, err error, attrs ...any) {
	l := c.Logger
	if l == nil {
		l = logger.Default()
	}
	l.Error(ctx, msg, err, attrs...)
}

// Warn logs at WARN level through the context's logger, falling back to Default().
func (c Context) Warn(ctx context.Context, msg string, attrs ...any) {
	l := c.Logger
	if l == nil {
		l = logger.Default()
	}
	l.Warn(ctx, msg, attrs...)
}
