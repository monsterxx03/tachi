package agent

import (
	"context"
	"fmt"
	"io"
	"sync"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/mark3labs/mcp-go/client/transport"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/monsterxx03/tachi/agent/acpclient"
	"github.com/monsterxx03/tachi/agent/mcp"
	"github.com/monsterxx03/tachi/agent/permission"
	"github.com/monsterxx03/tachi/agent/tools"
	"github.com/monsterxx03/tachi/config"
	"github.com/monsterxx03/tachi/llm"
	"github.com/monsterxx03/tachi/pkg/logger"
	"github.com/monsterxx03/tachi/session"
)

type mockExternalACPAgent struct {
	acp.Agent

	mu            sync.Mutex
	conn          *acp.AgentSideConnection
	sessions      map[string]bool
	sessionMCPs   map[string][]acp.McpServer
	resumed       []string
	closed        []string
	prompts       []string
	configOptions []acp.SessionConfigOption
	setConfigReqs []acp.SetSessionConfigOptionRequest
	nextSeq       int
	onPrompt      func(ctx context.Context, conn *acp.AgentSideConnection, req acp.PromptRequest) (acp.PromptResponse, error)
}

func newMockExternalACPAgent() *mockExternalACPAgent {
	return &mockExternalACPAgent{
		sessions:    make(map[string]bool),
		sessionMCPs: make(map[string][]acp.McpServer),
	}
}

func (m *mockExternalACPAgent) Initialize(_ context.Context, _ acp.InitializeRequest) (acp.InitializeResponse, error) {
	return acp.InitializeResponse{
		ProtocolVersion: acp.ProtocolVersionNumber,
		AgentCapabilities: acp.AgentCapabilities{
			LoadSession:        true,
			PromptCapabilities: acp.PromptCapabilities{Image: true},
			McpCapabilities:    acp.McpCapabilities{Http: true},
			SessionCapabilities: acp.SessionCapabilities{
				Resume:                &acp.SessionResumeCapabilities{},
				Close:                 &acp.SessionCloseCapabilities{},
				AdditionalDirectories: &acp.SessionAdditionalDirectoriesCapabilities{},
			},
		},
	}, nil
}

func (m *mockExternalACPAgent) NewSession(_ context.Context, req acp.NewSessionRequest) (acp.NewSessionResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.nextSeq++
	id := fmt.Sprintf("remote-%d", m.nextSeq)
	m.sessions[id] = true
	m.sessionMCPs[id] = append([]acp.McpServer(nil), req.McpServers...)
	return acp.NewSessionResponse{
		SessionId:     acp.SessionId(id),
		ConfigOptions: append([]acp.SessionConfigOption(nil), m.configOptions...),
	}, nil
}

func (m *mockExternalACPAgent) SetSessionConfigOption(_ context.Context, req acp.SetSessionConfigOptionRequest) (acp.SetSessionConfigOptionResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.setConfigReqs = append(m.setConfigReqs, req)
	if req.ValueId != nil {
		for i := range m.configOptions {
			if m.configOptions[i].Select != nil && m.configOptions[i].Select.Id == req.ValueId.ConfigId {
				m.configOptions[i].Select.CurrentValue = req.ValueId.Value
			}
		}
	}
	return acp.SetSessionConfigOptionResponse{
		ConfigOptions: append([]acp.SessionConfigOption(nil), m.configOptions...),
	}, nil
}

func (m *mockExternalACPAgent) ResumeSession(_ context.Context, req acp.ResumeSessionRequest) (acp.ResumeSessionResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	id := string(req.SessionId)
	if !m.sessions[id] {
		return acp.ResumeSessionResponse{}, fmt.Errorf("missing session %s", id)
	}
	m.resumed = append(m.resumed, id)
	m.sessionMCPs[id] = append([]acp.McpServer(nil), req.McpServers...)
	return acp.ResumeSessionResponse{}, nil
}

func (m *mockExternalACPAgent) CloseSession(_ context.Context, req acp.CloseSessionRequest) (acp.CloseSessionResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	id := string(req.SessionId)
	delete(m.sessions, id)
	m.closed = append(m.closed, id)
	return acp.CloseSessionResponse{}, nil
}

func (m *mockExternalACPAgent) Cancel(_ context.Context, _ acp.CancelNotification) error {
	return nil
}

func (m *mockExternalACPAgent) Prompt(ctx context.Context, req acp.PromptRequest) (acp.PromptResponse, error) {
	var text string
	for _, b := range req.Prompt {
		if b.Text != nil {
			text += b.Text.Text
		}
	}
	m.mu.Lock()
	m.prompts = append(m.prompts, text)
	m.mu.Unlock()

	if m.onPrompt != nil {
		return m.onPrompt(ctx, m.conn, req)
	}
	return acp.PromptResponse{StopReason: acp.StopReasonEndTurn}, nil
}

func newPipeACPClient(t *testing.T, srv *mockExternalACPAgent) *acpclient.Client {
	t.Helper()
	c2aR, c2aW := io.Pipe()
	a2cR, a2cW := io.Pipe()

	srv.conn = acp.NewAgentSideConnection(srv, a2cW, c2aR)
	client, err := acpclient.NewWithStreams(t.Context(), acpclient.Config{ClientName: "tachi-test"}, c2aW, a2cR)
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = client.Close()
		_ = a2cW.Close()
		_ = c2aR.Close()
		_ = a2cR.Close()
	})
	return client
}

func newTestACPAgent(t *testing.T, client *acpclient.Client, sm SessionManager, mode PermissionMode, fullCfg *config.Config) *AIAgent {
	t.Helper()
	rp, err := llm.NewProviderFromConfig(&config.ProviderConfig{
		Name:    "alpha",
		Type:    config.ProviderTypeACP,
		Command: "alpha-cli",
		Args:    []string{"acp", "--stdio"},
	})
	require.NoError(t, err)

	a, _, err := NewAIAgentWithConfig(t.Context(), AgentConfig{
		Resolved:       rp,
		PermissionMode: mode,
		SessionManager: sm,
		FullConfig:     fullCfg,
		SkipConfigure:  true,
		Logger:         logger.New("test"),
		UsageRecorder:  llm.NewUsageRecorder(t.TempDir()),
	})
	require.NoError(t, err)
	a.SetTitleGenEnabled(false)
	a.acp.override = client
	t.Cleanup(a.Close)
	return a
}

