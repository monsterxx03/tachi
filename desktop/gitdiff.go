package main

// Working-tree diff for the changes panel (P2): what the files a turn touched look
// like NOW, against HEAD, with REAL line numbers.
//
// This is the FALLBACK half of that panel, not the whole story: `turnchanges.go`'s GetTurnChanges
// answers a turn's 「完整 diff」 from the turn's own two checkpoint trees whenever it has a pair
// (exact — a shell command's writes are in it — and frozen, so a commit since does not empty it),
// and `GetWorkingTreeChanges` answers the 评审所有改动 entry by diffing the whole tree here with an
// empty path list. So "the changes panel shows the working tree" is true only when neither of those
// applies; every diff that comes out of this file says so in its own Source.
//
// P1 answers "what did this call set out to change" from the call's own arguments.
// That is enough for a card but carries no file coordinates. This is the other half —
// the authoritative view of the working tree — and it is also the only place review
// findings can be attached, because findings name real lines.
//
// Boundaries are stated rather than papered over: a session outside a git repository
// gets a sentence instead of a diagram, and paths that do not belong to the
// repository are left out with a note (they can only have fragment diffs).
//
// Design: docs/2026-09-11-desktop-diff-review-design.md §12.2

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/monsterxx03/tachi/pkg/fileutil"
	"github.com/monsterxx03/tachi/pkg/linediff"
)

const (
	// gitTimeout bounds one git invocation. A diff on a cold repository is slow; the
	// UI must not hang on it.
	gitTimeout = 10 * time.Second
	// maxDiffHunks caps what travels to the webview for one panel open.
	maxDiffHunks = 2000
)

// TurnDiffVO is the changes panel's payload.
type TurnDiffVO struct {
	// Files are the requested paths that differ from HEAD, tracked ones in git's
	// order, then untracked ones — stable between opens.
	Files []FileDiffVO `json:"files"`
	// Root is the workspace the diff was taken in ("" when the session has none).
	Root string `json:"root,omitempty"`
	// Note says in the user's words why the list is empty or incomplete: no
	// workspace, not a git repository, paths outside it, output truncated.
	Note string `json:"note,omitempty"`
	// Ignored counts the requested paths git ignores (and therefore never diffs). It is a
	// typed half of Note for callers that have to act on it — 「评审本轮改动」 refuses on an
	// empty diff, and its refusal has to say "the reviewer cannot see this file" rather than
	// "there is nothing to review".
	Ignored int `json:"ignored,omitempty"`
	// Source says where this diff came from: "checkpoint" (a turn's own two trees — exact,
	// frozen, shell commands included), "tools" (this working-tree comparison of the paths a
	// turn's tool calls declared) or "head" (the WHOLE working tree against HEAD, which is the
	// 评审所有改动 entry's subject and has no turn behind it). See turnchanges.go and
	// GetWorkingTreeChanges — a surface that presents one of them as another is the failure this
	// field exists to prevent.
	Source string `json:"source,omitempty"`
}

// FileDiffVO is one file's working-tree change.
type FileDiffVO struct {
	Path    string          `json:"path"`
	OldPath string          `json:"oldPath,omitempty"`
	Created bool            `json:"created,omitempty"`
	Deleted bool            `json:"deleted,omitempty"`
	Binary  bool            `json:"binary,omitempty"`
	Hunks   []linediff.Hunk `json:"hunks"`
	Added   int             `json:"added"`
	Removed int             `json:"removed"`
	// ChangedSince marks a file whose working-tree content is no longer what this turn left
	// (another turn, the user, or a commit moved it). Only a checkpoint-sourced diff can know
	// this, and only the panel needs it: without the flag the frozen diff would look like the
	// disk, and 「打开文件」 would show text that does not match the hunks.
	ChangedSince bool `json:"changedSince,omitempty"`
	// Root is the workspace root this file came from (absolute), and RootLabel is how the UI
	// names it: "" for the session's primary root, else the root's base name — the same rule
	// and the same strings as AtMatch.root, so two roots holding the same relative path are
	// tellable apart everywhere in the app, and not in two different ways.
	//
	// Both may be empty (a diff built without a session root), which reads as the panel's own
	// Root — what every file used to be assumed to be, and still is for a single-root session.
	Root      string `json:"root,omitempty"`
	RootLabel string `json:"rootLabel,omitempty"`
}

