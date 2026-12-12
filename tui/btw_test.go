package tui

import (
	"strings"
	"testing"

	"github.com/monsterxx03/tachi/agent"
)

// The note is its own kind of block: a railed aside with a label and the question in its
// header, so it can never be mistaken for a turn.
func TestBtwNoteRendersAsAnAside(t *testing.T) {
	c := NewChatView()
	c.SetSize(80, 40)
	c.StartBtw("为什么这里要加锁？")
	if len(c.items) != 1 {
		t.Fatalf("transcript got %d items, want the note", len(c.items))
	}
	if got := c.items[0].msg.Role; got != "btw" {
		t.Fatalf("role = %q, want btw", got)
	}

	c.AppendBtwDelta("因为两个 goroutine 会同时写这个 map。")
	c.AddBtwTool("ReadFile agent/agent_loop.go")

	out := c.renderMessageContent(c.items[0].msg, 78)
	for _, want := range []string{"旁注", "为什么这里要加锁？", "两个 goroutine", "ReadFile agent/agent_loop.go", "│"} {
		if !strings.Contains(out, want) {
			t.Errorf("note render is missing %q:\n%s", want, out)
		}
	}
	if !strings.Contains(out, "回答中") {
		t.Errorf("a running note should say so:\n%s", out)
	}

	c.FinishBtw("")
	if c.items[0].msg.BtwRunning {
		t.Error("FinishBtw left the note running")
	}
	if out := c.renderMessageContent(c.items[0].msg, 78); strings.Contains(out, "回答中") {
		t.Errorf("a finished note should not say 回答中:\n%s", out)
	}
}

// The answer is the only part rendered as markdown; the failure, when there is one, belongs
// inside the block rather than as a separate error bubble.
func TestBtwNoteCarriesItsOwnError(t *testing.T) {
	c := NewChatView()
	c.SetSize(80, 40)
	c.StartBtw("q")
	c.FinishBtw("provider 挂了")
	out := c.renderMessageContent(c.items[0].msg, 78)
	if !strings.Contains(out, "provider 挂了") {
		t.Errorf("note render dropped the error:\n%s", out)
	}
}

// The note's stream writes into the note and nowhere else: no turn state, no assistant
// bubble. TurnComplete closes it.
func TestBtwStreamFillsOnlyTheNote(t *testing.T) {
	m := testModel()
	m.btwCh = make(chan agent.AgentEvent, 4)
	m.btwRunning = true
	m.btwGen = 1
	m.chatview.StartBtw("这是啥")

	m.handleBtwEvent(agent.AgentEvent{Type: agent.AgentEventTextDelta, TextDelta: "这是答案"})
	m.handleBtwEvent(agent.AgentEvent{
		Type: agent.AgentEventToolCallArgs, ToolName: "ReadFile",
		ToolArgs: `{"path":"README.md"}`,
	})
	m.handleBtwEvent(agent.AgentEvent{Type: agent.AgentEventToolResult, ToolName: "ReadFile"})
	m.handleBtwEvent(agent.AgentEvent{Type: agent.AgentEventTurnComplete})

	if len(m.chatview.items) != 1 {
		t.Fatalf("transcript got %d items, want only the note", len(m.chatview.items))
	}
	note := m.chatview.items[0].msg
	if !strings.Contains(note.Content, "这是答案") {
		t.Errorf("note content = %q, want the streamed answer", note.Content)
	}
	if len(note.BtwTools) != 1 || !strings.Contains(note.BtwTools[0], "README.md") {
		t.Errorf("note tools = %v, want one ReadFile line", note.BtwTools)
	}
	if note.BtwRunning {
		t.Error("TurnComplete left the note running")
	}
	if m.btwRunning {
		t.Error("TurnComplete left the model's note flag set")
	}
	assertState(t, m, stateIdle)
}

// Abandoning a note (a new conversation, a session switch) bumps the generation, so an event
// already in flight cannot write into the view it no longer belongs to.
func TestCancelBtwMakesInFlightEventsStale(t *testing.T) {
	m := testModel()
	m.btwCh = make(chan agent.AgentEvent, 1)
	m.btwRunning = true
	m.btwGen = 3
	m.chatview.StartBtw("q")

	m.cancelBtw()
	if m.btwRunning {
		t.Error("cancelBtw left the note running")
	}
	if m.btwGen != 4 {
		t.Errorf("btwGen = %d, want it bumped to 4", m.btwGen)
	}

	// A message from the abandoned run carries the old generation and is dropped.
	if _, cmd := m.Update(btwEventMsg{gen: 3, event: agent.AgentEvent{Type: agent.AgentEventTextDelta, TextDelta: "迟到的"}}); cmd != nil {
		t.Error("a stale note event should be ignored, not consumed")
	}
	if content := m.chatview.items[0].msg.Content; content != "" {
		t.Errorf("stale event wrote %q into the note", content)
	}
}

// A note that is still being written may be what the reader is waiting on: Ctrl+C stops it
// first, and only a second Ctrl+C quits. A stuck side question must not leave quitting as the
// only way out.
func TestCtrlCStopsANoteBeforeQuitting(t *testing.T) {
	m := testModel()
	ch := make(chan agent.AgentEvent, 1)
	ch <- agent.AgentEvent{Type: agent.AgentEventTextDelta, TextDelta: "late"}
	close(ch)
	m.btwCh = ch
	m.btwRunning = true
	m.btwGen = 1
	m.chatview.StartBtw("q")

	if _, _ = m.handleCtrlC(); m.btwRunning {
		t.Fatal("Ctrl+C left the note running")
	}
	if !strings.Contains(m.chatview.items[0].msg.BtwError, "已取消") {
		t.Errorf("note error = %q, want it to say it was cancelled", m.chatview.items[0].msg.BtwError)
	}
}

// /btw with no question is a usage hint and must not start a run.
func TestBtwCommandWithoutQuestionShowsUsage(t *testing.T) {
	m := testModel()
	m.subcommandInput = "/btw"
	if cmd := m.handleBtwCommand(); cmd != nil {
		t.Error("an empty /btw should not start a run")
	}
	if len(m.chatview.items) != 1 || !strings.Contains(m.chatview.items[0].msg.Content, "用法") {
		t.Fatalf("want a usage hint, got %+v", m.chatview.items)
	}
}

// The command is advertised in the TUI and finds its handler.
func TestBtwCommandIsRegistered(t *testing.T) {
	cmd := findCommand("/btw")
	if cmd == nil {
		t.Fatal("/btw is not a known TUI command")
	}
	found := false
	for _, c := range matchCommands("/bt") {
		if c.Name == "/btw" {
			found = true
		}
	}
	if !found {
		t.Error("/btw is missing from completion")
	}
}
