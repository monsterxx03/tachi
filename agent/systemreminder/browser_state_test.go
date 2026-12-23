package systemreminder

import (
	"context"
	"strings"
	"testing"
)

type stubBrowserStateProvider struct {
	tabs map[string][]BrowserTab
}

func (s *stubBrowserStateProvider) BrowserTabs(scope string) []BrowserTab {
	return s.tabs[scope]
}

func TestBrowserStateReminder_ChangeDetectionAndGuidance(t *testing.T) {
	p := &stubBrowserStateProvider{
		tabs: map[string][]BrowserTab{
			"conv-1": {
				{ID: "t1", Title: "哔哩哔哩", URL: "https://www.bilibili.com/", Active: true},
				{ID: "t2", Title: "GitHub", URL: "https://github.com/"},
			},
		},
	}
	r := &BrowserStateReminder{Provider: p}
	ctx := context.Background()
	rctx := Context{LogicalConversation: "conv-1"}

	// First turn emits the open tabs and tells the model not to re-open them.
	lines := r.Generate(ctx, rctx)
	if len(lines) != 1 {
		t.Fatalf("expected 1 block, got %d", len(lines))
	}
	got := lines[0]
	for _, want := range []string{
		"[active] tab_id=t1",
		"https://www.bilibili.com/",
		"tab_id=t2",
		"BrowserSnapshot",
		"BrowserTabs",
		"BrowserOpen",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("reminder missing %q:\n%s", want, got)
		}
	}

	// Same state on next turn stays silent.
	if again := r.Generate(ctx, rctx); len(again) != 0 {
		t.Fatalf("unchanged tabs should stay silent, got %v", again)
	}

	// Mid-turn tool result stays silent even if tabs changed.
	p.tabs["conv-1"][0].URL = "https://www.bilibili.com/video/BV1xx"
	if mid := r.Generate(ctx, Context{LogicalConversation: "conv-1", IsToolResult: true}); len(mid) != 0 {
		t.Fatalf("tool result turn should stay silent, got %v", mid)
	}

	// Next user turn announces the new URL.
	lines = r.Generate(ctx, rctx)
	if len(lines) != 1 || !strings.Contains(lines[0], "BV1xx") {
		t.Fatalf("expected updated URL on next user turn, got %v", lines)
	}

	// Reset forces re-announcement of the same tabs.
	r.Reset()
	if lines := r.Generate(ctx, rctx); len(lines) != 1 {
		t.Fatalf("after Reset, expected tabs to be re-announced, got %v", lines)
	}

	// Closing all tabs stays silent, and re-opening speaks again.
	p.tabs["conv-1"] = nil
	if lines := r.Generate(ctx, rctx); len(lines) != 0 {
		t.Fatalf("empty tab set should stay silent, got %v", lines)
	}
	p.tabs["conv-1"] = []BrowserTab{{ID: "t3", Title: "Docs", URL: "https://example.com", Active: true}}
	if lines := r.Generate(ctx, rctx); len(lines) != 1 || !strings.Contains(lines[0], "https://example.com") {
		t.Fatalf("re-opening a tab should speak again, got %v", lines)
	}
}

func TestBrowserStateReminder_FiltersBlankAndDisabledAndOneOff(t *testing.T) {
	enabled := false
	p := &stubBrowserStateProvider{
		tabs: map[string][]BrowserTab{
			"sess-1": {
				{ID: "t1", Title: "", URL: "about:blank", Active: true},
			},
		},
	}
	r := &BrowserStateReminder{
		Provider: p,
		Enabled:  func() bool { return enabled },
	}
	ctx := context.Background()

	// Disabled stays silent even with real URL.
	p.tabs["sess-2"] = []BrowserTab{{ID: "t2", URL: "https://example.com", Active: true}}
	if lines := r.Generate(ctx, Context{SessionID: "sess-2"}); len(lines) != 0 {
		t.Fatalf("disabled reminder must stay silent, got %v", lines)
	}

	enabled = true

	// Blank-only tabs stay silent.
	if lines := r.Generate(ctx, Context{SessionID: "sess-1"}); len(lines) != 0 {
		t.Fatalf("about:blank-only tab set should stay silent, got %v", lines)
	}

	// One-off runs stay silent.
	if lines := r.Generate(ctx, Context{SessionID: "sess-2", IsOneOff: true}); len(lines) != 0 {
		t.Fatalf("one-off run should stay silent, got %v", lines)
	}

	// Empty scope stays silent.
	if lines := r.Generate(ctx, Context{}); len(lines) != 0 {
		t.Fatalf("empty scope should stay silent, got %v", lines)
	}

	// SessionID fallback works when LogicalConversation is empty.
	if lines := r.Generate(ctx, Context{SessionID: "sess-2"}); len(lines) != 1 {
		t.Fatalf("expected session fallback to emit tabs, got %v", lines)
	}
}
