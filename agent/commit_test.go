package agent

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/monsterxx03/tachi/llm"
	"github.com/monsterxx03/tachi/pkg/logger"
)

type commitModelTestProvider struct {
	name     string
	model    string
	captured [][]llm.Message
}

func (p *commitModelTestProvider) Name() string         { return p.name }
func (p *commitModelTestProvider) Model() string        { return p.model }
func (p *commitModelTestProvider) ProviderName() string { return p.name }

func (p *commitModelTestProvider) CreateChat(context.Context, []llm.Message, []llm.Tool, llm.ChatOptions) (*llm.Response, error) {
	return nil, fmt.Errorf("not implemented")
}

func (p *commitModelTestProvider) CreateChatStream(_ context.Context, messages []llm.Message, _ []llm.Tool, _ llm.ChatOptions) (<-chan llm.StreamEvent, error) {
	p.captured = append(p.captured, append([]llm.Message(nil), messages...))
	ch := make(chan llm.StreamEvent, 3)
	ch <- llm.StreamEvent{Type: llm.StreamEventTextDelta, TextDelta: "done"}
	ch <- llm.StreamEvent{Type: llm.StreamEventDone, FinishReason: "stop"}
	close(ch)
	return ch, nil
}

func TestRunCommitOneOff_UsesMainModelForCoAuthor(t *testing.T) {
	mainProv := &commitModelTestProvider{name: "main", model: "Main-Session-Model"}
	commitProv := &commitModelTestProvider{name: "commit", model: "Commit-Flash-Model"}

	a, _, err := NewAIAgentWithConfig(t.Context(), AgentConfig{
		Resolved:       &llm.ResolvedProvider{Name: "main", Provider: mainProv},
		CommitProvider: commitProv,
		PermissionMode: PermissionModeSkip,
		SkipConfigure:  true,
		Logger:         logger.New("test"),
		UsageRecorder:  llm.NewUsageRecorder(t.TempDir()),
	})
	require.NoError(t, err)
	t.Cleanup(a.Close)

	for range a.RunCommitOneOff(t.Context(), "sys", "", 0, "") {
	}

	require.Len(t, commitProv.captured, 1, "dedicated commit provider must execute the commit run")
	assert.Empty(t, mainProv.captured, "main provider should not be called when commit provider is set")
	last := commitProv.captured[0][len(commitProv.captured[0])-1]
	assert.Contains(t, last.Content, "Co-authored-by: Main-Session-Model <main-session-model@tachi>")
	assert.NotContains(t, last.Content, "Commit-Flash-Model")
}

func TestRunCommitOneOffRoots_PromptNamesEveryRoot(t *testing.T) {
	prov := &commitModelTestProvider{name: "main", model: "Main-Model"}
	a, _, err := NewAIAgentWithConfig(t.Context(), AgentConfig{
		Resolved:       &llm.ResolvedProvider{Name: "main", Provider: prov},
		PermissionMode: PermissionModeSkip,
		SkipConfigure:  true,
		Logger:         logger.New("test"),
		UsageRecorder:  llm.NewUsageRecorder(t.TempDir()),
	})
	require.NoError(t, err)
	t.Cleanup(a.Close)

	for range a.RunCommitOneOffRoots(t.Context(), "sys", "", 0, "", []CommitRoot{
		{Dir: "/repos/alpha", Label: "主目录"},
		{Dir: "/repos/beta", Label: "beta"},
	}) {
	}

	require.Len(t, prov.captured, 1)
	last := prov.captured[0][len(prov.captured[0])-1]
	assert.Contains(t, last.Content, "/repos/alpha")
	assert.Contains(t, last.Content, "/repos/beta")
	assert.Contains(t, last.Content, "git -C <dir>")
}
