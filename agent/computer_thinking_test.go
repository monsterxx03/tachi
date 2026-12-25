package agent

import (
	"context"
	"testing"

	"github.com/monsterxx03/tachi/agent/tools"
	"github.com/monsterxx03/tachi/config"
	"github.com/monsterxx03/tachi/llm"
)

type thinkingStubProvider struct {
	providerType string
	model        string
}

func (p *thinkingStubProvider) Name() string         { return p.providerType }
func (p *thinkingStubProvider) ProviderName() string { return p.providerType }
func (p *thinkingStubProvider) Model() string        { return p.model }
func (p *thinkingStubProvider) CreateChat(context.Context, []llm.Message, []llm.Tool, llm.ChatOptions) (*llm.Response, error) {
	return &llm.Response{}, nil
}
func (p *thinkingStubProvider) CreateChatStream(context.Context, []llm.Message, []llm.Tool, llm.ChatOptions) (<-chan llm.StreamEvent, error) {
	ch := make(chan llm.StreamEvent)
	close(ch)
	return ch, nil
}

func TestFastComputerChatOptionsByProvider(t *testing.T) {
	off := false
	on := true

	t.Run("Anthropic lowers effort to low without disabling thinking", func(t *testing.T) {
		p := &thinkingStubProvider{providerType: config.ProviderTypeAnthropic, model: "claude-opus-4-6"}
		got := fastComputerChatOptions(llm.ChatOptions{ThinkingEffort: "high"}, p, nil)
		if got.Thinking != nil && !*got.Thinking {
			t.Fatal("Anthropic must never disable thinking mid-turn")
		}
		if got.ThinkingEffort != "low" {
			t.Errorf("effort = %q, want low", got.ThinkingEffort)
		}
		// Already low: unchanged.
		same := fastComputerChatOptions(llm.ChatOptions{ThinkingEffort: "low"}, p, nil)
		if same.ThinkingEffort != "low" || same.Thinking != nil {
			t.Errorf("already low should stay unchanged: %+v", same)
		}
	})

	t.Run("OpenAI Responses disables thinking when model accepts none", func(t *testing.T) {
		p := &thinkingStubProvider{providerType: config.ProviderTypeOpenAIResponses, model: "gpt-6-luna"}
		got := fastComputerChatOptions(llm.ChatOptions{ThinkingEffort: "high"}, p, nil)
		if got.Thinking == nil || *got.Thinking {
			t.Fatalf("expected thinking=false, got %+v", got)
		}
		if got.ThinkingEffort != "" {
			t.Errorf("effort = %q, want empty when disabled", got.ThinkingEffort)
		}
	})

	t.Run("OpenAI Responses falls back to low when model rejects none", func(t *testing.T) {
		p := &thinkingStubProvider{providerType: config.ProviderTypeOpenAIResponses, model: "gpt-6-astra"}
		got := fastComputerChatOptions(llm.ChatOptions{ThinkingEffort: "high"}, p, llm.ModelThinkingEfforts("gpt-6-astra"))
		if got.Thinking != nil && !*got.Thinking {
			t.Fatal("gpt-6-astra rejects none; must not disable thinking")
		}
		if got.ThinkingEffort != "low" {
			t.Errorf("effort = %q, want low", got.ThinkingEffort)
		}
	})

	t.Run("DeepSeek disables thinking when none is supported", func(t *testing.T) {
		p := &thinkingStubProvider{providerType: config.ProviderTypeOpenAI, model: "deepseek-v4-pro"}
		got := fastComputerChatOptions(llm.ChatOptions{Thinking: &on, ThinkingEffort: "high"}, p, nil)
		if got.Thinking == nil || *got.Thinking {
			t.Fatalf("expected DeepSeek thinking=false, got %+v", got)
		}
		if got.ThinkingEffort != "" {
			t.Errorf("effort = %q, want empty", got.ThinkingEffort)
		}
	})

	t.Run("DeepSeek falls back to low when endpoint forbids none", func(t *testing.T) {
		p := &thinkingStubProvider{providerType: config.ProviderTypeOpenAI, model: "deepseek-v4-pro"}
		got := fastComputerChatOptions(llm.ChatOptions{ThinkingEffort: "high"}, p, []string{"low", "medium", "high"})
		if got.Thinking != nil && !*got.Thinking {
			t.Fatal("must not disable when endpoint declared efforts omit none")
		}
		if got.ThinkingEffort != "low" {
			t.Errorf("effort = %q, want low", got.ThinkingEffort)
		}
	})

	t.Run("Generic OpenAI chat lowers effort to low", func(t *testing.T) {
		p := &thinkingStubProvider{providerType: config.ProviderTypeOpenAI, model: "glm-5.3-flash"}
		got := fastComputerChatOptions(llm.ChatOptions{ThinkingEffort: "high"}, p, nil)
		if got.Thinking != nil && !*got.Thinking {
			t.Fatal("generic OpenAI chat should use effort=low rather than omitting effort")
		}
		if got.ThinkingEffort != "low" {
			t.Errorf("effort = %q, want low", got.ThinkingEffort)
		}
	})

	t.Run("Already disabled stays disabled (never raises)", func(t *testing.T) {
		p := &thinkingStubProvider{providerType: config.ProviderTypeAnthropic, model: "claude-opus-4-6"}
		got := fastComputerChatOptions(llm.ChatOptions{Thinking: &off}, p, nil)
		if got.Thinking == nil || *got.Thinking {
			t.Fatalf("already-off thinking must stay off, got %+v", got)
		}
	})
}

