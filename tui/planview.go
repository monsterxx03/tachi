package tui

import (
	"fmt"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/monsterxx03/tachi/agent/tools"
	"github.com/monsterxx03/tachi/pkg/strutil"
	"github.com/monsterxx03/tachi/session"
)

const planCardMinHeight = 3 // top border + header row + bottom border

type planEntry struct {
	key   string
	title string
	steps []tools.SavePlanStep
}

type pendingPlanCall struct {
	key     string
	params  tools.SavePlanParams
	hadPrev bool
	prev    planEntry
}

// PlanView tracks active (unfinished) SavePlan documents in the current session and
// renders a compact live progress card docked above the input divider. Each plan updates
// in place as SavePlan is called again, and removes itself automatically once every step
// reaches "completed" — mirroring Desktop's PlanInlineCard behaviour.
type PlanView struct {
	plans      []planEntry
	startedIDs map[string]bool            // SavePlan tool IDs seen on ToolCallStart
	pending    map[string]pendingPlanCall // in-flight SavePlan calls awaiting ToolResult

	rendered string
	height   int
	width    int
	maxH     int
	dirty    bool
}

func NewPlanView() PlanView {
	return PlanView{}
}

// Active reports whether at least one unfinished plan is being tracked.
func (p *PlanView) Active() bool {
	return len(p.plans) > 0
}

// Clear resets all active and pending plan state (e.g. on /new or session switch).
func (p *PlanView) Clear() {
	p.plans = nil
	p.startedIDs = nil
	p.pending = nil
	p.rendered = ""
	p.height = 0
	p.dirty = false
}

// MarkToolStart records a SavePlan tool call ID when ToolCallStart fires so
// subsequent ToolCallArgs can be recognised even if ToolName is omitted.
func (p *PlanView) MarkToolStart(toolName, toolID string) {
	if toolName != tools.ToolNameSavePlan || toolID == "" {
		return
	}
	if p.startedIDs == nil {
		p.startedIDs = make(map[string]bool)
	}
	p.startedIDs[toolID] = true
}

// ApplyArgs handles a SavePlan ToolCallArgs event. It immediately previews the
// updated plan state in the card and keeps a rollback snapshot in case the tool
// call fails on ToolResult. Final completion removal is deferred to ApplyResult
// so a failed SavePlan never falsely closes an active plan.
func (p *PlanView) ApplyArgs(toolID, toolName, argsJSON string) bool {
	isSavePlan := toolName == tools.ToolNameSavePlan || (toolID != "" && p.startedIDs[toolID])
	if !isSavePlan {
		return false
	}
	params, ok := parsePlanParams(argsJSON)
	if !ok {
		return false
	}
	key := planKey(params)
	entry := planEntry{
		key:   key,
		title: formatPlanTitle(params.Title),
		steps: params.Steps,
	}

	if toolID == "" {
		return p.applyFinal(entry)
	}

	if p.pending == nil {
		p.pending = make(map[string]pendingPlanCall)
	}
	prev, hadPrev := p.find(key)
	p.pending[toolID] = pendingPlanCall{
		key:     key,
		params:  params,
		hadPrev: hadPrev,
		prev:    prev,
	}
	p.upsert(entry)
	return true
}

// ApplyResult settles an in-flight SavePlan tool call. On success, a plan whose
// steps are all completed is removed so the card closes itself; on error, the
// optimistic preview from ApplyArgs is rolled back.
func (p *PlanView) ApplyResult(toolID string, isError bool) bool {
	delete(p.startedIDs, toolID)
	call, ok := p.pending[toolID]
	if !ok {
		return false
	}
	delete(p.pending, toolID)

	if isError {
		if call.hadPrev {
			p.upsert(call.prev)
		} else {
			p.remove(call.key)
		}
		return true
	}

	return p.applyFinal(planEntry{
		key:   call.key,
		title: formatPlanTitle(call.params.Title),
		steps: call.params.Steps,
	})
}

// ApplyUpdate applies a standalone plan update (e.g. ACP AgentEventPlanUpdated)
// directly without waiting for a separate ToolResult.
func (p *PlanView) ApplyUpdate(argsJSON string) bool {
	params, ok := parsePlanParams(argsJSON)
	if !ok {
		return false
	}
	return p.applyFinal(planEntry{
		key:   planKey(params),
		title: formatPlanTitle(params.Title),
		steps: params.Steps,
	})
}

// CancelPending rolls back any in-flight SavePlan calls that never received a
// ToolResult (for example when the user interrupts a turn with Ctrl+C).
func (p *PlanView) CancelPending() bool {
	if len(p.pending) == 0 && len(p.startedIDs) == 0 {
		return false
	}
	changed := false
	for _, call := range p.pending {
		if call.hadPrev {
			p.upsert(call.prev)
		} else {
			p.remove(call.key)
		}
		changed = true
	}
	p.pending = nil
	p.startedIDs = nil
	return changed
}

