package agent

import (
	"context"
	"io"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/monsterxx03/tachi/agent/acpclient"
	"github.com/monsterxx03/tachi/agent/tools"
	"github.com/monsterxx03/tachi/llm"
	"github.com/monsterxx03/tachi/session"
)

func newPipeACPClientWithConfig(t *testing.T, srv *mockExternalACPAgent, cfg acpclient.Config) *acpclient.Client {
	t.Helper()
	c2aR, c2aW := io.Pipe()
	a2cR, a2cW := io.Pipe()

	srv.conn = acp.NewAgentSideConnection(srv, a2cW, c2aR)
	if cfg.ClientName == "" {
		cfg.ClientName = "tachi-test"
	}
	client, err := acpclient.NewWithStreams(t.Context(), cfg, c2aW, a2cR)
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = client.Close()
		_ = a2cW.Close()
		_ = c2aR.Close()
		_ = a2cR.Close()
	})
	return client
}

func TestBuildQuestionsFromElicitationForm_VariantsAndTypedAnswers(t *testing.T) {
	form := &acp.UnstableCreateElicitationForm{
		Mode:    "form",
		Message: "Configure deployment",
		RequestedSchema: acp.UnstableElicitationSchema{
			Type:     "object",
			Required: []string{"region", "flags", "port"},
			Properties: map[string]any{
				"region": map[string]any{
					"type":        "string",
					"title":       "Region",
					"description": "Target region",
					"oneOf": []map[string]any{
						{"const": "us-east", "title": "US East", "description": "Virginia"},
						{"const": "eu-west", "title": "EU West", "description": "Dublin"},
					},
				},
				"flags": map[string]any{
					"type":        "array",
					"title":       "Flags",
					"description": "Enable features",
					"items": map[string]any{
						"anyOf": []map[string]any{
							{"const": "tls", "title": "TLS"},
							{"const": "metrics", "title": "Metrics"},
						},
					},
				},
				"port": map[string]any{
					"type":        "integer",
					"title":       "Port",
					"description": "Listen port",
				},
				"confirm": map[string]any{
					"type":        "boolean",
					"title":       "Confirm",
					"description": "Deploy now?",
				},
				"enum_field": map[string]any{
					"type":        "string",
					"title":       "Mode",
					"description": "Pick mode",
					"enum":        []any{"fast", "safe"},
					"enumNames":   []any{"Fast Mode", "Safe Mode"},
				},
			},
		},
	}

	spec := buildQuestionsFromElicitationForm(form)
	require.Len(t, spec.questions, 5)
	assert.Equal(t, "Target region", spec.questions[0].Question)
	assert.False(t, spec.questions[0].MultiSelect)
	require.Len(t, spec.questions[0].Options, 2)
	assert.Equal(t, "US East", spec.questions[0].Options[0].Label)

	assert.Equal(t, "Enable features", spec.questions[1].Question)
	assert.True(t, spec.questions[1].MultiSelect)
	require.Len(t, spec.questions[1].Options, 2)

	assert.Equal(t, "Listen port", spec.questions[2].Question)
	assert.Empty(t, spec.questions[2].Options)

	assert.Equal(t, "Deploy now?", spec.questions[3].Question)
	require.Len(t, spec.questions[3].Options, 2)
	assert.Equal(t, "Yes", spec.questions[3].Options[0].Label)

	assert.Equal(t, "Pick mode", spec.questions[4].Question)
	assert.Equal(t, "Fast Mode", spec.questions[4].Options[0].Label)

	content := buildElicitationContent(spec, map[string]string{
		"Target region":   "EU West",
		"Enable features": "TLS, Metrics",
		"Listen port":     "8443",
		"Deploy now?":     "Yes",
		"Pick mode":       "Safe Mode",
	})
	assert.Equal(t, "eu-west", content["region"])
	assert.Equal(t, []any{"tls", "metrics"}, content["flags"])
	assert.Equal(t, int64(8443), content["port"])
	assert.Equal(t, true, content["confirm"])
	assert.Equal(t, "safe", content["enum_field"])
}

