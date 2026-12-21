package browser

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	handoffDefaultTimeout = 5 * time.Minute
	handoffMaxTimeout     = 15 * time.Minute
	maxRecentDownloads    = 10
	maxRecentDialogNotes  = 10
)

// HandoffState is included in browser.State when the agent has paused and asked
// the user to complete an action in the browser panel (login, QR code, CAPTCHA).
type HandoffState struct {
	Active bool   `json:"active"`
	Prompt string `json:"prompt"`
}

// ActionCue describes an agent-driven spatial action (click, drag, hover, etc.)
// so the desktop browser panel can render a short-lived visual highlight where
// the AI acted.
type ActionCue struct {
	Scope string  `json:"scope,omitempty"`
	Kind  string  `json:"kind"` // click | dblclick | rightclick | hover | drag | type | scroll
	X     float64 `json:"x"`
	Y     float64 `json:"y"`
	ToX   float64 `json:"toX,omitempty"`
	ToY   float64 `json:"toY,omitempty"`
	PageW float64 `json:"pageW,omitempty"`
	PageH float64 `json:"pageH,omitempty"`
	Label string  `json:"label,omitempty"`
	Seq   int64   `json:"seq"`
}

type takeoverState struct {
	ch      chan struct{}
	waiting bool // true once an AI tool call is blocked waiting for user handback
}

// DialogInfo describes an open JavaScript dialog (confirm, prompt, beforeunload)
// that is waiting for a user or agent decision.
type DialogInfo struct {
	Type          string `json:"type"` // confirm | prompt | beforeunload
	Message       string `json:"message"`
	DefaultPrompt string `json:"defaultPrompt,omitempty"`
	URL           string `json:"url,omitempty"`
}

// DownloadInfo describes a file download tracked by the managed browser.
type DownloadInfo struct {
	ID            string  `json:"id"`
	Filename      string  `json:"filename"`
	URL           string  `json:"url"`
	Path          string  `json:"path,omitempty"`
	State         string  `json:"state"` // inProgress | completed | canceled
	ReceivedBytes float64 `json:"receivedBytes"`
	TotalBytes    float64 `json:"totalBytes"`
	dismissed     bool
	lastNotify    time.Time
}

type handoffResolution struct {
	done bool
}

type handoffWaiter struct {
	prompt string
	ch     chan handoffResolution
}

// DownloadDir returns the directory where the managed browser saves downloads.
func (m *Manager) DownloadDir() string {
	return filepath.Join(m.dir, "downloads")
}

func (m *Manager) configureDownloadsLocked(conn *cdpConn, attached bool) {
	if attached {
		// Do not override the user's daily Chrome download directory; only
		// observe download events.
		_ = conn.call("", "Browser.setDownloadBehavior", map[string]any{
			"behavior":      "default",
			"eventsEnabled": true,
		}, nil)
		return
	}
	dlDir := m.DownloadDir()
	if err := os.MkdirAll(dlDir, 0o755); err != nil {
		return
	}
	_ = conn.call("", "Browser.setDownloadBehavior", map[string]any{
		"behavior":      "allow",
		"downloadPath":  dlDir,
		"eventsEnabled": true,
	}, nil)
}

// --- Handoff (human takeover) ---

