package browser

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"
)

// State returns the global browser state without touching CDP.
func (m *Manager) State() State {
	return m.StateForScope("")
}

// StateForScope returns a snapshot of the browser state filtered to scope's
// tabs (or all tabs when scope == ""), without touching CDP.
func (m *Manager) StateForScope(scope string) State {
	scope = strings.TrimSpace(scope)
	st := State{
		Running:   m.alive(),
		Mode:      m.Mode(),
		Muted:     m.Muted(),
		Scope:     scope,
		Downloads: m.visibleDownloads(),
		Waiting:   m.waitingNotices(),
	}
	m.pagesMu.RLock()
	activeID := m.active
	if scope != "" {
		activeID = m.scopeActive[scope]
		if p := m.pages[activeID]; p == nil || p.Owner != scope {
			activeID = ""
		}
	}
	var activePage *Page
	for _, id := range m.order {
		p := m.pages[id]
		if p == nil {
			continue
		}
		if scope != "" && p.Owner != scope {
			continue
		}
		if activeID == "" && scope != "" {
			activeID = id
		}
		p.mu.Lock()
		url, title, dw, dh := p.url, p.title, p.deviceWidth, p.deviceHeight
		p.mu.Unlock()
		if title == "" {
			title = url
		}
		st.Tabs = append(st.Tabs, Tab{ID: id, Title: title, URL: url, Active: id == activeID, Owner: p.Owner, Claimed: p.Claimed})
		if id == activeID {
			st.URL, st.Title = url, title
			st.PageWidth, st.PageHeight = dw, dh
			activePage = p
		}
	}
	m.pagesMu.RUnlock()
	st.Active = activeID
	if scope != "" {
		st.Handoff = m.handoffStateForScope(scope)
		st.UserTakeover = m.IsTakenOver(scope)
	} else if activePage != nil {
		if h := m.handoffStateForScope(activePage.Owner); h != nil {
			st.Handoff = h
		} else {
			st.Handoff = m.handoffStateForScope("")
		}
		st.UserTakeover = m.IsTakenOver(activePage.Owner)
	} else {
		st.Handoff = m.handoffStateForScope("")
		st.UserTakeover = m.IsTakenOver("")
	}
	if activePage != nil {
		st.Dialog = activePage.getPendingDialog()
	}
	return st
}

func (m *Manager) waitingNotices() []WaitingNotice {
	seen := map[string]bool{}
	var out []WaitingNotice

	m.handoffMu.Lock()
	var hScopes []string
	for sc := range m.handoffs {
		hScopes = append(hScopes, sc)
	}
	sort.Strings(hScopes)
	for _, sc := range hScopes {
		w := m.handoffs[sc]
		if w == nil {
			continue
		}
		seen[sc] = true
		out = append(out, WaitingNotice{
			Scope:  sc,
			Kind:   "handoff",
			Prompt: w.prompt,
		})
	}
	m.handoffMu.Unlock()

	m.takeoverMu.Lock()
	var tScopes []string
	for sc, ts := range m.takeovers {
		if ts != nil && ts.waiting && !seen[sc] {
			tScopes = append(tScopes, sc)
		}
	}
	sort.Strings(tScopes)
	for _, sc := range tScopes {
		seen[sc] = true
		out = append(out, WaitingNotice{
			Scope:  sc,
			Kind:   "takeover",
			Prompt: "已接管浏览器，操作完成后点击「交还 AI」继续",
		})
	}
	m.takeoverMu.Unlock()

	m.pagesMu.RLock()
	pages := make([]*Page, 0, len(m.order))
	for _, id := range m.order {
		if p := m.pages[id]; p != nil {
			pages = append(pages, p)
		}
	}
	m.pagesMu.RUnlock()

	for _, p := range pages {
		if seen[p.Owner] {
			continue
		}
		if dlg := p.getPendingDialog(); dlg != nil {
			seen[p.Owner] = true
			msg := dlg.Message
			if msg == "" {
				msg = dlg.Type
			}
			out = append(out, WaitingNotice{
				Scope:  p.Owner,
				Kind:   "dialog",
				Prompt: msg,
			})
		}
	}
	return out
}

// AddStateListener registers fn to be called whenever the browser state
// changes (navigation, title, tabs).
func (m *Manager) AddStateListener(fn func(State)) {
	m.stateSubsMu.Lock()
	m.stateSubs = append(m.stateSubs, fn)
	m.stateSubsMu.Unlock()
}

