package tui

import (
	"encoding/json"
	"strings"
	"testing"

	"charm.land/lipgloss/v2"
	"github.com/monsterxx03/tachi/agent"
	"github.com/monsterxx03/tachi/agent/tools"
	"github.com/monsterxx03/tachi/session"
)

func mustMarshalPlan(t *testing.T, p tools.SavePlanParams) string {
	t.Helper()
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatalf("marshal plan: %v", err)
	}
	return string(b)
}

func TestPlanView_LifecycleAndAutoClose(t *testing.T) {
	pv := NewPlanView()
	if pv.Active() {
		t.Fatal("new PlanView should be inactive")
	}

	args1 := mustMarshalPlan(t, tools.SavePlanParams{
		PlanID:  "plan-1",
		Title:   "实现计划卡片",
		Content: "详细说明",
		Steps: []tools.SavePlanStep{
			{Content: "设计数据结构", Status: "in_progress"},
			{Content: "实现界面渲染", Status: "pending"},
			{Content: "补充测试", Status: "pending"},
		},
	})

	pv.MarkToolStart(tools.ToolNameSavePlan, "tc-1")
	if !pv.ApplyArgs("tc-1", tools.ToolNameSavePlan, args1) {
		t.Fatal("ApplyArgs should accept SavePlan args")
	}
	if !pv.Active() {
		t.Fatal("PlanView should be active after first SavePlan")
	}
	if !pv.ApplyResult("tc-1", false) {
		t.Fatal("ApplyResult should settle pending SavePlan")
	}

	h := pv.SetLayout(80, 12)
	if h != 6 { // border top + header + 3 steps + border bottom
		t.Fatalf("expected height 6, got %d:\n%s", h, pv.View())
	}
	out := pv.View()
	for _, want := range []string{"实现计划卡片", "0/3", "▶", "设计数据结构", "○", "实现界面渲染"} {
		if !strings.Contains(out, want) {
			t.Errorf("expected card to contain %q, got:\n%s", want, out)
		}
	}

	// Update progress in place with same plan_id (even with reworded title).
	args2 := mustMarshalPlan(t, tools.SavePlanParams{
		PlanID:  "plan-1",
		Title:   "实现计划卡片（进行中）",
		Content: "详细说明",
		Steps: []tools.SavePlanStep{
			{Content: "设计数据结构", Status: "completed"},
			{Content: "实现界面渲染", Status: "in_progress"},
			{Content: "补充测试", Status: "pending"},
		},
	})
	pv.MarkToolStart(tools.ToolNameSavePlan, "tc-2")
	pv.ApplyArgs("tc-2", tools.ToolNameSavePlan, args2)
	pv.ApplyResult("tc-2", false)

	if len(pv.plans) != 1 {
		t.Fatalf("expected 1 plan updated in place, got %d", len(pv.plans))
	}
	pv.SetLayout(80, 12)
	out = pv.View()
	for _, want := range []string{"实现计划卡片（进行中）", "1/3", "✓", "▶"} {
		if !strings.Contains(out, want) {
			t.Errorf("expected updated card to contain %q, got:\n%s", want, out)
		}
	}

	// Final SavePlan with all steps completed auto-closes on successful ToolResult.
	args3 := mustMarshalPlan(t, tools.SavePlanParams{
		PlanID:  "plan-1",
		Title:   "实现计划卡片",
		Content: "详细说明",
		Steps: []tools.SavePlanStep{
			{Content: "设计数据结构", Status: "completed"},
			{Content: "实现界面渲染", Status: "completed"},
			{Content: "补充测试", Status: "completed"},
		},
	})
	pv.MarkToolStart(tools.ToolNameSavePlan, "tc-3")
	pv.ApplyArgs("tc-3", tools.ToolNameSavePlan, args3)
	// Still active until ToolResult confirms success.
	if !pv.Active() {
		t.Fatal("PlanView should wait for successful ToolResult before auto-closing")
	}
	pv.ApplyResult("tc-3", false)
	if pv.Active() {
		t.Fatal("PlanView should auto-close when all steps are completed")
	}
	if h := pv.SetLayout(80, 12); h != 0 || pv.View() != "" {
		t.Fatalf("closed PlanView should render empty (h=%d, view=%q)", h, pv.View())
	}
}