func TestComputerFastStateTransitionsAndBurstCap(t *testing.T) {
	orig := computerModeActive
	computerModeActive = func() bool { return true }
	defer func() { computerModeActive = orig }()

	a := newTestAgent(t, &mockStreamProvider{name: "mock"})
	p := &thinkingStubProvider{providerType: config.ProviderTypeOpenAIResponses, model: "gpt-6-luna"}
	base := llm.ChatOptions{ThinkingEffort: "high"}
	rs := &RunState{}

	// Step 1: never downgraded even if ready.
	rs.APICalls = 1
	rs.computerFastReady = true
	got, fast := a.computerChatOptionsForCall(rs, p, base)
	if fast || got.ThinkingEffort != "high" {
		t.Fatalf("step 1 must keep normal thinking: fast=%v opts=%+v", fast, got)
	}

	// Clean routine computer tool call enables fast mode for up to computerFastBurstMax steps.
	updateComputerFastState(rs,
		[]llm.ToolCall{{Function: llm.ToolCallFunction{Name: tools.ToolNameComputerAct}}},
		[]llm.Message{{Role: "tool", Name: tools.ToolNameComputerAct, Content: "1. click — ok"}},
	)
	for i := 1; i <= computerFastBurstMax; i++ {
		rs.APICalls++
		got, fast = a.computerChatOptionsForCall(rs, p, base)
		if !fast || got.Thinking == nil || *got.Thinking {
			t.Fatalf("fast step %d: expected disabled thinking, got fast=%v opts=%+v", i, fast, got)
		}
	}

	// Burst cap reached: next call spends one normal thinking iteration to check progress.
	rs.APICalls++
	got, fast = a.computerChatOptionsForCall(rs, p, base)
	if fast || got.ThinkingEffort != "high" {
		t.Fatalf("check-in step after burst cap must restore normal thinking: fast=%v opts=%+v", fast, got)
	}

	// Error, WARNING, user interruption, Handoff, or non-computer tool all reset fast mode.
	cases := []struct {
		name string
		call string
		msg  llm.Message
	}{
		{"tool error", tools.ToolNameComputerAct, llm.Message{Role: "tool", IsError: true, Content: "failed"}},
		{"loop warning", tools.ToolNameComputerAct, llm.Message{Role: "tool", Content: "1. click\nWARNING: Repeated action"}},
		{"user correction", tools.ToolNameComputerAct, llm.Message{Role: "tool", Content: "The user interrupted and said: \"stop\""}},
		{"handoff", tools.ToolNameComputerHandoff, llm.Message{Role: "tool", Content: "The user finished"}},
		{"non-computer tool", tools.ToolNameBash, llm.Message{Role: "tool", Content: "ok"}},
	}
	for _, tc := range cases {
		rs.computerFastReady = true
		rs.computerFastSteps = 2
		updateComputerFastState(rs,
			[]llm.ToolCall{{Function: llm.ToolCallFunction{Name: tc.call}}},
			[]llm.Message{tc.msg},
		)
		if rs.computerFastReady || rs.computerFastSteps != 0 {
			t.Errorf("%s: expected fast state reset, got ready=%v steps=%d", tc.name, rs.computerFastReady, rs.computerFastSteps)
		}
	}
}