// LoadHistory replays recorded SavePlan tool calls from a resumed session so any
// unfinished plan reappears with its latest progress while finished plans stay closed.
func (p *PlanView) LoadHistory(sessionMsgs []session.Message) {
	p.Clear()
	toolResults := make(map[string]session.Message)
	for _, msg := range sessionMsgs {
		if msg.Type == session.MessageTypeToolResult {
			toolResults[msg.ToolCallID] = msg
		}
	}
	for _, msg := range sessionMsgs {
		if msg.Type != session.MessageTypeToolCall || msg.Name != tools.ToolNameSavePlan {
			continue
		}
		if res, ok := toolResults[msg.ToolCallID]; ok && res.IsError {
			continue
		}
		argsStr := convertSessionArgsToString(msg.Args)
		p.ApplyUpdate(argsStr)
	}
}

// SetLayout renders the card to fit within width and maxH lines and returns the
// exact rendered line height (0 when inactive or when maxH < planCardMinHeight).
func (p *PlanView) SetLayout(width, maxH int) int {
	if !p.Active() || width <= 0 || maxH < planCardMinHeight {
		p.rendered = ""
		p.height = 0
		p.width = width
		p.maxH = maxH
		p.dirty = false
		return 0
	}
	if !p.dirty && p.width == width && p.maxH == maxH && p.rendered != "" {
		return p.height
	}
	p.width = width
	p.maxH = maxH
	p.rendered = p.renderCard(width, maxH)
	if p.rendered == "" {
		p.height = 0
	} else {
		p.height = strings.Count(p.rendered, "\n") + 1
	}
	p.dirty = false
	return p.height
}

// View returns the cached rendered card (empty string when closed).
func (p *PlanView) View() string {
	return p.rendered
}

// Height returns the cached rendered height in terminal rows.
func (p *PlanView) Height() int {
	return p.height
}

func (p *PlanView) applyFinal(entry planEntry) bool {
	if planAllDone(entry.steps) {
		return p.remove(entry.key)
	}
	p.upsert(entry)
	return true
}

func (p *PlanView) find(key string) (planEntry, bool) {
	for _, e := range p.plans {
		if e.key == key {
			return e, true
		}
	}
	return planEntry{}, false
}

func (p *PlanView) upsert(entry planEntry) {
	for i, e := range p.plans {
		if e.key == entry.key {
			// Move updated plan to the end so it becomes the primary visible plan.
			p.plans = append(p.plans[:i], p.plans[i+1:]...)
			p.plans = append(p.plans, entry)
			p.dirty = true
			return
		}
	}
	p.plans = append(p.plans, entry)
	p.dirty = true
}

func (p *PlanView) remove(key string) bool {
	for i, e := range p.plans {
		if e.key == key {
			p.plans = append(p.plans[:i], p.plans[i+1:]...)
			p.dirty = true
			return true
		}
	}
	return false
}

func (p *PlanView) renderCard(width, maxH int) string {
	if len(p.plans) == 0 || maxH < planCardMinHeight {
		return ""
	}
	cur := p.plans[len(p.plans)-1]
	done, total := planStepCounts(cur.steps)

	cardW := max(width-2, 16)
	bodyW := max(cardW-4, 10)

	// Right side of header: progress bar + "done/total"
	countStr := fmt.Sprintf("%d/%d", done, total)
	rightPlain := countStr
	rightStyled := dimStyle.Render(countStr)
	barW := 0
	switch {
	case bodyW >= 44:
		barW = 10
	case bodyW >= 28:
		barW = 6
	}
	if barW > 0 {
		bar := renderPlanBar(done, total, barW)
		rightPlain = strings.Repeat("━", barW) + " " + countStr
		rightStyled = bar + " " + dimStyle.Render(countStr)
	}
	rightW := lipgloss.Width(rightPlain)

	// Left side of header: icon + title + optional extra-plan suffix
	extraSuffix := ""
	if len(p.plans) > 1 {
		extraSuffix = fmt.Sprintf(" (+%d)", len(p.plans)-1)
	}
	maxSteps := maxH - planCardMinHeight
	titleText := cur.title
	// In ultra-compact 1-row mode (maxSteps == 0), append the active step inline if room allows.
	inlineActive := ""
	if maxSteps == 0 {
		if act := activePlanStep(cur.steps); act != "" {
			inlineActive = " · " + act
		}
	}

	leftBudget := max(bodyW-rightW-2, 6)
	iconPrefix := "◆ "
	iconW := lipgloss.Width(iconPrefix)
	extraW := lipgloss.Width(extraSuffix)
	titleBudget := max(leftBudget-iconW-extraW, 4)

	var leftStyled string
	if inlineActive != "" {
		combined := strutil.TruncateFitted(titleText+inlineActive, titleBudget)
		if strings.HasPrefix(combined, titleText) {
			rest := combined[len(titleText):]
			leftStyled = planIconStyle.Render(iconPrefix) + planTitleStyle.Render(titleText) + subtextStyle.Render(rest)
		} else {
			leftStyled = planIconStyle.Render(iconPrefix) + planTitleStyle.Render(combined)
		}
	} else {
		truncTitle := strutil.TruncateFitted(titleText, titleBudget)
		leftStyled = planIconStyle.Render(iconPrefix) + planTitleStyle.Render(truncTitle)
	}
	if extraSuffix != "" {
		leftStyled += dimStyle.Render(extraSuffix)
	}

	leftW := lipgloss.Width(leftStyled)
	gap := max(bodyW-leftW-rightW, 1)

	var b strings.Builder
	b.WriteString(leftStyled)
	b.WriteString(strings.Repeat(" ", gap))
	b.WriteString(rightStyled)

	if maxSteps > 0 && len(cur.steps) > 0 {
		stepTextW := max(bodyW-4, 8)
		start, end, hidden := selectPlanStepWindow(cur.steps, maxSteps)
		for i := start; i < end; i++ {
			b.WriteByte('\n')
			b.WriteString(renderPlanStepRow(cur.steps[i], stepTextW))
		}
		if hidden > 0 {
			b.WriteByte('\n')
			b.WriteString("  " + dimStyle.Render(fmt.Sprintf("… 还有 %d 步", hidden)))
		}
	}

	rendered := planCardStyle.Width(cardW).Render(b.String())
	return " " + strings.ReplaceAll(rendered, "\n", "\n ")
}

