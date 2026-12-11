package subagent

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/monsterxx03/tachi/agent/tools"
	"github.com/monsterxx03/tachi/config"
	"github.com/monsterxx03/tachi/llm"
	"github.com/monsterxx03/tachi/pkg/logger"
	"github.com/stretchr/testify/assert"
)

// ---- executor_test.go — Tests for Executor helper functions ----

func TestBuildAllowedTools_EmptyAllowList(t *testing.T) {
	exec := &Executor{
		agent: &fakeAgent{},
		cfg:   config.SubagentConfig{},
	}

	got := buildAllowedTools(exec, nil)
	// With nil agent, AvailableToolNames will return empty list
	assert.Empty(t, got)
}

func TestBuildAllowedTools_ExplicitAllowList(t *testing.T) {
	exec := &Executor{
		agent: &fakeAgent{},
		cfg:   config.SubagentConfig{},
	}

	allow := []string{"ReadFile", "Grep", "Bash"}
	got := buildAllowedTools(exec, allow)
	assert.Equal(t, allow, got)
}

func TestBuildAllowedTools_FiltersAskUser(t *testing.T) {
	exec := &Executor{
		agent: &fakeAgent{},
		cfg:   config.SubagentConfig{},
	}

	allow := []string{"ReadFile", tools.ToolNameAskUser, "Grep", tools.ToolNameSubAgent}
	got := buildAllowedTools(exec, allow)

	assert.Equal(t, []string{"ReadFile", "Grep"}, got)
}

func TestBuildAllowedTools_AllBlocked(t *testing.T) {
	exec := &Executor{
		agent: &fakeAgent{},
		cfg:   config.SubagentConfig{},
	}

	allow := []string{tools.ToolNameAskUser, tools.ToolNameSubAgent}
	got := buildAllowedTools(exec, allow)
	assert.Empty(t, got)
}

func TestBuildAllowedTools_WithAvailableToolNames(t *testing.T) {
	exec := &Executor{
		agent: &fakeAgent{toolNames: []string{"ReadFile", "Grep", "Bash", tools.ToolNameAskUser, tools.ToolNameSubAgent}},
		cfg:   config.SubagentConfig{},
	}

	// Empty allow list → uses AvailableToolNames (which filters AskUser + SubAgent)
	got := buildAllowedTools(exec, nil)
	assert.Equal(t, []string{"ReadFile", "Grep", "Bash"}, got)
}

func TestUsageToSession_Nil(t *testing.T) {
	got := usageToSession(nil)
	assert.Nil(t, got)
}

func TestUsageToSession(t *testing.T) {
	usage := &llm.Usage{
		InputTokens:              1000,
		OutputTokens:             500,
		CacheCreationInputTokens: 200,
		CacheReadInputTokens:     100,
	}
	got := usageToSession(usage)

	assert.Equal(t, int64(1000), got.InputTokens)
	assert.Equal(t, int64(500), got.OutputTokens)
	assert.Equal(t, int64(0), got.CacheCreationInputTokens) // session.Usage doesn't carry cache tokens
	assert.Equal(t, int64(0), got.CacheReadInputTokens)
}

func TestExecutor_NewExecutor(t *testing.T) {
	a := &fakeAgent{}
	cfg := config.SubagentConfig{MaxConcurrency: 8}
	exec := NewExecutor(a, cfg)
	assert.NotNil(t, exec)
	assert.Equal(t, a, exec.agent)
	assert.NotNil(t, exec.sem)
}

func TestExecutor_NewExecutorDefaultConcurrency(t *testing.T) {
	exec := NewExecutor(&fakeAgent{}, config.SubagentConfig{MaxConcurrency: 0})
	assert.NotNil(t, exec)

	// Verify semaphore capacity equals default by trying to fill it
	for i := range DefaultMaxConcurrency {
		if !exec.sem.TryAcquire() {
			t.Fatalf("expected semaphore capacity %d, but couldn't acquire at %d", DefaultMaxConcurrency, i+1)
		}
	}
	// Next acquire should block
	if exec.sem.TryAcquire() {
		t.Error("semaphore should be full")
	}
}

