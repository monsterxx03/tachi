package acpclient

import (
	"context"
	"fmt"
	"io"
	"sync"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeACPAgent struct {
	acp.Agent

	mu            sync.Mutex
	conn          *acp.AgentSideConnection
	sessions      map[string][]string // sessionID -> additionalDirs
	nextSeq       int
	cancelled     chan string
	configOptions []acp.SessionConfigOption
	setConfigReqs []acp.SetSessionConfigOptionRequest
	onPrompt      func(ctx context.Context, conn *acp.AgentSideConnection, req acp.PromptRequest) (acp.PromptResponse, error)
}

func newFakeACPAgent() *fakeACPAgent {
	return &fakeACPAgent{
		sessions:  make(map[string][]string),
		cancelled: make(chan string, 4),
	}
}

func (f *fakeACPAgent) Initialize(_ context.Context, _ acp.InitializeRequest) (acp.InitializeResponse, error) {
	return acp.InitializeResponse{
		ProtocolVersion: acp.ProtocolVersionNumber,
		AgentCapabilities: acp.AgentCapabilities{
			LoadSession: true,
			PromptCapabilities: acp.PromptCapabilities{
				Image: true,
			},
			SessionCapabilities: acp.SessionCapabilities{
				Resume:                &acp.SessionResumeCapabilities{},
				Close:                 &acp.SessionCloseCapabilities{},
				AdditionalDirectories: &acp.SessionAdditionalDirectoriesCapabilities{},
			},
		},
		AgentInfo: &acp.Implementation{Name: "alpha-acp", Version: "1.0.0"},
	}, nil
}

func (f *fakeACPAgent) NewSession(_ context.Context, req acp.NewSessionRequest) (acp.NewSessionResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextSeq++
	id := fmt.Sprintf("ext-sess-%d", f.nextSeq)
	f.sessions[id] = append([]string(nil), req.AdditionalDirectories...)
	return acp.NewSessionResponse{
		SessionId:     acp.SessionId(id),
		ConfigOptions: append([]acp.SessionConfigOption(nil), f.configOptions...),
	}, nil
}

func (f *fakeACPAgent) SetSessionConfigOption(_ context.Context, req acp.SetSessionConfigOptionRequest) (acp.SetSessionConfigOptionResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.setConfigReqs = append(f.setConfigReqs, req)
	if req.ValueId != nil {
		for i := range f.configOptions {
			if f.configOptions[i].Select != nil && f.configOptions[i].Select.Id == req.ValueId.ConfigId {
				f.configOptions[i].Select.CurrentValue = req.ValueId.Value
			}
		}
	}
	return acp.SetSessionConfigOptionResponse{
		ConfigOptions: append([]acp.SessionConfigOption(nil), f.configOptions...),
	}, nil
}

func (f *fakeACPAgent) ResumeSession(_ context.Context, req acp.ResumeSessionRequest) (acp.ResumeSessionResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := string(req.SessionId)
	if _, ok := f.sessions[id]; !ok {
		return acp.ResumeSessionResponse{}, fmt.Errorf("unknown session %s", id)
	}
	f.sessions[id] = append([]string(nil), req.AdditionalDirectories...)
	return acp.ResumeSessionResponse{}, nil
}

func (f *fakeACPAgent) CloseSession(_ context.Context, req acp.CloseSessionRequest) (acp.CloseSessionResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.sessions, string(req.SessionId))
	return acp.CloseSessionResponse{}, nil
}

func (f *fakeACPAgent) Cancel(_ context.Context, req acp.CancelNotification) error {
	select {
	case f.cancelled <- string(req.SessionId):
	default:
	}
	return nil
}

func (f *fakeACPAgent) Prompt(ctx context.Context, req acp.PromptRequest) (acp.PromptResponse, error) {
	if f.onPrompt != nil {
		return f.onPrompt(ctx, f.conn, req)
	}
	return acp.PromptResponse{StopReason: acp.StopReasonEndTurn}, nil
}

func setupPipeClient(t *testing.T, agent *fakeACPAgent) *Client {
	t.Helper()
	c2aR, c2aW := io.Pipe()
	a2cR, a2cW := io.Pipe()

	agentConn := acp.NewAgentSideConnection(agent, a2cW, c2aR)
	agent.conn = agentConn

	client, err := NewWithStreams(t.Context(), Config{ClientName: "tachi-test"}, c2aW, a2cR)
	require.NoError(t, err)

	t.Cleanup(func() {
		_ = client.Close()
		_ = a2cW.Close()
		_ = c2aR.Close()
		_ = a2cR.Close()
	})
	return client
}

