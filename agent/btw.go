package agent

import (
	"context"

	"github.com/monsterxx03/tachi/agent/tools"
	"github.com/monsterxx03/tachi/llm"
)

// BtwToolNames are the tools a /btw side question may use.
//
// Write and Edit are deliberately absent, and not because a side question is pure: a question
// like "why does this test fail now" is worth asking precisely because Bash can run it. What is
// withheld is the DECLARED intent to change the workspace — a typed edit is a different act from
// asking what something means, and a question must not quietly rewrite a file.
var BtwToolNames = []string{
	tools.ToolNameRead,
	tools.ToolNameGlob,
	tools.ToolNameGrep,
	tools.ToolNameBash,
}

// btwMaxIterations caps a side question's tool rounds. It is a guard, not a budget: a question
// that needs this many rounds is one the main conversation should have asked.
const btwMaxIterations = 12

// btwSystemPromptSuffix tells the model what kind of answer this is. It is appended to the
// caller's own system prompt rather than replacing it, so the side question sees the same tool
// contract and conventions as the conversation it is about — and it is written in the same
// language as the rest of the system prompt, so the two never read as one pasted paragraph.
const btwSystemPromptSuffix = "\n\n## Side question (/btw)\n" +
	"This is a side question about the conversation above: a note beside it, not a turn in it. " +
	"The answer is shown to the user and is not added to the history, so the conversation will " +
	"not remember it and a later follow-up will not refer back to it.\n" +
	"Use the tools to check facts if the question needs it (read files, search code, run a " +
	"command), but do not modify the workspace while answering. Be brief and direct: answer " +
	"what was asked, without restating the context or suggesting what to do next."

// RunBtwStream answers a side question about the current conversation.
//
// It runs on a fork, which is what makes it a note rather than a turn: the child has no session
// manager, so nothing it does can reach the session file, the run state, the checkpoints or the
// turn notifications. history is only the request prefix — the conversation itself is untouched.
//
// The returned channel is the run's own event stream. Callers must drain it; the fork is closed
// when the stream ends, so a caller that walks away leaks the child's resources.
func (a *AIAgent) RunBtwStream(ctx context.Context, question string, history []llm.Message, systemPrompt string) <-chan AgentEvent {
	forked := a.Fork(ForkConfig{
		Provider:      a.Provider(),
		MaxIterations: btwMaxIterations,
		AllowedTools:  BtwToolNames,
		NoMCP:         true,
		Logger:        a.Logger(),
	})
	child := forked.Agent()
	a.acp.mu.Lock()
	override := a.acp.override
	a.acp.mu.Unlock()
	if override != nil {
		child.acp.mu.Lock()
		child.acp.override = override
		child.acp.mu.Unlock()
	}

	// The suffix has to reach the model whichever way the system prompt travels: a fresh
	// conversation gets it through the systemPrompt argument, while a history that already
	// opens with a system message (the TUI's m.history does) keeps THAT one and would silently
	// drop the argument. So the history is copied and its own system message extended — the
	// caller's slice is never touched.
	history = append([]llm.Message(nil), history...)
	if len(history) > 0 && history[0].Role == "system" {
		history[0].Content += btwSystemPromptSuffix
		systemPrompt = ""
	}

	out := make(chan AgentEvent, 64)
	go func() {
		defer close(out)
		// Deferred here, not when the caller stops reading — the fork's resources belong to the
		// run, and the run ends when its stream closes.
		defer forked.Close()
		src := child.RunOneOffStream(ctx, nil, systemPrompt+btwSystemPromptSuffix, question,
			llm.ChatOptions{}, WithInitialHistory(history),
			withACPInstruction(btwSystemPromptSuffix), withACPReadOnly(), withACPNoMCP())
		for ev := range src {
			out <- ev
		}
	}()
	return out
}