func (m *Manager) notifyState() {
	m.stateSubsMu.RLock()
	subs := append([]func(State){}, m.stateSubs...)
	m.stateSubsMu.RUnlock()
	if len(subs) == 0 {
		return
	}
	st := m.State()
	for _, fn := range subs {
		fn(st)
	}
}

// --- high-level operations used by tools and the panel ---

// Open navigates the scope's active page (or a new tab owned by scope) to
// rawURL. opMu is only held while creating/attaching the tab and dispatching
// Page.navigate; waiting for load completion runs unlocked so panel input and
// tab switching stay responsive.
func (m *Manager) Open(ctx context.Context, rawURL string, newTab bool) (State, error) {
	url, err := normalizeURL(rawURL)
	if err != nil {
		return State{}, err
	}
	if _, err := m.waitIfTakenOver(ctx); err != nil {
		return State{}, err
	}
	scope := ScopeFromContext(ctx)
	m.opMu.Lock()
	var page *Page
	if newTab {
		// ensurePageForScopeLocked would create an about:blank tab first, which
		// newTabForScopeLocked would then leave behind as a stray tab.
		err = m.ensureLocked()
		if err == nil {
			page, err = m.newTabForScopeLocked(scope, "about:blank")
		}
	} else {
		page, err = m.ensurePageForScopeLocked(scope)
	}
	var ferr error
	var frameBefore int64
	if err == nil {
		frameBefore = m.lastFrameAt.Load()
		page.dismissBlockingDialog(ctx)
		ferr = page.navigateStart(ctx, url)
	}
	m.opMu.Unlock()
	if err != nil {
		return State{}, err
	}
	if ferr != nil {
		return State{}, ferr
	}
	page.waitReady(ctx, 15*time.Second)
	m.kickScreencastIfStale(page, frameBefore)
	page.refreshInfo()
	m.notifyState()
	return m.StateForScope(scope), nil
}

// normalizeURL adds a scheme when missing and only allows http/https (plus
// about:blank): file:// would let a page or a model read local files through
// Snapshot, and chrome:// / data: reach browser internals or smuggle content.
func normalizeURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", fmt.Errorf("url is required")
	}
	lower := strings.ToLower(raw)
	if strings.HasPrefix(lower, "about:blank") {
		return "about:blank", nil
	}
	scheme := ""
	if i := strings.Index(raw, "://"); i >= 0 {
		scheme = strings.ToLower(raw[:i])
	}
	switch {
	case scheme == "http" || scheme == "https":
		return raw, nil
	case scheme != "":
		return "", fmt.Errorf("unsupported url scheme %q (only http and https are allowed)", scheme)
	case strings.Contains(lower, ":"):
		// a scheme we know is not an address, e.g. file:/etc/passwd, javascript:...
		if i := strings.Index(lower, ":"); i > 0 && !strings.Contains(lower[:i], "/") {
			switch scheme := lower[:i]; scheme {
			case "about", "data", "file", "chrome", "javascript", "blob", "view-source", "filesystem", "devtools":
				return "", fmt.Errorf("unsupported url scheme %q (only http and https are allowed)", scheme)
			}
		}
	}
	if isLocalDevHost(lower) {
		return "http://" + raw, nil
	}
	return "https://" + raw, nil
}

// isLocalDevHost reports whether a schemeless URL targets localhost or a
// loopback address, where local dev servers almost always speak plain HTTP.
func isLocalDevHost(lower string) bool {
	host := lower
	if i := strings.IndexAny(host, "/?#"); i >= 0 {
		host = host[:i]
	}
	if strings.HasPrefix(host, "[::1]") {
		rest := host[len("[::1]"):]
		return rest == "" || strings.HasPrefix(rest, ":")
	}
	if i := strings.IndexByte(host, ':'); i >= 0 {
		host = host[:i]
	}
	return host == "localhost" || strings.HasSuffix(host, ".localhost") || host == "127.0.0.1"
}

// navHistory runs a page navigation trigger (back/forward/reload) under opMu
// and waits for load readiness without holding opMu.
func (m *Manager) navHistory(ctx context.Context, start func(p *Page) error) error {
	if _, err := m.waitIfTakenOver(ctx); err != nil {
		return err
	}
	scope := ScopeFromContext(ctx)
	m.opMu.Lock()
	page, err := m.ensurePageForScopeLocked(scope)
	var frameBefore int64
	if err == nil {
		frameBefore = m.lastFrameAt.Load()
		page.dismissBlockingDialog(ctx)
		err = start(page)
	}
	m.opMu.Unlock()
	if err != nil {
		return err
	}
	page.waitReady(ctx, 15*time.Second)
	m.kickScreencastIfStale(page, frameBefore)
	page.refreshInfo()
	m.notifyState()
	return nil
}

