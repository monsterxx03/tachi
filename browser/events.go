package browser

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"time"
)

// --- event handling (read goroutine; never takes opMu) ---

const (
	screencastControlTimeout     = 3 * time.Second
	minScreencastRefreshInterval = 1500 * time.Millisecond
	postLoadFrameCheckDelay      = 400 * time.Millisecond
)

func (m *Manager) handleEvent(sessionID, method string, params json.RawMessage) {
	if m.handleDiagEvent(sessionID, method, params) {
		return
	}
	switch method {
	case "Page.screencastFrame":
		var p struct {
			Data      string `json:"data"`
			FrameID   int    `json:"sessionId"`
			SessionID int    `json:"-"`
			Metadata  struct {
				DeviceWidth  float64 `json:"deviceWidth"`
				DeviceHeight float64 `json:"deviceHeight"`
			} `json:"metadata"`
		}
		if err := json.Unmarshal(params, &p); err != nil {
			return
		}
		if p.Metadata.DeviceWidth > 0 && p.Metadata.DeviceHeight > 0 {
			if v, ok := m.pageBySession.Load(sessionID); ok {
				page := v.(*Page)
				dw, dh := int(p.Metadata.DeviceWidth), int(p.Metadata.DeviceHeight)
				page.mu.Lock()
				changed := page.deviceWidth != dw || page.deviceHeight != dh
				if changed {
					page.deviceWidth = dw
					page.deviceHeight = dh
				}
				page.mu.Unlock()
				if changed {
					m.notifyState()
				}
			}
		}
		// Ignore lingering frames from a tab that is no longer active so tab
		// switches never flash an old tab's frame or pollute lastFrameAt. Still
		// ack the frame so Chrome's per-target pending screencast state is never
		// left wedged if this tab is reactivated later, and stop the zombie stream.
		if !m.isActiveSession(sessionID) {
			if c := m.conn.Load(); c != nil {
				c.enqueueScreencastAck(sessionID, p.FrameID)
				go func(conn *cdpConn, sid string) {
					sctx, scancel := context.WithTimeout(context.Background(), screencastControlTimeout)
					defer scancel()
					_ = conn.callContext(sctx, sid, "Page.stopScreencast", nil, nil)
				}(c, sessionID)
			}
			return
		}
		m.lastFrameAt.Store(time.Now().UnixNano())
		if c := m.conn.Load(); c != nil {
			c.enqueueScreencastAck(sessionID, p.FrameID)
		}
		if jpeg, err := base64.StdEncoding.DecodeString(p.Data); err == nil {
			m.publishFrame(jpeg)
		}
	case "Page.frameNavigated":
		var p struct {
			Frame struct {
				ID       string `json:"id"`
				LoaderID string `json:"loaderId"`
				ParentID string `json:"parentId"`
				URL      string `json:"url"`
			} `json:"frame"`
		}
		if json.Unmarshal(params, &p) == nil && p.Frame.ParentID == "" {
			if v, ok := m.pageBySession.Load(sessionID); ok {
				page := v.(*Page)
				page.mu.Lock()
				page.url = p.Frame.URL
				page.mu.Unlock()
				page.resetDiagnostics(p.Frame.LoaderID)
				m.notifyState()
			}
		}
	case "Page.navigatedWithinDocument":
		// SPA pushState / replaceState / hash navigation: frameNavigated and
		// loadEventFired do not fire, so refresh URL and title from the page.
		m.refreshPageInfo(sessionID)
	case "Page.loadEventFired":
		m.refreshPageInfo(sessionID)
		if m.isActiveSession(sessionID) && m.hasViewers() {
			go m.ensureFrameAfterLoad(sessionID, m.lastFrameAt.Load())
		}
	case "Target.targetInfoChanged":
		var p struct {
			TargetInfo struct {
				TargetID string `json:"targetId"`
				Type     string `json:"type"`
				Title    string `json:"title"`
				URL      string `json:"url"`
			} `json:"targetInfo"`
		}
		if json.Unmarshal(params, &p) == nil && p.TargetInfo.Type == "page" && p.TargetInfo.TargetID != "" {
			m.pagesMu.RLock()
			page := m.pages[p.TargetInfo.TargetID]
			m.pagesMu.RUnlock()
			if page != nil {
				page.mu.Lock()
				changed := false
				if p.TargetInfo.URL != "" && p.TargetInfo.URL != page.url {
					page.url = p.TargetInfo.URL
					changed = true
				}
				if p.TargetInfo.Title != "" && p.TargetInfo.Title != page.title {
					page.title = p.TargetInfo.Title
					changed = true
				}
				page.mu.Unlock()
				if changed {
					m.notifyState()
				}
			}
		}
	case "Target.attachedToTarget":
		var p struct {
			SessionID  string `json:"sessionId"`
			TargetInfo struct {
				TargetID string `json:"targetId"`
				Type     string `json:"type"`
			} `json:"targetInfo"`
		}
		if json.Unmarshal(params, &p) == nil && p.TargetInfo.Type == "iframe" && p.TargetInfo.TargetID != "" && p.SessionID != "" {
			var owner *Page
			if v, ok := m.pageBySession.Load(sessionID); ok {
				owner = v.(*Page)
			} else if v, ok := m.ownerByFrameSession.Load(sessionID); ok {
				owner = v.(*Page)
			}
			if owner != nil {
				owner.registerFrameSession(p.TargetInfo.TargetID, p.SessionID)
				childSess := p.SessionID
				go func() {
					c := m.conn.Load()
					if c == nil {
						return
					}
					_ = c.call(childSess, "DOM.enable", nil, nil)
					_ = c.call(childSess, "Accessibility.enable", nil, nil)
					_ = c.call(childSess, "Runtime.enable", nil, nil)
					_ = c.call(childSess, "Network.enable", networkEnableParams, nil)
					_ = c.call(childSess, "Log.enable", nil, nil)
					m.enableFrameAutoAttach(c, childSess)
				}()
			}
		}
	case "Target.detachedFromTarget":
		var p struct {
			SessionID string `json:"sessionId"`
		}
		if json.Unmarshal(params, &p) == nil && p.SessionID != "" {
			if v, ok := m.ownerByFrameSession.Load(p.SessionID); ok {
				v.(*Page).unregisterFrameSession(p.SessionID)
			}
		}
	case "Target.targetDestroyed":
		var p struct {
			TargetID string `json:"targetId"`
		}
		if json.Unmarshal(params, &p) == nil && p.TargetID != "" {
			m.dropTarget(p.TargetID)
		}
	case "Target.targetCreated":
		var p struct {
			TargetInfo struct {
				TargetID string `json:"targetId"`
				Type     string `json:"type"`
				URL      string `json:"url"`
				OpenerID string `json:"openerId"`
			} `json:"targetInfo"`
		}
		if json.Unmarshal(params, &p) == nil && p.TargetInfo.Type == "page" && p.TargetInfo.TargetID != "" {
			m.pendingMu.Lock()
			m.pendingTargets = append(m.pendingTargets, pendingTarget{
				id:       p.TargetInfo.TargetID,
				url:      p.TargetInfo.URL,
				openerID: p.TargetInfo.OpenerID,
			})
			m.pendingMu.Unlock()
			go m.adoptTarget(p.TargetInfo.TargetID, p.TargetInfo.URL, p.TargetInfo.OpenerID)
		}
	case "Page.javascriptDialogOpening":
		var p struct {
			URL           string `json:"url"`
			Message       string `json:"message"`
			Type          string `json:"type"`
			DefaultPrompt string `json:"defaultPrompt"`
		}
		if json.Unmarshal(params, &p) != nil {
			return
		}
		if p.Type == "" || p.Type == "alert" {
			// Alerts carry information only (no accept/cancel choice): record
			// the message for the agent and accept immediately so the page never
			// stalls on an informational notice.
			if v, ok := m.pageBySession.Load(sessionID); ok {
				v.(*Page).recordDialogNote(fmt.Sprintf("alert: %q", truncRunes(p.Message, 200)))
			}
			if c := m.conn.Load(); c != nil {
				go func() {
					_ = c.call(sessionID, "Page.handleJavaScriptDialog", map[string]any{"accept": true}, nil)
				}()
			}
			return
		}
		// confirm / prompt / beforeunload: pause and surface to both the user's
		// browser panel and the agent instead of blindly auto-confirming.
		if v, ok := m.pageBySession.Load(sessionID); ok {
			v.(*Page).setPendingDialog(&DialogInfo{
				Type:          p.Type,
				Message:       p.Message,
				DefaultPrompt: p.DefaultPrompt,
				URL:           p.URL,
			})
			m.notifyState()
		}
	case "Page.javascriptDialogClosed":
		if v, ok := m.pageBySession.Load(sessionID); ok {
			page := v.(*Page)
			if page.getPendingDialog() != nil {
				page.setPendingDialog(nil)
				m.notifyState()
			}
		}
	case "Browser.downloadWillBegin":
		var p struct {
			GUID              string `json:"guid"`
			URL               string `json:"url"`
			SuggestedFilename string `json:"suggestedFilename"`
		}
		if json.Unmarshal(params, &p) == nil {
			m.onDownloadWillBegin(p.GUID, p.URL, p.SuggestedFilename)
		}
	case "Browser.downloadProgress":
		var p struct {
			GUID          string  `json:"guid"`
			TotalBytes    float64 `json:"totalBytes"`
			ReceivedBytes float64 `json:"receivedBytes"`
			State         string  `json:"state"`
			FilePath      string  `json:"filePath"`
		}
		if json.Unmarshal(params, &p) == nil {
			m.onDownloadProgress(p.GUID, p.TotalBytes, p.ReceivedBytes, p.State, p.FilePath)
		}
	case "Runtime.executionContextCreated":
		var p struct {
			Context struct {
				ID      int `json:"id"`
				AuxData struct {
					IsDefault bool `json:"isDefault"`
				} `json:"auxData"`
			} `json:"context"`
		}
		if json.Unmarshal(params, &p) == nil && p.Context.ID > 0 && p.Context.AuxData.IsDefault {
			if v, ok := m.pageBySession.Load(sessionID); ok {
				page := v.(*Page)
				page.mu.Lock()
				if page.mainWorldCtxs == nil {
					page.mainWorldCtxs = map[int]bool{}
				}
				page.mainWorldCtxs[p.Context.ID] = true
				page.mu.Unlock()
			}
		}
	case "Runtime.executionContextDestroyed":
		var p struct {
			ExecutionContextID int `json:"executionContextId"`
		}
		if json.Unmarshal(params, &p) == nil && p.ExecutionContextID > 0 {
			if v, ok := m.pageBySession.Load(sessionID); ok {
				page := v.(*Page)
				page.mu.Lock()
				delete(page.mainWorldCtxs, p.ExecutionContextID)
				page.mu.Unlock()
			}
		}
	case "Runtime.executionContextsCleared":
		if v, ok := m.pageBySession.Load(sessionID); ok {
			page := v.(*Page)
			page.mu.Lock()
			page.mainWorldCtxs = map[int]bool{}
			page.mu.Unlock()
		}
	}
}

