package main

// User-opened auxiliary shells (Phase 3): interactive shells launched directly
// by the user in a session's working directory from the right-side terminal
// panel. Kept separate from agent ProcessManager so user shells never pollute
// AI background-task lists, never trigger idle wakes, and never emit
// manual-stop notices to the model.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/monsterxx03/tachi/agent/tools"
	"github.com/monsterxx03/tachi/pkg/termvt"
)

const (
	termKindTask  = "task"
	termKindShell = "shell"

	userTermCoalesce = 20 * time.Millisecond
)

type userTerminal struct {
	name      string
	sessionID string
	dir       string
	command   string
	startedAt time.Time
	sess      *termvt.Session

	running atomic.Bool
	privacy atomic.Bool

	mu        sync.Mutex
	finalSnap *TerminalSnapshotVO
}

type userTerminalStore struct {
	mu         sync.Mutex
	bySess     map[string][]*userTerminal
	seq        map[string]int
	coalescers map[string]*termvt.Coalescer
}

func resolveUserShell() string {
	if sh := os.Getenv("SHELL"); sh != "" {
		if st, err := os.Stat(sh); err == nil && !st.IsDir() {
			return sh
		}
	}
	for _, candidate := range []string{"/bin/zsh", "/bin/bash", "/bin/sh"} {
		if st, err := os.Stat(candidate); err == nil && !st.IsDir() {
			return candidate
		}
	}
	return "/bin/sh"
}

func (d *desktopApp) resolveShellWorkDir(sessionID string) string {
	if sessionID != "" {
		if primary, _ := d.sessionRoots(sessionID); primary != "" {
			if st, err := os.Stat(primary); err == nil && st.IsDir() {
				return primary
			}
		}
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return home
	}
	return "/"
}

func (d *desktopApp) userTermCoalescer(sessionID, name string) *termvt.Coalescer {
	key := sessionID + "\x00" + name
	d.userTerms.mu.Lock()
	defer d.userTerms.mu.Unlock()
	if d.userTerms.coalescers == nil {
		d.userTerms.coalescers = make(map[string]*termvt.Coalescer)
	}
	if c, ok := d.userTerms.coalescers[key]; ok {
		return c
	}
	c := termvt.NewCoalescer(userTermCoalesce, func() {
		d.handleTerminalUpdate(sessionID, name)
	})
	d.userTerms.coalescers[key] = c
	return c
}

func (d *desktopApp) stopUserTermCoalescer(sessionID, name string) {
	key := sessionID + "\x00" + name
	d.userTerms.mu.Lock()
	c := d.userTerms.coalescers[key]
	delete(d.userTerms.coalescers, key)
	d.userTerms.mu.Unlock()
	if c != nil {
		c.Stop()
	}
}

func (d *desktopApp) scheduleUserTermUpdate(sessionID, name string) {
	d.userTermCoalescer(sessionID, name).Trigger()
}

func (d *desktopApp) emitUserTermUpdateNow(sessionID, name string) {
	d.userTermCoalescer(sessionID, name).TriggerNow()
}

func (d *desktopApp) startUserShell(sessionID string) (string, string) {
	if sessionID == "" {
		return "", "请先打开一个会话"
	}

	shell := resolveUserShell()
	dir := d.resolveShellWorkDir(sessionID)

	d.userTerms.mu.Lock()
	if d.userTerms.seq == nil {
		d.userTerms.seq = make(map[string]int)
	}
	d.userTerms.seq[sessionID]++
	name := fmt.Sprintf("shell-%d", d.userTerms.seq[sessionID])
	d.userTerms.mu.Unlock()

	sess, err := termvt.Start(context.Background(), termvt.StartOptions{
		Command: shell,
		Dir:     dir,
		Env:     os.Environ(),
		Cols:    defaultDesktopTermCols,
		Rows:    defaultDesktopTermRows,
		// Keep the user's real pager: an auxiliary shell is an interactive
		// terminal a person is looking at (less/q work), unlike the commands
		// the AI runs, which must never block on one.
		DisablePager: false,
		OnUpdate: func() {
			d.scheduleUserTermUpdate(sessionID, name)
		},
	})
	if err != nil {
		return "", fmt.Sprintf("启动终端失败：%v", err)
	}

	ut := &userTerminal{
		name:      name,
		sessionID: sessionID,
		dir:       dir,
		command:   filepath.Base(shell),
		startedAt: time.Now(),
		sess:      sess,
	}
	ut.running.Store(true)

	d.userTerms.mu.Lock()
	if d.userTerms.bySess == nil {
		d.userTerms.bySess = make(map[string][]*userTerminal)
	}
	d.userTerms.bySess[sessionID] = append(d.userTerms.bySess[sessionID], ut)
	d.userTerms.mu.Unlock()

	go func() {
		code, waitErr := sess.Wait()
		status := "exited"
		if waitErr != nil {
			var exitErr *exec.ExitError
			if !errors.As(waitErr, &exitErr) {
				status = "error"
			}
		}
		ut.finalize(status, code)
		_ = sess.Close()
		d.stopUserTermCoalescer(sessionID, name)
		d.removeUserShell(sessionID, ut)
		d.handleTerminalRemoved(sessionID, name)
	}()

	d.emitUserTermUpdateNow(sessionID, name)
	return name, ""
}

