package commands

import (
	"fmt"
	"strconv"
	"strings"
)

// Shared sections for single-round and multi-round review prompts so rules and
// context gathering cannot drift between the two paths.
const (
	reviewContextSection = `## Context to gather

Run these via Bash in the session's working directory (if a ` + "`## Scope`" + ` section appears below, follow its diff command instead of diffing the whole repository):

- git diff HEAD (or "git diff --cached" for staged-only; if HEAD doesn't exist, use "git diff" + "git status")
- git status
- git branch --show-current
- git log --oneline -5`

	reviewPerspectivesSection = `Analyze each change from these perspectives:

1. **Correctness** — Logic, edge cases, race conditions, nil risks, off-by-one errors, caller/signature mismatches.
2. **Code Quality** — Readability, structure, error handling, test coverage.
3. **Efficiency** — Unnecessary allocations, N+1 queries, suboptimal algorithms, missing caching.
4. **Security** — Injection risks, hardcoded secrets, missing validation, privilege issues.
5. **Maintainability** — Tight coupling, duplicated logic, unclear boundaries.`

	reviewRulesSection = `### Rules

- Use ReadFile, Glob, and Grep to inspect surrounding code and callers before flagging a bug, so you avoid false positives. Skip trivial style nitpicks.
- Read-only review: do not modify repository files. Use WriteFile only for the final review report, and ReportFinding only to record findings.
- Do not run build or test commands unless needed to verify a concrete correctness question (e.g. compilation).
- Focus on the changes in the diff, not unrelated code. If the diff is empty, state that clearly.
- Provide specific, actionable feedback with file paths and line numbers.`
)

// ReviewUserPrompt builds the prompt for a single-round code review of
// current repo changes. outPath is the orchestrator-allocated report path
// the LLM must write to (single-round reviews used to let the LLM invent its
// own filename, which made the artifact unfollowable — the orchestrator now
// owns the path, same as multi-round). language is config.Language: the report
// and its findings are written in it (see ReviewLanguageSection).
// The forked agent has Bash, ReadFile, Glob, Grep, WriteFile, and ReportFinding.
func ReviewUserPrompt(outPath, language string) string {
	prompt := reviewContextSection + `

## Your task

Perform a thorough code review of all changes visible in the diff above. ` + reviewPerspectivesSection + `

` + reviewRulesSection + `

### Output format

Record every finding with **ReportFinding** — one call per finding (do not merge multiple issues into one call). Findings that exist only in prose are invisible to the inline review UI, so report findings first, then write the narrative report.

Write the human-readable report grouped by file, referencing the findings you recorded and ending with a brief overall assessment. Do not repeat every finding verbatim — the report is the narrative, and the findings are the index.

### Save the review report

Save the complete report with **WriteFile** to this exact path (directory already exists, no mkdir needed): {outPath}`
	prompt = strings.ReplaceAll(prompt, "{outPath}", outPath)
	// The language directive goes last: it is a constraint on the whole output, and the section
	// reads as the final word after the task and the save instructions.
	return prompt + ReviewLanguageSection(language)
}

// InitPromptTemplate is the prompt sent to LLM to generate .tachi.md.
const InitPromptTemplate = `Create or update .tachi.md at the repository root. This file is read by future coding agents — write for agents, not humans. Keep it under 200 lines, terse and high-signal.

What to include:
1. Build, lint, and test commands (including how to run a single test).
2. Language and runtime versions — extracted from project config files (go.mod, package.json, pyproject.toml, Cargo.toml, etc.).
3. High-level architecture — the big picture and non-obvious design decisions that require reading multiple files to discover. Prefer compact tables, signatures, and one-liners over prose.

Rules:
- If .tachi.md already exists, read it first and improve it in-place (use EditFile or WriteFile).
- Base everything on the current repository files, not assumptions from earlier conversation.
- Skip generic advice ("write tests", "be helpful", "don't hardcode secrets") and boilerplate sections ("Common Tasks", "Tips").
- Do not list every file or directory — focus on relationships, invariants, and gotchas.
- Extract key constraints from README.md, .cursor/rules/, .cursorrules, CLAUDE.md, or .github/copilot-instructions.md if present.

Gather context first (via Bash / Glob / ReadFile):
  git status
  git branch --show-current
  git log --oneline -5
  ls -la

Then inspect key project files, understand the architecture, and write .tachi.md.`