// refreshPageInfo re-reads url/title of the page behind sessionID off the read
// goroutine (it is a CDP round trip).
func (m *Manager) refreshPageInfo(sessionID string) {
	go func() {
		v, ok := m.pageBySession.Load(sessionID)
		if !ok {
			return
		}
		v.(*Page).refreshInfo()
		m.notifyState()
	}()
}

// removeTarget forgets a tab target in the maps and updates both its owner's
// active tab and the panel's displayed active tab. Returns whether the target
// existed and whether it was the panel's displayed active tab.
func (m *Manager) removeTarget(targetID string) (existed bool, wasActive bool) {
	m.pagesMu.Lock()
	page, ok := m.pages[targetID]
	if ok {
		delete(m.pages, targetID)
		if i := indexOf(m.order, targetID); i >= 0 {
			m.order = append(m.order[:i], m.order[i+1:]...)
		}
		if page.Owner != "" && m.scopeActive[page.Owner] == targetID {
			nextOwned := ""
			for _, id := range m.order {
				if p := m.pages[id]; p != nil && p.Owner == page.Owner {
					nextOwned = id
					break
				}
			}
			if nextOwned != "" {
				m.scopeActive[page.Owner] = nextOwned
			} else {
				delete(m.scopeActive, page.Owner)
			}
		}
		if m.active == targetID {
			wasActive = true
			m.active = ""
			if m.viewScope != "" {
				if id := m.scopeActive[m.viewScope]; id != "" {
					if p := m.pages[id]; p != nil && p.Owner == m.viewScope {
						m.active = id
					}
				}
				if m.active == "" {
					for _, id := range m.order {
						if p := m.pages[id]; p != nil && p.Owner == m.viewScope {
							m.active = id
							m.scopeActive[m.viewScope] = id
							break
						}
					}
				}
			} else if len(m.order) > 0 {
				m.active = m.order[0]
			}
		}
	}
	m.pagesMu.Unlock()
	if ok {
		m.pageBySession.Delete(page.SessionID)
		page.clearFrameSessions()
	}
	return ok, wasActive
}

