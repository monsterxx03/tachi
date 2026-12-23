package llm

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/monsterxx03/tachi/pkg/logger"
)

// DeepSeek models occasionally emit their native tool-call markup
// (<｜DSML｜ calls> ... </｜DSML｜ calls>) inside reasoning_content (or content)
// instead of closing </think> so the serving engine's tool parser can extract
// structured tool_calls. When that happens, the upstream returns empty
// tool_calls and finish_reason="stop", halting the agent loop and leaving the
// raw DSML tags in conversation history where subsequent turns mimic them.
//
// This file detects and parses trailing DSML tool-call blocks on DeepSeek
// requests that offer tools, converting them into normal ToolCalls and
// stripping the raw markup from thinking/content.
const (
	dsmlMarker      = "<｜DSML｜"
	dsmlCloseMarker = "</｜DSML｜"

	dsmlTagCalls         = "calls>"
	dsmlTagFunctionCalls = "function_calls>"
	dsmlTagInvoke        = "invoke"
	dsmlTagParameter     = "parameter"

	dsmlFinishReasonToolCalls = "tool_calls"
	dsmlFinishReasonLength    = "length"
	dsmlFinishReasonMaxTokens = "max_tokens"

	dsmlCallIDRandBytes = 4

	// dsmlMaxCaptureBytes bounds how much an unclosed DSML candidate may buffer
	// before capture is aborted and flushed verbatim.
	dsmlMaxCaptureBytes = 1 << 20 // 1 MiB

	// Structured reasons logged when DSML recovery fails or is skipped.
	dsmlReasonNoAllowedTools  = "no_allowed_tools"
	dsmlReasonInvalidOpen     = "invalid_open_tag"
	dsmlReasonUnclosedBlock   = "unclosed_block"
	dsmlReasonTrailingText    = "trailing_text"
	dsmlReasonNoInvokes       = "no_invokes"
	dsmlReasonMalformedInvoke = "malformed_invoke"
	dsmlReasonUnknownTool     = "unknown_tool"
	dsmlReasonMalformedParam  = "malformed_parameter"
	dsmlReasonUnclosedParam   = "unclosed_parameter"
	dsmlReasonInvalidJSON     = "invalid_json_param"
	dsmlReasonMarshalArgs     = "marshal_args"
	dsmlReasonTruncated       = "truncated"
	dsmlReasonCaptureLimit    = "capture_limit_exceeded"
)

func allowedToolSet(tools []Tool) map[string]bool {
	allowed := make(map[string]bool, len(tools))
	for _, t := range tools {
		if t.Name != "" {
			allowed[t.Name] = true
		}
	}
	return allowed
}

func isTruncatedFinishReason(reason string) bool {
	return reason == dsmlFinishReasonLength || reason == dsmlFinishReasonMaxTokens
}

func newDSMLCallIDPrefix() string {
	var b [dsmlCallIDRandBytes]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "call_dsml"
	}
	return "call_dsml_" + hex.EncodeToString(b[:])
}

// skipASCIISpace advances past spaces and tabs (within a tag header).
func skipASCIISpace(s string) string {
	return strings.TrimLeft(s, " \t")
}

// skipWhitespace advances past spaces, tabs, and line breaks.
func skipWhitespace(s string) string {
	return strings.TrimLeft(s, " \t\r\n")
}

// consumeDSMLCallsOpen consumes `<｜DSML｜ calls>` or `<｜DSML｜function_calls>`
// at the start of s and returns the remaining string.
func consumeDSMLCallsOpen(s string) (string, bool) {
	if !strings.HasPrefix(s, dsmlMarker) {
		return "", false
	}
	rest := skipASCIISpace(s[len(dsmlMarker):])
	if after, ok := strings.CutPrefix(rest, dsmlTagCalls); ok {
		return after, true
	}
	if after, ok := strings.CutPrefix(rest, dsmlTagFunctionCalls); ok {
		return after, true
	}
	return "", false
}

// consumeDSMLCallsClose consumes `</｜DSML｜ calls>` or `</｜DSML｜function_calls>`
// at the start of s and returns the remaining string.
func consumeDSMLCallsClose(s string) (string, bool) {
	if !strings.HasPrefix(s, dsmlCloseMarker) {
		return "", false
	}
	rest := skipASCIISpace(s[len(dsmlCloseMarker):])
	if after, ok := strings.CutPrefix(rest, dsmlTagCalls); ok {
		return after, true
	}
	if after, ok := strings.CutPrefix(rest, dsmlTagFunctionCalls); ok {
		return after, true
	}
	return "", false
}

