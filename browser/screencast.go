package browser

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// --- frames ---

// SubscribeFramesOnly registers a frame subscriber without launching Chrome.
// Call EnsureStarted separately when the caller wants to launch Chrome
// asynchronously and surface startup errors to the UI.
func (m *Manager) SubscribeFramesOnly() (<-chan []byte, func()) {
	ch := make(chan []byte, 1)
	m.subMu.Lock()
	id := m.nextSubID
	m.nextSubID++
	m.frameSubs[id] = ch
	if m.lastFrame != nil {
		select {
		case ch <- m.lastFrame:
		default:
		}
	}
	m.subMu.Unlock()

	unsub := func() {
		m.subMu.Lock()
		if _, ok := m.frameSubs[id]; ok {
			delete(m.frameSubs, id)
			close(ch)
		}
		last := len(m.frameSubs) == 0
		if last {
			// Nobody is watching: the screencast is off, and the cached frame belongs to
			// whatever page was there before — a later viewer must not see it flashed.
			m.screencast = false
			m.lastFrame = nil
		}
		m.subMu.Unlock()
		if last {
			// Synchronous, and the "still nobody watching" check is repeated under
			// opMu: a fast reopen that starts a new screencast between the unlock
			// above and this call must not have it stopped underneath it.
			m.stopScreencastIfIdle()
		}
	}
	return ch, unsub
}

// EnsureStarted launches Chrome (or attaches in attach mode) and starts
// screencasting the viewed scope's active tab.
func (m *Manager) EnsureStarted() error {
	return m.EnsureStartedContext(context.Background())
}

// EnsureStartedContext is the cancellable counterpart to EnsureStarted.
func (m *Manager) EnsureStartedContext(ctx context.Context) error {
	m.opMu.Lock()
	err := m.ensureContextLocked(ctx)
	if err == nil {
		view := m.currentViewScope()
		if view == "" && !m.attached.Load() {
			if page, perr := m.ensurePageForScopeLocked(""); perr == nil {
				m.syncScreencastLocked(page)
			} else {
				err = perr
			}
		} else if page := m.activePageForScopeLocked(view); page != nil {
			m.pagesMu.Lock()
			old := m.pages[m.active]
			m.active = page.TargetID
			m.pagesMu.Unlock()
			if old != page {
				m.presentPageLocked(m.conn.Load(), page)
				m.restartScreencastLocked(old, page)
			} else {
				// If a panel just reopened after unsub cleared lastFrame, force a
				// stop+start so Chrome emits a fresh initial frame even on a static page.
				force := m.cachedFrameForPage(page) == nil
				m.startScreencastLocked(m.conn.Load(), page, force)
			}
		}
	}
	m.opMu.Unlock()
	if err != nil {
		return err
	}
	m.notifyState()
	return nil
}

// SetViewScope switches which conversation scope the desktop browser panel is
// currently viewing and streaming. Passing "" returns to the unscoped view.
func (m *Manager) SetViewScope(scope string) {
	scope = strings.TrimSpace(scope)
	m.opMu.Lock()
	m.pagesMu.Lock()
	old := m.pages[m.active]
	m.viewScope = scope
	var next *Page
	if scope != "" {
		if id := m.scopeActive[scope]; id != "" {
			if p := m.pages[id]; p != nil && p.Owner == scope {
				next = p
			}
		}
		if next == nil {
			for _, id := range m.order {
				if p := m.pages[id]; p != nil && p.Owner == scope {
					next = p
					m.scopeActive[scope] = id
					break
				}
			}
		}
	} else {
		next = old
		if next == nil && len(m.order) > 0 {
			next = m.pages[m.order[0]]
		}
	}
	if next != nil {
		m.active = next.TargetID
	} else {
		m.active = ""
	}
	m.pagesMu.Unlock()

	if m.alive() {
		if next != nil {
			if next != old {
				m.presentPageLocked(m.conn.Load(), next)
				m.restartScreencastLocked(old, next)
			} else {
				m.syncScreencastLocked(next)
			}
		} else if old != nil {
			m.restartScreencastLocked(old, nil)
		}
	} else {
		m.subMu.Lock()
		m.lastFrame = nil
		m.screencast = false
		m.subMu.Unlock()
	}
	m.opMu.Unlock()
	m.notifyState()
}

