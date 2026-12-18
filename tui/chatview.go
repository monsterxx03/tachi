package tui

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/glamour"

	"github.com/monsterxx03/tachi/agent"
	"github.com/monsterxx03/tachi/agent/tools"
	"github.com/monsterxx03/tachi/pkg/strutil"
	"github.com/monsterxx03/tachi/session"
)

const chatMouseScrollLines = 5

// messageCacheItem is one committed chat row with a width-keyed render cache.
type messageCacheItem struct {
	msg          chatMessage
	cached       string
	cachedHeight int
	innerW       int
	expanded     bool
	lineOffsets  []int // 每行在 cached 中的字节起始偏移；用于 Render O(1) 切片可见行
}

func (m *messageCacheItem) clearCache() {
	m.cached = ""
	m.cachedHeight = 0
	m.innerW = 0
	m.lineOffsets = nil
}

// buildLineOffsets 扫描字符串中所有 '\n' 的位置，返回每行的起始字节偏移。
func buildLineOffsets(s string) []int {
	if s == "" {
		return nil
	}
	n := strings.Count(s, "\n") + 1
	offsets := make([]int, 0, n)
	offsets = append(offsets, 0)
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			offsets = append(offsets, i+1)
		}
	}
	return offsets
}

type ChatView struct {
	list          ScrollList
	items         []*messageCacheItem
	width         int
	height        int
	content       string
	paddedContent string // pre-padded to height lines for O(1) zero-alloc View()

	welcome       WelcomeInfo
	toolsExpanded bool
	spinFrame     int

	streaming            bool
	currentText          strings.Builder
	currentThinking      strings.Builder
	currentThinkingLines int
	currentTools         []toolCallDisplay

	// pendingItems are queued messages shown at the very bottom of chat,
	// below any streaming output, so they stay visible during LLM output.
	pendingItems []string

	// btwIdx is the item of the live /btw note, -1 when there is none. The note is appended to
	// items like any other message, so its index is stable until Clear/LoadHistory rebuilds the
	// list — both of which reset it, because a note belongs to the conversation that asked it.
	btwIdx int

	mdRenderer    *glamour.TermRenderer
	mdRenderWidth int
	userScrolled  bool

	// Block-incremental streaming markdown cache.
	// Completed top-level markdown blocks (terminated by a blank line outside
	// code fences and indented continuations) are rendered ONCE and stored in
	// streamFrozenBuf / streamFrozenItem as their own virtual ScrollList item.
	// Only the small active tail block [streamFrozenRawLen : streamTailRawLen]
	// is touched on character deltas — avoiding O(L^2) string copies and
	// re-scanning of already-frozen ANSI content.
	streamFrozenBuf    strings.Builder
	streamFrozenItem   ListItem
	streamFrozenRawLen int
	streamTailRawLen   int
	streamTailStyled   string

	// Cached active stream tail (thinking + active markdown tail + tools) so
	// ScrollToBottom() and Render() never compute renderStreamBlock() twice in
	// the same refresh(), and ScrollList.Render() O(1)-slices visible lines.
	streamBlockCache ListItem
	streamBlockDirty bool

	// refreshThrottle caps the rate of refresh() calls during streaming (~60fps).
	// When a delta is deferred by the throttle, pendingFlush is set so the next
	// flush tick or state transition renders it with <=16ms latency.
	lastRefreshAt   time.Time
	refreshThrottle time.Duration
	pendingFlush    bool
}

func NewChatView() ChatView {
	return ChatView{
		mdRenderer:      newTachiMarkdownRenderer(80),
		mdRenderWidth:   80,
		list:            NewScrollList(1),
		refreshThrottle: 16 * time.Millisecond, // ~60fps cap
		btwIdx:          -1,
	}
}

func (c *ChatView) SetWelcomeInfo(info WelcomeInfo) {
	c.welcome = info
}

func (c *ChatView) ToggleToolsExpanded() {
	c.toolsExpanded = !c.toolsExpanded
	c.invalidateAllCaches()
	c.refresh()
}

func (c *ChatView) ToolsExpanded() bool {
	return c.toolsExpanded
}

func (c *ChatView) ScrollToBottom() {
	c.userScrolled = false
	c.refresh()
}

// AdvanceSpinner ticks the running-tool spinner frame and refreshes when a tool
// is actively executing (or a throttled stream delta is waiting to flush).
func (c *ChatView) AdvanceSpinner() {
	c.spinFrame++
	if c.streaming && c.hasRunningTool() {
		c.streamBlockDirty = true
		c.refresh()
		return
	}
	c.FlushIfDirty()
}

// FlushIfDirty renders any streaming deltas that were deferred by refreshThrottle.
func (c *ChatView) FlushIfDirty() {
	if !c.pendingFlush {
		return
	}
	c.pendingFlush = false
	c.lastRefreshAt = time.Now()
	c.refresh()
}

// NeedsFlush reports whether a streaming delta was deferred by refreshThrottle.
func (c *ChatView) NeedsFlush() bool {
	return c.pendingFlush
}

func (c *ChatView) hasRunningTool() bool {
	for _, tc := range c.currentTools {
		if !tc.Done {
			return true
		}
	}
	return false
}

func isHiddenPlanTool(tc toolCallDisplay) bool {
	return tc.Name == tools.ToolNameSavePlan && !tc.IsError
}