// consumeDSMLTagClose consumes `</｜DSML｜ <tag>>` at the start of s.
func consumeDSMLTagClose(s, tag string) (string, bool) {
	if !strings.HasPrefix(s, dsmlCloseMarker) {
		return "", false
	}
	rest := skipASCIISpace(s[len(dsmlCloseMarker):])
	if after, ok := strings.CutPrefix(rest, tag+">"); ok {
		return after, true
	}
	return "", false
}

// findDSMLTagClose finds the first `</｜DSML｜ <tag>>` in s and returns its
// start and end byte offsets.
func findDSMLTagClose(s, tag string) (start, end int, ok bool) {
	offset := 0
	for {
		idx := strings.Index(s[offset:], dsmlCloseMarker)
		if idx < 0 {
			return 0, 0, false
		}
		pos := offset + idx
		if after, matched := consumeDSMLTagClose(s[pos:], tag); matched {
			return pos, len(s) - len(after), true
		}
		offset = pos + len(dsmlCloseMarker)
	}
}

// scanDSMLCallsClose scans s[from:] for `</｜DSML｜ calls>` or
// `</｜DSML｜function_calls>`. When found, closeEnd is the byte offset right
// after the closing `>`. When not found, nextFrom is the earliest byte offset
// in s that could still begin a closing tag once more bytes arrive, keeping
// repeated streaming scans strictly O(n).
func scanDSMLCallsClose(s string, from int) (closeEnd, nextFrom int, found bool) {
	offset := from
	for {
		idx := strings.Index(s[offset:], dsmlCloseMarker)
		if idx < 0 {
			tail := len(s) - len(dsmlCloseMarker) + 1
			if tail < offset {
				tail = offset
			}
			return 0, tail, false
		}
		pos := offset + idx
		rest := skipASCIISpace(s[pos+len(dsmlCloseMarker):])
		if strings.HasPrefix(rest, dsmlTagCalls) {
			end := len(s) - len(rest) + len(dsmlTagCalls)
			return end, end, true
		}
		if strings.HasPrefix(rest, dsmlTagFunctionCalls) {
			end := len(s) - len(rest) + len(dsmlTagFunctionCalls)
			return end, end, true
		}
		if strings.HasPrefix(dsmlTagCalls, rest) || strings.HasPrefix(dsmlTagFunctionCalls, rest) {
			// Incomplete closing tag at the end of s (e.g. `</｜DSML｜ cal`);
			// resume from pos when the next chunk arrives.
			return 0, pos, false
		}
		offset = pos + len(dsmlCloseMarker)
	}
}

// parseDSMLAttrs parses `key="value"` attributes from a DSML tag header.
// Only simple double-quoted attributes are accepted; any trailing garbage fails.
func parseDSMLAttrs(header string) (map[string]string, bool) {
	attrs := make(map[string]string, 2)
	s := skipASCIISpace(header)
	for s != "" {
		eq := strings.IndexByte(s, '=')
		if eq <= 0 {
			return nil, false
		}
		key := strings.TrimSpace(s[:eq])
		if key == "" {
			return nil, false
		}
		s = s[eq+1:]
		if !strings.HasPrefix(s, `"`) {
			return nil, false
		}
		s = s[1:]
		closeQuote := strings.IndexByte(s, '"')
		if closeQuote < 0 {
			return nil, false
		}
		attrs[key] = s[:closeQuote]
		s = skipASCIISpace(s[closeQuote+1:])
	}
	return attrs, true
}

func marshalArgsNoEscape(args map[string]any) (string, bool) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(args); err != nil {
		return "", false
	}
	return strings.TrimSuffix(buf.String(), "\n"), true
}