func (ut *userTerminal) finalize(status string, exitCode int) {
	ut.mu.Lock()
	if ut.finalSnap != nil {
		ut.mu.Unlock()
		return
	}
	ut.running.Store(false)
	snap := &TerminalSnapshotVO{
		Name:        ut.name,
		Kind:        termKindShell,
		Dir:         ut.dir,
		Command:     ut.command,
		Status:      status,
		Running:     false,
		Interactive: false,
		ExitCode:    exitCode,
		StartedAt:   ut.startedAt.Format(time.RFC3339),
		FinishedAt:  time.Now().Format(time.RFC3339),
		Privacy:     ut.privacy.Load(),
	}
	if raw, err := ut.sess.Snapshot(); err == nil {
		snap.Title = raw.Title
		snap.Cols = int(raw.Cols)
		snap.Rows = int(raw.Rows)
		snap.Plain = raw.Plain
		snap.HTML = raw.HTML
	}
	ut.finalSnap = snap
	ut.mu.Unlock()
}

func (ut *userTerminal) snapshot() *TerminalSnapshotVO {
	return ut.captureSnapshot(true)
}

func (ut *userTerminal) renderSnapshot() *TerminalSnapshotVO {
	return ut.captureSnapshot(false)
}

func (ut *userTerminal) plainText() string {
	ut.mu.Lock()
	if ut.finalSnap != nil {
		p := ut.finalSnap.Plain
		ut.mu.Unlock()
		return p
	}
	ut.mu.Unlock()
	p, err := ut.sess.PlainText()
	if err != nil {
		return ""
	}
	return p
}

func (ut *userTerminal) captureSnapshot(includePlain bool) *TerminalSnapshotVO {
	ut.mu.Lock()
	if ut.finalSnap != nil {
		copied := *ut.finalSnap
		ut.mu.Unlock()
		return &copied
	}
	ut.mu.Unlock()

	var (
		raw termvt.Snapshot
		err error
	)
	if includePlain {
		raw, err = ut.sess.Snapshot()
	} else {
		raw, err = ut.sess.RenderSnapshot()
	}
	if err != nil {
		return nil
	}
	isRunning := ut.running.Load() && raw.Running
	return &TerminalSnapshotVO{
		Name:           ut.name,
		Kind:           termKindShell,
		Dir:            ut.dir,
		Command:        ut.command,
		Status:         "running",
		Running:        isRunning,
		Interactive:    isRunning,
		ExitCode:       raw.ExitCode,
		StartedAt:      ut.startedAt.Format(time.RFC3339),
		Title:          raw.Title,
		Foreground:     raw.Foreground,
		Cols:           int(raw.Cols),
		Rows:           int(raw.Rows),
		CursorX:        int(raw.Cursor.X),
		CursorY:        int(raw.Cursor.Y),
		CursorVisible:  isRunning && raw.Cursor.Visible,
		ScrollbackRows: int(raw.ScrollbackRows),
		Plain:          raw.Plain,
		HTML:           raw.HTML,
		EchoOff:        isRunning && raw.EchoOff,
		Privacy:        ut.privacy.Load(),
		MouseTracking:  isRunning && raw.MouseTracking,
		MouseAnyMotion: isRunning && raw.MouseAnyMotion,
	}
}

func (ut *userTerminal) entry() TerminalEntryVO {
	ut.mu.Lock()
	if ut.finalSnap != nil {
		s := ut.finalSnap
		ut.mu.Unlock()
		return TerminalEntryVO{
			Name:       s.Name,
			Kind:       termKindShell,
			Dir:        s.Dir,
			Command:    s.Command,
			Status:     s.Status,
			Running:    false,
			ExitCode:   s.ExitCode,
			StartedAt:  s.StartedAt,
			FinishedAt: s.FinishedAt,
			Title:      s.Title,
			Privacy:    s.Privacy,
		}
	}
	ut.mu.Unlock()

	isRunning := ut.running.Load()
	var title, fg string
	if isRunning {
		title = ut.sess.Title()
		fg = ut.sess.ForegroundProcess()
	}
	return TerminalEntryVO{
		Name:        ut.name,
		Kind:        termKindShell,
		Dir:         ut.dir,
		Command:     ut.command,
		Status:      "running",
		Running:     isRunning,
		Interactive: isRunning,
		StartedAt:   ut.startedAt.Format(time.RFC3339),
		Title:       title,
		Foreground:  fg,
		EchoOff:     isRunning && ut.sess.IsEchoOff(),
		Privacy:     ut.privacy.Load(),
	}
}

func (d *desktopApp) findUserShell(sessionID, name string) *userTerminal {
	d.userTerms.mu.Lock()
	defer d.userTerms.mu.Unlock()
	for _, ut := range d.userTerms.bySess[sessionID] {
		if ut.name == name {
			return ut
		}
	}
	return nil
}

