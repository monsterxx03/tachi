package tools

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/monsterxx03/tachi/pkg/fileutil"
)

type trackedFileState struct {
	mtime time.Time
	size  int64
}

// FileTracker tracks the last-seen mtime and size of files read or written by
// the agent within a session. Before EditFile or WriteFile modifies an existing
// file that the session previously read/wrote, CheckFresh detects external
// modifications on disk so the model re-reads instead of silently clobbering
// concurrent user/linter/formatter edits.
type FileTracker struct {
	mu    sync.RWMutex
	files map[string]trackedFileState // key: sessionID + "\x00" + canonicalPath
}

// NewFileTracker creates an empty FileTracker.
func NewFileTracker() *FileTracker {
	return &FileTracker{
		files: make(map[string]trackedFileState),
	}
}

func fileTrackerKey(sessionID, path string) string {
	canon, err := fileutil.CanonicalPath(path)
	if err != nil {
		canon = filepath.Clean(path)
	}
	return sessionID + "\x00" + canon
}

// Record stores the observed mtime and size for path in sessionID.
func (ft *FileTracker) Record(sessionID, path string, mtime time.Time, size int64) {
	if ft == nil || path == "" {
		return
	}
	key := fileTrackerKey(sessionID, path)
	ft.mu.Lock()
	ft.files[key] = trackedFileState{mtime: mtime, size: size}
	ft.mu.Unlock()
}

// RecordStat stats path and records its mtime/size if it exists.
func (ft *FileTracker) RecordStat(sessionID, path string) {
	if ft == nil || path == "" {
		return
	}
	if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
		ft.Record(sessionID, path, info.ModTime(), info.Size())
	}
}

// CheckFresh verifies that if path was previously read/written in sessionID,
// its on-disk mtime and size have not changed externally since then.
// Files never recorded in this session return nil (allowing blind writes/tests).
func (ft *FileTracker) CheckFresh(sessionID, path string) error {
	if ft == nil || path == "" {
		return nil
	}
	key := fileTrackerKey(sessionID, path)
	ft.mu.RLock()
	prev, ok := ft.files[key]
	ft.mu.RUnlock()
	if !ok {
		return nil
	}
	info, err := os.Stat(path)
	if err != nil {
		// File removed externally; let the tool's own error/create path handle it.
		return nil
	}
	if !prev.mtime.Equal(info.ModTime()) || prev.size != info.Size() {
		return fmt.Errorf("file %s has been modified on disk since it was last read (mtime/size changed) — use ReadFile to inspect the latest contents before editing", path)
	}
	return nil
}

// Clear drops all tracked file entries (called on /new, /compact, /trim, /rewind).
func (ft *FileTracker) Clear() {
	if ft == nil {
		return
	}
	ft.mu.Lock()
	clear(ft.files)
	ft.mu.Unlock()
}
