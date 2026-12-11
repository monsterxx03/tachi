package agent

import (
	"context"
	"fmt"
	"strings"

	"github.com/monsterxx03/tachi/agent/commands"
	"github.com/monsterxx03/tachi/llm"
)

// CompactStrategy generates a conversational summary from the given messages.
//
// The agent loop calls this during auto-compact to replace the growing
// conversation history with a compressed summary. Separating the strategy
// from doCompact lets tests inject a fake that returns a fixed summary
// without needing a real LLM provider.
type CompactStrategy interface {
	// Compact produces a summary of the conversation history.
	Compact(ctx context.Context, messages []llm.Message, maxTokens int) (string, error)
}

// cacheAwareCompactStrategy is the optional extended interface implemented by
// llmCompactStrategy so auto-compaction can send the SAME tools prefix and
// request options as the live conversation turn (hitting provider prefix cache
// on tools -> system -> messages instead of invalidating the full window).
type cacheAwareCompactStrategy interface {
	CompactWithPrefix(ctx context.Context, messages []llm.Message, llmTools []llm.Tool, opts llm.ChatOptions) (string, error)
}

// llmCompactStrategy is the production implementation that calls the LLM
// provider to generate a summary.
type llmCompactStrategy struct {
	provider llm.Provider
}

func (s *llmCompactStrategy) Compact(ctx context.Context, messages []llm.Message, maxTokens int) (string, error) {
	return s.CompactWithPrefix(ctx, messages, nil, llm.ChatOptions{MaxTokens: maxTokens})
}

func (s *llmCompactStrategy) CompactWithPrefix(ctx context.Context, messages []llm.Message, llmTools []llm.Tool, opts llm.ChatOptions) (string, error) {
	compactPrompt := commands.BuildCompactInstruction()
	compactMsgs := make([]llm.Message, len(messages), len(messages)+1)
	copy(compactMsgs, messages)
	compactMsgs = append(compactMsgs, llm.Message{Role: "user", Content: compactPrompt})

	// Usage billing: /compact and auto-compact summaries are direct
	// CreateChat calls — tag the kind. Session anchoring is provided by the
	// caller (doCompact sets llm.WithSessionID on the compact context).
	ctx = llm.WithUsageKind(ctx, llm.UsageKindCompact)

	resp, err := s.provider.CreateChat(ctx, compactMsgs, llmTools, opts)
	if err != nil {
		return "", fmt.Errorf("compact LLM call: %w", err)
	}

	// Safeguard: keeping llmTools on the wire preserves the provider prefix cache,
	// but if a model ignores the no-tool prompt and returns tool calls with empty
	// summary text, fall back to a tool-less call so compaction never returns "".
	if strings.TrimSpace(resp.Content) == "" && len(resp.ToolCalls) > 0 && len(llmTools) > 0 {
		resp, err = s.provider.CreateChat(ctx, compactMsgs, nil, opts)
		if err != nil {
			return "", fmt.Errorf("compact LLM call (no-tools fallback): %w", err)
		}
	}
	return resp.Content, nil
}