// Handoff pauses the caller until the user finishes an action in the browser
// panel (clicking Continue or Cancel), ctx is cancelled, or timeout expires.
// opMu is NOT held while waiting so the user has full interactive control.
func (m *Manager) Handoff(ctx context.Context, prompt string, timeout time.Duration) (string, error) {
	prompt = strings.TrimSpace(prompt)
	if prompt == "" {
		prompt = "请在浏览器面板中完成操作，完成后点击「继续」"
	}
	if timeout <= 0 {
		timeout = handoffDefaultTimeout
	}
	if timeout > handoffMaxTimeout {
		timeout = handoffMaxTimeout
	}

	scope := ScopeFromContext(ctx)

	// Ensure Chrome and a tab for this scope exist so the panel has something to show.
	m.opMu.Lock()
	_, err := m.ensurePageForScopeLocked(scope)
	m.opMu.Unlock()
	if err != nil {
		return "", err
	}

	waiter := &handoffWaiter{
		prompt: prompt,
		ch:     make(chan handoffResolution, 1),
	}
	m.handoffMu.Lock()
	if m.handoffs == nil {
		m.handoffs = map[string]*handoffWaiter{}
	}
	if prev := m.handoffs[scope]; prev != nil {
		// Unblock any stale waiter for this scope before replacing it.
		select {
		case prev.ch <- handoffResolution{done: false}:
		default:
		}
	}
	m.handoffs[scope] = waiter
	m.handoffMu.Unlock()
	m.notifyState()

	defer func() {
		m.handoffMu.Lock()
		if m.handoffs[scope] == waiter {
			delete(m.handoffs, scope)
		}
		m.handoffMu.Unlock()
		m.notifyState()
	}()

	timer := time.NewTimer(timeout)
	defer timer.Stop()

	select {
	case res := <-waiter.ch:
		if !res.done {
			return "User cancelled browser handoff; do not retry automatically — ask the user how to proceed.", nil
		}
	case <-ctx.Done():
		return "", ctx.Err()
	case <-timer.C:
		return "", fmt.Errorf("timed out after %s waiting for user handoff (%s)", timeout, prompt)
	}

	// User finished — capture fresh page state and compact refs so the agent can
	// continue immediately in one turn.
	m.opMu.Lock()
	page := m.activePageForScopeLocked(scope)
	var title, url, outline string
	if page != nil {
		if dlg := page.getPendingDialog(); dlg != nil {
			outline = formatPendingDialog(dlg)
		} else {
			page.refreshInfo()
			if text, refs, err := page.snapshot(detailCompact, ""); err == nil {
				page.mu.Lock()
				page.refs = refs
				page.lastSnapshot = text
				page.mu.Unlock()
				outline = text
			}
		}
		page.mu.Lock()
		title, url = page.title, page.url
		page.mu.Unlock()
	}
	m.opMu.Unlock()
	m.notifyState()

	if title == "" {
		title = url
	}
	if outline != "" {
		return fmt.Sprintf("User completed browser handoff.\nPage: %s\nURL: %s\n\n%s", title, url, outline), nil
	}
	return fmt.Sprintf("User completed browser handoff.\nPage: %s\nURL: %s", title, url), nil
}

// ResolveHandoff finishes the active browser handoff for the currently viewed
// scope (done=true for Continue, done=false for Cancel). Safe to call from the
// WS panel even when no handoff is active.
func (m *Manager) ResolveHandoff(done bool) {
	m.ResolveHandoffForScope(m.currentViewScope(), done)
}

// ResolveHandoffForScope finishes the active browser handoff for scope.
func (m *Manager) ResolveHandoffForScope(scope string, done bool) {
	scope = strings.TrimSpace(scope)
	m.handoffMu.Lock()
	w := m.handoffs[scope]
	if w != nil {
		delete(m.handoffs, scope)
	}
	m.handoffMu.Unlock()
	if w != nil {
		select {
		case w.ch <- handoffResolution{done: done}:
		default:
		}
		m.notifyState()
	}
}

func (m *Manager) resolveAllHandoffs(done bool) {
	m.handoffMu.Lock()
	waiters := make([]*handoffWaiter, 0, len(m.handoffs))
	for sc, w := range m.handoffs {
		waiters = append(waiters, w)
		delete(m.handoffs, sc)
	}
	m.handoffMu.Unlock()
	for _, w := range waiters {
		select {
		case w.ch <- handoffResolution{done: done}:
		default:
		}
	}
	if len(waiters) > 0 {
		m.notifyState()
	}
}

func (m *Manager) handoffStateForScope(scope string) *HandoffState {
	m.handoffMu.Lock()
	defer m.handoffMu.Unlock()
	w := m.handoffs[scope]
	if w == nil {
		return nil
	}
	return &HandoffState{Active: true, Prompt: w.prompt}
}

// --- User-initiated takeover (pause AI anytime, hand back when ready) ---

// SetTakeoverForScope toggles user-initiated manual control for scope.
// When active=true, AI tool calls targeting scope pause cleanly before acting
// while direct user interactions in the browser panel continue unhindered.
// When active=false, paused AI calls resume (and any AI-initiated handoff for
// scope is also completed so a single "交还 AI" control works in both cases).
func (m *Manager) SetTakeoverForScope(scope string, active bool) {
	scope = strings.TrimSpace(scope)
	changed := false
	if active {
		m.takeoverMu.Lock()
		if m.takeovers == nil {
			m.takeovers = map[string]*takeoverState{}
		}
		if m.takeovers[scope] == nil {
			m.takeovers[scope] = &takeoverState{ch: make(chan struct{})}
			changed = true
		}
		m.takeoverMu.Unlock()
		if changed {
			m.notifyState()
		}
		return
	}

	m.takeoverMu.Lock()
	ts := m.takeovers[scope]
	if ts != nil {
		delete(m.takeovers, scope)
		close(ts.ch)
		changed = true
	}
	m.takeoverMu.Unlock()
	// If the AI itself was paused in Handoff, clicking "交还 AI" finishes that too.
	m.ResolveHandoffForScope(scope, true)
	if changed {
		m.notifyState()
	}
}