// CloseScope closes every tab owned by scope and cancels any pending handoff
// for it. Does nothing (and never launches Chrome) when the browser is not
// running or scope is empty.
func (m *Manager) CloseScope(ctx context.Context, scope string) {
	scope = strings.TrimSpace(scope)
	if scope == "" {
		return
	}
	m.ResolveHandoffForScope(scope, false)
	m.SetTakeoverForScope(scope, false)

	m.opMu.Lock()
	if !m.alive() {
		m.opMu.Unlock()
		return
	}
	m.pagesMu.RLock()
	var targets []*Page
	for _, id := range m.order {
		if p := m.pages[id]; p != nil && p.Owner == scope {
			targets = append(targets, p)
		}
	}
	m.pagesMu.RUnlock()
	if len(targets) == 0 {
		m.opMu.Unlock()
		return
	}
	c := m.conn.Load()
	wasActive := false
	for _, p := range targets {
		if p.Claimed {
			m.detachPageLocked(ctx, p)
		} else {
			p.dismissBlockingDialog(ctx)
			if c != nil {
				_ = c.callContext(ctx, "", "Target.closeTarget", map[string]any{"targetId": p.TargetID}, nil)
			}
		}
		_, wa := m.removeTarget(p.TargetID)
		if wa {
			wasActive = true
		}
	}
	if wasActive {
		m.refitActiveTabLocked()
	}
	m.opMu.Unlock()
	m.notifyState()
}

// detachPageLocked stops screencasting, restores audio on the tab, and detaches
// CDP from a claimed daily-Chrome tab without closing the tab itself. opMu held.
func (m *Manager) detachPageLocked(ctx context.Context, p *Page) {
	c := m.conn.Load()
	if c == nil || p == nil {
		return
	}
	p.mu.Lock()
	scriptID := p.audioScriptID
	p.audioScriptID = ""
	p.mu.Unlock()
	if scriptID != "" {
		_ = c.callContext(ctx, p.SessionID, "Page.removeScriptToEvaluateOnNewDocument", map[string]any{
			"identifier": scriptID,
		}, nil)
	}
	p.applyAudioStateLocked(ctx, false)
	p.clearViewport(ctx)
	_ = c.callContext(ctx, p.SessionID, "Emulation.setFocusEmulationEnabled", map[string]any{"enabled": false}, nil)
	_ = c.callContext(ctx, p.SessionID, "Page.stopScreencast", nil, nil)
	_ = c.callContext(ctx, "", "Target.detachFromTarget", map[string]any{"sessionId": p.SessionID}, nil)
	if m.initialTargets != nil {
		m.initialTargets[p.TargetID] = true
	}
}

// ListExternalTabs lists open HTTP/HTTPS tabs in the attached daily Chrome that
// are not yet managed by any Tachi conversation, so the user can import one.
func (m *Manager) ListExternalTabs(ctx context.Context) ([]Tab, error) {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	if !m.attached.Load() || !m.alive() {
		return nil, nil
	}
	c := m.conn.Load()
	var res struct {
		TargetInfos []struct {
			TargetID string `json:"targetId"`
			Type     string `json:"type"`
			Title    string `json:"title"`
			URL      string `json:"url"`
		} `json:"targetInfos"`
	}
	if err := c.callContext(ctx, "", "Target.getTargets", nil, &res); err != nil {
		return nil, err
	}
	m.pagesMu.RLock()
	defer m.pagesMu.RUnlock()
	var out []Tab
	for _, t := range res.TargetInfos {
		if t.Type != "page" || t.TargetID == "" {
			continue
		}
		if _, managed := m.pages[t.TargetID]; managed {
			continue
		}
		lower := strings.ToLower(t.URL)
		if !strings.HasPrefix(lower, "http://") && !strings.HasPrefix(lower, "https://") {
			continue
		}
		title := strings.TrimSpace(t.Title)
		if title == "" {
			title = t.URL
		}
		out = append(out, Tab{ID: t.TargetID, Title: title, URL: t.URL})
	}
	return out, nil
}

