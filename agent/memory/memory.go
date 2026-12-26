// Package memory provides a single-machine, black-box memory layer for Tachi.
//
// Each memory domain — global (~/.tachi/memory) and project (<git root>/.tachi/memory) —
// holds four things:
//   - profile.md:    short always-on preferences/rules injected at conversation start
//   - memories.json: compact durable archive (ID, title, bilingual triggers, content, hit stats)
//   - state.json:    background consolidation watermarks and legacy migration status
//   - legacy/:       read-only backup of pre-redesign topic/inbox files after migration
package memory

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/monsterxx03/tachi/config"
	"github.com/monsterxx03/tachi/pkg/fileutil"
	"github.com/monsterxx03/tachi/pkg/logger"
)

// New-layout filenames inside a memory domain directory.
const (
	ProfileFile = "profile.md"
	ArchiveFile = "memories.json"
	StateFile   = "state.json"
	LockFile    = "memory.lock"
	LegacyDir   = "legacy"

	// Legacy filenames recognized during detection and backup migration.
	LegacyIndexFile      = "index.md"
	LegacyDreamStateFile = "last_dream.json"
	LegacyTopicsDir      = "topics"
	InboxFile            = "inbox.md"
	InboxProcessingFile  = "inbox.processing.md"
)

// Domain prefixes and operational bounds.
const (
	DomainGlobal  = "global"
	DomainProject = "project"

	IDPrefixGlobal  = "#g"
	IDPrefixProject = "#p"

	MaxProfileItems        = 20
	MaxCatalogEntries      = 50
	DefaultAutoRecallLimit = 2
	DefaultSearchLimit     = 5
	MaxSearchLimit         = 20
	MaxContentRunes        = 1000
	DomainLockTimeout      = 5 * time.Second
	ArchiveSchemaVersion   = 1
)

// StoreScope selects which memory domain a write targets.
type StoreScope string

const (
	ScopeAuto    StoreScope = ""
	ScopeGlobal  StoreScope = "global"
	ScopeProject StoreScope = "project"
)

// ParseStoreScope validates a scope parameter ("" = automatic).
func ParseStoreScope(s string) (StoreScope, error) {
	switch StoreScope(strings.ToLower(strings.TrimSpace(s))) {
	case ScopeAuto, ScopeGlobal, ScopeProject:
		return StoreScope(strings.ToLower(strings.TrimSpace(s))), nil
	default:
		return "", fmt.Errorf("unknown memory scope %q (want global, project, or empty)", s)
	}
}

// TargetKind chooses between the always-on profile and the on-demand archive.
type TargetKind string

const (
	TargetProfile TargetKind = "profile"
	TargetArchive TargetKind = "archive"
)

// ParseTargetKind validates a target parameter (empty defaults to archive).
func ParseTargetKind(s string) (TargetKind, error) {
	switch TargetKind(strings.ToLower(strings.TrimSpace(s))) {
	case "", TargetArchive:
		return TargetArchive, nil
	case TargetProfile:
		return TargetProfile, nil
	default:
		return "", fmt.Errorf("unknown memory target %q (want profile or archive)", s)
	}
}

// MutationAction is the verb for live writes and dream consolidation ops.
type MutationAction string

const (
	ActionAdd    MutationAction = "add"
	ActionUpdate MutationAction = "update"
	ActionDelete MutationAction = "delete"
)

// ParseMutationAction validates an action parameter (empty defaults to add).
func ParseMutationAction(s string) (MutationAction, error) {
	switch MutationAction(strings.ToLower(strings.TrimSpace(s))) {
	case "", ActionAdd:
		return ActionAdd, nil
	case ActionUpdate:
		return ActionUpdate, nil
	case ActionDelete:
		return ActionDelete, nil
	default:
		return "", fmt.Errorf("unknown memory action %q (want add, update, or delete)", s)
	}
}