// IsTakenOver reports whether the user currently holds manual takeover for scope.
func (m *Manager) IsTakenOver(scope string) bool {
	scope = strings.TrimSpace(scope)
	m.takeoverMu.Lock()
	defer m.takeoverMu.Unlock()
	if m.takeovers[scope] != nil {
		return true
	}
	if scope != "" && m.takeovers[""] != nil {
		return true
	}
	return false
}

func (m *Manager) releaseAllTakeovers() {
	m.takeoverMu.Lock()
	list := make([]*takeoverState, 0, len(m.takeovers))
	for sc, ts := range m.takeovers {
		delete(m.takeovers, sc)
		if ts != nil {
			list = append(list, ts)
		}
	}
	m.takeoverMu.Unlock()
	for _, ts := range list {
		close(ts.ch)
	}
	if len(list) > 0 {
		m.notifyState()
	}
}

// waitIfTakenOver pauses an agent-driven browser call while the user holds
// manual takeover for ctx's scope. Returns waited=true if the call actually
// paused and waited for the user to hand control back. Must NOT be called with
// opMu held so the user retains instant interactive control.
func (m *Manager) waitIfTakenOver(ctx context.Context) (bool, error) {
	if !IsAgentContext(ctx) {
		return false, nil
	}
	scope := ScopeFromContext(ctx)
	waited := false
	for {
		m.takeoverMu.Lock()
		ts := m.takeovers[scope]
		if ts == nil && scope != "" {
			ts = m.takeovers[""]
		}
		if ts == nil {
			m.takeoverMu.Unlock()
			return waited, nil
		}
		ch := ts.ch
		notify := !ts.waiting
		ts.waiting = true
		m.takeoverMu.Unlock()
		if notify {
			m.notifyState()
		}
		waited = true
		select {
		case <-ch:
		case <-ctx.Done():
			return true, ctx.Err()
		}
	}
}

// --- Visual action cues (highlight where AI clicked/dragged in the panel) ---

// AddActionListener registers fn to be called whenever an AI tool performs a
// spatial action on a page (click, dblclick, rightclick, hover, drag, type, scroll).
func (m *Manager) AddActionListener(fn func(ActionCue)) {
	m.actionSubsMu.Lock()
	m.actionSubs = append(m.actionSubs, fn)
	m.actionSubsMu.Unlock()
}

func (m *Manager) emitActionCue(cue ActionCue) {
	m.actionSubsMu.RLock()
	subs := append([]func(ActionCue){}, m.actionSubs...)
	m.actionSubsMu.RUnlock()
	if len(subs) == 0 {
		return
	}
	cue.Seq = m.actionSeq.Add(1)
	for _, fn := range subs {
		fn(cue)
	}
}

func (p *Page) emitCue(ctx context.Context, kind, label string, x, y, toX, toY float64) {
	if p == nil || p.m == nil || !IsAgentContext(ctx) {
		return
	}
	p.mu.Lock()
	pw, ph := float64(p.deviceWidth), float64(p.deviceHeight)
	p.mu.Unlock()
	if pw <= 0 || ph <= 0 {
		if p.m.viewportSet {
			pw, ph = float64(p.m.viewport.Width), float64(p.m.viewport.Height)
		}
	}
	p.m.emitActionCue(ActionCue{
		Scope: p.Owner,
		Kind:  kind,
		X:     x,
		Y:     y,
		ToX:   toX,
		ToY:   toY,
		PageW: pw,
		PageH: ph,
		Label: label,
	})
}

// --- JavaScript Dialogs ---

func (p *Page) getPendingDialog() *DialogInfo {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.pendingDialog == nil {
		return nil
	}
	cp := *p.pendingDialog
	return &cp
}

func (p *Page) hasPendingDialog() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.pendingDialog != nil
}

func (p *Page) setPendingDialog(d *DialogInfo) {
	p.mu.Lock()
	p.pendingDialog = d
	if d != nil && p.dialogOpened != nil {
		close(p.dialogOpened)
		p.dialogOpened = nil
	}
	p.mu.Unlock()
}