// ---------------------------------------------------------------------------
// Adversarial (multi-round) review — shared by TUI and ACP.
// See docs/2026-07-30-adversarial-review-design.md.
// ---------------------------------------------------------------------------

// ReviewRole is the role of one adversarial review round.
type ReviewRole int

const (
	RoleReviewer   ReviewRole = iota // 0 — full review of all changes
	RoleChallenger                   // 1 — challenge prior rounds, add findings
	RoleJudge                        // 2 — adjudicate disagreements, summarize
)

// RoundReport records the status of one prior round's report. The prompt
// builder and the orchestrators (TUI/ACP) share this type: Saved=false
// entries are flagged in the next round's prompt as "missing, skip".
type RoundReport struct {
	Round int
	Path  string // orchestrator-allocated expected path
	Saved bool   // whether the report was successfully written to disk
}

// ResolveRole returns the role for a given round; the final round is always
// the Judge.
func ResolveRole(round, totalRounds int) ReviewRole {
	if round == totalRounds {
		return RoleJudge
	}
	return ReviewRole((round - 1) % 3)
}

// RoleName returns the Chinese display name for a review role (used in the
// multi-round banner and the TUI statusbar). Switch form with an unknown
// fallback — a future ReviewRole value must not panic on a slice index.
func RoleName(r ReviewRole) string {
	switch r {
	case RoleReviewer:
		return "审查者"
	case RoleChallenger:
		return "挑战者"
	case RoleJudge:
		return "裁决者"
	default:
		return "审查者"
	}
}

// RoleEnName returns the English display name for a review role (used in the
// prompt header, e.g. "Round 1/3 — Reviewer"). Switch form with an unknown
// fallback, mirroring RoleName — a future ReviewRole value must not panic on
// a slice index.
func RoleEnName(r ReviewRole) string {
	switch r {
	case RoleReviewer:
		return "Reviewer"
	case RoleChallenger:
		return "Challenger"
	case RoleJudge:
		return "Judge"
	default:
		return "Reviewer"
	}
}

// roleFileSuffix returns the report filename role suffix.
func roleFileSuffix(r ReviewRole) string {
	switch r {
	case RoleReviewer:
		return "review"
	case RoleChallenger:
		return "challenge"
	case RoleJudge:
		return "judge"
	default:
		// Unknown role — fall back instead of panicking on slice index if a
		// future ReviewRole value is added without updating this mapping.
		return "review"
	}
}

// ReportPathFor returns the exact report path for a round:
// "<dir>/round-<N>-<role>-<model>.md". The orchestrator owns this path — it
// is allocated BEFORE the round starts, written verbatim into the prompt, and
// verified with os.Stat after the round ends. ReviewOrchestrator.Next (write
// instruction) and Complete (on-disk verification) both use this function so
// both refer to the same file.
func ReportPathFor(dir string, round int, role ReviewRole, model string) string {
	return fmt.Sprintf("%s/round-%d-%s-%s.md", dir, round, roleFileSuffix(role), sanitizeFileName(model))
}

// sanitizeFileName replaces path-illegal characters in a model ID with '-'
// (e.g. "qwen3:32b" → "qwen3-32b") so the model can appear in a filename.
func sanitizeFileName(s string) string {
	replacer := strings.NewReplacer(
		"/", "-", "\\", "-", ":", "-", " ", "-",
		"?", "-", "*", "-", `"`, "-", "<", "-", ">", "-", "|", "-",
	)
	return replacer.Replace(s)
}