func TestRunACPLoop_StreamsToolsDiffsAndPersistsSession(t *testing.T) {
	srv := newMockExternalACPAgent()
	srv.onPrompt = func(ctx context.Context, conn *acp.AgentSideConnection, req acp.PromptRequest) (acp.PromptResponse, error) {
		_ = conn.SessionUpdate(ctx, acp.SessionNotification{
			SessionId: req.SessionId,
			Update:    acp.UpdateAgentThoughtText("analyzing workspace"),
		})
		_ = conn.SessionUpdate(ctx, acp.SessionNotification{
			SessionId: req.SessionId,
			Update:    acp.UpdateAgentMessageText("Let me edit main.go. "),
		})
		_ = conn.SessionUpdate(ctx, acp.SessionNotification{
			SessionId: req.SessionId,
			Update: acp.StartToolCall(
				"call-edit-1",
				"Edit main.go",
				acp.WithStartKind(acp.ToolKindEdit),
				acp.WithStartStatus(acp.ToolCallStatusInProgress),
				acp.WithStartContent([]acp.ToolCallContent{
					acp.ToolDiffContent("/work/main.go", "package main\n// updated\n", "package main\n"),
				}),
			),
		})
		_ = conn.SessionUpdate(ctx, acp.SessionNotification{
			SessionId: req.SessionId,
			Update: acp.UpdateToolCall(
				"call-edit-1",
				acp.WithUpdateStatus(acp.ToolCallStatusCompleted),
				acp.WithUpdateContent([]acp.ToolCallContent{
					acp.ToolContent(acp.TextBlock("updated 1 line")),
				}),
			),
		})
		_ = conn.SessionUpdate(ctx, acp.SessionNotification{
			SessionId: req.SessionId,
			Update:    acp.UpdateAgentMessageText("All done!"),
		})
		return acp.PromptResponse{
			StopReason: acp.StopReasonEndTurn,
			Usage:      &acp.Usage{InputTokens: 120, OutputTokens: 45},
		}, nil
	}

	store, err := session.NewFileStore(t.TempDir())
	require.NoError(t, err)
	sm := session.NewManagerWithStore(store, nil)
	workDir := t.TempDir()
	sess, err := sm.New("alpha", workDir)
	require.NoError(t, err)

	client := newPipeACPClient(t, srv)
	a := newTestACPAgent(t, client, sm, PermissionModeSkip, nil)

	var events []AgentEvent
	for ev := range a.RunConversationStream(t.Context(), nil, "update main.go", "ignored built-in prompt", llm.ChatOptions{}) {
		events = append(events, ev)
	}

	var sawThink, sawToolStart, sawToolArgs, sawToolRes, sawComplete bool
	for _, ev := range events {
		switch ev.Type {
		case AgentEventThinkingDelta:
			sawThink = true
			assert.Equal(t, "analyzing workspace", ev.ThinkingDelta)
		case AgentEventToolCallStart:
			sawToolStart = true
			assert.Equal(t, tools.ToolNameEdit, ev.ToolName)
		case AgentEventToolCallArgs:
			sawToolArgs = true
			assert.Contains(t, ev.ToolArgs, `"old_string":"package main\n"`)
			assert.Contains(t, ev.ToolArgs, `"new_string":"package main\n// updated\n"`)
		case AgentEventToolResult:
			sawToolRes = true
			assert.Equal(t, "updated 1 line", ev.ToolResult)
		case AgentEventTurnComplete:
			sawComplete = true
			require.NotNil(t, ev.Result)
			assert.Equal(t, "Let me edit main.go. All done!", ev.Result.Response)
			assert.Equal(t, ExitReasonStop, ev.Result.ExitReason)
		}
	}
	assert.True(t, sawThink && sawToolStart && sawToolArgs && sawToolRes && sawComplete)

	// ExternalSessionID persisted to meta.json
	reloadedMeta, err := store.LoadMeta(sess.ID)
	require.NoError(t, err)
	assert.Equal(t, "remote-1", reloadedMeta.ExternalSessionID)

	// Persisted messages cover user, thinking, assistant preamble, tool call/result, final assistant
	msgs, err := sm.LoadMessages()
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(msgs), 5)

	// Simulate process restart: a fresh client + agent loading the session resumes remote-1
	client2 := newPipeACPClient(t, srv)
	sm2 := session.NewManagerWithStore(store, nil)
	_, err = sm2.Load(sess.ID)
	require.NoError(t, err)
	a2 := newTestACPAgent(t, client2, sm2, PermissionModeSkip, nil)

	srv.onPrompt = func(_ context.Context, _ *acp.AgentSideConnection, _ acp.PromptRequest) (acp.PromptResponse, error) {
		return acp.PromptResponse{StopReason: acp.StopReasonEndTurn}, nil
	}
	for range a2.RunConversationStream(t.Context(), nil, "follow up", "", llm.ChatOptions{}) {
	}

	srv.mu.Lock()
	assert.Equal(t, []string{"remote-1"}, srv.resumed)
	assert.Equal(t, "follow up", srv.prompts[len(srv.prompts)-1], "resumed session should not re-inject conversation-history seed")
	srv.mu.Unlock()
}

