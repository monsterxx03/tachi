package memory

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/monsterxx03/tachi/agent/memory/jevmatch"
	"github.com/monsterxx03/tachi/agent/wdctx"
	"github.com/monsterxx03/tachi/config"
	"github.com/monsterxx03/tachi/pkg/logger"
)

// LocalBackend implements Backend over the redesigned single-machine layout:
//   - profile.md    (always-on rules/preferences)
//   - memories.json (curated durable archive with bilingual triggers)
//   - state.json    (watermarks + migration status)
type LocalBackend struct {
	globalDir  string
	projectDir string // fallback when ctx carries no wdctx working dir
	cfg        config.MemoryConfig
	logger     *logger.Logger

	mu              sync.RWMutex
	sessionSearcher SessionSearcher
	jevMatcher      *JevMatcher
	jevAutoRecall   bool
	jevThreshold    float64
	jevSearchThresh float64
}

// NewLocalBackend constructs a LocalBackend for cfg.
func NewLocalBackend(cfg config.MemoryConfig, l *logger.Logger) (*LocalBackend, error) {
	globalDir := filepath.Join(cfg.BaseDir, "memory")
	if err := os.MkdirAll(globalDir, 0o700); err != nil {
		return nil, fmt.Errorf("memory: create global dir: %w", err)
	}

	projectDir := ""
	if cwd, err := os.Getwd(); err == nil {
		projectDir = ProjectMemoryDir(cwd)
	}

	autoThresh := cfg.JevThreshold
	if autoThresh <= 0 {
		autoThresh = jevmatch.DefaultAutoThreshold
	}
	searchThresh := jevmatch.DefaultSearchThreshold
	if cfg.JevThreshold > 0 && cfg.JevThreshold < searchThresh {
		searchThresh = cfg.JevThreshold
	}

	return &LocalBackend{
		globalDir:       globalDir,
		projectDir:      projectDir,
		cfg:             cfg,
		logger:          l,
		jevAutoRecall:   cfg.JevAutoRecall,
		jevThreshold:    autoThresh,
		jevSearchThresh: searchThresh,
	}, nil
}

// SetSessionSearcher attaches the past-chat lookup provider.
func (b *LocalBackend) SetSessionSearcher(s SessionSearcher) {
	b.mu.Lock()
	b.sessionSearcher = s
	b.mu.Unlock()
}

// SessionSearcherWired reports whether a SessionSearcher has been attached.
func (b *LocalBackend) SessionSearcherWired() bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.sessionSearcher != nil
}

// SetJevMatcher attaches the optional Jev relevance judge.
func (b *LocalBackend) SetJevMatcher(m *JevMatcher) {
	b.mu.Lock()
	b.jevMatcher = m
	b.mu.Unlock()
}

// projectDirFor resolves the project memory directory from the turn's wdctx.
// Falls back to the process-cwd directory only when ctx carries no working dir
// (see docs/agents/memory.md: Finder-launched desktop process cwd is "/").
func (b *LocalBackend) projectDirFor(ctx context.Context) string {
	if dir, ok := wdctx.MaybeDir(ctx); ok {
		return ProjectMemoryDir(dir)
	}
	return b.projectDir
}

// GlobalDir returns the global memory directory path.
func (b *LocalBackend) GlobalDir() string { return b.globalDir }