func TestPlanView_ErrorRollbackPreservesExistingPlan(t *testing.T) {
	pv := NewPlanView()
	args1 := mustMarshalPlan(t, tools.SavePlanParams{
		PlanID:  "p1",
		Title:   "部署任务",
		Content: "doc",
		Steps: []tools.SavePlanStep{
			{Content: "步骤一", Status: "in_progress"},
			{Content: "步骤二", Status: "pending"},
		},
	})
	pv.ApplyArgs("tc-1", tools.ToolNameSavePlan, args1)
	pv.ApplyResult("tc-1", false)

	// A failed SavePlan claiming all completed must NOT close the existing plan.
	badArgs := mustMarshalPlan(t, tools.SavePlanParams{
		PlanID:  "p1",
		Title:   "部署任务",
		Content: "",
		Steps: []tools.SavePlanStep{
			{Content: "步骤一", Status: "completed"},
			{Content: "步骤二", Status: "completed"},
		},
	})
	pv.ApplyArgs("tc-2", tools.ToolNameSavePlan, badArgs)
	pv.ApplyResult("tc-2", true)

	if !pv.Active() {
		t.Fatal("failed SavePlan must not close existing plan")
	}
	pv.SetLayout(80, 12)
	if !strings.Contains(pv.View(), "0/2") {
		t.Fatalf("expected rollback to 0/2, got:\n%s", pv.View())
	}
}

func TestPlanView_LoadHistory(t *testing.T) {
	pv := NewPlanView()
	unfinished := mustMarshalPlan(t, tools.SavePlanParams{
		PlanID:  "p-open",
		Title:   "未完成计划",
		Content: "doc",
		Steps: []tools.SavePlanStep{
			{Content: "一步", Status: "completed"},
			{Content: "二步", Status: "in_progress"},
		},
	})
	finished1 := mustMarshalPlan(t, tools.SavePlanParams{
		PlanID:  "p-done",
		Title:   "已完成计划",
		Content: "doc",
		Steps: []tools.SavePlanStep{
			{Content: "旧步", Status: "pending"},
		},
	})
	finished2 := mustMarshalPlan(t, tools.SavePlanParams{
		PlanID:  "p-done",
		Title:   "已完成计划",
		Content: "doc",
		Steps: []tools.SavePlanStep{
			{Content: "旧步", Status: "completed"},
		},
	})

	pv.LoadHistory([]session.Message{
		{Type: session.MessageTypeToolCall, Name: tools.ToolNameSavePlan, ToolCallID: "c1", Args: finished1},
		{Type: session.MessageTypeToolResult, ToolCallID: "c1", Result: "ok"},
		{Type: session.MessageTypeToolCall, Name: tools.ToolNameSavePlan, ToolCallID: "c2", Args: finished2},
		{Type: session.MessageTypeToolResult, ToolCallID: "c2", Result: "ok"},
		{Type: session.MessageTypeToolCall, Name: tools.ToolNameSavePlan, ToolCallID: "c3", Args: unfinished},
		{Type: session.MessageTypeToolResult, ToolCallID: "c3", Result: "ok"},
	})

	if !pv.Active() || len(pv.plans) != 1 || pv.plans[0].title != "未完成计划" {
		t.Fatalf("expected only unfinished plan restored, got %+v", pv.plans)
	}
}

func TestPlanView_WindowingRespectsMaxHeight(t *testing.T) {
	pv := NewPlanView()
	args := mustMarshalPlan(t, tools.SavePlanParams{
		PlanID:  "p-long",
		Title:   "长计划",
		Content: "doc",
		Steps: []tools.SavePlanStep{
			{Content: "步骤 1", Status: "completed"},
			{Content: "步骤 2", Status: "completed"},
			{Content: "步骤 3", Status: "completed"},
			{Content: "步骤 4", Status: "in_progress"},
			{Content: "步骤 5", Status: "pending"},
			{Content: "步骤 6", Status: "pending"},
			{Content: "步骤 7", Status: "pending"},
		},
	})
	pv.ApplyUpdate(args)

	const maxH = 6 // 3 chrome + 3 step rows (2 steps + "… 还有 N 步")
	h := pv.SetLayout(70, maxH)
	if h != maxH {
		t.Fatalf("expected exact height %d, got %d:\n%s", maxH, h, pv.View())
	}
	out := pv.View()
	if !strings.Contains(out, "步骤 4") {
		t.Errorf("windowed card should keep active step visible, got:\n%s", out)
	}
	if !strings.Contains(out, "还有") {
		t.Errorf("windowed card should indicate hidden steps, got:\n%s", out)
	}
	// Verify every rendered line fits within terminal width.
	for line := range strings.SplitSeq(out, "\n") {
		if w := lipgloss.Width(line); w > 70 {
			t.Errorf("line width %d exceeds terminal width 70: %q", w, line)
		}
	}
}