func (c *ChatView) hasVisibleCurrentTools() bool {
	for _, tc := range c.currentTools {
		if !isHiddenPlanTool(tc) {
			return true
		}
	}
	return false
}

// LiveActivity returns a concise status phrase describing what the agent is
// currently doing, used by the input divider bar during active turns.
func (c *ChatView) LiveActivity() string {
	for i := len(c.currentTools) - 1; i >= 0; i-- {
		tc := c.currentTools[i]
		if !tc.Done {
			if tc.Name == tools.ToolNameSavePlan {
				return "更新计划…"
			}
			label := tc.Name
			if tc.Preview != "" {
				label += "(" + strutil.TruncateFitted(tc.Preview, 36) + ")"
			}
			if !tc.StartedAt.IsZero() {
				if d := time.Since(tc.StartedAt); d >= 500*time.Millisecond {
					label += " · " + strings.Trim(formatDuration(d), "()")
				}
			}
			return "执行 " + label
		}
	}
	if c.currentText.Len() > 0 {
		return "生成回复中…"
	}
	if c.currentThinking.Len() > 0 {
		return "思考中…"
	}
	return ""
}

func (c *ChatView) SetSize(w, h int) {
	if w == c.width && h == c.height {
		return
	}
	widthChanged := w != c.width
	c.width = w
	c.height = h
	c.list.SetHeight(h)

	if widthChanged {
		newWrapWidth := max(w-4, 20)
		if newWrapWidth != c.mdRenderWidth {
			c.mdRenderer = newTachiMarkdownRenderer(newWrapWidth)
			c.mdRenderWidth = newWrapWidth
		}
		// Only invalidate rendered markdown caches when horizontal width changed.
		// Height-only changes (e.g. input box growing or completions opening) reuse
		// every cached item and its lineOffsets with zero Glamour re-renders.
		c.invalidateAllCaches()
	}
	c.refresh()
}

func (c *ChatView) SetStreaming(streaming bool) { c.streaming = streaming }

func (c *ChatView) AddMessage(msg chatMessage) {
	c.items = append(c.items, &messageCacheItem{msg: msg})
	c.userScrolled = false
	c.refresh()
}

// streamIsOffscreen reports whether the user is scrolled up far enough that
// the live streaming block at index len(c.items) is completely below the
// visible viewport.
func (c *ChatView) streamIsOffscreen() bool {
	if !c.userScrolled {
		return false
	}
	lastEnd := c.list.LastRenderedEndIdx()
	return lastEnd >= 0 && lastEnd < len(c.items)
}

func (c *ChatView) AppendTextDelta(s string) {
	if s == "" {
		return
	}
	needsFlush := c.hasCompletedTools()
	if needsFlush {
		c.flushTurn()
	}
	c.currentText.WriteString(s)
	c.streamBlockDirty = true

	if needsFlush {
		// flushTurn 把完整段落移入 items，立即刷新让用户看到分段
		c.ForceRefresh()
		return
	}
	if c.streamIsOffscreen() {
		return
	}
	c.throttledRefresh()
}

// ── /btw side note ──────────────────────────────────────────────────────────
//
// A note is an ordinary item in the list (so its index is stable and it scrolls with
// everything else), written to in place while the answer streams. It is drawn ONCE per
// frame rather than through the block-incremental markdown pipeline: a note is short by
// nature, and re-rendering it every frame is cheaper than a second cache to keep honest.

// StartBtw appends the note's frame and remembers where it is.
func (c *ChatView) StartBtw(question string) {
	c.btwIdx = len(c.items)
	c.items = append(c.items, &messageCacheItem{msg: chatMessage{
		Role:        "btw",
		BtwQuestion: question,
		BtwRunning:  true,
	}})
	c.userScrolled = false
	c.refresh()
}

// btwItem is the live note, or nil when there is none (cleared by Clear/LoadHistory, or
// never started). Every writer goes through it, so a stale note can never be written to.
func (c *ChatView) btwItem() *messageCacheItem {
	if c.btwIdx < 0 || c.btwIdx >= len(c.items) {
		return nil
	}
	it := c.items[c.btwIdx]
	if it == nil || it.msg.Role != "btw" {
		return nil
	}
	return it
}

// AppendBtwDelta adds streamed answer text to the live note.
func (c *ChatView) AppendBtwDelta(s string) {
	it := c.btwItem()
	if it == nil || s == "" {
		return
	}
	it.msg.Content += s
	it.clearCache()
	c.throttledRefresh()
}

// AddBtwTool records one line of what the note did — a dim line, not a tool card. It is
// shown because a note that read a file should say so; it is not a process group because
// the note is a glance, not a turn to fold.
func (c *ChatView) AddBtwTool(line string) {
	it := c.btwItem()
	if it == nil || line == "" {
		return
	}
	it.msg.BtwTools = append(it.msg.BtwTools, line)
	it.clearCache()
	c.throttledRefresh()
}

// FinishBtw stops the note and keeps its answer on screen.
func (c *ChatView) FinishBtw(errMsg string) {
	it := c.btwItem()
	if it == nil {
		return
	}
	it.msg.BtwRunning = false
	it.msg.BtwError = errMsg
	it.clearCache()
	c.ForceRefresh()
}

