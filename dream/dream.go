// Package dream implements background memory consolidation and automatic legacy
// memory migration for Tachi's redesigned single-machine memory layer.
//
// Compared to the legacy file-rewriting sub-agent, the redesigned Dream is a
// lightweight janitor: it reads the current profile + archive + new incremental
// conversation turns, produces structured add/update/delete operations, and
// applies them atomically under each domain's flock with conflict protection
// so live user edits always win.
package dream

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/monsterxx03/tachi/agent/memory"
	"github.com/monsterxx03/tachi/config"
	"github.com/monsterxx03/tachi/pkg/container"
	"github.com/monsterxx03/tachi/pkg/fileutil"
	"github.com/monsterxx03/tachi/pkg/logger"
	"github.com/monsterxx03/tachi/pkg/syncx"
	"github.com/monsterxx03/tachi/session"
)

// MaxConcurrentDreams limits parallel dream runs across domains.
const MaxConcurrentDreams = 3

// DefaultMaxSessionsPerRun bounds how many sessions one dream pass reads.
const DefaultMaxSessionsPerRun = 8

// State mirrors the dream-owned subset of memory.DomainState (stored in state.json).
type State struct {
	LastDreamAt       time.Time            `json:"last_dream_at"`
	SessionsDreamed   int                  `json:"sessions_dreamed"`
	Added             int                  `json:"last_added"`
	Updated           int                  `json:"last_updated"`
	Deleted           int                  `json:"last_deleted"`
	Errors            []string             `json:"errors,omitempty"`
	SessionWatermarks map[string]time.Time `json:"session_watermarks,omitempty"`
	Backlog           bool                 `json:"backlog,omitempty"`
	Migrated          bool                 `json:"migrated,omitempty"`
	MigratedAt        time.Time            `json:"migrated_at,omitempty"`
	MigrationSummary  string               `json:"migration_summary,omitempty"`
}

// Status provides a snapshot of the orchestrator's active dream runs.
type Status struct {
	Running int
	Domains []DomainStatus
}

// DomainStatus describes the dream state for a single memory domain.
type DomainStatus struct {
	Domain      string
	Root        string
	InProgress  bool
	StartedAt   time.Time
	ActiveCount int
	LastState   State
}

type inFlightInfo struct {
	startedAt   time.Time
	domain      string
	root        string
	memoryRoot  string
	activeCount int
}

// SessionGroup groups sessions by their memory domain (project or global).
type SessionGroup struct {
	Domain     string // "global" or "project"
	Root       string // git root or ""
	MemoryRoot string // memory directory path
	Sessions   []*session.Session
}

// Plan holds a validated group ready for dream execution.
type Plan struct {
	Group          SessionGroup
	ActiveSessions []*session.Session
	LastState      State
	Backlog        bool
}

// RunFunc executes consolidation for one qualifying domain plan.
type RunFunc func(ctx context.Context, plan Plan) (State, error)

// Config holds runtime parameters for dream orchestration.
type Config struct {
	Logger            *logger.Logger
	MaxConcurrent     int
	MaxSessionsPerRun int
	MinInterval       time.Duration
}

// Orchestrator coordinates dream execution across memory domains.
type Orchestrator struct {
	cfg        Config
	logger     *logger.Logger
	mu         sync.RWMutex
	inProgress map[string]*inFlightInfo
}

// NewOrchestrator creates a dream Orchestrator.
func NewOrchestrator(cfg Config) *Orchestrator {
	l := cfg.Logger
	if l == nil {
		l = logger.Default()
	}
	return &Orchestrator{
		cfg:        cfg,
		logger:     l.With("source", "dream"),
		inProgress: make(map[string]*inFlightInfo),
	}
}

