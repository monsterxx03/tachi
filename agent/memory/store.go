package memory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/monsterxx03/tachi/pkg/fileutil"
	"github.com/monsterxx03/tachi/pkg/flock"
	"github.com/monsterxx03/tachi/pkg/strutil"
)

// WithDomainLock runs fn while holding the cross-process + in-process flock for dir.
// Every write to profile.md, memories.json, or state.json goes through this lock so
// concurrent sessions and background Dream never overwrite each other.
func WithDomainLock(ctx context.Context, dir string, fn func() error) error {
	if dir == "" {
		return errors.New("memory: empty domain dir")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("memory: create dir %s: %w", dir, err)
	}
	lockPath := filepath.Join(dir, LockFile)
	lk, err := flock.Acquire(ctx, lockPath, DomainLockTimeout)
	if err != nil {
		return fmt.Errorf("memory: acquire lock %s: %w", lockPath, err)
	}
	defer func() { _ = lk.Release() }()
	return fn()
}

// ReadProfile parses profile.md into clean one-line bullet strings.
// A missing file returns nil, nil.
func ReadProfile(dir string) ([]string, error) {
	if dir == "" {
		return nil, nil
	}
	data, err := os.ReadFile(filepath.Join(dir, ProfileFile))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	return parseProfileLines(string(data)), nil
}

func parseProfileLines(raw string) []string {
	var items []string
	seen := make(map[string]struct{})
	for _, line := range strings.Split(raw, "\n") {
		s := strings.TrimSpace(line)
		if s == "" || strings.HasPrefix(s, "#") {
			continue
		}
		s = strings.TrimLeft(s, "-*• \t")
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		key := strings.ToLower(s)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		items = append(items, s)
	}
	return items
}

// WriteProfile atomically writes profile.md.
func WriteProfile(dir string, items []string) error {
	var b strings.Builder
	b.WriteString("# Profile\n\n")
	for _, item := range items {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		b.WriteString("- ")
		b.WriteString(strings.ReplaceAll(item, "\n", " "))
		b.WriteByte('\n')
	}
	return fileutil.AtomicWriteFilePrivate(filepath.Join(dir, ProfileFile), []byte(b.String()))
}

// ReadArchive reads memories.json. Missing file returns an empty initialized ArchiveData.
func ReadArchive(dir string) (*ArchiveData, error) {
	out := &ArchiveData{Version: ArchiveSchemaVersion, NextID: 1}
	if dir == "" {
		return out, nil
	}
	path := filepath.Join(dir, ArchiveFile)
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return out, nil
		}
		return nil, err
	}
	if err := json.Unmarshal(data, out); err != nil {
		return nil, fmt.Errorf("memory: parse %s: %w", path, err)
	}
	if out.Version <= 0 {
		out.Version = ArchiveSchemaVersion
	}
	if out.NextID <= 0 {
		out.NextID = 1
	}
	return out, nil
}

// WriteArchive atomically persists memories.json.
func WriteArchive(dir string, data *ArchiveData) error {
	if data.Version <= 0 {
		data.Version = ArchiveSchemaVersion
	}
	if data.NextID <= 0 {
		data.NextID = 1
	}
	return fileutil.AtomicWriteJSONPrivate(filepath.Join(dir, ArchiveFile), data)
}

// ReadState reads state.json. Missing or corrupt files return a zero DomainState.
func ReadState(dir string) DomainState {
	if dir == "" {
		return DomainState{}
	}
	var st DomainState
	if err := fileutil.ReadJSON(filepath.Join(dir, StateFile), &st); err != nil {
		return DomainState{}
	}
	return st
}

// WriteState atomically persists state.json.
func WriteState(dir string, st DomainState) error {
	return fileutil.AtomicWriteJSONPrivate(filepath.Join(dir, StateFile), &st)
}

// UpdateState atomically reads, mutates, and writes state.json under the domain lock.
func UpdateState(ctx context.Context, dir string, mutate func(*DomainState)) error {
	return WithDomainLock(ctx, dir, func() error {
		st := ReadState(dir)
		mutate(&st)
		return WriteState(dir, st)
	})
}