// ProfileAndCatalog loads the global + project always-on profiles and builds
// the thin one-line archive directory (capped to MaxCatalogEntries, prioritizing
// active and recent records).
func (b *LocalBackend) ProfileAndCatalog(ctx context.Context) (*ProfileAndCatalog, error) {
	projDir := b.projectDirFor(ctx)

	gProfile, err := ReadProfile(b.globalDir)
	if err != nil {
		return nil, err
	}
	var pProfile []string
	if projDir != "" && projDir != b.globalDir {
		pProfile, err = ReadProfile(projDir)
		if err != nil {
			return nil, err
		}
	}

	gArchive, err := ReadArchive(b.globalDir)
	if err != nil {
		return nil, err
	}
	var pArchive *ArchiveData
	if projDir != "" && projDir != b.globalDir {
		pArchive, err = ReadArchive(projDir)
		if err != nil {
			return nil, err
		}
	}

	type ranked struct {
		item     CatalogItem
		hitCount int
	}
	var all []ranked
	for _, r := range gArchive.Records {
		all = append(all, ranked{
			item: CatalogItem{ID: r.ID, Domain: DomainGlobal, Title: r.Title, UpdatedAt: r.UpdatedAt},
			hitCount: r.HitCount,
		})
	}
	if pArchive != nil {
		for _, r := range pArchive.Records {
			all = append(all, ranked{
				item: CatalogItem{ID: r.ID, Domain: DomainProject, Title: r.Title, UpdatedAt: r.UpdatedAt},
				hitCount: r.HitCount,
			})
		}
	}

	// Keep most-active and most-recently-updated entries when total exceeds cap.
	overflow := 0
	if len(all) > MaxCatalogEntries {
		sort.Slice(all, func(i, j int) bool {
			if all[i].hitCount != all[j].hitCount {
				return all[i].hitCount > all[j].hitCount
			}
			if !all[i].item.UpdatedAt.Equal(all[j].item.UpdatedAt) {
				return all[i].item.UpdatedAt.After(all[j].item.UpdatedAt)
			}
			return all[i].item.ID < all[j].item.ID
		})
		overflow = len(all) - MaxCatalogEntries
		all = all[:MaxCatalogEntries]
	}

	// Deterministic display order: newest updated first within each domain.
	var gCat, pCat []CatalogItem
	for _, r := range all {
		if r.item.Domain == DomainGlobal {
			gCat = append(gCat, r.item)
		} else {
			pCat = append(pCat, r.item)
		}
	}
	sortCatalog := func(items []CatalogItem) {
		sort.Slice(items, func(i, j int) bool {
			if !items[i].UpdatedAt.Equal(items[j].UpdatedAt) {
				return items[i].UpdatedAt.After(items[j].UpdatedAt)
			}
			return items[i].ID < items[j].ID
		})
	}
	sortCatalog(gCat)
	sortCatalog(pCat)

	pc := &ProfileAndCatalog{
		GlobalProfile:  gProfile,
		ProjectProfile: pProfile,
		GlobalCatalog:  gCat,
		ProjectCatalog: pCat,
		OverflowCount:  overflow,
	}
	pc.Fingerprint = fingerprintProfileAndCatalog(pc)
	return pc, nil
}