// GetTurnDiff returns the working-tree diff of paths (the files a turn touched) under the
// session's workspace. An empty paths list means the whole tree.
//
// EVERY root is diffed, not just the primary one: a session can carry additional roots, and a
// path under one of them is not "outside the repository" — it is in a DIFFERENT repository,
// with its own git. Each file carries the root it came from (FileDiffVO.Root/RootLabel), which
// is what lets the panel resolve it to the right absolute path instead of assuming the primary
// root and silently opening a same-named file there.
func assignPathsToRoots(primary string, additional, paths []string) (roots []string, owned [][]string, unclaimed int) {
	roots = append([]string{primary}, additional...)
	owned = make([][]string, len(roots))
	for _, p := range paths {
		abs := resolveUnder(primary, p)
		if abs == "" {
			continue
		}
		owner := -1
		for i, root := range roots {
			if underRoot(root, abs) {
				owner = i
				break
			}
		}
		if owner < 0 {
			unclaimed++
			continue
		}
		owned[owner] = append(owned[owner], abs)
	}
	return roots, owned, unclaimed
}

func (s *AgentService) GetTurnDiff(sessionID string, paths []string) TurnDiffVO {
	primary, additional := s.desk.sessionRoots(sessionID)
	if primary == "" {
		return TurnDiffVO{Note: "尚未选择工作目录，只能看到片段 diff"}
	}
	vo := TurnDiffVO{Root: primary}
	labels := rootLabels(primary, additional)

	// WHICH root a requested path belongs to is decided ONCE, for all of them.
	roots, owned, unclaimed := assignPathsToRoots(primary, additional, paths)

	repos := 0
	var ignored []string
	for i, root := range roots {
		if !fileutil.IsDir(root) {
			continue // a root whose directory is gone has nothing to diff
		}
		rc := rootWorkingTreeChanges(root, rootLabelFor(labels, root), owned[i])
		if !rc.isRepo {
			continue
		}
		repos++
		vo.Files = append(vo.Files, rc.files...)
		ignored = append(ignored, rc.ignored...)
	}

	switch {
	case repos == 0:
		vo.Note = "工作目录不在 git 仓库内，只能看到片段 diff"
		return vo
	case len(roots) > repos:
		vo.Note = fmt.Sprintf("%d 个工作目录不在 git 仓库内，只能看到片段 diff", len(roots)-repos)
	}
	if unclaimed > 0 {
		// A path that is in NO declared root: git cannot be asked about it at all (the tool
		// wrote somewhere else), so only its fragment diff exists.
		vo.Note = joinNotes(vo.Note, fmt.Sprintf("%d 个文件不在任何工作目录内，只能看到片段 diff", unclaimed))
	}

	// Truncate rather than stall: the panel says so and the file itself is one click away.
	truncateDiff(&vo)

	// A requested path git IGNORES shows up in neither list — `git diff HEAD` does not track
	// it, and `ls-files --others --exclude-standard` excludes it by definition — so the panel
	// was left with an empty diff and nothing to say, and filled the silence with
	// 「没有未提交的改动（可能已经提交）」. That is the wrong explanation: the file is right
	// there, brand new. Saying WHICH rule hides it turns a puzzle into a fact.
	if len(vo.Files) == 0 && len(ignored) > 0 {
		vo.Ignored = len(ignored)
		vo.Note = joinNotes(vo.Note, ignoredNote(ignored))
	}
	return vo
}

// changeSourceHead is the third source a TurnDiffVO can come back as: the WORKING TREE against
// HEAD, with no turn and no checkpoint pair behind it (see GetWorkingTreeChanges).
//
// The three are not interchangeable claims. changeSourceCheckpoint says "this is what that turn
// changed" — frozen, so it survives a commit. changeSourceTools says "these are the files a turn's
// tool calls declared, read as they are now". This one says "these are ALL the uncommitted changes,
// wherever they came from" — and it stops being true the moment they are committed.
const changeSourceHead = "head"

// GetWorkingTreeChanges is the whole working tree against HEAD: every uncommitted file under the
// session's roots, no path filter, no turn. It is what the 评审所有改动 entry reviews and what its
// findings pane renders, and the two reading the SAME thing is the point — a pane showing a
// different diff than the reviewer saw would explain findings against coordinates nobody read.
//
// This is deliberately NOT reachable through GetTurnChanges(turn, paths): that entry answers about
// a TURN, and it refuses to widen its answer to the whole tree (see its comment — the whole tree
// under a turn's heading is a different claim, and a wrong one). The empty path list here is not a
// fallback; it is the subject.
//
// It costs a git walk per root, so the FOOTER does not call it to decide whether to offer the
// entry: CountWorkingTreeChanges answers that cheaper question, and this runs when a pane or a
// review actually wants the text.
func (s *AgentService) GetWorkingTreeChanges(sessionID string) TurnDiffVO {
	vo := s.GetTurnDiff(sessionID, nil)
	vo.Source = changeSourceHead
	if len(vo.Files) == 0 && vo.Note == "" {
		// The pane's generic empty-state sentence names a different surface (「完整 diff」), so
		// the answer carries its own. The GetTurnDiff cases that DO have something to explain —
		// no workspace, not a repository, an ignored file — already said it.
		vo.Note = "工作树里没有未提交的改动（可能已经提交）"
	}
	return vo
}

