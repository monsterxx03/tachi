package browser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

type permanentWaitError struct {
	err error
}

func (e *permanentWaitError) Error() string { return e.err.Error() }
func (e *permanentWaitError) Unwrap() error { return e.err }

const (
	waitDefaultTimeout = 10 * time.Second
	waitMaxTimeout     = 60 * time.Second
	waitPollInterval   = 200 * time.Millisecond
)

// WaitOptions is what Manager.Wait waits for: text on the page (or its
// disappearance, with Gone), the URL containing a substring, a CSS selector
// matching a visible element (or its absence, with Gone), and/or the network
// going quiet (no requests in flight for a short settle window and
// document.readyState complete). When several are set all must hold. At least
// one must be set. Gone applies to Text and Selector.
type WaitOptions struct {
	Text     string
	Gone     bool
	URL      string
	Selector string
	Quiet    bool
	Timeout  time.Duration // 0 = 10s, capped at 60s
}

// Wait polls the active page until the condition holds or the timeout runs
// out. The lock is only held for each poll (not across the sleep), so the user
// can still scroll or click in the panel while the agent waits.
func (m *Manager) Wait(ctx context.Context, opts WaitOptions) (string, error) {
	opts.Text = strings.TrimSpace(opts.Text)
	opts.URL = strings.TrimSpace(opts.URL)
	opts.Selector = strings.TrimSpace(opts.Selector)
	if opts.Text == "" && opts.URL == "" && opts.Selector == "" && !opts.Quiet {
		return "", fmt.Errorf("wait requires text, url, selector or quiet")
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = waitDefaultTimeout
	}
	if timeout > waitMaxTimeout {
		timeout = waitMaxTimeout
	}
	deadline := time.Now().Add(timeout)

	scope := ScopeFromContext(ctx)
	var lastErr error
	for {
		tPause := time.Now()
		if waited, err := m.waitIfTakenOver(ctx); err != nil {
			return "", err
		} else if waited {
			// Do not count time the user spent in manual takeover against the wait timeout.
			deadline = deadline.Add(time.Since(tPause))
		}
		ok, err := m.waitCheck(ctx, scope, opts)
		if err == nil && ok {
			return m.waitSatisfied(scope, opts), nil
		}
		if err != nil {
			var perm *permanentWaitError
			if errors.As(err, &perm) {
				return "", perm.err
			}
			lastErr = err
		}
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if time.Now().After(deadline) {
			msg := fmt.Sprintf("timed out after %s waiting for %s", timeout, describeWait(opts))
			if opts.Quiet {
				if busy := m.quietBusyNote(scope); busy != "" {
					msg += "; still busy: " + busy
				}
			}
			if lastErr != nil {
				msg += " (" + lastErr.Error() + ")"
			}
			if st := m.StateForScope(scope); st.URL != "" {
				msg += fmt.Sprintf("; current page: %s %s", st.Title, st.URL)
			}
			return "", fmt.Errorf("%s", msg)
		}
		sleepCtx(ctx, waitPollInterval)
	}
}

func (m *Manager) waitCheck(ctx context.Context, scope string, opts WaitOptions) (bool, error) {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	page, err := m.ensurePageForScopeLocked(scope)
	if err != nil {
		return false, err
	}
	if opts.Text != "" {
		text, err := page.allVisibleText(ctx)
		if err != nil {
			return false, err
		}
		found := strings.Contains(strings.ToLower(text), strings.ToLower(opts.Text))
		if opts.Gone == found {
			// Gone=false wants found=true; Gone=true wants found=false.
			return false, nil
		}
	}
	if opts.URL != "" {
		href, err := page.evaluateCtx(ctx, "location.href")
		if err != nil {
			return false, err
		}
		if !strings.Contains(href, opts.URL) {
			return false, nil
		}
	}
	if opts.Selector != "" {
		visible, err := page.selectorVisible(ctx, opts.Selector)
		if err != nil {
			return false, err
		}
		if opts.Gone == visible {
			// Gone=false wants visible=true; Gone=true wants visible=false.
			return false, nil
		}
	}
	if opts.Quiet {
		if !page.netCaptureEnabled() {
			return false, &permanentWaitError{err: fmt.Errorf("quiet wait requires network capture, which is not enabled for this tab")}
		}
		if !page.networkQuiet() {
			return false, nil
		}
		state, err := page.evaluateCtx(ctx, "document.readyState")
		if err != nil {
			return false, err
		}
		if state != "complete" {
			return false, nil
		}
	}
	return true, nil
}

