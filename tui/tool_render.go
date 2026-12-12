package tui

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/monsterxx03/tachi/agent/tools"
	"github.com/monsterxx03/tachi/pkg/strutil"
)

// toolSpinnerFrames are braille frames cycled by spinner.TickMsg for running tools.
var toolSpinnerFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

// processStep is one entry inside a structured process_group chatMessage.
// Exactly one of Tool (non-nil) or Thinking (non-empty) is set.
type processStep struct {
	Thinking string
	Tool     *toolCallDisplay
}

// formatToolResultSummary extracts a concise, semantic single-line summary of a
// tool's output for compact TUI display.
func formatToolResultSummary(name, result string, isError bool, maxLen int) string {
	trimmed := strings.TrimSpace(result)
	if trimmed == "" {
		if isError {
			return "failed"
		}
		return "ok"
	}
	if isError {
		if name == tools.ToolNameBash {
			if unwrapped := unwrapBashError(trimmed); unwrapped != "" {
				return strutil.FirstLineOrTruncate(unwrapped, maxLen)
			}
		}
		return strutil.FirstLineOrTruncate(trimmed, maxLen)
	}

	lineCount := strings.Count(trimmed, "\n") + 1
	switch name {
	case tools.ToolNameRead:
		return fmt.Sprintf("%d lines", lineCount)
	case tools.ToolNameGlob:
		if strings.Contains(strings.ToLower(trimmed), "no files") || strings.Contains(strings.ToLower(trimmed), "no match") {
			return "0 files"
		}
		return fmt.Sprintf("%d files", lineCount)
	case tools.ToolNameGrep:
		if strings.Contains(strings.ToLower(trimmed), "no match") {
			return "0 matches"
		}
		if lineCount == 1 {
			return strutil.FirstLineOrTruncate(trimmed, maxLen)
		}
		return fmt.Sprintf("%d matches", lineCount)
	case tools.ToolNameEdit, tools.ToolNameWrite:
		return strutil.FirstLineOrTruncate(trimmed, min(maxLen, 60))
	case tools.ToolNameBash:
		text := unwrapBashOutput(trimmed)
		if text == "" {
			return "ok"
		}
		lines := strings.Count(text, "\n") + 1
		first := firstNonEmptyLine(text)
		if lines > 1 {
			snippet := strutil.TruncateFitted(first, max(maxLen-14, 16))
			return fmt.Sprintf("%s (+%d lines)", snippet, lines-1)
		}
		return strutil.TruncateFitted(first, maxLen)
	default:
		return strutil.FirstLineOrTruncate(trimmed, maxLen)
	}
}

func firstNonEmptyLine(s string) string {
	for line := range strings.SplitSeq(s, "\n") {
		if t := strings.TrimSpace(line); t != "" {
			return t
		}
	}
	return strings.TrimSpace(s)
}

type bashToolOutput struct {
	Stdout   string `json:"stdout"`
	Stderr   string `json:"stderr"`
	ExitCode int    `json:"exit_code"`
}

func unwrapBashOutput(raw string) string {
	if !strings.HasPrefix(raw, "{") {
		return raw
	}
	var out bashToolOutput
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return raw
	}
	if s := strings.TrimSpace(out.Stdout); s != "" {
		return s
	}
	return strings.TrimSpace(out.Stderr)
}

func unwrapBashError(raw string) string {
	if !strings.HasPrefix(raw, "{") {
		return raw
	}
	var out bashToolOutput
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return raw
	}
	msg := strings.TrimSpace(out.Stderr)
	if msg == "" {
		msg = strings.TrimSpace(out.Stdout)
	}
	if out.ExitCode != 0 && msg != "" {
		return fmt.Sprintf("exit %d: %s", out.ExitCode, firstNonEmptyLine(msg))
	}
	if msg != "" {
		return firstNonEmptyLine(msg)
	}
	if out.ExitCode != 0 {
		return fmt.Sprintf("exit %d", out.ExitCode)
	}
	return ""
}