// Status returns a snapshot of in-progress domains and their last saved state.
func (o *Orchestrator) Status() Status {
	o.mu.RLock()
	defer o.mu.RUnlock()

	domains := make([]DomainStatus, 0, len(o.inProgress))
	for _, info := range o.inProgress {
		domains = append(domains, DomainStatus{
			Domain:      info.domain,
			Root:        info.root,
			InProgress:  true,
			StartedAt:   info.startedAt,
			ActiveCount: info.activeCount,
			LastState:   LoadState(info.memoryRoot),
		})
	}
	sort.Slice(domains, func(i, j int) bool {
		return domains[i].Domain+":"+domains[i].Root <
			domains[j].Domain+":"+domains[j].Root
	})
	return Status{Running: len(domains), Domains: domains}
}

func (o *Orchestrator) domainKey(g SessionGroup) string {
	if g.Domain == memory.DomainGlobal {
		return memory.DomainGlobal
	}
	return memory.DomainProject + ":" + g.Root
}

// Run groups sessions by domain, enforces cooldown/activity/lock gates, and runs
// runFn on each qualifying domain. Returns the number of domains processed.
func (o *Orchestrator) Run(ctx context.Context, sessions []*session.Session, runFn RunFunc) (int, error) {
	sessions = FilterSkippedSessions(sessions)
	groups := GroupSessionsByDomain(sessions)

	// Ensure the global domain is checked for pending legacy migration even
	// when every session in the store was started inside a git repository.
	globalDir := filepath.Join(config.BaseDir(), "memory")
	if memory.NeedsMigration(globalDir) {
		hasGlobal := false
		for _, g := range groups {
			if g.Domain == memory.DomainGlobal {
				hasGlobal = true
				break
			}
		}
		if !hasGlobal {
			groups = append(groups, SessionGroup{
				Domain:     memory.DomainGlobal,
				MemoryRoot: globalDir,
			})
		}
	}

	var plans []Plan
	for _, g := range groups {
		lastState := LoadState(g.MemoryRoot)

		// If the domain still has unmigrated legacy files, bypass cooldown and
		// activity gates so automatic migration runs on the next tick.
		needsMigrate := memory.NeedsMigration(g.MemoryRoot)

		if !needsMigrate && o.cfg.MinInterval > 0 && !lastState.Backlog && !lastState.LastDreamAt.IsZero() &&
			time.Since(lastState.LastDreamAt) < o.cfg.MinInterval {
			o.logger.Info(ctx, "skipped — dreamed more recently than min interval",
				"domain", g.Domain, "root", g.Root,
				"last_dream", lastState.LastDreamAt, "min_interval", o.cfg.MinInterval)
			continue
		}

		active := ActiveSessions(lastState, g.Sessions)
		if !needsMigrate && len(active) == 0 {
			o.logger.Info(ctx, "skipped — no sessions with activity since last dream",
				"domain", g.Domain, "root", g.Root)
			continue
		}

		sort.SliceStable(active, func(i, j int) bool {
			return active[i].UpdatedAt.After(active[j].UpdatedAt)
		})
		backlog := false
		if maxSessions := o.maxSessionsPerRun(); len(active) > maxSessions {
			active = active[:maxSessions]
			backlog = true
			o.logger.Info(ctx, "session cap reached; remaining sessions wait for the next run",
				"domain", g.Domain, "root", g.Root, "cap", maxSessions)
		}

		if !AcquireLock(g.MemoryRoot) {
			o.logger.Info(ctx, "skipped — lock held by another process", "domain", g.Domain, "root", g.Root)
			continue
		}

		plans = append(plans, Plan{Group: g, ActiveSessions: active, LastState: lastState, Backlog: backlog})
	}

	if len(plans) == 0 {
		o.logger.Info(ctx, "no domains passed gates")
		return 0, nil
	}

	return len(plans), o.executePlans(ctx, plans, runFn)
}