// selectorVisible reports whether selector matches any visible element (non-empty
// box, neither display:none nor visibility:hidden/collapse) in the top-level
// document or any visible same-origin / cross-origin iframe. An invalid CSS
// selector returns a permanentWaitError so Wait fails fast instead of polling
// until timeout.
func (p *Page) selectorVisible(ctx context.Context, selector string) (bool, error) {
	sel, err := json.Marshal(selector)
	if err != nil {
		return false, err
	}
	expr := fmt.Sprintf(`(() => {
		const sel = %s;
		const isVis = (el, win) => {
			if (!el) return false;
			const r = el.getBoundingClientRect();
			if (r.width <= 0 || r.height <= 0) return false;
			const cs = (win || window).getComputedStyle(el);
			return cs.visibility !== 'hidden' && cs.visibility !== 'collapse' && cs.display !== 'none';
		};
		const walk = (doc, depth) => {
			if (!doc || depth > 4) return false;
			const win = doc.defaultView || window;
			const nodes = doc.querySelectorAll(sel);
			for (let i = 0; i < nodes.length; i++) {
				if (isVis(nodes[i], win)) return true;
			}
			for (const f of doc.querySelectorAll('iframe')) {
				try {
					const r = f.getBoundingClientRect();
					if (r.width < 2 || r.height < 2) continue;
					if (f.contentDocument && walk(f.contentDocument, depth + 1)) return true;
				} catch (e) {}
			}
			return false;
		};
		try {
			return walk(document, 0) ? 'true' : 'false';
		} catch (e) {
			return 'ERR:' + (e && e.message ? e.message : String(e));
		}
	})()`, sel)
	raw, err := p.evaluateCtx(ctx, expr)
	if err != nil {
		return false, err
	}
	raw = strings.TrimSpace(raw)
	if strings.HasPrefix(raw, "ERR:") {
		return false, &permanentWaitError{err: fmt.Errorf("invalid selector %q: %s", selector, strings.TrimSpace(strings.TrimPrefix(raw, "ERR:")))}
	}
	if raw == "true" {
		return true, nil
	}
	_, _, children := p.collectFrames()
	if len(children) == 0 {
		return false, nil
	}
	found := false
	p.forEachChildSession(children, func(cf frameMeta) bool {
		sub, serr := p.evaluateInSessionCtx(ctx, cf.SessionID, expr)
		if serr == nil && strings.TrimSpace(sub) == "true" {
			found = true
			return false
		}
		return true
	})
	return found, nil
}

func (m *Manager) waitSatisfied(scope string, opts WaitOptions) string {
	m.opMu.Lock()
	idle := time.Duration(0)
	if page := m.activePageForScopeLocked(scope); page != nil {
		page.refreshInfo()
		if opts.Quiet {
			idle = page.networkIdleFor()
		}
	}
	st := m.StateForScope(scope)
	m.opMu.Unlock()
	m.notifyState()
	title := st.Title
	if title == "" {
		title = st.URL
	}
	desc := describeWait(opts)
	if opts.Quiet && idle > 0 {
		desc += fmt.Sprintf(" (wire quiet for %s)", idle.Round(10*time.Millisecond))
	}
	return fmt.Sprintf("wait satisfied: %s\nPage: %s\nURL: %s", desc, title, st.URL)
}

// quietBusyNote names the requests still keeping a quiet wait busy, for the
// timeout message. Called without opMu held.
func (m *Manager) quietBusyNote(scope string) string {
	m.opMu.Lock()
	page := m.activePageForScopeLocked(scope)
	m.opMu.Unlock()
	if page == nil {
		return ""
	}
	return page.networkBusySummary(busySummaryLimit)
}

func describeWait(opts WaitOptions) string {
	var parts []string
	if opts.Text != "" {
		if opts.Gone {
			parts = append(parts, fmt.Sprintf("text %q to disappear", opts.Text))
		} else {
			parts = append(parts, fmt.Sprintf("text %q to appear", opts.Text))
		}
	}
	if opts.URL != "" {
		parts = append(parts, fmt.Sprintf("url to contain %q", opts.URL))
	}
	if opts.Selector != "" {
		if opts.Gone {
			parts = append(parts, fmt.Sprintf("selector %q to disappear", opts.Selector))
		} else {
			parts = append(parts, fmt.Sprintf("selector %q to be visible", opts.Selector))
		}
	}
	if opts.Quiet {
		parts = append(parts, "the network to go quiet")
	}
	return strings.Join(parts, " and ")
}