// CountWorkingTreeChanges is how many files the session's roots hold uncommitted against HEAD —
// what decides whether the latest turn's footer offers 「评审所有改动」 at all. 0 when there is
// nothing to review (a clean tree, no workspace, or no repository).
//
// It exists beside GetWorkingTreeChanges because the two run at different rhythms. This one is
// asked at every idle moment, so it stays on the cheap side of the same question: `git status
// --porcelain` per root, without a hunk being parsed or a file read. Handing the footer a number
// rather than a boolean is what lets it say how much there is to review — the only thing that
// tells a reader that a turn with no changes of its own still has something behind the entry.
func (s *AgentService) CountWorkingTreeChanges(sessionID string) int {
	primary, additional := s.desk.sessionRoots(sessionID)
	if primary == "" {
		return 0
	}
	count := 0
	for _, root := range append([]string{primary}, additional...) {
		if !fileutil.IsDir(root) {
			continue // a root whose directory is gone has nothing to report
		}
		if out, err := gitOutput(root, "rev-parse", "--is-inside-work-tree"); err != nil || strings.TrimSpace(out) != "true" {
			continue
		}
		out, err := gitOutput(root, "status", "--porcelain")
		if err != nil {
			continue
		}
		// One line per changed entry (a rename stays one line without `-z`, and a path with a
		// newline in it is C-quoted by git), so lines are the count. Untracked files are entries
		// here, which is what this entry reviews: `git diff HEAD` alone would miss them.
		for _, line := range strings.Split(out, "\n") {
			if strings.TrimSpace(line) != "" {
				count++
			}
		}
	}
	return count
}

// GetTurnGitStat computes real git diff line counts (`git diff --numstat` plus untracked text
// line counts) for the paths a turn declared. Returns nil when paths is empty, no root is a git
// repository, or git reports zero changes for those paths — so callers never fall back to
// misleading fragment counts.
func (s *AgentService) GetTurnGitStat(sessionID string, paths []string) *TurnChangesVO {
	if len(paths) == 0 {
		return nil
	}
	primary, additional := s.desk.sessionRoots(sessionID)
	if primary == "" {
		return nil
	}
	roots, owned, _ := assignPathsToRoots(primary, additional, paths)

	totalFiles := 0
	totalAdded := 0
	totalRemoved := 0
	for i, root := range roots {
		if len(owned[i]) == 0 || !fileutil.IsDir(root) {
			continue
		}
		if out, err := gitOutput(root, "rev-parse", "--is-inside-work-tree"); err != nil || strings.TrimSpace(out) != "true" {
			continue
		}
		seen := make(map[string]struct{})
		addNumstat := func(out string) {
			for _, e := range parseNumstatZ(out) {
				seen[e.path] = struct{}{}
				totalAdded += e.added
				totalRemoved += e.removed
			}
		}
		if _, err := gitOutput(root, "rev-parse", "--verify", "HEAD"); err == nil {
			if out, err := gitOutput(root, gitArgs([]string{"diff", "--numstat", "-z", "--no-renames", "HEAD", "--"}, owned[i])...); err == nil {
				addNumstat(out)
			}
		} else {
			if out, err := gitOutput(root, gitArgs([]string{"diff", "--numstat", "-z", "--no-renames", "--cached", "--"}, owned[i])...); err == nil {
				addNumstat(out)
			}
			if out, err := gitOutput(root, gitArgs([]string{"diff", "--numstat", "-z", "--no-renames", "--"}, owned[i])...); err == nil {
				addNumstat(out)
			}
		}
		if listing, err := gitOutput(root, gitArgs([]string{"ls-files", "-z", "--others", "--exclude-standard", "--"}, owned[i])...); err == nil {
			for _, rel := range strings.Split(listing, "\x00") {
				if rel == "" {
					continue
				}
				if _, ok := seen[rel]; ok {
					continue
				}
				seen[rel] = struct{}{}
				totalAdded += countTextFileLines(filepath.Join(root, filepath.FromSlash(rel)))
			}
		}
		totalFiles += len(seen)
	}
	if totalFiles == 0 {
		return nil
	}
	return &TurnChangesVO{
		Files:   totalFiles,
		Added:   totalAdded,
		Removed: totalRemoved,
		Source:  changeSourceGit,
	}
}