// renderToolCallLine renders a single tool call in a clean, compact form:
//   - Running:   "  ⠋ Bash(go test ./...)  1.2s"
//   - Done OK:   "  ✓ ReadFile(tui/model.go) · 1185 lines (2ms)"
//   - Done Err:  "  ✗ Bash(go build .) (0.4s)\n      exit status 1: ..."
func renderToolCallLine(tc toolCallDisplay, indent string, spinFrame int, innerW int) string {
	var b strings.Builder

	nameTag := tc.Name
	nameStyle := toolCallStyle
	if tc.IsSubagent {
		nameTag = tc.Name + " ⊞"
		nameStyle = toolSubagentStyle
	}

	previewMax := max(innerW/2, 24)
	preview := strutil.TruncateFitted(tc.Preview, previewMax)

	var argPart string
	if preview != "" {
		argPart = dimStyle.Render("(") + subtextStyle.Render(preview) + dimStyle.Render(")")
	}

	if tc.Done {
		dur := renderToolDuration(tc)
		if tc.IsError {
			fmt.Fprintf(&b, "%s%s %s%s%s",
				indent,
				toolResultErrStyle.Render("✗"),
				nameStyle.Render(nameTag),
				argPart,
				dur,
			)
			errSummary := formatToolResultSummary(tc.Name, tc.Result, true, max(innerW-len(indent)-4, 24))
			fmt.Fprintf(&b, "\n%s  %s", indent, toolResultErrStyle.Render("↳ "+errSummary))
		} else {
			header := fmt.Sprintf("%s%s %s%s",
				indent,
				toolResultOKStyle.Render("✓"),
				nameStyle.Render(nameTag),
				argPart,
			)
			headerW := lipgloss.Width(header)
			durW := lipgloss.Width(dur)
			availForSummary := innerW - headerW - durW - 4
			if availForSummary >= 14 && strings.TrimSpace(tc.Result) != "" {
				summary := formatToolResultSummary(tc.Name, tc.Result, false, min(availForSummary, 72))
				b.WriteString(header)
				b.WriteString(dimStyle.Render(" · " + summary))
				b.WriteString(dur)
			} else {
				b.WriteString(header)
				b.WriteString(dur)
			}
		}
	} else {
		spinnerChar := toolSpinnerFrames[spinFrame%len(toolSpinnerFrames)]
		if tc.IsSubagent {
			spinnerChar = "⊡"
		}
		elapsed := ""
		if !tc.StartedAt.IsZero() {
			d := time.Since(tc.StartedAt)
			if d >= 200*time.Millisecond {
				elapsed = dimStyle.Render(" " + formatDuration(d))
			}
		}
		fmt.Fprintf(&b, "%s%s %s%s%s",
			indent,
			dividerActivityStyle.Render(spinnerChar),
			nameStyle.Render(nameTag),
			argPart,
			elapsed,
		)
	}

	// Subagent internal tool call counts.
	if tc.IsSubagent && len(tc.SubagentToolCalls) > 0 {
		toolSummary := formatToolCallSummary(tc.SubagentToolCalls)
		fmt.Fprintf(&b, "\n%s  %s", indent, dimStyle.Render("↳ tools: "+toolSummary))
	}

	return b.String()
}