// ClaimTab imports an existing tab from the user's attached daily Chrome into
// ctx's conversation scope. Closing or removing a claimed tab later detaches it
// instead of closing the user's tab in Chrome.
func (m *Manager) ClaimTab(ctx context.Context, targetID string) (State, error) {
	targetID = strings.TrimSpace(targetID)
	if targetID == "" {
		return State{}, fmt.Errorf("target id is required")
	}
	scope := ScopeFromContext(ctx)
	m.opMu.Lock()
	if !m.attached.Load() || !m.alive() {
		m.opMu.Unlock()
		return State{}, fmt.Errorf("未连接到本机 Chrome")
	}
	m.pagesMu.RLock()
	existing := m.pages[targetID]
	m.pagesMu.RUnlock()
	if existing != nil {
		if scope != "" && existing.Owner != scope {
			m.opMu.Unlock()
			return State{}, fmt.Errorf("该标签页已被其他对话占用")
		}
		m.opMu.Unlock()
		if err := m.SelectTab(ctx, targetID); err != nil {
			return State{}, err
		}
		return m.StateForScope(scope), nil
	}
	c := m.conn.Load()
	var res struct {
		TargetInfos []struct {
			TargetID string `json:"targetId"`
			Type     string `json:"type"`
			Title    string `json:"title"`
			URL      string `json:"url"`
		} `json:"targetInfos"`
	}
	if err := c.callContext(ctx, "", "Target.getTargets", nil, &res); err != nil {
		m.opMu.Unlock()
		return State{}, err
	}
	var found bool
	var targetURL, targetTitle string
	for _, t := range res.TargetInfos {
		if t.TargetID == targetID && t.Type == "page" {
			found = true
			targetURL = t.URL
			targetTitle = t.Title
			break
		}
	}
	if !found {
		m.opMu.Unlock()
		return State{}, fmt.Errorf("标签页已关闭或不存在")
	}
	delete(m.initialTargets, targetID)
	old := m.activePageLocked()
	page, err := m.attachLocked(targetID, targetURL, scope)
	if err != nil {
		m.opMu.Unlock()
		return State{}, err
	}
	page.Claimed = true
	if targetTitle != "" {
		page.mu.Lock()
		page.title = targetTitle
		page.mu.Unlock()
	}
	display := m.shouldDisplayScopeLocked(scope)
	m.pagesMu.Lock()
	if scope != "" {
		m.scopeActive[scope] = targetID
	}
	if display {
		m.active = targetID
	}
	m.pagesMu.Unlock()
	if display {
		m.presentPageLocked(c, page)
		m.restartScreencastLocked(old, page)
	}
	m.opMu.Unlock()
	m.notifyState()
	return m.StateForScope(scope), nil
}

// SubscribeFrames returns a channel of JPEG frames (latest-wins: a slow reader
// just misses frames) and an unsubscribe function. The first subscriber starts
// a screencast on the active page; the last one to leave stops it.
func (m *Manager) SubscribeFrames() (<-chan []byte, func()) {
	ch, unsub := m.SubscribeFramesOnly()
	_ = m.EnsureStarted()
	return ch, unsub
}

// stopScreencastIfIdle asks the active page to stop streaming only when no
// viewer is left; a subscriber that arrived meanwhile keeps its stream.
func (m *Manager) stopScreencastIfIdle() {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	m.subMu.Lock()
	idle := len(m.frameSubs) == 0
	if idle {
		m.screencast = false
	}
	m.subMu.Unlock()
	if !idle {
		return
	}
	c := m.conn.Load()
	if c == nil {
		return
	}
	if page := m.activePageLocked(); page != nil {
		sctx, scancel := context.WithTimeout(context.Background(), screencastControlTimeout)
		_ = c.callContext(sctx, page.SessionID, "Page.stopScreencast", nil, nil)
		scancel()
		if m.attached.Load() {
			m.setFocusEmulationLocked(c, page, false)
			page.clearViewport(context.Background())
		}
	}
}