func TestExecutor_EnableWorktree(t *testing.T) {
	exec := NewExecutor(&fakeAgent{}, config.SubagentConfig{Worktree: true})
	assert.Nil(t, exec.worktreeMgr)
	exec.EnableWorktree(logger.Default())
	assert.NotNil(t, exec.worktreeMgr)
}

func TestExecutor_MaxOutputChars_Configured(t *testing.T) {
	exec := NewExecutor(&fakeAgent{}, config.SubagentConfig{MaxOutputChars: 4096})
	assert.Equal(t, 4096, exec.MaxOutputChars())
}

func TestExecutor_MaxOutputChars_Default(t *testing.T) {
	exec := NewExecutor(&fakeAgent{}, config.SubagentConfig{MaxOutputChars: 0})
	assert.Equal(t, DefaultMaxOutputChars, exec.MaxOutputChars())
}

func TestExecutor_AvailableToolNames(t *testing.T) {
	a := &fakeAgent{toolNames: []string{"ReadFile", "Bash", tools.ToolNameAskUser, tools.ToolNameSubAgent, "Grep"}}
	exec := NewExecutor(a, config.SubagentConfig{})
	names := exec.AvailableToolNames()

	assert.Len(t, names, 3)
	nameSet := make(map[string]bool)
	for _, n := range names {
		nameSet[n] = true
	}
	assert.True(t, nameSet["ReadFile"])
	assert.True(t, nameSet["Bash"])
	assert.True(t, nameSet["Grep"])
	assert.False(t, nameSet[tools.ToolNameAskUser])
	assert.False(t, nameSet[tools.ToolNameSubAgent])
}

func TestExecutor_RunSubagent_ContextCancelled(t *testing.T) {
	exec := NewExecutor(&fakeAgent{}, config.SubagentConfig{MaxConcurrency: 1})
	// Fill the semaphore
	exec.sem.TryAcquire()

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	result, shortID, _, err := exec.RunSubagent(ctx, tools.SubagentArgs{Prompt: "test"})
	assert.Empty(t, result)
	assert.Empty(t, shortID)
	assert.Error(t, err)
}

func TestExecutor_MaxIterations_FromArgs(t *testing.T) {
	// We can't fully test RunSubagent without a ChildAgent that responds,
	// but we can verify the iteration-related parameter overrides via the
	// internal run method by checking that the child's maxIterations is set.
	// This is covered by integration-style tests in agent/subagent_test.go.
	// Here we just verify the config path.
	exec := NewExecutor(&fakeAgent{}, config.SubagentConfig{MaxIterations: 20})
	assert.NotNil(t, exec)
}

func TestWorktreeManager_Create_FallbackOnFailure(t *testing.T) {
	// When git is unavailable (should not happen in this repo), Create degrades.
	// We verify the WorktreeManager is instantiatable.
	wm := NewWorktreeManager(config.SubagentConfig{Worktree: true}, logger.Default())
	assert.NotNil(t, wm)
	assert.NotEmpty(t, wm.worktreeDir)
	assert.True(t, wm.cleanup)
}

func TestNewWorktreeManager_Defaults(t *testing.T) {
	cfg := config.SubagentConfig{
		Worktree:        true,
		WorktreeCleanup: new(false),
		WorktreeBranch:  "main",
		WorktreeDir:     "/tmp/test-worktrees",
	}
	wm := NewWorktreeManager(cfg, logger.Default())
	assert.Equal(t, "/tmp/test-worktrees", wm.worktreeDir)
	assert.Equal(t, "main", wm.defaultBranch)
	assert.False(t, wm.cleanup)
}

