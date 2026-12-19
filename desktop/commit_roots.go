package main

// Which workspace roots a /commit run covers.
//
// A session can declare several workspace roots (its primary directory plus
// additional ones). /commit used to commit only the primary; now the user
// names the roots on the command line — "/commit 主目录 foo" or "/commit all" —
// and the composer completes those names. This file owns the vocabulary the
// picker and the command share: the choice list and how an argument resolves
// to it. The frontend reads the roots from GetSessionRoots (same paths, same
// labels) and inserts the paths, so nothing here invents a second naming.

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	cmds "github.com/monsterxx03/tachi/agent/commands"
)

// commitPrimaryLabel is how the commit picker and the prompt name the
// session's primary root — the same word the roots panel and the diff panel
// use for it.
const commitPrimaryLabel = "主目录"

// commitAllToken is the argument that selects every workspace root; the
// Chinese word is accepted too because the UI addresses the user in Chinese.
const commitAllToken = "all"

// commitRootChoices lists the session's declared workspace roots in picker
// order: primary first, then each additional root. A root that no longer
// exists is still listed (the picker greys it; git will report nothing to
// commit) so the frontend and backend never disagree on whether a session is
// multi-root.
func (d *desktopApp) commitRootChoices(sessionID string) []cmds.CommitRoot {
	primary, additional := d.sessionRoots(sessionID)
	labels := rootLabels(primary, additional)
	var out []cmds.CommitRoot
	if primary != "" {
		out = append(out, cmds.CommitRoot{Dir: primary, Label: commitPrimaryLabel})
	}
	for _, dir := range additional {
		label := labels[dir]
		if label == "" {
			label = filepath.Base(dir)
		}
		out = append(out, cmds.CommitRoot{Dir: dir, Label: label})
	}
	return out
}

// commitChoiceNames is the human list of what /commit accepts, for refusal
// messages.
func commitChoiceNames(choices []cmds.CommitRoot) []string {
	names := make([]string, 0, len(choices)+1)
	names = append(names, commitAllToken)
	for _, c := range choices {
		names = append(names, c.Label)
	}
	return names
}

// resolveCommitRoots turns /commit's arguments into the roots the run covers.
//
// roots nil and refusal "" means "not a multi-root session" (or no explicit
// argument on one): the caller keeps the single-root default path. On a
// multi-root session an empty argument is a refusal — the run must not guess
// which repositories to write commits into.
func (d *desktopApp) resolveCommitRoots(sessionID, args string) (roots []cmds.CommitRoot, refusal string) {
	choices := d.commitRootChoices(sessionID)
	if len(choices) < 2 {
		return nil, ""
	}
	tokens := splitCommitArgs(args)
	if len(tokens) == 0 {
		return nil, fmt.Sprintf("这个会话有多个工作区，请先选择要提交的工作区：/commit %s", strings.Join(commitChoiceNames(choices), " /commit "))
	}
	if len(tokens) == 1 && (strings.EqualFold(tokens[0], commitAllToken) || tokens[0] == "所有" || tokens[0] == "所有工作区") {
		return choices, ""
	}
	seen := make(map[string]bool, len(tokens))
	var picked []cmds.CommitRoot
	for _, tok := range tokens {
		choice, ok := matchCommitRoot(choices, tok)
		if !ok {
			return nil, fmt.Sprintf("没有这个工作区：%s（可选：%s）", tok, strings.Join(commitChoiceNames(choices), "、"))
		}
		if seen[choice.Dir] {
			continue
		}
		seen[choice.Dir] = true
		picked = append(picked, choice)
	}
	return picked, ""
}

// matchCommitRoot resolves one argument to a choice: its absolute path, its
// label (case-insensitive), the primary root's base name, or its 1-based
// position in the list.
func matchCommitRoot(choices []cmds.CommitRoot, token string) (cmds.CommitRoot, bool) {
	token = strings.TrimSpace(token)
	if token == "" {
		return cmds.CommitRoot{}, false
	}
	if n, err := strconv.Atoi(token); err == nil && n >= 1 && n <= len(choices) {
		return choices[n-1], true
	}
	trimmed := strings.TrimRight(token, "/")
	for _, c := range choices {
		if strings.TrimRight(c.Dir, "/") == trimmed {
			return c, true
		}
	}
	for _, c := range choices {
		if strings.EqualFold(c.Label, token) || strings.EqualFold(filepath.Base(c.Dir), token) {
			return c, true
		}
	}
	return cmds.CommitRoot{}, false
}

// splitCommitArgs splits command arguments on whitespace, honouring double
// quotes so an absolute path with spaces survives as one argument (the
// composer quotes such paths when it inserts them).
func splitCommitArgs(s string) []string {
	var out []string
	var cur strings.Builder
	inQuote := false
	hasToken := false
	for _, r := range s {
		switch {
		case r == '"':
			inQuote = !inQuote
			hasToken = true
		case !inQuote && (r == ' ' || r == '\t' || r == '\n'):
			if hasToken {
				out = append(out, cur.String())
				cur.Reset()
				hasToken = false
			}
		default:
			cur.WriteRune(r)
			hasToken = true
		}
	}
	if hasToken {
		out = append(out, cur.String())
	}
	return out
}