func TestRunACPLoop_PermissionsAndDenyPolicy(t *testing.T) {
	srv := newMockExternalACPAgent()
	var lastOutcome acp.RequestPermissionOutcome

	askCmd := func(command string) func(context.Context, *acp.AgentSideConnection, acp.PromptRequest) (acp.PromptResponse, error) {
		return func(ctx context.Context, conn *acp.AgentSideConnection, req acp.PromptRequest) (acp.PromptResponse, error) {
			title := "Run command"
			resp, err := conn.RequestPermission(ctx, acp.RequestPermissionRequest{
				SessionId: req.SessionId,
				ToolCall: acp.ToolCallUpdate{
					ToolCallId: "perm-1",
					Title:      &title,
					RawInput:   map[string]any{"CommandLine": command},
				},
				Options: []acp.PermissionOption{
					{OptionId: "once", Name: "Allow", Kind: acp.PermissionOptionKindAllowOnce},
					{OptionId: "always", Name: "Always", Kind: acp.PermissionOptionKindAllowAlways},
					{OptionId: "reject", Name: "Reject", Kind: acp.PermissionOptionKindRejectOnce},
				},
			})
			if err != nil {
				return acp.PromptResponse{}, err
			}
			lastOutcome = resp.Outcome
			return acp.PromptResponse{StopReason: acp.StopReasonEndTurn}, nil
		}
	}

	client := newPipeACPClient(t, srv)

	// 1. Local deny rule blocks dangerous command even in PermissionModeSkip
	aSkip := newTestACPAgent(t, client, nil, PermissionModeSkip, nil)
	aSkip.SetPermissionPolicy(permission.NewPolicy(permission.Rules{Deny: []string{"rm -rf /*"}}, permission.Rules{}))
	srv.onPrompt = askCmd("rm -rf /tmp/x")
	// /tmp/x matches "rm -rf /*" glob
	for range aSkip.RunConversationStream(t.Context(), nil, "clean", "", llm.ChatOptions{}) {
	}
	require.NotNil(t, lastOutcome.Selected)
	assert.Equal(t, acp.PermissionOptionId("reject"), lastOutcome.Selected.OptionId)

	// 2. PermissionModeTUI parks on AgentEventToolConfirmation and ConfirmAllowSession maps to allow_always
	aTUI := newTestACPAgent(t, client, nil, PermissionModeTUI, nil)
	srv.onPrompt = askCmd("go test ./...")
	ch := aTUI.RunConversationStream(t.Context(), nil, "run tests", "", llm.ChatOptions{})
	confirmed := false
	for ev := range ch {
		if ev.Type == AgentEventToolConfirmation {
			confirmed = true
			aTUI.ConfirmTool(ConfirmAllowSession)
		}
	}
	assert.True(t, confirmed)
	assert.True(t, aTUI.PermState.AllowAllAsks)
	require.NotNil(t, lastOutcome.Selected)
	assert.Equal(t, acp.PermissionOptionId("always"), lastOutcome.Selected.OptionId)
}

func TestRunACPLoop_RewindResetsExternalSessionAndSeedsNextTurn(t *testing.T) {
	srv := newMockExternalACPAgent()
	srv.onPrompt = func(ctx context.Context, conn *acp.AgentSideConnection, req acp.PromptRequest) (acp.PromptResponse, error) {
		_ = conn.SessionUpdate(ctx, acp.SessionNotification{
			SessionId: req.SessionId,
			Update:    acp.UpdateAgentMessageText("reply"),
		})
		return acp.PromptResponse{StopReason: acp.StopReasonEndTurn}, nil
	}

	store, err := session.NewFileStore(t.TempDir())
	require.NoError(t, err)
	sm := session.NewManagerWithStore(store, nil)
	workDir := t.TempDir()
	sess, err := sm.New("alpha", workDir)
	require.NoError(t, err)

	enabled := true
	fullCfg := config.DefaultConfig()
	fullCfg.Checkpoints.Enabled = &enabled

	client := newPipeACPClient(t, srv)
	a := newTestACPAgent(t, client, sm, PermissionModeSkip, fullCfg)

	// Turn 1 & Turn 2
	var hist []llm.Message
	for ev := range a.RunConversationStream(t.Context(), hist, "first question", "", llm.ChatOptions{}) {
		if ev.Type == AgentEventTurnComplete {
			hist = ev.Messages
		}
	}
	for range a.RunConversationStream(t.Context(), hist, "second question", "", llm.ChatOptions{}) {
	}
	assert.Equal(t, "remote-1", sm.Current().ExternalSessionID)

	// Rewind turn 2 (conversation-only) → truncates turn 2 and drops remote-1
	res, err := a.RewindConversationOnly(t.Context(), 2)
	require.NoError(t, err)
	assert.Empty(t, sm.Current().ExternalSessionID)
	reloaded, err := store.LoadMeta(sess.ID)
	require.NoError(t, err)
	assert.Empty(t, reloaded.ExternalSessionID)

	// Next turn opens remote-2 and seeds turn 1's history into the prompt
	for range a.RunConversationStream(t.Context(), res.History, "new second question", "", llm.ChatOptions{}) {
	}
	assert.Equal(t, "remote-2", sm.Current().ExternalSessionID)

	srv.mu.Lock()
	lastPrompt := srv.prompts[len(srv.prompts)-1]
	srv.mu.Unlock()
	assert.Contains(t, lastPrompt, "<conversation-history>")
	assert.Contains(t, lastPrompt, "first question")
	assert.NotContains(t, lastPrompt, "second question\n")
	assert.Contains(t, lastPrompt, "new second question")
}