type numstatEntry struct {
	path    string
	added   int
	removed int
}

// parseNumstatZ parses `git diff --numstat -z --no-renames` output (`added\tremoved\tpath\0`).
func parseNumstatZ(out string) []numstatEntry {
	if out == "" {
		return nil
	}
	var entries []numstatEntry
	for _, rec := range strings.Split(out, "\x00") {
		if rec == "" {
			continue
		}
		parts := strings.SplitN(rec, "\t", 3)
		if len(parts) != 3 || parts[2] == "" {
			continue
		}
		added, _ := strconv.Atoi(parts[0])
		removed, _ := strconv.Atoi(parts[1])
		entries = append(entries, numstatEntry{path: parts[2], added: added, removed: removed})
	}
	return entries
}

func countTextFileLines(abs string) int {
	looksText, err := fileutil.LooksLikeText(abs)
	if err != nil || !looksText {
		return 0
	}
	data, err := os.ReadFile(abs)
	if err != nil || len(data) == 0 {
		return 0
	}
	n := bytes.Count(data, []byte{'\n'})
	if data[len(data)-1] != '\n' {
		n++
	}
	return n
}

// rootChanges is one root's share of a working-tree diff.
type rootChanges struct {
	// files are the changes of the paths this root owns, each labelled with the root.
	files []FileDiffVO
	// ignored are those paths that git refuses to show (with the rule, for the note).
	ignored []string
	// isRepo is false when the root is not inside a git work tree: git can answer nothing for
	// it, so the caller counts it and says so instead of reporting "no changes".
	isRepo bool
}

// rootWorkingTreeChanges diffs ONE root against its own HEAD, for the paths that belong to it
// (the caller has already decided which those are — see GetTurnDiff).
func rootWorkingTreeChanges(root, label string, paths []string) rootChanges {
	var rc rootChanges
	if out, err := gitOutput(root, "rev-parse", "--is-inside-work-tree"); err != nil || strings.TrimSpace(out) != "true" {
		return rc
	}
	rc.isRepo = true
	inside := paths

	// Tracked changes. A repository without commits has no HEAD to compare against; everything
	// in it is then "new" from the panel's point of view, which the untracked branch below
	// covers — so the failure is not an error here.
	var tracked string
	if _, err := gitOutput(root, "rev-parse", "--verify", "HEAD"); err == nil {
		tracked, _ = gitOutput(root, diffArgs([]string{"HEAD"}, inside)...)
	} else {
		staged, _ := gitOutput(root, diffArgs([]string{"--cached"}, inside)...)
		unstaged, _ := gitOutput(root, diffArgs(nil, inside)...)
		tracked = staged + unstaged
	}
	// The same converter the checkpoint-sourced diff uses (turnchanges.go): both sides are
	// unified diffs, and one parser is what keeps the two panels from drifting apart.
	rc.files = append(rc.files, filesFromUnified(tracked, root, label)...)

	// Untracked files never appear in git diff: they are new content from end to end. The hunks
	// are synthesized here (git would only say "untracked"), so the panel can show them without
	// a second round trip.
	if listing, err := gitOutput(root, gitArgs([]string{"ls-files", "--others", "--exclude-standard", "--"}, inside)...); err == nil {
		for _, rel := range strings.Split(strings.TrimSpace(listing), "\n") {
			if rel = strings.TrimSpace(rel); rel == "" {
				continue
			}
			rc.files = append(rc.files, untrackedFileDiff(root, rel, label))
		}
	}
	rc.ignored = ignoredPaths(root, inside)
	return rc
}

