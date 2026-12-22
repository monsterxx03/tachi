package browser

import (
	"context"
	"fmt"
	"strings"
	"time"
)

const (
	waitDefaultTimeout = 10 * time.Second
	waitMaxTimeout     = 60 * time.Second
	waitPollInterval   = 200 * time.Millisecond
)

// WaitOptions is what Manager.Wait waits for: text on the page (or its
// disappearance, with Gone) and/or the URL containing a substring. When both
// are set both must hold. At least one must be set.
type WaitOptions struct {
	Text    string
	Gone    bool
	URL     string
	Timeout time.Duration // 0 = 10s, capped at 60s
}

// Wait polls the active page until the condition holds or the timeout runs
// out. The lock is only held for each poll (not across the sleep), so the user
// can still scroll or click in the panel while the agent waits.
func (m *Manager) Wait(ctx context.Context, opts WaitOptions) (string, error) {
	opts.Text = strings.TrimSpace(opts.Text)
	opts.URL = strings.TrimSpace(opts.URL)
	if opts.Text == "" && opts.URL == "" {
		return "", fmt.Errorf("wait requires text or url")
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
			lastErr = err
		}
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if time.Now().After(deadline) {
			msg := fmt.Sprintf("timed out after %s waiting for %s", timeout, describeWait(opts))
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
	return true, nil
}

func (m *Manager) waitSatisfied(scope string, opts WaitOptions) string {
	m.opMu.Lock()
	if page := m.activePageForScopeLocked(scope); page != nil {
		page.refreshInfo()
	}
	st := m.StateForScope(scope)
	m.opMu.Unlock()
	m.notifyState()
	title := st.Title
	if title == "" {
		title = st.URL
	}
	return fmt.Sprintf("wait satisfied: %s\nPage: %s\nURL: %s", describeWait(opts), title, st.URL)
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
	return strings.Join(parts, " and ")
}