// parseDSMLToolCalls parses a complete `<｜DSML｜ calls>...</｜DSML｜ calls>`
// block into ToolCalls. On failure it returns a machine-readable reason for
// diagnostics logging.
func parseDSMLToolCalls(raw string, allowed map[string]bool) ([]ToolCall, string, bool) {
	if len(allowed) == 0 {
		return nil, dsmlReasonNoAllowedTools, false
	}
	s, ok := consumeDSMLCallsOpen(strings.TrimSpace(raw))
	if !ok {
		return nil, dsmlReasonInvalidOpen, false
	}

	idPrefix := newDSMLCallIDPrefix()
	var calls []ToolCall

	for {
		s = skipWhitespace(s)
		if s == "" {
			return nil, dsmlReasonUnclosedBlock, false
		}
		if after, closed := consumeDSMLCallsClose(s); closed {
			if strings.TrimSpace(after) != "" {
				return nil, dsmlReasonTrailingText, false
			}
			if len(calls) == 0 {
				return nil, dsmlReasonNoInvokes, false
			}
			return calls, "", true
		}

		// Parse `<｜DSML｜ invoke name="...">`
		if !strings.HasPrefix(s, dsmlMarker) {
			return nil, dsmlReasonMalformedInvoke, false
		}
		rest := skipASCIISpace(s[len(dsmlMarker):])
		afterKw, hasKw := strings.CutPrefix(rest, dsmlTagInvoke)
		if !hasKw || (len(afterKw) > 0 && afterKw[0] != ' ' && afterKw[0] != '\t') {
			return nil, dsmlReasonMalformedInvoke, false
		}
		gt := strings.IndexByte(afterKw, '>')
		if gt < 0 {
			return nil, dsmlReasonMalformedInvoke, false
		}
		attrs, attrsOK := parseDSMLAttrs(afterKw[:gt])
		if !attrsOK {
			return nil, dsmlReasonMalformedInvoke, false
		}
		toolName := attrs["name"]
		if toolName == "" {
			return nil, dsmlReasonMalformedInvoke, false
		}
		if !allowed[toolName] {
			return nil, dsmlReasonUnknownTool, false
		}
		s = afterKw[gt+1:]

		args := make(map[string]any)
		for {
			s = skipWhitespace(s)
			if s == "" {
				return nil, dsmlReasonUnclosedBlock, false
			}
			if after, closed := consumeDSMLTagClose(s, dsmlTagInvoke); closed {
				s = after
				break
			}
			// Parse `<｜DSML｜ parameter name="..." string="true|false">`
			if !strings.HasPrefix(s, dsmlMarker) {
				return nil, dsmlReasonMalformedParam, false
			}
			pRest := skipASCIISpace(s[len(dsmlMarker):])
			afterParam, hasParam := strings.CutPrefix(pRest, dsmlTagParameter)
			if !hasParam || (len(afterParam) > 0 && afterParam[0] != ' ' && afterParam[0] != '\t') {
				return nil, dsmlReasonMalformedParam, false
			}
			pgt := strings.IndexByte(afterParam, '>')
			if pgt < 0 {
				return nil, dsmlReasonMalformedParam, false
			}
			pAttrs, pAttrsOK := parseDSMLAttrs(afterParam[:pgt])
			if !pAttrsOK {
				return nil, dsmlReasonMalformedParam, false
			}
			pName := pAttrs["name"]
			if pName == "" {
				return nil, dsmlReasonMalformedParam, false
			}
			isString := true
			if strAttr, hasStr := pAttrs["string"]; hasStr {
				switch strAttr {
				case "true":
					isString = true
				case "false":
					isString = false
				default:
					return nil, dsmlReasonMalformedParam, false
				}
			}
			s = afterParam[pgt+1:]

			closeStart, closeEnd, foundClose := findDSMLTagClose(s, dsmlTagParameter)
			if !foundClose {
				return nil, dsmlReasonUnclosedParam, false
			}
			val := s[:closeStart]
			s = s[closeEnd:]

			if isString {
				// DeepSeek writes string="true" values flush against the tags
				// (>value</｜DSML｜ parameter>) with no decorative padding;
				// preserve leading indentation (EditFile old_string/new_string)
				// and trailing newlines (WriteFile content) verbatim.
				args[pName] = val
			} else {
				// JSON literals allow surrounding whitespace; trim before validation.
				trimmed := strings.TrimSpace(val)
				if trimmed == "" || !json.Valid([]byte(trimmed)) {
					return nil, dsmlReasonInvalidJSON, false
				}
				args[pName] = json.RawMessage(trimmed)
			}
		}

		argsJSON, marshalOK := marshalArgsNoEscape(args)
		if !marshalOK {
			return nil, dsmlReasonMarshalArgs, false
		}
		calls = append(calls, ToolCall{
			ID:   fmt.Sprintf("%s_%d", idPrefix, len(calls)),
			Type: "function",
			Function: ToolCallFunction{
				Name:      toolName,
				Arguments: argsJSON,
			},
		})
	}
}