func TestBuildQuestionsFromElicitationForm_EmptyAndDuplicateDescriptions(t *testing.T) {
	emptySpec := buildQuestionsFromElicitationForm(&acp.UnstableCreateElicitationForm{
		Mode:    "form",
		Message: "Enter a note",
		RequestedSchema: acp.UnstableElicitationSchema{
			Type:       "object",
			Properties: map[string]any{},
		},
	})
	require.Len(t, emptySpec.questions, 1)
	assert.Equal(t, "Enter a note", emptySpec.questions[0].Question)
	assert.Empty(t, buildElicitationContent(emptySpec, map[string]string{"Enter a note": "ok"}))

	dupSpec := buildQuestionsFromElicitationForm(&acp.UnstableCreateElicitationForm{
		Mode: "form",
		RequestedSchema: acp.UnstableElicitationSchema{
			Type:     "object",
			Required: []string{"first", "second"},
			Properties: map[string]any{
				"first":  map[string]any{"type": "string", "description": "Same"},
				"second": map[string]any{"type": "string", "description": "Same"},
			},
		},
	})
	require.Len(t, dupSpec.questions, 2)
	assert.NotEqual(t, dupSpec.questions[0].Question, dupSpec.questions[1].Question)
	content := buildElicitationContent(dupSpec, map[string]string{
		dupSpec.questions[0].Question: "v1",
		dupSpec.questions[1].Question: "v2",
	})
	assert.Equal(t, "v1", content["first"])
	assert.Equal(t, "v2", content["second"])
}

func TestBuildQuestionsFromElicitationForm_AbsorbsCompanionOtherAndShortensHeaders(t *testing.T) {
	form := &acp.UnstableCreateElicitationForm{
		Mode: "form",
		RequestedSchema: acp.UnstableElicitationSchema{
			Type:     "object",
			Required: []string{"q1", "q2"},
			Properties: map[string]any{
				"q1": map[string]any{
					"type":  "string",
					"title": "刚才完成的外部助手提问弹窗功能，接下来想怎么处理？",
					"enum":  []any{"实测后再提交", "直接先提交"},
				},
				// Companion "Other" placed in the map without Required ordering (mirrors agy acp)
				"Other": map[string]any{
					"type":        "string",
					"title":       "Other",
					"description": "Optional free-form answer to: 刚才完成的外部助手提问弹窗功能，接下来想怎么处理？",
				},
				"q2": map[string]any{
					"type":  "array",
					"title": "前面提到的其余 ACP 客户端能力里，后面还想优先补上哪些？",
					"items": map[string]any{
						"enum": []any{"暂时够用了", "网页跳转类提问"},
					},
				},
				"Other_2": map[string]any{
					"type":        "string",
					"title":       "Other",
					"description": "Optional free-form answer to: 前面提到的其余 ACP 客户端能力里，后面还想优先补上哪些？",
				},
			},
		},
	}

	spec := buildQuestionsFromElicitationForm(form)
	require.Len(t, spec.questions, 2)
	assert.Equal(t, "Q1", spec.questions[0].Header)
	assert.Equal(t, "Q2", spec.questions[1].Header)
	assert.True(t, spec.questions[1].MultiSelect)

	// 1) Option only -> sets q1, omits Other; Free text only -> sets Other_2, omits q2
	content := buildElicitationContent(spec, map[string]string{
		spec.questions[0].Question: "实测后再提交",
		spec.questions[1].Question: "先看情况，暂时不加",
	})
	assert.Equal(t, "实测后再提交", content["q1"])
	assert.NotContains(t, content, "Other")
	assert.NotContains(t, content, "q2")
	assert.Equal(t, "先看情况，暂时不加", content["Other_2"])

	// 2) Both selected options and free text in built-in "其他回答"
	bothContent := buildElicitationContent(spec, map[string]string{
		spec.questions[1].Question: "网页跳转类提问, 顺便看下超时, 细节",
	})
	assert.Equal(t, []any{"网页跳转类提问"}, bothContent["q2"])
	assert.Equal(t, "顺便看下超时, 细节", bothContent["Other_2"])
}