// withDialogCancel returns a context that cancels as soon as a blocking JS
// dialog opens on p. Input.dispatchMouseEvent / dispatchKeyEvent can block
// inside Chrome while a synchronous confirm/prompt is open; cancelling lets
// BrowserAct return the open dialog to the model immediately instead of waiting
// for the 30s CDP timeout.
func (p *Page) withDialogCancel(parent context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(parent)
	p.mu.Lock()
	if p.pendingDialog != nil {
		p.mu.Unlock()
		cancel()
		return ctx, cancel
	}
	if p.dialogOpened == nil {
		p.dialogOpened = make(chan struct{})
	}
	ch := p.dialogOpened
	p.mu.Unlock()
	go func() {
		select {
		case <-ch:
			cancel()
		case <-ctx.Done():
		}
	}()
	return ctx, cancel
}

func (p *Page) recordDialogNote(note string) {
	p.mu.Lock()
	p.recentDialogs = append(p.recentDialogs, note)
	if len(p.recentDialogs) > maxRecentDialogNotes {
		p.recentDialogs = p.recentDialogs[len(p.recentDialogs)-maxRecentDialogNotes:]
	}
	p.mu.Unlock()
}

func (p *Page) drainDialogNotes() string {
	p.mu.Lock()
	if len(p.recentDialogs) == 0 {
		p.mu.Unlock()
		return ""
	}
	notes := append([]string(nil), p.recentDialogs...)
	p.recentDialogs = nil
	p.mu.Unlock()
	var b strings.Builder
	for _, n := range notes {
		b.WriteString("[Dialog] ")
		b.WriteString(n)
		b.WriteByte('\n')
	}
	return strings.TrimRight(b.String(), "\n")
}

func formatPendingDialog(d *DialogInfo) string {
	if d == nil {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "A browser dialog is open and blocking the page:\ntype: %s\nmessage: %q", d.Type, d.Message)
	if d.DefaultPrompt != "" {
		fmt.Fprintf(&b, "\ndefault_prompt: %q", d.DefaultPrompt)
	}
	b.WriteString("\nHandle it with BrowserAct {\"type\":\"dialog\",\"accept\":true/false} (add \"text\" for prompt), or let the user answer in the browser panel.")
	return b.String()
}

// HandleDialog accepts or dismisses the scope's active page's open JavaScript
// dialog. It deliberately does NOT acquire opMu so clicking Accept/Cancel in
// the panel always unblocks Chrome immediately.
func (m *Manager) HandleDialog(ctx context.Context, accept bool, promptText string) error {
	c := m.conn.Load()
	if c == nil {
		return fmt.Errorf("browser is not running")
	}
	page := m.activePageForScopeLocked(ScopeFromContext(ctx))
	if page == nil {
		return fmt.Errorf("no active page")
	}
	return page.handleDialog(ctx, accept, promptText)
}

func (p *Page) handleDialog(ctx context.Context, accept bool, promptText string) error {
	c := p.conn()
	if c == nil {
		return fmt.Errorf("browser is not running")
	}
	dlg := p.getPendingDialog()
	params := map[string]any{"accept": accept}
	if accept && promptText != "" {
		params["promptText"] = promptText
	}
	if err := c.callContext(ctx, p.SessionID, "Page.handleJavaScriptDialog", params, nil); err != nil {
		// If the dialog was already closed, clear stale state so the UI recovers.
		p.setPendingDialog(nil)
		p.m.notifyState()
		return err
	}
	p.setPendingDialog(nil)
	if dlg != nil {
		action := "dismissed"
		if accept {
			action = "accepted"
		}
		p.recordDialogNote(fmt.Sprintf("%s (%q): %s", dlg.Type, truncRunes(dlg.Message, 120), action))
	}
	p.m.notifyState()
	return nil
}

// dismissBlockingDialog clears any open dialog before an explicit navigation,
// reload, or tab close so Chrome does not hang waiting on the dialog.
func (p *Page) dismissBlockingDialog(ctx context.Context) {
	dlg := p.getPendingDialog()
	if dlg == nil {
		return
	}
	// beforeunload must be accepted to allow navigating away/closing; confirm
	// and prompt are dismissed safely.
	accept := dlg.Type == "beforeunload"
	_ = p.handleDialog(ctx, accept, "")
}

// --- Downloads ---

func (m *Manager) onDownloadWillBegin(guid, url, filename string) {
	if guid == "" {
		return
	}
	if filename == "" {
		filename = "download"
	}
	m.dlMu.Lock()
	dl := m.findDownloadLocked(guid)
	if dl == nil {
		dl = &DownloadInfo{ID: guid}
		m.downloads = append(m.downloads, dl)
		if len(m.downloads) > maxRecentDownloads {
			m.downloads = m.downloads[len(m.downloads)-maxRecentDownloads:]
		}
	}
	dl.Filename = filename
	dl.URL = url
	dl.State = "inProgress"
	dl.dismissed = false
	dl.lastNotify = time.Now()
	m.dlMu.Unlock()
	m.notifyState()
}

