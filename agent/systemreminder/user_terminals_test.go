package systemreminder

import (
	"context"
	"strings"
	"testing"
)

type stubUserTerminalProvider struct {
	terms map[string][]UserTerminal
}

func (s *stubUserTerminalProvider) UserTerminals(sessionID string) []UserTerminal {
	return s.terms[sessionID]
}

func TestUserTerminalsReminder_ChangeDetectionAndPrivacy(t *testing.T) {
	p := &stubUserTerminalProvider{
		terms: map[string][]UserTerminal{
			"sess-1": {
				{Name: "shell-1", Dir: "/repo", Command: "zsh", Foreground: "vite", Running: true},
				{Name: "shell-2", Dir: "/repo", Command: "zsh", Running: true, Privacy: true},
			},
		},
	}
	r := &UserTerminalsReminder{Provider: p}
	ctx := context.Background()
	rctx := Context{SessionID: "sess-1"}

	lines := r.Generate(ctx, rctx)
	if len(lines) != 1 {
		t.Fatalf("expected 1 block, got %d", len(lines))
	}
	got := lines[0]
	for _, want := range []string{
		`"shell-1"`,
		"dir: /repo",
		"running: vite",
		`"shell-2"`,
		"privacy mode",
		"ReadTerminal",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("reminder missing %q:\n%s", want, got)
		}
	}

	// Unchanged state stays silent.
	if again := r.Generate(ctx, rctx); len(again) != 0 {
		t.Fatalf("unchanged terminals should stay silent, got %v", again)
	}

	// Tool result boundary and one-off runs stay silent even on change.
	p.terms["sess-1"][0].Foreground = "go"
	if mid := r.Generate(ctx, Context{SessionID: "sess-1", IsToolResult: true}); len(mid) != 0 {
		t.Fatalf("tool result turn should stay silent, got %v", mid)
	}
	if oneoff := r.Generate(ctx, Context{SessionID: "sess-1", IsOneOff: true}); len(oneoff) != 0 {
		t.Fatalf("one-off run should stay silent, got %v", oneoff)
	}

	// Next user turn reports the changed foreground process.
	lines = r.Generate(ctx, rctx)
	if len(lines) != 1 || !strings.Contains(lines[0], "running: go") {
		t.Fatalf("expected updated foreground process, got %v", lines)
	}

	// Reset re-injects on next turn.
	r.Reset()
	if lines := r.Generate(ctx, rctx); len(lines) != 1 {
		t.Fatalf("expected re-injection after Reset, got %v", lines)
	}

	// Closing all terminals clears state and stays silent; opening again speaks.
	p.terms["sess-1"] = nil
	if lines := r.Generate(ctx, rctx); len(lines) != 0 {
		t.Fatalf("empty terminal list should stay silent, got %v", lines)
	}
	p.terms["sess-1"] = []UserTerminal{{Name: "shell-3", Dir: "/repo", Command: "zsh", Running: true, EchoOff: true}}
	lines = r.Generate(ctx, rctx)
	if len(lines) != 1 || !strings.Contains(lines[0], "hidden/password input") {
		t.Fatalf("expected echo-off terminal announcement, got %v", lines)
	}
}

func TestUserTerminalsReminder_EmptySessionStaysSilent(t *testing.T) {
	p := &stubUserTerminalProvider{
		terms: map[string][]UserTerminal{
			"sess-1": {{Name: "shell-1", Running: true}},
		},
	}
	r := &UserTerminalsReminder{Provider: p}
	if lines := r.Generate(context.Background(), Context{}); len(lines) != 0 {
		t.Fatalf("empty session ID should stay silent, got %v", lines)
	}
}