func TestClient_SessionLifecycleAndFallback(t *testing.T) {
	srv := newFakeACPAgent()
	client := setupPipeClient(t, srv)

	assert.True(t, client.Alive())
	assert.True(t, client.SupportsImages())

	// 1. Fresh session
	sid, resumed, err := client.EnsureSession(t.Context(), "", "/work", []string{"/extra"})
	require.NoError(t, err)
	assert.False(t, resumed)
	assert.Equal(t, "ext-sess-1", sid)

	// 2. Reuse in-memory when roots match
	sid2, resumed2, err := client.EnsureSession(t.Context(), sid, "/work", []string{"/extra"})
	require.NoError(t, err)
	assert.True(t, resumed2)
	assert.Equal(t, sid, sid2)

	// 3. Update roots via session/resume
	sid3, resumed3, err := client.EnsureSession(t.Context(), sid, "/work", []string{"/extra2"})
	require.NoError(t, err)
	assert.True(t, resumed3)
	assert.Equal(t, sid, sid3)
	srv.mu.Lock()
	assert.Equal(t, []string{"/extra2"}, srv.sessions[sid])
	srv.mu.Unlock()

	// 4. Unknown external session falls back to session/new with resumed=false
	sid4, resumed4, err := client.EnsureSession(t.Context(), "stale-id", "/work", nil)
	require.NoError(t, err)
	assert.False(t, resumed4)
	assert.Equal(t, "ext-sess-2", sid4)
}

func TestClient_PromptPermissionAndCancel(t *testing.T) {
	srv := newFakeACPAgent()
	var selectedOpt string
	srv.onPrompt = func(ctx context.Context, conn *acp.AgentSideConnection, req acp.PromptRequest) (acp.PromptResponse, error) {
		permResp, err := conn.RequestPermission(ctx, acp.RequestPermissionRequest{
			SessionId: req.SessionId,
			ToolCall:  acp.ToolCallUpdate{ToolCallId: "tc-1"},
			Options: []acp.PermissionOption{
				{OptionId: "opt-once", Name: "Once", Kind: acp.PermissionOptionKindAllowOnce},
				{OptionId: "opt-always", Name: "Always", Kind: acp.PermissionOptionKindAllowAlways},
				{OptionId: "opt-reject", Name: "Reject", Kind: acp.PermissionOptionKindRejectOnce},
			},
		})
		if err != nil {
			return acp.PromptResponse{}, err
		}
		if permResp.Outcome.Selected != nil {
			selectedOpt = string(permResp.Outcome.Selected.OptionId)
		}
		_ = conn.SessionUpdate(ctx, acp.SessionNotification{
			SessionId: req.SessionId,
			Update:    acp.UpdateAgentMessageText("approved:" + selectedOpt),
		})
		return acp.PromptResponse{StopReason: acp.StopReasonEndTurn}, nil
	}

	client := setupPipeClient(t, srv)
	sid, _, err := client.EnsureSession(t.Context(), "", "/work", nil)
	require.NoError(t, err)

	var gotText string
	resp, err := client.Prompt(t.Context(), sid, []acp.ContentBlock{acp.TextBlock("hi")}, TurnCallbacks{
		OnUpdate: func(_ context.Context, u acp.SessionUpdate) {
			if u.AgentMessageChunk != nil && u.AgentMessageChunk.Content.Text != nil {
				gotText += u.AgentMessageChunk.Content.Text.Text
			}
		},
		OnPermission: func(_ context.Context, _ acp.RequestPermissionRequest) (PermissionDecision, error) {
			return PermissionAllowAlways, nil
		},
	})
	require.NoError(t, err)
	assert.Equal(t, acp.StopReasonEndTurn, resp.StopReason)
	assert.Equal(t, "opt-always", selectedOpt)
	assert.Equal(t, "approved:opt-always", gotText)

	// Cancellation sends CancelNotification and returns StopReasonCancelled.
	srv.onPrompt = func(_ context.Context, _ *acp.AgentSideConnection, req acp.PromptRequest) (acp.PromptResponse, error) {
		<-srv.cancelled
		return acp.PromptResponse{StopReason: acp.StopReasonCancelled}, nil
	}
	turnCtx, cancel := context.WithCancel(t.Context())
	go func() {
		time.Sleep(30 * time.Millisecond)
		cancel()
	}()
	cancelResp, err := client.Prompt(turnCtx, sid, []acp.ContentBlock{acp.TextBlock("slow")}, TurnCallbacks{})
	require.NoError(t, err)
	assert.Equal(t, acp.StopReasonCancelled, cancelResp.StopReason)
}

