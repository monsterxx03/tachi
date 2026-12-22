package main

// Push-based terminal frame streaming with row-level diffs, explicit watch
// subscriptions, and list-change deduplication.
//
// Two separate channels replace the old pull-on-every-tick model:
//   - List changes (terminals_changed): emitted only when a terminal is created,
//     exits, or its tab/badge metadata (title, foreground, waitingInput, echoOff,
//     privacy, status) actually changes. Normal typing echo never triggers one.
//   - Screen frames (agent:terminal_frame / WS term_frame): rendered and pushed
//     ONLY while at least one client (desktop panel or mobile/remote socket) is
//     actively watching that specific terminal, using row-level diffs and
//     skipping plain-text formatting during live output.

import (
	"sync"

	"github.com/monsterxx03/tachi/pkg/termvt"
)

const (
	terminalListChangedEvent = "agent:terminals_changed"
	terminalFrameEvent       = "agent:terminal_frame"
	terminalClosedEvent      = "agent:terminal_closed"
)

// TerminalFrameVO carries a full or incremental row-level screen update for a
// watched terminal. Plain text is intentionally omitted from live frames and
// fetched on demand via GetTerminalPlain / GET .../terminals/{name}/plain.
type TerminalFrameVO struct {
	SessionID      string            `json:"sessionId,omitempty"`
	Name           string            `json:"name"`
	Kind           string            `json:"kind"`
	Dir            string            `json:"dir,omitempty"`
	Command        string            `json:"command"`
	Status         string            `json:"status"`
	Running        bool              `json:"running"`
	Interactive    bool              `json:"interactive"`
	ExitCode       int               `json:"exitCode"`
	StartedAt      string            `json:"startedAt"`
	FinishedAt     string            `json:"finishedAt,omitempty"`
	Title          string            `json:"title,omitempty"`
	Foreground     string            `json:"foreground,omitempty"`
	Cols           int               `json:"cols"`
	Rows           int               `json:"rows"`
	CursorX        int               `json:"cursorX"`
	CursorY        int               `json:"cursorY"`
	CursorVisible  bool              `json:"cursorVisible"`
	ScrollbackRows int               `json:"scrollbackRows"`
	EchoOff        bool              `json:"echoOff,omitempty"`
	Privacy        bool              `json:"privacy,omitempty"`
	WaitingInput   bool              `json:"waitingInput,omitempty"`
	WaitingReason  string            `json:"waitingReason,omitempty"`
	MouseTracking  bool              `json:"mouseTracking,omitempty"`
	MouseAnyMotion bool              `json:"mouseAnyMotion,omitempty"`
	HasOutput      bool              `json:"hasOutput,omitempty"`

	Version     uint64            `json:"version"`
	BaseVersion uint64            `json:"baseVersion,omitempty"`
	Full        bool              `json:"full,omitempty"`
	Style       *string           `json:"style,omitempty"`
	DropTop     int               `json:"dropTop,omitempty"`
	TotalRows   int               `json:"totalRows"`
	RowHTML     []string          `json:"rowHtml,omitempty"`
	Patches     []termvt.RowPatch `json:"patches,omitempty"`
}

type termKey struct {
	sessionID string
	name      string
}

// termListSig captures the fields displayed in the terminal tab strip and
// waiting-input badges so terminals_changed fires only when something visible
// in the list actually changed.
type termListSig struct {
	status        string
	running       bool
	interactive   bool
	exitCode      int
	title         string
	foreground    string
	echoOff       bool
	privacy       bool
	waitingInput  bool
	waitingReason string
}

type termFrameMetaSig struct {
	termListSig
	cols           int
	rows           int
	cursorX        int
	cursorY        int
	cursorVisible  bool
	scrollbackRows int
	mouseTracking  bool
	mouseAnyMotion bool
}

type termFrameTrack struct {
	mu      sync.Mutex
	version uint64
	style   string
	rows    []string
	lastSig termFrameMetaSig
}

type termStreamHub struct {
	mu          sync.Mutex
	localSess   string
	localName   string
	localVer    uint64
	tracks      map[termKey]*termFrameTrack
	listSigs    map[termKey]termListSig
}

func (h *termStreamHub) trackFor(key termKey) *termFrameTrack {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.tracks == nil {
		h.tracks = make(map[termKey]*termFrameTrack)
	}
	tr, ok := h.tracks[key]
	if !ok {
		tr = &termFrameTrack{}
		h.tracks[key] = tr
	}
	return tr
}