func (m *Manager) publishFrame(jpeg []byte) {
	m.subMu.Lock()
	m.lastFrame = jpeg
	for _, ch := range m.frameSubs {
		select {
		case ch <- jpeg:
		default:
			// drop the pending older frame for the new one
			select {
			case <-ch:
			default:
			}
			select {
			case ch <- jpeg:
			default:
			}
		}
	}
	m.subMu.Unlock()
}

func (m *Manager) hasViewers() bool {
	m.subMu.Lock()
	defer m.subMu.Unlock()
	return len(m.frameSubs) > 0
}

func screencastParams() map[string]any {
	return map[string]any{
		"format":        "jpeg",
		"quality":       80,
		"maxWidth":      2560,
		"maxHeight":     2560,
		"everyNthFrame": 1,
	}
}

// startScreencastLocked starts (or restarts when forceRestart is true)
// Page.startScreencast on page. m.screencast is only marked true when
// Page.startScreencast succeeds so a transient failure is retried instead of
// leaving the panel permanently frozen. opMu held.
func (m *Manager) startScreencastLocked(c *cdpConn, page *Page, forceRestart bool) {
	if page == nil {
		return
	}
	watch := m.hasViewers()
	if !watch || c == nil {
		m.subMu.Lock()
		m.screencast = false
		m.subMu.Unlock()
		return
	}
	m.subMu.Lock()
	already := m.screencast
	m.subMu.Unlock()
	if already && !forceRestart {
		return
	}
	if forceRestart {
		sctx, scancel := context.WithTimeout(context.Background(), screencastControlTimeout)
		_ = c.callContext(sctx, page.SessionID, "Page.stopScreencast", nil, nil)
		scancel()
	}
	if m.viewportSet {
		page.applyViewport(m.viewport)
	}
	sctx, scancel := context.WithTimeout(context.Background(), screencastControlTimeout)
	err := c.callContext(sctx, page.SessionID, "Page.startScreencast", screencastParams(), nil)
	scancel()
	m.subMu.Lock()
	m.screencast = err == nil && m.hasViewersLocked()
	m.subMu.Unlock()
}

func (m *Manager) hasViewersLocked() bool {
	return len(m.frameSubs) > 0
}

// syncScreencastLocked starts streaming on page if someone is watching and no
// stream is marked active yet. opMu held.
func (m *Manager) syncScreencastLocked(page *Page) {
	m.startScreencastLocked(m.conn.Load(), page, false)
}

// restartScreencastLocked stops the previous screencast and starts a fresh one
// on the newly active page (used after switching tabs).
func (m *Manager) restartScreencastLocked(oldPage, newPage *Page) {
	c := m.conn.Load()
	if c == nil {
		return
	}
	// The panel's viewport is per-page state in Chrome: a tab that sat inactive while the
	// panel was resized still has the old size. Re-apply it unconditionally (even when no
	// frame viewer is attached yet) so switching back always lays out at the latest size.
	if newPage != nil && m.viewportSet {
		newPage.applyViewport(m.viewport)
	}
	if oldPage != nil && oldPage != newPage {
		sctx, scancel := context.WithTimeout(context.Background(), screencastControlTimeout)
		_ = c.callContext(sctx, oldPage.SessionID, "Page.stopScreencast", nil, nil)
		scancel()
		if m.attached.Load() {
			m.setFocusEmulationLocked(c, oldPage, false)
			if oldPage.Claimed {
				oldPage.clearViewport(context.Background())
			}
		}
	}
	watch := newPage != nil && m.hasViewers()
	m.lastFrameAt.Store(0)
	m.subMu.Lock()
	m.lastFrame = nil
	m.screencast = false
	m.subMu.Unlock()
	if watch {
		// Always stop+start on tab activation/switch so Chrome resets any stale
		// per-target screencast state and immediately emits a fresh keyframe.
		m.startScreencastLocked(c, newPage, true)
	}
}