func (c *ChatView) AppendThinkingDelta(s string) {
	if s == "" {
		return
	}
	needsFlush := c.hasCompletedTools()
	if needsFlush {
		c.flushTurn()
	}
	if c.currentThinking.Len() == 0 {
		c.currentThinkingLines = 1
	}
	c.currentThinkingLines += strings.Count(s, "\n")
	c.currentThinking.WriteString(s)
	c.streamBlockDirty = true

	if needsFlush {
		c.ForceRefresh()
		return
	}
	if c.streamIsOffscreen() {
		return
	}
	c.throttledRefresh()
}

// throttledRefresh caps refresh() rate to refreshThrottle (~60fps). When
// refreshThrottle == 0 (e.g. benchmarks/unit tests), refreshes immediately.
// Deferred deltas set pendingFlush so a short flush timer renders them promptly
// even if the stream pauses right after.
func (c *ChatView) throttledRefresh() {
	if c.refreshThrottle <= 0 || time.Since(c.lastRefreshAt) >= c.refreshThrottle {
		c.pendingFlush = false
		c.lastRefreshAt = time.Now()
		c.refresh()
		return
	}
	c.pendingFlush = true
}

// ForceRefresh bypasses the throttle and refreshes immediately.
func (c *ChatView) ForceRefresh() {
	c.pendingFlush = false
	c.lastRefreshAt = time.Now()
	c.refresh()
}

func (c *ChatView) AddToolCall(name, id string) {
	c.currentTools = append(c.currentTools, toolCallDisplay{
		Name:      name,
		ID:        id,
		StartedAt: time.Now(),
	})
	c.streamBlockDirty = true
	c.ForceRefresh()
}

func (c *ChatView) UpdateToolArgs(id, args string) {
	for i := range c.currentTools {
		if c.currentTools[i].ID == id {
			c.currentTools[i].Args = args
			c.currentTools[i].Preview = getToolArgsPreview(c.currentTools[i].Name, args)
			break
		}
	}
	c.streamBlockDirty = true
	c.ForceRefresh()
}

func (c *ChatView) UpdateToolResult(id, result string, isError bool, duration time.Duration) {
	for i := range c.currentTools {
		if c.currentTools[i].ID == id {
			c.currentTools[i].Result = result
			c.currentTools[i].IsError = isError
			c.currentTools[i].Done = true
			c.currentTools[i].Duration = duration
			break
		}
	}
	c.streamBlockDirty = true
	c.ForceRefresh()
}

// UpdateSubagentToolCall increments the tool call counter for a subagent's
// internal tool.
func (c *ChatView) UpdateSubagentToolCall(id, toolName string) {
	for i := range c.currentTools {
		if c.currentTools[i].ID == id {
			if c.currentTools[i].SubagentToolCalls == nil {
				c.currentTools[i].SubagentToolCalls = make(map[string]int)
			}
			c.currentTools[i].SubagentToolCalls[toolName]++
			break
		}
	}
	c.streamBlockDirty = true
	c.throttledRefresh()
}

// MarkSubagent flags a tool call display as being a subagent invocation.
func (c *ChatView) MarkSubagent(id string) {
	for i := range c.currentTools {
		if c.currentTools[i].ID == id {
			c.currentTools[i].IsSubagent = true
			break
		}
	}
	c.streamBlockDirty = true
	c.ForceRefresh()
}

// MarkPendingToolsInterrupted marks all in-progress (not Done) tool calls as
// interrupted.
func (c *ChatView) MarkPendingToolsInterrupted() {
	for i := range c.currentTools {
		if !c.currentTools[i].Done {
			c.currentTools[i].IsError = true
			c.currentTools[i].Result = "Interrupted"
			c.currentTools[i].Done = true
		}
	}
	c.streamBlockDirty = true
	c.ForceRefresh()
}

func (c *ChatView) FinishStreaming() {
	c.flushTurn()
	c.userScrolled = false
	c.pendingFlush = false
	c.ForceRefresh()
}

func (c *ChatView) hasCompletedTools() bool {
	if len(c.currentTools) == 0 {
		return false
	}
	for _, tc := range c.currentTools {
		if !tc.Done {
			return false
		}
	}
	return true
}

// appendProcessSteps appends structured thinking/tool steps to c.items, merging
// into an immediately preceding process_group so consecutive tool rounds in a
// turn collapse into a single cohesive summary bar.
func (c *ChatView) appendProcessSteps(steps []processStep) {
	if len(steps) == 0 {
		return
	}
	if n := len(c.items); n > 0 && c.items[n-1].msg.Role == "process_group" {
		c.items[n-1].msg.ProcessSteps = append(c.items[n-1].msg.ProcessSteps, steps...)
		c.items[n-1].clearCache()
		return
	}
	c.items = append(c.items, &messageCacheItem{msg: chatMessage{
		Role:         "process_group",
		ProcessSteps: steps,
	}})
}

func (c *ChatView) resetStreamMDCache() {
	c.streamFrozenBuf.Reset()
	c.streamFrozenItem = ListItem{}
	c.streamFrozenRawLen = 0
	c.streamTailRawLen = 0
	c.streamTailStyled = ""
	c.streamBlockCache = ListItem{}
	c.streamBlockDirty = true
}

