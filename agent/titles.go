package agent

import (
	"context"
	"strings"

	"github.com/monsterxx03/tachi/llm"
	"github.com/monsterxx03/tachi/session"
)

// titleSystemPrompt is the one prompt behind every LLM-written title: the
// session title the agent loop asks for, and a channel conversation's title
// (a Wave topic, via channel.TitleGeneratorChannel). Callers differ only in
// the source text they hand over.
const titleSystemPrompt = "Generate a concise title for a conversation starting with this user message, matching the message's language (up to 10 CJK characters, or up to 5 words in English/other languages). Output only the title — no quotes, trailing punctuation, or explanation."

// titleMaxTokens bounds the title call. A title is a handful of characters;
// the cap only keeps a chatty model from streaming an essay back.
const titleMaxTokens = 64

// GenerateTitle asks p to name the conversation that starts with source, and
// returns the answer trimmed and capped like any session title.
//
// An empty answer comes back as ("", nil) rather than an error: callers own
// their fallback, and what a good fallback looks like differs (the agent loop
// truncates the first user message; a channel may have its own rule).
//
// sessionID, when non-empty, anchors the usage row to a session — a channel
// generating a title before any session exists passes "".
func GenerateTitle(ctx context.Context, p llm.Provider, source, sessionID string) (string, error) {
	// Usage billing: title generation is a direct CreateChat call — tag the
	// kind so ledger rows are grouped under title.
	ctx = llm.WithUsageKind(ctx, llm.UsageKindTitle)

	thinkingDisabled := false
	resp, err := p.CreateChat(ctx,
		[]llm.Message{
			{Role: "system", Content: titleSystemPrompt},
			{Role: "user", Content: source},
		},
		nil,
		llm.ChatOptions{MaxTokens: titleMaxTokens, Thinking: &thinkingDisabled, SessionID: sessionID},
	)
	if err != nil {
		return "", err
	}
	return session.ExtractTitle(strings.TrimSpace(resp.Content)), nil
}
