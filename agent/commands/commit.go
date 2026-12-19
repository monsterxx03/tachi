package commands

import (
	"fmt"
	"strings"
)

// ModelToCoAuthor converts a model name to a valid Co-authored-by name + email pair.
// The email local part is the model name lowercased with non-alphanumeric chars replaced by hyphens.
func ModelToCoAuthor(modelName string) string {
	if modelName == "" {
		return "AI <ai@tachi>"
	}
	emailLocal := SanitizeModelName(modelName)
	return modelName + " <" + emailLocal + "@tachi>"
}

// SanitizeModelName lowercases and replaces non-alphanumeric sequences with a single hyphen.
func SanitizeModelName(name string) string {
	var sb strings.Builder
	sb.Grow(len(name))
	prevDash := false
	for _, r := range strings.ToLower(name) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			sb.WriteRune(r)
			prevDash = false
		} else {
			if !prevDash {
				sb.WriteRune('-')
				prevDash = true
			}
		}
	}
	return strings.Trim(sb.String(), "-")
}

// CommitRoot is one workspace directory a /commit run covers. Dir is the
// absolute path git runs against; Label is how the prompt, the outcome and the
// note name it ("主目录", an additional root's label, ...). Label is display
// only; Dir is the identity.
type CommitRoot struct {
	Dir   string
	Label string
}

// CommitUserPrompt builds the commit prompt including co-author instructions
// for the given model name.
func CommitUserPrompt(modelName string) string {
	coAuthor := ModelToCoAuthor(modelName)
	return fmt.Sprintf(`Create a **single** git commit for the current workspace changes using the Bash tool.

## Workflow
1. Inspect the repo in one bash call: `+"`git status && git log --oneline -10`"+` and `+"`git diff HEAD`"+` (fall back to `+"`git diff`"+` if HEAD does not exist yet).
2. If there is nothing to commit, say so and stop without creating an empty commit.
3. Stage carefully: if changes are already staged, prefer committing only those unless unstaged changes clearly belong; never stage secrets (e.g. `+"`.env`"+`, keys) or unrelated temp files.
4. Commit once with `+"`git commit`"+`. If blocked by a hook or conflict, stop and report the error — never use `+"`--no-verify`"+` or edit source files.

## Commit message format
- **Conventional Commits**: `+"`<type>(<scope>): <subject>`"+` (scope optional; types: `+"`feat`"+`, `+"`fix`"+`, `+"`refactor`"+`, `+"`docs`"+`, `+"`style`"+`, `+"`test`"+`, `+"`chore`"+`, `+"`perf`"+`).
- Keep the subject concise and under 72 characters; summarize what changed and why without implementation details (function/variable names).
- Prefer a single subject line. Only add a body via a separate `+"`-m`"+` before the trailer if extra context is genuinely needed, wrapping body lines at 72 characters.
- Always append the trailer using a separate `+"`-m`"+` flag: `+"`Co-authored-by: %s`"+`

Example:
  git commit -m "feat(websearch): add exa fallback" -m "Co-authored-by: %s"
`, coAuthor, coAuthor)
}

// CommitUserPromptForRoots builds the commit prompt for an explicit set of
// workspace roots — a multi-root session where the user picked which roots to
// commit (or all of them). Every git call goes through `git -C <dir>` because
// the run's working directory is the session's primary root, which need not be
// one of the roots chosen.
func CommitUserPromptForRoots(modelName string, roots []CommitRoot) string {
	coAuthor := ModelToCoAuthor(modelName)
	var dirs strings.Builder
	for _, r := range roots {
		name := r.Label
		if name == "" {
			name = r.Dir
		}
		fmt.Fprintf(&dirs, "- %s: %s\n", name, r.Dir)
	}
	return fmt.Sprintf(`Create a git commit for the changes in each of the listed workspace directories using the Bash tool.

## Workspace directories
%s
Run git against each directory with `+"`git -C <dir> ...`"+`. Only touch these directories. A directory with nothing to commit is skipped — never create an empty commit there, and do not stop at the first empty one.

## Workflow
1. For each directory, inspect in one bash call: `+"`git -C <dir> status && git -C <dir> log --oneline -10`"+` and `+"`git -C <dir> diff HEAD`"+` (fall back to `+"`git -C <dir> diff`"+` if HEAD does not exist yet).
2. If there is nothing to commit in a directory, say so and move on to the next one.
3. Stage carefully: if changes are already staged, prefer committing only those unless unstaged changes clearly belong; never stage secrets (e.g. `+"`.env`"+`, keys) or unrelated temp files.
4. Commit once per directory with `+"`git -C <dir> commit`"+`. If blocked by a hook or conflict, stop and report the error — never use `+"`--no-verify`"+` or edit source files.

## Commit message format
- **Conventional Commits**: `+"`<type>(<scope>): <subject>`"+` (scope optional; types: `+"`feat`"+`, `+"`fix`"+`, `+"`refactor`"+`, `+"`docs`"+`, `+"`style`"+`, `+"`test`"+`, `+"`chore`"+`, `+"`perf`"+`).
- Keep the subject concise and under 72 characters; summarize what changed and why without implementation details (function/variable names).
- Prefer a single subject line. Only add a body via a separate `+"`-m`"+` before the trailer if extra context is genuinely needed, wrapping body lines at 72 characters.
- Always append the trailer using a separate `+"`-m`"+` flag: `+"`Co-authored-by: %s`"+`

Example:
  git -C "<dir>" commit -m "feat(websearch): add exa fallback" -m "Co-authored-by: %s"
`, dirs.String(), coAuthor, coAuthor)
}