// Back goes back in the scope's active page history without holding opMu across
// the page load wait.
func (m *Manager) Back(ctx context.Context) error {
	return m.navHistory(ctx, func(p *Page) error { return p.historyDeltaStart(ctx, -1) })
}

// Forward goes forward in history without holding opMu across the page load wait.
func (m *Manager) Forward(ctx context.Context) error {
	return m.navHistory(ctx, func(p *Page) error { return p.historyDeltaStart(ctx, 1) })
}

// Reload reloads the scope's active page without holding opMu across the page
// load wait.
func (m *Manager) Reload(ctx context.Context) error {
	return m.navHistory(ctx, func(p *Page) error { return p.reloadStart(ctx) })
}

// Snapshot returns the page as text. mode "text" returns the visible text;
// otherwise an accessibility tree with element refs.
func (m *Manager) Snapshot(ctx context.Context, detail, mode, query string) (string, error) {
	if detail == "" {
		detail = detailStandard
	}
	var out string
	err := m.withScopePage(ctx, func(page *Page) error {
		if dlg := page.getPendingDialog(); dlg != nil {
			out = formatPendingDialog(dlg)
			return nil
		}
		if mode == "text" {
			text, err := page.allVisibleText(ctx)
			if err != nil {
				return err
			}
			if q := strings.ToLower(strings.TrimSpace(query)); q != "" {
				var kept []string
				for _, line := range strings.Split(text, "\n") {
					if strings.Contains(strings.ToLower(line), q) {
						kept = append(kept, line)
					}
				}
				if len(kept) == 0 {
					out = fmt.Sprintf("(no visible text matching %q)", query)
					return nil
				}
				text = strings.Join(kept, "\n")
			}
			out = truncRunes(text, detailCharLimit(detail))
			if notes := page.drainDialogNotes(); notes != "" {
				out = notes + "\n\n" + out
			}
			return nil
		}
		text, refs, err := page.snapshot(detail, query)
		if err != nil {
			return err
		}
		// Only overwrite the diff baseline on unfiltered snapshots; a query-filtered
		// snapshot holds just a few lines and would make the next Act diff dump the
		// entire page.
		page.storeSnapshot(text, refs, strings.TrimSpace(query) == "")
		if notes := page.drainDialogNotes(); notes != "" {
			out = notes + "\n\n" + text
		} else {
			out = text
		}
		return nil
	})
	return out, err
}