func TestRunACPLoop_SyncsModelAndThinkingAcrossProviderSwitch(t *testing.T) {
	srv := newMockExternalACPAgent()
	modelCat := acp.SessionConfigOptionCategoryModel
	thoughtCat := acp.SessionConfigOptionCategoryThoughtLevel
	modelOpts := acp.SessionConfigSelectOptionsUngrouped{
		{Value: "gemini-4-carbon", Name: "Carbon"},
		{Value: "claude-opus-5-5", Name: "Opus"},
	}
	thoughtOpts := acp.SessionConfigSelectOptionsUngrouped{
		{Value: "medium", Name: "Medium"},
		{Value: "high", Name: "High"},
	}
	srv.configOptions = []acp.SessionConfigOption{
		{Select: &acp.SessionConfigOptionSelect{
			Id:           "model",
			Name:         "Model",
			Category:     &modelCat,
			CurrentValue: "gemini-4-carbon",
			Options:      acp.SessionConfigSelectOptions{Ungrouped: &modelOpts},
		}},
		{Select: &acp.SessionConfigOptionSelect{
			Id:           "thought_level",
			Name:         "Thinking Level",
			Category:     &thoughtCat,
			CurrentValue: "high",
			Options:      acp.SessionConfigSelectOptions{Ungrouped: &thoughtOpts},
		}},
	}
	srv.onPrompt = func(_ context.Context, _ *acp.AgentSideConnection, _ acp.PromptRequest) (acp.PromptResponse, error) {
		return acp.PromptResponse{StopReason: acp.StopReasonEndTurn}, nil
	}

	fullCfg := config.DefaultConfig()
	fullCfg.Providers = []config.ProviderConfig{
		{Name: "ext-carbon", Type: config.ProviderTypeACP, Command: "alpha-cli", Args: []string{"acp", "--stdio"}, Model: "gemini-4-carbon"},
		{Name: "ext-opus", Type: config.ProviderTypeACP, Command: "alpha-cli", Args: []string{"acp", "--stdio"}, Model: "claude-opus-5-5"},
	}
	fullCfg.Provider = "ext-carbon"

	store, err := session.NewFileStore(t.TempDir())
	require.NoError(t, err)
	sm := session.NewManagerWithStore(store, nil)
	_, err = sm.New("ext-carbon", t.TempDir())
	require.NoError(t, err)

	client := newPipeACPClient(t, srv)
	rp, err := llm.BuildProvider(fullCfg, "ext-carbon")
	require.NoError(t, err)
	a, _, err := NewAIAgentWithConfig(t.Context(), AgentConfig{
		Resolved:       rp,
		PermissionMode: PermissionModeSkip,
		SessionManager: sm,
		FullConfig:     fullCfg,
		SkipConfigure:  true,
		Logger:         logger.New("test"),
		UsageRecorder:  llm.NewUsageRecorder(t.TempDir()),
	})
	require.NoError(t, err)
	a.SetTitleGenEnabled(false)
	a.acp.override = client
	t.Cleanup(a.Close)

	// Turn 1: matches initial remote defaults (gemini-4-carbon / high) -> no SetSessionConfigOption
	for range a.RunConversationStream(t.Context(), nil, "hello", "", llm.ChatOptions{}) {
	}
	assert.Equal(t, "remote-1", sm.Current().ExternalSessionID)
	srv.mu.Lock()
	assert.Empty(t, srv.setConfigReqs)
	srv.mu.Unlock()

	// Switch provider to ext-opus and thinking to medium -> reuses client & remote-1, syncs both options
	_, err = a.SetResolvedProvider("ext-opus")
	require.NoError(t, err)
	a.SetThinking(nil, "medium")

	for range a.RunConversationStream(t.Context(), nil, "switch model", "", llm.ChatOptions{}) {
	}
	assert.Equal(t, "remote-1", sm.Current().ExternalSessionID)
	srv.mu.Lock()
	require.Len(t, srv.setConfigReqs, 2)
	assert.Equal(t, acp.SessionConfigId("model"), srv.setConfigReqs[0].ValueId.ConfigId)
	assert.Equal(t, acp.SessionConfigValueId("claude-opus-5-5"), srv.setConfigReqs[0].ValueId.Value)
	assert.Equal(t, acp.SessionConfigId("thought_level"), srv.setConfigReqs[1].ValueId.ConfigId)
	assert.Equal(t, acp.SessionConfigValueId("medium"), srv.setConfigReqs[1].ValueId.Value)
	srv.mu.Unlock()
}

func TestRunACPLoop_LateDiffInToolCallUpdate(t *testing.T) {
	srv := newMockExternalACPAgent()
	srv.onPrompt = func(ctx context.Context, conn *acp.AgentSideConnection, req acp.PromptRequest) (acp.PromptResponse, error) {
		// Start announces raw input first (no diff yet).
		_ = conn.SessionUpdate(ctx, acp.SessionNotification{
			SessionId: req.SessionId,
			Update: acp.StartToolCall(
				"call-late-1",
				"Edit app.go",
				acp.WithStartKind(acp.ToolKindEdit),
				acp.WithStartStatus(acp.ToolCallStatusInProgress),
				acp.WithStartRawInput(map[string]any{"file": "/work/app.go"}),
			),
		})
		// Completion delivers the diff block with no separate text block.
		_ = conn.SessionUpdate(ctx, acp.SessionNotification{
			SessionId: req.SessionId,
			Update: acp.UpdateToolCall(
				"call-late-1",
				acp.WithUpdateStatus(acp.ToolCallStatusCompleted),
				acp.WithUpdateContent([]acp.ToolCallContent{
					acp.ToolDiffContent("/work/app.go", "new line\n", "old line\n"),
				}),
			),
		})
		return acp.PromptResponse{StopReason: acp.StopReasonEndTurn}, nil
	}

	client := newPipeACPClient(t, srv)
	a := newTestACPAgent(t, client, nil, PermissionModeSkip, nil)

	var diffArgsEvent *AgentEvent
	var resultEvent *AgentEvent
	for ev := range a.RunConversationStream(t.Context(), nil, "edit app.go", "", llm.ChatOptions{}) {
		ev := ev
		if ev.Type == AgentEventToolCallArgs && ev.ToolName == tools.ToolNameEdit {
			diffArgsEvent = &ev
		}
		if ev.Type == AgentEventToolResult && ev.ToolID == "call-late-1" {
			resultEvent = &ev
		}
	}
	require.NotNil(t, diffArgsEvent, "late diff in ToolCallUpdate should emit normalized EditFile args")
	assert.Contains(t, diffArgsEvent.ToolArgs, `"old_string":"old line\n"`)
	assert.Contains(t, diffArgsEvent.ToolArgs, `"new_string":"new line\n"`)
	require.NotNil(t, resultEvent)
	assert.Equal(t, tools.ToolNameEdit, resultEvent.ToolName)
	assert.Equal(t, "edited /work/app.go", resultEvent.ToolResult)
}

