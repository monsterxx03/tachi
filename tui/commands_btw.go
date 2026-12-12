package tui

import (
	"context"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/monsterxx03/tachi/agent"
	"github.com/monsterxx03/tachi/agent/tools"
)

// btwEventMsg / btwDoneMsg carry a side question's stream into the update loop.
//
// gen is the note's generation: a note cancelled by /new or by switching sessions must not
// keep writing into a chat view it no longer belongs to, and it is checked exactly like the
// turn's own streamGen.
type btwEventMsg struct {
	gen   int
	event agent.AgentEvent
}

type btwDoneMsg struct{ gen int }

// handleBtwCommand implements /btw: answer a side question about this conversation without
// adding anything to it.
//
// What it reads is m.history — the conversation as the NEXT turn would send it — so the
// question understands exactly what the model already knows, and the request is almost
// entirely a prefix-cache hit. What it writes is nothing: the run is a fork with no session
// manager behind it (see agent.RunBtwStream), so the note cannot reach the session file, the
// turn state or the checkpoints, and the next real turn's prefix is unchanged.
func (m *Model) handleBtwCommand() tea.Cmd {
	question := strings.TrimSpace(strings.TrimPrefix(m.subcommandInput, "/btw"))
	if question == "" {
		m.chatview.AddMessage(chatMessage{
			Role:    "assistant",
			Content: "用法: /btw <问题> — 顺便问一句，回答显示成旁注，不写进对话历史",
		})
		return nil
	}
	if m.btwRunning {
		m.chatview.AddMessage(chatMessage{
			Role:    "assistant",
			Content: "上一个旁注还在回答，等它说完再问。",
		})
		return nil
	}
	if m.agent == nil {
		m.chatview.AddMessage(chatMessage{
			Role:    "assistant",
			Content: "模型还没准备好，暂时问不了旁注。",
		})
		return nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	m.btwGen++
	m.btwCancel = cancel
	m.btwRunning = true
	m.btwCh = m.agent.RunBtwStream(ctx, question, m.history, m.systemPrompt)
	m.chatview.StartBtw(question)
	return m.nextBtwEvent()
}

// nextBtwEvent waits for one event of the note's stream. It is deliberately a separate loop
// from nextEvent: the note shares neither the turn's channel nor its generation, so a real
// turn and a side question can be in flight at the same time without either seeing the
// other's events.
func (m *Model) nextBtwEvent() tea.Cmd {
	ch := m.btwCh
	gen := m.btwGen
	return func() tea.Msg {
		ev, ok := <-ch
		if !ok {
			return btwDoneMsg{gen: gen}
		}
		return btwEventMsg{gen: gen, event: ev}
	}
}

// handleBtwEvent folds one event of the note's stream into the chat view and asks for the
// next. Thinking deltas are dropped on purpose: the note shows what it concluded, and a
// second thinking rail next to the turn's would be the one part of a note that reads like a
// turn.
func (m *Model) handleBtwEvent(ev agent.AgentEvent) tea.Cmd {
	switch ev.Type {
	case agent.AgentEventTextDelta:
		m.chatview.AppendBtwDelta(ev.TextDelta)
	case agent.AgentEventToolCallArgs:
		m.chatview.AddBtwTool(tools.ToolArgsSummary(ev.ToolName, ev.ToolArgs))
	case agent.AgentEventToolResult:
		if ev.ToolIsError {
			m.chatview.AddBtwTool("✗ " + ev.ToolName + " 失败")
		}
	case agent.AgentEventError:
		detail := "旁注回答失败"
		if ev.Result != nil && ev.Result.Error != nil {
			detail = ev.Result.Error.Error()
		}
		m.finishBtw(detail)
		return nil
	case agent.AgentEventTurnComplete:
		m.finishBtw("")
		return nil
	}
	return m.nextBtwEvent()
}

// finishBtw closes the note. errMsg, when non-empty, is drawn inside the block instead of
// being appended as a separate error bubble — the failure belongs to the note.
func (m *Model) finishBtw(errMsg string) {
	if m.btwCancel != nil {
		m.btwCancel()
		m.btwCancel = nil
	}
	m.btwRunning = false
	m.btwCh = nil
	m.chatview.FinishBtw(errMsg)
}

// cancelBtw abandons an in-flight note (a new conversation, a session switch). The generation
// bump makes any event already in flight stale; the drain keeps the producing goroutine from
// blocking on a channel nobody reads any more.
func (m *Model) cancelBtw() {
	if m.btwCancel != nil {
		m.btwCancel()
		m.btwCancel = nil
	}
	if !m.btwRunning {
		return
	}
	m.btwGen++
	m.btwRunning = false
	if ch := m.btwCh; ch != nil {
		m.btwCh = nil
		go func() {
			for range ch {
			}
		}()
	}
	// The note's block is left on screen saying so: a note that silently disappears reads like
	// a bug, and the question itself is worth keeping visible.
	m.chatview.FinishBtw("已取消")
}
