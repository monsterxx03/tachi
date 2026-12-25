package systemreminder

import (
	"context"
	"os"
	"path/filepath"
	"sync"
)

// deferredFirstState remembers that a first-message-only reminder was suppressed
// by EnabledCtx on the conversation's first message (for example, a new session
// that started in Computer Mode), so it still fires once on the first later user
// turn where EnabledCtx allows it.
type deferredFirstState struct {
	mu      sync.Mutex
	pending bool
}

func (s *deferredFirstState) markPending() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.pending = true
	s.mu.Unlock()
}

func (s *deferredFirstState) clear() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.pending = false
	s.mu.Unlock()
}

func (s *deferredFirstState) consume() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.pending {
		return false
	}
	s.pending = false
	return true
}

// projectContextRules is the standing contract that rides WITH every injected
// .tachi.md — on purpose here rather than inside that file: the file belongs to
// whichever repository is being worked in, so rules written into it would only
// apply to that one repo. Emitted by the reminder, they apply to every repo.
//
// Kept terse: this block is paid by every session of every repository that has a
// .tachi.md.
const projectContextRules = `The .tachi.md below is written FOR YOU, an agent, not for a human — dense on purpose. Treat it as fact,
and keep it that way:

- **Keep it true, in the same turn.** Work that invalidates a line — in this file, or in one it points
  at — fixes or deletes it right then: a stale line is worse than a missing one, costing tokens and
  misleading the next session. Never point at a document that is allowed to rot; every reference is one
  you keep true too.
- **Convention, not history.** Record how things ARE: the behaviour plus the mechanism that makes
  undoing it a mistake — never how it was discovered (dates, measured numbers, the first version's
  failure, whoever reported it). A fixed bug is not context; a trap another session would plausibly
  step in again IS.
- **It is injected whole into the first message of every session**, so its length is paid by every
  conversation. When a subject outgrows a line or two, split it into a document beside this file and
  leave an index entry there saying WHEN to read it — the point is fewer lookups before you can work,
  not more prose.`

// ProjectContextReminder injects the contents of .tachi.md (if present) on the
// first message of a brand-new conversation. This gives the model awareness of
// the project context without bloating the static system prompt.
type ProjectContextReminder struct {
	// EnabledCtx, when set, suppresses injection on runs where repository
	// instructions are irrelevant (e.g. Computer Mode). If suppressed on the
	// conversation's first message, NewProjectContextReminder defers delivery
	// until the first subsequent enabled user turn.
	EnabledCtx func(context.Context) bool

	deferred *deferredFirstState
}

// NewProjectContextReminder creates a ProjectContextReminder with an optional
// per-run gate and deferred-first-message tracking.
func NewProjectContextReminder(enabledCtx func(context.Context) bool) ProjectContextReminder {
	return ProjectContextReminder{
		EnabledCtx: enabledCtx,
		deferred:   &deferredFirstState{},
	}
}

// Reset clears any pending deferred delivery when a new session starts.
func (r ProjectContextReminder) Reset() {
	r.deferred.clear()
}

func (r ProjectContextReminder) Generate(ctx context.Context, rctx Context) []string {
	if r.EnabledCtx != nil && !r.EnabledCtx(ctx) {
		if rctx.IsFirstMessage {
			r.deferred.markPending()
		}
		return nil
	}
	if rctx.IsFirstMessage {
		r.deferred.clear()
	} else if rctx.IsToolResult || rctx.IsOneOff || !r.deferred.consume() {
		return nil
	}

	// Read .tachi.md from the turn's working directory (see workDir) — the project
	// the session is pointed at, not the one the process happens to sit in.
	data, err := os.ReadFile(filepath.Join(workDir(ctx), ".tachi.md"))
	if err != nil {
		return nil // No .tachi.md — nothing to inject.
	}

	content := string(data)
	if content == "" {
		return nil
	}

	// The rules come FIRST: they are the contract for the file below them, and a
	// reader that stops early has still seen how to treat what follows.
	return []string{
		"## Project Context (.tachi.md)",
		"",
		projectContextRules,
		"",
		content,
	}
}