// ApplyOps applies a batch of profile and archive operations under the domain lock.
//
// When conflictGuard is non-zero (background Dream), any record whose on-disk
// UpdatedAt is after conflictGuard is NOT overwritten or deleted — live user
// edits made while Dream was thinking always win. Likewise, if profile.md was
// edited directly after conflictGuard, Dream skips destructive profile edits
// while still merging non-duplicate additions.
func ApplyOps(ctx context.Context, dir, idPrefix string, ops []Op, conflictGuard time.Time) (ApplySummary, error) {
	var summary ApplySummary
	if len(ops) == 0 {
		return summary, nil
	}

	err := WithDomainLock(ctx, dir, func() error {
		profile, err := ReadProfile(dir)
		if err != nil {
			return err
		}
		archive, err := ReadArchive(dir)
		if err != nil {
			return err
		}
		st := ReadState(dir)

		now := time.Now()
		profileDirty := false
		archiveDirty := false
		stateDirty := false
		isLiveEdit := conflictGuard.IsZero()
		profileGuarded := !isLiveEdit && !st.ProfileUpdatedAt.IsZero() && st.ProfileUpdatedAt.After(conflictGuard)

		for _, op := range ops {
			switch op.Target {
			case TargetProfile:
				changed, conflict := applyProfileOp(&profile, op, profileGuarded)
				if conflict {
					summary.SkippedConflict++
					continue
				}
				if changed {
					profileDirty = true
					switch op.Action {
					case ActionAdd:
						summary.Added++
					case ActionUpdate:
						summary.Updated++
					case ActionDelete:
						summary.Deleted++
					}
				}
			case TargetArchive, "":
				changed, conflict, id := applyArchiveOp(archive, idPrefix, op, conflictGuard, now)
				if conflict {
					summary.SkippedConflict++
					continue
				}
				if changed {
					archiveDirty = true
					if id != "" {
						summary.LastID = id
					}
					switch op.Action {
					case ActionAdd:
						summary.Added++
					case ActionUpdate:
						summary.Updated++
					case ActionDelete:
						summary.Deleted++
					}
				}
			}
		}

		if profileDirty {
			if len(profile) > MaxProfileItems {
				profile = profile[len(profile)-MaxProfileItems:]
			}
			if err := WriteProfile(dir, profile); err != nil {
				return err
			}
			if isLiveEdit {
				st.ProfileUpdatedAt = now
				stateDirty = true
			}
		}
		if archiveDirty {
			if err := WriteArchive(dir, archive); err != nil {
				return err
			}
		}
		if stateDirty {
			if err := WriteState(dir, st); err != nil {
				return err
			}
		}
		return nil
	})
	return summary, err
}

func applyProfileOp(items *[]string, op Op, guarded bool) (changed bool, conflict bool) {
	content := strings.TrimSpace(strings.ReplaceAll(op.Content, "\n", " "))
	match := strings.TrimSpace(op.Match)
	if match == "" {
		match = strings.TrimSpace(op.Title)
	}

	switch op.Action {
	case ActionAdd, "":
		if content == "" {
			return false, false
		}
		for _, existing := range *items {
			if strings.EqualFold(strings.TrimSpace(existing), content) {
				return false, false
			}
		}
		*items = append(*items, content)
		return true, false

	case ActionUpdate:
		if guarded {
			return false, true
		}
		if content == "" {
			return false, false
		}
		idx := findProfileIndex(*items, match)
		if idx < 0 {
			// If nothing matched, add as a new bullet so the preference isn't lost.
			*items = append(*items, content)
			return true, false
		}
		if (*items)[idx] == content {
			return false, false
		}
		(*items)[idx] = content
		return true, false

	case ActionDelete:
		if guarded {
			return false, true
		}
		target := match
		if target == "" {
			target = content
		}
		idx := findProfileIndex(*items, target)
		if idx < 0 {
			return false, false
		}
		*items = append((*items)[:idx], (*items)[idx+1:]...)
		return true, false
	}
	return false, false
}

