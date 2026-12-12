package tui

import (
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/monsterxx03/tachi/agent/tools"
	"github.com/monsterxx03/tachi/llm"
)

func TestRenderWelcome_FillsExactHeight(t *testing.T) {
	info := WelcomeInfo{
		ProviderInfo:  "anthropic (claude-sonnet-4-5)",
		ThinkingLevel: "high",
		WorkDir:       "~/repos/tachi",
		GitBranch:     "main",
	}

	for _, dims := range [][2]int{{120, 30}, {80, 20}, {50, 12}, {36, 8}} {
		out := renderWelcome(info, dims[0], dims[1])
		lines := strings.Split(out, "\n")
		if len(lines) != dims[1] {
			t.Errorf("renderWelcome(%dx%d) returned %d lines, want %d", dims[0], dims[1], len(lines), dims[1])
		}
		plain := ansi.Strip(out)
		if !strings.Contains(plain, "◆ tachi") {
			t.Errorf("renderWelcome(%dx%d) missing brand title", dims[0], dims[1])
		}
	}
}

func TestFormatToolResultSummary_SemanticBuckets(t *testing.T) {
	if got := formatToolResultSummary(tools.ToolNameRead, "line1\nline2\nline3\n", false, 60); got != "3 lines" {
		t.Errorf("Read summary = %q, want %q", got, "3 lines")
	}
	if got := formatToolResultSummary(tools.ToolNameGlob, "a.go\nb.go\n", false, 60); got != "2 files" {
		t.Errorf("Glob summary = %q, want %q", got, "2 files")
	}
	if got := formatToolResultSummary(tools.ToolNameGrep, "a.go:1:foo\nb.go:2:foo\n", false, 60); got != "2 matches" {
		t.Errorf("Grep summary = %q, want %q", got, "2 matches")
	}
	if got := formatToolResultSummary(tools.ToolNameBash, "ok\nline2\nline3\n", false, 60); !strings.Contains(got, "+2 lines") {
		t.Errorf("Bash multi-line summary = %q, want '+2 lines'", got)
	}
	if got := formatToolResultSummary(tools.ToolNameBash, `{"stdout":"README.md\ngo.mod\nmain.go\n","stderr":"","exit_code":0}`, false, 60); got != "README.md (+2 lines)" {
		t.Errorf("Bash JSON stdout summary = %q, want %q", got, "README.md (+2 lines)")
	}
	if got := formatToolResultSummary(tools.ToolNameBash, `{"stdout":"","stderr":"compile error\n","exit_code":2}`, true, 60); got != "exit 2: compile error" {
		t.Errorf("Bash JSON error summary = %q, want %q", got, "exit 2: compile error")
	}
	if got := formatToolResultSummary(tools.ToolNameBash, "exit status 1: boom", true, 60); !strings.Contains(got, "boom") {
		t.Errorf("Bash error summary = %q, want error text", got)
	}
}

func TestRenderProcessGroup_FoldedAndExpandedWithErrorSafetyValve(t *testing.T) {
	steps := []processStep{
		{Thinking: "Need to inspect the file and run tests"},
		{Tool: &toolCallDisplay{
			Name:     tools.ToolNameRead,
			Preview:  "tui/model.go",
			Result:   "line1\nline2\nline3",
			Done:     true,
			Duration: 15 * time.Millisecond,
		}},
		{Tool: &toolCallDisplay{
			Name:     tools.ToolNameBash,
			Preview:  "go test ./...",
			Result:   "FAIL: assertion failed",
			IsError:  true,
			Done:     true,
			Duration: 420 * time.Millisecond,
		}},
	}

	folded := ansi.Strip(renderProcessGroup(steps, false, 0, 100))
	if !strings.Contains(folded, "▸ 2 步") {
		t.Errorf("folded bar missing step count: %q", folded)
	}
	if !strings.Contains(folded, "⚠ 1 失败") {
		t.Errorf("folded bar missing error badge: %q", folded)
	}
	// Safety valve: failed tool must remain visible even when folded.
	if !strings.Contains(folded, "✗ Bash(go test ./...)") {
		t.Errorf("folded view must surface failed tool call: %q", folded)
	}
	// Non-failed Read tool should stay folded away.
	if strings.Contains(folded, "ReadFile(tui/model.go)") {
		t.Errorf("folded view should hide succeeded tool call: %q", folded)
	}

	expanded := ansi.Strip(renderProcessGroup(steps, true, 0, 100))
	if !strings.Contains(expanded, "▾ 2 步") {
		t.Errorf("expanded bar missing open caret: %q", expanded)
	}
	if !strings.Contains(expanded, "✓ ReadFile(tui/model.go)") {
		t.Errorf("expanded tree missing succeeded tool call: %q", expanded)
	}
	if !strings.Contains(expanded, "├─") || !strings.Contains(expanded, "└─") {
		t.Errorf("expanded tree missing tree guides: %q", expanded)
	}
}