func TestRunACPLoop_ElicitationFormInteractive(t *testing.T) {
	for _, tc := range []struct {
		name           string
		mode           PermissionMode
		askUserEnabled bool
	}{
		{name: "TUI", mode: PermissionModeTUI},
		{name: "Desktop", mode: PermissionModeExternal, askUserEnabled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := newMockExternalACPAgent()
			var gotElicit acp.UnstableCreateElicitationResponse
			srv.onPrompt = func(ctx context.Context, conn *acp.AgentSideConnection, req acp.PromptRequest) (acp.PromptResponse, error) {
				resp, err := conn.UnstableCreateElicitation(ctx, acp.UnstableCreateElicitationRequest{
					Form: &acp.UnstableCreateElicitationForm{
						SessionId: req.SessionId,
						Mode:      "form",
						Message:   "Choose framework",
						RequestedSchema: acp.UnstableElicitationSchema{
							Type:     "object",
							Required: []string{"framework", "retries"},
							Properties: map[string]any{
								"framework": map[string]any{
									"type":        "string",
									"title":       "Framework",
									"description": "Which framework should we use?",
									"oneOf": []map[string]any{
										{"const": "gin", "title": "Gin", "description": "Fast HTTP"},
										{"const": "chi", "title": "Chi", "description": "Stdlib router"},
									},
								},
								"retries": map[string]any{
									"type":        "integer",
									"title":       "Retries",
									"description": "Max retry attempts?",
								},
							},
						},
					},
				})
				if err != nil {
					return acp.PromptResponse{}, err
				}
				gotElicit = resp
				_ = conn.SessionUpdate(ctx, acp.SessionNotification{
					SessionId: req.SessionId,
					Update:    acp.UpdateAgentMessageText("Using selected framework."),
				})
				return acp.PromptResponse{StopReason: acp.StopReasonEndTurn}, nil
			}

			client := newPipeACPClientWithConfig(t, srv, acpclient.Config{EnableFormElicitation: true})
			store, err := session.NewFileStore(t.TempDir())
			require.NoError(t, err)
			sm := session.NewManagerWithStore(store, nil)
			_, err = sm.New("alpha", t.TempDir())
			require.NoError(t, err)

			a := newTestACPAgent(t, client, sm, tc.mode, nil)
			a.Config.AskUserEnabled = tc.askUserEnabled

			var askedQuestions []tools.Question
			var result *RunResult
			for ev := range a.RunConversationStream(t.Context(), nil, "init project", "", llm.ChatOptions{}) {
				if ev.Type == AgentEventAskUser {
					askedQuestions = ev.Questions
					assert.Equal(t, tools.ToolNameAskUser, ev.ToolName)
					a.RespondToAskUser(map[string]string{
						"Which framework should we use?": "Chi",
						"Max retry attempts?":            "3",
					}, nil)
				}
				if ev.Type == AgentEventTurnComplete {
					result = ev.Result
				}
			}

			require.Len(t, askedQuestions, 2)
			assert.Equal(t, "Which framework should we use?", askedQuestions[0].Question)
			require.NotNil(t, result)
			assert.Equal(t, ExitReasonStop, result.ExitReason)
			require.NotNil(t, gotElicit.Accept)
			assert.Equal(t, "chi", gotElicit.Accept.Content["framework"])
			assert.Equal(t, float64(3), gotElicit.Accept.Content["retries"])
		})
	}
}