func (c *ChatView) flushTurn() {
	if c.currentThinking.Len() == 0 && c.currentText.Len() == 0 && len(c.currentTools) == 0 {
		return
	}

	var visibleTools []toolCallDisplay
	for _, tc := range c.currentTools {
		if !isHiddenPlanTool(tc) {
			visibleTools = append(visibleTools, tc)
		}
	}

	hasTools := len(visibleTools) > 0
	hasText := c.currentText.Len() > 0

	// When a segment has tools and NO assistant text, keep thinking + tools
	// together inside one process_group so multi-round tool loops fold cleanly.
	if hasTools && !hasText {
		steps := make([]processStep, 0, len(visibleTools)+1)
		if c.currentThinking.Len() > 0 {
			steps = append(steps, processStep{Thinking: c.currentThinking.String()})
			c.currentThinking.Reset()
			c.currentThinkingLines = 0
		}
		for i := range visibleTools {
			tc := visibleTools[i]
			steps = append(steps, processStep{Tool: &tc})
		}
		c.appendProcessSteps(steps)
		c.currentTools = nil
		c.resetStreamMDCache()
		return
	}

	if c.currentThinking.Len() > 0 {
		c.items = append(c.items, &messageCacheItem{msg: chatMessage{
			Role:    "thinking",
			Content: c.currentThinking.String(),
		}})
		c.currentThinking.Reset()
		c.currentThinkingLines = 0
	}

	if hasText {
		text := c.currentText.String()
		item := &messageCacheItem{msg: chatMessage{
			Role:    "assistant",
			Content: text,
		}}
		// Reuse already-rendered incremental markdown when the entire stream text
		// ended on a newline with no remaining plain-text tail, avoiding one full
		// Glamour re-parse at FinishStreaming!
		if c.streamTailRawLen == len(text) && c.width > 0 {
			combined := c.assembleStreamMD()
			if combined != "" {
				inner := max(c.width-2, 1)
				trimmed := strings.TrimRight(combined, "\n")
				item.cached = trimmed
				item.cachedHeight = strings.Count(trimmed, "\n") + 1
				item.innerW = inner
				item.expanded = c.toolsExpanded
				item.lineOffsets = buildLineOffsets(trimmed)
			}
		}
		c.items = append(c.items, item)
		c.currentText.Reset()
	}

	if hasTools {
		steps := make([]processStep, 0, len(visibleTools))
		for i := range visibleTools {
			tc := visibleTools[i]
			steps = append(steps, processStep{Tool: &tc})
		}
		c.appendProcessSteps(steps)
	}

	c.currentTools = nil
	c.resetStreamMDCache()
}

func (c *ChatView) ResetStreaming() {
	c.currentText.Reset()
	c.currentThinking.Reset()
	c.currentThinkingLines = 0
	c.currentTools = nil
	c.pendingFlush = false
	c.resetStreamMDCache()
}

func (c *ChatView) Clear() {
	c.items = nil
	c.pendingItems = nil
	c.btwIdx = -1
	c.ResetStreaming()
	c.userScrolled = false
	c.list.Reset()
	c.refresh()
}

// AddPendingItem adds a pending message placeholder that always renders
// at the bottom of the chat view, below any streaming output.
func (c *ChatView) AddPendingItem(content string) {
	c.pendingItems = append(c.pendingItems, content)
	c.userScrolled = false
	c.refresh()
}

// RemovePendingItems removes all pending message placeholders from the chat view.
func (c *ChatView) RemovePendingItems() {
	if len(c.pendingItems) == 0 {
		return
	}
	c.pendingItems = nil
	c.userScrolled = false
	c.refresh()
}

// LoadHistory loads session messages into the chat view for display when
// resuming a previous session. Tool calls are paired with their results and
// consecutive tool steps are grouped identically to live streaming turns.
func (c *ChatView) LoadHistory(sessionMsgs []session.Message) {
	// A reloaded conversation starts with no note: the live one belonged to what was on
	// screen, and it is not part of any session file.
	c.btwIdx = -1
	toolResults := make(map[string]session.Message)
	for _, msg := range sessionMsgs {
		if msg.Type == session.MessageTypeToolResult {
			toolResults[msg.ToolCallID] = msg
		}
	}

	for i, msg := range sessionMsgs {
		switch msg.Type {
		case session.MessageTypeUser:
			content := msg.Content
			if msg.DisplayContent != "" {
				content = msg.DisplayContent
			}
			c.items = append(c.items, &messageCacheItem{msg: chatMessage{
				Role: "user", Content: content,
			}})
		case session.MessageTypeAssistant:
			c.items = append(c.items, &messageCacheItem{msg: chatMessage{
				Role: "assistant", Content: msg.Content,
			}})
		case session.MessageTypeThinking:
			if nextIsToolCall(sessionMsgs, i+1) {
				c.appendProcessSteps([]processStep{{Thinking: msg.Content}})
			} else {
				c.items = append(c.items, &messageCacheItem{msg: chatMessage{
					Role: "thinking", Content: msg.Content,
				}})
			}
		case session.MessageTypeToolCall:
			argsStr := convertSessionArgsToString(msg.Args)
			result, hasResult := toolResults[msg.ToolCallID]
			tc := toolCallDisplay{
				Name:    msg.Name,
				ID:      msg.ToolCallID,
				Args:    argsStr,
				Preview: getToolArgsPreview(msg.Name, argsStr),
				Done:    hasResult,
			}
			if hasResult {
				tc.Result = agent.StripToolMarkers(result.Result)
				tc.IsError = result.IsError
			}
			if isHiddenPlanTool(tc) {
				continue
			}
			c.appendProcessSteps([]processStep{{Tool: &tc}})
		case session.MessageTypeToolResult, session.MessageTypeConfirm:
			// Tool results are rendered inline with their tool call; confirm is UI-only
		case session.MessageTypeReminder:
			// Reminders are not displayed in the chat view
		}
	}

	c.userScrolled = false
	c.refresh()
}

