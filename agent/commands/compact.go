package commands

import "strings"

const (
	compactInstructionHeader       = "Compress the conversation above into a concise handoff summary so work can resume seamlessly in a new context window."
	legacyCompactInstructionPrefix = "Please compress the above conversation into a concise yet comprehensive summary."
)

// BuildCompactInstruction builds the instruction appended to structured
// conversation history for manual (/compact) and automatic compaction.
func BuildCompactInstruction() string {
	return compactInstructionHeader + "\n\n" +
		"Include:\n" +
		"1. User goals, explicit preferences, constraints, and corrections\n" +
		"2. Key actions completed (exact file paths, symbols, commands, config changes)\n" +
		"3. Important findings, design decisions, and failed approaches / dead ends (so they are not retried)\n" +
		"4. Current state: uncommitted changes, test/build status, active plan or pending async/remote tasks, and the exact next step\n" +
		"5. Working environment (working directory, git branch, relevant tool/service state)\n\n" +
		"Rules:\n" +
		"- Keep it compact and high-density; drop repetition and superseded details\n" +
		"- Preserve exact paths, error messages, command flags, and numbers verbatim\n" +
		"- Write in the same language as the conversation\n" +
		"- Summarize only what happened — do not add new analysis or suggestions\n" +
		"- Do not call any tools; output the summary text directly"
}

// IsCompactInstruction reports whether a stored user message is a synthetic
// /compact instruction (current or legacy format), so history extraction skips
// it when preserving the last real user turn.
func IsCompactInstruction(text string) bool {
	trimmed := strings.TrimSpace(text)
	return trimmed == strings.TrimSpace(BuildCompactInstruction()) ||
		strings.HasPrefix(trimmed, compactInstructionHeader) ||
		strings.HasPrefix(trimmed, legacyCompactInstructionPrefix)
}