func (o *Orchestrator) executePlans(ctx context.Context, plans []Plan, runFn RunFunc) error {
	maxConcurrent := o.cfg.MaxConcurrent
	if maxConcurrent <= 0 {
		maxConcurrent = MaxConcurrentDreams
	}
	sem := syncx.NewSemaphore(maxConcurrent)
	var wg sync.WaitGroup

	o.mu.Lock()
	for _, p := range plans {
		o.inProgress[o.domainKey(p.Group)] = &inFlightInfo{
			startedAt:   time.Now(),
			domain:      p.Group.Domain,
			root:        p.Group.Root,
			memoryRoot:  p.Group.MemoryRoot,
			activeCount: len(p.ActiveSessions),
		}
	}
	o.mu.Unlock()

	for _, plan := range plans {
		if err := sem.Acquire(ctx); err != nil {
			wg.Wait()
			return err
		}
		wg.Add(1)
		go func(p Plan) {
			defer wg.Done()
			defer sem.Release()
			defer ReleaseLock(p.Group.MemoryRoot)
			defer func() {
				o.mu.Lock()
				delete(o.inProgress, o.domainKey(p.Group))
				o.mu.Unlock()
			}()

			if err := EnsureMemoryDir(p.Group.MemoryRoot); err != nil {
				o.logger.Error(ctx, "failed to create memory dir", err, "domain", p.Group.Domain, "root", p.Group.Root)
				return
			}

			state, err := runFn(ctx, p)
			if err != nil {
				o.logger.Error(ctx, "failed", err, "domain", p.Group.Domain, "root", p.Group.Root)
				return
			}

			state.Backlog = p.Backlog
			state.SessionWatermarks = pruneWatermarks(state.SessionWatermarks, p.Group.Sessions)
			if err := SaveState(ctx, p.Group.MemoryRoot, state); err != nil {
				o.logger.Error(ctx, "failed to save state", err, "domain", p.Group.Domain, "root", p.Group.Root)
			} else {
				o.logger.Info(ctx, "completed", "domain", p.Group.Domain, "root", p.Group.Root)
			}
		}(plan)
	}

	wg.Wait()
	return nil
}

func (o *Orchestrator) maxSessionsPerRun() int {
	if o.cfg.MaxSessionsPerRun > 0 {
		return o.cfg.MaxSessionsPerRun
	}
	return DefaultMaxSessionsPerRun
}

// ActiveSessions returns sessions with activity past their own watermark.
func ActiveSessions(lastState State, sessions []*session.Session) []*session.Session {
	var active []*session.Session
	for _, s := range sessions {
		cutoff, ok := lastState.SessionWatermarks[s.ID]
		if !ok {
			cutoff = lastState.LastDreamAt
		}
		if cutoff.IsZero() || s.UpdatedAt.After(cutoff) {
			active = append(active, s)
		}
	}
	return active
}

func pruneWatermarks(marks map[string]time.Time, sessions []*session.Session) map[string]time.Time {
	if len(marks) == 0 {
		return nil
	}
	known := make(container.Set[string])
	for _, s := range sessions {
		known.Add(s.ID)
	}
	out := make(map[string]time.Time, len(marks))
	for id, at := range marks {
		if known.Has(id) {
			out[id] = at
		}
	}
	return out
}

// FilterSkippedSessions removes sessions with SkipDream=true.
func FilterSkippedSessions(sessions []*session.Session) []*session.Session {
	filtered := make([]*session.Session, 0, len(sessions))
	for _, s := range sessions {
		if !s.SkipDream {
			filtered = append(filtered, s)
		}
	}
	return filtered
}

// GroupSessionsByDomain groups sessions by git root (project) or global.
func GroupSessionsByDomain(sessions []*session.Session) []SessionGroup {
	groups := make(map[string]*SessionGroup)
	for _, s := range sessions {
		projRoot := FindGitRoot(s.WorkingDir)
		var key string
		var group *SessionGroup
		if projRoot != "" {
			key = "project:" + projRoot
			group = &SessionGroup{
				Domain:     memory.DomainProject,
				Root:       projRoot,
				MemoryRoot: filepath.Join(projRoot, ".tachi", "memory"),
			}
		} else {
			key = memory.DomainGlobal
			group = &SessionGroup{
				Domain:     memory.DomainGlobal,
				Root:       "",
				MemoryRoot: filepath.Join(config.BaseDir(), "memory"),
			}
		}
		if _, ok := groups[key]; !ok {
			groups[key] = group
		}
		groups[key].Sessions = append(groups[key].Sessions, s)
	}

	result := make([]SessionGroup, 0, len(groups))
	for _, g := range groups {
		result = append(result, *g)
	}
	return result
}