// splitDSMLCandidate locates the last `<｜DSML｜ calls>` or
// `<｜DSML｜function_calls>` opening tag in s so earlier quoted references in
// prose do not mask a real trailing block.
func splitDSMLCandidate(s string) (prefix, candidate string, found bool) {
	if !strings.Contains(s, dsmlMarker) {
		return s, "", false
	}
	lastOpen := -1
	offset := 0
	for {
		idx := strings.Index(s[offset:], dsmlMarker)
		if idx < 0 {
			break
		}
		pos := offset + idx
		if _, isOpen := consumeDSMLCallsOpen(s[pos:]); isOpen {
			lastOpen = pos
		}
		offset = pos + len(dsmlMarker)
	}
	if lastOpen < 0 {
		return s, "", false
	}
	return s[:lastOpen], s[lastOpen:], true
}

// pickDSMLRecovery applies one shared priority, deduplication, and warning
// policy to both non-streaming CreateChat responses and streaming Finish.
//
// Content takes priority over Reasoning when both carry a valid DSML block; if
// both parse cleanly, both DSML blocks are stripped so the duplicate never
// leaks into history. If one side recovers and the sibling side carries an
// unrecoverable DSML candidate, the sibling text is kept verbatim and a warning
// is logged so the leak remains visible in logs.
func pickDSMLRecovery(
	ctx context.Context,
	contentRaw, reasoningRaw string,
	allowed map[string]bool,
) (recovered []ToolCall, source, newContent, newReasoning string, ok bool) {
	newContent = contentRaw
	newReasoning = reasoningRaw

	contentPrefix, contentCand, hasContentCand := splitDSMLCandidate(contentRaw)
	reasoningPrefix, reasoningCand, hasReasoningCand := splitDSMLCandidate(reasoningRaw)

	var contentCalls, reasoningCalls []ToolCall
	var contentReason, reasoningReason string
	var contentOK, reasoningOK bool
	if hasContentCand {
		contentCalls, contentReason, contentOK = parseDSMLToolCalls(contentCand, allowed)
	}
	if hasReasoningCand {
		reasoningCalls, reasoningReason, reasoningOK = parseDSMLToolCalls(reasoningCand, allowed)
	}

	switch {
	case contentOK:
		recovered = contentCalls
		source = "content"
		newContent = strings.TrimRight(contentPrefix, " \t\r\n")
		if reasoningOK {
			newReasoning = strings.TrimRight(reasoningPrefix, " \t\r\n")
		} else if hasReasoningCand {
			logger.FromContext(ctx).Warn(ctx, "openai: unrecoverable DSML block left in stream",
				"source", "reasoning", "recoveredFrom", "content", "reason", reasoningReason)
		}
		return recovered, source, newContent, newReasoning, true

	case reasoningOK:
		recovered = reasoningCalls
		source = "reasoning"
		newReasoning = strings.TrimRight(reasoningPrefix, " \t\r\n")
		if hasContentCand {
			logger.FromContext(ctx).Warn(ctx, "openai: unrecoverable DSML block left in stream",
				"source", "content", "recoveredFrom", "reasoning", "reason", contentReason)
		}
		return recovered, source, newContent, newReasoning, true

	default:
		if hasContentCand {
			logger.FromContext(ctx).Warn(ctx, "openai: DSML recovery failed",
				"source", "content", "reason", contentReason, "bytes", len(contentCand))
		}
		if hasReasoningCand {
			logger.FromContext(ctx).Warn(ctx, "openai: DSML recovery failed",
				"source", "reasoning", "reason", reasoningReason, "bytes", len(reasoningCand))
		}
		return nil, "", contentRaw, reasoningRaw, false
	}
}

