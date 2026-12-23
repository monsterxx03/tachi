package browser

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// ErrNoChrome is returned when no Chrome/Chromium binary can be found.
var ErrNoChrome = errors.New("no chrome binary")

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

	mu                 sync.Mutex
	url                string
	title              string
	deviceWidth        int
	deviceHeight       int
	audioScriptID      string
	mainWorldCtxs      map[int]bool
	mainFrameID        string
	frames             map[string]frameMeta
	frameSessions      map[string]string // targetId/frameId -> child OOPIF sessionId
	frameTargetBySess  map[string]string // child OOPIF sessionId -> targetId/frameId
	wheelFallbackUntil time.Time
	refs               map[string]refTarget
	pickedRefs         map[string]refTarget
	pickedOrder        []string
	pickSeq            int
	lastSnapshot       string
	pendingDialog      *DialogInfo
	dialogOpened       chan struct{}
	recentDialogs      []string

	// Per-page diagnostics (console / network), guarded by diagMu — never opMu,
	// because the CDP read goroutine writes them.
	diagMu      sync.Mutex
	consoleLog  []ConsoleEntry
	netRequests map[string]*netRequestRecord
	netOrder    []string
	lastNetAt   time.Time
	netEnabled  bool // Network.enable succeeded on this page's main session
	logEnabled  bool // Log.enable succeeded on this page's main session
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
			case <-exitCh: //nolint:errcheck // only that it exited matters, not its exit error
				exited = true
			case <-time.After(2 * time.Second):
			}
		}
		if !exited {
			_ = cmd.Process.Kill()
			if exitCh != nil {
				select {
				case <-exitCh: //nolint:errcheck // the exit error is irrelevant: we killed it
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

// sleepCtx waits d or until ctx ends.
func sleepCtx(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}