// cachedFrameForPage returns the latest screencast JPEG bytes if page is the
// currently active displayed tab.
func (m *Manager) cachedFrameForPage(page *Page) []byte {
	if page == nil || m.activePageLocked() != page {
		return nil
	}
	m.subMu.Lock()
	defer m.subMu.Unlock()
	if len(m.lastFrame) == 0 {
		return nil
	}
	return m.lastFrame
}

// withScreencastPausedLocked temporarily stops Page.startScreencast on page
// around a Page.captureScreenshot call and restarts it afterwards. In Chrome
// --headless=new, calling Page.captureScreenshot concurrently with an active
// screencast can freeze or stall subsequent Page.screencastFrame events.
// opMu held.
func (m *Manager) withScreencastPausedLocked(page *Page, fn func() error) error {
	c := m.conn.Load()
	m.subMu.Lock()
	wasStreaming := m.screencast && page != nil && m.activePageLocked() == page
	m.subMu.Unlock()
	if wasStreaming && c != nil {
		sctx, scancel := context.WithTimeout(context.Background(), screencastControlTimeout)
		_ = c.callContext(sctx, page.SessionID, "Page.stopScreencast", nil, nil)
		scancel()
		m.subMu.Lock()
		m.screencast = false
		m.subMu.Unlock()
		defer func() {
			if !m.alive() || !m.hasViewers() || m.activePageLocked() != page {
				return
			}
			m.startScreencastLocked(m.conn.Load(), page, false)
		}()
	}
	return fn()
}

// RefreshScreencast forces a debounced stop+present+start cycle on the active
// displayed tab so Chrome pushes a fresh keyframe (e.g. after macOS wake or
// window focus restore).
func (m *Manager) RefreshScreencast() {
	if !m.hasViewers() {
		return
	}
	now := time.Now().UnixNano()
	prev := m.lastStreamKickAt.Load()
	if prev > 0 && time.Duration(now-prev) < minScreencastRefreshInterval {
		return
	}
	if !m.lastStreamKickAt.CompareAndSwap(prev, now) {
		return
	}
	m.opMu.Lock()
	defer m.opMu.Unlock()
	if !m.alive() || !m.hasViewers() {
		return
	}
	page := m.activePageLocked()
	if page == nil {
		return
	}
	c := m.conn.Load()
	if c == nil {
		return
	}
	m.presentPageLocked(c, page)
	m.startScreencastLocked(c, page, true)
}

// ensureFrameAfterLoad verifies that an in-page navigation (such as clicking a
// link) actually produced a screencast frame; if Chrome went silent after load,
// it kicks the stream once.
func (m *Manager) ensureFrameAfterLoad(sessionID string, frameAtLoad int64) {
	time.Sleep(postLoadFrameCheckDelay)
	if !m.isActiveSession(sessionID) || !m.hasViewers() {
		return
	}
	if m.lastFrameAt.Load() != frameAtLoad {
		return
	}
	m.RefreshScreencast()
}

// kickScreencastIfStale re-presents and restarts screencast on page when it is
// displayed and watched, yet Chrome emitted zero frames during a navigation
// (which can happen in --headless=new after a new window or cross-process swap
// until a target activation / viewport / screencast kick forces a paint).
func (m *Manager) kickScreencastIfStale(page *Page, frameBefore int64) {
	if page == nil || !m.hasViewers() || m.lastFrameAt.Load() != frameBefore {
		return
	}
	m.opMu.Lock()
	defer m.opMu.Unlock()
	if !m.alive() || !m.hasViewers() || m.activePageLocked() != page || m.lastFrameAt.Load() != frameBefore {
		return
	}
	c := m.conn.Load()
	if c == nil {
		return
	}
	m.presentPageLocked(c, page)
	m.startScreencastLocked(c, page, true)
}
