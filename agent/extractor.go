package agent

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/monsterxx03/tachi/config"
	"github.com/monsterxx03/tachi/llm"
	"github.com/monsterxx03/tachi/pkg/logger"
	"github.com/monsterxx03/tachi/pkg/strutil"
)

const keywordExtractionPrompt = "Extract 3-5 core search keywords from the user query, one per line. " +
	"For conceptual terms, include both Chinese and English forms on separate lines (e.g. \"数据库连接池\" and \"database connection pool\"). " +
	"Keep code identifiers, error codes, and proper nouns as-is (do not invent literal translations). " +
	"Short phrases only (1-3 words, no full sentences). No numbering, bullets, or explanations."

// LLMKeywordExtractor uses an LLM to extract search keywords from a user query.
// It is injected into TopicBackend to improve text-based recall quality
// by converting natural-language queries into targeted keywords for ripgrep.
type LLMKeywordExtractor struct {
	provider llm.Provider
	model    string
	timeout  time.Duration
	logger   *logger.Logger
	// sessionID returns the current session ID for usage-ledger anchoring
	// ("" when session-less). Injected by the agent; nil disables anchoring.
	sessionID func() string
}

// maxKeywordExtractionTimeout bounds the extraction call even when memory.keyword_timeout
// asks for more: extraction is best-effort, and a provider that takes 15 seconds to name five
// keywords has already cost the user more than the keywords are worth.
const maxKeywordExtractionTimeout = 15 * time.Second

// defaultKeywordExtractionTimeout is the budget when memory.keyword_timeout is unset. It has
// to clear the model's own latency, not just the network's: the chat model answers this prompt
// in several seconds, so a shorter cap returns nothing while the turn has already paid the wait.
const defaultKeywordExtractionTimeout = 8 * time.Second

// keywordExtractionBudget resolves the extractor's per-call budget from memory.*.
//
// Two bounds meet here: memory.keyword_timeout, and memory.timeout — the deadline Recall
// itself runs under, since extraction happens inside it. A budget above the recall deadline
// can only ever be cut short by the parent context, and the log would then blame the keyword
// call for a timeout the user set for something else.
func keywordExtractionBudget(mem config.MemoryConfig) time.Duration {
	budget := mem.KeywordTimeout
	if budget <= 0 {
		budget = defaultKeywordExtractionTimeout
	}
	if mem.Timeout > 0 && budget > mem.Timeout {
		budget = mem.Timeout
	}
	return budget
}

// NewLLMKeywordExtractor creates an extractor backed by an LLM provider.
// timeout is the per-call budget; zero means defaultKeywordExtractionTimeout,
// and anything above maxKeywordExtractionTimeout is clamped to it.
func NewLLMKeywordExtractor(provider llm.Provider, model string, timeout time.Duration, l *logger.Logger) *LLMKeywordExtractor {
	if timeout <= 0 {
		timeout = defaultKeywordExtractionTimeout
	}
	if timeout > maxKeywordExtractionTimeout {
		timeout = maxKeywordExtractionTimeout
	}
	return &LLMKeywordExtractor{
		provider: provider,
		model:    model,
		timeout:  timeout,
		logger:   l,
	}
}

// SetSessionIDResolver injects a session-ID provider used to anchor keyword
// extraction calls in the usage ledger to the current session.
func (e *LLMKeywordExtractor) SetSessionIDResolver(fn func() string) {
	e.sessionID = fn
}

// ExtractKeywords calls the LLM to extract 3-5 search keywords from the query.
// Returns an error if the LLM call fails, times out, or returns no keywords.
// The caller (TopicBackend.Recall) falls back to the raw query on error.
func (e *LLMKeywordExtractor) ExtractKeywords(ctx context.Context, query string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, e.timeout)
	defer cancel()

	// Usage billing: tag the kind and anchor to the current session so
	// keyword extraction costs land in the session's ledger rows.
	ctx = llm.WithUsageKind(ctx, llm.UsageKindKeyword)
	if e.sessionID != nil {
		if sid := e.sessionID(); sid != "" {
			ctx = llm.WithSessionID(ctx, sid)
		}
	}

	messages := []llm.Message{
		{Role: "system", Content: keywordExtractionPrompt},
		{Role: "user", Content: query},
	}

	resp, err := e.provider.CreateChat(ctx, messages, nil, llm.ChatOptions{
		MaxTokens: 256,
		Thinking:  new(false),
	})
	if err != nil {
		return nil, fmt.Errorf("keyword extraction LLM call: %w", err)
	}

	e.logger.Debug(ctx, "LLM raw response", "content", resp.Content)

	keywords := parseKeywordResponse(resp.Content)
	if len(keywords) == 0 {
		return nil, fmt.Errorf("no keywords extracted from LLM response")
	}

	return keywords, nil
}

// stripListPrefix removes bullet or numbered list prefixes ("- ", "* ", "• ",
// "1. ", "2) ") without stripping leading digits that belong to the keyword
// itself (e.g. "404 error", "502 bad gateway", "2FA").
func stripListPrefix(s string) string {
	s = strings.TrimSpace(s)
	// Strip bullet markers followed by optional space.
	s = strings.TrimLeft(s, "-*•# \t")
	// Strip numbered list marker: one or more ASCII digits followed by '.' or ')'.
	i := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	if i > 0 && i < len(s) && (s[i] == '.' || s[i] == ')') {
		s = s[i+1:]
	}
	return strings.TrimSpace(s)
}

// parseKeywordResponse splits the LLM response into individual keywords.
// Handles common LLM formatting artifacts: numbered lists, bullet points,
// and explanatory prose.
func parseKeywordResponse(content string) []string {
	var keywords []string
	for _, line := range strutil.SplitBy(content, "\n") {
		line = stripListPrefix(line)
		if line == "" {
			continue
		}
		// Reject lines that look like natural-language explanations (rune count,
		// not bytes, so Chinese phrases up to 40 chars are not dropped at 17 chars).
		if utf8.RuneCountInString(line) > 40 {
			continue
		}
		// Reject lines that are meta-commentary about keywords.
		if strings.HasPrefix(strings.ToLower(line), "keywords") ||
			strings.HasPrefix(strings.ToLower(line), "keyword") {
			continue
		}
		keywords = append(keywords, line)
	}
	return keywords
}