func nextIsToolCall(msgs []session.Message, start int) bool {
	for i := start; i < len(msgs); i++ {
		switch msgs[i].Type {
		case session.MessageTypeToolCall:
			return true
		case session.MessageTypeToolResult, session.MessageTypeConfirm, session.MessageTypeReminder:
			continue
		default:
			return false
		}
	}
	return false
}

func convertSessionArgsToString(args any) string {
	if args == nil {
		return "{}"
	}
	switch v := args.(type) {
	case string:
		return v
	default:
		data, err := json.Marshal(v)
		if err != nil {
			return "{}"
		}
		return string(data)
	}
}

func (c ChatView) Update(msg tea.Msg) (ChatView, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.MouseWheelMsg:
		var delta int
		switch msg.Button {
		case tea.MouseWheelUp:
			delta = -chatMouseScrollLines
		case tea.MouseWheelDown:
			delta = chatMouseScrollLines
		default:
			return c, nil
		}
		c.userScrolled = !c.list.ScrollByAtBottom(&c, delta)
		c.refresh()
	case tea.KeyMsg:
		s := msg.String()
		switch s {
		case "pgup":
			c.userScrolled = !c.list.ScrollByAtBottom(&c, -max(c.list.Height()/2, 1))
			c.refresh()
		case "pgdown":
			c.userScrolled = !c.list.ScrollByAtBottom(&c, max(c.list.Height()/2, 1))
			c.refresh()
		case "ctrl+u":
			c.userScrolled = !c.list.ScrollByAtBottom(&c, -chatMouseScrollLines)
			c.refresh()
		case "ctrl+d":
			c.userScrolled = !c.list.ScrollByAtBottom(&c, chatMouseScrollLines)
			c.refresh()
		case "end":
			if c.userScrolled {
				c.userScrolled = false
				c.refresh()
			}
		}
	}
	return c, nil
}

func (c ChatView) View() string {
	if c.ListLen() == 0 && c.width > 0 && c.height > 0 {
		return renderWelcome(c.welcome, c.width, c.height)
	}
	if c.height <= 0 {
		return c.content
	}
	return c.paddedContent
}

// ListItemProvider 实现

func (c *ChatView) streamHasFrozenItem() bool {
	return c.streaming && c.streamFrozenItem.Height > 0
}

func (c *ChatView) ListLen() int {
	n := len(c.items)
	if c.streamHasFrozenItem() {
		n++
	}
	if c.streamVisible() {
		n++
	}
	n += len(c.pendingItems)
	return n
}

func (c *ChatView) cachedStreamItem() ListItem {
	if !c.streamBlockDirty {
		return c.streamBlockCache
	}
	s := strings.TrimRight(c.renderStreamBlock(), "\n")
	if s == "" {
		c.streamBlockCache = ListItem{}
	} else {
		offs := buildLineOffsets(s)
		c.streamBlockCache = ListItem{
			Content:     s,
			Height:      len(offs),
			LineOffsets: offs,
		}
	}
	c.streamBlockDirty = false
	return c.streamBlockCache
}

func (c *ChatView) ListItem(idx int) ListItem {
	n := c.ListLen()
	if idx < 0 || idx >= n {
		return ListItem{}
	}
	// Normal cached items
	if idx < len(c.items) {
		s, h := c.renderItemCached(c.items[idx])
		return ListItem{Content: s, Height: h, LineOffsets: c.items[idx].lineOffsets}
	}
	cur := len(c.items)
	// Frozen streaming markdown prefix (own virtual item; zero copy on tail deltas)
	if c.streamHasFrozenItem() {
		if idx == cur {
			return c.streamFrozenItem
		}
		cur++
	}
	// Active stream tail block (cached per refresh with precomputed LineOffsets)
	if c.streamVisible() {
		if idx == cur {
			return c.cachedStreamItem()
		}
		cur++
	}
	// Pending items — always at the very bottom
	pendingIdx := idx - cur
	if pendingIdx >= 0 && pendingIdx < len(c.pendingItems) {
		inner := max(c.width-2, 1)
		s := pendingMsgStyle.Width(inner).Render(
			pendingBadgeStyle.Render("⏳ 待发送") + "  " + c.pendingItems[pendingIdx],
		)
		offs := buildLineOffsets(s)
		return ListItem{Content: s, Height: len(offs), LineOffsets: offs}
	}
	return ListItem{}
}

func (c *ChatView) ListItemHeight(idx int) int {
	if idx < len(c.items) {
		_, h := c.renderItemCached(c.items[idx])
		return h
	}
	cur := len(c.items)
	if c.streamHasFrozenItem() {
		if idx == cur {
			return c.streamFrozenItem.Height
		}
		cur++
	}
	if c.streamVisible() && idx == cur {
		return c.cachedStreamItem().Height
	}
	return c.ListItem(idx).Height
}