// summarizeProcessSteps builds the human-readable category summary for a folded
// process group, following the Desktop transcript density buckets:
// e.g. "5 步 · 读 2 文件 · 改 1 文件 · 跑 2 命令 (3.4s)"
func summarizeProcessSteps(steps []processStep) (summary string, toolCount int, errCount int, totalDur time.Duration) {
	var reads, edits, cmds, searches, sends, subagents, others, thinks int
	for _, st := range steps {
		if st.Tool == nil {
			if st.Thinking != "" {
				thinks++
			}
			continue
		}
		tc := st.Tool
		toolCount++
		totalDur += tc.Duration
		if tc.IsError {
			errCount++
		}
		switch tc.Name {
		case tools.ToolNameRead:
			reads++
		case tools.ToolNameEdit, tools.ToolNameWrite:
			edits++
		case tools.ToolNameBash:
			cmds++
		case tools.ToolNameGrep, tools.ToolNameGlob, tools.ToolNameWebSearch, tools.ToolNameWebFetch:
			searches++
		case tools.ToolNameSendFile:
			sends++
		case tools.ToolNameSubAgent, tools.ToolNameDelegateTask:
			subagents++
		default:
			others++
		}
	}

	var parts []string
	if toolCount > 0 {
		parts = append(parts, fmt.Sprintf("%d 步", toolCount))
	} else if thinks > 0 {
		parts = append(parts, fmt.Sprintf("思考 %d 段", thinks))
	}
	if reads > 0 {
		parts = append(parts, fmt.Sprintf("读 %d 文件", reads))
	}
	if edits > 0 {
		parts = append(parts, fmt.Sprintf("改 %d 文件", edits))
	}
	if cmds > 0 {
		parts = append(parts, fmt.Sprintf("跑 %d 命令", cmds))
	}
	if searches > 0 {
		parts = append(parts, fmt.Sprintf("搜 %d 次", searches))
	}
	if subagents > 0 {
		parts = append(parts, fmt.Sprintf("子代理 %d", subagents))
	}
	if sends > 0 {
		parts = append(parts, fmt.Sprintf("发 %d 文件", sends))
	}
	if others > 0 {
		parts = append(parts, fmt.Sprintf("其他 %d", others))
	}
	if thinks > 0 && toolCount > 0 {
		parts = append(parts, fmt.Sprintf("思考 %d", thinks))
	}

	summary = strings.Join(parts, " · ")
	return summary, toolCount, errCount, totalDur
}

// renderProcessGroup renders a committed sequence of thinking/tool steps.
//   - A single tool call (no extra steps) renders as 1 compact line directly.
//   - Multi-step groups render as a collapsible 1-line summary bar by default,
//     with failed tool calls always surfaced below as a safety valve.
//   - Pressing Ctrl+E toggles expanded tree view across the conversation.
func renderProcessGroup(steps []processStep, expanded bool, spinFrame int, innerW int) string {
	if len(steps) == 0 {
		return ""
	}

	// Single tool call without other steps: render cleanly on 1 line (no fold bar).
	if len(steps) == 1 && steps[0].Tool != nil {
		return renderToolCallLine(*steps[0].Tool, "  ", spinFrame, innerW)
	}
	// Single thinking-only step: render compact thinking block.
	if len(steps) == 1 && steps[0].Tool == nil {
		return renderThinkingBlock(steps[0].Thinking, 4, innerW)
	}

	summary, toolCount, errCount, totalDur := summarizeProcessSteps(steps)
	// If there is only 1 tool plus thinking and no error, keep folded super tidy,
	// or if expanded show full tree.
	_ = toolCount

	var b strings.Builder

	caret := "▸"
	hint := "Ctrl+E 展开"
	if expanded {
		caret = "▾"
		hint = "Ctrl+E 收起"
	}

	b.WriteString("  ")
	b.WriteString(processFoldIconStyle.Render(caret))
	b.WriteByte(' ')
	b.WriteString(processFoldBarStyle.Render(summary))
	if errCount > 0 {
		b.WriteString("  ")
		b.WriteString(toolResultErrStyle.Render(fmt.Sprintf("⚠ %d 失败", errCount)))
	}
	if totalDur > 0 {
		b.WriteString(dimStyle.Render(" " + formatDuration(totalDur)))
	}
	b.WriteString("  ")
	b.WriteString(processFoldHintStyle.Render(hint))

	if !expanded {
		// Safety valve: never hide failed tool calls when folded.
		for _, st := range steps {
			if st.Tool != nil && st.Tool.IsError {
				b.WriteByte('\n')
				b.WriteString(renderToolCallLine(*st.Tool, "    ", spinFrame, innerW))
			}
		}
		return b.String()
	}

	// Expanded tree view: show every step with clean vertical tree guides.
	for idx, st := range steps {
		isLast := idx == len(steps)-1
		branch := "├─ "
		cont := "│  "
		if isLast {
			branch = "└─ "
			cont = "   "
		}
		b.WriteByte('\n')
		if st.Tool != nil {
			rendered := renderToolCallLine(*st.Tool, "", spinFrame, max(innerW-6, 20))
			lines := strings.Split(rendered, "\n")
			for li, line := range lines {
				if li == 0 {
					b.WriteString("  " + toolTreeGuideStyle.Render(branch) + line)
				} else {
					b.WriteString("\n  " + toolTreeGuideStyle.Render(cont) + line)
				}
			}
		} else if st.Thinking != "" {
			preview := strutil.FirstLineOrTruncate(strings.TrimSpace(st.Thinking), max(innerW-16, 24))
			lineCount := strings.Count(strings.TrimSpace(st.Thinking), "\n") + 1
			meta := ""
			if lineCount > 1 {
				meta = fmt.Sprintf(" (%d lines)", lineCount)
			}
			b.WriteString("  " + toolTreeGuideStyle.Render(branch) +
				thinkingHeaderStyle.Render("✦ ") +
				thinkingStyle.Render(preview) +
				dimStyle.Render(meta))
		}
	}

	return b.String()
}