// recoverDSMLFromResponse checks a non-streaming DeepSeek Response for leaked
// DSML tool calls in Content or Reasoning when no structured ToolCalls arrived.
func recoverDSMLFromResponse(ctx context.Context, resp *Response, tools []Tool) {
	if resp == nil || len(tools) == 0 || len(resp.ToolCalls) > 0 {
		return
	}
	if isTruncatedFinishReason(resp.FinishReason) {
		if _, _, found := splitDSMLCandidate(resp.Content); found {
			logger.FromContext(ctx).Warn(ctx, "openai: DSML recovery skipped",
				"source", "content", "reason", dsmlReasonTruncated, "finishReason", resp.FinishReason)
		}
		if _, _, found := splitDSMLCandidate(resp.Reasoning); found {
			logger.FromContext(ctx).Warn(ctx, "openai: DSML recovery skipped",
				"source", "reasoning", "reason", dsmlReasonTruncated, "finishReason", resp.FinishReason)
		}
		return
	}
	recovered, source, newContent, newReasoning, ok := pickDSMLRecovery(
		ctx, resp.Content, resp.Reasoning, allowedToolSet(tools),
	)
	if !ok {
		return
	}

	resp.Content = newContent
	resp.Reasoning = newReasoning
	resp.ToolCalls = recovered
	resp.FinishReason = dsmlFinishReasonToolCalls
	logger.FromContext(ctx).Warn(ctx, "openai: recovered tool calls from leaked DSML block",
		"source", source, "count", len(recovered), "firstTool", recovered[0].Function.Name)
}

// suffixPrefixLen returns the length of the longest non-empty suffix of s that
// is a strict prefix of marker.
func suffixPrefixLen(s, marker string) int {
	maxLen := len(marker) - 1
	if len(s) < maxLen {
		maxLen = len(s)
	}
	for n := maxLen; n > 0; n-- {
		if strings.HasSuffix(s, marker[:n]) {
			return n
		}
	}
	return 0
}

type dsmlOpenState int

const (
	dsmlOpenPending dsmlOpenState = iota // still matches a prefix of `<｜DSML｜ calls>` / `<｜DSML｜function_calls>`
	dsmlOpenMatched                      // complete opening tag matched
	dsmlOpenInvalid                      // cannot be a DSML calls block
)

func classifyDSMLOpen(captured string) (state dsmlOpenState, openEnd int) {
	if !strings.HasPrefix(captured, dsmlMarker) {
		return dsmlOpenInvalid, 0
	}
	rest := skipASCIISpace(captured[len(dsmlMarker):])
	if strings.HasPrefix(rest, dsmlTagCalls) {
		return dsmlOpenMatched, len(captured) - len(rest) + len(dsmlTagCalls)
	}
	if strings.HasPrefix(rest, dsmlTagFunctionCalls) {
		return dsmlOpenMatched, len(captured) - len(rest) + len(dsmlTagFunctionCalls)
	}
	if strings.HasPrefix(dsmlTagCalls, rest) || strings.HasPrefix(dsmlTagFunctionCalls, rest) {
		return dsmlOpenPending, 0
	}
	return dsmlOpenInvalid, 0
}

type dsmlChannel struct {
	eventType    string
	maxCapture   int // 0 defaults to dsmlMaxCaptureBytes
	hold         strings.Builder
	captured     strings.Builder
	capturing    bool
	openMatched  bool
	openEnd      int
	closeScanned int // byte offset in captured already scanned for dsmlCloseMarker
	closeEnd     int // byte offset right after `</｜DSML｜ calls>` once found
}

func (c *dsmlChannel) captureLimit() int {
	if c.maxCapture > 0 {
		return c.maxCapture
	}
	return dsmlMaxCaptureBytes
}

func (c *dsmlChannel) resetCapture() {
	c.captured.Reset()
	c.capturing = false
	c.openMatched = false
	c.openEnd = 0
	c.closeScanned = 0
	c.closeEnd = 0
}

func (c *dsmlChannel) emit(text string, ch chan<- StreamEvent) {
	if text == "" {
		return
	}
	if c.eventType == StreamEventThinkingDelta {
		ch <- StreamEvent{Type: StreamEventThinkingDelta, ThinkingDelta: text}
	} else {
		ch <- StreamEvent{Type: StreamEventTextDelta, TextDelta: text}
	}
}

func (c *dsmlChannel) flushAll(ch chan<- StreamEvent) {
	if c.hold.Len() > 0 {
		c.emit(c.hold.String(), ch)
		c.hold.Reset()
	}
	if c.captured.Len() > 0 {
		c.emit(c.captured.String(), ch)
	}
	c.resetCapture()
}