// DefaultReplyLanguage is what an unset `language` in the config means for a prompt: the model
// decides from the request. Shared with the system prompt's "Reply in …" line (see agent.
// BuildSystemPrompt) so the two prompts cannot disagree about what "no language" means.
const DefaultReplyLanguage = "the user's language"

// ReviewLanguageSection is the review prompts' language directive, and the ONLY one either
// prompt carries: the templates used to spell out a `### Output language` of their own, pointing
// at the SYSTEM PROMPT ("written in the language specified by your system prompt's reply language
// instruction") while this one points at the config — two sources of truth for one choice, which
// a model may resolve either way. It is a section of its own rather than a clause in the task
// description because the review templates are mixed-language (English task lists, Chinese report
// instructions), and a model reading them answers in whichever language the surrounding text is
// in — the report and the findings are what a human then reads, so the choice belongs to the
// reader's config, the same `language` the session replies in.
//
// language comes from config.Language verbatim (see ReviewOptions.Language); an empty value falls
// back to the system prompt's sentinel, so the section is never a hollow "write in ”".
func ReviewLanguageSection(language string) string {
	if language == "" {
		language = DefaultReplyLanguage
	}
	return fmt.Sprintf(`

## Output language

Write the report AND every finding (its text and its suggestion) in %s. Do not switch languages
mid-review. Keep code, identifiers, file paths and quoted snippets exactly as they are — do not
translate them.

`, language)
}

// ReviewScope is what a scoped review looks at: the files it names, and how to read their
// changes.
type ReviewScope struct {
	// Paths are the files under review, as the prompt lists them.
	Paths []string
	// DiffCommand, when non-empty, is how the changes are READ instead of
	// `git diff HEAD -- <Scope>`: the desktop builds it from the turn's own checkpoint trees,
	// so the review sees exactly what that turn changed. That matters twice — a file a SHELL
	// command wrote is in the tree diff but in no tool call, and the frozen pair still answers
	// after the changes have been committed or edited again, which is precisely when
	// `git diff HEAD` would come back empty and the reviewer would report "nothing changed".
	DiffCommand string
	// Roots, when it holds more than one entry, groups Paths by the workspace root they live
	// in. A session can carry additional roots, and the paths inside each are RELATIVE to it:
	// two roots can hold the same relative path, so a single flat list would leave the reviewer
	// guessing which tree (and which file) an entry means.
	Roots []ScopeRoot
	// WholeTree says Paths is EVERY uncommitted change in the working tree rather than the files
	// one turn touched. The two scopes read the same way (`git diff HEAD`), so what it changes is
	// the prompt's own sentence: "what the latest turn touched" is a lie about a working tree
	// whose changes came from several turns, and a reviewer told the wrong provenance audits the
	// wrong thing — it goes looking for a turn's intent, or discounts a file it thinks is
	// unrelated. Set by the desktop's 评审所有改动 entry, which diffs against HEAD.
	WholeTree bool
}

// ScopeRoot is one root's slice of a review's scope.
type ScopeRoot struct {
	// Label names the root in the prompt ("" = the session's primary root).
	Label string
	// Root is the root's own path, so the prompt can say where these files live.
	Root  string
	Paths []string
}