func TestRenderProcessGroup_SingleToolNoFoldBar(t *testing.T) {
	steps := []processStep{
		{Tool: &toolCallDisplay{
			Name:     tools.ToolNameRead,
			Preview:  "README.md",
			Result:   "# Hello\nworld",
			Done:     true,
			Duration: 4 * time.Millisecond,
		}},
	}
	out := ansi.Strip(renderProcessGroup(steps, false, 0, 100))
	if strings.Contains(out, "▸") {
		t.Errorf("single tool should render directly without fold bar, got: %q", out)
	}
	if !strings.Contains(out, "✓ ReadFile(README.md)") || !strings.Contains(out, "2 lines") {
		t.Errorf("single tool output = %q", out)
	}
}

func TestChatView_ConsecutiveToolRoundsMergeIntoOneProcessGroup(t *testing.T) {
	c := NewChatView()
	c.SetSize(100, 20)
	c.SetStreaming(true)

	c.AddToolCall(tools.ToolNameRead, "t1")
	c.UpdateToolArgs("t1", `{"path":"a.go"}`)
	c.UpdateToolResult("t1", "content", false, 5*time.Millisecond)

	// Next thinking delta flushes round 1
	c.AppendThinkingDelta("checking next file")
	c.AddToolCall(tools.ToolNameGrep, "t2")
	c.UpdateToolArgs("t2", `{"pattern":"foo"}`)
	c.UpdateToolResult("t2", "a.go:1:foo\nb.go:2:foo", false, 10*time.Millisecond)
	c.FinishStreaming()

	if len(c.items) != 1 || c.items[0].msg.Role != "process_group" {
		t.Fatalf("expected 1 merged process_group item, got %d items", len(c.items))
	}
	if got := len(c.items[0].msg.ProcessSteps); got != 3 {
		t.Fatalf("expected 3 steps (Read + Thinking + Grep), got %d", got)
	}
}

func TestStatusBar_PriorityKeepsCriticalBadgesOnNarrowScreen(t *testing.T) {
	s := makeStatusBar(
		withWidth(72),
		withSession("A very very long session title that would overflow", "2026-12-12-090000-abcd1234"),
		withProvider("anthropic (claude-sonnet-4-5)"),
		withThinkingLevel("high"),
		withCopyMode(true),
		withUsage(50_000, 1000),
		withContextWindow(100_000),
	)
	s.SetCost(0.123)

	plain := ansi.Strip(s.View())
	if !strings.Contains(plain, "SELECT") {
		t.Errorf("narrow statusbar dropped SELECT badge: %q", plain)
	}
	if !strings.Contains(plain, "50%") {
		t.Errorf("narrow statusbar dropped context percentage: %q", plain)
	}
	if !strings.Contains(plain, "¥0.123") {
		t.Errorf("narrow statusbar dropped cost: %q", plain)
	}
	if !strings.Contains(plain, "███░░░") {
		t.Errorf("statusbar missing visual context meter: %q", plain)
	}
}

func TestRenderConfirmCard_HighlightsDiffLines(t *testing.T) {
	card := renderConfirmCard("Edit File Confirmation\n@@ -1,2 +1,2 @@\n-old line\n+new line\n context", 80)
	plain := ansi.Strip(card)
	if !strings.Contains(plain, "⚠ Edit File Confirmation") {
		t.Errorf("confirm card missing title: %q", plain)
	}
	if !strings.Contains(plain, "-old line") || !strings.Contains(plain, "+new line") {
		t.Errorf("confirm card missing diff lines: %q", plain)
	}
	if !strings.Contains(plain, "╭") || !strings.Contains(plain, "╰") {
		t.Errorf("confirm card missing rounded border: %q", plain)
	}
}

