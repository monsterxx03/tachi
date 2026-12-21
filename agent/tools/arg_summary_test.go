package tools

import "testing"

func TestToolArgsSummaryBash(t *testing.T) {
	tests := []struct {
		name     string
		args     string
		expected string
	}{
		{
			name:     "foreground command",
			args:     `{"command":"git status"}`,
			expected: "git status",
		},
		{
			name:     "background without explicit false",
			args:     `{"command":"go test ./...","background":false}`,
			expected: "go test ./...",
		},
		{
			name:     "background with name",
			args:     `{"command":"go test ./...","background":true,"bg_name":"test"}`,
			expected: "[bg:test] go test ./...",
		},
		{
			name:     "background without name",
			args:     `{"command":"sleep 100","background":true}`,
			expected: "[bg] sleep 100",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ToolArgsSummary(ToolNameBash, tt.args); got != tt.expected {
				t.Errorf("ToolArgsSummary(Bash, %s) = %q, want %q", tt.args, got, tt.expected)
			}
		})
	}
}

func TestToolArgsTitleBash(t *testing.T) {
	tests := []struct {
		name     string
		args     string
		expected string
	}{
		{
			name:     "foreground command",
			args:     `{"command":"git status"}`,
			expected: "git status",
		},
		{
			name:     "background with name",
			args:     `{"command":"make build","background":true,"bg_name":"build"}`,
			expected: "[bg:build] make build",
		},
		{
			name:     "background without name",
			args:     `{"command":"sleep 100","background":true}`,
			expected: "[bg] sleep 100",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ToolArgsTitle(ToolNameBash, tt.args); got != tt.expected {
				t.Errorf("ToolArgsTitle(Bash, %s) = %q, want %q", tt.args, got, tt.expected)
			}
		})
	}
}

func TestToolArgsSummaryBrowser(t *testing.T) {
	tests := []struct {
		tool string
		args string
		want string
	}{
		{ToolNameBrowserOpen, `{"url":"https://example.com"}`, "https://example.com"},
		{ToolNameBrowserOpen, `{"url":"https://example.com","new_tab":true}`, "[新标签] https://example.com"},
		{ToolNameBrowserSnapshot, `{}`, "tree"},
		{ToolNameBrowserSnapshot, `{"mode":"links","query":"docs","detail":"compact"}`, `links "docs" (compact)`},
		{ToolNameBrowserSnapshot, `{"mode":"element","ref":"e12"}`, "element e12"},
		{ToolNameBrowserSnapshot, `{"mode":"screenshot"}`, "screenshot"},
		{ToolNameBrowserSnapshot, `{"mode":"screenshot","ref":"e12"}`, "screenshot e12"},
		{ToolNameBrowserSnapshot, `{"mode":"screenshot","full_page":true}`, "screenshot (full)"},
		{ToolNameBrowserSnapshot, `{"mode":"downloads"}`, "downloads"},
		{ToolNameBrowserAct, `{"actions":[{"type":"click","ref":"e1"},{"type":"type","ref":"e2","text":"hello"},{"type":"press","key":"a","modifiers":["cmd"]}]}`, `click e1, type e2 "hello", press cmd+a`},
		{ToolNameBrowserAct, `{"actions":[{"type":"dialog","accept":true}]}`, "dialog accept"},
		{ToolNameBrowserWait, `{"text":"Loaded","url":"/done"}`, `等待 "Loaded" · URL 含 "/done"`},
		{ToolNameBrowserWait, `{"text":"loading","gone":true}`, `等待消失 "loading"`},
		{ToolNameBrowserWait, `{"handoff":true,"prompt":"请扫码登录"}`, `等待人工接管："请扫码登录"`},
		{ToolNameBrowserTabs, `{"action":"select","tab_id":"t1"}`, "select t1"},
	}
	for _, tt := range tests {
		if got := ToolArgsSummary(tt.tool, tt.args); got != tt.want {
			t.Errorf("ToolArgsSummary(%s, %s) = %q, want %q", tt.tool, tt.args, got, tt.want)
		}
		if title := ToolArgsTitle(tt.tool, tt.args); title == "" {
			t.Errorf("ToolArgsTitle(%s, %s) returned empty", tt.tool, tt.args)
		}
	}
}
