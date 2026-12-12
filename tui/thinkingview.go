package tui

import (
	"strings"
	"unicode"

	tea "charm.land/bubbletea/v2"
	"github.com/mattn/go-runewidth"
)

// ThinkingView is a full-height scrollable view that shows the live thinking
// output of the current turn. It replaces the chat view when the user presses
// Ctrl+O during streaming. After each tool call boundary, the view is reset
// so it only shows in-progress thinking, not historical content.
//
// Performance design:
//   - Append() is strictly O(1) (writes to strings.Builder + sets dirty flag);
//     zero wrapping or scrolling occurs while ThinkingView is closed.
//   - Completed '\n'-terminated lines are wrapped incrementally once and cached
//     in wrappedLines; only newly appended lines are wrapped when ViewString()
//     or Update() runs.
//   - cachedOffsets enables O(1) line slicing in ScrollList.Render(), making
//     mouse-wheel and PgUp/PgDn scrolling virtually zero-allocation.
type ThinkingView struct {
	list         ScrollList
	width        int
	height       int
	all          strings.Builder // complete thinking text accumulated
	userScrolled bool

	dirty         bool
	cachedWidth   int
	wrappedRawLen int      // byte offset in all up to the last completed '\n' already wrapped
	wrappedLines  []string // pre-styled visual lines ("  " + styled text) for all[:wrappedRawLen]
	cachedContent string   // joined pre-styled wrapped output
	cachedOffsets []int    // line byte offsets into cachedContent
	cachedHeader  string   // width-keyed rendered header banner
	cachedHeaderW int
}

func NewThinkingView() ThinkingView {
	return ThinkingView{
		list: NewScrollList(0),
	}
}

func (tv *ThinkingView) SetSize(w, h int) {
	if w == tv.width && h == tv.height {
		return
	}
	widthChanged := w != tv.width
	tv.width = w
	tv.height = h
	// Reserve 1 line for the header banner when height allows.
	bodyH := h
	if h > 2 {
		bodyH = h - 1
	}
	tv.list.SetHeight(bodyH)
	if widthChanged {
		tv.dirty = true
	}
	tv.ensureWrapped()
	if !tv.userScrolled {
		tv.list.ScrollToBottom(tv)
	}
}

func (tv *ThinkingView) Reset() {
	tv.all.Reset()
	tv.userScrolled = false
	tv.dirty = false
	tv.wrappedRawLen = 0
	tv.wrappedLines = nil
	tv.cachedContent = ""
	tv.cachedOffsets = nil
	tv.list.Reset()
}

// Append appends a delta to the live thinking output in O(1) time. Wrapping is
// deferred lazily until ViewString() or Update() actually needs to render.
func (tv *ThinkingView) Append(s string) {
	if s == "" {
		return
	}
	tv.all.WriteString(s)
	tv.dirty = true
}

func (tv *ThinkingView) ensureWrapped() {
	if tv.all.Len() == 0 {
		tv.cachedContent = ""
		tv.cachedOffsets = nil
		tv.wrappedLines = nil
		tv.wrappedRawLen = 0
		tv.dirty = false
		return
	}

	wrapW := max(tv.width-2, 1)
	if !tv.dirty && tv.cachedWidth == wrapW && tv.cachedContent != "" {
		return
	}

	raw := tv.all.String()
	if tv.cachedWidth != wrapW {
		// Width changed: rebuild incrementally cached lines from scratch once.
		tv.wrappedLines = tv.wrappedLines[:0]
		tv.wrappedRawLen = 0
		tv.cachedWidth = wrapW
	}

	// Wrap only newly completed '\n'-terminated lines since wrappedRawLen,
	// pre-styling each line once so scrolling incurs zero Lipgloss work.
	lastNL := strings.LastIndexByte(raw, '\n')
	if lastNL >= tv.wrappedRawLen {
		newCompleted := raw[tv.wrappedRawLen:lastNL]
		for line := range strings.SplitSeq(newCompleted, "\n") {
			wrapped := wrapLineToWidth(line, wrapW)
			if strings.ContainsRune(wrapped, '\n') {
				for wl := range strings.SplitSeq(wrapped, "\n") {
					tv.wrappedLines = append(tv.wrappedLines, "  "+thinkingViewBodyStyle.Render(wl))
				}
			} else {
				tv.wrappedLines = append(tv.wrappedLines, "  "+thinkingViewBodyStyle.Render(wrapped))
			}
		}
		tv.wrappedRawLen = lastNL + 1
	}

	// Build final cachedContent = completed wrappedLines + wrapped trailing partial line.
	var tailWrapped string
	if tv.wrappedRawLen < len(raw) {
		tw := wrapLineToWidth(raw[tv.wrappedRawLen:], wrapW)
		if strings.ContainsRune(tw, '\n') {
			var tb strings.Builder
			first := true
			for wl := range strings.SplitSeq(tw, "\n") {
				if !first {
					tb.WriteByte('\n')
				}
				first = false
				tb.WriteString("  ")
				tb.WriteString(thinkingViewBodyStyle.Render(wl))
			}
			tailWrapped = tb.String()
		} else {
			tailWrapped = "  " + thinkingViewBodyStyle.Render(tw)
		}
	} else if lastNL == len(raw)-1 {
		tailWrapped = ""
	}

	var b strings.Builder
	b.Grow(len(raw) + len(tv.wrappedLines)*2 + 32)
	for i, wl := range tv.wrappedLines {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(wl)
	}
	if tv.wrappedRawLen < len(raw) || lastNL == len(raw)-1 {
		if len(tv.wrappedLines) > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(tailWrapped)
	}

	tv.cachedContent = b.String()
	tv.cachedOffsets = buildLineOffsets(tv.cachedContent)
	tv.dirty = false
	if !tv.userScrolled {
		tv.list.ScrollToBottom(tv)
	}
}