func TestCloseUnfinishedFence(t *testing.T) {
	unclosed := "Hello\n```go\nfunc main() {\n"
	closed := closeUnfinishedFence(unclosed)
	if !strings.HasSuffix(closed, "```\n") {
		t.Errorf("expected closing fence appended, got: %q", closed)
	}

	balanced := "```go\nfmt.Println()\n```\n"
	if got := closeUnfinishedFence(balanced); got != balanced {
		t.Errorf("balanced fences should stay untouched, got: %q", got)
	}
}

func TestStatusBar_ContextMeterClamping(t *testing.T) {
	u := &llm.Usage{LastInputTokens: 200_000}
	s := makeStatusBar(withWidth(100), withContextWindow(100_000))
	s.SetUsage(u)
	plain := ansi.Strip(s.View())
	if !strings.Contains(plain, "██████") || !strings.Contains(plain, "~100%") {
		t.Errorf("over-100%% meter should clamp full, got: %q", plain)
	}
}

func TestFindSafeMarkdownCut(t *testing.T) {
	// Does not cut inside an unclosed code fence even on blank lines.
	insideFence := "```go\nfunc a() {\n\n\treturn\n}\n"
	if cut := findSafeMarkdownCut(insideFence); cut != 0 {
		t.Errorf("should not cut inside fenced code block, got cut=%d", cut)
	}

	// Cuts cleanly after a closed code block followed by a new top-level heading.
	afterFence := "```go\nfunc a() {}\n```\n\n## Next\n"
	cut := findSafeMarkdownCut(afterFence)
	if cut == 0 || afterFence[cut:] != "## Next\n" {
		t.Errorf("expected cut right before '## Next', got cut=%d tail=%q", cut, afterFence[cut:])
	}

	// Does not split before an indented list continuation.
	listCont := "- item 1\n\n  continuation\n"
	if cut := findSafeMarkdownCut(listCont); cut != 0 {
		t.Errorf("should not cut before indented continuation, got cut=%d", cut)
	}
}

func TestChatView_HeightOnlyResizePreservesCache(t *testing.T) {
	c := NewChatView()
	c.SetSize(100, 30)
	c.AddMessage(chatMessage{Role: "assistant", Content: "# Title\n\nParagraph"})
	_ = c.View()

	if c.items[0].cached == "" {
		t.Fatal("expected item cache populated")
	}
	cachedBefore := c.items[0].cached

	// Height-only resize must NOT clear cached markdown.
	c.SetSize(100, 24)
	if c.items[0].cached != cachedBefore {
		t.Error("height-only SetSize cleared message render cache")
	}

	// Width change MUST invalidate and re-render.
	c.SetSize(70, 24)
	if c.items[0].innerW != 68 {
		t.Errorf("width change should re-render for innerW=68, got %d", c.items[0].innerW)
	}
}

func TestChatView_OffscreenStreamingSkipsRefresh(t *testing.T) {
	c := NewChatView()
	c.refreshThrottle = 0
	c.SetSize(80, 10)
	for range 20 {
		c.AddMessage(chatMessage{Role: "user", Content: "older message"})
	}
	// Scroll far up so the bottom streaming item is off-screen.
	c.list.ScrollToTop()
	c.userScrolled = true
	c.refresh()
	contentBefore := c.paddedContent

	c.SetStreaming(true)
	c.AppendTextDelta("new streaming delta\n")
	if c.paddedContent != contentBefore {
		t.Error("offscreen streaming delta should not redraw scrolled-up viewport")
	}
	if !c.streamBlockDirty {
		t.Error("offscreen streaming delta should still mark streamBlockDirty")
	}
	// Jumping back to bottom renders the accumulated stream immediately.
	c.ScrollToBottom()
	if !strings.Contains(ansi.Strip(c.View()), "new streaming delta") {
		t.Error("ScrollToBottom should render accumulated stream content")
	}
}
