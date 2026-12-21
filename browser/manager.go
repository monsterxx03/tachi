package browser

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// ErrNoChrome is returned when no Chrome/Chromium binary can be found.
var ErrNoChrome = errors.New("no chrome binary")

// Tab describes one page target in the managed browser.
type Tab struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	URL    string `json:"url"`
	Active bool   `json:"active"`
}

// State is the snapshot of the browser the desktop panel and frontend render.
type State struct {
	Running   bool           `json:"running"`
	URL       string         `json:"url"`
	Title     string         `json:"title"`
	Active    string         `json:"active"`
	Tabs      []Tab          `json:"tabs"`
	Handoff   *HandoffState  `json:"handoff,omitempty"`
	Dialog    *DialogInfo    `json:"dialog,omitempty"`
	Downloads []DownloadInfo `json:"downloads,omitempty"`
}

// Page is one attached page target.
type Page struct {
	m         *Manager
	TargetID  string
	SessionID string

	mu            sync.Mutex
	url           string
	title         string
	refs          map[string]int // ref -> backendDOMNodeId (from the last snapshot)
	lastSnapshot  string
	pendingDialog *DialogInfo
	dialogOpened  chan struct{}
	recentDialogs []string
}

// Manager owns the single managed Chrome process and its pages. Public methods
// that talk to CDP are serialised by opMu; the read goroutine (events, frames)
// never takes opMu, so it can keep running while a command waits for its reply.
type Manager struct {
	dir        string
	chromePath string // optional override; empty = search

	opMu sync.Mutex

	conn   atomic.Pointer[cdpConn]
	cmd    *exec.Cmd
	exitCh <-chan error

	pagesMu       sync.RWMutex
	pages         map[string]*Page // targetId -> page
	order         []string         // targetIds in tab order
	active        string
	pageBySession sync.Map // sessionId -> *Page

	// initialTargets are the page targets that existed when Chrome started; they
	// are never adopted as user tabs (guarded by opMu).
	initialTargets map[string]bool

	// pendingTargets buffers Target.targetCreated page targets that arrive while
	// opMu is held (e.g. clicking a target=_blank link inside Act) so Act can
	// adopt them immediately instead of returning a stale diff on the old tab.
	pendingMu      sync.Mutex
	pendingTargets []pendingTarget

	subMu       sync.Mutex
	frameSubs   map[int]chan []byte
	nextSubID   int
	lastFrame   []byte
	screencast  bool // whether the active page is currently streaming frames
	lastFrameAt atomic.Int64 // UnixNano of last screencast frame for ack pacing

	stateSubsMu sync.RWMutex
	stateSubs   []func(State)

	handoffMu sync.Mutex
	handoff   *handoffWaiter

	dlMu      sync.Mutex
	downloads []*DownloadInfo

	viewport    Viewport
	viewportSet bool
}

type pendingTarget struct {
	id  string
	url string
}

// Viewport is the CSS size and device pixel ratio the panel wants the page
// laid out at.
type Viewport struct {
	Width  int     `json:"width"`
	Height int     `json:"height"`
	DPR    float64 `json:"dpr"`
}

var (
	defaultOnce sync.Once
	defaultMgr  *Manager
)

// Default returns the process-wide manager, rooted at ~/.tachi/browser.
func Default() *Manager {
	defaultOnce.Do(func() {
		home, _ := os.UserHomeDir()
		defaultMgr = New(filepath.Join(home, ".tachi", "browser"))
	})
	return defaultMgr
}

// New creates a manager storing its Chrome profile under dir.
func New(dir string) *Manager {
	return &Manager{
		dir:       dir,
		pages:     map[string]*Page{},
		frameSubs: map[int]chan []byte{},
	}
}

// SetChromePath overrides Chrome discovery (used by tests).
func (m *Manager) SetChromePath(p string) {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	m.chromePath = p
}