func (tv *ThinkingView) Update(msg tea.Msg) (ThinkingView, tea.Cmd) {
	tv.ensureWrapped()
	switch msg := msg.(type) {
	case tea.MouseWheelMsg:
		var delta int
		switch msg.Button {
		case tea.MouseWheelUp:
			delta = -chatMouseScrollLines
		case tea.MouseWheelDown:
			delta = chatMouseScrollLines
		default:
			return *tv, nil
		}
		tv.userScrolled = !tv.list.ScrollByAtBottom(tv, delta)
	case tea.KeyMsg:
		s := msg.String()
		switch s {
		case "pgup":
			tv.userScrolled = !tv.list.ScrollByAtBottom(tv, -max(tv.list.Height()/2, 1))
		case "pgdown":
			tv.userScrolled = !tv.list.ScrollByAtBottom(tv, max(tv.list.Height()/2, 1))
		case "ctrl+u":
			tv.userScrolled = !tv.list.ScrollByAtBottom(tv, -chatMouseScrollLines)
		case "ctrl+d":
			tv.userScrolled = !tv.list.ScrollByAtBottom(tv, chatMouseScrollLines)
		}
	}
	return *tv, nil
}

// ViewString returns the visible portion of the thinking content, padded to
// fill the component height. Lines are pre-styled inside ensureWrapped(), so
// scrolling requires zero per-line Lipgloss calls.
func (tv *ThinkingView) ViewString() string {
	tv.ensureWrapped()
	body := tv.list.Render(tv)
	if body == "" {
		return ""
	}

	if tv.height <= 0 {
		return body
	}

	var out string
	if tv.height > 2 && tv.width > 0 {
		if tv.cachedHeaderW != tv.width || tv.cachedHeader == "" {
			tv.cachedHeader = thinkingViewHeaderStyle.Width(tv.width).Render("✦ Thinking — 当前回合思考过程  (↑↓/PgUp/PgDn 滚动 · Ctrl+O 返回)")
			tv.cachedHeaderW = tv.width
		}
		out = tv.cachedHeader + "\n" + body
	} else {
		out = body
	}

	lines := strings.Count(out, "\n") + 1
	if lines >= tv.height {
		return out
	}

	var b strings.Builder
	b.Grow(len(out) + tv.height)
	b.WriteString(out)
	for range tv.height - lines {
		b.WriteByte('\n')
	}
	return b.String()
}

// ListItemProvider 实现

func (tv *ThinkingView) ListLen() int {
	if tv.all.Len() == 0 {
		return 0
	}
	return 1
}

func (tv *ThinkingView) ListItem(idx int) ListItem {
	if idx != 0 || tv.all.Len() == 0 {
		return ListItem{}
	}
	tv.ensureWrapped()
	return ListItem{
		Content:     tv.cachedContent,
		Height:      len(tv.cachedOffsets),
		LineOffsets: tv.cachedOffsets,
	}
}

func (tv *ThinkingView) ListItemHeight(idx int) int {
	if idx != 0 || tv.all.Len() == 0 {
		return 0
	}
	tv.ensureWrapped()
	return len(tv.cachedOffsets)
}

// wordWrap wraps text at word boundaries to fit within maxWidth display
// columns, using runewidth to correctly measure CJK and wide characters.
func wordWrap(text string, maxWidth int) string {
	if maxWidth <= 0 || text == "" {
		return text
	}

	var out strings.Builder
	for line := range strings.SplitSeq(text, "\n") {
		if out.Len() > 0 {
			out.WriteByte('\n')
		}
		out.WriteString(wrapLineToWidth(line, maxWidth))
	}
	return out.String()
}

// wrapLineToWidth wraps a single line (no embedded newlines) to maxWidth.
// Uses greedy word-wrap: accumulate words until they exceed the width,
// then break at the preceding space.
func wrapLineToWidth(line string, maxWidth int) string {
	if runewidth.StringWidth(line) <= maxWidth {
		return line
	}

	var out strings.Builder
	var seg strings.Builder
	segWidth := 0

	flush := func(forceBreak bool) {
		if seg.Len() == 0 {
			return
		}
		s := seg.String()
		w := runewidth.StringWidth(s)
		if segWidth > 0 {
			w++ // space before this segment
		}
		if segWidth > 0 && segWidth+w > maxWidth || forceBreak {
			out.WriteByte('\n')
			out.WriteString(s)
			segWidth = runewidth.StringWidth(s)
		} else {
			if segWidth > 0 {
				out.WriteByte(' ')
				segWidth++
			}
			out.WriteString(s)
			segWidth += runewidth.StringWidth(s)
		}
		seg.Reset()
	}

	for _, r := range line {
		if unicode.IsSpace(r) {
			flush(false)
		} else {
			rw := runewidth.RuneWidth(r)
			if segWidth > 0 && segWidth+1+rw > maxWidth {
				flush(true)
			}
			seg.WriteRune(r)
		}
	}
	flush(false)

	return out.String()
}