func (m *Manager) onDownloadProgress(guid string, totalBytes, receivedBytes float64, state, filePath string) {
	if guid == "" {
		return
	}
	notify := false
	m.dlMu.Lock()
	dl := m.findDownloadLocked(guid)
	if dl == nil {
		dl = &DownloadInfo{ID: guid, Filename: filepath.Base(filePath)}
		m.downloads = append(m.downloads, dl)
		if len(m.downloads) > maxRecentDownloads {
			m.downloads = m.downloads[len(m.downloads)-maxRecentDownloads:]
		}
	}
	prevState := dl.State
	dl.TotalBytes = totalBytes
	dl.ReceivedBytes = receivedBytes
	if state != "" {
		dl.State = state
	}
	if filePath != "" {
		dl.Path = filePath
		if dl.Filename == "" || dl.Filename == "download" {
			dl.Filename = filepath.Base(filePath)
		}
	} else if dl.State == "completed" && dl.Path == "" && dl.Filename != "" {
		dl.Path = filepath.Join(m.DownloadDir(), dl.Filename)
	}
	if dl.State != prevState || time.Since(dl.lastNotify) >= 250*time.Millisecond {
		dl.lastNotify = time.Now()
		notify = true
	}
	m.dlMu.Unlock()
	if notify {
		m.notifyState()
	}
}

func (m *Manager) findDownloadLocked(id string) *DownloadInfo {
	for _, d := range m.downloads {
		if d.ID == id {
			return d
		}
	}
	return nil
}

// Downloads returns all tracked downloads (newest first).
func (m *Manager) Downloads() []DownloadInfo {
	m.dlMu.Lock()
	defer m.dlMu.Unlock()
	if len(m.downloads) == 0 {
		return nil
	}
	out := make([]DownloadInfo, 0, len(m.downloads))
	for i := len(m.downloads) - 1; i >= 0; i-- {
		out = append(out, *m.downloads[i])
	}
	return out
}

func (m *Manager) visibleDownloads() []DownloadInfo {
	m.dlMu.Lock()
	defer m.dlMu.Unlock()
	var out []DownloadInfo
	for i := len(m.downloads) - 1; i >= 0; i-- {
		if !m.downloads[i].dismissed {
			out = append(out, *m.downloads[i])
		}
	}
	return out
}

// DismissDownload hides a download item from the browser panel shelf (without
// deleting the file on disk).
func (m *Manager) DismissDownload(id string) {
	m.dlMu.Lock()
	changed := false
	for _, d := range m.downloads {
		if id == "" || d.ID == id {
			if !d.dismissed {
				d.dismissed = true
				changed = true
			}
		}
	}
	m.dlMu.Unlock()
	if changed {
		m.notifyState()
	}
}

// FormatDownloads formats tracked downloads for BrowserSnapshot(mode="downloads").
func (m *Manager) FormatDownloads() string {
	list := m.Downloads()
	if len(list) == 0 {
		return "(no downloads)"
	}
	var b strings.Builder
	for _, d := range list {
		fmt.Fprintf(&b, "- %s [%s]", d.Filename, d.State)
		if d.Path != "" {
			fmt.Fprintf(&b, " -> %s", d.Path)
		} else if d.ReceivedBytes > 0 {
			if d.TotalBytes > 0 {
				fmt.Fprintf(&b, " (%.0f / %.0f bytes)", d.ReceivedBytes, d.TotalBytes)
			} else {
				fmt.Fprintf(&b, " (%.0f bytes)", d.ReceivedBytes)
			}
		}
		b.WriteByte('\n')
	}
	return strings.TrimRight(b.String(), "\n")
}

// downloadSnapshot captures the current state of each download ID so Act can
// report downloads that started or completed while actions ran.
func (m *Manager) downloadSnapshot() map[string]string {
	m.dlMu.Lock()
	defer m.dlMu.Unlock()
	snap := make(map[string]string, len(m.downloads))
	for _, d := range m.downloads {
		snap[d.ID] = d.State
	}
	return snap
}

func (m *Manager) formatNewDownloads(before map[string]string) string {
	m.dlMu.Lock()
	defer m.dlMu.Unlock()
	var lines []string
	for _, d := range m.downloads {
		prev, existed := before[d.ID]
		if !existed || prev != d.State {
			line := fmt.Sprintf("[Download %s] %s", d.State, d.Filename)
			if d.Path != "" {
				line += " -> " + d.Path
			}
			lines = append(lines, line)
		}
	}
	return strings.Join(lines, "\n")
}