func fingerprintProfileAndCatalog(pc *ProfileAndCatalog) string {
	h := sha256.New()
	write := func(s string) {
		_, _ = h.Write([]byte(s))
		_, _ = h.Write([]byte{'\n'})
	}
	write("GP")
	for _, l := range pc.GlobalProfile {
		write(l)
	}
	write("PP")
	for _, l := range pc.ProjectProfile {
		write(l)
	}
	write("GC")
	for _, c := range pc.GlobalCatalog {
		write(c.ID + "|" + c.Title + "|" + c.UpdatedAt.Format("01-02"))
	}
	write("PC")
	for _, c := range pc.ProjectCatalog {
		write(c.ID + "|" + c.Title + "|" + c.UpdatedAt.Format("01-02"))
	}
	write(fmt.Sprintf("OV:%d", pc.OverflowCount))
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// AutoMatch runs second-leg matching for a user message:
//   - Default: local millisecond reverse trigger match (high-precision).
//   - Optional Jev boost (when memory.jev_auto_recall=true and JevMatcher is wired):
//     judges all non-excluded archive titles via Jev, degrading seamlessly to local
//     reverse match on error/timeout.
func (b *LocalBackend) AutoMatch(ctx context.Context, query string, excludeIDs map[string]struct{}, limit int) ([]Entry, error) {
	if strings.TrimSpace(query) == "" {
		return nil, nil
	}
	if limit <= 0 {
		limit = DefaultAutoRecallLimit
	}
	domains := b.loadArchives(ctx)
	if len(domains) == 0 {
		return nil, nil
	}

	b.mu.RLock()
	jm := b.jevMatcher
	jevAuto := b.jevAutoRecall
	autoThresh := b.jevThreshold
	b.mu.RUnlock()

	if jevAuto && jm != nil {
		var cands []domainRecord
		for _, d := range domains {
			for _, rec := range d.records {
				if _, skip := excludeIDs[NormalizeID(rec.ID)]; skip {
					continue
				}
				cands = append(cands, domainRecord{domain: d.domain, rec: rec})
			}
		}
		if len(cands) > 0 {
			hits, err := jm.Score(ctx, query, cands, autoThresh, limit)
			if err == nil {
				return hits, nil
			}
			if b.logger != nil {
				b.logger.Warn(ctx, "Memory: jev auto-recall failed, falling back to local reverse match", "err", err)
			}
		}
	}

	var combined []Entry
	for _, d := range domains {
		combined = append(combined, MatchReverse(query, d.records, d.domain, excludeIDs, limit)...)
	}
	sortEntries(combined)
	if len(combined) > limit {
		combined = combined[:limit]
	}
	return combined, nil
}

// GetByIDs fetches full archive records by their IDs (e.g. "#p1", "#g2").
func (b *LocalBackend) GetByIDs(ctx context.Context, ids []string) ([]Entry, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	wanted := make([]string, 0, len(ids))
	seen := make(map[string]struct{}, len(ids))
	for _, raw := range ids {
		norm := NormalizeID(raw)
		if norm == "" {
			continue
		}
		if _, dup := seen[norm]; dup {
			continue
		}
		seen[norm] = struct{}{}
		wanted = append(wanted, norm)
	}
	if len(wanted) == 0 {
		return nil, nil
	}

	domains := b.loadArchives(ctx)
	byID := make(map[string]Entry)
	for _, d := range domains {
		for _, rec := range d.records {
			byID[NormalizeID(rec.ID)] = recordToEntry(rec, d.domain, 1.0, "id")
		}
	}

	out := make([]Entry, 0, len(wanted))
	for _, id := range wanted {
		if e, ok := byID[id]; ok {
			out = append(out, e)
		}
	}
	return out, nil
}

// SearchArchive searches all archive records across global and project domains.
// When JevMatcher is wired and there are multiple candidates, Jev reranks/selects
// the most relevant entries, falling back cleanly to local search on failure.
func (b *LocalBackend) SearchArchive(ctx context.Context, query string, limit int) ([]Entry, error) {
	if strings.TrimSpace(query) == "" {
		return nil, nil
	}
	if limit <= 0 {
		limit = DefaultSearchLimit
	}
	if limit > MaxSearchLimit {
		limit = MaxSearchLimit
	}

	domains := b.loadArchives(ctx)
	if len(domains) == 0 {
		return nil, nil
	}

	b.mu.RLock()
	jm := b.jevMatcher
	searchThresh := b.jevSearchThresh
	b.mu.RUnlock()

	var allCands []domainRecord
	for _, d := range domains {
		for _, rec := range d.records {
			allCands = append(allCands, domainRecord{domain: d.domain, rec: rec})
		}
	}

	// Use Jev to score the candidate pool when wired (matching MCP tool search pattern).
	// Only fall back to local search on Jev error/timeout — when Jev succeeds with 0 hits,
	// trust the calibrated cutoff instead of leaking weak local partial matches.
	if jm != nil && len(allCands) > 0 {
		hits, err := jm.Score(ctx, query, allCands, searchThresh, limit)
		if err == nil {
			return hits, nil
		}
		if b.logger != nil {
			b.logger.Warn(ctx, "Memory: jev archive search failed, falling back to local search", "err", err)
		}
	}

	var combined []Entry
	for _, d := range domains {
		combined = append(combined, SearchLocal(query, d.records, d.domain, limit)...)
	}
	sortEntries(combined)
	if len(combined) > limit {
		combined = combined[:limit]
	}
	return combined, nil
}

// SearchSessions delegates past-chat lookup to the wired SessionSearcher.
func (b *LocalBackend) SearchSessions(ctx context.Context, query string, days int, limit int) ([]SessionHit, error) {
	b.mu.RLock()
	ss := b.sessionSearcher
	b.mu.RUnlock()
	if ss == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = 5
	}
	if limit > MaxSearchLimit {
		limit = MaxSearchLimit
	}
	return ss.SearchSessions(ctx, query, days, limit)
}

// Mutate immediately applies a live add/update/delete under the target domain's lock.
func (b *LocalBackend) Mutate(ctx context.Context, req MutateRequest) (*MutateResult, error) {
	action := req.Action
	if action == "" {
		action = ActionAdd
	}
	target := req.Target
	if target == "" {
		target = TargetArchive
	}

	dir, domain, prefix := b.resolveMutationTarget(ctx, req)
	op := Op{
		Action:   action,
		Target:   target,
		ID:       req.ID,
		Match:    req.Match,
		Title:    req.Title,
		Content:  req.Content,
		Triggers: req.Triggers,
		Source:   req.Source,
	}

	summary, err := ApplyOps(ctx, dir, prefix, []Op{op}, time.Time{})
	if err != nil {
		return nil, err
	}

	id := summary.LastID
	if id == "" {
		id = NormalizeID(req.ID)
	}
	msg := formatMutateMessage(action, target, domain, id, summary)
	return &MutateResult{
		Action:  action,
		Target:  target,
		Domain:  domain,
		ID:      id,
		Message: msg,
	}, nil
}

