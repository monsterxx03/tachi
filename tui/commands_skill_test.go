package tui

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/monsterxx03/tachi/agent/skill"
	"github.com/monsterxx03/tachi/llm"
	"github.com/monsterxx03/tachi/pkg/logger"
	"github.com/monsterxx03/tachi/session"
)

type skillCaptureProvider struct {
	lastMessages []llm.Message
}

func (p *skillCaptureProvider) Name() string         { return "capture" }
func (p *skillCaptureProvider) ProviderName() string { return "" }
func (p *skillCaptureProvider) Model() string        { return "capture-model" }

func (p *skillCaptureProvider) CreateChat(context.Context, []llm.Message, []llm.Tool, llm.ChatOptions) (*llm.Response, error) {
	return nil, errors.New("not implemented")
}

func (p *skillCaptureProvider) CreateChatStream(_ context.Context, messages []llm.Message, _ []llm.Tool, _ llm.ChatOptions) (<-chan llm.StreamEvent, error) {
	p.lastMessages = append([]llm.Message(nil), messages...)
	ch := make(chan llm.StreamEvent, 2)
	ch <- llm.StreamEvent{Type: llm.StreamEventTextDelta, TextDelta: "done"}
	ch <- llm.StreamEvent{Type: llm.StreamEventDone, FinishReason: "stop"}
	close(ch)
	return ch, nil
}

func TestSendSkillMessageSetsDisplayAndSteer(t *testing.T) {
	skillsDir := t.TempDir()
	skillDir := filepath.Join(skillsDir, "my-skill")
	require.NoError(t, os.MkdirAll(skillDir, 0o755))
	require.NoError(t, os.WriteFile(
		filepath.Join(skillDir, "SKILL.md"),
		[]byte("---\nname: my-skill\ndescription: Custom skill\n---\nSKILL-BODY-SENTINEL\n"),
		0o644,
	))

	prov := &skillCaptureProvider{}
	ag := newTestAIAgent(t, prov, 2)
	ag.Config.Logger = logger.Default()
	t.Cleanup(ag.Close)
	ag.Config.SkillStore = skill.NewStoreWithDirs([]string{skillsDir}, []string{skill.SourceProject})

	store, err := session.NewFileStore(t.TempDir())
	require.NoError(t, err)
	sm := session.NewManagerWithStore(store, logger.New("tui-test"))
	sess, err := sm.New("capture", t.TempDir())
	require.NoError(t, err)
	ag.SetSessionManager(sm)

	m := testModel()
	m.agent = ag
	m.refreshSkillCompletions()

	// Bare /my-skill should not have a trailing space in user display and should persist DisplayContent.
	cmd := m.sendSkillMessage("my-skill", "")
	require.NotNil(t, cmd)
	require.NotNil(t, m.steerCh)
	require.NotEmpty(t, m.chatview.items)
	assert.Equal(t, "/my-skill", m.chatview.items[len(m.chatview.items)-1].msg.Content)

	// Drain eventCh so the turn completes and writes to the session file.
	for range m.eventCh {
	}

	// Verify the model received the full skill body while the persisted display kept "/my-skill".
	require.NotEmpty(t, prov.lastMessages)
	lastUser := prov.lastMessages[len(prov.lastMessages)-1]
	assert.Contains(t, lastUser.Content, "SKILL-BODY-SENTINEL")

	msgs, err := store.LoadMessages(sess.ID)
	require.NoError(t, err)
	var userDisplay string
	for _, smsg := range msgs {
		if smsg.Type == session.MessageTypeUser {
			userDisplay = smsg.DisplayContent
		}
	}
	assert.Equal(t, "/my-skill", userDisplay)

	// Second invocation on the already-active skill should send directive only (no body repeat).
	cmd2 := m.sendSkillMessage("my-skill", "focus tests")
	require.NotNil(t, cmd2)
	assert.Equal(t, "/my-skill focus tests", m.chatview.items[len(m.chatview.items)-1].msg.Content)
	for range m.eventCh {
	}
	require.NotEmpty(t, prov.lastMessages)
	lastUser = prov.lastMessages[len(prov.lastMessages)-1]
	assert.Contains(t, lastUser.Content, "focus tests")
	assert.NotContains(t, lastUser.Content, "SKILL-BODY-SENTINEL")
}