// shellQuoteArg quotes a path for bash only when it contains whitespace or
// shell metacharacters, leaving ordinary paths like "src/main.go" untouched.
func shellQuoteArg(s string) string {
	if s == "" {
		return "''"
	}
	if !strings.ContainsAny(s, " \t\n\"'\\$`!*?[](){};&|<>~#") {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func joinShellPaths(paths []string) string {
	quoted := make([]string, len(paths))
	for i, p := range paths {
		quoted[i] = shellQuoteArg(p)
	}
	return strings.Join(quoted, " ")
}

// AppendReviewScope constrains an otherwise repo-wide review prompt to specific files.
//
// The desktop's turn-level entry ("评审本轮改动") knows exactly which files the turn
// touched. Without this the reviewer would run git diff HEAD across the whole tree and
// report on work that is not under discussion — and pay for the tokens.
//
// When the prompt already carries an `## Output language` section at the end, the scope
// block is inserted immediately before it so the language directive remains the final word.
//
// Returns prompt unchanged when the scope names no files (the plain /review path).
func AppendReviewScope(prompt string, scope ReviewScope) string {
	if len(scope.Paths) == 0 {
		return prompt
	}

	var scopeBlock strings.Builder
	scopeBlock.WriteString("\n\n## Scope (only these files)\n\n")
	if scope.WholeTree {
		scopeBlock.WriteString("Review ONLY the changes in these files — they are EVERY uncommitted change in " +
			"the working tree (everything `git diff HEAD` reports), and they need not come from one " +
			"turn or from one author:\n")
	} else {
		scopeBlock.WriteString("Review ONLY the changes in these files — they are what the latest turn touched:\n")
	}
	if len(scope.Roots) > 1 {
		// Several workspace roots: listing them flat would be ambiguous the moment two roots
		// hold the same relative path, so each group names its root.
		scopeBlock.WriteString("\nThey live in " + strconv.Itoa(len(scope.Roots)) + " working directories of this session, and the " +
			"paths below are relative to each one:\n")
		for _, r := range scope.Roots {
			label := r.Label
			if label == "" {
				label = "(primary)"
			}
			scopeBlock.WriteString("\n" + label + " — " + r.Root + "\n")
			for _, p := range r.Paths {
				scopeBlock.WriteString("- " + p + "\n")
			}
		}
	} else {
		scopeBlock.WriteString("\n")
		for _, p := range scope.Paths {
			scopeBlock.WriteString("- " + p + "\n")
		}
	}
	if scope.DiffCommand != "" {
		scopeBlock.WriteString("\nGet their diff with the Bash tool: `" + scope.DiffCommand + "` — it compares the two states of " +
			"this turn, so it shows what the turn changed even if those changes were committed or edited since. " +
			"The files it lists are brand new or deleted as it says; there is no need to look for untracked files.\n")
	} else {
		joined := joinShellPaths(scope.Paths)
		scopeBlock.WriteString("\nGet their diff with the Bash tool: `git diff HEAD -- " + joined + "`, " +
			"and for files that are brand new `git ls-files --others --exclude-standard -- " +
			joined + "`.\n")
	}
	if scope.WholeTree {
		// The list above is the whole answer, so the trailing caveat has to say something
		// different from the turn-scoped one: there is no "rest of the working tree" to be
		// outside of, and a file that shows up beyond this list is one git HIDES.
		scopeBlock.WriteString("`git diff HEAD` is exactly this list: a file that shows up outside it is one git ignores, " +
			"not one this review left out.\n")
	} else {
		scopeBlock.WriteString("If a command happens to show changes to other files, ignore them: they are outside this review.\n")
	}

	const langHeading = "\n\n## Output language\n"
	if idx := strings.LastIndex(prompt, langHeading); idx >= 0 {
		head := strings.TrimRight(prompt[:idx], "\n")
		tail := prompt[idx:]
		return head + scopeBlock.String() + tail
	}
	return strings.TrimRight(prompt, "\n") + scopeBlock.String()
}

// BuildReviewPrompt constructs the complete user message for one adversarial
// review round. role/round/totalRounds identify the round; outPath is the
// exact report path the orchestrator has allocated (no placeholders — the LLM
// must not invent its own filename); prev carries the status of prior rounds'
// reports (Saved=false entries are flagged as missing and skipped).
func BuildReviewPrompt(role ReviewRole, round, totalRounds int, outPath string, prev []RoundReport, language string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "You are the **%s** for Round %d/%d of an adversarial code review (%s).\n\n",
		RoleEnName(role), round, totalRounds, RoleName(role))

	// Context gathering — shared with single-round review. Every round runs in
	// an isolated fork with no shared history, so each round gathers the diff itself.
	b.WriteString(reviewContextSection)
	b.WriteString("\n\n")

	// Prior report status — real paths, truthfully reported.
	if len(prev) > 0 {
		b.WriteString("## Prior round reports\n\n")
		for _, r := range prev {
			if r.Saved {
				fmt.Fprintf(&b, "- Round %d: `%s` — read with ReadFile\n", r.Round, r.Path)
			} else {
				fmt.Fprintf(&b, "- Round %d: report was not saved, skip\n", r.Round)
			}
		}
		b.WriteString("\n")
	}

	// Role-specific task.
	switch role {
	case RoleReviewer:
		b.WriteString("## Your task\n\nPerform a thorough code review of all changes visible in the diff above. ")
		b.WriteString(reviewPerspectivesSection)
		b.WriteString("\n\nCover the full change set carefully — the next round's Challenger will scrutinize your findings.\n\n")
	case RoleChallenger:
		b.WriteString(`## Your task

Previous rounds have already reviewed these changes. Read every available prior report above with ReadFile, verify each claim directly against the source code with ReadFile/Grep before taking a position (do not rubber-stamp or invent nitpicks), and then:

1. Mark a position on each prior finding:
   - **Agree** — confirmed after checking the code, with any supporting evidence
   - **Disagree** — refute with concrete evidence from the code
   - **Addition** — genuine issues missed by prior rounds
2. Pay special attention to edge cases, security risks, concurrency bugs, and performance bottlenecks that earlier rounds missed.

`)
	case RoleJudge:
		preceding := round - 1
		if preceding <= 0 {
			b.WriteString(`## Your task

Review the current changes directly and produce a unified, severity-ordered report:

1. Give a clear verdict for each finding (**Confirmed** / **Disputed** / **Rejected**)
2. Write a unified report ordered by severity
3. Provide an overall assessment and recommendations

`)
		} else {
			fmt.Fprintf(&b, `## Your task

Prior teammates completed %d review round(s). Read every available prior report above with ReadFile, verify disputed claims directly against the source code, and then:

1. Render a verdict for each finding or disagreement (**Confirmed** / **Disputed** / **Rejected**)
2. Produce a unified final report ordered by severity
3. Provide an overall assessment and actionable recommendations

`, preceding)
		}
	default:
		b.WriteString("## Your task\n\nPerform a thorough code review of all changes visible in the diff above. ")
		b.WriteString(reviewPerspectivesSection)
		b.WriteString("\n\n")
	}

	// Shared output format — aligned with single-round ReportFinding contract.
	b.WriteString("### Output format\n\n")
	switch {
	case role == RoleJudge && round == totalRounds:
		b.WriteString("Record every **Confirmed** finding with **ReportFinding** (one call per finding, no merging). Report findings first, then write the unified narrative report.\n\n")
	case role == RoleChallenger:
		b.WriteString("Record any new **Addition** findings with **ReportFinding** (one call per finding), and cover all Agree/Disagree/Addition items in your narrative report.\n\n")
	default:
		b.WriteString("Record every finding with **ReportFinding** (one call per finding, no merging). Report findings first, then write the narrative report.\n\n")
	}

	b.WriteString(reviewRulesSection)
	b.WriteString("\n\n")

	// Round focus: tailored to actual role and position in the chain.
	switch {
	case round == totalRounds:
		b.WriteString("This is the **final round**: deliver final verdicts and a complete executive summary.\n")
	case role == RoleJudge:
		b.WriteString("This is an **intermediate adjudication**: highlight still-disputed areas for subsequent rounds to focus on.\n")
	default:
		b.WriteString("This is an **intermediate round**: note any uncertain or high-risk areas clearly so subsequent rounds can verify them.\n")
	}

	// Save instruction — orchestrator-owned path, written verbatim.
	fmt.Fprintf(&b, "\n### Save the review report\n\nSave the complete report with **WriteFile** to this exact path (directory already exists, no mkdir needed): %s\n", outPath)

	// Same language rule as the single-round prompt (see ReviewLanguageSection): last, so it
	// constrains the whole output rather than one part of it.
	b.WriteString(ReviewLanguageSection(language))

	return b.String()
}