// renderThinkingBlock renders a muted, left-railed thinking block capped to maxLines.
// It extracts only the last maxLines lines by scanning backwards from the end of raw,
// avoiding O(N) slice allocations on long reasoning traces.
func renderThinkingBlock(raw string, maxLines int, innerW int) string {
	return renderThinkingBlockWithCount(raw, -1, maxLines, innerW)
}

// renderThinkingBlockWithCount renders a thinking block using a pre-counted line
// total when known (>= 0) to avoid scanning the full string during streaming.
func renderThinkingBlockWithCount(raw string, knownLines int, maxLines int, innerW int) string {
	trimmed := strings.TrimRight(raw, " \t\r\n")
	if trimmed == "" {
		return ""
	}
	// Trim leading whitespace only when short; for long streaming traces avoid full scan.
	if len(trimmed) < 4096 {
		trimmed = strings.TrimLeft(trimmed, " \t\r\n")
	}
	if trimmed == "" {
		return ""
	}

	// Find the byte offset of the last maxLines lines by scanning backwards.
	tailStart := 0
	foundNewlines := 0
	for i := len(trimmed) - 1; i >= 0; i-- {
		if trimmed[i] == '\n' {
			foundNewlines++
			if foundNewlines == maxLines {
				tailStart = i + 1
				break
			}
		}
	}

	var totalLines int
	if tailStart == 0 {
		totalLines = foundNewlines + 1
	} else if knownLines >= maxLines {
		totalLines = knownLines
	} else {
		totalLines = strings.Count(trimmed[:tailStart], "\n") + maxLines
	}

	header := "  " + thinkingRailStyle.Render("┆ ") + thinkingHeaderStyle.Render("✦ Thinking")
	if totalLines > maxLines {
		header += dimStyle.Render(fmt.Sprintf(" (%d lines · Ctrl+O 查看全文)", totalLines))
	}

	var b strings.Builder
	b.Grow(len(header) + len(trimmed) - tailStart + 128)
	b.WriteString(header)
	if hidden := totalLines - maxLines; hidden > 0 {
		b.WriteString("\n  " + thinkingRailStyle.Render("┆ ") + dimStyle.Render(fmt.Sprintf("… (%d lines above)", hidden)))
	}
	maxTextW := max(innerW-6, 20)
	rail := thinkingRailStyle.Render("┆ ")
	tail := trimmed[tailStart:]
	for line := range strings.SplitSeq(tail, "\n") {
		b.WriteString("\n  ")
		b.WriteString(rail)
		b.WriteString(thinkingStyle.Render(strutil.TruncateFitted(line, maxTextW)))
	}
	return b.String()
}