func (h *termStreamHub) deleteTrack(key termKey) (hadList bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.tracks, key)
	if h.listSigs != nil {
		_, hadList = h.listSigs[key]
		delete(h.listSigs, key)
	}
	if h.localSess == key.sessionID && h.localName == key.name {
		h.localVer = 0
	}
	return hadList
}

func (h *termStreamHub) updateListSig(key termKey, sig termListSig) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.listSigs == nil {
		h.listSigs = make(map[termKey]termListSig)
	}
	prev, ok := h.listSigs[key]
	if ok && prev == sig {
		return false
	}
	h.listSigs[key] = sig
	return true
}

func (h *termStreamHub) isLocalWatching(sessionID, name string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.localSess == sessionID && h.localName == name && sessionID != "" && name != ""
}

func listSigOfEntry(e TerminalEntryVO) termListSig {
	return termListSig{
		status:        e.Status,
		running:       e.Running,
		interactive:   e.Interactive,
		exitCode:      e.ExitCode,
		title:         e.Title,
		foreground:    e.Foreground,
		echoOff:       e.EchoOff,
		privacy:       e.Privacy,
		waitingInput:  e.WaitingInput,
		waitingReason: e.WaitingReason,
	}
}

func frameMetaSigOf(f *TerminalFrameVO) termFrameMetaSig {
	return termFrameMetaSig{
		termListSig: termListSig{
			status:        f.Status,
			running:       f.Running,
			interactive:   f.Interactive,
			exitCode:      f.ExitCode,
			title:         f.Title,
			foreground:    f.Foreground,
			echoOff:       f.EchoOff,
			privacy:       f.Privacy,
			waitingInput:  f.WaitingInput,
			waitingReason: f.WaitingReason,
		},
		cols:           f.Cols,
		rows:           f.Rows,
		cursorX:        f.CursorX,
		cursorY:        f.CursorY,
		cursorVisible:  f.CursorVisible,
		scrollbackRows: f.ScrollbackRows,
		mouseTracking:  f.MouseTracking,
		mouseAnyMotion: f.MouseAnyMotion,
	}
}

// hasTermWatchers reports whether either the local desktop panel or any
// connected mobile/remote WebSocket is actively watching (sessionID, name).
func (d *desktopApp) hasTermWatchers(sessionID, name string) bool {
	if d.termStream.isLocalWatching(sessionID, name) {
		return true
	}
	m := d.mobileServer()
	if m == nil {
		return false
	}
	return m.hasTermWatcher(sessionID, name)
}

func (d *desktopApp) emitTerminalsChanged(sessionID, name string) {
	d.emit(terminalListChangedEvent, map[string]any{
		"sessionId": sessionID,
		"name":      name,
	})
	d.mobileNotify(sessionID, map[string]any{
		"type": mobileEvTerminalsChanged,
		"name": name,
	})
}

func (d *desktopApp) emitTerminalClosed(sessionID, name string) {
	if d.termStream.isLocalWatching(sessionID, name) {
		d.emit(terminalClosedEvent, map[string]any{
			"sessionId": sessionID,
			"name":      name,
		})
	}
	if m := d.mobileServer(); m != nil {
		m.notifyTermClosed(sessionID, name)
	}
}

// captureRenderedTerminal reads the current visual screen state (HTML + meta,
// without formatting plain text for user shells) along with parsed rows.
func (d *desktopApp) captureRenderedTerminal(sessionID, name string) (base *TerminalFrameVO, style string, rows []string) {
	if ut := d.findUserShell(sessionID, name); ut != nil {
		snap := ut.renderSnapshot()
		if snap == nil {
			return nil, "", nil
		}
		return frameBaseFromSnapshot(sessionID, snap)
	}
	a, _ := d.agentOf(sessionID)
	if a == nil || a.Config.ProcessManager == nil {
		return nil, "", nil
	}
	snap, ok := a.Config.ProcessManager.TerminalSnapshot(name)
	if !ok || snap == nil {
		return nil, "", nil
	}
	vo := &TerminalSnapshotVO{
		Name:           snap.Name,
		Kind:           termKindTask,
		Command:        snap.Command,
		Status:         string(snap.Status),
		Running:        snap.Running,
		Interactive:    snap.Interactive,
		ExitCode:       snap.ExitCode,
		StartedAt:      snap.StartedAt,
		FinishedAt:     snap.FinishedAt,
		Title:          snap.Title,
		Foreground:     snap.Foreground,
		Cols:           int(snap.Cols),
		Rows:           int(snap.Rows),
		CursorX:        int(snap.CursorX),
		CursorY:        int(snap.CursorY),
		CursorVisible:  snap.CursorVisible,
		ScrollbackRows: int(snap.ScrollbackRows),
		Plain:          snap.Plain,
		HTML:           snap.HTML,
		EchoOff:        snap.EchoOff,
		Privacy:        snap.Privacy,
		WaitingInput:   snap.WaitingInput,
		WaitingReason:  snap.WaitingReason,
		MouseTracking:  snap.MouseTracking,
		MouseAnyMotion: snap.MouseAnyMotion,
	}
	return frameBaseFromSnapshot(sessionID, vo)
}