func TestRunACPLoop_ProviderSwitchAndNonACPTurnResetExternalSession(t *testing.T) {
	srv := newMockExternalACPAgent()
	srv.onPrompt = func(ctx context.Context, conn *acp.AgentSideConnection, req acp.PromptRequest) (acp.PromptResponse, error) {
		_ = conn.SessionUpdate(ctx, acp.SessionNotification{
			SessionId: req.SessionId,
			Update:    acp.UpdateAgentMessageText("acp reply"),
		})
		return acp.PromptResponse{StopReason: acp.StopReasonEndTurn}, nil
	}

	store, err := session.NewFileStore(t.TempDir())
	require.NoError(t, err)
	sm := session.NewManagerWithStore(store, nil)
	workDir := t.TempDir()
	_, err = sm.New("alpha", workDir)
	require.NoError(t, err)

	fullCfg := &config.Config{
		Provider: "alpha",
		Providers: []config.ProviderConfig{
			{Name: "alpha", Type: config.ProviderTypeACP, Command: "alpha-cli"},
			{Name: "beta", Type: config.ProviderTypeACP, Command: "beta-cli"},
		},
	}
	client := newPipeACPClient(t, srv)
	a := newTestACPAgent(t, client, sm, PermissionModeSkip, fullCfg)

	// Turn 1 on ACP provider "alpha"
	var hist []llm.Message
	for ev := range a.RunConversationStream(t.Context(), hist, "hello alpha", "", llm.ChatOptions{}) {
		if ev.Type == AgentEventTurnComplete {
			hist = ev.Messages
		}
	}
	assert.Equal(t, "remote-1", sm.Current().ExternalSessionID)
	assert.Equal(t, "alpha", sm.Current().ExternalSessionProvider)

	// Switch to a different ACP provider "beta": must NOT resume alpha's remote-1
	_, err = a.SetResolvedProvider("beta")
	require.NoError(t, err)
	for ev := range a.RunConversationStream(t.Context(), hist, "hello beta", "", llm.ChatOptions{}) {
		if ev.Type == AgentEventTurnComplete {
			hist = ev.Messages
		}
	}
	assert.Equal(t, "remote-2", sm.Current().ExternalSessionID)
	assert.Equal(t, "beta", sm.Current().ExternalSessionProvider)
	srv.mu.Lock()
	assert.Empty(t, srv.resumed, "switching to a different ACP provider must open a fresh session")
	assert.Contains(t, srv.prompts[len(srv.prompts)-1], "hello alpha")
	srv.mu.Unlock()

	// A non-ACP turn clears ExternalSessionID so switching back to ACP seeds the new turns
	a.Config.Resolved = &llm.ResolvedProvider{
		Provider: &mockStreamProvider{
			name:      config.ProviderTypeOpenAI,
			sequences: [][]llm.StreamEvent{textSeq("local reply")},
		},
		Type:  config.ProviderTypeOpenAI,
		Name:  "local-llm",
		Model: "gpt-test",
	}
	for ev := range a.RunConversationStream(t.Context(), hist, "local question", "", llm.ChatOptions{}) {
		if ev.Type == AgentEventTurnComplete {
			hist = ev.Messages
		}
	}
	assert.Empty(t, sm.Current().ExternalSessionID)
	assert.Empty(t, sm.Current().ExternalSessionProvider)

	// Switch back to "beta": must open remote-3 and seed the local turn's history
	_, err = a.SetResolvedProvider("beta")
	require.NoError(t, err)
	for range a.RunConversationStream(t.Context(), hist, "back to beta", "", llm.ChatOptions{}) {
	}
	assert.Equal(t, "remote-3", sm.Current().ExternalSessionID)
	srv.mu.Lock()
	assert.Contains(t, srv.prompts[len(srv.prompts)-1], "local question")
	srv.mu.Unlock()
}