func (c *dsmlChannel) feed(delta string, ch chan<- StreamEvent) (abortedBytes int) {
	pending := delta
	for pending != "" {
		if c.capturing {
			c.captured.WriteString(pending)
			pending = ""

			if c.captured.Len() > c.captureLimit() {
				// Unclosed block grew beyond the capture cap: flush verbatim
				// and return to normal streaming to keep memory and CPU bounded.
				abortedBytes = c.captured.Len()
				c.emit(c.captured.String(), ch)
				c.resetCapture()
				continue
			}

			s := c.captured.String()
			if !c.openMatched {
				state, openEnd := classifyDSMLOpen(s)
				switch state {
				case dsmlOpenInvalid:
					// False alarm (e.g. `<｜DSML｜` discussed in prose): emit
					// the marker verbatim and resume scanning the remainder.
					c.emit(dsmlMarker, ch)
					c.resetCapture()
					pending = s[len(dsmlMarker):]
					continue
				case dsmlOpenPending:
					continue
				case dsmlOpenMatched:
					c.openMatched = true
					c.openEnd = openEnd
					c.closeScanned = openEnd
				}
			}

			if c.closeEnd == 0 {
				// Scan incrementally from the previous frontier so total work
				// stays O(n) even on large unclosed blocks.
				closeEnd, nextFrom, closed := scanDSMLCallsClose(s, c.closeScanned)
				c.closeScanned = nextFrom
				if closed {
					c.closeEnd = closeEnd
				}
			}

			if c.closeEnd > 0 && strings.TrimSpace(s[c.closeEnd:]) != "" {
				// Non-whitespace prose follows the closing tag, so this was a
				// quoted example rather than an end-of-turn tool call.
				c.emit(s[:c.closeEnd], ch)
				tail := s[c.closeEnd:]
				c.resetCapture()
				pending = tail
			}
			continue
		}

		buf := pending
		pending = ""
		if c.hold.Len() > 0 {
			buf = c.hold.String() + buf
			c.hold.Reset()
		}

		if idx := strings.Index(buf, dsmlMarker); idx >= 0 {
			c.emit(buf[:idx], ch)
			c.resetCapture()
			c.capturing = true
			c.captured.WriteString(dsmlMarker)
			pending = buf[idx+len(dsmlMarker):]
			if pending == "" {
				return abortedBytes
			}
			continue
		}

		keep := suffixPrefixLen(buf, dsmlMarker)
		if keep > 0 {
			c.emit(buf[:len(buf)-keep], ch)
			c.hold.WriteString(buf[len(buf)-keep:])
		} else {
			c.emit(buf, ch)
		}
	}
	return abortedBytes
}

// dsmlStreamFilter intercepts leaked DeepSeek DSML tool-call blocks on an
// OpenAI-compatible stream, holding them back from thinking/text deltas and
// converting them into structured ToolCalls at stream end.
type dsmlStreamFilter struct {
	allowed               map[string]bool
	thinking              dsmlChannel
	text                  dsmlChannel
	sawStructuredToolCall bool
	deferredFinish        bool
}

func newDSMLStreamFilter(tools []Tool) *dsmlStreamFilter {
	return &dsmlStreamFilter{
		allowed:  allowedToolSet(tools),
		thinking: dsmlChannel{eventType: StreamEventThinkingDelta},
		text:     dsmlChannel{eventType: StreamEventTextDelta},
	}
}

func (f *dsmlStreamFilter) FeedThinking(ctx context.Context, delta string, ch chan<- StreamEvent) {
	if f.sawStructuredToolCall {
		f.thinking.emit(delta, ch)
		return
	}
	if n := f.thinking.feed(delta, ch); n > 0 {
		logger.FromContext(ctx).Warn(ctx, "openai: DSML recovery aborted",
			"source", "reasoning", "reason", dsmlReasonCaptureLimit, "bytes", n)
	}
}

func (f *dsmlStreamFilter) FeedText(ctx context.Context, delta string, ch chan<- StreamEvent) {
	if f.sawStructuredToolCall {
		f.text.emit(delta, ch)
		return
	}
	if n := f.text.feed(delta, ch); n > 0 {
		logger.FromContext(ctx).Warn(ctx, "openai: DSML recovery aborted",
			"source", "content", "reason", dsmlReasonCaptureLimit, "bytes", n)
	}
}