// refitActiveTabLocked makes the active tab actually visible again after the
// previously active one went away (closed by the panel, by window.close(), or
// crashed): activate the target, re-apply the panel viewport and start its
// screencast. Without this the panel keeps showing nothing — the closed tab's
// stream is gone and nobody started one for the tab that became active.
// opMu held.
// presentPageLocked brings a page in front of its own browser so its screencast
// produces frames. In attach mode that browser is the user's daily Chrome:
// activating a target raises that Chrome window and pulls focus away from
// Tachi, so instead enable focus emulation on the tab — a background tab with
// emulated focus renders frames as if it were in front. opMu held.
func (m *Manager) presentPageLocked(c *cdpConn, p *Page) {
	if c == nil || p == nil {
		return
	}
	if m.attached.Load() {
		m.setFocusEmulationLocked(c, p, true)
		return
	}
	_ = c.call("", "Target.activateTarget", map[string]any{"targetId": p.TargetID}, nil)
}

// setFocusEmulationLocked toggles focus emulation on a page in the user's daily
// Chrome. While streaming, a claimed tab stays in the background of the user's
// browser and only renders because of this; turn it off once nobody is
// streaming it so idle tabs do not keep painting. opMu held.
func (m *Manager) setFocusEmulationLocked(c *cdpConn, p *Page, on bool) {
	if c == nil || p == nil {
		return
	}
	_ = c.call(p.SessionID, "Emulation.setFocusEmulationEnabled", map[string]any{"enabled": on}, nil)
}

