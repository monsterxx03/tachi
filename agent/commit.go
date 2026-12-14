package agent

import (
	"context"
	"fmt"

	cmds "github.com/monsterxx03/tachi/agent/commands"
	"github.com/monsterxx03/tachi/agent/tools"
	"github.com/monsterxx03/tachi/agent/wdctx"
	"github.com/monsterxx03/tachi/config"
	"github.com/monsterxx03/tachi/llm"
	"github.com/monsterxx03/tachi/pkg/shutil"
)

// RunCommitOneOff starts a one-off /commit run on a clean context (no
// conversation history). Thinking is always disabled — the commit task is
// simple and avoiding thinking saves tokens/latency. The dedicated commit
// provider is used for execution when configured, while the co-author trailer
// keeps the main session's model name (falling back to the commit provider's
// model only if the main model is empty).
//
// userPrompt overrides the default CommitUserPrompt when non-empty (tachi -c
// appends -p / stdin content to the base prompt). maxTokens <= 0 falls back
// to config.DefaultMaxTokens. Callers drain the returned event stream and
// deliver the output per frontend.
//
// The run never enters the conversation, so the conversation would otherwise never learn what it
// did to git; it leaves a note for the next turn instead (see commitNotice).
func (a *AIAgent) RunCommitOneOff(ctx context.Context, systemPrompt, sessionID string, maxTokens int, userPrompt string) <-chan AgentEvent {
	commitProvider := a.CommitProvider()
	model := a.Model()
	if model == "" && commitProvider != nil {
		model = commitProvider.Model()
	}
	if maxTokens <= 0 {
		maxTokens = config.DefaultMaxTokens
	}
	thinkingDisabled := false
	opts := llm.ChatOptions{
		MaxTokens: maxTokens,
		Thinking:  &thinkingDisabled,
	}
	prompt := cmds.CommitUserPrompt(model)
	if userPrompt != "" {
		prompt = userPrompt
	}
	// HEAD before the run, read now rather than inside the run: the comparison is what tells
	// "committed" from "ended without committing", and a run that fails early would never reach
	// its own first write.
	dir := wdctx.Dir(ctx)
	before, _, tracked := shutil.GitHead(ctx, dir)

	stream := a.RunOneOffStream(ctx, commitProvider, systemPrompt, prompt, opts,
		WithToolSet(tools.ToolNameBash),
		WithOneOffMeta(&OneOffMeta{Kind: llm.UsageKindCommit, SessionID: sessionID}))
	return a.announceCommit(ctx, dir, before, tracked, stream)
}

// announceCommit relays a commit run's events unchanged and, once the run is over, leaves the
// conversation a note about what it did to git.
//
// The note is left before the channel closes, so a caller that reacts to the end of the run by
// starting the next turn cannot miss it.
func (a *AIAgent) announceCommit(ctx context.Context, dir, before string, tracked bool, stream <-chan AgentEvent) <-chan AgentEvent {
	out := make(chan AgentEvent, cap(stream))
	go func() {
		defer close(out)
		stopped := false
		for ev := range stream {
			if ev.Type == AgentEventError && ev.Result != nil &&
				(ev.Result.ExitReason == ExitReasonInterrupted || ev.Result.ExitReason == ExitReasonCancelled) {
				stopped = true
			}
			out <- ev
		}
		if note := commitNotice(ctx, dir, before, tracked, stopped); note != "" {
			a.notices.Add(a.logicalConversation(), note)
		}
	}()
	return out
}

// CommitOutcome is what a /commit run left in the repository. It is read from git, never from
// the model's words: "HEAD moved" is the only thing that says a commit exists, and its hash
// plus subject is the one thing worth naming. Two readers say it — the note the next turn gets
// (commitNotice) and the line the desktop's transcript keeps — so the decision lives here.
type CommitOutcome struct {
	Committed bool   `json:"committed"`
	Hash      string `json:"hash,omitempty"`
	Subject   string `json:"subject,omitempty"`
}

// ReadCommitOutcome compares the repository's HEAD with the hash a caller read BEFORE the run.
// ok is false outside a repository (or without git): there is then no commit story to tell,
// whatever the run claimed.
func ReadCommitOutcome(ctx context.Context, dir, before string) (CommitOutcome, bool) {
	head, subject, ok := shutil.GitHead(ctx, dir)
	if !ok {
		return CommitOutcome{}, false
	}
	return CommitOutcome{Committed: head != before, Hash: head, Subject: subject}, true
}

// commitNotice is what the conversation is told about a finished commit run, or "" when there is
// nothing worth a turn's tokens.
//
// It reads git, not the event stream, for whether a commit happened: an exit status says the run
// ended, while "HEAD moved" says a commit exists — and the hash plus subject is the one thing the
// agent needs to name it in a later turn. A run the user stopped on purpose stays silent unless
// it did commit: the stop was their own action, and there is nothing to report (the same rule the
// background-task queue follows).
func commitNotice(ctx context.Context, dir, before string, tracked, stopped bool) string {
	if !tracked {
		return "" // not a repository (or git missing): there is no commit story to tell
	}
	out, ok := ReadCommitOutcome(ctx, dir, before)
	switch {
	case !ok:
		return ""
	case out.Committed:
		head := out.Hash
		if out.Subject != "" {
			head += ` "` + out.Subject + `"`
		}
		return fmt.Sprintf(
			"The user ran /commit — a one-off task outside this conversation — and it committed the working tree as %s. Git state you read earlier in this conversation is stale; read `git show --stat HEAD` if you need the contents.",
			head)
	case stopped:
		return ""
	}
	return "The user ran /commit — a one-off task outside this conversation — and it ended without a new commit (nothing to commit, or it failed). Read `git status` and `git log -1` before assuming anything was committed."
}