func (f *dsmlStreamFilter) OnStructuredToolCall(ch chan<- StreamEvent) {
	if f.sawStructuredToolCall {
		return
	}
	f.sawStructuredToolCall = true
	f.thinking.flushAll(ch)
	f.text.flushAll(ch)
}

// DeferFinish always defers StreamEventMessageDelta until Finish while DSML
// recovery is still possible (no structured tool calls seen yet). That guarantees
// at most one StreamEventMessageDelta even if a proxy emits finish_reason
// before a trailing delta chunk carrying a DSML block.
func (f *dsmlStreamFilter) DeferFinish() bool {
	if f.sawStructuredToolCall {
		return false
	}
	f.deferredFinish = true
	return true
}

// FlushAll flushes all held/captured bytes without attempting DSML recovery
// (used on stream error).
func (f *dsmlStreamFilter) FlushAll(ch chan<- StreamEvent) {
	f.thinking.flushAll(ch)
	f.text.flushAll(ch)
}

// Finish resolves any buffered DSML candidate at stream EOF. If a valid DSML
// tool-call block was captured (and the stream was neither truncated nor
// carrying structured tool calls), it emits StreamEventToolUseStart and
// StreamEventInputJSONDelta for each call and sets *lastFinishReason to
// "tool_calls". Otherwise it flushes all buffered text verbatim.
func (f *dsmlStreamFilter) Finish(ctx context.Context, lastFinishReason *string, ch chan<- StreamEvent) {
	if f.sawStructuredToolCall || isTruncatedFinishReason(*lastFinishReason) {
		if !f.sawStructuredToolCall && isTruncatedFinishReason(*lastFinishReason) {
			if f.text.capturing {
				logger.FromContext(ctx).Warn(ctx, "openai: DSML recovery skipped",
					"source", "content", "reason", dsmlReasonTruncated, "finishReason", *lastFinishReason)
			}
			if f.thinking.capturing {
				logger.FromContext(ctx).Warn(ctx, "openai: DSML recovery skipped",
					"source", "reasoning", "reason", dsmlReasonTruncated, "finishReason", *lastFinishReason)
			}
		}
		f.FlushAll(ch)
		if f.deferredFinish {
			ch <- StreamEvent{Type: StreamEventMessageDelta, FinishReason: *lastFinishReason}
		}
		return
	}

	var textCand, thinkCand string
	if f.text.capturing {
		textCand = f.text.captured.String()
	}
	if f.thinking.capturing {
		thinkCand = f.thinking.captured.String()
	}

	recovered, source, remainingText, remainingThinking, ok := pickDSMLRecovery(
		ctx, textCand, thinkCand, f.allowed,
	)

	if ok {
		// Replace each capturing buffer with whatever pickDSMLRecovery decided
		// to keep (empty if stripped, original verbatim if unrecoverable).
		if f.text.capturing {
			f.text.resetCapture()
			if remainingText != "" {
				f.text.emit(remainingText, ch)
			}
		}
		if f.thinking.capturing {
			f.thinking.resetCapture()
			if remainingThinking != "" {
				f.thinking.emit(remainingThinking, ch)
			}
		}
	}

	// Flush any remaining non-DSML held bytes (e.g. a trailing "<") or
	// unrecovered captured buffers.
	f.FlushAll(ch)

	if ok {
		for idx := range recovered {
			tc := recovered[idx]
			ch <- StreamEvent{
				Type:      StreamEventToolUseStart,
				ToolIndex: idx,
				ToolCall: &ToolCall{
					ID:   tc.ID,
					Type: tc.Type,
					Function: ToolCallFunction{
						Name: tc.Function.Name,
					},
				},
			}
			if tc.Function.Arguments != "" {
				ch <- StreamEvent{
					Type:       StreamEventInputJSONDelta,
					ToolIndex:  idx,
					InputDelta: tc.Function.Arguments,
				}
			}
		}
		*lastFinishReason = dsmlFinishReasonToolCalls
		ch <- StreamEvent{Type: StreamEventMessageDelta, FinishReason: *lastFinishReason}
		logger.FromContext(ctx).Warn(ctx, "openai: recovered tool calls from leaked DSML block",
			"source", source, "count", len(recovered), "firstTool", recovered[0].Function.Name)
		return
	}

	if f.deferredFinish {
		ch <- StreamEvent{Type: StreamEventMessageDelta, FinishReason: *lastFinishReason}
	}
}