func TestRunACPLoop_ZeroOutputErrorAndPlanAndOneOffRouting(t *testing.T) {
	t.Run("zero-output prompt error returns nil messages", func(t *testing.T) {
		srv := newMockExternalACPAgent()
		srv.onPrompt = func(_ context.Context, _ *acp.AgentSideConnection, _ acp.PromptRequest) (acp.PromptResponse, error) {
			return acp.PromptResponse{}, fmt.Errorf("backend unavailable")
		}
		client := newPipeACPClient(t, srv)
		a := newTestACPAgent(t, client, nil, PermissionModeSkip, nil)

		var errEv *AgentEvent
		for ev := range a.RunConversationStream(t.Context(), nil, "ping", "", llm.ChatOptions{}) {
			ev := ev
			if ev.Type == AgentEventError {
				errEv = &ev
			}
		}
		require.NotNil(t, errEv)
		assert.Nil(t, errEv.Messages)
	})

	t.Run("plan update emits AgentEventPlanUpdated instead of orphan ToolResult", func(t *testing.T) {
		srv := newMockExternalACPAgent()
		srv.onPrompt = func(ctx context.Context, conn *acp.AgentSideConnection, req acp.PromptRequest) (acp.PromptResponse, error) {
			_ = conn.SessionUpdate(ctx, acp.SessionNotification{
				SessionId: req.SessionId,
				Update: acp.UpdatePlan(
					acp.PlanEntry{Content: "step one", Status: acp.PlanEntryStatusInProgress, Priority: acp.PlanEntryPriorityMedium},
				),
			})
			return acp.PromptResponse{StopReason: acp.StopReasonEndTurn}, nil
		}
		store, err := session.NewFileStore(t.TempDir())
		require.NoError(t, err)
		sm := session.NewManagerWithStore(store, nil)
		_, err = sm.New("alpha", t.TempDir())
		require.NoError(t, err)

		client := newPipeACPClient(t, srv)
		a := newTestACPAgent(t, client, sm, PermissionModeSkip, nil)

		var sawPlan, sawToolRes bool
		for ev := range a.RunConversationStream(t.Context(), nil, "make a plan", "", llm.ChatOptions{}) {
			if ev.Type == AgentEventPlanUpdated {
				sawPlan = true
				assert.Contains(t, ev.ToolArgs, "step one")
			}
			if ev.Type == AgentEventToolResult {
				sawToolRes = true
			}
		}
		assert.True(t, sawPlan)
		assert.False(t, sawToolRes)
	})

	t.Run("update_steps tool call syncs SavePlan and is hidden from tool stream", func(t *testing.T) {
		srv := newMockExternalACPAgent()
		srv.onPrompt = func(ctx context.Context, conn *acp.AgentSideConnection, req acp.PromptRequest) (acp.PromptResponse, error) {
			// Case 1: RawInput arrives right on ToolCall (with "Run update_steps ..." title).
			_ = conn.SessionUpdate(ctx, acp.SessionNotification{
				SessionId: req.SessionId,
				Update: acp.StartToolCall(
					"call-steps-1",
					"Run update_steps steps=[map[status:in_progress title:Step 1]]",
					acp.WithStartRawInput(map[string]any{
						"steps": []map[string]any{
							{"title": "Step 1", "status": "done"},
							{"title": "Step 2", "status": "in_progress"},
							{"title": "Step 3", "status": "skipped"},
							{"title": "Step 4", "status": "failed"},
						},
					}),
				),
			})
			_ = conn.SessionUpdate(ctx, acp.SessionNotification{
				SessionId: req.SessionId,
				Update: acp.UpdateToolCall(
					"call-steps-1",
					acp.WithUpdateStatus(acp.ToolCallStatusCompleted),
					acp.WithUpdateRawOutput("OK"),
				),
			})
			// Case 2: RawInput arrives on ToolCallUpdate instead of ToolCall.
			_ = conn.SessionUpdate(ctx, acp.SessionNotification{
				SessionId: req.SessionId,
				Update:    acp.StartToolCall("call-steps-2", "update_steps"),
			})
			_ = conn.SessionUpdate(ctx, acp.SessionNotification{
				SessionId: req.SessionId,
				Update: acp.UpdateToolCall(
					"call-steps-2",
					acp.WithUpdateRawInput(map[string]any{
						"steps": []map[string]any{
							{"title": "Step 1", "status": "done"},
							{"title": "Step 2", "status": "done"},
						},
					}),
					acp.WithUpdateStatus(acp.ToolCallStatusCompleted),
				),
			})
			return acp.PromptResponse{StopReason: acp.StopReasonEndTurn}, nil
		}
		store, err := session.NewFileStore(t.TempDir())
		require.NoError(t, err)
		sm := session.NewManagerWithStore(store, nil)
		sess, err := sm.New("alpha", t.TempDir())
		require.NoError(t, err)

		client := newPipeACPClient(t, srv)
		a := newTestACPAgent(t, client, sm, PermissionModeSkip, nil)

		var planEvents []string
		var sawToolEvent bool
		for ev := range a.RunConversationStream(t.Context(), nil, "do the work", "", llm.ChatOptions{}) {
			switch ev.Type {
			case AgentEventPlanUpdated:
				planEvents = append(planEvents, ev.ToolArgs)
			case AgentEventToolCallStart, AgentEventToolCallArgs, AgentEventToolResult:
				sawToolEvent = true
			}
		}

		require.Len(t, planEvents, 2)
		assert.False(t, sawToolEvent, "update_steps must be hidden from tool call events")
		assert.Contains(t, planEvents[0], `"status":"completed"`)
		assert.Contains(t, planEvents[0], `"status":"in_progress"`)
		assert.Contains(t, planEvents[0], `Step 3 (skipped)`)
		assert.Contains(t, planEvents[0], `Step 4 (failed)`)
		assert.Contains(t, planEvents[1], `"content":"Step 2","status":"completed"`)

		// Session transcript must not record update_steps as a tool call card.
		msgs, err := store.LoadMessages(sess.ID)
		require.NoError(t, err)
		for _, m := range msgs {
			assert.NotEqual(t, session.MessageTypeToolCall, m.Type)
			assert.NotEqual(t, session.MessageTypeToolResult, m.Type)
		}
	})

	t.Run("one-off with dedicated ACP provider routes to ACP even on non-ACP main agent", func(t *testing.T) {
		srv := newMockExternalACPAgent()
		srv.onPrompt = func(ctx context.Context, conn *acp.AgentSideConnection, req acp.PromptRequest) (acp.PromptResponse, error) {
			_ = conn.SessionUpdate(ctx, acp.SessionNotification{
				SessionId: req.SessionId,
				Update:    acp.UpdateAgentMessageText("one-off acp ok"),
			})
			return acp.PromptResponse{StopReason: acp.StopReasonEndTurn}, nil
		}
		client := newPipeACPClient(t, srv)
		a, _, err := NewAIAgentWithConfig(t.Context(), AgentConfig{
			Resolved: &llm.ResolvedProvider{
				Provider: &mockStreamProvider{},
				Type:     config.ProviderTypeOpenAI,
				Name:     "main-openai",
				Model:    "gpt-test",
			},
			PermissionMode: PermissionModeSkip,
			SkipConfigure:  true,
			Logger:         logger.New("test"),
			UsageRecorder:  llm.NewUsageRecorder(t.TempDir()),
		})
		require.NoError(t, err)
		a.acp.override = client
		t.Cleanup(a.Close)

		acpRP, err := llm.NewProviderFromConfig(&config.ProviderConfig{
			Name:    "review-acp",
			Type:    config.ProviderTypeACP,
			Command: "review-cli",
		})
		require.NoError(t, err)

		var final string
		for ev := range a.RunOneOffStream(t.Context(), acpRP.Provider, "sys", "review diff", llm.ChatOptions{}) {
			if ev.Type == AgentEventTurnComplete && ev.Result != nil {
				final = ev.Result.Response
			}
		}
		assert.Equal(t, "one-off acp ok", final)
	})

	t.Run("toggling MCP server in FullConfig syncs to external ACP session on next turn", func(t *testing.T) {
		srv := newMockExternalACPAgent()
		store, err := session.NewFileStore(t.TempDir())
		require.NoError(t, err)
		sm := session.NewManagerWithStore(store, nil)
		_, err = sm.New("alpha", t.TempDir())
		require.NoError(t, err)

		client := newPipeACPClient(t, srv)
		a := newTestACPAgent(t, client, sm, PermissionModeSkip, nil)

		enabled := true
		disabled := false
		a.Config.FullConfig = &config.Config{
			MCPServers: []config.MCPServerConfig{
				{
					Name:    "fs",
					Type:    config.MCPTransportStdio,
					Command: "/usr/bin/mcp-fs",
					Enabled: &enabled,
				},
				{
					Name:    "docs",
					Type:    config.MCPTransportHTTP,
					URL:     "https://docs.example.com/mcp",
					Enabled: &disabled,
				},
			},
		}

		// Turn 1: only "fs" is enabled.
		for range a.RunConversationStream(t.Context(), nil, "turn 1", "", llm.ChatOptions{}) {
		}
		sid := sm.Current().ExternalSessionID
		require.NotEmpty(t, sid)
		srv.mu.Lock()
		require.Len(t, srv.sessionMCPs[sid], 1)
		assert.Equal(t, "fs", srv.sessionMCPs[sid][0].Stdio.Name)
		assert.Empty(t, srv.resumed)
		srv.mu.Unlock()

		// Toggle "docs" on and "fs" off, then run Turn 2.
		a.Config.FullConfig.MCPServers[0].Enabled = &disabled
		a.Config.FullConfig.MCPServers[1].Enabled = &enabled
		for range a.RunConversationStream(t.Context(), nil, "turn 2", "", llm.ChatOptions{}) {
		}
		srv.mu.Lock()
		require.Equal(t, []string{sid}, srv.resumed)
		require.Len(t, srv.sessionMCPs[sid], 1)
		require.NotNil(t, srv.sessionMCPs[sid][0].Http)
		assert.Equal(t, "docs", srv.sessionMCPs[sid][0].Http.Name)
		assert.Equal(t, "http", srv.sessionMCPs[sid][0].Http.Type)
		srv.mu.Unlock()
	})
}

