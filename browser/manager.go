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
	ID      string `json:"id"`
	Title   string `json:"title"`
	URL     string `json:"url"`
	Active  bool   `json:"active"`
	Owner   string `json:"owner,omitempty"`
	Claimed bool   `json:"claimed,omitempty"`
}

// State is the snapshot of the browser the desktop panel and frontend render.
type State struct {
	Running      bool            `json:"running"`
	Mode         Mode            `json:"mode"`
	Muted        bool            `json:"muted"`
	UserTakeover bool            `json:"userTakeover,omitempty"`
	Scope        string          `json:"scope,omitempty"`
	URL          string          `json:"url"`
	Title        string          `json:"title"`
	Active       string          `json:"active"`
	PageWidth    int             `json:"pageWidth,omitempty"`
	PageHeight   int             `json:"pageHeight,omitempty"`
	Tabs         []Tab           `json:"tabs"`
	Handoff      *HandoffState   `json:"handoff,omitempty"`
	Dialog       *DialogInfo     `json:"dialog,omitempty"`
	Downloads    []DownloadInfo  `json:"downloads,omitempty"`
	Waiting      []WaitingNotice `json:"waiting,omitempty"`
}

// Page is one attached page target.
type Page struct {
	m         *Manager
	TargetID  string
	SessionID string
	Owner     string
	Claimed   bool // true when imported from the user's daily Chrome (detach instead of closing)

	mu                sync.Mutex
	url               string
	title             string
	deviceWidth       int
	deviceHeight      int
	audioScriptID     string
	mainWorldCtxs     map[int]bool
	mainFrameID       string
	frames            map[string]frameMeta
	frameSessions     map[string]string // targetId/frameId -> child OOPIF sessionId
	frameTargetBySess map[string]string // child OOPIF sessionId -> targetId/frameId
	wheelFallbackUntil time.Time
	refs              map[string]refTarget
	pickedRefs        map[string]refTarget
	pickedOrder       []string
	pickSeq           int
	lastSnapshot      string
	pendingDialog     *DialogInfo
	dialogOpened      chan struct{}
	recentDialogs     []string
}

// Manager owns the single managed Chrome process and its pages. Public methods
// that talk to CDP are serialised by opMu; the read goroutine (events, frames)
// never takes opMu, so it can keep running while a command waits for its reply.
type Manager struct {
	dir        string
	chromePath string // optional override; empty = search

	modeMu    sync.RWMutex
	mode      Mode   // ModeManaged (default) | ModeAttach
	attachURL string // optional explicit CDP ws URL override (tests / power users)

	connectMu     sync.Mutex
	connectCancel context.CancelFunc

	opMu sync.Mutex

	conn     atomic.Pointer[cdpConn]
	attached atomic.Bool // true when conn is attached to an external daily Chrome
	muted    atomic.Bool // true by default so background pages never blast audio unexpectedly
	cmd      *exec.Cmd
	exitCh   <-chan error

	pagesMu             sync.RWMutex
	pages               map[string]*Page  // targetId -> page
	order               []string          // targetIds in tab order
	active              string            // targetId currently displayed/screencast in the panel
	scopeActive         map[string]string // owner scope -> that conversation's active targetId
	viewScope           string            // owner scope currently displayed in the panel ("" = all/unscoped)
	pageBySession       sync.Map          // page sessionId -> *Page
	ownerByFrameSession sync.Map          // child OOPIF sessionId -> owning *Page

	// initialTargets are the page targets that existed when Chrome started; they
	// are never adopted as user tabs (guarded by opMu).
	initialTargets map[string]bool

	// pendingTargets buffers Target.targetCreated page targets that arrive while
	// opMu is held (e.g. clicking a target=_blank link inside Act) so Act can
	// adopt them immediately instead of returning a stale diff on the old tab.
	pendingMu      sync.Mutex
	pendingTargets []pendingTarget

	subMu            sync.Mutex
	frameSubs        map[int]chan []byte
	nextSubID        int
	lastFrame        []byte
	screencast       bool         // whether the active page is currently streaming frames
	lastFrameAt      atomic.Int64 // UnixNano of last active-session screencast frame
	lastStreamKickAt atomic.Int64 // UnixNano of last screencast refresh/kick for debouncing

	stateSubsMu sync.RWMutex
	stateSubs   []func(State)

	actionSubsMu sync.RWMutex
	actionSubs   []func(ActionCue)
	actionSeq    atomic.Int64

	handoffMu sync.Mutex
	handoffs  map[string]*handoffWaiter

	takeoverMu sync.Mutex
	takeovers  map[string]*takeoverState

	dlMu      sync.Mutex
	downloads []*DownloadInfo

	viewport    Viewport
	viewportSet bool
}