func (c *ChatView) streamVisible() bool {
	if !c.streaming {
		return false
	}
	if c.currentThinking.Len() > 0 {
		return true
	}
	if c.currentText.Len() > 0 {
		return true
	}
	return c.hasVisibleCurrentTools()
}

func (c *ChatView) renderItemCached(m *messageCacheItem) (string, int) {
	inner := max(c.width-2, 1)
	if m.cached != "" && m.innerW == inner && m.expanded == c.toolsExpanded {
		return m.cached, m.cachedHeight
	}
	s := strings.TrimRight(c.renderMessageContent(m.msg, inner), "\n")
	offs := buildLineOffsets(s)
	h := len(offs)
	m.cached = s
	m.cachedHeight = h
	m.innerW = inner
	m.expanded = c.toolsExpanded
	m.lineOffsets = offs
	return s, h
}

func (c *ChatView) renderMessageContent(msg chatMessage, inner int) string {
	switch msg.Role {
	case "user":
		return renderUserMessage(msg.Content, inner)
	case "assistant":
		rendered := c.renderMarkdown(msg.Content)
		return assistantMsgStyle.MaxWidth(inner).Render(rendered)
	case "thinking":
		return renderThinkingBlock(msg.Content, 4, inner)
	case "process_group":
		return renderProcessGroup(msg.ProcessSteps, c.toolsExpanded, c.spinFrame, inner)
	case "tool_calls":
		return msg.Content
	case "btw":
		return c.renderBtwBlock(msg, inner)
	case "error":
		return renderErrorBlock(msg.Content, inner)
	case "tool_confirmation":
		return renderConfirmCard(msg.Content, inner)
	case "compact_done":
		return compactDoneStyle.Width(inner).Render("◈ " + msg.Content)
	case "oneoff_note":
		return oneoffNoteStyle.Width(inner).Render("↳ " + msg.Content)
	default:
		return msg.Content
	}
}

// renderBtwBlock draws a /btw note as a railed block: a header naming the question, one dim
// line per tool it used, then the answer. The rail is what makes it read as an aside — the
// block shares the timeline but not the density of a turn, and it has no footer (no cost, no
// turn, no rewind) because none of those belong to a question answered on the side.
func (c *ChatView) renderBtwBlock(msg chatMessage, inner int) string {
	rail := btwRailStyle.Render("│")
	var b strings.Builder

	header := btwHeaderStyle.Render("旁注")
	if msg.BtwRunning {
		header += dimStyle.Render(" · 回答中…")
	}
	if q := strings.TrimSpace(msg.BtwQuestion); q != "" {
		header += "  " + btwQuestionStyle.Render(q)
	}
	b.WriteString(" " + rail + " " + header)

	for _, line := range msg.BtwTools {
		b.WriteString("\n " + rail + " " + dimStyle.Render("· "+line))
	}

	if msg.Content != "" {
		b.WriteString("\n " + rail)
		for _, line := range strings.Split(c.renderMarkdown(msg.Content), "\n") {
			if strings.TrimSpace(line) == "" {
				b.WriteString("\n " + rail)
				continue
			}
			b.WriteString("\n " + rail + " " + line)
		}
	}
	if msg.BtwError != "" {
		b.WriteString("\n " + rail + " " + errorBlockStyle.Render("✗ "+msg.BtwError))
	}
	return b.String()
}

func renderUserMessage(content string, inner int) string {
	boxW := max(inner, 10)
	textW := max(boxW-5, 10)
	wrapped := wordWrap(content, textW)
	lines := strings.Split(wrapped, "\n")
	var b strings.Builder
	for i, line := range lines {
		if i > 0 {
			b.WriteByte('\n')
		}
		if i == 0 {
			b.WriteString(userPromptGlyphStyle.Render("❯") + " " + line)
		} else {
			b.WriteString("  " + line)
		}
	}
	return " " + strings.ReplaceAll(userMsgStyle.Width(boxW-1).Render(b.String()), "\n", "\n ")
}

func renderErrorBlock(content string, inner int) string {
	boxW := max(inner, 10)
	body := boldStyle.Render("✗ Error") + "  " + content
	return " " + strings.ReplaceAll(errorBlockStyle.Width(boxW-1).Render(body), "\n", "\n ")
}

func (c *ChatView) renderStreamBlock() string {
	inner := max(c.width-2, 1)
	var b strings.Builder
	// Only render thinking inside the active block if no frozen text has been
	// promoted yet; once text starts freezing, flush thinking into items first
	// (see updateStreamFrozen) so chronological order stays exact.
	if c.currentThinking.Len() > 0 {
		b.WriteString(renderThinkingBlockWithCount(c.currentThinking.String(), c.currentThinkingLines, 4, inner))
	}
	if c.currentText.Len() > 0 {
		if tail := c.renderStreamTail(c.currentText.String()); tail != "" {
			if b.Len() > 0 {
				b.WriteString("\n\n")
			}
			b.WriteString(tail)
		}
	}
	for _, tc := range c.currentTools {
		if isHiddenPlanTool(tc) {
			continue
		}
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		b.WriteString(renderToolCallLine(tc, "  ", c.spinFrame, inner))
	}
	return b.String()
}

