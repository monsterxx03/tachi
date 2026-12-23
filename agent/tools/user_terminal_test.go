package tools

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

type stubUserTerminalProvider struct {
	list  map[string][]UserTerminalInfo
	snaps map[string]*UserTerminalSnapshot
}

func (s *stubUserTerminalProvider) ListUserTerminals(sessionID string) []UserTerminalInfo {
	return s.list[sessionID]
}

func (s *stubUserTerminalProvider) ReadUserTerminal(sessionID, name string) (*UserTerminalSnapshot, error) {
	if snap, ok := s.snaps[sessionID+":"+name]; ok {
		return snap, nil
	}
	return nil, fmt.Errorf("terminal %q not found", name)
}

func TestReadTerminalTool_ReadsTailAndPages(t *testing.T) {
	var lines []string
	for i := 1; i <= 10; i++ {
		lines = append(lines, fmt.Sprintf("line-%d", i))
	}
	// Trailing blank rows from terminal padding should be trimmed.
	plain := strings.Join(lines, "\n") + "\n   \n\n"

	p := &stubUserTerminalProvider{
		list: map[string][]UserTerminalInfo{
			"sess-1": {{Name: "shell-1", Dir: "/repo", Command: "zsh", Foreground: "go", Running: true}},
		},
		snaps: map[string]*UserTerminalSnapshot{
			"sess-1:shell-1": {
				UserTerminalInfo: UserTerminalInfo{Name: "shell-1", Dir: "/repo", Command: "zsh", Foreground: "go", Running: true},
				Plain:            plain,
			},
		},
	}
	tool := NewReadTerminalTool(p)
	ctx := WithSessionID(context.Background(), "sess-1")

	// Omitting name auto-selects the single open shell.
	out, err := tool.ExecuteContext(ctx, `{"tail_lines":3}`)
	if err != nil {
		t.Fatalf("ExecuteContext: %v", err)
	}
	for _, want := range []string{"Terminal: shell-1", "dir: /repo", "running: go", "lines 8-10 of 10", "line-8\nline-9\nline-10"} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "line-7") {
		t.Errorf("output should not include line-7:\n%s", out)
	}

	// Paging upward with offset_from_end.
	out, err = tool.ExecuteContext(ctx, `{"name":"shell-1","tail_lines":3,"offset_from_end":3}`)
	if err != nil {
		t.Fatalf("ExecuteContext paged: %v", err)
	}
	if !strings.Contains(out, "lines 5-7 of 10") || !strings.Contains(out, "line-5\nline-6\nline-7") {
		t.Errorf("unexpected paged output:\n%s", out)
	}
}

func TestReadTerminalTool_EnforcesPrivacyAndEchoOff(t *testing.T) {
	p := &stubUserTerminalProvider{
		snaps: map[string]*UserTerminalSnapshot{
			"sess-1:shell-priv": {
				UserTerminalInfo: UserTerminalInfo{Name: "shell-priv", Running: true, Privacy: true},
				Plain:            "TOP_SECRET_TOKEN",
			},
			"sess-1:shell-pw": {
				UserTerminalInfo: UserTerminalInfo{Name: "shell-pw", Running: true, EchoOff: true},
				Plain:            "Password: SECRET",
			},
		},
	}
	tool := NewReadTerminalTool(p)
	ctx := WithSessionID(context.Background(), "sess-1")

	out, err := tool.ExecuteContext(ctx, `{"name":"shell-priv"}`)
	if err != nil {
		t.Fatalf("privacy read returned error: %v", err)
	}
	if strings.Contains(out, "TOP_SECRET_TOKEN") || !strings.Contains(out, "privacy mode") {
		t.Fatalf("privacy guard failed: %s", out)
	}

	out, err = tool.ExecuteContext(ctx, `{"name":"shell-pw"}`)
	if err != nil {
		t.Fatalf("echo-off read returned error: %v", err)
	}
	if strings.Contains(out, "SECRET") || !strings.Contains(out, "hidden/password") {
		t.Fatalf("echo-off guard failed: %s", out)
	}
}

func TestReadTerminalTool_MultipleOrNoneWithoutName(t *testing.T) {
	p := &stubUserTerminalProvider{
		list: map[string][]UserTerminalInfo{
			"sess-multi": {
				{Name: "shell-1", Dir: "/a", Running: true},
				{Name: "shell-2", Dir: "/b", Running: true, Privacy: true},
			},
		},
	}
	tool := NewReadTerminalTool(p)

	out, err := tool.ExecuteContext(WithSessionID(context.Background(), "sess-empty"), `{}`)
	if err != nil {
		t.Fatalf("empty list returned error: %v", err)
	}
	if !strings.Contains(out, "No user-opened auxiliary terminals") {
		t.Fatalf("unexpected empty message: %s", out)
	}

	out, err = tool.ExecuteContext(WithSessionID(context.Background(), "sess-multi"), `{}`)
	if err != nil {
		t.Fatalf("multi list returned error: %v", err)
	}
	if !strings.Contains(out, `"shell-1"`) || !strings.Contains(out, `"shell-2"`) || !strings.Contains(out, "privacy mode") {
		t.Fatalf("unexpected multi-shell list:\n%s", out)
	}
}
