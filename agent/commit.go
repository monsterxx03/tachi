package agent

import (
	"context"
	"fmt"
	"strings"

	cmds "github.com/monsterxx03/tachi/agent/commands"
	"github.com/monsterxx03/tachi/agent/tools"
	"github.com/monsterxx03/tachi/agent/wdctx"
	"github.com/monsterxx03/tachi/config"
	"github.com/monsterxx03/tachi/llm"
	"github.com/monsterxx03/tachi/pkg/shutil"
)

// CommitRoot is one workspace root a /commit run covers; see cmds.CommitRoot.
type CommitRoot = cmds.CommitRoot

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
// The run covers the single root the context names (wdctx.Dir); use
// RunCommitOneOffRoots for an explicit root set (multi-root sessions).
//
// The run never enters the conversation, so the conversation would otherwise never learn what it
// did to git; it leaves a note for the next turn instead (see commitNotice).
func (a *AIAgent) RunCommitOneOff(ctx context.Context, systemPrompt, sessionID string, maxTokens int, userPrompt string) <-chan AgentEvent {
	return a.RunCommitOneOffRoots(ctx, systemPrompt, sessionID, maxTokens, userPrompt, nil)
}

// RunCommitOneOffRoots is RunCommitOneOff over an explicit set of workspace
// roots — a multi-root session where the user chose which roots to commit.
// The prompt names each directory and every git call goes through
// `git -C <dir>`, because the run's working directory is the primary root and
// need not be one of the chosen roots. roots nil or empty keeps the single-root
// default (the context's wdctx.Dir and the plain CommitUserPrompt).
func (a *AIAgent) RunCommitOneOffRoots(ctx context.Context, systemPrompt, sessionID string, maxTokens int, userPrompt string, roots []CommitRoot) <-chan AgentEvent {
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
	prompt := userPrompt
	switch {
	case prompt != "":
	case len(roots) > 0:
		prompt = cmds.CommitUserPromptForRoots(model, roots)
	default:
		prompt = cmds.CommitUserPrompt(model)
	}
	// HEAD before the run, read now rather than inside the run: the comparison is what tells
	// "committed" from "ended without committing", and a run that fails early would never reach
	// its own first write.
	targets := roots
	if len(targets) == 0 {
		targets = []CommitRoot{{Dir: wdctx.Dir(ctx)}}
	}
	baseline := ReadCommitBaseline(ctx, targets)

	stream := a.RunOneOffStream(ctx, commitProvider, systemPrompt, prompt, opts,
		WithToolSet(tools.ToolNameBash),
		WithOneOffMeta(&OneOffMeta{Kind: llm.UsageKindCommit, SessionID: sessionID}))
	return a.announceCommit(ctx, baseline, stream)
}

// announceCommit relays a commit run's events unchanged and, once the run is over, leaves the
// conversation a note about what it did to git.
//
// The note is left before the channel closes, so a caller that reacts to the end of the run by
// starting the next turn cannot miss it.
func (a *AIAgent) announceCommit(ctx context.Context, baseline CommitBaseline, stream <-chan AgentEvent) <-chan AgentEvent {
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
		if note := commitNotice(ctx, baseline, stopped); note != "" {
			a.notices.Add(a.logicalConversation(), note)
		}
	}()
	return out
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

// CommitBaseline is the git HEAD of every workspace root a /commit run is about,
// read BEFORE the run starts. Read it before, compare after the stream closes
// with Outcome: "HEAD moved" is the only proof that a commit exists, and the
// note for the next turn and the desktop's transcript line both read it here.
type CommitBaseline struct {
	roots   []CommitRoot
	head    []string // per root; meaningful only where tracked[i]
	tracked []bool
}

// ReadCommitBaseline records each root's HEAD. A root that is not a repository
// (or when git is missing) is simply not tracked — it has no commit story.
func ReadCommitBaseline(ctx context.Context, roots []CommitRoot) CommitBaseline {
	b := CommitBaseline{
		roots:   append([]CommitRoot(nil), roots...),
		head:    make([]string, len(roots)),
		tracked: make([]bool, len(roots)),
	}
	for i, r := range roots {
		b.head[i], _, b.tracked[i] = shutil.GitHead(ctx, r.Dir)
	}
	return b
}