func (m *Manager) refitActiveTabLocked() {
	c := m.conn.Load()
	if c == nil {
		return
	}
	page := m.activePageLocked()
	if page == nil {
		// Closing the last tab leaves nothing to stream; without clearing the flag
		// the next page would be created by syncScreencastLocked thinking a stream
		// is already running.
		m.subMu.Lock()
		m.screencast = false
		m.lastFrame = nil
		m.subMu.Unlock()
		return
	}
	m.presentPageLocked(c, page)
	if m.viewportSet {
		page.applyViewport(m.viewport)
	}
	m.subMu.Lock()
	m.screencast = false
	m.subMu.Unlock()
	m.syncScreencastLocked(page)
}

// dropTarget handles a target that disappeared on its own (the page called
// window.close(), crashed, ...). It runs on the CDP read goroutine, so the
// refit that talks to CDP happens in a goroutine that takes opMu.
func (m *Manager) dropTarget(targetID string) {
	existed, wasActive := m.removeTarget(targetID)
	if !existed {
		return
	}
	m.notifyState()
	if !wasActive {
		return
	}
	go func() {
		m.opMu.Lock()
		defer m.opMu.Unlock()
		if m.alive() {
			m.refitActiveTabLocked()
		}
	}()
}

// adoptTarget attaches a page target created by the page itself (target=_blank)
// and assigns it to its opener's conversation scope.
func (m *Manager) adoptTarget(targetID, url, openerID string) {
	m.opMu.Lock()
	page := m.adoptTargetLocked(targetID, url, openerID, "")
	m.opMu.Unlock()
	if page != nil {
		m.notifyState()
	}
}

