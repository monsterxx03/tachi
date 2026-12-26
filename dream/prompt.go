package dream

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/monsterxx03/tachi/agent/memory"
	"github.com/monsterxx03/tachi/pkg/strutil"
	"github.com/monsterxx03/tachi/session"
)

// SessionSummary is a pre-filtered session ready for dream consumption.
type SessionSummary struct {
	ID       string
	Title    string
	Messages []MessagePair
}

// MessagePair is one user + final assistant exchange.
type MessagePair struct {
	User      string
	Assistant string
	Timestamp time.Time
}

// ConsolidationOutput is the structured JSON returned by both Dream and Migration.
type ConsolidationOutput struct {
	GlobalOps  []memory.Op `json:"global_ops"`
	ProjectOps []memory.Op `json:"project_ops"`
	Summary    string      `json:"summary"`
}

const dreamSystemPrompt = `You are Tachi's background memory janitor. Your job is to keep memory small, accurate, and useful — NOT to write a daily work diary.

## What to Keep vs Discard

ONLY store three kinds of durable knowledge:
1. User preferences, communication style, recurring habits, and personal environment -> ALWAYS route to global_ops (target: "profile" for short always-on habits; target: "archive" for detailed background).
2. Ironclad repository conventions, constraints, and red lines -> project_ops (target: "profile", 1 short line each; keep <= 20 lines total).
3. Durable decisions (with WHY), recurring pitfalls, and lasting architecture constraints -> archive (target: "archive", 1-3 concise sentences).

STRICTLY DISCARD:
- Daily progress logs ("today we built X", "uncommitted changes", "fixed 3 bugs")
- Ephemeral debugging traces or one-off task status
- Information that already lives accurately in git history or source code
- Any secrets, passwords, API keys, or tokens

## Rules for Operations

- Prefer UPDATING an existing entry (action: "update" with its id) over adding a second conflicting entry.
- DELETE (action: "delete") stale or superseded archive entries (especially unhit entries marked stale below) when they are no longer useful.
- If a user personal preference is sitting in the project profile/archive, DELETE it from project_ops and ADD it to global_ops.
- For archive entries: write a clear, plain title (<= 40 chars) and 3-8 distinctive bilingual triggers (Chinese + English synonyms/abbreviations; NEVER generic words like "代码", "文件", "问题", "code", "file", "bug", "config").
- If there is nothing durable worth changing, return empty arrays.

## Output Format

Return ONLY valid JSON (no markdown fences, no commentary):
{
  "global_ops": [
    {"action": "add|update|delete", "target": "profile|archive", "id": "#g1", "match": "substring for profile update/delete", "title": "...", "content": "...", "triggers": ["中文词", "english"]}
  ],
  "project_ops": [
    {"action": "add|update|delete", "target": "profile|archive", "id": "#p1", "match": "substring for profile update/delete", "title": "...", "content": "...", "triggers": ["中文词", "english"]}
  ],
  "summary": "brief one-line summary"
}`

const migrateSystemPrompt = `You are performing a ONE-TIME deep cleaning migration from Tachi's legacy memory files (which accumulated hundreds of verbose daily logs) into the new lean memory layer.

## Strict Cleaning Rules

Be AGGRESSIVE about discarding noise:
- DISCARD: daily progress summaries, "uncommitted changes", commit hashes, one-off bugfix logs, temporary TODO lists, superseded old facts, and module implementation details that belong in code/docs.
- KEEP in global_ops (target: "profile", <= 20 concise bullets): the user's personal habits, communication preferences, commit/workflow rules, personal facts. Even if they were stored inside a project's legacy files, MOVE them to global_ops!
- KEEP in project_ops (target: "profile", <= 20 concise bullets): ironclad repository rules, build/deploy red lines, hard invariants.
- KEEP in archive (target: "archive"): ONLY durable design decisions (with WHY), recurring environment pitfalls, and lasting operational facts (target ~10-40 crisp entries, NOT hundreds).
- Deduplicate against the already-migrated entries shown below — update existing entries instead of adding duplicates.
- Give every archive entry a plain short title and 3-8 distinctive bilingual triggers (Chinese + English; NO generic words like "code", "file", "bug", "代码", "问题").
- Never store secrets, passwords, or API tokens.

## Output Format

Return ONLY valid JSON (no markdown fences, no commentary):
{
  "global_ops": [
    {"action": "add|update|delete", "target": "profile|archive", "id": "#g1", "match": "...", "title": "...", "content": "...", "triggers": ["..."]}
  ],
  "project_ops": [
    {"action": "add|update|delete", "target": "profile|archive", "id": "#p1", "match": "...", "title": "...", "content": "...", "triggers": ["..."]}
  ],
  "summary": "brief one-line summary of what was kept vs discarded"
}`