func (c *ChatView) assembleStreamMD() string {
	frozen := c.streamFrozenBuf.String()
	if frozen == "" {
		return c.streamTailStyled
	}
	if c.streamTailStyled == "" {
		return frozen
	}
	return frozen + "\n\n" + c.streamTailStyled
}

// promoteFrozenMarkdown advances streamFrozenBuf whenever completed top-level
// markdown blocks exist in currentText[streamFrozenRawLen : lastNL+1].
// Must be called BEFORE ScrollList queries ListLen/ListItemHeight so the
// virtual frozen item is already up to date.
func (c *ChatView) promoteFrozenMarkdown() {
	if !c.streaming || c.currentText.Len() == 0 {
		return
	}
	text := c.currentText.String()
	lastNL := strings.LastIndexByte(text, '\n')
	if lastNL < 0 {
		return
	}
	completeLen := lastNL + 1
	if completeLen == c.streamTailRawLen {
		return
	}

	active := text[c.streamFrozenRawLen:completeLen]
	if cut := findSafeMarkdownCut(active); cut > 0 {
		// Commit any preceding thinking block into c.items so it stays ABOVE
		// streamFrozenItem in chronological order.
		if c.currentThinking.Len() > 0 {
			c.items = append(c.items, &messageCacheItem{msg: chatMessage{
				Role:    "thinking",
				Content: c.currentThinking.String(),
			}})
			c.currentThinking.Reset()
			c.currentThinkingLines = 0
		}
		frozenChunk := strings.TrimSpace(active[:cut])
		if frozenChunk != "" {
			rendered := c.renderMarkdown(frozenChunk)
			if rendered == "" {
				rendered = frozenChunk
			}
			styled := assistantMsgStyle.Render(rendered)
			if c.streamFrozenBuf.Len() > 0 {
				c.streamFrozenBuf.WriteString("\n\n")
			}
			c.streamFrozenBuf.WriteString(styled)
			s := c.streamFrozenBuf.String()
			offs := buildLineOffsets(s)
			c.streamFrozenItem = ListItem{
				Content:     s,
				Height:      len(offs),
				LineOffsets: offs,
			}
		}
		c.streamFrozenRawLen += cut
		active = text[c.streamFrozenRawLen:completeLen]
	}

	if strings.TrimSpace(active) == "" {
		c.streamTailStyled = ""
	} else {
		src := closeUnfinishedFence(active)
		rendered := c.renderMarkdown(src)
		if rendered == "" {
			rendered = active
		}
		c.streamTailStyled = assistantMsgStyle.Render(rendered)
	}
	c.streamTailRawLen = completeLen
}

// renderStreamTail returns ONLY the active (unfrozen) markdown tail + in-progress
// line. Frozen blocks live in streamFrozenItem, so per-delta rendering never
// copies or scans the already-frozen prefix.
func (c *ChatView) renderStreamTail(text string) string {
	lastNL := strings.LastIndexByte(text, '\n')
	if lastNL < 0 {
		return assistantMsgStyle.Render(text)
	}
	inProgress := text[lastNL+1:]
	if inProgress == "" {
		return c.streamTailStyled
	}
	if c.streamTailStyled == "" {
		return "  " + inProgress
	}
	return c.streamTailStyled + "\n  " + inProgress
}

// findSafeMarkdownCut scans a chunk of complete markdown lines (ending with '\n')
// and returns the byte offset of the last safe top-level block boundary (a blank
// line outside fenced code blocks followed by a non-indented line). Returns 0 if
// no safe cut point exists yet.
func findSafeMarkdownCut(s string) int {
	inFence := false
	fenceChar := byte(0)
	hasContent := false
	lastSafe := 0

	pos := 0
	for pos < len(s) {
		nl := strings.IndexByte(s[pos:], '\n')
		if nl < 0 {
			break
		}
		line := s[pos : pos+nl]
		lineEnd := pos + nl + 1
		trimmed := strings.TrimSpace(line)

		if len(trimmed) >= 3 && (strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~")) {
			ch := trimmed[0]
			if !inFence {
				inFence = true
				fenceChar = ch
			} else if ch == fenceChar {
				inFence = false
				fenceChar = 0
			}
			hasContent = true
		} else if trimmed == "" {
			if !inFence && hasContent && lineEnd < len(s) {
				// Peek at the next line: do not split before an indented continuation
				// (e.g. multi-paragraph list items or indented code blocks).
				nextByte := s[lineEnd]
				if nextByte != ' ' && nextByte != '\t' && nextByte != '\n' {
					lastSafe = lineEnd
				}
			}
		} else {
			hasContent = true
		}
		pos = lineEnd
	}
	return lastSafe
}

// closeUnfinishedFence appends a synthetic closing ``` fence if markdown text
// currently has an odd number of fenced code delimiters, keeping glamour's
// streaming output clean while a code block is still arriving.
func closeUnfinishedFence(s string) string {
	fences := 0
	for line := range strings.SplitSeq(s, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			fences++
		}
	}
	if fences%2 == 1 {
		return s + "\n```\n"
	}
	return s
}

func (c *ChatView) invalidateAllCaches() {
	for _, it := range c.items {
		if it != nil {
			it.clearCache()
		}
	}
	c.resetStreamMDCache()
}