func (m *Manager) resolveChromeLocked() (string, error) {
	if m.chromePath != "" {
		return m.chromePath, nil
	}
	path, err := findChrome()
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrNoChrome, err)
	}
	return path, nil
}

func (m *Manager) alive() bool {
	c := m.conn.Load()
	if c == nil {
		return false
	}
	select {
	case <-c.done:
		return false
	default:
		return true
	}
}

// ensureLocked starts Chrome and connects CDP if it is not running. opMu held.
func (m *Manager) ensureLocked() error {
	if m.alive() {
		return nil
	}
	path, err := m.resolveChromeLocked()
	if err != nil {
		return err
	}
	// A dead connection leaves its process behind; reap it before relaunching.
	if m.cmd != nil {
		_ = m.cmd.Process.Kill()
		m.cmd = nil
		m.exitCh = nil
	}
	cmd, exitCh, wsURL, err := launchChrome(path, m.dir)
	if err != nil {
		return err
	}
	conn, err := dialCDP(wsURL, m.handleEvent)
	if err != nil {
		_ = cmd.Process.Kill()
		return err
	}
	m.cmd = cmd
	m.exitCh = exitCh
	m.conn.Store(conn)
	m.resetPagesLocked()
	// Watch for unexpected Chrome exits so connected panels learn Running=false
	// instead of sitting on a frozen frame forever.
	go func(c *cdpConn) {
		<-c.done
		if !m.conn.CompareAndSwap(c, nil) {
			return
		}
		m.opMu.Lock()
		if m.conn.Load() == nil {
			m.resetPagesLocked()
			m.subMu.Lock()
			m.lastFrame = nil
			m.subMu.Unlock()
		}
		m.opMu.Unlock()
		m.notifyState()
	}(conn)
	// Discover new page targets (target=_blank, window.open) so they become tabs. The
	// targets that already exist (Chrome's initial about:blank) are remembered and
	// skipped by adoptTarget so they can never hijack the active tab.
	m.initialTargets = map[string]bool{}
	m.pendingMu.Lock()
	m.pendingTargets = nil
	m.pendingMu.Unlock()
	var targets struct {
		TargetInfos []struct {
			TargetID string `json:"targetId"`
			Type     string `json:"type"`
		} `json:"targetInfos"`
	}
	if conn.call("", "Target.getTargets", nil, &targets) == nil {
		for _, t := range targets.TargetInfos {
			if t.Type == "page" {
				m.initialTargets[t.TargetID] = true
			}
		}
	}
	_ = conn.call("", "Target.setDiscoverTargets", map[string]any{"discover": true}, nil)
	m.configureDownloadsLocked(conn)
	return nil
}

func (m *Manager) resetPagesLocked() {
	m.pagesMu.Lock()
	m.pages = map[string]*Page{}
	m.order = nil
	m.active = ""
	m.pagesMu.Unlock()
	m.pageBySession.Range(func(k, _ any) bool { m.pageBySession.Delete(k); return true })
	m.subMu.Lock()
	m.screencast = false
	m.subMu.Unlock()
}

// Close terminates the managed Chrome process cleanly (asking Chrome to flush
// its profile/cookies via Browser.close first, falling back to SIGKILL if it
// does not exit promptly).
func (m *Manager) Close() {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	c := m.conn.Swap(nil)
	cmd := m.cmd
	exitCh := m.exitCh
	m.cmd = nil
	m.exitCh = nil

	if c != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = c.callContext(ctx, "", "Browser.close", nil, nil)
		cancel()
		c.close()
	}
	if cmd != nil {
		exited := false
		if exitCh != nil {
			select {
			case <-exitCh:
				exited = true
			case <-time.After(2 * time.Second):
			}
		}
		if !exited {
			_ = cmd.Process.Kill()
			if exitCh != nil {
				select {
				case <-exitCh:
				case <-time.After(1 * time.Second):
				}
			}
		}
	}
	m.resetPagesLocked()
	m.ResolveHandoff(false)
}