// checkIgnoreLines runs `git check-ignore -v` for a set of paths and returns its output lines
// ("<source>:<line>:<pattern>\t<path>"). It is the ONE reader of that command: the diff panel wants
// the lines (its note names the first rule), the file tree wants a path → rule map
// (ignoredRuleMap), and both must read the same invocation the same way. Not being in a repository
// (or having no git at all) is not an error — it is simply nothing to report.
func checkIgnoreLines(root string, paths []string) []string {
	if len(paths) == 0 {
		return nil
	}
	out, err := gitOutput(root, gitArgs([]string{"check-ignore", "-v", "--"}, paths)...)
	if err != nil {
		// check-ignore exits 1 when nothing matches, and that is the common case.
		return nil
	}
	var lines []string
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

// ignoredRuleMap turns those lines into path → "<source>:<line>:<pattern>": the rule that hides a
// path, which is what a tree row shows in its tooltip (the pattern is the actionable part).
func ignoredRuleMap(lines []string) map[string]string {
	if len(lines) == 0 {
		return nil
	}
	rules := make(map[string]string, len(lines))
	for _, line := range lines {
		source, path, ok := strings.Cut(line, "\t")
		if !ok || path == "" {
			continue
		}
		rules[path] = source
	}
	return rules
}

// ignoredPaths returns the requested paths that git ignores, with the rule that hides them
// (from `git check-ignore -v`, which prints "<source>:<line>:<pattern>\t<path>").
func ignoredPaths(root string, paths []string) []string {
	return checkIgnoreLines(root, paths)
}

// ignoredNote is the user-facing sentence for ignored paths: how many, and the rule behind the
// first one (the pattern is the actionable part — it tells the reader where to look).
func ignoredNote(ignored []string) string {
	first := ignored[0]
	detail := ""
	if fields := strings.SplitN(first, "\t", 2); len(fields) == 2 {
		source, path := fields[0], fields[1]
		// source is "<file>:<line>:<pattern>"; the file is what a reader can go and open.
		rule := source
		if i := strings.LastIndex(source, ":"); i > 0 {
			rule = source[:i]
		}
		detail = fmt.Sprintf("（如 %s，来自 %s）", path, rule)
	}
	if len(ignored) == 1 {
		return "这个文件被 git 忽略，工作树 diff 不显示它" + detail
	}
	return fmt.Sprintf("这 %d 个文件被 git 忽略，工作树 diff 不显示它们%s", len(ignored), detail)
}

// gitArgs joins a command prefix with a pathspec list. Spelled out because a slice
// spread cannot be mixed with other variadic arguments in one call.
func gitArgs(prefix, paths []string) []string {
	return append(append(make([]string, 0, len(prefix)+len(paths)), prefix...), paths...)
}

// diffArgs builds a `git diff` whose unified output goes to linediff.ParseUnified: the
// path prefixes are pinned (linediff.GitPrefixArgs) so the parser's a// b/ expectation
// holds whatever the user's diff.mnemonicprefix says — otherwise every path in the panel
// arrives as "w/src/main.go". mode carries the comparison ("HEAD", "--cached", or none).
func diffArgs(mode, paths []string) []string {
	prefix := append([]string{"diff", "--no-color", "-U3"}, mode...)
	prefix = append(prefix, linediff.GitPrefixArgs()...)
	return gitArgs(append(prefix, "--"), paths)
}

// resolveUnder makes a path absolute the way the panel means it: a relative one resolves
// against the root it came with (tool args are usually absolute already). "" for nothing to
// resolve.
func resolveUnder(root, p string) string {
	if p == "" {
		return ""
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(root, p)
	}
	return filepath.Clean(p)
}

// underRoot reports whether an absolute path lives inside a root.
func underRoot(root, abs string) bool {
	prefix := strings.TrimSuffix(root, string(filepath.Separator)) + string(filepath.Separator)
	return strings.HasPrefix(abs+string(filepath.Separator), prefix)
}

// untrackedFileDiff renders one untracked file as an all-add change with real line
// numbers (it is new content, so every line is an addition).
func untrackedFileDiff(root, rel, label string) FileDiffVO {
	vo := FileDiffVO{Path: rel, Created: true, Root: root, RootLabel: label}
	abs := filepath.Join(root, filepath.FromSlash(rel))

	if looksText, err := fileutil.LooksLikeText(abs); err != nil || !looksText {
		vo.Binary = true
		return vo
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		vo.Binary = true
		return vo
	}
	text := string(data)
	if len(text) > maxPreviewBytes {
		text = text[:maxPreviewBytes]
	}
	for i, line := range strings.Split(strings.TrimSuffix(text, "\n"), "\n") {
		vo.Hunks = append(vo.Hunks, linediff.Hunk{Kind: linediff.KindAdd, NewLine: i + 1, Text: line})
	}
	vo.Added, vo.Removed = linediff.Counts(vo.Hunks)
	return vo
}

func countHunks(files []FileDiffVO) int {
	total := 0
	for _, f := range files {
		total += len(f.Hunks)
	}
	return total
}

func joinNotes(a, b string) string {
	if a == "" {
		return b
	}
	return a + "；" + b
}

// gitOutput runs one git command in root and returns its stdout. The error carries
// git's own stderr, which is what makes "not a repository" debuggable from a log.
func gitOutput(root string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", root}, args...)...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %w (%s)", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return string(out), nil
}