type pendingTarget struct {
	id       string
	url      string
	openerID string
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
	m := &Manager{
		dir:         dir,
		mode:        ModeManaged,
		pages:       map[string]*Page{},
		scopeActive: map[string]string{},
		frameSubs:   map[int]chan []byte{},
		handoffs:    map[string]*handoffWaiter{},
	}
	m.muted.Store(true)
	return m
}

// Muted reports whether browser audio is currently muted.
func (m *Manager) Muted() bool {
	return m.muted.Load()
}

// SetMuted mutes or unmutes audio across all managed pages and future
// navigations without restarting Chrome.
func (m *Manager) SetMuted(ctx context.Context, muted bool) {
	m.muted.Store(muted)
	m.opMu.Lock()
	if m.alive() {
		m.pagesMu.RLock()
		pages := make([]*Page, 0, len(m.order))
		for _, id := range m.order {
			if p := m.pages[id]; p != nil {
				pages = append(pages, p)
			}
		}
		m.pagesMu.RUnlock()
		for _, p := range pages {
			p.installAudioControlLocked(ctx, muted)
		}
	}
	m.opMu.Unlock()
	m.notifyState()
}

// Mode returns the configured browser connection mode (managed or attach).
func (m *Manager) Mode() Mode {
	m.modeMu.RLock()
	mode := m.mode
	m.modeMu.RUnlock()
	if mode == "" {
		return ModeManaged
	}
	return mode
}

// SetAttachURL overrides attach-mode endpoint discovery with a specific CDP
// WebSocket URL (used by tests and custom setups).
func (m *Manager) SetAttachURL(wsURL string) {
	m.modeMu.Lock()
	m.attachURL = strings.TrimSpace(wsURL)
	m.modeMu.Unlock()
}

func (m *Manager) getAttachURL() string {
	m.modeMu.RLock()
	defer m.modeMu.RUnlock()
	return m.attachURL
}

func (m *Manager) isAttached() bool {
	return m.attached.Load()
}

// SetMode switches between ModeManaged (isolated headless Chrome) and
// ModeAttach (connect to user's daily Chrome). Any active connection is closed
// cleanly first — in attach mode this only disconnects the WebSocket and NEVER
// terminates the user's Chrome.
func (m *Manager) SetMode(mode Mode) {
	mode = ParseMode(string(mode))
	m.modeMu.RLock()
	same := m.mode == mode
	m.modeMu.RUnlock()
	if same {
		return
	}
	m.cancelInFlightConnect()
	m.opMu.Lock()
	m.closeLocked()
	m.modeMu.Lock()
	m.mode = mode
	m.modeMu.Unlock()
	m.opMu.Unlock()
	m.notifyState()
}