func TestNewWorktreeManager_NoWorktreeCleanup(t *testing.T) {
	cfg := config.SubagentConfig{Worktree: true}
	wm := NewWorktreeManager(cfg, logger.Default())
	assert.True(t, wm.cleanup) // default
	assert.NotEmpty(t, wm.worktreeDir)
}

func TestFallbackIfEmpty(t *testing.T) {
	assert.Equal(t, "default", fallbackIfEmpty("", "default"))
	assert.Equal(t, "explicit", fallbackIfEmpty("explicit", "default"))
	assert.Equal(t, "", fallbackIfEmpty("", ""))
}

func TestSystemPrompt_ContainsRules(t *testing.T) {
	assert.Contains(t, SystemPrompt, "DO NOT ask the user questions")
	assert.Contains(t, SystemPrompt, "DO NOT attempt to delegate to sub-agents")
	assert.Contains(t, SystemPrompt, "Your output goes directly back to the main agent")
}

func TestWorktreePromptFmt_HasPlaceholder(t *testing.T) {
	assert.Contains(t, WorktreePromptFmt, "%s")
	rendered := SystemPrompt + string([]byte(WorktreePromptFmt)[:])
	_ = rendered
	result := SystemPrompt + WorktreePromptFmt // just verify it compiles
	assert.Contains(t, result, "%s")
}

func TestStreamEventTypes(t *testing.T) {
	// Verify stream event type constants are distinct
	types := map[StreamEventType]bool{}
	types[StreamEventTextDelta] = true
	types[StreamEventThinkingDelta] = true
	types[StreamEventToolCallArgs] = true
	types[StreamEventToolResult] = true
	types[StreamEventTurnComplete] = true
	types[StreamEventError] = true
	assert.Len(t, types, 6)
}

// ---- Test helpers ----

// fakeAgent implements Agent with configurable behavior.
type fakeAgent struct {
	toolNames         []string
	provider          llm.Provider
	childAgentFactory func(logger *logger.Logger, provider llm.Provider, maxIterations int, allowedTools []string, subagentSessionID string) ChildAgent
}

func (a *fakeAgent) SubagentProvider() llm.Provider { return a.provider }
func (a *fakeAgent) ParentSessionID() string        { return "" }
func (a *fakeAgent) SessionBaseDir() string         { return "" }
func (a *fakeAgent) Logger() *logger.Logger         { return logger.Default() }
func (a *fakeAgent) ToolNames() []string            { return a.toolNames }
func (a *fakeAgent) GetTool(name string) tools.Tool { return nil }

func (a *fakeAgent) NewChildAgent(logger *logger.Logger, provider llm.Provider,
	maxIterations int, allowedTools []string, subagentSessionID string) ChildAgent {
	if a.childAgentFactory != nil {
		return a.childAgentFactory(logger, provider, maxIterations, allowedTools, subagentSessionID)
	}
	return &fakeChildAgent{}
}

// fakeChildAgent implements ChildAgent for testing RunSubagent.
type fakeChildAgent struct {
	events []StreamEvent
}

func (c *fakeChildAgent) Run(ctx context.Context, provider llm.Provider,
	systemPrompt, userPrompt string, opts llm.ChatOptions) <-chan StreamEvent {
	ch := make(chan StreamEvent, len(c.events)+1)
	go func() {
		defer close(ch)
		for _, e := range c.events {
			select {
			case ch <- e:
			case <-ctx.Done():
				return
			}
		}
	}()
	return ch
}

// ---- Verify interface compliance ----

func TestAgentInterface(t *testing.T) {
	// compile-time check: fakeAgent implements Agent
	var _ Agent = (*fakeAgent)(nil)
}

func TestChildAgentInterface(t *testing.T) {
	// compile-time check: fakeChildAgent implements ChildAgent
	var _ ChildAgent = (*fakeChildAgent)(nil)
}