func renderPlanBar(done, total, width int) string {
	if width <= 0 {
		return ""
	}
	filled := 0
	if total > 0 && done > 0 {
		filled = (done*width + total/2) / total
		if filled == 0 {
			filled = 1
		}
		if filled > width {
			filled = width
		}
	}
	var b strings.Builder
	if filled > 0 {
		b.WriteString(planBarFillStyle.Render(strings.Repeat("━", filled)))
	}
	if rem := width - filled; rem > 0 {
		b.WriteString(planBarEmptyStyle.Render(strings.Repeat("─", rem)))
	}
	return b.String()
}

func renderPlanStepRow(step tools.SavePlanStep, textW int) string {
	text := strutil.TruncateFitted(step.Content, textW)
	switch step.Status {
	case "completed":
		return "  " + planStepDoneIconStyle.Render("✓") + " " + planStepDoneTextStyle.Render(text)
	case "in_progress":
		return "  " + planStepActiveIconStyle.Render("▶") + " " + planStepActiveTextStyle.Render(text)
	default:
		return "  " + planStepPendingIconStyle.Render("○") + " " + planStepPendingTextStyle.Render(text)
	}
}

// selectPlanStepWindow picks a slice [start, end) of steps that fits inside maxLines,
// anchored around the first in_progress (or pending) step so the current step stays visible.
func selectPlanStepWindow(steps []tools.SavePlanStep, maxLines int) (start, end, hidden int) {
	n := len(steps)
	if n <= maxLines {
		return 0, n, 0
	}
	if maxLines <= 1 {
		idx := focusPlanStepIndex(steps)
		return idx, idx + 1, 0
	}
	visible := maxLines - 1 // reserve 1 row for "… 还有 N 步"
	focus := focusPlanStepIndex(steps)
	start = max(focus-visible/2, 0)
	if start+visible > n {
		start = n - visible
	}
	end = start + visible
	hidden = n - visible
	return start, end, hidden
}

func focusPlanStepIndex(steps []tools.SavePlanStep) int {
	for i, s := range steps {
		if s.Status == "in_progress" {
			return i
		}
	}
	for i, s := range steps {
		if s.Status != "completed" {
			return i
		}
	}
	return 0
}

func activePlanStep(steps []tools.SavePlanStep) string {
	for _, s := range steps {
		if s.Status == "in_progress" {
			return s.Content
		}
	}
	return ""
}

func parsePlanParams(argsJSON string) (tools.SavePlanParams, bool) {
	params, ok := tools.PlanFromToolArgs(argsJSON)
	if !ok {
		return tools.SavePlanParams{}, false
	}
	steps := make([]tools.SavePlanStep, 0, len(params.Steps))
	for _, s := range params.Steps {
		content := strings.TrimSpace(s.Content)
		if content == "" {
			continue
		}
		status := strings.TrimSpace(s.Status)
		if status == "" {
			status = "pending"
		}
		steps = append(steps, tools.SavePlanStep{
			Content: content,
			Status:  status,
		})
	}
	if len(steps) == 0 {
		return tools.SavePlanParams{}, false
	}
	params.Steps = steps
	return params, true
}

func planKey(p tools.SavePlanParams) string {
	if id := strings.TrimSpace(p.PlanID); id != "" {
		return id
	}
	if t := strings.TrimSpace(p.Title); t != "" {
		return t
	}
	return "default"
}

func formatPlanTitle(raw string) string {
	t := strings.TrimSpace(raw)
	if t == "" || t == "Plan" {
		return "执行计划"
	}
	return t
}

func planStepCounts(steps []tools.SavePlanStep) (done, total int) {
	total = len(steps)
	for _, s := range steps {
		if s.Status == "completed" {
			done++
		}
	}
	return done, total
}

func planAllDone(steps []tools.SavePlanStep) bool {
	if len(steps) == 0 {
		return false
	}
	for _, s := range steps {
		if s.Status != "completed" {
			return false
		}
	}
	return true
}