func TestDeepSeekSubturnGuardPrevents400OnReenable(t *testing.T) {
	orig := computerModeActive
	computerModeActive = func() bool { return true }
	defer func() { computerModeActive = orig }()

	a := newTestAgent(t, &mockStreamProvider{name: "mock"})
	p := &thinkingStubProvider{providerType: config.ProviderTypeOpenAI, model: "deepseek-v4-pro"}
	base := llm.ChatOptions{ThinkingEffort: "high"}

	// Same user sub-turn contains an assistant tool_call produced while thinking was disabled
	// (no ThinkingBlocks), followed by a text-only tree tool result: stay disabled to avoid 400.
	rs := &RunState{
		APICalls:          3,
		computerFastReady: false,
		Messages: []llm.Message{
			{Role: "user", Content: "do it"},
			{Role: "assistant", ToolCalls: []llm.ToolCall{{ID: "c1"}}}, // no ThinkingBlocks
			{Role: "tool", Name: tools.ToolNameComputerAct, Content: "WARNING: Repeated action"},
		},
	}
	got, fast := a.computerChatOptionsForCall(rs, p, base)
	if !fast || got.Thinking == nil || *got.Thinking {
		t.Fatalf("DeepSeek must stay disabled within same sub-turn to avoid 400: fast=%v opts=%+v", fast, got)
	}

	// Once a screenshot tool result (flushed as a user message by OpenAIProvider) or steer
	// arrives, a new user sub-turn begins and normal thinking can safely resume.
	rs.Messages = append(rs.Messages, llm.Message{
		Role:         "tool",
		Name:         tools.ToolNameComputerSnapshot,
		Content:      "Screenshot captured",
		ContentParts: []llm.ContentPart{{Type: llm.ContentPartImage, MediaType: "image/jpeg", Data: "aW1n"}},
	})
	got, fast = a.computerChatOptionsForCall(rs, p, base)
	if fast || got.ThinkingEffort != "high" {
		t.Fatalf("after screenshot user boundary DeepSeek may safely re-enable thinking: fast=%v opts=%+v", fast, got)
	}
}

func TestComputerFastDisabledOutsideComputerMode(t *testing.T) {
	orig := computerModeActive
	computerModeActive = func() bool { return false }
	defer func() { computerModeActive = orig }()

	a := newTestAgent(t, &mockStreamProvider{name: "mock"})
	p := &thinkingStubProvider{providerType: config.ProviderTypeOpenAIResponses, model: "gpt-6-luna"}
	rs := &RunState{APICalls: 2, computerFastReady: true}
	got, fast := a.computerChatOptionsForCall(rs, p, llm.ChatOptions{ThinkingEffort: "high"})
	if fast || got.ThinkingEffort != "high" {
		t.Fatalf("must not downgrade outside computer mode: fast=%v opts=%+v", fast, got)
	}
}

// recordingThinkingProvider records the ChatOptions received on every iteration of a live run.
type recordingThinkingProvider struct {
	providerType string
	model        string
	recorded     []llm.ChatOptions
	turns        [][]llm.StreamEvent
}

