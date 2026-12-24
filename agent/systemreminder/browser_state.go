package systemreminder

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/monsterxx03/tachi/pkg/strutil"
)

const (
	browserTitleMaxRunes = 120
	browserURLMaxRunes   = 300
)

// BrowserTab is one open tab in the built-in managed browser for a conversation.
type BrowserTab struct {
	ID     string
	Title  string
	URL    string
	Active bool
}

// BrowserStateProvider reports open tabs for one conversation scope without
// triggering browser launches or network/CDP I/O.
type BrowserStateProvider interface {
	BrowserTabs(scope string) []BrowserTab
}

// BrowserStateReminder tells the model which tabs are currently open in the
// built-in browser for this conversation, so when the user refers to a page
// they already have open, the model inspects or selects it instead of
// re-opening the URL (which can reload/lose dynamic feeds or state).
//
// Change-detected per scope: an unchanged tab set stays silent across turns.
// Only fires on user turns (not mid-turn tool results, where browser tool
// outputs already report the updated state) and stays silent on one-off runs.
type BrowserStateReminder struct {
	Provider BrowserStateProvider
	// Enabled reports whether browser tools are currently enabled for this agent.
	// Checked dynamically on every generation because config.browser.enabled can
	// be toggled at runtime. Nil means always enabled.
	Enabled func() bool
	// EnabledCtx, when set, is checked with the turn's context so runs whose toolView
	// hides BrowserOpen (e.g. Computer Mode) do not get nudged to use built-in browser tabs.
	EnabledCtx func(context.Context) bool

	mu   sync.Mutex
	last map[string]string
}

// Reset clears remembered tab snapshots so a fresh or compacted session
// re-injects any currently open tabs on its next turn.
func (r *BrowserStateReminder) Reset() {
	r.mu.Lock()
	r.last = nil
	r.mu.Unlock()
}

func (r *BrowserStateReminder) Generate(ctx context.Context, rctx Context) []string {
	if r.Provider == nil || rctx.IsOneOff || rctx.IsToolResult {
		return nil
	}
	if (r.Enabled != nil && !r.Enabled()) || (r.EnabledCtx != nil && !r.EnabledCtx(ctx)) {
		r.mu.Lock()
		r.last = nil
		r.mu.Unlock()
		return nil
	}
	scope := rctx.LogicalConversation
	if scope == "" {
		scope = rctx.SessionID
	}
	if scope == "" {
		return nil
	}

	tabs := r.Provider.BrowserTabs(scope)
	text := renderBrowserTabs(tabs)

	r.mu.Lock()
	defer r.mu.Unlock()
	if r.last == nil {
		r.last = make(map[string]string, 1)
	}
	if text == "" {
		delete(r.last, scope)
		return nil
	}
	if r.last[scope] == text {
		return nil
	}
	r.last[scope] = text
	return []string{text}
}

func renderBrowserTabs(tabs []BrowserTab) string {
	var visible []BrowserTab
	for _, tab := range tabs {
		u := strings.TrimSpace(tab.URL)
		if u == "" || u == "about:blank" {
			continue
		}
		visible = append(visible, tab)
	}
	if len(visible) == 0 {
		return ""
	}

	var b strings.Builder
	b.WriteString("Built-in browser tabs currently open in this conversation:")
	for _, tab := range visible {
		b.WriteString("\n- ")
		if tab.Active {
			b.WriteString("[active] ")
		}
		if tab.ID != "" {
			fmt.Fprintf(&b, "tab_id=%s ", tab.ID)
		}
		title := strings.TrimSpace(tab.Title)
		if title != "" {
			fmt.Fprintf(&b, "%q ", strutil.TruncateFitted(title, browserTitleMaxRunes))
		}
		fmt.Fprintf(&b, "(%s)", strutil.TruncateFitted(strings.TrimSpace(tab.URL), browserURLMaxRunes))
	}
	b.WriteString("\nWhen the user asks about a page already open above, inspect it directly with BrowserSnapshot (or switch to it with BrowserTabs(action=\"select\", tab_id=...)) instead of re-opening the URL with BrowserOpen.")
	return b.String()
}