// --- event handling (read goroutine; never takes opMu) ---

// minScreencastFrameInterval caps Chrome's screencast emission rate via CDP's
// native screencastFrameAck backpressure (~20 fps max). Static/idle pages whose
// frames arrive >50ms apart are still acked immediately with zero added latency.
const minScreencastFrameInterval = 50 * time.Millisecond

func (m *Manager) handleEvent(sessionID, method string, params json.RawMessage) {
	switch method {
	case "Page.screencastFrame":
		var p struct {
			Data      string `json:"data"`
			FrameID   int    `json:"sessionId"`
			SessionID int    `json:"-"`
		}
		if err := json.Unmarshal(params, &p); err != nil {
			return
		}
		if c := m.conn.Load(); c != nil {
			now := time.Now().UnixNano()
			prev := m.lastFrameAt.Swap(now)
			var delay time.Duration
			if prev > 0 {
				if elapsed := time.Duration(now - prev); elapsed < minScreencastFrameInterval {
					delay = minScreencastFrameInterval - elapsed
				}
			}
			go func(conn *cdpConn, sid string, frameID int, wait time.Duration) {
				if wait > 0 {
					timer := time.NewTimer(wait)
					select {
					case <-timer.C:
					case <-conn.done:
						timer.Stop()
						return
					}
				}
				_ = conn.call(sid, "Page.screencastFrameAck", map[string]any{"sessionId": frameID}, nil)
			}(c, sessionID, p.FrameID, delay)
		}
		// Ignore lingering frames from a tab that is no longer active so tab
		// switches never flash an old tab's frame on the canvas.
		if !m.isActiveSession(sessionID) {
			return
		}
		if jpeg, err := base64.StdEncoding.DecodeString(p.Data); err == nil {
			m.publishFrame(jpeg)
		}
	case "Page.frameNavigated":
		var p struct {
			Frame struct {
				ID       string `json:"id"`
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
				m.notifyState()
			}
		}
	case "Page.navigatedWithinDocument":
		// SPA pushState / replaceState / hash navigation: frameNavigated and
		// loadEventFired do not fire, so refresh URL and title from the page.
		m.refreshPageInfo(sessionID)
	case "Page.loadEventFired":
		m.refreshPageInfo(sessionID)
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
			} `json:"targetInfo"`
		}
		if json.Unmarshal(params, &p) == nil && p.TargetInfo.Type == "page" && p.TargetInfo.TargetID != "" {
			m.pendingMu.Lock()
			m.pendingTargets = append(m.pendingTargets, pendingTarget{id: p.TargetInfo.TargetID, url: p.TargetInfo.URL})
			m.pendingMu.Unlock()
			go m.adoptTarget(p.TargetInfo.TargetID, p.TargetInfo.URL)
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
				go c.call(sessionID, "Page.handleJavaScriptDialog", map[string]any{"accept": true}, nil)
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
		page := v.(*Page)
		c := m.conn.Load()
		if c == nil {
			return
		}
		var res struct {
			Result struct {
				Value string `json:"value"`
			} `json:"result"`
		}
		err := c.call(sessionID, "Runtime.evaluate", map[string]any{
			"expression":    "JSON.stringify({url: location.href, title: document.title})",
			"returnByValue": true,
		}, &res)
		if err != nil || res.Result.Value == "" {
			return
		}
		var info struct {
			URL   string `json:"url"`
			Title string `json:"title"`
		}
		if json.Unmarshal([]byte(res.Result.Value), &info) != nil {
			return
		}
		page.mu.Lock()
		page.url = info.URL
		page.title = info.Title
		page.mu.Unlock()
		m.notifyState()
	}()
}

