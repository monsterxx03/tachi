package browser

import (
	"context"
	"fmt"
	"strings"
	"time"
)

const (
	handoffDefaultTimeout = 5 * time.Minute
	handoffMaxTimeout     = 15 * time.Minute
)

// HandoffState is included in browser.State when the agent has paused and asked
// the user to complete an action in the browser panel (login, QR code, CAPTCHA).
type HandoffState struct {
	Active bool   `json:"active"`
	Prompt string `json:"prompt"`
}

type takeoverState struct {
	ch      chan struct{}
	waiting bool // true once an AI tool call is blocked waiting for user handback
}

type handoffResolution struct {
	done bool
}

type handoffWaiter struct {
	prompt string
	ch     chan handoffResolution
}

// refreshedOutline captures fresh page metadata and a compact snapshot (or
// pending dialog notice) for scope, updating refs/lastSnapshot and notifying
// listeners. Shared by Handoff completion and takeoverResumeReport.
func (m *Manager) refreshedOutline(scope string) (title, url, outline string) {
	m.opMu.Lock()
	page := m.activePageForScopeLocked(scope)
	if page != nil {
		if dlg := page.getPendingDialog(); dlg != nil {
			outline = formatPendingDialog(dlg)
		} else {
			page.refreshInfo()
			if text, refs, err := page.snapshot(detailCompact, ""); err == nil {
				page.storeSnapshot(text, refs, true)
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
	return title, url, outline
}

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
	title, url, outline := m.refreshedOutline(scope)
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
