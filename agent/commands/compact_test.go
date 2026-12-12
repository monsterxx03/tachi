package commands

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestBuildCompactInstruction_Structure(t *testing.T) {
	instruction := BuildCompactInstruction()
	assert.Contains(t, instruction, "handoff summary")
	assert.Contains(t, instruction, "Key actions")
	assert.Contains(t, instruction, "failed approaches")
	assert.Contains(t, instruction, "Do not call any tools")
	assert.NotContains(t, instruction, "[Tool Call:")
	assert.NotContains(t, instruction, "[Tool Result:")
}

func TestIsCompactInstruction(t *testing.T) {
	assert.True(t, IsCompactInstruction(BuildCompactInstruction()))
	assert.True(t, IsCompactInstruction("Please compress the above conversation into a concise yet comprehensive summary.\n..."))
	assert.False(t, IsCompactInstruction("帮我重构用户模块"))
	assert.False(t, IsCompactInstruction(""))
}
