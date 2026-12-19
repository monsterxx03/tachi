package agent

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/monsterxx03/tachi/agent/wdctx"
	"github.com/monsterxx03/tachi/llm"
	"github.com/monsterxx03/tachi/pkg/logger"
	"github.com/monsterxx03/tachi/pkg/shutil"
)

// commitRunProvider plays the model's part in a /commit run. It can make the commit itself,
// which is what the note is supposed to notice — the run's events say only that it ended.
type commitRunProvider struct {
	dir       string
	committed bool
	subject   string
}

func (p *commitRunProvider) Name() string         { return "test" }
func (p *commitRunProvider) Model() string        { return "test-model" }
func (p *commitRunProvider) ProviderName() string { return "test" }

func (p *commitRunProvider) CreateChat(context.Context, []llm.Message, []llm.Tool, llm.ChatOptions) (*llm.Response, error) {
	return nil, fmt.Errorf("not implemented")
}

func (p *commitRunProvider) CreateChatStream(_ context.Context, _ []llm.Message, _ []llm.Tool, _ llm.ChatOptions) (<-chan llm.StreamEvent, error) {
	if p.committed {
		// The commit git makes for the fake model's Bash call.
		args := []string{"-C", p.dir, "-c", "user.email=test@example.invalid", "-c", "user.name=test",
			"commit", "--allow-empty", "-m", p.subject}
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			panic(fmt.Sprintf("fake commit: %v (%s)", err, out))
		}
	}
	ch := make(chan llm.StreamEvent, 2)
	ch <- llm.StreamEvent{Type: llm.StreamEventTextDelta, TextDelta: "done"}
	ch <- llm.StreamEvent{Type: llm.StreamEventDone, FinishReason: "stop"}
	close(ch)
	return ch, nil
}

func commitTestAgent(t *testing.T, provider llm.Provider) *AIAgent {
	t.Helper()
	a, _, err := NewAIAgentWithConfig(t.Context(), AgentConfig{
		Resolved:       &llm.ResolvedProvider{Name: "test", Provider: provider},
		CommitProvider: provider,
		PermissionMode: PermissionModeSkip,
		SkipConfigure:  true,
		Logger:         logger.New("test"),
		UsageRecorder:  llm.NewUsageRecorder(t.TempDir()),
	})
	require.NoError(t, err)
	t.Cleanup(a.Close)
	return a
}

// newCommitRepo makes dir a repository with one commit, or skips when git is unavailable.
func newCommitRepo(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	dir := filepath.Join(t.TempDir(), "repo")
	require.NoError(t, exec.Command("git", "init", "-q", dir).Run())
	args := []string{"-C", dir, "-c", "user.email=test@example.invalid", "-c", "user.name=test",
		"commit", "--quiet", "--allow-empty", "-m", "initial"}
	if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
		t.Skipf("git commit: %v (%s)", err, out)
	}
	return dir
}

// A /commit run is outside the conversation, so the conversation's only way to learn about it is
// the note the run leaves for the next turn — and the proof a commit happened is git, not the
// run's exit status.
func TestRunCommitOneOff_LeavesTheConversationANote(t *testing.T) {
	dir := newCommitRepo(t)
	provider := &commitRunProvider{dir: dir, committed: true, subject: "feat(fake): made a commit"}
	a := commitTestAgent(t, provider)

	for range a.RunCommitOneOff(wdctx.WithDir(t.Context(), dir), "sys", "", 0, "") {
	}

	notes := a.notices.Take("")
	require.Len(t, notes, 1, "a finished commit run must leave exactly one note")
	assert.Contains(t, notes[0], "committed the working tree as")
	assert.Contains(t, notes[0], "feat(fake): made a commit")
}

func TestRunCommitOneOff_ReportsARunThatCommittedNothing(t *testing.T) {
	dir := newCommitRepo(t)
	a := commitTestAgent(t, &commitRunProvider{dir: dir})

	for range a.RunCommitOneOff(wdctx.WithDir(t.Context(), dir), "sys", "", 0, "") {
	}

	notes := a.notices.Take("")
	require.Len(t, notes, 1)
	assert.Contains(t, notes[0], "ended without a new commit")
}

// Not a repository: there is no commit story to tell, so the run adds nothing to the box.
func TestRunCommitOneOff_OutsideARepoLeavesNoNote(t *testing.T) {
	dir := t.TempDir()
	a := commitTestAgent(t, &commitRunProvider{dir: dir})
	a.notices.Add("", "news from before the run")

	for range a.RunCommitOneOff(wdctx.WithDir(t.Context(), dir), "sys", "", 0, "") {
	}

	require.Equal(t, []string{"news from before the run"}, a.notices.Take(""))
}

// ReadCommitOutcome is the ONE place that says what a /commit run left in git: the note the next
// turn reads and the desktop's transcript line are the same fact, so the three states — a new
// commit, no new commit, not a repository — are pinned here rather than at either reader.
func TestReadCommitOutcome(t *testing.T) {
	dir := newCommitRepo(t)
	ctx := t.Context()
	before, _, ok := shutil.GitHead(ctx, dir)
	require.True(t, ok, "the fixture is a repository")

	out, ok := ReadCommitOutcome(ctx, dir, before)
	require.True(t, ok)
	assert.False(t, out.Committed, "nothing happened between the two reads")
	assert.Equal(t, before, out.Hash, "HEAD is still the fixture's commit")

	args := []string{"-C", dir, "-c", "user.email=test@example.invalid", "-c", "user.name=test",
		"commit", "--quiet", "--allow-empty", "-m", "feat(fake): made a commit"}
	require.NoError(t, exec.Command("git", args...).Run())

	out, ok = ReadCommitOutcome(ctx, dir, before)
	require.True(t, ok)
	assert.True(t, out.Committed)
	assert.NotEqual(t, before, out.Hash)
	assert.Equal(t, "feat(fake): made a commit", out.Subject)

	_, ok = ReadCommitOutcome(ctx, t.TempDir(), before)
	assert.False(t, ok, "outside a repository there is no commit story to tell")
}

// A multi-root /commit run reports each workspace by name, and a root that got
// no commit is named as such rather than hidden.
func TestRunCommitOneOffRoots_ReportsEveryRoot(t *testing.T) {
	primary := newCommitRepo(t)
	second := newCommitRepo(t)
	provider := &commitRunProvider{dir: second, committed: true, subject: "feat(fake): second repo commit"}
	a := commitTestAgent(t, provider)

	roots := []CommitRoot{{Dir: primary, Label: "主目录"}, {Dir: second, Label: "beta"}}
	baseline := ReadCommitBaseline(t.Context(), roots)
	for range a.RunCommitOneOffRoots(wdctx.WithDir(t.Context(), primary), "sys", "", 0, "", roots) {
	}

	notes := a.notices.Take("")
	require.Len(t, notes, 1)
	assert.Contains(t, notes[0], "committed 1 workspaces")
	assert.Contains(t, notes[0], "beta as ")
	assert.Contains(t, notes[0], "feat(fake): second repo commit")
	assert.Contains(t, notes[0], "No new commit in: 主目录")

	out, ok := baseline.Outcome(t.Context())
	require.True(t, ok)
	assert.True(t, out.Committed)
	require.Len(t, out.Roots, 2)
	assert.False(t, out.Roots[0].Committed, "primary root had no commit")
	assert.Equal(t, "主目录", out.Roots[0].Label)
	assert.True(t, out.Roots[1].Committed, "second root got the commit")
	assert.Equal(t, "beta", out.Roots[1].Label)
}
