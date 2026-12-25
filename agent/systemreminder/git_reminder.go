package systemreminder

import (
	"context"
	"fmt"

	"github.com/monsterxx03/tachi/pkg/shutil"
	"github.com/monsterxx03/tachi/pkg/strutil"
)

// GitReminder injects the current git repository status on the first message
// of a brand-new conversation. It runs git commands to gather branch info and
// status, giving the model awareness of the git context without hard-coding it
// in the system prompt.
//
// It is registered UNCONDITIONALLY and asks Enabled instead of being left out of the
// collector when the config says off. That is what makes `system_reminder.git_reminder`
// hot: the collector has no way to remove a reminder (AddReminder only appends), and
// rebuilding the collector to drop one would take the runtime state of every OTHER reminder
// with it (DeferredToolReminder's fire-once mark, the channel thread reminder, the skill
// list's dirty flag). A nil Enabled means always on — the config's own default.
type GitReminder struct {
	Enabled func() bool
	// EnabledCtx, when set, suppresses injection on runs where git state is
	// irrelevant (e.g. Computer Mode). If suppressed on the conversation's first
	// message, NewGitReminder defers delivery until the first enabled user turn.
	EnabledCtx func(context.Context) bool

	deferred *deferredFirstState
}

// NewGitReminder creates a GitReminder with config toggle, per-run gate, and
// deferred-first-message tracking.
func NewGitReminder(enabled func() bool, enabledCtx func(context.Context) bool) GitReminder {
	return GitReminder{
		Enabled:    enabled,
		EnabledCtx: enabledCtx,
		deferred:   &deferredFirstState{},
	}
}

// Reset clears any pending deferred delivery when a new session starts.
func (r GitReminder) Reset() {
	r.deferred.clear()
}

func (r GitReminder) Generate(ctx context.Context, rctx Context) []string {
	if r.Enabled != nil && !r.Enabled() {
		return nil
	}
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
	// The session's tree, not the process's (see workDir): a desktop process hosts
	// several sessions, and reporting the branch of whatever directory the app was
	// launched from would contradict the working directory in the system prompt.
	dir := workDir(ctx)

	var lines []string

	// Current branch, including the detached case (shutil.GitBranch is the one probe; the desktop's
	// workspace panel reads it too, so the branch shown there is the one the model is told about).
	if branch, detached, ok := shutil.GitBranch(ctx, dir); ok {
		if detached {
			// Detached HEAD, show short commit hash.
			lines = append(lines, fmt.Sprintf("Git HEAD: detached at %s", branch))
		} else {
			lines = append(lines, fmt.Sprintf("Git branch: %s", branch))
		}
	}

	// Short status (porcelain).
	if statusOut, err := shutil.Output(ctx, dir, "git", "status", "--porcelain"); err == nil {
		statusLines := strutil.SplitBy(statusOut, "\n")
		if len(statusLines) > 0 {
			// Limit to at most 30 lines to avoid blowing up the context.
			if len(statusLines) > 30 {
				statusLines = append(statusLines[:30], "... (truncated)")
			}
			lines = append(lines, "Git status:")
			for _, s := range statusLines {
				lines = append(lines, fmt.Sprintf("  %s", s))
			}
		} else {
			lines = append(lines, "Git status: clean")
		}
	}

	if len(lines) == 0 {
		return nil
	}
	return lines
}