func TestConvertConfigMCPServersToACP(t *testing.T) {
	prevBase := config.BaseDir()
	config.SetBaseDir(t.TempDir())
	t.Cleanup(func() { config.SetBaseDir(prevBase) })

	oauthSrv := config.MCPServerConfig{
		Name:  "oauth-api",
		Type:  config.MCPTransportHTTP,
		URL:   "https://api.example.com/mcp",
		OAuth: &config.MCPOAuthConfig{},
	}
	store, err := mcp.NewFileTokenStore(oauthSrv.TokenStorageName())
	require.NoError(t, err)
	require.NoError(t, store.SaveToken(t.Context(), &transport.Token{
		AccessToken: "secret-access-token",
		TokenType:   "bearer",
		ExpiresAt:   time.Now().Add(time.Hour),
	}))

	expiredSrv := config.MCPServerConfig{
		Name:  "expired-api",
		Type:  config.MCPTransportHTTP,
		URL:   "https://expired.example.com/mcp",
		OAuth: &config.MCPOAuthConfig{},
	}
	expStore, err := mcp.NewFileTokenStore(expiredSrv.TokenStorageName())
	require.NoError(t, err)
	require.NoError(t, expStore.SaveToken(t.Context(), &transport.Token{
		AccessToken: "old-token",
		TokenType:   "Bearer",
		ExpiresAt:   time.Now().Add(-time.Minute),
	}))

	disabled := false
	got := convertConfigMCPServersToACP(t.Context(), []config.MCPServerConfig{
		{
			Name:    "disabled-srv",
			Type:    config.MCPTransportStdio,
			Command: "/bin/nope",
			Enabled: &disabled,
		},
		{
			Name:    "stdio-srv",
			Command: "/usr/bin/mcp",
			Args:    []string{"serve"},
			Env:     map[string]string{"B": "2", "A": "1"},
		},
		oauthSrv,
		{
			Name:    "explicit-auth",
			Type:    config.MCPTransportHTTP,
			URL:     "https://api.example.com/mcp",
			Headers: map[string]string{"Authorization": "Bearer custom-token", "X-Env": "prod"},
			OAuth:   &config.MCPOAuthConfig{},
		},
		expiredSrv,
	})

	require.Len(t, got, 4)

	// 1. stdio with sorted env
	require.NotNil(t, got[0].Stdio)
	assert.Equal(t, "stdio-srv", got[0].Stdio.Name)
	assert.Equal(t, []string{"serve"}, got[0].Stdio.Args)
	assert.Equal(t, []acp.EnvVariable{{Name: "A", Value: "1"}, {Name: "B", Value: "2"}}, got[0].Stdio.Env)

	// 2. HTTP with injected OAuth Bearer token
	require.NotNil(t, got[1].Http)
	assert.Equal(t, "http", got[1].Http.Type)
	assert.Equal(t, "oauth-api", got[1].Http.Name)
	assert.Equal(t, []acp.HttpHeader{{Name: "Authorization", Value: "Bearer secret-access-token"}}, got[1].Http.Headers)

	// 3. Explicit Authorization header is preserved (not overwritten by OAuth store)
	require.NotNil(t, got[2].Http)
	assert.Equal(t, []acp.HttpHeader{
		{Name: "Authorization", Value: "Bearer custom-token"},
		{Name: "X-Env", Value: "prod"},
	}, got[2].Http.Headers)

	// 4. Expired OAuth token is not injected
	require.NotNil(t, got[3].Http)
	assert.Empty(t, got[3].Http.Headers)
}