func findProfileIndex(items []string, needle string) int {
	needle = strings.ToLower(strings.TrimSpace(needle))
	if needle == "" {
		return -1
	}
	for i, item := range items {
		if strings.ToLower(strings.TrimSpace(item)) == needle {
			return i
		}
	}
	for i, item := range items {
		if strings.Contains(strings.ToLower(item), needle) {
			return i
		}
	}
	return -1
}

func applyArchiveOp(archive *ArchiveData, idPrefix string, op Op, conflictGuard, now time.Time) (changed bool, conflict bool, id string) {
	switch op.Action {
	case ActionAdd, "":
		title := strings.TrimSpace(op.Title)
		content := strutil.Truncate(strings.TrimSpace(op.Content), MaxContentRunes)
		if content == "" {
			return false, false, ""
		}
		if title == "" {
			title = strutil.FirstLineOrTruncate(content, 48)
		}
		triggers := NormalizeTriggers(op.Triggers)
		// Avoid exact duplicate title+content additions.
		for _, rec := range archive.Records {
			if strings.EqualFold(rec.Title, title) && rec.Content == content {
				return false, false, rec.ID
			}
		}
		newID := allocateNextID(archive, idPrefix)
		archive.Records = append(archive.Records, MemoryRecord{
			ID:        newID,
			Title:     title,
			Content:   content,
			Triggers:  triggers,
			CreatedAt: now,
			UpdatedAt: now,
			Source:    op.Source,
		})
		return true, false, newID

	case ActionUpdate:
		normID := NormalizeID(op.ID)
		idx := findRecordIndex(archive.Records, normID)
		if idx < 0 {
			return false, false, ""
		}
		rec := &archive.Records[idx]
		if !conflictGuard.IsZero() && rec.UpdatedAt.After(conflictGuard) {
			return false, true, rec.ID
		}
		if t := strings.TrimSpace(op.Title); t != "" {
			rec.Title = t
		}
		if c := strutil.Truncate(strings.TrimSpace(op.Content), MaxContentRunes); c != "" {
			rec.Content = c
		}
		if len(op.Triggers) > 0 {
			rec.Triggers = NormalizeTriggers(op.Triggers)
		}
		if op.Source != "" {
			rec.Source = op.Source
		}
		rec.UpdatedAt = now
		return true, false, rec.ID

	case ActionDelete:
		normID := NormalizeID(op.ID)
		idx := findRecordIndex(archive.Records, normID)
		if idx < 0 {
			return false, false, ""
		}
		if !conflictGuard.IsZero() && archive.Records[idx].UpdatedAt.After(conflictGuard) {
			return false, true, archive.Records[idx].ID
		}
		removedID := archive.Records[idx].ID
		archive.Records = append(archive.Records[:idx], archive.Records[idx+1:]...)
		return true, false, removedID
	}
	return false, false, ""
}

func allocateNextID(archive *ArchiveData, prefix string) string {
	used := make(map[string]struct{}, len(archive.Records))
	for _, r := range archive.Records {
		used[NormalizeID(r.ID)] = struct{}{}
	}
	if archive.NextID <= 0 {
		archive.NextID = 1
	}
	for {
		cand := fmt.Sprintf("%s%d", prefix, archive.NextID)
		archive.NextID++
		if _, exists := used[NormalizeID(cand)]; !exists {
			return cand
		}
	}
}

func findRecordIndex(records []MemoryRecord, normID string) int {
	if normID == "" {
		return -1
	}
	for i := range records {
		if NormalizeID(records[i].ID) == normID {
			return i
		}
	}
	return -1
}

