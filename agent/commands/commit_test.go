package commands

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestModelToCoAuthor(t *testing.T) {
	assert.Equal(t, "AI <ai@tachi>", ModelToCoAuthor(""))
	assert.Equal(t, "Claude-4-Sonnet <claude-4-sonnet@tachi>", ModelToCoAuthor("Claude-4-Sonnet"))
	assert.Equal(t, "provider/model-1.0 <provider-model-1-0@tachi>", ModelToCoAuthor("provider/model-1.0"))
	assert.Equal(t, "foo/ <foo@tachi>", ModelToCoAuthor("foo/"))
}

func TestCommitUserPrompt(t *testing.T) {
	prompt := CommitUserPrompt("Main-Model-X")
	assert.Contains(t, prompt, "Conventional Commits")
	assert.Contains(t, prompt, "Co-authored-by: Main-Model-X <main-model-x@tachi>")
	assert.Contains(t, prompt, "--no-verify")
	assert.NotContains(t, prompt, "Fix null pointer in config loader")
}

func TestCommitUserPromptForRoots(t *testing.T) {
	prompt := CommitUserPromptForRoots("Main-Model-X", []CommitRoot{
		{Dir: "/repos/alpha", Label: "主目录"},
		{Dir: "/repos/beta"},
	})
	assert.Contains(t, prompt, "- 主目录: /repos/alpha")
	assert.Contains(t, prompt, "- /repos/beta: /repos/beta")
	assert.Contains(t, prompt, "git -C <dir>")
	assert.Contains(t, prompt, "Co-authored-by: Main-Model-X <main-model-x@tachi>")
	assert.Contains(t, prompt, "--no-verify")
}