func TestRunBtwStream_ACPCarriesHistoryAndInstruction(t *testing.T) {
	srv := newMockExternalACPAgent()
	store, err := session.NewFileStore(t.TempDir())
	require.NoError(t, err)
	sm := session.NewManagerWithStore(store, nil)
	_, err = sm.New("alpha", t.TempDir())
	require.NoError(t, err)

	var gotPrompt string
	var btwSessionID string
	editKind := acp.ToolKindEdit
	readKind := acp.ToolKindRead
	editTitle := "edit_file"
	readTitle := "read_file"
	var editOutcome, readOutcome acp.RequestPermissionOutcome

	srv.onPrompt = func(ctx context.Context, conn *acp.AgentSideConnection, req acp.PromptRequest) (acp.PromptResponse, error) {
		btwSessionID = string(req.SessionId)
		if len(req.Prompt) > 0 && req.Prompt[0].Text != nil {
			gotPrompt = req.Prompt[0].Text.Text
		}
		editResp, err := conn.RequestPermission(ctx, acp.RequestPermissionRequest{
			SessionId: req.SessionId,
			ToolCall: acp.ToolCallUpdate{
				ToolCallId: "tc-edit",
				Title:      &editTitle,
				Kind:       &editKind,
			},
			Options: []acp.PermissionOption{
				{OptionId: "allow", Name: "Allow", Kind: acp.PermissionOptionKindAllowOnce},
				{OptionId: "deny", Name: "Deny", Kind: acp.PermissionOptionKindRejectOnce},
			},
		})
		if err != nil {
			return acp.PromptResponse{}, err
		}
		editOutcome = editResp.Outcome

		readResp, err := conn.RequestPermission(ctx, acp.RequestPermissionRequest{
			SessionId: req.SessionId,
			ToolCall: acp.ToolCallUpdate{
				ToolCallId: "tc-read",
				Title:      &readTitle,
				Kind:       &readKind,
			},
			Options: []acp.PermissionOption{
				{OptionId: "allow", Name: "Allow", Kind: acp.PermissionOptionKindAllowOnce},
				{OptionId: "deny", Name: "Deny", Kind: acp.PermissionOptionKindRejectOnce},
			},
		})
		if err != nil {
			return acp.PromptResponse{}, err
		}
		readOutcome = readResp.Outcome

		_ = conn.SessionUpdate(ctx, acp.SessionNotification{
			SessionId: req.SessionId,
			Update:    acp.UpdateAgentMessageText("旁注已看到历史"),
		})
		return acp.PromptResponse{StopReason: acp.StopReasonEndTurn}, nil
	}

	client := newPipeACPClient(t, srv)
	a := newTestACPAgent(t, client, sm, PermissionModeSkip, nil)
	enabled := true
	a.Config.FullConfig = &config.Config{
		MCPServers: []config.MCPServerConfig{
			{Name: "fs", Type: config.MCPTransportStdio, Command: "/usr/bin/mcp-fs", Enabled: &enabled},
		},
	}

	history := []llm.Message{
		{Role: "user", ContentParts: []llm.ContentPart{{Type: llm.ContentPartText, Text: "桌面端的使用体验能优化吗"}}},
		{Role: "assistant", Content: "3. 多个任务并行时，找待确认会话不够直接"},
	}

	result, _ := drainAgentEvents(a.RunBtwStream(t.Context(), "3 你想怎么改", history, "SYSTEM-LOCAL-ONLY"))
	require.NotNil(t, result)
	require.NoError(t, result.Error)
	assert.Equal(t, "旁注已看到历史", result.Response)

	assert.Contains(t, gotPrompt, "<conversation-history>")
	assert.Contains(t, gotPrompt, "桌面端的使用体验能优化吗")
	assert.Contains(t, gotPrompt, "3. 多个任务并行时，找待确认会话不够直接")
	assert.Contains(t, gotPrompt, "Side question (/btw)")
	assert.Contains(t, gotPrompt, "3 你想怎么改")
	assert.NotContains(t, gotPrompt, "SYSTEM-LOCAL-ONLY")

	require.NotNil(t, editOutcome.Selected)
	assert.Equal(t, acp.PermissionOptionId("deny"), editOutcome.Selected.OptionId)
	require.NotNil(t, readOutcome.Selected)
	assert.Equal(t, acp.PermissionOptionId("allow"), readOutcome.Selected.OptionId)

	srv.mu.Lock()
	mcps := srv.sessionMCPs[btwSessionID]
	closed := append([]string(nil), srv.closed...)
	srv.mu.Unlock()
	assert.Empty(t, mcps, "read-only /btw session should not inherit MCP servers")
	assert.Contains(t, closed, btwSessionID, "temporary /btw ACP session should be closed afterwards")

	msgs, err := sm.LoadMessages()
	require.NoError(t, err)
	assert.Empty(t, msgs, "/btw should write nothing to the session")
}

func TestRunACPLoop_DeliversOneShotNoticesAndSkipsOneOff(t *testing.T) {
	srv := newMockExternalACPAgent()
	client := newPipeACPClient(t, srv)

	store, err := session.NewFileStore(t.TempDir())
	require.NoError(t, err)
	sm := session.NewManagerWithStore(store, nil)
	_, err = sm.New("alpha", t.TempDir())
	require.NoError(t, err)

	a := newTestACPAgent(t, client, sm, PermissionModeSkip, nil)

	// Queue an out-of-band notice (e.g. /commit or user-stopped background task).
	a.PostNotice("The user ran /commit and committed abc123.")

	// A one-off run (/btw, /review, /commit) must NOT consume the notice.
	res, _ := drainAgentEvents(a.RunOneOffStream(t.Context(), nil, "side check", "", llm.ChatOptions{}))
	require.NotNil(t, res)
	require.NoError(t, res.Error)

	srv.mu.Lock()
	require.Len(t, srv.prompts, 1)
	assert.NotContains(t, srv.prompts[0], "abc123")
	srv.mu.Unlock()

	// The next real conversation turn receives the notice wrapped in <system-reminder>.
	res, _ = drainAgentEvents(a.RunConversationStream(t.Context(), nil, "continue", "", llm.ChatOptions{}))
	require.NotNil(t, res)
	require.NoError(t, res.Error)

	srv.mu.Lock()
	require.Len(t, srv.prompts, 2)
	assert.Contains(t, srv.prompts[1], "<system-reminder>")
	assert.Contains(t, srv.prompts[1], "The user ran /commit and committed abc123.")
	assert.Contains(t, srv.prompts[1], "continue")
	srv.mu.Unlock()

	// Notices are one-shot: a subsequent turn does not repeat it.
	res, _ = drainAgentEvents(a.RunConversationStream(t.Context(), nil, "next", "", llm.ChatOptions{}))
	require.NotNil(t, res)
	require.NoError(t, res.Error)

	srv.mu.Lock()
	require.Len(t, srv.prompts, 3)
	assert.NotContains(t, srv.prompts[2], "abc123")
	srv.mu.Unlock()
}