// MemoryRecord is one durable entry inside memories.json.
type MemoryRecord struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	Content   string    `json:"content"`
	Triggers  []string  `json:"triggers,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	LastHitAt time.Time `json:"last_hit_at,omitempty"`
	HitCount  int       `json:"hit_count,omitempty"`
	Source    string    `json:"source,omitempty"`
}

// ArchiveData is the on-disk JSON schema of memories.json.
type ArchiveData struct {
	Version int            `json:"version"`
	NextID  int            `json:"next_id"`
	Records []MemoryRecord `json:"records"`
}

// DomainState is the on-disk JSON schema of state.json.
// It unifies migration status, profile conflict-detection timestamp, and
// Dream consolidation watermarks in one file per domain.
type DomainState struct {
	Migrated          bool                 `json:"migrated,omitempty"`
	MigratedAt        time.Time            `json:"migrated_at,omitempty"`
	MigrationSummary  string               `json:"migration_summary,omitempty"`
	ProfileUpdatedAt  time.Time            `json:"profile_updated_at,omitempty"`
	LastDreamAt       time.Time            `json:"last_dream_at,omitempty"`
	SessionsDreamed   int                  `json:"sessions_dreamed,omitempty"`
	LastAdded         int                  `json:"last_added,omitempty"`
	LastUpdated       int                  `json:"last_updated,omitempty"`
	LastDeleted       int                  `json:"last_deleted,omitempty"`
	Errors            []string             `json:"errors,omitempty"`
	SessionWatermarks map[string]time.Time `json:"session_watermarks,omitempty"`
	Backlog           bool                 `json:"backlog,omitempty"`
}

// CatalogItem is one line in the thin archive directory shown to the LLM.
type CatalogItem struct {
	ID        string
	Domain    string
	Title     string
	UpdatedAt time.Time
}

// ProfileAndCatalog is the first-leg snapshot injected at conversation start
// (and refreshed only when fingerprint changes).
type ProfileAndCatalog struct {
	GlobalProfile  []string
	ProjectProfile []string
	GlobalCatalog  []CatalogItem
	ProjectCatalog []CatalogItem
	OverflowCount  int
	Fingerprint    string
}

// Entry is a recalled memory item returned to reminders or tools.
type Entry struct {
	ID        string
	Domain    string
	Title     string
	Content   string
	Triggers  []string
	Timestamp int64
	Score     float64
	MatchedBy string // "trigger", "jev", "id", "search"
}

// SessionHit is a matching past conversation snippet returned by past-chat lookup.
type SessionHit struct {
	SessionID string
	Title     string
	UpdatedAt time.Time
	Snippets  []string
}

// SessionSearcher searches past conversation transcripts (excluding the current
// conversation and its compaction siblings).
type SessionSearcher interface {
	SearchSessions(ctx context.Context, query string, days int, limit int) ([]SessionHit, error)
}

// MutateRequest describes an immediate add/update/delete from the RecordMemory tool.
type MutateRequest struct {
	Action   MutationAction
	Target   TargetKind
	Scope    StoreScope
	ID       string
	Match    string // substring or exact line to locate a profile item on update/delete
	Title    string
	Content  string
	Triggers []string
	Source   string
}

// MutateResult reports what Mutate persisted.
type MutateResult struct {
	Action  MutationAction `json:"action"`
	Target  TargetKind     `json:"target"`
	Domain  string         `json:"domain"`
	ID      string         `json:"id,omitempty"`
	Message string         `json:"message"`
}

// Op is one atomic change applied under the domain lock (used by both live
// Mutate and background Dream/Migration).
type Op struct {
	Action   MutationAction `json:"action"`
	Target   TargetKind     `json:"target"`
	ID       string         `json:"id,omitempty"`
	Match    string         `json:"match,omitempty"`
	Title    string         `json:"title,omitempty"`
	Content  string         `json:"content,omitempty"`
	Triggers []string       `json:"triggers,omitempty"`
	Source   string         `json:"source,omitempty"`
}

// ApplySummary reports how many ops were applied or skipped due to fresher live edits.
type ApplySummary struct {
	Added           int
	Updated         int
	Deleted         int
	SkippedConflict int
	LastID          string
}

// Backend is the memory interface consumed by the reminder, tools, and agent.
type Backend interface {
	// ProfileAndCatalog returns the always-on profile bullets and thin archive directory.
	ProfileAndCatalog(ctx context.Context) (*ProfileAndCatalog, error)

	// AutoMatch performs second-leg fast matching against archive entries for the
	// user's message, skipping IDs already shown in this conversation.
	AutoMatch(ctx context.Context, query string, excludeIDs map[string]struct{}, limit int) ([]Entry, error)

	// GetByIDs fetches full archive entries by ID (e.g. "#p1", "#g2").
	GetByIDs(ctx context.Context, ids []string) ([]Entry, error)

	// SearchArchive searches the full archive (global + project) by query.
	SearchArchive(ctx context.Context, query string, limit int) ([]Entry, error)

	// SearchSessions searches past conversations (separated from long-term memory).
	SearchSessions(ctx context.Context, query string, days int, limit int) ([]SessionHit, error)

	// Mutate immediately adds, updates, or deletes a profile item or archive record.
	Mutate(ctx context.Context, req MutateRequest) (*MutateResult, error)

	// RecordHits increments hit counts and last-hit timestamps in one batched lock write.
	RecordHits(ctx context.Context, ids []string) error
}

// New constructs a LocalBackend. Both "local" and legacy "topic" map to it so
// existing config.yaml files keep working without edits.
func New(backendType string, cfg config.MemoryConfig, l *logger.Logger) (*LocalBackend, error) {
	switch strings.ToLower(strings.TrimSpace(backendType)) {
	case "local", "topic":
		return NewLocalBackend(cfg, l)
	default:
		return nil, fmt.Errorf("unknown memory backend: %s", backendType)
	}
}

// FindGitRoot walks upward from dir to find the enclosing git repository root.
// Pure Go (does not fork git).
func FindGitRoot(dir string) string {
	if dir == "" {
		return ""
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return ""
	}
	for {
		if fileutil.Exists(filepath.Join(abs, ".git")) {
			return abs
		}
		parent := filepath.Dir(abs)
		if parent == abs {
			return ""
		}
		abs = parent
	}
}

// ProjectMemoryDir returns "<git root>/.tachi/memory" for workDir, or "" when
// workDir is empty or outside any git repository.
func ProjectMemoryDir(workDir string) string {
	root := FindGitRoot(workDir)
	if root == "" {
		return ""
	}
	return filepath.Join(root, ".tachi", "memory")
}

// SplitByHR splits legacy Markdown topic files on standalone "---" lines.
// Retained for legacy migration.
func SplitByHR(content string) []string {
	lines := strings.Split(content, "\n")
	var blocks []string
	var cur []string
	flush := func() {
		s := strings.TrimSpace(strings.Join(cur, "\n"))
		if s != "" {
			blocks = append(blocks, s)
		}
		cur = cur[:0]
	}
	for _, line := range lines {
		if strings.TrimSpace(line) == "---" {
			flush()
			continue
		}
		cur = append(cur, line)
	}
	flush()
	return blocks
}
