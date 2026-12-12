package agent

import (
	"context"
	"strings"
	"testing"

	"github.com/monsterxx03/tachi/agent/tools"
	"github.com/monsterxx03/tachi/llm"
)

// btwProvider records the request a side question actually sent — the messages and the tool
// names — and answers with a fixed sequence.
type btwProvider struct {
	seq      []llm.StreamEvent
	sent     []llm.Message
	toolName []string
}

func (p *btwProvider) Name() string         { return "anthropic" }
func (p *btwProvider) ProviderName() string { return "btw-test" }
func (p *btwProvider) Model() string        { return "mock-model" }

func (p *btwProvider) CreateChat(context.Context, []llm.Message, []llm.Tool, llm.ChatOptions) (*llm.Response, error) {
	return &llm.Response{Content: "title"}, nil
}

func (p *btwProvider) CreateChatStream(_ context.Context, messages []llm.Message, ts []llm.Tool, _ llm.ChatOptions) (<-chan llm.StreamEvent, error) {
	p.sent = messages
	p.toolName = p.toolName[:0]
	for _, t := range ts {
		p.toolName = append(p.toolName, t.Name)
	}
	ch := make(chan llm.StreamEvent, len(p.seq)+1)
	for _, ev := range p.seq {
		ch <- ev
	}
	close(ch)
	return ch, nil
}

func btwSent(p *btwProvider) string {
	var b strings.Builder
	for _, m := range p.sent {
		b.WriteString(m.Content)
		b.WriteByte('\n')
	}
	return b.String()
}

// The question is answered in the context of the conversation: the history is the request's
// prefix, and the note's own instruction rides on whichever system message is already there.
func TestBtwCarriesTheConversationAndItsInstruction(t *testing.T) {
	prov := &btwProvider{seq: textSeq("答")}
	a := newTestAgent(t, prov)

	history := []llm.Message{
		{Role: "system", Content: "You are Tachi."},
		{Role: "user", Content: "前面问了什么"},
		{Role: "assistant", Content: "前面答了什么"},
	}
	drainAgentEvents(a.RunBtwStream(context.Background(), "那这个呢", history, "SYSTEM-ARG"))

	sent := btwSent(prov)
	for _, want := range []string{"You are Tachi.", "前面问了什么", "前面答了什么", "那这个呢", "Side question (/btw)"} {
		if !strings.Contains(sent, want) {
			t.Errorf("request is missing %q:\n%s", want, sent)
		}
	}
	// The history's own system message is the one extended — the argument is not inserted as a
	// second system message.
	if strings.Contains(sent, "SYSTEM-ARG") {
		t.Errorf("a second system prompt was inserted:\n%s", sent)
	}
	// The caller's history is copied, not mutated.
	if history[0].Content != "You are Tachi." {
		t.Errorf("RunBtwStream mutated the caller's history: %q", history[0].Content)
	}
}

// A side question is a note, not a turn: nothing reaches the session.
func TestBtwWritesNothingToTheSession(t *testing.T) {
	prov := &btwProvider{seq: textSeq("答")}
	fake := &fakeSessionManager{}
	a := newTestAgent(t, prov, func(a *AIAgent) { a.SetSessionManager(fake) })

	result, events := drainAgentEvents(a.RunBtwStream(context.Background(), "q", nil, "You are Tachi."))
	if result == nil || result.Error != nil {
		t.Fatalf("side question failed: %+v", result)
	}
	if len(fake.messages) != 0 {
		t.Errorf("session got %d records from a side question, want none", len(fake.messages))
	}
	for _, ev := range events {
		if ev.Type == AgentEventSessionTitle {
			t.Error("a side question generated a session title")
		}
	}
	if a.currentRun != nil {
		t.Error("a side question published itself as the session's current run")
	}
}

// Only the whitelist reaches the model — in particular no Write/Edit.
func TestBtwOffersOnlyItsWhitelist(t *testing.T) {
	prov := &btwProvider{seq: textSeq("答")}
	a := newTestAgent(t, prov)
	for _, name := range []string{tools.ToolNameRead, tools.ToolNameBash, tools.ToolNameWrite, tools.ToolNameEdit, "SavePlan"} {
		a.Config.ToolRegistry.Register(&stubTool{name: name})
	}

	drainAgentEvents(a.RunBtwStream(context.Background(), "q", nil, "You are Tachi."))

	got := map[string]bool{}
	for _, name := range prov.toolName {
		got[name] = true
	}
	if !got[tools.ToolNameRead] || !got[tools.ToolNameBash] {
		t.Errorf("tools = %v, want the read tools and Bash", prov.toolName)
	}
	for _, forbidden := range []string{tools.ToolNameWrite, tools.ToolNameEdit, "SavePlan"} {
		if got[forbidden] {
			t.Errorf("%s reached a side question's tool list: %v", forbidden, prov.toolName)
		}
	}
}