// Act executes a sequence of actions against the scope's active page and
// returns a diff of the page structure before and after.
func (m *Manager) Act(ctx context.Context, actions []Action) (string, error) {
	if len(actions) == 0 {
		return "", fmt.Errorf("actions is required")
	}
	scope := ScopeFromContext(ctx)
	if waited, err := m.waitIfTakenOver(ctx); err != nil {
		return "", err
	} else if waited {
		return m.takeoverResumeReport(scope, 0, len(actions)), nil
	}
	m.opMu.Lock()
	page, err := m.ensurePageForScopeLocked(scope)
	if err != nil {
		m.opMu.Unlock()
		return "", err
	}
	dlBefore := m.downloadSnapshot()
	// If a dialog is already open and the first action is not handling it, report
	// immediately instead of hanging on snapshot/input CDP calls.
	if dlg := page.getPendingDialog(); dlg != nil && !strings.EqualFold(actions[0].Type, "dialog") {
		m.opMu.Unlock()
		return formatPendingDialog(dlg), nil
	}
	before := ""
	page.mu.Lock()
	before = page.lastSnapshot
	page.mu.Unlock()
	if before == "" && !page.hasPendingDialog() {
		if text, refs, err := page.snapshot(detailStandard, ""); err == nil {
			page.storeSnapshot(text, refs, true)
			before = text
		}
	}
	var problems []string
	switchedTab := false
	// Drain any earlier Target.targetCreated notifications and snapshot known
	// tab IDs so we detect tabs spawned by these actions whether adopted inline
	// or by adoptTarget while settle temporarily released opMu.
	m.pendingMu.Lock()
	m.pendingTargets = nil
	m.pendingMu.Unlock()
	knownTabs := make(map[string]bool)
	m.pagesMu.RLock()
	for id := range m.pages {
		knownTabs[id] = true
	}
	m.pagesMu.RUnlock()
	for i, a := range actions {
		if i > 0 && IsAgentContext(ctx) && m.IsTakenOver(scope) {
			m.opMu.Unlock()
			if _, err := m.waitIfTakenOver(ctx); err != nil {
				return "", err
			}
			return m.takeoverResumeReport(scope, i, len(actions)), nil
		}
		if i > 0 && page.hasPendingDialog() && !strings.EqualFold(a.Type, "dialog") {
			break
		}
		if err := page.doAction(ctx, a); err != nil {
			problems = append(problems, fmt.Sprintf("action %d (%s): %v", i+1, a.Type, err))
			break
		}
		adopted := m.adoptPendingTargetsLocked(scope)
		if adopted == nil {
			if cur := m.activePageForScopeLocked(scope); cur != nil && !knownTabs[cur.TargetID] {
				adopted = cur
			}
		}
		if adopted != nil {
			knownTabs[adopted.TargetID] = true
			adopted.waitReadyUnlocked(ctx, 10*time.Second)
			adopted.refreshInfo()
			page = adopted
			switchedTab = true
		}
		if !m.hasPage(page.TargetID) {
			problems = append(problems, "active tab was closed during action")
			break
		}
		if page.hasPendingDialog() {
			// Pause the sequence if a blocking dialog opened; next step may handle
			// it if explicitly specified, otherwise return immediately.
			if i+1 >= len(actions) || !strings.EqualFold(actions[i+1].Type, "dialog") {
				break
			}
		}
	}
	if !m.hasPage(page.TargetID) {
		m.opMu.Unlock()
		m.notifyState()
		return "", fmt.Errorf("%s", strings.Join(problems, "; "))
	}
	if dlg := page.getPendingDialog(); dlg != nil {
		notes := page.drainDialogNotes()
		dls := m.formatNewDownloads(dlBefore)
		m.opMu.Unlock()
		m.notifyState()
		if len(problems) > 0 {
			return "", fmt.Errorf("%s", strings.Join(problems, "; "))
		}
		var parts []string
		if notes != "" {
			parts = append(parts, notes)
		}
		if dls != "" {
			parts = append(parts, dls)
		}
		parts = append(parts, formatPendingDialog(dlg))
		return strings.Join(parts, "\n\n"), nil
	}
	page.refreshInfo()
	after, refs, err := page.snapshot(detailStandard, "")
	if err == nil {
		page.storeSnapshot(after, refs, true)
	}
	notes := page.drainDialogNotes()
	dls := m.formatNewDownloads(dlBefore)
	page.mu.Lock()
	title, url := page.title, page.url
	page.mu.Unlock()
	m.opMu.Unlock()
	m.notifyState()

	if err != nil {
		if len(problems) > 0 {
			return "", fmt.Errorf("%s; snapshot: %v", strings.Join(problems, "; "), err)
		}
		return "", err
	}
	if len(problems) > 0 {
		return "", fmt.Errorf("%s", strings.Join(problems, "; "))
	}
	var prefix []string
	if notes != "" {
		prefix = append(prefix, notes)
	}
	if dls != "" {
		prefix = append(prefix, dls)
	}
	body := formatDiff(before, after)
	if switchedTab {
		if title == "" {
			title = url
		}
		body = fmt.Sprintf("Opened new tab (now active): %s\nURL: %s\n\n%s", title, url, after)
	}
	if len(prefix) > 0 {
		return strings.Join(prefix, "\n") + "\n\n" + body, nil
	}
	return body, nil
}

// takeoverResumeReport captures the refreshed page state after the user took
// over the browser and handed control back, so the AI re-evaluates the updated
// page instead of blindly clicking stale refs.
func (m *Manager) takeoverResumeReport(scope string, completed, total int) string {
	title, url, outline := m.refreshedOutline(scope)
	header := fmt.Sprintf("User took over the browser and handed control back (%d/%d queued actions completed; remaining actions were skipped so you can inspect the updated page before acting).", completed, total)
	if outline != "" {
		return fmt.Sprintf("%s\nPage: %s\nURL: %s\n\n%s", header, title, url, outline)
	}
	return fmt.Sprintf("%s\nPage: %s\nURL: %s", header, title, url)
}

// ListTabs returns the tabs belonging to ctx's scope (or all tabs when
// unscoped) in order.
func (m *Manager) ListTabs(ctx context.Context) ([]Tab, error) {
	return m.StateForScope(ScopeFromContext(ctx)).Tabs, nil
}

// NewTab opens a blank tab owned by ctx's scope and makes it active for that
// scope.
func (m *Manager) NewTab(ctx context.Context) (State, error) {
	if _, err := m.waitIfTakenOver(ctx); err != nil {
		return State{}, err
	}
	scope := ScopeFromContext(ctx)
	m.opMu.Lock()
	err := m.ensureLocked()
	if err == nil {
		_, err = m.newTabForScopeLocked(scope, "about:blank")
	}
	m.opMu.Unlock()
	if err != nil {
		return State{}, err
	}
	m.notifyState()
	return m.StateForScope(scope), nil
}