func frameBaseFromSnapshot(sessionID string, snap *TerminalSnapshotVO) (base *TerminalFrameVO, style string, rows []string) {
	st, parsed, ok := termvt.ParseHTMLRows(snap.HTML)
	if !ok {
		st = ""
		parsed = termvt.PlainToRows(snap.Plain)
	}
	if parsed == nil {
		parsed = []string{}
	}
	base = &TerminalFrameVO{
		SessionID:      sessionID,
		Name:           snap.Name,
		Kind:           snap.Kind,
		Dir:            snap.Dir,
		Command:        snap.Command,
		Status:         snap.Status,
		Running:        snap.Running,
		Interactive:    snap.Interactive,
		ExitCode:       snap.ExitCode,
		StartedAt:      snap.StartedAt,
		FinishedAt:     snap.FinishedAt,
		Title:          snap.Title,
		Foreground:     snap.Foreground,
		Cols:           snap.Cols,
		Rows:           snap.Rows,
		CursorX:        snap.CursorX,
		CursorY:        snap.CursorY,
		CursorVisible:  snap.CursorVisible,
		ScrollbackRows: snap.ScrollbackRows,
		EchoOff:        snap.EchoOff,
		Privacy:        snap.Privacy,
		WaitingInput:   snap.WaitingInput,
		WaitingReason:  snap.WaitingReason,
		MouseTracking:  snap.MouseTracking,
		MouseAnyMotion: snap.MouseAnyMotion,
		HasOutput:      termvt.HasVisibleRowContent(parsed),
	}
	return base, st, parsed
}

func (d *desktopApp) lookupTerminalEntry(sessionID, name string) (TerminalEntryVO, bool) {
	if ut := d.findUserShell(sessionID, name); ut != nil {
		return ut.entry(), true
	}
	a, _ := d.agentOf(sessionID)
	if a == nil || a.Config.ProcessManager == nil {
		return TerminalEntryVO{}, false
	}
	e, ok := a.Config.ProcessManager.TerminalEntryByName(name)
	if !ok {
		return TerminalEntryVO{}, false
	}
	return TerminalEntryVO{
		Name:          e.Name,
		Kind:          termKindTask,
		Command:       e.Command,
		Status:        string(e.Status),
		Running:       e.Running,
		Interactive:   e.Interactive,
		ExitCode:      e.ExitCode,
		StartedAt:     e.StartedAt,
		FinishedAt:    e.FinishedAt,
		Title:         e.Title,
		Foreground:    e.Foreground,
		EchoOff:       e.EchoOff,
		Privacy:       e.Privacy,
		WaitingInput:  e.WaitingInput,
		WaitingReason: e.WaitingReason,
	}, true
}

// buildTerminalFramePair updates the terminal's frame tracker and produces both
// a full frame and (when applicable) a compact diff frame from version-1 -> version.
// Returns changed=false when nothing visually changed since the previous version.
func (d *desktopApp) buildTerminalFramePair(sessionID, name string, forceFull bool) (fullFrame, diffFrame *TerminalFrameVO, changed bool) {
	key := termKey{sessionID: sessionID, name: name}
	tr := d.termStream.trackFor(key)
	tr.mu.Lock()
	defer tr.mu.Unlock()

	base, style, rows := d.captureRenderedTerminal(sessionID, name)
	if base == nil {
		return nil, nil, false
	}
	metaSig := frameMetaSigOf(base)

	var prevRows []string
	if tr.version > 0 {
		prevRows = tr.rows
	}
	diff := termvt.ComputeDiff(tr.style, prevRows, style, rows)

	noVisualChange := tr.version > 0 &&
		!diff.Full &&
		diff.DropTop == 0 &&
		len(diff.Patches) == 0 &&
		diff.Style == nil &&
		diff.TotalRows == len(tr.rows) &&
		metaSig == tr.lastSig

	if noVisualChange {
		if !forceFull {
			return nil, nil, false
		}
		st := tr.style
		copied := append([]string(nil), tr.rows...)
		f := *base
		f.Version = tr.version
		f.Full = true
		f.Style = &st
		f.TotalRows = len(copied)
		f.RowHTML = copied
		return &f, &f, true
	}

	prevVer := tr.version
	tr.version++
	tr.style = style
	tr.rows = rows
	tr.lastSig = metaSig

	stFull := style
	copiedRows := append([]string(nil), rows...)
	full := *base
	full.Version = tr.version
	full.Full = true
	full.Style = &stFull
	full.TotalRows = len(copiedRows)
	full.RowHTML = copiedRows

	if diff.Full || prevVer == 0 {
		return &full, &full, true
	}
	inc := *base
	inc.Version = tr.version
	inc.BaseVersion = prevVer
	inc.Full = false
	inc.Style = diff.Style
	inc.DropTop = diff.DropTop
	inc.TotalRows = diff.TotalRows
	inc.Patches = diff.Patches
	return &full, &inc, true
}