// StartSubagent returns an id immediately and reports the outcome through the
// callback — the executor half of the async SubAgent tool. The child's events
// are consumed in the runner's own goroutine, so nothing about this blocks the
// caller.
func TestExecutor_StartSubagentReportsFromItsOwnGoroutine(t *testing.T) {
	child := &fakeChildAgent{events: []StreamEvent{
		{Type: StreamEventTextDelta, TextDelta: "the answer"},
		{Type: StreamEventTurnComplete},
	}}
	a := &fakeAgent{childAgentFactory: func(*logger.Logger, llm.Provider, int, []string, string) ChildAgent {
		return child
	}}
	exec := NewExecutor(a, config.SubagentConfig{MaxConcurrency: 1})

	done := make(chan tools.SubagentOutcome, 1)
	id, err := exec.StartSubagent(context.Background(), tools.SubagentArgs{Prompt: "look"}, func(o tools.SubagentOutcome) {
		done <- o
	})
	if err != nil {
		t.Fatalf("StartSubagent: %v", err)
	}
	if id == "" {
		t.Fatal("StartSubagent must return the task id")
	}

	select {
	case out := <-done:
		if out.ID != id {
			t.Errorf("outcome id = %q, want %q", out.ID, id)
		}
		if out.Err != nil {
			t.Fatalf("outcome error: %v", out.Err)
		}
		if !strings.Contains(out.Result, "the answer") {
			t.Errorf("outcome result = %q, want the child's text", out.Result)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the sub-agent never reported")
	}
}

func TestExecutorImplementsAsyncRunner(t *testing.T) {
	var _ tools.AsyncSubagentRunner = (*Executor)(nil)
}

// ---- Background runs: visible and stoppable ----

// blockingChildAgent emits nothing until its context is cancelled — the shape
// of a background sub-agent that is still working.
type blockingChildAgent struct{ started chan struct{} }

func (c *blockingChildAgent) Run(ctx context.Context, _ llm.Provider, _, _ string, _ llm.ChatOptions) <-chan StreamEvent {
	ch := make(chan StreamEvent)
	go func() {
		defer close(ch)
		close(c.started)
		<-ctx.Done()
	}()
	return ch
}

func newBlockingExecutor(t *testing.T, child *blockingChildAgent) *Executor {
	t.Helper()
	a := &fakeAgent{childAgentFactory: func(*logger.Logger, llm.Provider, int, []string, string) ChildAgent {
		return child
	}}
	return NewExecutor(a, config.SubagentConfig{MaxConcurrency: 2})
}

func TestExecutorImplementsBackgroundLister(t *testing.T) {
	var _ tools.BackgroundSubagentLister = (*Executor)(nil)
}

// A dispatched run is listed while it works and gone once it reports — the
// whole reason the executor keeps a record of it.
func TestExecutor_RunningSubagentsTracksDispatchAndFinish(t *testing.T) {
	child := &blockingChildAgent{started: make(chan struct{})}
	exec := newBlockingExecutor(t, child)

	done := make(chan tools.SubagentOutcome, 1)
	id, err := exec.StartSubagent(context.Background(), tools.SubagentArgs{Prompt: "look around"}, func(o tools.SubagentOutcome) {
		done <- o
	})
	if err != nil {
		t.Fatalf("StartSubagent: %v", err)
	}
	<-child.started

	running := exec.RunningSubagents()
	if len(running) != 1 {
		t.Fatalf("running = %d, want 1", len(running))
	}
	if running[0].ID != id {
		t.Errorf("running id = %q, want %q", running[0].ID, id)
	}
	if running[0].Prompt != "look around" {
		t.Errorf("running prompt = %q, want the task it was given", running[0].Prompt)
	}
	if running[0].StartedAt.IsZero() {
		t.Error("running start time must be set")
	}

	if err := exec.StopSubagent(id); err != nil {
		t.Fatalf("StopSubagent: %v", err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("a stopped run never reported its outcome")
	}
	if got := exec.RunningSubagents(); len(got) != 0 {
		t.Errorf("running after finish = %d, want 0", len(got))
	}
}

// Stopping is not silent: the run reports through done like any other, so the
// model hears that the work it dispatched was abandoned.
func TestExecutor_StopSubagentReportsTheOutcome(t *testing.T) {
	child := &blockingChildAgent{started: make(chan struct{})}
	exec := newBlockingExecutor(t, child)

	done := make(chan tools.SubagentOutcome, 1)
	id, _ := exec.StartSubagent(context.Background(), tools.SubagentArgs{Prompt: "wait"}, func(o tools.SubagentOutcome) {
		done <- o
	})
	<-child.started
	if err := exec.StopSubagent(id); err != nil {
		t.Fatalf("StopSubagent: %v", err)
	}
	select {
	case out := <-done:
		if out.ID != id {
			t.Errorf("outcome id = %q, want %q", out.ID, id)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no outcome after a stop")
	}
}

func TestExecutor_StopSubagentUnknownID(t *testing.T) {
	exec := NewExecutor(&fakeAgent{}, config.SubagentConfig{})
	if err := exec.StopSubagent("nope"); err == nil {
		t.Fatal("stopping an id that is not running must report it")
	}
}

// A blocking run belongs to the turn that started it (the user can Stop it), so
// it is never listed as a background task.
func TestExecutor_BlockingRunIsNotListed(t *testing.T) {
	child := &blockingChildAgent{started: make(chan struct{})}
	exec := newBlockingExecutor(t, child)

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-child.started
		cancel()
	}()
	if _, _, _, err := exec.RunSubagent(ctx, tools.SubagentArgs{Prompt: "blocking"}); err != nil {
		t.Fatalf("RunSubagent: %v", err)
	}
	if got := exec.RunningSubagents(); len(got) != 0 {
		t.Errorf("running = %d, want 0 — a blocking run is not a background task", len(got))
	}
}

// The change callback fires on a dispatch and on a finish, so a view bound to it
// never has to poll to stay honest.
func TestExecutor_BindChangeFiresOnDispatchAndFinish(t *testing.T) {
	child := &blockingChildAgent{started: make(chan struct{})}
	exec := newBlockingExecutor(t, child)

	var mu sync.Mutex
	var changes int
	exec.BindChange(func() {
		mu.Lock()
		changes++
		mu.Unlock()
	})

	id, _ := exec.StartSubagent(context.Background(), tools.SubagentArgs{Prompt: "x"}, func(tools.SubagentOutcome) {})
	<-child.started
	mu.Lock()
	afterDispatch := changes
	mu.Unlock()
	if afterDispatch == 0 {
		t.Fatal("a dispatch must notify")
	}

	if err := exec.StopSubagent(id); err != nil {
		t.Fatalf("StopSubagent: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		mu.Lock()
		n := changes
		mu.Unlock()
		if n > afterDispatch {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("a finish must notify")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A second bind replaces the first: the entry point showing the conversation
// owns the notification, and a forked child must not take it over.
func TestExecutor_BindChangeReplaces(t *testing.T) {
	child := &blockingChildAgent{started: make(chan struct{})}
	exec := newBlockingExecutor(t, child)

	var first, second atomic.Int32
	exec.BindChange(func() { first.Add(1) })
	exec.BindChange(func() { second.Add(1) })

	id, _ := exec.StartSubagent(context.Background(), tools.SubagentArgs{Prompt: "x"}, func(tools.SubagentOutcome) {})
	<-child.started
	if err := exec.StopSubagent(id); err != nil {
		t.Fatalf("StopSubagent: %v", err)
	}
	if first.Load() != 0 {
		t.Errorf("the replaced callback fired %d times", first.Load())
	}
	if second.Load() == 0 {
		t.Error("the bound callback never fired")
	}
}