func (m *Manager) newTabForScopeLocked(scope, url string) (*Page, error) {
	c := m.conn.Load()
	display := m.shouldDisplayScopeLocked(scope)
	params := map[string]any{"url": url}
	if m.attached.Load() {
		// In attach mode the browser is the user's daily Chrome, and creating a tab in the
		// foreground (or in a new window — a fresh window raises itself just the same) pulls the
		// Chrome window forward and takes keyboard focus away from Tachi. That is the same rule
		// presentPageLocked follows when it emulates focus instead of activating the target. So
		// the tab is created in the BACKGROUND in whatever window the user already has: it lands
		// in their tab strip without changing what they are looking at, and the panel still
		// renders it because streaming a background tab enables focus emulation.
		params["background"] = true
	} else if scope != "" {
		// In --headless=new, multiple tabs inside the same BrowserWindow mark
		// inactive tabs as occluded, stalling Input.* dispatches for ~5s per
		// action. Giving each scoped tab its own headless window keeps every
		// conversation's active tab unoccluded even while the user views a
		// different conversation in the panel.
		params["newWindow"] = true
	}
	var res struct {
		TargetID string `json:"targetId"`
	}
	if err := c.call("", "Target.createTarget", params, &res); err != nil {
		return nil, err
	}
	old := m.activePageLocked()
	page, err := m.attachLocked(res.TargetID, url, scope)
	if err != nil {
		return nil, err
	}
	m.pagesMu.Lock()
	if scope != "" {
		m.scopeActive[scope] = res.TargetID
	}
	if display {
		m.active = res.TargetID
	}
	m.pagesMu.Unlock()
	if display {
		m.presentPageLocked(c, page)
		m.restartScreencastLocked(old, page)
	}
	return page, nil
}

// SelectTab makes the given target the active tab for ctx's scope (and updates
// the panel view if the panel is viewing that scope). Tabs owned by another
// scope are rejected.
func (m *Manager) SelectTab(ctx context.Context, id string) error {
	if _, err := m.waitIfTakenOver(ctx); err != nil {
		return err
	}
	scope := ScopeFromContext(ctx)
	m.opMu.Lock()
	defer m.opMu.Unlock()
	if err := m.ensureLocked(); err != nil {
		return err
	}
	m.pagesMu.RLock()
	page := m.pages[id]
	old := m.pages[m.active]
	m.pagesMu.RUnlock()
	if page == nil || (scope != "" && page.Owner != scope) {
		return fmt.Errorf("no such tab: %s", id)
	}
	display := m.shouldDisplayScopeLocked(page.Owner)
	m.pagesMu.Lock()
	if page.Owner != "" {
		m.scopeActive[page.Owner] = id
	}
	if display {
		m.active = id
	}
	m.pagesMu.Unlock()
	if display {
		m.presentPageLocked(m.conn.Load(), page)
		m.restartScreencastLocked(old, page)
	}
	m.notifyState()
	return nil
}

// CloseTab closes the given tab. When ctx carries a scope, tabs owned by other
// scopes cannot be closed. Closing a scope's last tab leaves the browser
// running without switching into another scope's tab.
func (m *Manager) CloseTab(ctx context.Context, id string) error {
	if _, err := m.waitIfTakenOver(ctx); err != nil {
		return err
	}
	scope := ScopeFromContext(ctx)
	m.opMu.Lock()
	defer m.opMu.Unlock()
	if err := m.ensureLocked(); err != nil {
		return err
	}
	m.pagesMu.RLock()
	page, ok := m.pages[id]
	m.pagesMu.RUnlock()
	if !ok || (scope != "" && page.Owner != scope) {
		return fmt.Errorf("no such tab: %s", id)
	}
	if page.Claimed {
		// Imported from the user's daily Chrome: detach so it stays open in
		// Chrome while leaving this conversation's tab strip.
		m.detachPageLocked(ctx, page)
	} else {
		page.dismissBlockingDialog(ctx)
		c := m.conn.Load()
		if err := c.call("", "Target.closeTarget", map[string]any{"targetId": id}, nil); err != nil {
			return err
		}
	}
	existed, wasActive := m.removeTarget(id)
	if existed {
		if wasActive {
			m.refitActiveTabLocked()
		}
		m.notifyState()
	}
	return nil
}