// adoptTargetLocked attaches targetID if it is a new user page target and
// assigns it to its opener's owner scope (or fallbackOwner / current view scope
// when Chrome does not report an openerId). It only switches the panel's
// displayed tab and screencast when the panel is viewing that scope.
// opMu held.
func (m *Manager) adoptTargetLocked(targetID, url, openerID, fallbackOwner string) *Page {
	if !m.alive() {
		return nil
	}
	if m.initialTargets[targetID] {
		return nil
	}
	m.pagesMu.RLock()
	_, exists := m.pages[targetID]
	var openerKnown bool
	var openerOwner string
	if openerID != "" {
		if opener := m.pages[openerID]; opener != nil {
			openerKnown = true
			openerOwner = opener.Owner
		}
	}
	viewScope := m.viewScope
	m.pagesMu.RUnlock()
	if exists {
		return nil
	}
	// In attach mode the user is also browsing normally in their daily Chrome:
	// only auto-adopt tabs spawned from a tab Tachi already owns (target=_blank /
	// window.open), never tabs the user opened manually in their own windows.
	if m.attached.Load() && !openerKnown {
		return nil
	}
	owner := openerOwner
	if owner == "" && openerID == "" {
		if fallbackOwner != "" {
			owner = fallbackOwner
		} else {
			owner = viewScope
		}
	}
	page, err := m.attachLocked(targetID, url, owner)
	if err != nil {
		return nil
	}
	display := m.shouldDisplayScopeLocked(owner)
	var old *Page
	m.pagesMu.Lock()
	if owner != "" {
		m.scopeActive[owner] = targetID
	}
	if display {
		old = m.pages[m.active]
		m.active = targetID
	}
	m.pagesMu.Unlock()
	if display {
		// Bring the newly adopted page to the front of its headless window and
		// stop the previous tab's stream so frames start immediately and the old
		// tab never overwrites the canvas.
		m.presentPageLocked(m.conn.Load(), page)
		m.restartScreencastLocked(old, page)
	}
	return page
}

// adoptPendingTargetsLocked drains any Target.targetCreated notifications that
// arrived while opMu was held and adopts them. Returns the last newly adopted
// page belonging to scope (or any scope when scope == ""). opMu held.
func (m *Manager) adoptPendingTargetsLocked(scope string) *Page {
	m.pendingMu.Lock()
	pending := m.pendingTargets
	m.pendingTargets = nil
	m.pendingMu.Unlock()
	var adopted *Page
	for _, pt := range pending {
		if p := m.adoptTargetLocked(pt.id, pt.url, pt.openerID, scope); p != nil {
			if scope == "" || p.Owner == scope {
				adopted = p
			}
		}
	}
	return adopted
}

func (m *Manager) currentViewScope() string {
	m.pagesMu.RLock()
	defer m.pagesMu.RUnlock()
	return m.viewScope
}

func (m *Manager) shouldDisplayScopeLocked(scope string) bool {
	m.pagesMu.RLock()
	view := m.viewScope
	m.pagesMu.RUnlock()
	return view == "" || view == scope
}