// RootCommitOutcome is what a /commit run left in one workspace root.
// Label names the root the way the picker does ("主目录" or an additional
// root's label); Hash is that root's current HEAD either way.
type RootCommitOutcome struct {
	Label     string `json:"label"`
	Committed bool   `json:"committed"`
	Hash      string `json:"hash,omitempty"`
	Subject   string `json:"subject,omitempty"`
}

// CommitOutcome is what a /commit run left in the repository. It is read from git, never from
// the model's words: "HEAD moved" is the only thing that says a commit exists, and its hash
// plus subject is the one thing worth naming.
//
// For a single-root run the flat fields say it all. For a multi-root run Roots carries each
// root's own result (in selection order, untracked roots omitted) and the flat fields mirror
// the first commit — Committed is true when any root got one.
type CommitOutcome struct {
	Committed bool                `json:"committed"`
	Hash      string              `json:"hash,omitempty"`
	Subject   string              `json:"subject,omitempty"`
	Roots     []RootCommitOutcome `json:"roots,omitempty"`
}

// Outcome reads every tracked root's HEAD now and compares it with the baseline.
// ok is false when not one root was a repository.
func (b CommitBaseline) Outcome(ctx context.Context) (*CommitOutcome, bool) {
	var per []RootCommitOutcome
	anyTracked := false
	for i, r := range b.roots {
		if !b.tracked[i] {
			continue
		}
		anyTracked = true
		head, subject, ok := shutil.GitHead(ctx, r.Dir)
		if !ok {
			continue
		}
		label := r.Label
		if label == "" {
			label = r.Dir
		}
		per = append(per, RootCommitOutcome{
			Label:     label,
			Committed: head != b.head[i],
			Hash:      head,
			Subject:   subject,
		})
	}
	if !anyTracked || len(per) == 0 {
		return nil, false
	}
	out := &CommitOutcome{}
	if len(b.roots) > 1 {
		out.Roots = per
	}
	for _, r := range per {
		if r.Committed {
			out.Committed = true
			if out.Hash == "" {
				out.Hash, out.Subject = r.Hash, r.Subject
			}
		}
	}
	if len(b.roots) == 1 && len(per) == 1 {
		out.Hash, out.Subject = per[0].Hash, per[0].Subject
	}
	return out, true
}

// commitNotice is what the conversation is told about a finished commit run, or "" when there is
// nothing worth a turn's tokens.
//
// It reads git, not the event stream, for whether a commit happened: an exit status says the run
// ended, while "HEAD moved" says a commit exists — and the hash plus subject is the one thing the
// agent needs to name it in a later turn. A run the user stopped on purpose stays silent unless
// it did commit: the stop was their own action, and there is nothing to report (the same rule the
// background-task queue follows).
func commitNotice(ctx context.Context, baseline CommitBaseline, stopped bool) string {
	out, ok := baseline.Outcome(ctx)
	switch {
	case !ok:
		return "" // not a repository (or git missing): there is no commit story to tell
	case out.Committed:
		if len(out.Roots) > 1 {
			var committed, unchanged []string
			for _, r := range out.Roots {
				if r.Committed {
					entry := r.Label + " as " + r.Hash
					if r.Subject != "" {
						entry += ` "` + r.Subject + `"`
					}
					committed = append(committed, entry)
				} else {
					unchanged = append(unchanged, r.Label)
				}
			}
			msg := fmt.Sprintf(
				"The user ran /commit — a one-off task outside this conversation — and it committed %d workspaces: %s.",
				len(committed), strings.Join(committed, "; "))
			if len(unchanged) > 0 {
				msg += " No new commit in: " + strings.Join(unchanged, ", ") + "."
			}
			return msg + " Git state you read earlier in this conversation is stale; read `git show --stat HEAD` in each workspace if you need the contents."
		}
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