func (d *desktopApp) removeUserShell(sessionID string, target *userTerminal) {
	d.userTerms.mu.Lock()
	list := d.userTerms.bySess[sessionID]
	for i, ut := range list {
		if ut == target {
			d.userTerms.bySess[sessionID] = append(list[:i], list[i+1:]...)
			break
		}
	}
	d.userTerms.mu.Unlock()
}

func (d *desktopApp) listUserShells(sessionID string) []TerminalEntryVO {
	d.userTerms.mu.Lock()
	list := append([]*userTerminal(nil), d.userTerms.bySess[sessionID]...)
	d.userTerms.mu.Unlock()

	// Chronological order (oldest → newest) so newly opened shells appear at the rightmost tab.
	out := make([]TerminalEntryVO, 0, len(list))
	for _, ut := range list {
		out = append(out, ut.entry())
	}
	return out
}

func (d *desktopApp) stopUserShell(sessionID, name string) (string, bool) {
	ut := d.findUserShell(sessionID, name)
	if ut == nil {
		return "", false
	}
	ut.finalize("killed", -1)
	d.stopUserTermCoalescer(sessionID, name)
	d.removeUserShell(sessionID, ut)
	d.handleTerminalRemoved(sessionID, name)
	// Closing the pty waits for the child to exit (up to termvt's 2s grace before SIGKILL), and
	// the reader's click must not: the tab is gone from the list already, so the process goes
	// down in the background.
	go func() { _ = ut.sess.Close() }()
	return "已停止 " + name, true
}

func (d *desktopApp) dismissUserShell(sessionID, name string) (bool, bool) {
	d.userTerms.mu.Lock()
	list := d.userTerms.bySess[sessionID]
	idx := -1
	for i, ut := range list {
		if ut.name == name {
			idx = i
			break
		}
	}
	if idx < 0 {
		d.userTerms.mu.Unlock()
		return false, false
	}
	ut := list[idx]
	d.userTerms.bySess[sessionID] = append(list[:idx], list[idx+1:]...)
	d.userTerms.mu.Unlock()

	d.stopUserTermCoalescer(sessionID, name)
	if ut.running.Load() {
		ut.finalize("killed", -1)
		// Same reason as stopUserShell: the wait for the child belongs off the click's path.
		go func() { _ = ut.sess.Close() }()
	}
	d.handleTerminalRemoved(sessionID, name)
	return true, true
}

// closeAllUserTerminals cleanly shuts down every auxiliary shell started across
// all sessions when the desktop app exits.
func (d *desktopApp) closeAllUserTerminals() {
	d.userTerms.mu.Lock()
	var all []*userTerminal
	for _, list := range d.userTerms.bySess {
		all = append(all, list...)
	}
	d.userTerms.bySess = nil
	for _, c := range d.userTerms.coalescers {
		c.Stop()
	}
	d.userTerms.coalescers = nil
	d.userTerms.mu.Unlock()

	for _, ut := range all {
		ut.finalize("killed", -1)
		_ = ut.sess.Close()
	}
}

// desktopUserTerminalProvider exposes user-opened auxiliary shells to the agent
// with read-only access and strict privacy / password-input guards.
type desktopUserTerminalProvider struct {
	d *desktopApp
}

func (d *desktopApp) userTerminalProvider() tools.UserTerminalProvider {
	return &desktopUserTerminalProvider{d: d}
}

func (p *desktopUserTerminalProvider) ListUserTerminals(sessionID string) []tools.UserTerminalInfo {
	entries := p.d.listUserShells(sessionID)
	out := make([]tools.UserTerminalInfo, 0, len(entries))
	for _, e := range entries {
		out = append(out, tools.UserTerminalInfo{
			Name:       e.Name,
			Dir:        e.Dir,
			Command:    e.Command,
			Title:      e.Title,
			Foreground: e.Foreground,
			Running:    e.Running,
			Privacy:    e.Privacy,
			EchoOff:    e.EchoOff,
		})
	}
	return out
}

func (p *desktopUserTerminalProvider) ReadUserTerminal(sessionID, name string) (*tools.UserTerminalSnapshot, error) {
	ut := p.d.findUserShell(sessionID, name)
	if ut == nil {
		return nil, fmt.Errorf("terminal %q not found in this session", name)
	}
	entry := ut.entry()
	snap := &tools.UserTerminalSnapshot{
		UserTerminalInfo: tools.UserTerminalInfo{
			Name:       entry.Name,
			Dir:        entry.Dir,
			Command:    entry.Command,
			Title:      entry.Title,
			Foreground: entry.Foreground,
			Running:    entry.Running,
			Privacy:    entry.Privacy,
			EchoOff:    entry.EchoOff,
		},
	}
	if snap.Privacy || snap.EchoOff {
		return snap, nil
	}
	snap.Plain = ut.plainText()
	// Re-check after snapshot capture in case privacy mode or echo-off toggled concurrently.
	if ut.privacy.Load() || (ut.running.Load() && ut.sess.IsEchoOff()) {
		snap.Plain = ""
		snap.Privacy = ut.privacy.Load()
		snap.EchoOff = ut.running.Load() && ut.sess.IsEchoOff()
	}
	return snap, nil
}