func TestModel_SavePlanCardUpdatesAndAutoCloses(t *testing.T) {
	m := testModel()
	m.width = 90
	m.height = 28
	m.layout()
	baseChatH := m.chatview.height

	args1 := mustMarshalPlan(t, tools.SavePlanParams{
		PlanID:  "plan-tui",
		Title:   "修复终端计划卡片",
		Content: "plan doc",
		Steps: []tools.SavePlanStep{
			{Content: "接入事件", Status: "in_progress"},
			{Content: "跑完测试", Status: "pending"},
		},
	})
	m.handleAgentEvent(agent.AgentEvent{
		Type:     agent.AgentEventToolCallStart,
		ToolName: tools.ToolNameSavePlan,
		ToolID:   "sp-1",
	})
	m.handleAgentEvent(agent.AgentEvent{
		Type:     agent.AgentEventToolCallArgs,
		ToolName: tools.ToolNameSavePlan,
		ToolID:   "sp-1",
		ToolArgs: args1,
	})
	m.handleAgentEvent(agent.AgentEvent{
		Type:        agent.AgentEventToolResult,
		ToolName:    tools.ToolNameSavePlan,
		ToolID:      "sp-1",
		ToolResult:  "saved",
		ToolIsError: false,
	})

	if !m.planView.Active() {
		t.Fatal("expected plan card to be active")
	}
	if m.chatview.height >= baseChatH {
		t.Fatalf("expected chatview height (%d) to shrink below %d when plan card opens", m.chatview.height, baseChatH)
	}
	view := m.View().Content
	if !strings.Contains(view, "修复终端计划卡片") || !strings.Contains(view, "0/2") {
		t.Fatalf("expected View to render plan card, got:\n%s", view)
	}
	if lines := strings.Count(view, "\n") + 1; lines != m.height {
		t.Fatalf("expected View height %d, got %d", m.height, lines)
	}
	// Successful SavePlan should not emit a noisy raw SavePlan tool line in chatview.
	if strings.Contains(m.chatview.View(), "SavePlan") {
		t.Fatalf("successful SavePlan should not render raw tool line in chatview:\n%s", m.chatview.View())
	}

	// Complete all steps → card auto-closes and chatview reclaims height.
	args2 := mustMarshalPlan(t, tools.SavePlanParams{
		PlanID:  "plan-tui",
		Title:   "修复终端计划卡片",
		Content: "plan doc",
		Steps: []tools.SavePlanStep{
			{Content: "接入事件", Status: "completed"},
			{Content: "跑完测试", Status: "completed"},
		},
	})
	m.handleAgentEvent(agent.AgentEvent{
		Type:     agent.AgentEventToolCallStart,
		ToolName: tools.ToolNameSavePlan,
		ToolID:   "sp-2",
	})
	m.handleAgentEvent(agent.AgentEvent{
		Type:     agent.AgentEventToolCallArgs,
		ToolName: tools.ToolNameSavePlan,
		ToolID:   "sp-2",
		ToolArgs: args2,
	})
	m.handleAgentEvent(agent.AgentEvent{
		Type:        agent.AgentEventToolResult,
		ToolName:    tools.ToolNameSavePlan,
		ToolID:      "sp-2",
		ToolResult:  "saved",
		ToolIsError: false,
	})

	if m.planView.Active() {
		t.Fatal("expected plan card to auto-close when all steps complete")
	}
	if m.chatview.height != baseChatH {
		t.Fatalf("expected chatview height restored to %d, got %d", baseChatH, m.chatview.height)
	}
	viewAfter := m.View().Content
	if strings.Contains(viewAfter, "修复终端计划卡片") {
		t.Fatalf("closed plan card should not appear in View:\n%s", viewAfter)
	}
	if lines := strings.Count(viewAfter, "\n") + 1; lines != m.height {
		t.Fatalf("expected View height %d after close, got %d", m.height, lines)
	}
}