// RecordHitsForDir increments hit counters for the given IDs in dir under the domain lock.
// Deliberately does NOT alter UpdatedAt so hit tracking never looks like a user edit conflict.
func RecordHitsForDir(ctx context.Context, dir string, ids []string) error {
	if dir == "" || len(ids) == 0 {
		return nil
	}
	wanted := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		if norm := NormalizeID(id); norm != "" {
			wanted[norm] = struct{}{}
		}
	}
	if len(wanted) == 0 {
		return nil
	}

	return WithDomainLock(ctx, dir, func() error {
		archive, err := ReadArchive(dir)
		if err != nil {
			return err
		}
		now := time.Now()
		changed := false
		for i := range archive.Records {
			if _, ok := wanted[NormalizeID(archive.Records[i].ID)]; ok {
				archive.Records[i].HitCount++
				archive.Records[i].LastHitAt = now
				changed = true
			}
		}
		if !changed {
			return nil
		}
		return WriteArchive(dir, archive)
	})
}

// --- Legacy detection & safe backup ---

// HasLegacyFiles reports whether dir contains pre-redesign topic/inbox/index files.
func HasLegacyFiles(dir string) bool {
	if dir == "" {
		return false
	}
	for _, name := range []string{LegacyTopicsDir, InboxFile, InboxProcessingFile, LegacyIndexFile} {
		if fileutil.Exists(filepath.Join(dir, name)) {
			return true
		}
	}
	return false
}

// NeedsMigration reports whether dir has unmigrated legacy memory files.
func NeedsMigration(dir string) bool {
	if !HasLegacyFiles(dir) {
		return false
	}
	st := ReadState(dir)
	return !st.Migrated
}

// LegacyDoc holds one pre-redesign memory file read for migration.
type LegacyDoc struct {
	Name    string // e.g. "topics/desktop.md", "inbox.md"
	Content string
}

// ReadLegacyDocs reads all legacy topic files and inbox files from dir (or dir/legacy when fromBackup is true).
func ReadLegacyDocs(dir string, fromBackup bool) ([]LegacyDoc, error) {
	base := dir
	if fromBackup {
		base = filepath.Join(dir, LegacyDir)
	}
	var docs []LegacyDoc

	for _, single := range []string{InboxFile, InboxProcessingFile} {
		data, err := os.ReadFile(filepath.Join(base, single))
		if err == nil && strings.TrimSpace(string(data)) != "" {
			docs = append(docs, LegacyDoc{Name: single, Content: string(data)})
		}
	}

	topicsDir := filepath.Join(base, LegacyTopicsDir)
	entries, err := os.ReadDir(topicsDir)
	if err == nil {
		sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
				continue
			}
			data, readErr := os.ReadFile(filepath.Join(topicsDir, e.Name()))
			if readErr != nil || strings.TrimSpace(string(data)) == "" {
				continue
			}
			docs = append(docs, LegacyDoc{
				Name:    filepath.ToSlash(filepath.Join(LegacyTopicsDir, e.Name())),
				Content: string(data),
			})
		}
	}
	return docs, nil
}

// MoveLegacyToBackup moves pre-redesign files into dir/legacy/ (or dir/legacy-<ts>/ if legacy/ exists).
// Never deletes any file.
func MoveLegacyToBackup(dir string) (string, error) {
	items := []string{LegacyIndexFile, InboxFile, InboxProcessingFile, LegacyDreamStateFile, LegacyTopicsDir}
	var existing []string
	for _, name := range items {
		if fileutil.Exists(filepath.Join(dir, name)) {
			existing = append(existing, name)
		}
	}
	if len(existing) == 0 {
		return "", nil
	}

	backupDir := filepath.Join(dir, LegacyDir)
	if fileutil.Exists(backupDir) {
		backupDir = filepath.Join(dir, fmt.Sprintf("%s-%s", LegacyDir, time.Now().Format("20060102-150405")))
	}
	if err := os.MkdirAll(backupDir, 0o700); err != nil {
		return "", fmt.Errorf("memory: create backup dir %s: %w", backupDir, err)
	}

	for _, name := range existing {
		src := filepath.Join(dir, name)
		dst := filepath.Join(backupDir, name)
		if err := os.Rename(src, dst); err != nil {
			return backupDir, fmt.Errorf("memory: move %s to backup: %w", name, err)
		}
	}
	return backupDir, nil
}
