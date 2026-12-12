package tui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
)

func buildLongMarkdown(paragraphs int) string {
	var b strings.Builder
	for i := range paragraphs {
		fmt.Fprintf(&b, "## Section %d\n\n", i+1)
		b.WriteString("This is a realistic paragraph with **bold**, *italic*, and `inline_code` tokens to exercise Glamour rendering.\n\n")
		b.WriteString("```go\n")
		fmt.Fprintf(&b, "func handler%d(ctx context.Context, req string) error {\n", i)
		b.WriteString("\tif req == \"\" {\n\t\treturn errors.New(\"empty\")\n\t}\n")
		b.WriteString("\treturn nil\n}\n```\n\n")
	}
	return b.String()
}

func splitChunks(s string, chunkSize int) []string {
	out := make([]string, 0, len(s)/chunkSize+1)
	for len(s) > 0 {
		n := min(chunkSize, len(s))
		out = append(out, s[:n])
		s = s[n:]
	}
	return out
}

// BenchmarkChatView_StreamLongMarkdown measures streaming a ~240-line markdown
// response in 12-byte deltas (simulating fast token streaming).
func BenchmarkChatView_StreamLongMarkdown(b *testing.B) {
	md := buildLongMarkdown(20)
	chunks := splitChunks(md, 12)

	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		cv := NewChatView()
		cv.refreshThrottle = 0 // disable wall-clock throttle to measure pure render cost per delta
		cv.SetSize(120, 36)
		cv.SetStreaming(true)
		for _, ch := range chunks {
			cv.AppendTextDelta(ch)
			_ = cv.View()
		}
		cv.FinishStreaming()
	}
}

// BenchmarkChatView_StreamLongThinking measures streaming a 400-line thinking trace
// into both ChatView and ThinkingView (closed, the common case).
func BenchmarkChatView_StreamLongThinking(b *testing.B) {
	var tb strings.Builder
	for i := range 200 {
		fmt.Fprintf(&tb, "Reasoning step %d: analyzing dependencies, checking edge cases and verifying invariants.\n", i)
	}
	chunks := splitChunks(tb.String(), 24)

	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		cv := NewChatView()
		cv.refreshThrottle = 0
		cv.SetSize(120, 36)
		cv.SetStreaming(true)
		tv := NewThinkingView()
		tv.SetSize(120, 36)
		for _, ch := range chunks {
			cv.AppendThinkingDelta(ch)
			tv.Append(ch)
		}
	}
}

// BenchmarkChatView_ScrollLongHistory measures mouse-wheel scrolling up and down
// across a 120-message conversation.
func BenchmarkChatView_ScrollLongHistory(b *testing.B) {
	cv := NewChatView()
	cv.SetSize(120, 36)
	for i := range 60 {
		cv.AddMessage(chatMessage{Role: "user", Content: fmt.Sprintf("Question %d about the architecture", i)})
		cv.AddMessage(chatMessage{Role: "assistant", Content: fmt.Sprintf("Answer %d:\n\n```go\nfmt.Println(%d)\n```\n", i, i)})
	}
	// Warm caches
	_ = cv.View()

	wheelUp := tea.MouseWheelMsg{Button: tea.MouseWheelUp}
	wheelDown := tea.MouseWheelMsg{Button: tea.MouseWheelDown}

	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		for range 20 {
			cv, _ = cv.Update(wheelUp)
			_ = cv.View()
		}
		for range 20 {
			cv, _ = cv.Update(wheelDown)
			_ = cv.View()
		}
	}
}

// BenchmarkChatView_HeightOnlyResize simulates input box growing/shrinking
// (typing multi-line input or opening completions) on a 60-message session.
func BenchmarkChatView_HeightOnlyResize(b *testing.B) {
	cv := NewChatView()
	cv.SetSize(120, 36)
	for i := range 30 {
		cv.AddMessage(chatMessage{Role: "user", Content: fmt.Sprintf("Prompt %d", i)})
		cv.AddMessage(chatMessage{Role: "assistant", Content: fmt.Sprintf("## Reply %d\n\n- item one\n- item two\n\n```go\nx := %d\n```", i, i)})
	}
	_ = cv.View()

	b.ReportAllocs()
	b.ResetTimer()
	for i := range b.N {
		h := 36 - (i % 6)
		cv.SetSize(120, h)
		_ = cv.View()
	}
}

// BenchmarkThinkingView_Scroll measures scrolling inside ThinkingView with 300 lines.
func BenchmarkThinkingView_Scroll(b *testing.B) {
	tv := NewThinkingView()
	tv.SetSize(100, 30)
	for i := range 300 {
		tv.Append(fmt.Sprintf("Thinking line %d: exploring candidate approaches and checking corner cases in detail.\n", i))
	}
	_ = tv.ViewString()

	up := tea.MouseWheelMsg{Button: tea.MouseWheelUp}
	down := tea.MouseWheelMsg{Button: tea.MouseWheelDown}

	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		for range 10 {
			tv, _ = tv.Update(up)
			_ = tv.ViewString()
		}
		for range 10 {
			tv, _ = tv.Update(down)
			_ = tv.ViewString()
		}
	}
}

// Ensure time import is used if needed for future stream-throttle tests.
var _ = time.Millisecond
