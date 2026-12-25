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
// structured tool_calls. When that happens, either:
//  1. The upstream stops right after </｜DSML｜ calls> with empty tool_calls
//     and finish_reason="stop", halting the agent loop; or
//  2. Because the model is still inside <think>, the serving engine's stop
//     sequence does not fire, so generation keeps running after
//     </｜DSML｜ calls> (often emitting <｜begin▁of▁sentence｜> or retrying
//     DSML blocks many times before giving up with a text reply).
//
// This file detects and parses both trailing and mid-stream standalone DSML
// tool-call blocks on DeepSeek requests that offer tools, converting them into
// normal ToolCalls, aborting runaway post-DSML generation, and stripping the
// raw markup from thinking/content.
const (
	dsmlMarker      = "<｜DSML｜"
	dsmlCloseMarker = "</｜DSML｜"
	dsmlBOSMarker   = "<｜begin▁of▁sentence｜>"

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

	// dsmlMidStreamLookaheadBytes bounds how much post-close text inside
	// reasoning_content we inspect for a runaway signal (<｜begin▁of▁sentence｜>
	// or a second standalone <｜DSML｜ calls> retry) before treating a single
	// standalone DSML block followed by normal prose as a benign example.
	dsmlMidStreamLookaheadBytes = 512

	// Structured reasons logged when DSML recovery fails or is skipped.
	dsmlReasonNoAllowedTools      = "no_allowed_tools"
	dsmlReasonInvalidOpen         = "invalid_open_tag"
	dsmlReasonUnclosedBlock       = "unclosed_block"
	dsmlReasonTrailingText        = "trailing_text"
	dsmlReasonNoInvokes           = "no_invokes"
	dsmlReasonMalformedInvoke     = "malformed_invoke"
	dsmlReasonUnknownTool         = "unknown_tool"
	dsmlReasonMalformedParam      = "malformed_parameter"
	dsmlReasonUnclosedParam       = "unclosed_parameter"
	dsmlReasonInvalidJSON         = "invalid_json_param"
	dsmlReasonMarshalArgs         = "marshal_args"
	dsmlReasonTruncated           = "truncated"
	dsmlReasonCaptureLimit        = "capture_limit_exceeded"
	dsmlReasonStructuredToolCalls = "structured_tool_calls"
	dsmlReasonInlineOrFenced      = "inline_or_fenced"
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

type dsmlLineState int

const (
	dsmlLineIndent    dsmlLineState = iota // only leading spaces/tabs on current line
	dsmlLineFenceRun                       // counting leading '`' or '~' fence chars
	dsmlLineFenceTail                      // after >=3 fence chars, only spaces/tabs seen
	dsmlLineBody                           // non-fence content seen on current line
)

// dsmlLineTracker tracks whether the cursor is at the start of a line and
// outside any fenced markdown code block. Zero value is ready to use at offset 0.
type dsmlLineTracker struct {
	state         dsmlLineState
	fenceChar     byte
	fenceRun      int
	inCodeFence   bool
	openFenceChar byte
	openFenceLen  int
}

func (t *dsmlLineTracker) isStandalone() bool {
	return t.state == dsmlLineIndent && !t.inCodeFence
}

func (t *dsmlLineTracker) advance(s string) {
	for i := 0; i < len(s); i++ {
		b := s[i]
		if b == '\n' {
			if !t.inCodeFence {
				if t.fenceRun >= 3 {
					t.inCodeFence = true
					t.openFenceChar = t.fenceChar
					t.openFenceLen = t.fenceRun
				}
			} else if t.fenceChar == t.openFenceChar &&
				t.fenceRun >= t.openFenceLen &&
				(t.state == dsmlLineFenceRun || t.state == dsmlLineFenceTail) {
				t.inCodeFence = false
				t.openFenceChar = 0
				t.openFenceLen = 0
			}
			t.state = dsmlLineIndent
			t.fenceChar = 0
			t.fenceRun = 0
			continue
		}
		if b == '\r' {
			continue
		}
		switch t.state {
		case dsmlLineIndent:
			switch b {
			case ' ', '\t':
			case '`', '~':
				t.state = dsmlLineFenceRun
				t.fenceChar = b
				t.fenceRun = 1
			default:
				t.state = dsmlLineBody
			}
		case dsmlLineFenceRun:
			switch {
			case b == t.fenceChar:
				t.fenceRun++
			case b == ' ' || b == '\t':
				if t.fenceRun >= 3 {
					t.state = dsmlLineFenceTail
				} else {
					t.fenceRun = 0
					t.state = dsmlLineBody
				}
			default:
				if t.fenceRun >= 3 {
					t.state = dsmlLineBody
				} else {
					t.fenceRun = 0
					t.state = dsmlLineBody
				}
			}
		case dsmlLineFenceTail:
			if b != ' ' && b != '\t' {
				t.state = dsmlLineBody
			}
		case dsmlLineBody:
			// CommonMark: backtick fence info strings cannot contain '`', so
			// single-line ```inline``` does not open a fenced code block.
			if !t.inCodeFence && t.fenceChar == '`' && b == '`' {
				t.fenceRun = 0
			}
		}
	}
}

type dsmlPostCloseDecision int

const (
	dsmlPostClosePending dsmlPostCloseDecision = iota
	dsmlPostCloseTrigger
	dsmlPostCloseNormal
)

func isDSMLClosingTagChar(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') ||
		(b >= '0' && b <= '9') || b == '_' || b == '-' || b == ':'
}

// scanPostCloseClosingTags checks whether trimmed post-close text begins with
// runaway closing-tag spam right after `</｜DSML｜ calls>`, such as:
//   - an orphan `</｜DSML｜ ...>` closing tag, or
//   - 2+ consecutive XML/HTML closing tags separated only by whitespace (e.g.
//     `</br>\r\n</details>\r\n</output>\r\n</function_results>...`).
//
// A single closing tag (e.g. `</details>` wrapping an example) followed by
// normal prose returns dsmlPostCloseNormal so the caller falls through to
// regular lookahead/prose handling.
func scanPostCloseClosingTags(trimmed string) dsmlPostCloseDecision {
	if strings.HasPrefix(trimmed, dsmlCloseMarker) {
		return dsmlPostCloseTrigger
	}
	if strings.HasPrefix(dsmlCloseMarker, trimmed) {
		return dsmlPostClosePending
	}

	const maxTagNameLen = 64
	s := trimmed
	count := 0
	for {
		if s == "" {
			if count > 0 {
				return dsmlPostClosePending
			}
			return dsmlPostCloseNormal
		}
		if s == "<" {
			return dsmlPostClosePending
		}
		if !strings.HasPrefix(s, "</") {
			return dsmlPostCloseNormal
		}
		i := 2
		for i < len(s) && isDSMLClosingTagChar(s[i]) && i-2 < maxTagNameLen {
			i++
		}
		if i == len(s) {
			if i-2 < maxTagNameLen {
				return dsmlPostClosePending
			}
			return dsmlPostCloseNormal
		}
		if i == 2 || s[i] != '>' {
			return dsmlPostCloseNormal
		}
		count++
		if count >= 2 {
			return dsmlPostCloseTrigger
		}
		s = strings.TrimLeft(s[i+1:], " \t\r\n")
	}
}

// scanPostCloseRunaway inspects text emitted after `</｜DSML｜ calls>` to
// distinguish a genuine runaway DSML leak from a healthy model discussing a
// DSML example in prose:
//   - `<｜begin▁of▁sentence｜>` immediately after the closing tag is always a
//     raw tokenizer leak (dsmlPostCloseTrigger).
//   - When allowRetry is true (standalone block inside reasoning):
//     - runaway closing-tag spam immediately after `</｜DSML｜ calls>` (orphan
//       `</｜DSML｜` or 2+ consecutive `</tag>` tags such as
//       `</br></details></output></function_results>`) triggers immediately;
//     - a second `<｜DSML｜ calls>` / `<｜DSML｜function_calls>` opening within
//       dsmlMidStreamLookaheadBytes confirms a retry spiral (dsmlPostCloseTrigger).
//   - Normal prose without either signal resolves to dsmlPostCloseNormal so a
//     healthy DeepSeek provider is never interrupted or falsely executed.
func scanPostCloseRunaway(afterClose string, allowRetry bool) dsmlPostCloseDecision {
	trimmed := strings.TrimLeft(afterClose, " \t\r\n")
	if trimmed == "" {
		return dsmlPostClosePending
	}
	if strings.HasPrefix(trimmed, dsmlBOSMarker) {
		return dsmlPostCloseTrigger
	}
	if strings.HasPrefix(dsmlBOSMarker, trimmed) {
		return dsmlPostClosePending
	}
	if !allowRetry {
		return dsmlPostCloseNormal
	}
	switch scanPostCloseClosingTags(trimmed) {
	case dsmlPostCloseTrigger:
		return dsmlPostCloseTrigger
	case dsmlPostClosePending:
		return dsmlPostClosePending
	}

	// afterClose begins right after `</｜DSML｜ calls>` on the same line.
	lines := dsmlLineTracker{state: dsmlLineBody}
	pos := 0
	for pos < len(afterClose) {
		idx := strings.Index(afterClose[pos:], dsmlMarker)
		if idx < 0 {
			break
		}
		openPos := pos + idx
		lines.advance(afterClose[pos:openPos])
		isRetryPos := lines.isStandalone() || strings.TrimSpace(afterClose[:openPos]) == ""
		if isRetryPos {
			state, _ := classifyDSMLOpen(afterClose[openPos:])
			switch state {
			case dsmlOpenMatched:
				return dsmlPostCloseTrigger
			case dsmlOpenPending:
				return dsmlPostClosePending
			}
		}
		end := openPos + len(dsmlMarker)
		lines.advance(afterClose[openPos:end])
		pos = end
	}

	if len(afterClose) <= dsmlMidStreamLookaheadBytes {
		return dsmlPostClosePending
	}
	if suffixPrefixLen(afterClose, dsmlMarker) > 0 && len(afterClose) <= dsmlMidStreamLookaheadBytes+len(dsmlMarker) {
		return dsmlPostClosePending
	}
	return dsmlPostCloseNormal
}

// findMidStreamDSML scans s for the first complete, valid DSML tool-call block
// followed by an unmistakable runaway signal:
//   - `<｜begin▁of▁sentence｜>` immediately after `</｜DSML｜ calls>` (either channel), or
//   - when requireBOS is false (reasoning channel): a standalone (line-start,
//     non-fenced) valid block followed within dsmlMidStreamLookaheadBytes by a
//     second `<｜DSML｜ calls>` retry.
func findMidStreamDSML(s string, allowed map[string]bool, requireBOS bool) (prefix string, calls []ToolCall, ok bool) {
	if !strings.Contains(s, dsmlMarker) {
		return "", nil, false
	}
	var lines dsmlLineTracker
	pos := 0
	for pos < len(s) {
		idx := strings.Index(s[pos:], dsmlMarker)
		if idx < 0 {
			return "", nil, false
		}
		openPos := pos + idx
		lines.advance(s[pos:openPos])

		afterOpen, isOpen := consumeDSMLCallsOpen(s[openPos:])
		if !isOpen {
			end := openPos + len(dsmlMarker)
			lines.advance(s[openPos:end])
			pos = end
			continue
		}

		openEnd := len(s) - len(afterOpen)
		closeEnd, _, closed := scanDSMLCallsClose(s, openEnd)
		if !closed {
			return "", nil, false
		}

		allowRetry := !requireBOS && lines.isStandalone()
		if scanPostCloseRunaway(s[closeEnd:], allowRetry) == dsmlPostCloseTrigger {
			if parsed, _, valid := parseDSMLToolCalls(s[openPos:closeEnd], allowed); valid {
				return s[:openPos], parsed, true
			}
		}

		lines.advance(s[openPos:closeEnd])
		pos = closeEnd
	}
	return "", nil, false
}

// findStandaloneDSML scans s for the first standalone (line-start, non-fenced),
// complete, valid DSML tool-call block regardless of trailing text. Used only
// as an EOF fallback when a reasoning-only response produced empty content and
// no structured tool_calls.
func findStandaloneDSML(s string, allowed map[string]bool) (prefix string, calls []ToolCall, ok bool) {
	if !strings.Contains(s, dsmlMarker) {
		return "", nil, false
	}
	var lines dsmlLineTracker
	pos := 0
	for pos < len(s) {
		idx := strings.Index(s[pos:], dsmlMarker)
		if idx < 0 {
			return "", nil, false
		}
		openPos := pos + idx
		lines.advance(s[pos:openPos])

		afterOpen, isOpen := consumeDSMLCallsOpen(s[openPos:])
		if !isOpen {
			end := openPos + len(dsmlMarker)
			lines.advance(s[openPos:end])
			pos = end
			continue
		}

		openEnd := len(s) - len(afterOpen)
		closeEnd, _, closed := scanDSMLCallsClose(s, openEnd)
		if !closed {
			return "", nil, false
		}

		if lines.isStandalone() {
			if parsed, _, valid := parseDSMLToolCalls(s[openPos:closeEnd], allowed); valid {
				return s[:openPos], parsed, true
			}
		}

		lines.advance(s[openPos:closeEnd])
		pos = closeEnd
	}
	return "", nil, false
}

// pickDSMLRecovery applies one shared priority, deduplication, and warning
// policy to both non-streaming CreateChat responses and streaming Finish.
//
// Content takes priority over Reasoning when both carry a valid trailing DSML
// block; if both parse cleanly, both DSML blocks are stripped so the duplicate
// never leaks into history. If one side recovers and the sibling side carries
// an unrecoverable DSML candidate, the sibling text is kept verbatim and a
// warning is logged so the leak remains visible in logs.
//
// When allowMidStream is true (non-streaming responses) and trailing recovery
// fails on both channels, pickDSMLRecovery falls back to recovering the first
// runaway mid-stream DSML block (e.g. a standalone block inside reasoning
// followed by retries or <｜begin▁of▁sentence｜>).
func pickDSMLRecovery(
	ctx context.Context,
	contentRaw, reasoningRaw string,
	allowed map[string]bool,
	allowMidStream bool,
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
		if allowMidStream {
			if prefix, calls, found := findMidStreamDSML(contentRaw, allowed, true); found {
				return calls, "content_mid", strings.TrimRight(prefix, " \t\r\n"), reasoningRaw, true
			}
			if prefix, calls, found := findMidStreamDSML(reasoningRaw, allowed, false); found {
				// Discard any post-leak content produced after the model gave
				// up on tool execution inside reasoning.
				return calls, "reasoning_mid", "", strings.TrimRight(prefix, " \t\r\n"), true
			}
			if strings.TrimSpace(contentRaw) == "" {
				if prefix, calls, found := findStandaloneDSML(reasoningRaw, allowed); found {
					return calls, "reasoning_eof_trailing", "", strings.TrimRight(prefix, " \t\r\n"), true
				}
			}
		}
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
		ctx, resp.Content, resp.Reasoning, allowedToolSet(tools), true,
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
	eventType       string
	maxCapture      int // 0 defaults to dsmlMaxCaptureBytes
	lines           dsmlLineTracker
	hold            strings.Builder
	captured        strings.Builder
	capturing       bool
	blockStandalone bool
	openMatched     bool
	openEnd         int
	closeScanned    int // byte offset in captured already scanned for dsmlCloseMarker
	closeEnd        int // byte offset right after `</｜DSML｜ calls>` once found
}

type dsmlFlushedBlock struct {
	reason string
	bytes  int
}

type dsmlFeedResult struct {
	abortedBytes int
	recovered    []ToolCall
	flushed      []dsmlFlushedBlock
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
	c.blockStandalone = false
	c.openMatched = false
	c.openEnd = 0
	c.closeScanned = 0
	c.closeEnd = 0
}

func (c *dsmlChannel) emit(text string, ch chan<- StreamEvent) {
	if text == "" {
		return
	}
	c.lines.advance(text)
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

func (c *dsmlChannel) hasPendingPostCloseText() bool {
	if !c.capturing || c.closeEnd <= 0 {
		return false
	}
	s := c.captured.String()
	return c.closeEnd < len(s) && strings.TrimSpace(s[c.closeEnd:]) != ""
}

func (c *dsmlChannel) feed(delta string, allowed map[string]bool, truncated bool, ch chan<- StreamEvent) dsmlFeedResult {
	var res dsmlFeedResult
	pending := delta
	for pending != "" {
		if c.capturing {
			c.captured.WriteString(pending)
			pending = ""

			if c.captured.Len() > c.captureLimit() {
				// Unclosed block grew beyond the capture cap: flush verbatim
				// and return to normal streaming to keep memory and CPU bounded.
				res.abortedBytes = c.captured.Len()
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

			if c.closeEnd > 0 {
				afterClose := s[c.closeEnd:]
				allowRetry := c.eventType == StreamEventThinkingDelta && c.blockStandalone
				switch scanPostCloseRunaway(afterClose, allowRetry) {
				case dsmlPostClosePending:
					continue
				case dsmlPostCloseTrigger:
					if !truncated {
						calls, reason, ok := parseDSMLToolCalls(s[:c.closeEnd], allowed)
						if ok {
							c.resetCapture()
							res.recovered = calls
							return res
						}
						res.flushed = append(res.flushed, dsmlFlushedBlock{
							reason: reason,
							bytes:  c.closeEnd,
						})
					} else {
						res.flushed = append(res.flushed, dsmlFlushedBlock{
							reason: dsmlReasonTruncated,
							bytes:  c.closeEnd,
						})
					}
					c.emit(s[:c.closeEnd], ch)
					c.resetCapture()
					pending = afterClose
				case dsmlPostCloseNormal:
					reason := dsmlReasonInlineOrFenced
					if allowRetry {
						reason = dsmlReasonTrailingText
					}
					if truncated {
						reason = dsmlReasonTruncated
					}
					res.flushed = append(res.flushed, dsmlFlushedBlock{
						reason: reason,
						bytes:  c.closeEnd,
					})
					c.emit(s[:c.closeEnd], ch)
					c.resetCapture()
					pending = afterClose
				}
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
			standalone := c.lines.isStandalone()
			c.resetCapture()
			c.capturing = true
			c.blockStandalone = standalone
			c.captured.WriteString(dsmlMarker)
			pending = buf[idx+len(dsmlMarker):]
			if pending == "" {
				return res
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
	return res
}

// dsmlStreamFilter intercepts leaked DeepSeek DSML tool-call blocks on an
// OpenAI-compatible stream, holding them back from thinking/text deltas and
// converting them into structured ToolCalls either mid-stream (when the model
// keeps generating past a standalone leaked call inside reasoning) or at
// stream end.
type dsmlStreamFilter struct {
	allowed               map[string]bool
	thinking              dsmlChannel
	text                  dsmlChannel
	sawStructuredToolCall bool
	sawTextContent        bool
	deferredFinish        bool
	earlyRecovered        []ToolCall
	earlySource           string
}

func newDSMLStreamFilter(tools []Tool) *dsmlStreamFilter {
	return &dsmlStreamFilter{
		allowed:  allowedToolSet(tools),
		thinking: dsmlChannel{eventType: StreamEventThinkingDelta},
		text:     dsmlChannel{eventType: StreamEventTextDelta},
	}
}

// ShouldStop reports whether a runaway mid-stream DSML tool call was recovered
// and the caller should close the upstream stream immediately and call Finish.
func (f *dsmlStreamFilter) ShouldStop() bool {
	return len(f.earlyRecovered) > 0
}

func (f *dsmlStreamFilter) feedChannel(ctx context.Context, c *dsmlChannel, source, delta string, truncated bool, ch chan<- StreamEvent) {
	if f.ShouldStop() {
		return
	}
	if f.sawStructuredToolCall {
		c.emit(delta, ch)
		return
	}
	res := c.feed(delta, f.allowed, truncated, ch)
	if res.abortedBytes > 0 {
		logger.FromContext(ctx).Warn(ctx, "openai: DSML recovery aborted",
			"source", source, "reason", dsmlReasonCaptureLimit, "bytes", res.abortedBytes)
	}
	for _, fl := range res.flushed {
		logger.FromContext(ctx).Warn(ctx, "openai: DSML block flushed mid-stream",
			"source", source, "reason", fl.reason, "bytes", fl.bytes)
	}
	if len(res.recovered) > 0 {
		f.earlyRecovered = res.recovered
		f.earlySource = source
	}
}

func (f *dsmlStreamFilter) FeedThinking(ctx context.Context, delta string, truncated bool, ch chan<- StreamEvent) {
	f.feedChannel(ctx, &f.thinking, "reasoning", delta, truncated, ch)
}

func (f *dsmlStreamFilter) FeedText(ctx context.Context, delta string, truncated bool, ch chan<- StreamEvent) {
	hasVisibleText := strings.TrimSpace(delta) != ""
	if hasVisibleText {
		f.sawTextContent = true
	}
	// If reasoning buffered a single DSML block followed by normal prose
	// (waiting for a runaway retry signal) and the model has now closed
	// thinking cleanly to emit answer content, flush that benign thinking
	// immediately instead of holding it until EOF.
	if hasVisibleText && !f.sawStructuredToolCall && !f.ShouldStop() && f.thinking.hasPendingPostCloseText() {
		f.thinking.flushAll(ch)
	}
	f.feedChannel(ctx, &f.text, "content", delta, truncated, ch)
}

func (f *dsmlStreamFilter) OnStructuredToolCall(ctx context.Context, ch chan<- StreamEvent) {
	if f.sawStructuredToolCall {
		return
	}
	if f.thinking.capturing {
		logger.FromContext(ctx).Warn(ctx, "openai: DSML recovery skipped",
			"source", "reasoning", "reason", dsmlReasonStructuredToolCalls, "bytes", f.thinking.captured.Len())
	}
	if f.text.capturing {
		logger.FromContext(ctx).Warn(ctx, "openai: DSML recovery skipped",
			"source", "content", "reason", dsmlReasonStructuredToolCalls, "bytes", f.text.captured.Len())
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

func emitRecoveredToolCalls(recovered []ToolCall, lastFinishReason *string, ch chan<- StreamEvent) {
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
}

// Finish resolves any buffered DSML candidate at stream EOF or upon early
// mid-stream recovery. If a valid DSML tool-call block was captured (and the
// stream was neither truncated nor carrying structured tool calls), it emits
// StreamEventToolUseStart and StreamEventInputJSONDelta for each call and sets
// *lastFinishReason to "tool_calls". Otherwise it flushes all buffered text
// verbatim.
func (f *dsmlStreamFilter) Finish(ctx context.Context, lastFinishReason *string, ch chan<- StreamEvent) {
	if len(f.earlyRecovered) > 0 {
		// Mirror pickDSMLRecovery's sibling deduplication policy: if the other
		// channel also buffered a valid DSML block before early-stop fired,
		// drop it so the duplicate never leaks into history.
		sibling := &f.text
		siblingSource := "content"
		if f.earlySource == "content" {
			sibling = &f.thinking
			siblingSource = "reasoning"
		}
		if sibling.capturing {
			if _, reason, valid := parseDSMLToolCalls(sibling.captured.String(), f.allowed); valid {
				sibling.resetCapture()
			} else {
				logger.FromContext(ctx).Warn(ctx, "openai: unrecoverable DSML block left in stream",
					"source", siblingSource, "recoveredFrom", f.earlySource, "reason", reason)
			}
		}
		f.FlushAll(ch)
		emitRecoveredToolCalls(f.earlyRecovered, lastFinishReason, ch)
		logger.FromContext(ctx).Warn(ctx, "openai: recovered tool calls from mid-stream leaked DSML block",
			"source", f.earlySource, "count", len(f.earlyRecovered), "firstTool", f.earlyRecovered[0].Function.Name)
		return
	}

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

	// EOF fallback: if the stream ended cleanly with empty assistant content,
	// no structured tool calls, and a standalone valid DSML block inside
	// reasoning followed by trailing garbage (e.g. partial closing tags or
	// stray text that stopped short of triggering mid-stream recovery),
	// recover the DSML block rather than halting the agent loop with an empty
	// assistant reply.
	if !f.sawTextContent && f.thinking.capturing && f.thinking.blockStandalone && f.thinking.closeEnd > 0 &&
		strings.TrimSpace(thinkCand[f.thinking.closeEnd:]) != "" {
		if calls, _, valid := parseDSMLToolCalls(thinkCand[:f.thinking.closeEnd], f.allowed); valid {
			trailingBytes := len(thinkCand) - f.thinking.closeEnd
			f.thinking.resetCapture()
			f.FlushAll(ch)
			emitRecoveredToolCalls(calls, lastFinishReason, ch)
			logger.FromContext(ctx).Warn(ctx, "openai: recovered tool calls from leaked DSML block",
				"source", "reasoning_eof_trailing", "count", len(calls), "firstTool", calls[0].Function.Name, "trailingBytes", trailingBytes)
			return
		}
	}

	recovered, source, remainingText, remainingThinking, ok := pickDSMLRecovery(
		ctx, textCand, thinkCand, f.allowed, false,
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
		emitRecoveredToolCalls(recovered, lastFinishReason, ch)
		logger.FromContext(ctx).Warn(ctx, "openai: recovered tool calls from leaked DSML block",
			"source", source, "count", len(recovered), "firstTool", recovered[0].Function.Name)
		return
	}

	if f.deferredFinish {
		ch <- StreamEvent{Type: StreamEventMessageDelta, FinishReason: *lastFinishReason}
	}
}