// removeTarget forgets a tab target in the maps and, when it was the active
// one, points active at the first remaining tab. Returns whether it existed.
func (m *Manager) removeTarget(targetID string) bool {
	m.pagesMu.Lock()
	page, ok := m.pages[targetID]
	if ok {
		delete(m.pages, targetID)
		if i := indexOf(m.order, targetID); i >= 0 {
			m.order = append(m.order[:i], m.order[i+1:]...)
		}
		if m.active == targetID {
			m.active = ""
			if len(m.order) > 0 {
				m.active = m.order[0]
			}
		}
	}
	m.pagesMu.Unlock()
	if ok {
		m.pageBySession.Delete(page.SessionID)
	}
	return ok
}

// refitActiveTabLocked makes the active tab actually visible again after the
// previously active one went away (closed by the panel, by window.close(), or
// crashed): activate the target, re-apply the panel viewport and start its
// screencast. Without this the panel keeps showing nothing — the closed tab's
// stream is gone and nobody started one for the tab that became active.
// opMu held.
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
		m.subMu.Unlock()
		return
	}
	_ = c.call("", "Target.activateTarget", map[string]any{"targetId": page.TargetID}, nil)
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
	if !m.removeTarget(targetID) {
		return
	}
	m.notifyState()
	go func() {
		m.opMu.Lock()
		defer m.opMu.Unlock()
		if m.alive() {
			m.refitActiveTabLocked()
		}
	}()
}

// adoptTarget attaches a page target created by the page itself (target=_blank)
// and makes it the active tab.
func (m *Manager) adoptTarget(targetID, url string) {
	m.opMu.Lock()
	page := m.adoptTargetLocked(targetID, url)
	m.opMu.Unlock()
	if page != nil {
		m.notifyState()
	}
}

// adoptTargetLocked attaches targetID if it is a new user page target and makes
// it active. Returns the newly attached page, or nil if skipped/already known.
// opMu held.
func (m *Manager) adoptTargetLocked(targetID, url string) *Page {
	if !m.alive() {
		return nil
	}
	if m.initialTargets[targetID] {
		return nil
	}
	m.pagesMu.RLock()
	_, exists := m.pages[targetID]
	m.pagesMu.RUnlock()
	if exists {
		return nil
	}
	page, err := m.attachLocked(targetID, url)
	if err != nil {
		return nil
	}
	m.pagesMu.Lock()
	old := m.pages[m.active]
	m.active = targetID
	m.pagesMu.Unlock()
	// Stop the previous tab's stream: with two screencasts running, the old tab's
	// frames would keep overwriting the canvas with the wrong page.
	m.restartScreencastLocked(old, page)
	return page
}