// BuildDreamPrompts creates the system and user prompts for incremental Dream consolidation.
func BuildDreamPrompts(
	plan Plan,
	globalProfile []string,
	globalArchive *memory.ArchiveData,
	projectProfile []string,
	projectArchive *memory.ArchiveData,
	summaries []SessionSummary,
	maxMessageChars int,
	pruneStaleDays int,
) (string, string) {
	if maxMessageChars <= 0 {
		maxMessageChars = 2000
	}
	if pruneStaleDays <= 0 {
		pruneStaleDays = 60
	}
	now := time.Now()
	staleCutoff := now.AddDate(0, 0, -pruneStaleDays)

	var b strings.Builder
	fmt.Fprintf(&b, "## Domain Context\n- Date: %s\n- Domain: %s\n", now.Format(strutil.TimeFormatDate), plan.Group.Domain)
	if plan.Group.Root != "" {
		fmt.Fprintf(&b, "- Project Root: %s\n", plan.Group.Root)
	}
	b.WriteString("\n")

	writeDomainSnapshot(&b, "Global Memory (global_ops)", globalProfile, globalArchive, staleCutoff)
	if plan.Group.Domain == memory.DomainProject {
		writeDomainSnapshot(&b, "Project Memory (project_ops)", projectProfile, projectArchive, staleCutoff)
	}

	b.WriteString("## New Conversations to Review\n\n")
	if len(summaries) == 0 {
		b.WriteString("(No new conversations)\n")
	}
	for _, s := range summaries {
		fmt.Fprintf(&b, "### Session %s", s.ID)
		if s.Title != "" {
			fmt.Fprintf(&b, " — %s", s.Title)
		}
		b.WriteString("\n\n")
		for _, m := range s.Messages {
			fmt.Fprintf(&b, "**User**: %s\n\n", strutil.Truncate(m.User, maxMessageChars))
			fmt.Fprintf(&b, "**Assistant**: %s\n\n", strutil.Truncate(m.Assistant, maxMessageChars))
		}
		b.WriteString("---\n\n")
	}

	return dreamSystemPrompt, b.String()
}

// BuildMigratePrompts creates the system and user prompts for one chunk of legacy files.
func BuildMigratePrompts(
	domain string,
	root string,
	globalProfile []string,
	globalArchive *memory.ArchiveData,
	projectProfile []string,
	projectArchive *memory.ArchiveData,
	docs []memory.LegacyDoc,
	chunkIdx, chunkTotal int,
) (string, string) {
	var b strings.Builder
	fmt.Fprintf(&b, "## Migration Context\n- Date: %s\n- Source Domain: %s (chunk %d/%d)\n",
		time.Now().Format(strutil.TimeFormatDate), domain, chunkIdx, chunkTotal)
	if root != "" {
		fmt.Fprintf(&b, "- Project Root: %s\n", root)
	}
	b.WriteString("\n")

	writeDomainSnapshot(&b, "Current Global Memory (global_ops)", globalProfile, globalArchive, time.Time{})
	if domain == memory.DomainProject {
		writeDomainSnapshot(&b, "Current Project Memory (project_ops)", projectProfile, projectArchive, time.Time{})
	}

	b.WriteString("## Legacy Files to Clean & Migrate\n\n")
	for _, d := range docs {
		fmt.Fprintf(&b, "### File: %s\n\n%s\n\n---\n\n", d.Name, d.Content)
	}
	return migrateSystemPrompt, b.String()
}

func writeDomainSnapshot(b *strings.Builder, heading string, profile []string, archive *memory.ArchiveData, staleCutoff time.Time) {
	fmt.Fprintf(b, "## %s\n\n", heading)
	b.WriteString("Profile bullets:\n")
	if len(profile) == 0 {
		b.WriteString("(empty)\n")
	} else {
		for _, item := range profile {
			fmt.Fprintf(b, "- %s\n", item)
		}
	}
	b.WriteString("\nArchive records:\n")
	if archive == nil || len(archive.Records) == 0 {
		b.WriteString("(empty)\n\n")
		return
	}
	for _, r := range archive.Records {
		staleTag := ""
		if !staleCutoff.IsZero() && r.HitCount == 0 && r.UpdatedAt.Before(staleCutoff) {
			staleTag = " [STALE - candidate to prune]"
		}
		fmt.Fprintf(b, "- %s %s (updated %s, hits=%d)%s\n  triggers: %s\n  content: %s\n",
			r.ID, r.Title, r.UpdatedAt.Format("2006-01-02"), r.HitCount, staleTag,
			strings.Join(r.Triggers, ", "), r.Content)
	}
	b.WriteString("\n")
}

// ParseConsolidationOutput extracts ConsolidationOutput from raw LLM text,
// tolerating surrounding markdown code fences or prose.
func ParseConsolidationOutput(raw string) (*ConsolidationOutput, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return &ConsolidationOutput{}, nil
	}
	// Strip ```json ... ``` fences if present.
	if idx := strings.Index(s, "```"); idx >= 0 {
		rest := s[idx+3:]
		if nl := strings.IndexByte(rest, '\n'); nl >= 0 {
			rest = rest[nl+1:]
		}
		if end := strings.LastIndex(rest, "```"); end >= 0 {
			s = strings.TrimSpace(rest[:end])
		}
	}
	// Trim any leading/trailing prose outside outermost JSON object.
	if start := strings.IndexByte(s, '{'); start >= 0 {
		if end := strings.LastIndexByte(s, '}'); end > start {
			s = s[start : end+1]
		}
	}

	var out ConsolidationOutput
	if err := json.Unmarshal([]byte(s), &out); err != nil {
		return nil, fmt.Errorf("parse dream json output: %w", err)
	}
	return &out, nil
}

// FilterSessionMessages extracts user+assistant pairs, skipping tool calls and thinking.
func FilterSessionMessages(msgs []session.Message) []MessagePair {
	var pairs []MessagePair
	var lastUser string
	var lastUserTime time.Time
	var lastAssistant string
	var hasAssistant bool

	flush := func() {
		if lastUser != "" && hasAssistant {
			pairs = append(pairs, MessagePair{
				User:      lastUser,
				Assistant: lastAssistant,
				Timestamp: lastUserTime,
			})
		}
		lastUser = ""
		lastAssistant = ""
		hasAssistant = false
	}

	for _, m := range msgs {
		switch m.Type {
		case session.MessageTypeUser:
			flush()
			lastUser = m.Content
			lastUserTime = m.Timestamp
		case session.MessageTypeAssistant:
			if lastUser != "" {
				hasAssistant = true
				if m.Content != "" {
					lastAssistant = m.Content
				}
			}
		}
	}
	flush()
	return pairs
}