func (c *ChatView) refresh() {
	c.promoteFrozenMarkdown()
	if !c.userScrolled {
		c.list.ScrollToBottom(c)
	}
	c.content = c.list.Render(c)
	c.paddedContent = padContentToHeight(c.content, c.height)
}

func padContentToHeight(content string, height int) string {
	if height <= 0 {
		return content
	}
	lines := 0
	if content != "" {
		lines = strings.Count(content, "\n") + 1
	}
	if lines >= height {
		return content
	}
	var b strings.Builder
	b.Grow(len(content) + height - lines)
	b.WriteString(content)
	for range height - lines {
		b.WriteByte('\n')
	}
	return b.String()
}

func (c *ChatView) renderMarkdown(text string) string {
	if c.mdRenderer == nil || text == "" {
		return text
	}
	rendered, err := c.mdRenderer.Render(text)
	if err != nil {
		return text
	}
	return strings.TrimRight(rendered, "\n")
}

// formatToolCallSummary renders a tool call count map as a compact string
// like "ReadFile(3), Grep(2), Bash(1)". Names are sorted alphabetically.
func formatToolCallSummary(tc map[string]int) string {
	if len(tc) == 0 {
		return ""
	}
	names := make([]string, 0, len(tc))
	for name := range tc {
		names = append(names, name)
	}
	sort.Strings(names)
	var b strings.Builder
	for i, name := range names {
		if i > 0 {
			b.WriteString(", ")
		}
		count := tc[name]
		if count > 1 {
			fmt.Fprintf(&b, "%s(%d)", name, count)
		} else {
			b.WriteString(name)
		}
	}
	return b.String()
}

func getToolArgsPreview(name, argsJSON string) string {
	summary := tools.ToolArgsSummary(name, argsJSON)
	switch name {
	case tools.ToolNameBash, tools.ToolNameWebSearch:
		return strutil.TruncateFitted(summary, 60)
	case tools.ToolNameWebFetch:
		return "WebFetch: " + strutil.TruncateFitted(summary, 60)
	case tools.ToolNameSubAgent:
		return strutil.TruncateFitted(summary, 60)
	}
	return summary
}

// renderConfirmCard wraps a confirmation title + diff/details inside a clean
// rounded card with full-width tinted +/- diff rows.
func renderConfirmCard(content string, inner int) string {
	cardW := max(inner-2, 24)
	bodyW := max(cardW-4, 16)

	title, body, hasBody := strings.Cut(content, "\n")
	var b strings.Builder
	b.WriteString(confirmCardTitleStyle.Render("⚠ " + strings.TrimSpace(title)))
	if hasBody && strings.TrimSpace(body) != "" {
		b.WriteByte('\n')
		b.WriteString(dividerRuleStyle.Render(strings.Repeat("─", bodyW)))
		b.WriteByte('\n')
		b.WriteString(renderDiffWithHighlight(body, bodyW))
	}

	rendered := toolConfirmStyle.Width(cardW).Render(strings.TrimRight(b.String(), "\n"))
	return " " + strings.ReplaceAll(rendered, "\n", "\n ")
}

// renderDiffWithHighlight renders diff content with full-row background tinting
// for added (+), deleted (-), and hunk header (@@) lines.
func renderDiffWithHighlight(content string, width int) string {
	lines := strings.Split(content, "\n")
	var b strings.Builder
	rowW := max(width, 16)

	for i, line := range lines {
		if i > 0 {
			b.WriteByte('\n')
		}
		if len(line) == 0 {
			continue
		}
		clipped := strutil.TruncateFitted(line, rowW)
		switch {
		case strings.HasPrefix(line, "--- ") || strings.HasPrefix(line, "+++ "):
			b.WriteString(diffHeaderStyle.Width(rowW).Render(clipped))
		case line[0] == '-':
			b.WriteString(diffDeletedStyle.Width(rowW).Render(clipped))
		case line[0] == '+':
			b.WriteString(diffAddedStyle.Width(rowW).Render(clipped))
		case line[0] == '@':
			b.WriteString(diffHeaderStyle.Width(rowW).Render(clipped))
		default:
			b.WriteString(diffContextStyle.Render(clipped))
		}
	}
	return b.String()
}

// renderToolDuration renders tool execution duration with sub-agent stats when available.
func renderToolDuration(tc toolCallDisplay) string {
	if tc.IsSubagent && tc.IterCount > 0 {
		return dimStyle.Render(fmt.Sprintf(" %d iters, %s", tc.IterCount, formatDuration(tc.Duration)))
	}
	if tc.Duration > 0 {
		return dimStyle.Render(" " + formatDuration(tc.Duration))
	}
	return ""
}

// formatDuration formats a time.Duration as a concise human-readable string.
func formatDuration(d time.Duration) string {
	if d < time.Microsecond {
		return "(<1µs)"
	}
	if d < time.Millisecond {
		return fmt.Sprintf("(%dµs)", d.Microseconds())
	}
	if d < time.Second {
		return fmt.Sprintf("(%.0fms)", float64(d.Microseconds())/1000)
	}
	if d < time.Minute {
		return fmt.Sprintf("(%.1fs)", d.Seconds())
	}
	minutes := int(d.Minutes())
	seconds := d.Seconds() - float64(minutes*60)
	return fmt.Sprintf("(%dm%.0fs)", minutes, seconds)
}