// adoptPendingTargetsLocked drains any Target.targetCreated notifications that
// arrived while opMu was held and adopts them. Returns the last newly adopted
// page (if any). opMu held.
func (m *Manager) adoptPendingTargetsLocked() *Page {
	m.pendingMu.Lock()
	pending := m.pendingTargets
	m.pendingTargets = nil
	m.pendingMu.Unlock()
	var adopted *Page
	for _, pt := range pending {
		if p := m.adoptTargetLocked(pt.id, pt.url); p != nil {
			adopted = p
		}
	}
	return adopted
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

func (m *Manager) attachLocked(targetID, url string) (*Page, error) {
	c := m.conn.Load()
	var res struct {
		SessionID string `json:"sessionId"`
	}
	if err := c.call("", "Target.attachToTarget", map[string]any{"targetId": targetID, "flatten": true}, &res); err != nil {
		return nil, err
	}
	page := &Page{m: m, TargetID: targetID, SessionID: res.SessionID, url: url, refs: map[string]int{}}
	for _, method := range []string{"Page.enable", "DOM.enable", "Accessibility.enable"} {
		if err := c.call(page.SessionID, method, nil, nil); err != nil {
			return nil, err
		}
	}
	m.pagesMu.Lock()
	m.pages[targetID] = page
	if indexOf(m.order, targetID) < 0 {
		m.order = append(m.order, targetID)
	}
	m.pagesMu.Unlock()
	m.pageBySession.Store(page.SessionID, page)
	if m.viewportSet {
		page.applyViewport(m.viewport)
	}
	return page, nil
}

// ensurePageLocked returns the active page, creating one if none exists.
func (m *Manager) ensurePageLocked() (*Page, error) {
	if err := m.ensureLocked(); err != nil {
		return nil, err
	}
	m.pagesMu.RLock()
	if p := m.pages[m.active]; p != nil {
		m.pagesMu.RUnlock()
		return p, nil
	}
	m.pagesMu.RUnlock()

	c := m.conn.Load()
	var res struct {
		TargetID string `json:"targetId"`
	}
	if err := c.call("", "Target.createTarget", map[string]any{"url": "about:blank"}, &res); err != nil {
		return nil, err
	}
	page, err := m.attachLocked(res.TargetID, "about:blank")
	if err != nil {
		return nil, err
	}
	m.pagesMu.Lock()
	m.active = res.TargetID
	m.pagesMu.Unlock()
	m.syncScreencastLocked(page)
	return page, nil
}

func (m *Manager) activePageLocked() *Page {
	m.pagesMu.RLock()
	defer m.pagesMu.RUnlock()
	return m.pages[m.active]
}

func indexOf(list []string, v string) int {
	for i, s := range list {
		if s == v {
			return i
		}
	}
	return -1
}

// State returns the current browser state without touching CDP.
func (m *Manager) State() State {
	st := State{
		Running:   m.alive(),
		Handoff:   m.handoffState(),
		Downloads: m.visibleDownloads(),
	}
	m.pagesMu.RLock()
	st.Active = m.active
	var activePage *Page
	for _, id := range m.order {
		p := m.pages[id]
		if p == nil {
			continue
		}
		p.mu.Lock()
		url, title := p.url, p.title
		p.mu.Unlock()
		if title == "" {
			title = url
		}
		st.Tabs = append(st.Tabs, Tab{ID: id, Title: title, URL: url, Active: id == m.active})
		if id == m.active {
			st.URL, st.Title = url, title
			activePage = p
		}
	}
	m.pagesMu.RUnlock()
	if activePage != nil {
		st.Dialog = activePage.getPendingDialog()
	}
	return st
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

// EnsureStarted launches Chrome if it is not running, ensures an active tab
// exists, and starts screencasting if any frame subscriber is attached.
func (m *Manager) EnsureStarted() error {
	m.opMu.Lock()
	page, err := m.ensurePageLocked()
	if err == nil {
		m.syncScreencastLocked(page)
	}
	m.opMu.Unlock()
	if err != nil {
		return err
	}
	m.notifyState()
	return nil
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
		_ = c.call(page.SessionID, "Page.stopScreencast", nil, nil)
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

// syncScreencastLocked starts streaming on page if someone is watching, or
// stops the previous page's stream. opMu held.
func (m *Manager) syncScreencastLocked(page *Page) {
	if page == nil {
		return
	}
	watch := m.hasViewers()
	m.subMu.Lock()
	already := m.screencast
	if watch {
		m.screencast = true
	} else {
		m.screencast = false
	}
	m.subMu.Unlock()
	c := m.conn.Load()
	if watch && !already && c != nil {
		_ = c.call(page.SessionID, "Page.startScreencast", screencastParams(), nil)
	}
}

// restartScreencastLocked stops the previous screencast and starts one on the
// newly active page (used after switching tabs).
func (m *Manager) restartScreencastLocked(oldPage, newPage *Page) {
	c := m.conn.Load()
	if c == nil {
		return
	}
	// The panel's viewport is per-page state in Chrome: a tab that sat inactive while the
	// panel was resized still has the old size. Without re-applying it here the frames of a
	// re-activated tab come back at the stale dimensions and look squashed on the canvas.
	if newPage != nil && m.viewportSet {
		newPage.applyViewport(m.viewport)
	}
	if oldPage != nil && oldPage != newPage {
		_ = c.call(oldPage.SessionID, "Page.stopScreencast", nil, nil)
	}
	watch := newPage != nil && m.hasViewers()
	m.lastFrameAt.Store(0)
	m.subMu.Lock()
	m.lastFrame = nil
	m.screencast = watch
	m.subMu.Unlock()
	if watch {
		_ = c.call(newPage.SessionID, "Page.startScreencast", screencastParams(), nil)
	}
}

// --- high-level operations used by tools and the panel ---

// Open navigates the active page (or a new tab) to rawURL. opMu is only held
// while creating/attaching the tab and dispatching Page.navigate; waiting for
// load completion runs unlocked so panel input and tab switching stay responsive.
func (m *Manager) Open(ctx context.Context, rawURL string, newTab bool) (State, error) {
	url, err := normalizeURL(rawURL)
	if err != nil {
		return State{}, err
	}
	m.opMu.Lock()
	var page *Page
	if newTab {
		// ensurePageLocked would create an about:blank tab first, which
		// newTabLocked would then leave behind as a stray tab.
		err = m.ensureLocked()
		if err == nil {
			page, err = m.newTabLocked("about:blank")
		}
	} else {
		page, err = m.ensurePageLocked()
	}
	var ferr error
	if err == nil {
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
	page.refreshInfo()
	m.notifyState()
	return m.State(), nil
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

// Back goes back in the active page's history without holding opMu across the
// page load wait.
func (m *Manager) Back(ctx context.Context) error {
	m.opMu.Lock()
	page, err := m.ensurePageLocked()
	if err == nil {
		page.dismissBlockingDialog(ctx)
		err = page.historyDeltaStart(ctx, -1)
	}
	m.opMu.Unlock()
	if err != nil {
		return err
	}
	page.waitReady(ctx, 15*time.Second)
	page.refreshInfo()
	m.notifyState()
	return nil
}

// Forward goes forward in history without holding opMu across the page load wait.
func (m *Manager) Forward(ctx context.Context) error {
	m.opMu.Lock()
	page, err := m.ensurePageLocked()
	if err == nil {
		page.dismissBlockingDialog(ctx)
		err = page.historyDeltaStart(ctx, 1)
	}
	m.opMu.Unlock()
	if err != nil {
		return err
	}
	page.waitReady(ctx, 15*time.Second)
	page.refreshInfo()
	m.notifyState()
	return nil
}

// Reload reloads the active page without holding opMu across the page load wait.
func (m *Manager) Reload(ctx context.Context) error {
	m.opMu.Lock()
	page, err := m.ensurePageLocked()
	if err == nil {
		page.dismissBlockingDialog(ctx)
		err = page.reloadStart(ctx)
	}
	m.opMu.Unlock()
	if err != nil {
		return err
	}
	page.waitReady(ctx, 15*time.Second)
	page.refreshInfo()
	m.notifyState()
	return nil
}

// Snapshot returns the page as text. mode "text" returns the visible text;
// otherwise an accessibility tree with element refs.
func (m *Manager) Snapshot(ctx context.Context, detail, mode, query string) (string, error) {
	if detail == "" {
		detail = detailStandard
	}
	m.opMu.Lock()
	defer m.opMu.Unlock()
	page, err := m.ensurePageLocked()
	if err != nil {
		return "", err
	}
	if dlg := page.getPendingDialog(); dlg != nil {
		return formatPendingDialog(dlg), nil
	}
	if mode == "text" {
		text, err := page.innerText()
		if err != nil {
			return "", err
		}
		if q := strings.ToLower(strings.TrimSpace(query)); q != "" {
			var kept []string
			for _, line := range strings.Split(text, "\n") {
				if strings.Contains(strings.ToLower(line), q) {
					kept = append(kept, line)
				}
			}
			if len(kept) == 0 {
				return fmt.Sprintf("(no visible text matching %q)", query), nil
			}
			text = strings.Join(kept, "\n")
		}
		out := truncRunes(text, detailCharLimit(detail))
		if notes := page.drainDialogNotes(); notes != "" {
			out = notes + "\n\n" + out
		}
		return out, nil
	}
	text, refs, err := page.snapshot(detail, query)
	if err != nil {
		return "", err
	}
	page.mu.Lock()
	page.refs = refs
	// Only overwrite the diff baseline on unfiltered snapshots; a query-filtered
	// snapshot holds just a few lines and would make the next Act diff dump the
	// entire page.
	if strings.TrimSpace(query) == "" {
		page.lastSnapshot = text
	}
	page.mu.Unlock()
	if notes := page.drainDialogNotes(); notes != "" {
		return notes + "\n\n" + text, nil
	}
	return text, nil
}

// Act executes a sequence of actions against the active page and returns a
// diff of the page structure before and after.
func (m *Manager) Act(ctx context.Context, actions []Action) (string, error) {
	if len(actions) == 0 {
		return "", fmt.Errorf("actions is required")
	}
	m.opMu.Lock()
	page, err := m.ensurePageLocked()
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
			page.mu.Lock()
			page.refs = refs
			page.lastSnapshot = text
			page.mu.Unlock()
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
		if i > 0 && page.hasPendingDialog() && !strings.EqualFold(a.Type, "dialog") {
			break
		}
		if err := page.doAction(ctx, a); err != nil {
			problems = append(problems, fmt.Sprintf("action %d (%s): %v", i+1, a.Type, err))
			break
		}
		adopted := m.adoptPendingTargetsLocked()
		if adopted == nil {
			if cur := m.activePageLocked(); cur != nil && !knownTabs[cur.TargetID] {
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
		page.mu.Lock()
		page.refs = refs
		page.lastSnapshot = after
		page.mu.Unlock()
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

// ListTabs returns the tabs in order.
func (m *Manager) ListTabs(ctx context.Context) ([]Tab, error) {
	return m.State().Tabs, nil
}

// NewTab opens a blank tab and makes it active.
func (m *Manager) NewTab(ctx context.Context) (State, error) {
	m.opMu.Lock()
	err := m.ensureLocked()
	if err == nil {
		_, err = m.newTabLocked("about:blank")
	}
	m.opMu.Unlock()
	if err != nil {
		return State{}, err
	}
	m.notifyState()
	return m.State(), nil
}

func (m *Manager) newTabLocked(url string) (*Page, error) {
	c := m.conn.Load()
	var res struct {
		TargetID string `json:"targetId"`
	}
	if err := c.call("", "Target.createTarget", map[string]any{"url": url}, &res); err != nil {
		return nil, err
	}
	old := m.activePageLocked()
	page, err := m.attachLocked(res.TargetID, url)
	if err != nil {
		return nil, err
	}
	m.pagesMu.Lock()
	m.active = res.TargetID
	m.pagesMu.Unlock()
	m.restartScreencastLocked(old, page)
	return page, nil
}

// SelectTab makes the given target the active tab.
func (m *Manager) SelectTab(ctx context.Context, id string) error {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	if err := m.ensureLocked(); err != nil {
		return err
	}
	m.pagesMu.RLock()
	page := m.pages[id]
	old := m.pages[m.active]
	m.pagesMu.RUnlock()
	if page == nil {
		return fmt.Errorf("no such tab: %s", id)
	}
	m.pagesMu.Lock()
	m.active = id
	m.pagesMu.Unlock()
	c := m.conn.Load()
	_ = c.call("", "Target.activateTarget", map[string]any{"targetId": id}, nil)
	m.restartScreencastLocked(old, page)
	m.notifyState()
	return nil
}

// CloseTab closes the given tab. Closing the last tab leaves the browser
// running with no tabs; the next tool call opens a fresh one.
func (m *Manager) CloseTab(ctx context.Context, id string) error {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	if err := m.ensureLocked(); err != nil {
		return err
	}
	m.pagesMu.RLock()
	page, ok := m.pages[id]
	m.pagesMu.RUnlock()
	if !ok {
		return fmt.Errorf("no such tab: %s", id)
	}
	page.dismissBlockingDialog(ctx)
	c := m.conn.Load()
	if err := c.call("", "Target.closeTarget", map[string]any{"targetId": id}, nil); err != nil {
		return err
	}
	if m.removeTarget(id) {
		m.refitActiveTabLocked()
		m.notifyState()
	}
	return nil
}

// --- panel input (frames go out through SubscribeFrames; input comes back in) ---

// SetViewport tells Chrome the CSS viewport size the panel is drawing at.
func (m *Manager) SetViewport(width, height int, dpr float64) {
	if width <= 0 || height <= 0 {
		return
	}
	if dpr <= 0 || dpr > 4 {
		dpr = 1
	}
	vp := Viewport{Width: min(width, 3840), Height: min(height, 3840), DPR: dpr}
	m.opMu.Lock()
	defer m.opMu.Unlock()
	if m.viewportSet && m.viewport == vp {
		return
	}
	m.viewport = vp
	m.viewportSet = true
	if page := m.activePageLocked(); page != nil {
		page.applyViewport(vp)
	}
}

// MouseMove dispatches a mouse move.
func (m *Manager) MouseMove(x, y float64) {
	m.withPage(func(p *Page) { p.mouseMove(x, y) })
}

// MouseMoveButtons dispatches a mouse move with the currently held buttons bitmask.
func (m *Manager) MouseMoveButtons(x, y float64, buttons int) {
	m.withPage(func(p *Page) { p.mouseMoveButtons(x, y, buttons) })
}

// MouseDown / MouseUp dispatch a press/release at (x, y).
func (m *Manager) MouseDown(x, y float64, button string) {
	m.withPage(func(p *Page) { p.mouseButton("mousePressed", x, y, button) })
}

func (m *Manager) MouseDownAt(x, y float64, button string, clickCount, buttons int) {
	m.withPage(func(p *Page) { p.mouseButtonFull("mousePressed", x, y, button, clickCount, buttons) })
}

func (m *Manager) MouseUp(x, y float64, button string) {
	m.withPage(func(p *Page) { p.mouseButton("mouseReleased", x, y, button) })
}

func (m *Manager) MouseUpAt(x, y float64, button string, clickCount, buttons int) {
	m.withPage(func(p *Page) { p.mouseButtonFull("mouseReleased", x, y, button, clickCount, buttons) })
}

// Wheel dispatches a scroll wheel at (x, y).
func (m *Manager) Wheel(x, y, deltaX, deltaY float64) {
	m.withPage(func(p *Page) { p.wheel(x, y, deltaX, deltaY) })
}

// KeyPress dispatches a named key (Enter, Tab, Escape, Backspace, arrows…).
func (m *Manager) KeyPress(name string) {
	m.withPage(func(p *Page) { p.pressKey(name) })
}

// KeyPressMods dispatches a key with optional modifier names (cmd/ctrl/shift/alt).
func (m *Manager) KeyPressMods(name string, mods []string) {
	m.withPage(func(p *Page) { p.pressKeyMods(name, mods) })
}

// CopySelection returns the active page's current text selection (and deletes it
// when cut is true). Password input values are never returned.
func (m *Manager) CopySelection(cut bool) (string, error) {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	if !m.alive() {
		return "", nil
	}
	page := m.activePageLocked()
	if page == nil {
		return "", nil
	}
	return page.copySelection(cut)
}

// InsertText inserts text into the focused element.
func (m *Manager) InsertText(text string) {
	m.withPage(func(p *Page) { p.insertText(text) })
}

func (m *Manager) withPage(fn func(p *Page)) {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	if !m.alive() {
		return
	}
	page := m.activePageLocked()
	if page == nil {
		return
	}
	fn(page)
}

func sortedKeys(mp map[string]int) []string {
	keys := make([]string, 0, len(mp))
	for k := range mp {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// sleepCtx waits d or until ctx ends.
func sleepCtx(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}