func (p *recordingThinkingProvider) Name() string         { return p.providerType }
func (p *recordingThinkingProvider) ProviderName() string { return p.providerType }
func (p *recordingThinkingProvider) Model() string        { return p.model }
func (p *recordingThinkingProvider) CreateChat(context.Context, []llm.Message, []llm.Tool, llm.ChatOptions) (*llm.Response, error) {
	return &llm.Response{}, nil
}
func (p *recordingThinkingProvider) CreateChatStream(_ context.Context, _ []llm.Message, _ []llm.Tool, opts llm.ChatOptions) (<-chan llm.StreamEvent, error) {
	idx := len(p.recorded)
	p.recorded = append(p.recorded, opts)
	ch := make(chan llm.StreamEvent, 8)
	if idx < len(p.turns) {
		for _, ev := range p.turns[idx] {
			ch <- ev
		}
	}
	close(ch)
	return ch, nil
}

func TestRunLoopComputerModeDynamicThinkingEndToEnd(t *testing.T) {
	orig := computerModeActive
	computerModeActive = func() bool { return true }
	defer func() { computerModeActive = orig }()

	// 3 iterations:
	//   1) Initial planning call -> normal thinking ("high") -> calls ComputerAct (succeeds cleanly)
	//   2) Follow-up routine call -> fast thinking (disabled on gpt-6-luna) -> calls ComputerAct (returns WARNING)
	//   3) Recovery call after WARNING -> restored to normal thinking ("high") -> stops
	step := 0
	prov := &recordingThinkingProvider{
		providerType: config.ProviderTypeOpenAIResponses,
		model:        "gpt-6-luna",
		turns: [][]llm.StreamEvent{
			{
				{Type: llm.StreamEventToolUseStart, ToolIndex: 0, ToolCall: &llm.ToolCall{
					ID: "t1", Type: "function",
					Function: llm.ToolCallFunction{Name: tools.ToolNameComputerAct},
				}},
				{Type: llm.StreamEventInputJSONDelta, ToolIndex: 0, InputDelta: `{}`},
				{Type: llm.StreamEventDone, FinishReason: "tool_calls"},
			},
			{
				{Type: llm.StreamEventToolUseStart, ToolIndex: 0, ToolCall: &llm.ToolCall{
					ID: "t2", Type: "function",
					Function: llm.ToolCallFunction{Name: tools.ToolNameComputerAct},
				}},
				{Type: llm.StreamEventInputJSONDelta, ToolIndex: 0, InputDelta: `{}`},
				{Type: llm.StreamEventDone, FinishReason: "tool_calls"},
			},
			{
				{Type: llm.StreamEventTextDelta, TextDelta: "done"},
				{Type: llm.StreamEventDone, FinishReason: "stop"},
			},
		},
	}

	a := newTestAgent(t, prov)
	a.Config.Resolved.ThinkingEffort = "high"
	a.RegisterTool(&stubTool{
		name:     tools.ToolNameComputerAct,
		desc:     "stub act",
		parallel: false,
		executeFn: func(context.Context, string) (string, error) {
			step++
			if step == 1 {
				return "1. click — clicked ok", nil
			}
			return "1. click — clicked ok\nWARNING: Repeated action detected", nil
		},
	})

	ch := a.RunConversationStream(t.Context(), nil, "open and click", "", llm.ChatOptions{MaxTokens: 4096})
	for range ch {
	}

	if len(prov.recorded) != 3 {
		t.Fatalf("api calls = %d, want 3", len(prov.recorded))
	}
	// Call 1: normal "high".
	if prov.recorded[0].Thinking != nil || prov.recorded[0].ThinkingEffort != "high" {
		t.Errorf("call 1 opts = %+v, want high", prov.recorded[0])
	}
	// Call 2: fast (disabled).
	if prov.recorded[1].Thinking == nil || *prov.recorded[1].Thinking {
		t.Errorf("call 2 opts = %+v, want thinking=false", prov.recorded[1])
	}
	// Call 3: restored to normal "high" after WARNING.
	if prov.recorded[2].Thinking != nil || prov.recorded[2].ThinkingEffort != "high" {
		t.Errorf("call 3 opts = %+v, want restored high", prov.recorded[2])
	}
}