func (b *LocalBackend) resolveMutationTarget(ctx context.Context, req MutateRequest) (dir, domain, prefix string) {
	// If updating/deleting an archive entry by ID, let the ID prefix (#g / #p) pick the domain!
	if req.Target != TargetProfile && req.ID != "" {
		norm := NormalizeID(req.ID)
		if strings.HasPrefix(norm, IDPrefixGlobal) {
			return b.globalDir, DomainGlobal, IDPrefixGlobal
		}
		if strings.HasPrefix(norm, IDPrefixProject) {
			if p := b.projectDirFor(ctx); p != "" {
				return p, DomainProject, IDPrefixProject
			}
		}
	}

	// If updating/deleting a profile item with auto scope, locate which domain
	// actually holds the matching bullet so "forget my personal habit" inside a
	// git repo still deletes from global profile.md instead of missing it.
	projDir := b.projectDirFor(ctx)
	if req.Target == TargetProfile && req.Scope == ScopeAuto && (req.Action == ActionUpdate || req.Action == ActionDelete) {
		needle := req.Match
		if needle == "" {
			needle = req.Content
		}
		if projDir != "" {
			if pp, err := ReadProfile(projDir); err == nil && findProfileIndex(pp, needle) >= 0 {
				return projDir, DomainProject, IDPrefixProject
			}
		}
		if gp, err := ReadProfile(b.globalDir); err == nil && findProfileIndex(gp, needle) >= 0 {
			return b.globalDir, DomainGlobal, IDPrefixGlobal
		}
	}

	switch req.Scope {
	case ScopeGlobal:
		return b.globalDir, DomainGlobal, IDPrefixGlobal
	case ScopeProject:
		if projDir != "" {
			return projDir, DomainProject, IDPrefixProject
		}
		return b.globalDir, DomainGlobal, IDPrefixGlobal
	default:
		if projDir != "" {
			return projDir, DomainProject, IDPrefixProject
		}
		return b.globalDir, DomainGlobal, IDPrefixGlobal
	}
}

func formatMutateMessage(action MutationAction, target TargetKind, domain, id string, s ApplySummary) string {
	total := s.Added + s.Updated + s.Deleted
	if total == 0 {
		switch action {
		case ActionDelete:
			return fmt.Sprintf("No matching %s entry found in %s memory.", target, domain)
		case ActionUpdate:
			return fmt.Sprintf("No matching %s entry updated in %s memory.", target, domain)
		default:
			return fmt.Sprintf("Entry already exists in %s %s (no change).", domain, target)
		}
	}
	switch action {
	case ActionAdd:
		if id != "" {
			return fmt.Sprintf("Added %s (%s %s). Takes effect immediately.", id, domain, target)
		}
		return fmt.Sprintf("Added to %s %s. Takes effect immediately.", domain, target)
	case ActionUpdate:
		if id != "" {
			return fmt.Sprintf("Updated %s (%s %s). Takes effect immediately.", id, domain, target)
		}
		return fmt.Sprintf("Updated %s %s. Takes effect immediately.", domain, target)
	case ActionDelete:
		if id != "" {
			return fmt.Sprintf("Deleted %s (%s %s). Takes effect immediately.", id, domain, target)
		}
		return fmt.Sprintf("Deleted from %s %s. Takes effect immediately.", domain, target)
	}
	return "Memory updated."
}

// RecordHits updates HitCount and LastHitAt for matched IDs, partitioned by domain.
func (b *LocalBackend) RecordHits(ctx context.Context, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	var globalIDs, projectIDs []string
	for _, raw := range ids {
		norm := NormalizeID(raw)
		switch {
		case strings.HasPrefix(norm, IDPrefixGlobal):
			globalIDs = append(globalIDs, norm)
		case strings.HasPrefix(norm, IDPrefixProject):
			projectIDs = append(projectIDs, norm)
		}
	}
	var firstErr error
	if len(globalIDs) > 0 {
		if err := RecordHitsForDir(ctx, b.globalDir, globalIDs); err != nil {
			firstErr = err
		}
	}
	if len(projectIDs) > 0 {
		if projDir := b.projectDirFor(ctx); projDir != "" {
			if err := RecordHitsForDir(ctx, projDir, projectIDs); err != nil && firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
}

type loadedDomain struct {
	domain  string
	dir     string
	records []MemoryRecord
}

func (b *LocalBackend) loadArchives(ctx context.Context) []loadedDomain {
	var out []loadedDomain
	if g, err := ReadArchive(b.globalDir); err == nil && len(g.Records) > 0 {
		out = append(out, loadedDomain{domain: DomainGlobal, dir: b.globalDir, records: g.Records})
	}
	if projDir := b.projectDirFor(ctx); projDir != "" && projDir != b.globalDir {
		if p, err := ReadArchive(projDir); err == nil && len(p.Records) > 0 {
			out = append(out, loadedDomain{domain: DomainProject, dir: projDir, records: p.Records})
		}
	}
	return out
}