// --- Lock management (cross-process dream gate) ---

// AcquireLock atomically creates dream.lock in memoryDir.
func AcquireLock(memoryDir string) bool {
	_ = os.MkdirAll(memoryDir, 0o700)
	lockPath := filepath.Join(memoryDir, "dream.lock")

	f, err := os.OpenFile(lockPath, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err == nil {
		defer f.Close()
		_, _ = fmt.Fprintf(f, "%d:%s", os.Getpid(), time.Now().Format(time.RFC3339))
		return true
	}
	if !errors.Is(err, os.ErrExist) {
		return false
	}

	data, readErr := os.ReadFile(lockPath)
	if readErr != nil {
		return false
	}
	parts := strings.SplitN(strings.TrimSpace(string(data)), ":", 2)
	if len(parts) != 2 {
		_ = fileutil.RemoveIgnoreNotExist(lockPath)
		return AcquireLock(memoryDir)
	}
	pid, pidErr := strconv.Atoi(parts[0])
	ts, timeErr := time.Parse(time.RFC3339, parts[1])

	if pidErr == nil && pid > 0 {
		err := syscall.Kill(pid, 0)
		if err == nil || errors.Is(err, syscall.EPERM) {
			return false // process is alive
		}
		// Process is dead (ESRCH): stale lock — take over immediately.
		_ = fileutil.RemoveIgnoreNotExist(lockPath)
		return AcquireLock(memoryDir)
	}
	if timeErr == nil && time.Since(ts) < 5*time.Minute {
		return false
	}
	_ = fileutil.RemoveIgnoreNotExist(lockPath)
	return AcquireLock(memoryDir)
}

// ReleaseLock removes dream.lock from memoryDir.
func ReleaseLock(memoryDir string) {
	_ = fileutil.RemoveIgnoreNotExist(filepath.Join(memoryDir, "dream.lock"))
}

// --- State persistence (backed by unified memory/state.json) ---

// LoadState reads Dream fields from state.json in memoryRoot.
func LoadState(memoryRoot string) State {
	st := memory.ReadState(memoryRoot)
	return State{
		LastDreamAt:       st.LastDreamAt,
		SessionsDreamed:   st.SessionsDreamed,
		Added:             st.LastAdded,
		Updated:           st.LastUpdated,
		Deleted:           st.LastDeleted,
		Errors:            st.Errors,
		SessionWatermarks: st.SessionWatermarks,
		Backlog:           st.Backlog,
		Migrated:          st.Migrated,
		MigratedAt:        st.MigratedAt,
		MigrationSummary:  st.MigrationSummary,
	}
}

// SaveState merges Dream fields into state.json under the domain lock so
// ProfileUpdatedAt and migration metadata are never clobbered.
func SaveState(ctx context.Context, memoryRoot string, s State) error {
	return memory.UpdateState(ctx, memoryRoot, func(dst *memory.DomainState) {
		if !s.LastDreamAt.IsZero() {
			dst.LastDreamAt = s.LastDreamAt
		}
		dst.SessionsDreamed = s.SessionsDreamed
		dst.LastAdded = s.Added
		dst.LastUpdated = s.Updated
		dst.LastDeleted = s.Deleted
		dst.Errors = s.Errors
		dst.SessionWatermarks = s.SessionWatermarks
		dst.Backlog = s.Backlog
		if s.Migrated {
			dst.Migrated = true
			if !s.MigratedAt.IsZero() {
				dst.MigratedAt = s.MigratedAt
			}
			if s.MigrationSummary != "" {
				dst.MigrationSummary = s.MigrationSummary
			}
		}
	})
}

// FindGitRoot delegates to memory.FindGitRoot.
func FindGitRoot(dir string) string {
	return memory.FindGitRoot(dir)
}

// EnsureMemoryDir creates the memory root directory.
func EnsureMemoryDir(memoryRoot string) error {
	return os.MkdirAll(memoryRoot, 0o700)
}
