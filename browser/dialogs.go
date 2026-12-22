package browser

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

const maxRecentDialogNotes = 10

// DialogInfo describes an open JavaScript dialog (confirm, prompt, beforeunload)
// that is waiting for a user or agent decision.
type DialogInfo struct {
	Type          string `json:"type"` // confirm | prompt | beforeunload
	Message       string `json:"message"`
	DefaultPrompt string `json:"defaultPrompt,omitempty"`
	URL           string `json:"url,omitempty"`
}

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
		return errBrowserNotRunning
	}
	page := m.activePageForScopeLocked(ScopeFromContext(ctx))
	if page == nil {
		return errors.New("no active browser tab")
	}
	return page.handleDialog(ctx, accept, promptText)
}

func (p *Page) handleDialog(ctx context.Context, accept bool, promptText string) error {
	c := p.conn()
	if c == nil {
		return errBrowserNotRunning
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
