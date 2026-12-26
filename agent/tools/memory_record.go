package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/monsterxx03/tachi/agent/memory"
)

// Tool name constant for the RecordMemory tool.
const ToolNameRecordMemory = "RecordMemory"

// MemoryRecorder handles immediate add/update/delete mutations on profile.md
// or memories.json (taking effect on the very next turn).
type MemoryRecorder interface {
	MutateMemory(ctx context.Context, req memory.MutateRequest) (*memory.MutateResult, error)
}

// RecordMemoryTool lets the LLM immediately add, update, or delete items in
// the always-on profile or the curated archive.
type RecordMemoryTool struct {
	recorder MemoryRecorder
}

// NewRecordMemoryTool creates a RecordMemoryTool backed by recorder.
func NewRecordMemoryTool(recorder MemoryRecorder) *RecordMemoryTool {
	return &RecordMemoryTool{recorder: recorder}
}

func (t *RecordMemoryTool) Name() string { return ToolNameRecordMemory }

func (t *RecordMemoryTool) Description() string {
	return "Add, update, or delete persistent memories immediately. " +
		"Use target=\"profile\" for short always-on user habits/preferences (scope=\"global\") or ironclad repo rules (scope=\"project\"). " +
		"Use target=\"archive\" for durable decisions (with reasons), recurring pitfalls, or lasting background facts. " +
		"Never store daily progress logs, uncommitted change lists, or secrets/passwords/tokens."
}

func (t *RecordMemoryTool) Properties() map[string]PropertySchema {
	return map[string]PropertySchema{
		"action": {
			Type:        "string",
			Description: `"add" (default) to save a new item; "update" to overwrite an existing item; "delete" to forget/remove an item.`,
			Enum:        []string{"add", "update", "delete"},
		},
		"target": {
			Type:        "string",
			Description: `"profile" for always-on preferences/rules (1 line); "archive" (default) for curated durable facts (1-3 sentences).`,
			Enum:        []string{"profile", "archive"},
		},
		"scope": {
			Type:        "string",
			Description: `"global" for user-wide preferences/facts (MUST use "global" for personal habits); "project" for repository-specific rules/facts. Omit to auto-select.`,
			Enum:        []string{"global", "project"},
		},
		"id": {
			Type:        "string",
			Description: `Archive entry ID (e.g. "#p3", "#g1") when action is "update" or "delete" on target="archive".`,
		},
		"match": {
			Type:        "string",
			Description: `Substring matching the existing bullet to change when action is "update" or "delete" on target="profile".`,
		},
		"title": {
			Type:        "string",
			Description: `Short, plain title shown in the archive directory (for target="archive").`,
		},
		"content": {
			Type:        "string",
			Description: "Clear, self-contained statement (1 line for profile; 1-3 sentences for archive). Required for add/update.",
		},
		"triggers": {
			Type:        "array",
			Description: `Bilingual distinctive trigger words/phrases (Chinese + English synonyms/abbreviations, no generic words like "code" or "file") for instant matching on target="archive".`,
			Items:       map[string]string{"type": "string"},
		},
		"tags": {
			Type:        "array",
			Description: "Alias for triggers (kept for compatibility).",
			Items:       map[string]string{"type": "string"},
		},
	}
}

func (t *RecordMemoryTool) Required() []string { return nil }
func (t *RecordMemoryTool) Parallel() bool     { return true }

func (t *RecordMemoryTool) ExecuteContext(ctx context.Context, args string) (string, error) {
	var params struct {
		Action   string   `json:"action"`
		Target   string   `json:"target"`
		Scope    string   `json:"scope"`
		ID       string   `json:"id"`
		Match    string   `json:"match"`
		Title    string   `json:"title"`
		Content  string   `json:"content"`
		Triggers []string `json:"triggers"`
		Tags     []string `json:"tags"`
	}
	if err := json.Unmarshal([]byte(args), &params); err != nil {
		return "", fmt.Errorf("invalid arguments: %w", err)
	}
	if t.recorder == nil {
		return "", fmt.Errorf("memory recorder not available")
	}

	action, err := memory.ParseMutationAction(params.Action)
	if err != nil {
		return "", err
	}
	target, err := memory.ParseTargetKind(params.Target)
	if err != nil {
		return "", err
	}
	scope, err := memory.ParseStoreScope(params.Scope)
	if err != nil {
		return "", err
	}

	triggers := params.Triggers
	if len(triggers) == 0 && len(params.Tags) > 0 {
		triggers = params.Tags
	}

	// Validate required fields per action/target.
	switch action {
	case memory.ActionAdd:
		if strings.TrimSpace(params.Content) == "" {
			return "", fmt.Errorf("content is required for action=add")
		}
	case memory.ActionUpdate:
		if strings.TrimSpace(params.Content) == "" && strings.TrimSpace(params.Title) == "" && len(triggers) == 0 {
			return "", fmt.Errorf("content, title, or triggers is required for action=update")
		}
		if target == memory.TargetArchive && strings.TrimSpace(params.ID) == "" {
			return "", fmt.Errorf("id is required when updating an archive entry")
		}
	case memory.ActionDelete:
		if target == memory.TargetArchive && strings.TrimSpace(params.ID) == "" {
			return "", fmt.Errorf("id is required when deleting an archive entry")
		}
		if target == memory.TargetProfile && strings.TrimSpace(params.Match) == "" && strings.TrimSpace(params.Content) == "" {
			return "", fmt.Errorf("match (or content) is required when deleting a profile entry")
		}
	}

	res, err := t.recorder.MutateMemory(ctx, memory.MutateRequest{
		Action:   action,
		Target:   target,
		Scope:    scope,
		ID:       params.ID,
		Match:    params.Match,
		Title:    params.Title,
		Content:  params.Content,
		Triggers: triggers,
	})
	if err != nil {
		return "", fmt.Errorf("failed to update memory: %w", err)
	}

	out := struct {
		Success bool   `json:"success"`
		Action  string `json:"action"`
		Target  string `json:"target"`
		Domain  string `json:"domain"`
		ID      string `json:"id,omitempty"`
		Message string `json:"message"`
	}{
		Success: true,
		Action:  string(res.Action),
		Target:  string(res.Target),
		Domain:  res.Domain,
		ID:      res.ID,
		Message: res.Message,
	}
	b, err := json.Marshal(out)
	if err != nil {
		return "", fmt.Errorf("failed to marshal result: %w", err)
	}
	return string(b), nil
}
