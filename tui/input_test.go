package tui

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestInputThinkingCompletions verifies the /thinking option completion: when
// the input is the /thinking command (with an optional partial level), the
// completion list includes the valid level values.
func TestInputThinkingCompletions(t *testing.T) {
	cases := []struct {
		input    string
		wantCmds []string
	}{
		{
			input:    "/thinking",
			wantCmds: []string{"/thinking", "/thinking default", "/thinking high", "/thinking low", "/thinking max", "/thinking medium", "/thinking none", "/thinking xhigh"},
		},
		{input: "/thinking h", wantCmds: []string{"/thinking high"}},
		{input: "/thinking m", wantCmds: []string{"/thinking max", "/thinking medium"}},
		{input: "/thinking n", wantCmds: []string{"/thinking none"}},
		{input: "/thinking x", wantCmds: []string{"/thinking xhigh"}},
		{input: "/thinking bogus", wantCmds: nil},
		// Partial command name: only command-name completion, no levels yet.
		{input: "/think", wantCmds: []string{"/thinking"}},
	}

	for _, tc := range cases {
		t.Run(tc.input, func(t *testing.T) {
			i := NewInputArea(10, "", nil)
			i.textarea.SetValue(tc.input)
			i.updateCompletions()

			var got []string
			for _, c := range i.completions {
				got = append(got, c.Name)
			}
			assert.ElementsMatch(t, tc.wantCmds, got)
		})
	}
}

func TestInputSkillCompletions(t *testing.T) {
	i := NewInputArea(10, "", nil)
	i.SetSkills(
		[]string{"code-review", "deploy-app", "commit"},
		map[string]string{
			"code-review": "Review code changes carefully",
			"deploy-app":  "",
			"commit":      "Should be skipped on top-level collision with /commit",
		},
	)

	// Top-level "/" includes non-colliding skills and skips built-in collision ("commit").
	i.textarea.SetValue("/c")
	i.updateCompletions()
	var topNames []string
	var codeReviewDesc string
	for _, c := range i.completions {
		topNames = append(topNames, c.Name)
		if c.Name == "/code-review" {
			codeReviewDesc = c.Description
		}
	}
	assert.Contains(t, topNames, "/code-review")
	assert.Contains(t, topNames, "/commit")
	// "/commit" should appear only once (built-in wins).
	commitCount := 0
	for _, n := range topNames {
		if n == "/commit" {
			commitCount++
		}
	}
	assert.Equal(t, 1, commitCount)
	assert.Contains(t, codeReviewDesc, "[skill]")

	// Case-insensitive substring matching: "/REVIEW" finds "/review" (built-in) and "/code-review" (skill).
	i.textarea.SetValue("/REVIEW")
	i.updateCompletions()
	var subNames []string
	for _, c := range i.completions {
		subNames = append(subNames, c.Name)
	}
	assert.Contains(t, subNames, "/code-review")

	// "/skill " suggests list, reload, and all skills (including ones colliding with built-in names).
	i.textarea.SetValue("/skill ")
	i.updateCompletions()
	var skillSubNames []string
	for _, c := range i.completions {
		skillSubNames = append(skillSubNames, c.Name)
	}
	assert.Equal(t, []string{
		"/skill list",
		"/skill reload",
		"/skill code-review",
		"/skill deploy-app",
		"/skill commit",
	}, skillSubNames)

	// "/skill dep" filters down to "/skill deploy-app".
	i.textarea.SetValue("/skill dep")
	i.updateCompletions()
	var filtered []string
	for _, c := range i.completions {
		filtered = append(filtered, c.Name)
	}
	assert.Equal(t, []string{"/skill deploy-app"}, filtered)
}