// handleTerminalUpdate is the single coalesced handler for both user shells and
// AI background/foreground terminals.
func (d *desktopApp) handleTerminalUpdate(sessionID, name string) {
	if sessionID == "" || name == "" {
		return
	}
	key := termKey{sessionID: sessionID, name: name}

	if !d.hasTermWatchers(sessionID, name) {
		entry, ok := d.lookupTerminalEntry(sessionID, name)
		if !ok {
			if d.termStream.deleteTrack(key) {
				d.emitTerminalsChanged(sessionID, name)
			}
			return
		}
		if d.termStream.updateListSig(key, listSigOfEntry(entry)) {
			d.emitTerminalsChanged(sessionID, name)
		}
		return
	}

	full, diff, ok := d.buildTerminalFramePair(sessionID, name, false)
	if full == nil {
		// Terminal vanished or nothing visually changed — check existence.
		if !ok {
			if entry, exists := d.lookupTerminalEntry(sessionID, name); !exists {
				d.handleTerminalRemoved(sessionID, name)
			} else if d.termStream.updateListSig(key, listSigOfEntry(entry)) {
				d.emitTerminalsChanged(sessionID, name)
			}
		}
		return
	}

	// Emit list change only if tab-visible metadata changed.
	if d.termStream.updateListSig(key, frameMetaSigOf(full).termListSig) {
		d.emitTerminalsChanged(sessionID, name)
	}

	// Push to desktop local watcher if it is watching this terminal.
	d.termStream.mu.Lock()
	var localPayload *TerminalFrameVO
	if d.termStream.localSess == sessionID && d.termStream.localName == name {
		if diff != nil && !diff.Full && d.termStream.localVer > 0 && diff.BaseVersion == d.termStream.localVer {
			localPayload = diff
		} else {
			localPayload = full
		}
		d.termStream.localVer = localPayload.Version
	}
	d.termStream.mu.Unlock()
	if localPayload != nil {
		d.emit(terminalFrameEvent, localPayload)
	}

	// Push to any mobile/remote WS connections watching this terminal via their
	// isolated per-connection slot (never competing with the chat event queue).
	if m := d.mobileServer(); m != nil {
		m.pushTermFrame(full, diff)
	}
}

// handleTerminalRemoved clears tracked state for a terminal that exited or was
// dismissed and notifies list subscribers + active watchers.
func (d *desktopApp) handleTerminalRemoved(sessionID, name string) {
	if sessionID == "" || name == "" {
		return
	}
	key := termKey{sessionID: sessionID, name: name}
	d.termStream.deleteTrack(key)
	d.emitTerminalsChanged(sessionID, name)
	d.emitTerminalClosed(sessionID, name)
}

// watchLocalTerminal updates the desktop panel's watched terminal and returns
// its current full frame synchronously (or nil on unwatch / missing terminal).
func (d *desktopApp) watchLocalTerminal(sessionID, name string) *TerminalFrameVO {
	d.termStream.mu.Lock()
	d.termStream.localSess = sessionID
	d.termStream.localName = name
	d.termStream.localVer = 0
	d.termStream.mu.Unlock()

	if sessionID == "" || name == "" {
		return nil
	}
	full, _, ok := d.buildTerminalFramePair(sessionID, name, true)
	if !ok || full == nil {
		return nil
	}
	d.termStream.mu.Lock()
	if d.termStream.localSess == sessionID && d.termStream.localName == name {
		d.termStream.localVer = full.Version
	}
	d.termStream.mu.Unlock()
	return full
}
