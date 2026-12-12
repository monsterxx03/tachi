package tui

import (
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/monsterxx03/tachi/pkg/strutil"
)

// renderInputDivider renders a single-line horizontal rule separating the chat
// viewport from the input/picker area. It stays a constant 1 line in every
// state (zero layout jitter) while surfacing live activity, scroll state, or
// contextual keyboard hints.
func (m *Model) renderInputDivider() string {
	w := m.width
	if w <= 0 {
		return ""
	}

	ruleStyle := dividerRuleStyle
	var leftPlain, leftStyled string
	var rightPlain, rightStyled string

	switch {
	case m.thinkingMode:
		ruleStyle = dividerActiveStyle
		leftPlain = "✦ 思考视图"
		leftStyled = thinkingHeaderStyle.Render(leftPlain)
		rightPlain = "Ctrl+O 返回对话"
		rightStyled = dividerHintStyle.Render(rightPlain)

	case m.state == stateAwaitingConfirmation:
		ruleStyle = dividerConfirmStyle
		leftPlain = "⚠ 需要确认"
		leftStyled = confirmCardTitleStyle.Render(leftPlain)
		rightPlain = "y 允许 · a 本会话 · n 拒绝"
		rightStyled = dividerHintStyle.Render(rightPlain)

	case m.state == stateAskUserQuestion:
		ruleStyle = dividerConfirmStyle
		leftPlain = "? 等待回答"
		leftStyled = confirmStyle.Render(leftPlain)
		rightPlain = "↑↓ 选择 · Enter 确认 · Esc 取消"
		rightStyled = dividerHintStyle.Render(rightPlain)

	case m.state == stateSelectingModel:
		ruleStyle = dividerActiveStyle
		leftPlain = "◆ 切换模型"
		leftStyled = mcpOverlayTitle.Render(leftPlain)
		rightPlain = "输入过滤 · ↑↓ 选择 · Enter 确认 · Esc 取消"
		rightStyled = dividerHintStyle.Render(rightPlain)

	case m.state == stateSelectingSession:
		ruleStyle = dividerActiveStyle
		leftPlain = "◆ 历史会话"
		leftStyled = mcpOverlayTitle.Render(leftPlain)
		rightPlain = "↑↓ 选择 · Enter 切换 · Esc 取消"
		rightStyled = dividerHintStyle.Render(rightPlain)

	case turnRunning(m.state):
		ruleStyle = dividerActiveStyle
		act := m.chatview.LiveActivity()
		if act == "" {
			if m.state == stateWaiting {
				act = "等待响应…"
			} else {
				act = "生成中…"
			}
		}
		spin := m.statusbar.SpinnerFrame()
		leftPlain = spin + " " + act
		leftStyled = dividerActivityStyle.Render(leftPlain)
		if m.chatview.userScrolled {
			rightPlain = "↑ 历史浏览 · PgDn 回底部"
			rightStyled = dividerScrollBadgeStyle.Render(rightPlain)
		} else {
			rightPlain = "Ctrl+C 停止 · Ctrl+O 思考 · Ctrl+E 过程"
			rightStyled = dividerHintStyle.Render(rightPlain)
		}

	default:
		if m.chatview.userScrolled {
			leftPlain = "↑ 历史浏览"
			leftStyled = dividerScrollBadgeStyle.Render(leftPlain)
			rightPlain = "End / PgDn 回底部"
			rightStyled = dividerHintStyle.Render(rightPlain)
		} else {
			rightPlain = "Ctrl+O 思考 · Ctrl+E 过程 · Ctrl+S 复制 · / 命令"
			rightStyled = dividerHintStyle.Render(rightPlain)
		}
	}

	// Use w-2 inner width with 1-cell left/right breathing margin so the rule
	// looks framed and never writes a graphic glyph into the rightmost column.
	if w <= 2 {
		return ruleStyle.Render(strings.Repeat("─", w))
	}
	innerW := w - 2

	// Compose: " ── <left> ────...──── <right> ──"
	const edgeLead = 2
	leftW := lipgloss.Width(leftStyled)
	rightW := lipgloss.Width(rightStyled)

	// Drop right hints on narrow screens if both won't fit with at least a short rule.
	if rightW > 0 && leftW+rightW+edgeLead*2+6 > innerW {
		rightStyled = ""
		rightW = 0
	}
	// Truncate left label if still wider than terminal.
	if leftW > 0 && leftW+edgeLead*2+4 > innerW {
		maxLeft := max(innerW-edgeLead*2-4, 4)
		trunc := strutil.TruncateFitted(leftPlain, maxLeft)
		if turnRunning(m.state) {
			leftStyled = dividerActivityStyle.Render(trunc)
		} else {
			leftStyled = dividerHintStyle.Render(trunc)
		}
		leftW = lipgloss.Width(leftStyled)
	}

	var b strings.Builder
	b.WriteByte(' ')
	if leftW == 0 && rightW == 0 {
		b.WriteString(ruleStyle.Render(strings.Repeat("─", innerW)))
		return b.String()
	}

	if leftW > 0 && rightW > 0 {
		mid := max(innerW-edgeLead-1-leftW-1-1-rightW-1-edgeLead, 1)
		b.WriteString(ruleStyle.Render(strings.Repeat("─", edgeLead)))
		b.WriteByte(' ')
		b.WriteString(leftStyled)
		b.WriteByte(' ')
		b.WriteString(ruleStyle.Render(strings.Repeat("─", mid)))
		b.WriteByte(' ')
		b.WriteString(rightStyled)
		b.WriteByte(' ')
		b.WriteString(ruleStyle.Render(strings.Repeat("─", edgeLead)))
		return b.String()
	}

	if leftW > 0 {
		tail := max(innerW-edgeLead-1-leftW-1, 1)
		b.WriteString(ruleStyle.Render(strings.Repeat("─", edgeLead)))
		b.WriteByte(' ')
		b.WriteString(leftStyled)
		b.WriteByte(' ')
		b.WriteString(ruleStyle.Render(strings.Repeat("─", tail)))
		return b.String()
	}

	// Only right side present
	lead := max(innerW-edgeLead-1-rightW-1, 1)
	b.WriteString(ruleStyle.Render(strings.Repeat("─", lead)))
	b.WriteByte(' ')
	b.WriteString(rightStyled)
	b.WriteByte(' ')
	b.WriteString(ruleStyle.Render(strings.Repeat("─", edgeLead)))
	return b.String()
}