func TestClient_SyncSessionConfig(t *testing.T) {
	srv := newFakeACPAgent()
	modelCat := acp.SessionConfigOptionCategoryModel
	thoughtCat := acp.SessionConfigOptionCategoryThoughtLevel
	modelOpts := acp.SessionConfigSelectOptionsUngrouped{
		{Value: "gemini-4-neon", Name: "Neon"},
		{Value: "gemini-4-carbon", Name: "Carbon"},
	}
	thoughtOpts := acp.SessionConfigSelectOptionsUngrouped{
		{Value: "low", Name: "Low"},
		{Value: "high", Name: "High"},
	}
	srv.configOptions = []acp.SessionConfigOption{
		{Select: &acp.SessionConfigOptionSelect{
			Id:           "model",
			Name:         "Model",
			Category:     &modelCat,
			CurrentValue: "gemini-4-neon",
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

	client := setupPipeClient(t, srv)
	sid, _, err := client.EnsureSession(t.Context(), "", "/work", nil)
	require.NoError(t, err)

	// Matching current values should not emit any SetSessionConfigOption RPC.
	require.NoError(t, client.SyncSessionConfig(t.Context(), sid, "gemini-4-neon", "high"))
	srv.mu.Lock()
	assert.Empty(t, srv.setConfigReqs)
	srv.mu.Unlock()

	// Changing model + supported thought level emits two SetSessionConfigOption calls.
	require.NoError(t, client.SyncSessionConfig(t.Context(), sid, "gemini-4-carbon", "low"))
	srv.mu.Lock()
	require.Len(t, srv.setConfigReqs, 2)
	assert.Equal(t, acp.SessionConfigId("model"), srv.setConfigReqs[0].ValueId.ConfigId)
	assert.Equal(t, acp.SessionConfigValueId("gemini-4-carbon"), srv.setConfigReqs[0].ValueId.Value)
	assert.Equal(t, acp.SessionConfigId("thought_level"), srv.setConfigReqs[1].ValueId.ConfigId)
	assert.Equal(t, acp.SessionConfigValueId("low"), srv.setConfigReqs[1].ValueId.Value)
	srv.mu.Unlock()

	// Unsupported thought level (e.g. "xhigh") is gracefully skipped without error.
	require.NoError(t, client.SyncSessionConfig(t.Context(), sid, "gemini-4-carbon", "xhigh"))
	srv.mu.Lock()
	assert.Len(t, srv.setConfigReqs, 2)
	srv.mu.Unlock()
}

func TestClient_PermissionFailsClosedWithoutHandler(t *testing.T) {
	srv := newFakeACPAgent()
	var gotOutcome acp.RequestPermissionOutcome
	srv.onPrompt = func(ctx context.Context, conn *acp.AgentSideConnection, req acp.PromptRequest) (acp.PromptResponse, error) {
		resp, err := conn.RequestPermission(ctx, acp.RequestPermissionRequest{
			SessionId: req.SessionId,
			ToolCall:  acp.ToolCallUpdate{ToolCallId: "tc-deny"},
			Options: []acp.PermissionOption{
				{OptionId: "opt-once", Name: "Once", Kind: acp.PermissionOptionKindAllowOnce},
				{OptionId: "opt-reject", Name: "Reject", Kind: acp.PermissionOptionKindRejectOnce},
			},
		})
		if err != nil {
			return acp.PromptResponse{}, err
		}
		gotOutcome = resp.Outcome
		return acp.PromptResponse{StopReason: acp.StopReasonEndTurn}, nil
	}

	client := setupPipeClient(t, srv)
	sid, _, err := client.EnsureSession(t.Context(), "", "/work", nil)
	require.NoError(t, err)

	// Nil OnPermission must fail closed (Cancelled), never auto-approve.
	_, err = client.Prompt(t.Context(), sid, []acp.ContentBlock{acp.TextBlock("hi")}, TurnCallbacks{})
	require.NoError(t, err)
	assert.Nil(t, gotOutcome.Selected)
	assert.NotNil(t, gotOutcome.Cancelled)

	// Out-of-turn permission request (no active prompt for session) must also fail closed.
	outResp, err := srv.conn.RequestPermission(t.Context(), acp.RequestPermissionRequest{
		SessionId: acp.SessionId(sid),
		ToolCall:  acp.ToolCallUpdate{ToolCallId: "tc-stale"},
		Options: []acp.PermissionOption{
			{OptionId: "opt-once", Name: "Once", Kind: acp.PermissionOptionKindAllowOnce},
		},
	})
	require.NoError(t, err)
	assert.Nil(t, outResp.Outcome.Selected)
	assert.NotNil(t, outResp.Outcome.Cancelled)
}

func TestClient_CancelGraceExpiryMarksClientNotAlive(t *testing.T) {
	srv := newFakeACPAgent()
	unblock := make(chan struct{})
	defer close(unblock)
	srv.onPrompt = func(_ context.Context, _ *acp.AgentSideConnection, _ acp.PromptRequest) (acp.PromptResponse, error) {
		<-unblock
		return acp.PromptResponse{StopReason: acp.StopReasonEndTurn}, nil
	}

	client := setupPipeClient(t, srv)
	client.cancelGrace = 30 * time.Millisecond
	sid, _, err := client.EnsureSession(t.Context(), "", "/work", nil)
	require.NoError(t, err)
	assert.True(t, client.Alive())

	turnCtx, cancel := context.WithCancel(t.Context())
	go func() {
		time.Sleep(15 * time.Millisecond)
		cancel()
	}()
	resp, err := client.Prompt(turnCtx, sid, []acp.ContentBlock{acp.TextBlock("stuck")}, TurnCallbacks{})
	require.NoError(t, err)
	assert.Equal(t, acp.StopReasonCancelled, resp.StopReason)
	assert.False(t, client.Alive(), "client must not be reused after cancel grace expired")
}