func (m *Manager) isActiveSession(sessionID string) bool {
	m.pagesMu.RLock()
	p := m.pages[m.active]
	m.pagesMu.RUnlock()
	return p != nil && p.SessionID == sessionID
}

func (m *Manager) hasPage(targetID string) bool {
	m.pagesMu.RLock()
	_, ok := m.pages[targetID]
	m.pagesMu.RUnlock()
	return ok
}

// --- page/frame plumbing (opMu held) ---

func (m *Manager) attachLocked(targetID, url, owner string) (*Page, error) {
	c := m.conn.Load()
	var res struct {
		SessionID string `json:"sessionId"`
	}
	if err := c.call("", "Target.attachToTarget", map[string]any{"targetId": targetID, "flatten": true}, &res); err != nil {
		return nil, err
	}
	page := &Page{
		m:                 m,
		TargetID:          targetID,
		SessionID:         res.SessionID,
		Owner:             owner,
		url:               url,
		mainWorldCtxs:     map[int]bool{},
		frameSessions:     map[string]string{},
		frameTargetBySess: map[string]string{},
		refs:              map[string]refTarget{},
	}
	m.pageBySession.Store(page.SessionID, page)
	for _, method := range []string{"Page.enable", "DOM.enable", "Accessibility.enable", "Runtime.enable"} {
		if err := c.call(page.SessionID, method, nil, nil); err != nil {
			m.pageBySession.Delete(page.SessionID)
			return nil, err
		}
	}
	// Diagnostics domains are best-effort (never fail tab attachment if a
	// restricted attach-mode proxy rejects them) and disable response body
	// buffering since we only inspect request metadata.
	page.setDiagCapture(
		c.call(page.SessionID, "Network.enable", networkEnableParams, nil) == nil,
		c.call(page.SessionID, "Log.enable", nil, nil) == nil,
	)
	m.enableFrameAutoAttach(c, page.SessionID)
	m.pagesMu.Lock()
	m.pages[targetID] = page
	if indexOf(m.order, targetID) < 0 {
		m.order = append(m.order, targetID)
	}
	m.pagesMu.Unlock()
	if m.viewportSet {
		page.applyViewport(m.viewport)
	}
	page.installAudioControlLocked(context.Background(), m.muted.Load())
	return page, nil
}

// ensurePageForScopeLocked returns scope's active page, creating a new tab
// owned by scope if it does not have one yet. Never reuses or overwrites tabs
// belonging to another scope.
func (m *Manager) ensurePageForScopeLocked(scope string) (*Page, error) {
	if err := m.ensureLocked(); err != nil {
		return nil, err
	}
	if p := m.activePageForScopeLocked(scope); p != nil {
		return p, nil
	}
	return m.newTabForScopeLocked(scope, "about:blank")
}

func (m *Manager) activePageLocked() *Page {
	m.pagesMu.RLock()
	defer m.pagesMu.RUnlock()
	return m.pages[m.active]
}

// activePageForScopeLocked returns the active page for scope (or the panel's
// displayed active page when scope == ""). When scope's recorded active tab is
// gone, it falls back to the first remaining tab owned by scope.
func (m *Manager) activePageForScopeLocked(scope string) *Page {
	if scope == "" {
		return m.activePageLocked()
	}
	m.pagesMu.Lock()
	defer m.pagesMu.Unlock()
	if id := m.scopeActive[scope]; id != "" {
		if p := m.pages[id]; p != nil && p.Owner == scope {
			return p
		}
	}
	for _, id := range m.order {
		if p := m.pages[id]; p != nil && p.Owner == scope {
			m.scopeActive[scope] = id
			return p
		}
	}
	delete(m.scopeActive, scope)
	return nil
}

func indexOf(list []string, v string) int {
	for i, s := range list {
		if s == v {
			return i
		}
	}
	return -1
}