func TestRunACPLoop_ElicitationCancelAndTimeout(t *testing.T) {
	t.Run("empty answer sends cancel", func(t *testing.T) {
		srv := newMockExternalACPAgent()
		var gotElicit acp.UnstableCreateElicitationResponse
		srv.onPrompt = func(ctx context.Context, conn *acp.AgentSideConnection, req acp.PromptRequest) (acp.PromptResponse, error) {
			resp, err := conn.UnstableCreateElicitation(ctx, acp.UnstableCreateElicitationRequest{
				Form: &acp.UnstableCreateElicitationForm{
					SessionId: req.SessionId,
					Mode:      "form",
					Message:   "Pick one",
					RequestedSchema: acp.UnstableElicitationSchema{
						Type:       "object",
						Properties: map[string]any{"x": map[string]any{"type": "string", "description": "Value?"}},
					},
				},
			})
			if err != nil {
				return acp.PromptResponse{}, err
			}
			gotElicit = resp
			return acp.PromptResponse{StopReason: acp.StopReasonEndTurn}, nil
		}

		client := newPipeACPClientWithConfig(t, srv, acpclient.Config{EnableFormElicitation: true})
		a := newTestACPAgent(t, client, nil, PermissionModeTUI, nil)

		for ev := range a.RunConversationStream(t.Context(), nil, "ask", "", llm.ChatOptions{}) {
			if ev.Type == AgentEventAskUser {
				a.RespondToAskUser(nil, nil)
			}
		}
		assert.NotNil(t, gotElicit.Cancel)
	})

	t.Run("ask timeout sends decline without hanging", func(t *testing.T) {
		srv := newMockExternalACPAgent()
		var gotElicit acp.UnstableCreateElicitationResponse
		srv.onPrompt = func(ctx context.Context, conn *acp.AgentSideConnection, req acp.PromptRequest) (acp.PromptResponse, error) {
			resp, err := conn.UnstableCreateElicitation(ctx, acp.UnstableCreateElicitationRequest{
				Form: &acp.UnstableCreateElicitationForm{
					SessionId: req.SessionId,
					Mode:      "form",
					Message:   "Pick one",
					RequestedSchema: acp.UnstableElicitationSchema{
						Type:       "object",
						Properties: map[string]any{"x": map[string]any{"type": "string", "description": "Value?"}},
					},
				},
			})
			if err != nil {
				return acp.PromptResponse{}, err
			}
			gotElicit = resp
			return acp.PromptResponse{StopReason: acp.StopReasonEndTurn}, nil
		}

		client := newPipeACPClientWithConfig(t, srv, acpclient.Config{EnableFormElicitation: true})
		a := newTestACPAgent(t, client, nil, PermissionModeTUI, nil)

		start := time.Now()
		ctx := WithAskTimeout(t.Context(), 50*time.Millisecond)
		for range a.RunConversationStream(ctx, nil, "ask", "", llm.ChatOptions{}) {
		}
		assert.Less(t, time.Since(start), 5*time.Second)
		assert.NotNil(t, gotElicit.Decline)
	})
}

func TestRunACPLoop_ElicitationDisabledWhenNonInteractive(t *testing.T) {
	srv := newMockExternalACPAgent()
	var gotElicit acp.UnstableCreateElicitationResponse
	srv.onPrompt = func(ctx context.Context, conn *acp.AgentSideConnection, req acp.PromptRequest) (acp.PromptResponse, error) {
		// Even if an external agent ignores capabilities on an override client,
		// non-interactive mode must not emit AgentEventAskUser or hang.
		resp, err := conn.UnstableCreateElicitation(ctx, acp.UnstableCreateElicitationRequest{
			Form: &acp.UnstableCreateElicitationForm{
				SessionId: req.SessionId,
				Mode:      "form",
				Message:   "Pick one",
				RequestedSchema: acp.UnstableElicitationSchema{
					Type:       "object",
					Properties: map[string]any{"x": map[string]any{"type": "string"}},
				},
			},
		})
		if err != nil {
			return acp.PromptResponse{}, err
		}
		gotElicit = resp
		return acp.PromptResponse{StopReason: acp.StopReasonEndTurn}, nil
	}

	client := newPipeACPClientWithConfig(t, srv, acpclient.Config{EnableFormElicitation: true})
	a := newTestACPAgent(t, client, nil, PermissionModeSkip, nil)
	assert.False(t, a.supportsAskUser())

	sawAsk := false
	for ev := range a.RunConversationStream(t.Context(), nil, "ask", "", llm.ChatOptions{}) {
		if ev.Type == AgentEventAskUser {
			sawAsk = true
		}
	}
	assert.False(t, sawAsk)
	assert.NotNil(t, gotElicit.Cancel)
}