func (m *Manager) cancelInFlightConnect() {
	m.connectMu.Lock()
	cancel := m.connectCancel
	m.connectCancel = nil
	m.connectMu.Unlock()
	if cancel != nil {
		cancel()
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

// ensureLocked starts Chrome (managed mode) or connects to the user's running
// daily Chrome (attach mode) if not already connected. opMu held.
func (m *Manager) ensureLocked() error {
	return m.ensureContextLocked(context.Background())
}

func (m *Manager) ensureContextLocked(ctx context.Context) error {
	if m.alive() {
		return nil
	}
	mode := m.Mode()
	if mode == ModeAttach {
		return m.ensureAttachLocked(ctx)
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
	m.attached.Store(false)
	m.installConnLocked(conn, false)
	return nil
}

func (m *Manager) ensureAttachLocked(ctx context.Context) error {
	wsURL, err := discoverAttachWSURL(m.getAttachURL())
	if err != nil {
		return err
	}
	dialCtx, cancel := context.WithCancel(ctx)
	m.connectMu.Lock()
	if m.connectCancel != nil {
		m.connectCancel()
	}
	m.connectCancel = cancel
	m.connectMu.Unlock()

	// Release opMu while waiting on Chrome's "Allow remote debugging?" dialog
	// so SetMode or panel close can cancel immediately without deadlocking.
	m.opMu.Unlock()
	conn, err := dialCDPContext(dialCtx, wsURL, attachHandshakeTimeout, m.handleEvent)
	m.opMu.Lock()

	m.connectMu.Lock()
	m.connectCancel = nil
	m.connectMu.Unlock()
	cancel()

	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("%w（%v）", ErrAttachNotReady, err)
	}
	if m.Mode() != ModeAttach {
		conn.close()
		return fmt.Errorf("browser mode changed while connecting")
	}
	if m.alive() {
		conn.close()
		return nil
	}
	m.cmd = nil
	m.exitCh = nil
	m.attached.Store(true)
	m.installConnLocked(conn, true)
	return nil
}

func (m *Manager) installConnLocked(conn *cdpConn, attached bool) {
	m.conn.Store(conn)
	m.resetPagesLocked()
	// Watch for unexpected Chrome exits / disconnects so connected panels learn
	// Running=false instead of sitting on a frozen frame forever.
	go func(c *cdpConn) {
		<-c.done
		if !m.conn.CompareAndSwap(c, nil) {
			return
		}
		m.opMu.Lock()
		if m.conn.Load() == nil {
			m.attached.Store(false)
			m.resetPagesLocked()
			m.subMu.Lock()
			m.lastFrame = nil
			m.subMu.Unlock()
		}
		m.opMu.Unlock()
		m.notifyState()
	}(conn)
	// Discover new page targets (target=_blank, window.open) so they become tabs.
	// Existing targets (managed Chrome's initial about:blank, or ALL pre-existing
	// tabs in the user's daily Chrome) are remembered and never adopted automatically.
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
	m.configureDownloadsLocked(conn, attached)
}

func (m *Manager) resetPagesLocked() {
	m.pagesMu.Lock()
	m.pages = map[string]*Page{}
	m.order = nil
	m.active = ""
	m.scopeActive = map[string]string{}
	m.pagesMu.Unlock()
	m.pageBySession.Range(func(k, _ any) bool { m.pageBySession.Delete(k); return true })
	m.ownerByFrameSession.Range(func(k, _ any) bool { m.ownerByFrameSession.Delete(k); return true })
	m.subMu.Lock()
	m.screencast = false
	m.subMu.Unlock()
}

// Close terminates the managed Chrome process cleanly — or, in attach mode,
// simply disconnects the CDP WebSocket without touching the user's daily Chrome.
func (m *Manager) Close() {
	m.cancelInFlightConnect()
	m.opMu.Lock()
	m.closeLocked()
	m.opMu.Unlock()
}

func (m *Manager) closeLocked() {
	c := m.conn.Swap(nil)
	wasAttached := m.attached.Swap(false)
	cmd := m.cmd
	exitCh := m.exitCh
	m.cmd = nil
	m.exitCh = nil

	if c != nil {
		if wasAttached {
			ctx, cancel := context.WithTimeout(context.Background(), 1*time.Second)
			m.pagesMu.RLock()
			pages := make([]*Page, 0, len(m.pages))
			for _, p := range m.pages {
				if p != nil {
					pages = append(pages, p)
				}
			}
			m.pagesMu.RUnlock()
			for _, p := range pages {
				_ = c.callContext(ctx, p.SessionID, "Emulation.clearDeviceMetricsOverride", nil, nil)
			}
			cancel()
		} else {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = c.callContext(ctx, "", "Browser.close", nil, nil)
			cancel()
		}
		c.close()
	}
	if !wasAttached && cmd != nil {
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
	m.subMu.Lock()
	m.lastFrame = nil
	m.subMu.Unlock()
	m.resolveAllHandoffs(false)
	m.releaseAllTakeovers()
}

// --- event handling (read goroutine; never takes opMu) ---

const (
	screencastControlTimeout     = 3 * time.Second
	minScreencastRefreshInterval = 1500 * time.Millisecond
	postLoadFrameCheckDelay      = 400 * time.Millisecond
)

func (m *Manager) handleEvent(sessionID, method string, params json.RawMessage) {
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

// Back goes back in the scope's active page history without holding opMu across
// the page load wait.
func (m *Manager) Back(ctx context.Context) error {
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
		err = page.historyDeltaStart(ctx, -1)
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

// Forward goes forward in history without holding opMu across the page load wait.
func (m *Manager) Forward(ctx context.Context) error {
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
		err = page.historyDeltaStart(ctx, 1)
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

// Reload reloads the scope's active page without holding opMu across the page
// load wait.
func (m *Manager) Reload(ctx context.Context) error {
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
		err = page.reloadStart(ctx)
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

// Snapshot returns the page as text. mode "text" returns the visible text;
// otherwise an accessibility tree with element refs.
func (m *Manager) Snapshot(ctx context.Context, detail, mode, query string) (string, error) {
	if detail == "" {
		detail = detailStandard
	}
	if _, err := m.waitIfTakenOver(ctx); err != nil {
		return "", err
	}
	scope := ScopeFromContext(ctx)
	m.opMu.Lock()
	defer m.opMu.Unlock()
	page, err := m.ensurePageForScopeLocked(scope)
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

// takeoverResumeReport captures the refreshed page state after the user took
// over the browser and handed control back, so the AI re-evaluates the updated
// page instead of blindly clicking stale refs.
func (m *Manager) takeoverResumeReport(scope string, completed, total int) string {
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
		// In attach mode, open the conversation's first Tachi-created tab in a
		// dedicated Chrome window so we never steal tab focus in the user's own
		// browsing window.
		hasOwnedTab := false
		m.pagesMu.RLock()
		for _, p := range m.pages {
			if p != nil && !p.Claimed && (scope == "" || p.Owner == scope) {
				hasOwnedTab = true
				break
			}
		}
		m.pagesMu.RUnlock()
		if !hasOwnedTab {
			params["newWindow"] = true
			if m.viewportSet {
				params["width"] = m.viewport.Width
				params["height"] = m.viewport.Height + 88
			}
		}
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
	m.MouseMoveButtonsContext(context.Background(), x, y, buttons)
}

// MouseMoveButtonsContext dispatches a mouse move that cancels if ctx ends.
func (m *Manager) MouseMoveButtonsContext(ctx context.Context, x, y float64, buttons int) {
	m.withPage(func(p *Page) { p.mouseMoveButtonsCtx(ctx, x, y, buttons) })
}

// MouseDown / MouseUp dispatch a press/release at (x, y).
func (m *Manager) MouseDown(x, y float64, button string) {
	m.withPage(func(p *Page) { p.mouseButton("mousePressed", x, y, button) })
}

func (m *Manager) MouseDownAt(x, y float64, button string, clickCount, buttons int) {
	m.MouseDownAtContext(context.Background(), x, y, button, clickCount, buttons)
}

func (m *Manager) MouseDownAtContext(ctx context.Context, x, y float64, button string, clickCount, buttons int) {
	m.withPage(func(p *Page) { p.mouseButtonFullCtx(ctx, "mousePressed", x, y, button, clickCount, buttons) })
}

func (m *Manager) MouseUp(x, y float64, button string) {
	m.withPage(func(p *Page) { p.mouseButton("mouseReleased", x, y, button) })
}

func (m *Manager) MouseUpAt(x, y float64, button string, clickCount, buttons int) {
	m.MouseUpAtContext(context.Background(), x, y, button, clickCount, buttons)
}

func (m *Manager) MouseUpAtContext(ctx context.Context, x, y float64, button string, clickCount, buttons int) {
	m.withPage(func(p *Page) { p.mouseButtonFullCtx(ctx, "mouseReleased", x, y, button, clickCount, buttons) })
}

// Wheel dispatches a scroll wheel at (x, y).
func (m *Manager) Wheel(x, y, deltaX, deltaY float64) {
	m.WheelContext(context.Background(), x, y, deltaX, deltaY)
}

// WheelContext dispatches a scroll wheel at (x, y) that cancels if ctx ends
// and falls back to DOM scrolling if Chrome's mouseWheel compositor stalls.
func (m *Manager) WheelContext(ctx context.Context, x, y, deltaX, deltaY float64) {
	m.withPage(func(p *Page) { p.wheelCtx(ctx, x, y, deltaX, deltaY) })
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
