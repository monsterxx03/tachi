package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/monsterxx03/tachi/agent/memory"
)

// Tool name constant for the MemoryRecall tool.
const ToolNameMemoryRecall = "MemoryRecall"

// MemoryRecallTool implements Leg 3 of the memory layer:
//   - Expand specific archive entries by ID from the thin memory catalog (ids=["#p1", "#g2"])
//   - Search the full long-term archive by short keywords (source="archive", query=...)
//   - Search past conversation transcripts (source="sessions", query=..., days=...)
type MemoryRecallTool struct {
	backend memory.Backend
	onShown func(ctx context.Context, ids []string)
}

// NewMemoryRecallTool creates a MemoryRecallTool backed by backend.
// onShown is an optional callback invoked with expanded IDs so the reminder
// skips re-injecting them in later turns of the same session.
func NewMemoryRecallTool(backend memory.Backend, onShown ...func(ctx context.Context, ids []string)) *MemoryRecallTool {
	var cb func(context.Context, []string)
	if len(onShown) > 0 {
		cb = onShown[0]
	}
	return &MemoryRecallTool{backend: backend, onShown: cb}
}

func (t *MemoryRecallTool) Name() string { return ToolNameMemoryRecall }

func (t *MemoryRecallTool) Description() string {
	return "Read stored long-term memories or search past conversations. " +
		"Prefer ids=[\"#p1\", \"#g2\"] to expand entries seen in the memory archive directory; " +
		"use query with source=\"archive\" to search older unlisted archive entries; " +
		"use source=\"sessions\" when the user asks what was discussed recently or earlier."
}

func (t *MemoryRecallTool) Properties() map[string]PropertySchema {
	return map[string]PropertySchema{
		"ids": {
			Type:        "array",
			Description: "Archive IDs from the memory directory to expand in one call (e.g. [\"#p1\", \"#g3\"]).",
			Items:       map[string]string{"type": "string"},
		},
		"query": {
			Type:        "string",
			Description: "Short keywords to search the archive (when ids is omitted) or past conversations (optional when source=\"sessions\" to list recent chats).",
		},
		"source": {
			Type:        "string",
			Description: `"archive" (default) searches curated long-term memories; "sessions" searches past conversation transcripts.`,
			Enum:        []string{"archive", "sessions"},
		},
		"days": {
			Type:        "integer",
			Description: "Optional lookback window in days when source=\"sessions\" (e.g. 7 for the past week).",
			Minimum:     new(1.0),
			Maximum:     new(365.0),
		},
		"limit": {
			Type:        "integer",
			Description: "Maximum number of results to return (default 5, max 20).",
			Minimum:     new(1.0),
			Maximum:     new(20.0),
			Default:     5,
		},
	}
}

func (t *MemoryRecallTool) Required() []string { return nil }
func (t *MemoryRecallTool) Parallel() bool     { return true }

func (t *MemoryRecallTool) ExecuteContext(ctx context.Context, args string) (string, error) {
	var params struct {
		IDs    []string `json:"ids"`
		Query  string   `json:"query"`
		Source string   `json:"source"`
		Days   int      `json:"days"`
		Limit  int      `json:"limit"`
	}
	if err := json.Unmarshal([]byte(args), &params); err != nil {
		return "", fmt.Errorf("invalid arguments: %w", err)
	}
	if t.backend == nil {
		return "", fmt.Errorf("memory backend not configured")
	}

	limit := params.Limit
	if limit <= 0 {
		limit = memory.DefaultSearchLimit
	}
	if limit > memory.MaxSearchLimit {
		limit = memory.MaxSearchLimit
	}

	source := strings.ToLower(strings.TrimSpace(params.Source))
	if source == "" {
		source = "archive"
	}

	// Mode 1: search past conversations.
	if source == "sessions" {
		hits, err := t.backend.SearchSessions(ctx, strings.TrimSpace(params.Query), params.Days, limit)
		if err != nil {
			return "", fmt.Errorf("failed to search past sessions: %w", err)
		}
		if len(hits) == 0 {
			return "No matching past conversations found.", nil
		}
		var sb strings.Builder
		fmt.Fprintf(&sb, "Found %d past conversation(s):\n\n", len(hits))
		for i, h := range hits {
			title := h.Title
			if title == "" {
				title = "(untitled)"
			}
			fmt.Fprintf(&sb, "%d. [%s] %s (%s)\n", i+1, h.SessionID, title, h.UpdatedAt.Format("2006-01-02 15:04"))
			for _, snip := range h.Snippets {
				fmt.Fprintf(&sb, "   - %s\n", snip)
			}
		}
		return sb.String(), nil
	}

	// Mode 2: expand by IDs (preferred).
	var entries []memory.Entry
	var err error
	if len(params.IDs) > 0 {
		entries, err = t.backend.GetByIDs(ctx, params.IDs)
		if err != nil {
			return "", fmt.Errorf("failed to get memories by ID: %w", err)
		}
	} else if q := strings.TrimSpace(params.Query); q != "" {
		// Mode 3: search full archive.
		entries, err = t.backend.SearchArchive(ctx, q, limit)
		if err != nil {
			return "", fmt.Errorf("failed to search archive: %w", err)
		}
	} else {
		return "", fmt.Errorf("provide ids, query, or source=\"sessions\"")
	}

	if len(entries) == 0 {
		return "No matching memories found.", nil
	}

	hitIDs := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.ID != "" {
			hitIDs = append(hitIDs, e.ID)
		}
	}
	if len(hitIDs) > 0 {
		_ = t.backend.RecordHits(ctx, hitIDs)
		if t.onShown != nil {
			t.onShown(ctx, hitIDs)
		}
	}

	var sb strings.Builder
	fmt.Fprintf(&sb, "Found %d memor(y/ies):\n\n", len(entries))
	for _, e := range entries {
		age := memory.RelativeAge(e.Timestamp)
		fmt.Fprintf(&sb, "### %s %s (%s, %s)\n", e.ID, e.Title, e.Domain, strings.TrimSpace(age))
		if len(e.Triggers) > 0 {
			fmt.Fprintf(&sb, "Triggers: %s\n", strings.Join(e.Triggers, ", "))
		}
		sb.WriteString(e.Content)
		sb.WriteString("\n\n")
	}
	return sb.String(), nil
}
