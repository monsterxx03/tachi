package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/coder/acp-go-sdk"
	"github.com/monsterxx03/tachi/agent/acpctx"
	"github.com/monsterxx03/tachi/pkg/fileutil"
	"github.com/monsterxx03/tachi/pkg/logger"
	"github.com/monsterxx03/tachi/pkg/strutil"
)

const (
	leftSingleCurlyQuote  = '\u2018' // '
	rightSingleCurlyQuote = '\u2019' // '
	leftDoubleCurlyQuote  = '\u201C' // "
	rightDoubleCurlyQuote = '\u201D' // "

	// maxEditFileSize caps the size of a file EditFile will load into memory.
	// Larger than ReadFile's 256KB inlined-context cap because ReadFile can page
	// large files with offset/limit and models still need to edit them.
	maxEditFileSize = 4 << 20 // 4MB
)

// EditTool performs exact string replacements in files.
//
// Edits are never gated behind interactive confirmation (design decision:
// the diff preview is delivered in the result, and channel/TUI flows treat
// edits as always-approved). Parallel() is therefore always true; per-path
// locks serialize edits to the same file while different files proceed
// concurrently.
type EditTool struct {
	acpMode   bool     // true = route writes through ACP writeTextFile
	fileLocks sync.Map // resolved path -> *sync.Mutex
	tracker   *FileTracker
}

// SetTracker attaches a session-scoped FileTracker for external-edit detection.
func (t *EditTool) SetTracker(ft *FileTracker) { t.tracker = ft }

// NewEditTool creates an EditTool.
func NewEditTool() *EditTool {
	return &EditTool{}
}

// SetACPMode enables ACP mode. In ACP mode ExecuteContext routes file writes
// through conn.WriteTextFile (Zed shows inline diff); without ACP it writes
// locally. Confirmation is never required either way.
func (t *EditTool) SetACPMode(v bool) { t.acpMode = v }

func (t *EditTool) Name() string { return ToolNameEdit }
func (t *EditTool) Description() string {
	return "Perform exact string replacements in a file. Prefer this over " + ToolNameBash + " sed or " + ToolNameWrite + " for incremental edits. " +
		"Read the file with " + ToolNameRead + " first so old_string matches its current content; a failed match usually means the file changed — re-read before retrying. " +
		"old_string must match uniquely unless replace_all=true; pass edits for multiple ordered atomic replacements in one file. " +
		"An empty old_string creates a new file only if it does not already exist (use " + ToolNameWrite + " to overwrite)."
}
func (t *EditTool) Properties() map[string]PropertySchema {
	return map[string]PropertySchema{
		"path":        {Type: "string", Description: "Path to the file to modify (absolute or relative to the working directory)"},
		"old_string":  {Type: "string", Description: "Exact text to replace (omit when using edits)"},
		"new_string":  {Type: "string", Description: "Replacement text (omit when using edits)"},
		"replace_all": {Type: "boolean", Description: "Replace all occurrences of old_string", Default: false},
		"edits": {
			Type:        "array",
			Description: "Optional ordered replacements applied atomically to the same file (alternative to old_string/new_string)",
			Items: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"old_string":  map[string]any{"type": "string", "description": "Exact text to replace"},
					"new_string":  map[string]any{"type": "string", "description": "Replacement text"},
					"replace_all": map[string]any{"type": "boolean", "description": "Replace all occurrences (default false)"},
				},
				"required": []string{"old_string", "new_string"},
			},
		},
	}
}
func (t *EditTool) Required() []string      { return []string{"path"} }
func (t *EditTool) Parallel() bool          { return true }
func (t *EditTool) NeedsConfirmation() bool { return false }

// lockFile serializes edits to the same resolved path, returning an unlock
// func. Different paths proceed concurrently — the read-modify-write cycle
// per path is atomic.
//
// The key is fileutil.CanonicalPath's: absolute, cleaned, and with symlinks
// resolved as far as the path exists — which is what makes two aliases of a
// to-be-created file share a key, the case the resolution exists for. Hard-link
// aliases of the same inode are NOT serialized (known limitation,
// last-writer-wins).
func (t *EditTool) lockFile(p string) func() {
	real, err := fileutil.CanonicalPath(p)
	if err != nil {
		// Nothing to resolve it against (no working directory): the raw path is
		// then the only key there is, and it is still a stable one for this call.
		real = filepath.Clean(p)
	}
	// The lock table grows with the number of distinct paths edited in a
	// session (accepted upper bound: hundreds to low thousands of entries).
	if mu, ok := t.fileLocks.Load(real); ok {
		m := mu.(*sync.Mutex)
		m.Lock()
		return m.Unlock
	}
	mu, _ := t.fileLocks.LoadOrStore(real, &sync.Mutex{})
	m := mu.(*sync.Mutex)
	m.Lock()
	return m.Unlock
}

// readFileChecked reads filePath enforcing the size limit; binary files are
// rejected so Edit never mangles non-text content. It also returns the
// file's permission bits so callers can preserve them on write.
func readFileChecked(filePath string) (string, os.FileMode, error) {
	info, err := os.Stat(filePath)
	if err != nil {
		return "", 0, fmt.Errorf("failed to stat file: %w", err)
	}
	if info.Size() > maxEditFileSize {
		return "", 0, ErrFileTooLarge(info.Size(), maxEditFileSize)
	}

	raw, err := os.ReadFile(filePath)
	if err != nil {
		return "", 0, fmt.Errorf("failed to read file: %w", err)
	}

	if isBinaryFile(raw) {
		return "", 0, fmt.Errorf("cannot edit binary file: %s", filePath)
	}
	return string(raw), info.Mode().Perm(), nil
}

// GetDiff returns a diff preview for confirmation flows. Reserved for
// future confirmation-gated tools: EditTool itself never requires
// confirmation, so this is not called on the production path. Note it reads
// the file without holding the per-path lock — re-enabling confirmation
// must acquire lockFile first.
func (t *EditTool) GetDiff(ctx context.Context, args string) (string, error) {
	return t.getLegacyDiff(ctx, args)
}

// staleFileHint is appended to old_string-not-found errors: the most common
// cause is the model editing from stale context, so guide it to re-read.
const staleFileHint = "The file may have changed since your last read — use the read tool to reload it before retrying."

func (t *EditTool) getLegacyDiff(ctx context.Context, args string) (string, error) {
	var a struct {
		FilePath   string `json:"path"`
		OldString  string `json:"old_string"`
		NewString  string `json:"new_string"`
		ReplaceAll bool   `json:"replace_all"`
	}
	if err := json.Unmarshal([]byte(args), &a); err != nil {
		return "", fmt.Errorf("invalid arguments: %w", err)
	}

	filePath := ResolvePath(ctx, a.FilePath)

	if a.OldString == "" {
		return fmt.Sprintf("--- new file: %s\n+++ %s\n%s", filePath, filePath, a.NewString), nil
	}

	content, _, err := readFileChecked(filePath)
	if err != nil {
		return "", err
	}

	actualOld := findActualString(content, a.OldString)
	if actualOld == "" {
		return "", notFoundError(filePath, content, a.OldString)
	}

	// Not folded: this is the preview a human reads in the confirmation card.
	return generateDiffSnippet(content, actualOld, a.NewString, false), nil
}

func (t *EditTool) ExecuteContext(ctx context.Context, args string) (string, error) {
	return t.executeLegacy(ctx, args)
}

type editOp struct {
	OldString  string `json:"old_string"`
	NewString  string `json:"new_string"`
	ReplaceAll bool   `json:"replace_all"`
}

func (t *EditTool) executeLegacy(ctx context.Context, args string) (string, error) {
	logger.FromContext(ctx).Info(ctx, fmt.Sprintf("ACP edit: executeLegacy called, acpMode=%v conn=%v", t.acpMode, acpctx.Conn(ctx) != nil))
	var a struct {
		FilePath   string   `json:"path"`
		OldString  string   `json:"old_string"`
		NewString  string   `json:"new_string"`
		ReplaceAll bool     `json:"replace_all"`
		Edits      []editOp `json:"edits"`
	}
	if err := json.Unmarshal([]byte(args), &a); err != nil {
		return "", fmt.Errorf("invalid arguments: %w", err)
	}

	if len(a.Edits) == 0 && a.OldString == a.NewString {
		return "", fmt.Errorf("old_string and new_string are identical, no edit needed")
	}

	filePath := ResolvePath(ctx, a.FilePath)

	// Enforce path policy before branching to ACP or local execution so neither
	// path can write outside AllowedWriteDirs.
	if policy := GetPathPolicy(ctx); policy != nil {
		absPath, _ := filepath.Abs(filePath)
		if err := policy.CheckPath(absPath); err != nil {
			return "", err
		}
	}

	// Serialize edits to the same file (parallel tool calls may target it);
	// different files run concurrently.
	unlock := t.lockFile(filePath)
	defer unlock()

	// In ACP mode, route through ACP client for Zed inline diff + accept/reject.
	if t.acpMode {
		if conn := acpctx.Conn(ctx); conn != nil {
			sessionID := acpctx.SessionID(ctx)
			if len(a.Edits) == 0 && a.OldString == "" {
				_, err := conn.WriteTextFile(ctx, acp.WriteTextFileRequest{
					SessionId: sessionID,
					Path:      filePath,
					Content:   a.NewString,
				})
				if err != nil {
					return "", fmt.Errorf("ACP writeTextFile failed: %w", err)
				}
				return fmt.Sprintf("Created new file via ACP %s (%d bytes)", filePath, len(a.NewString)), nil
			}
			resp, err := conn.ReadTextFile(ctx, acp.ReadTextFileRequest{
				SessionId: sessionID,
				Path:      filePath,
			})
			if err != nil {
				return "", fmt.Errorf("ACP readTextFile failed: %w", err)
			}
			ops := a.Edits
			if len(ops) == 0 {
				ops = []editOp{{OldString: a.OldString, NewString: a.NewString, ReplaceAll: a.ReplaceAll}}
			}
			newContent, snippets, notes, err := applyEditOps(filePath, resp.Content, ops)
			if err != nil {
				return "", err
			}
			_, err = conn.WriteTextFile(ctx, acp.WriteTextFileRequest{
				SessionId: sessionID,
				Path:      filePath,
				Content:   newContent,
			})
			if err != nil {
				return "", fmt.Errorf("ACP writeTextFile failed: %w", err)
			}
			return notes + fmt.Sprintf("Successfully edited via ACP %s\n%s", filePath, snippets), nil
		}
	}

	sessionID := SessionIDFromCtx(ctx)
	if len(a.Edits) == 0 && a.OldString == "" {
		res, err := createNewFile(ctx, filePath, a.NewString)
		if err == nil {
			t.tracker.RecordStat(sessionID, filePath)
		}
		return res, err
	}

	if err := t.tracker.CheckFresh(sessionID, filePath); err != nil {
		return "", err
	}

	ops := a.Edits
	if len(ops) == 0 {
		ops = []editOp{{OldString: a.OldString, NewString: a.NewString, ReplaceAll: a.ReplaceAll}}
	}
	res, err := editExistingFileOps(ctx, filePath, ops)
	if err == nil {
		t.tracker.RecordStat(sessionID, filePath)
	}
	return res, err
}

func createNewFile(ctx context.Context, filePath, content string) (string, error) {
	// Enforce path policy (used by worktree sandbox).
	if policy := GetPathPolicy(ctx); policy != nil {
		absPath, _ := filepath.Abs(filePath)
		if err := policy.CheckPath(absPath); err != nil {
			return "", err
		}
	}

	if fileutil.Exists(filePath) {
		return "", fmt.Errorf("file already exists: %s (use a non-empty old_string to edit it)", filePath)
	}

	if err := fileutil.AtomicWriteFileShared(filePath, []byte(content)); err != nil {
		return "", fmt.Errorf("failed to create file: %w", err)
	}
	return fmt.Sprintf("Created new file %s (%d bytes)", filePath, len(content)), nil
}

func editExistingFileOps(ctx context.Context, filePath string, ops []editOp) (string, error) {
	// Enforce path policy (used by worktree sandbox).
	if policy := GetPathPolicy(ctx); policy != nil {
		absPath, _ := filepath.Abs(filePath)
		if err := policy.CheckPath(absPath); err != nil {
			return "", err
		}
	}

	content, perm, err := readFileChecked(filePath)
	if err != nil {
		return "", err
	}

	newContent, snippets, notes, err := applyEditOps(filePath, content, ops)
	if err != nil {
		return "", err
	}

	// Atomic write: parallel ReadFile calls in the same turn must never
	// observe a half-written file (they may see old content — fine).
	if err := fileutil.AtomicWriteFile(filePath, []byte(newContent), 0o755, perm); err != nil {
		return "", fmt.Errorf("failed to write file: %w", err)
	}

	return notes + fmt.Sprintf("Successfully edited %s\n%s", filePath, snippets), nil
}

// applyEditOps applies one or more ordered replacements in memory, validating
// every hunk before returning so multi-hunk edits are all-or-nothing.
func applyEditOps(filePath, content string, ops []editOp) (newContent, snippets, notes string, err error) {
	cur := content
	var snippetParts []string
	var noteBuf strings.Builder

	for idx, op := range ops {
		if op.OldString == "" {
			return "", "", "", fmt.Errorf("edit #%d: old_string must not be empty", idx+1)
		}
		if op.OldString == op.NewString {
			return "", "", "", fmt.Errorf("edit #%d: old_string and new_string are identical, no edit needed", idx+1)
		}

		oldStr, newStr := adaptLineEndings(cur, op.OldString, op.NewString)
		actualOld := findActualString(cur, oldStr)
		if actualOld == "" {
			if len(ops) > 1 {
				return "", "", "", fmt.Errorf("edit #%d: %w", idx+1, notFoundError(filePath, cur, oldStr))
			}
			return "", "", "", notFoundError(filePath, cur, oldStr)
		}

		// When trailing-whitespace fallback stripped a trailing newline from
		// oldStr (e.g. file had trailing spaces before \n), avoid doubling the
		// newline if newStr also ended with that newline.
		effectiveNew := newStr
		if strings.HasSuffix(oldStr, "\r\n") && !strings.HasSuffix(actualOld, "\r\n") && strings.HasSuffix(effectiveNew, "\r\n") {
			effectiveNew = strings.TrimSuffix(effectiveNew, "\r\n")
		} else if strings.HasSuffix(oldStr, "\n") && !strings.HasSuffix(actualOld, "\n") && strings.HasSuffix(effectiveNew, "\n") {
			effectiveNew = strings.TrimSuffix(effectiveNew, "\n")
		}

		if !op.ReplaceAll {
			count := strings.Count(cur, actualOld)
			if count > 1 {
				return "", "", "", fmt.Errorf("old_string matches %d locations in %s (%s). Provide a larger unique substring or set replace_all to true",
					count, filePath, matchLines(cur, actualOld))
			}
		}

		var next string
		if op.ReplaceAll {
			next = strings.ReplaceAll(cur, actualOld, effectiveNew)
		} else {
			next = strings.Replace(cur, actualOld, effectiveNew, 1)
		}

		// Fold the diff bodies unless the match was tolerant: then the `-` side is
		// the only copy of the text that actually matched.
		snippetParts = append(snippetParts, generateDiffSnippet(cur, actualOld, effectiveNew, actualOld == oldStr))
		if actualOld != oldStr {
			// Tolerant match (quote normalization or trailing-whitespace fallback) hit a slightly
			// different range than the model wrote. The note goes FIRST, with the line it landed
			// on: a caveat at the tail of a diff is easy to skim past, and "did this hit the range
			// I meant" is the one thing to check here.
			fmt.Fprintf(&noteBuf, "Note: old_string matched as %q (tolerant match, line %d) — verify the diff hit the intended range.\n",
				strutil.Truncate(actualOld, 200), findLineIndex(cur, actualOld)+1)
		}
		cur = next
	}

	return cur, strings.Join(snippetParts, "\n"), noteBuf.String(), nil
}

// adaptLineEndings converts LF-only search/replacement strings to CRLF when the
// target file uses CRLF line endings, preserving file line endings cleanly.
func adaptLineEndings(fileContent, oldStr, newStr string) (string, string) {
	if !strings.Contains(fileContent, "\r\n") {
		return oldStr, newStr
	}
	if strings.Contains(oldStr, "\n") && !strings.Contains(oldStr, "\r\n") {
		oldStr = strings.ReplaceAll(oldStr, "\n", "\r\n")
		if strings.Contains(newStr, "\n") && !strings.Contains(newStr, "\r\n") {
			newStr = strings.ReplaceAll(newStr, "\n", "\r\n")
		}
	}
	return oldStr, newStr
}

// notFoundError reports a failed anchor with a diagnosis of the closest region in the file.
// A stale or approximate old_string is by far the most common failure this tool sees, and the
// difference is often one leading space or one re-wrapped line — telling the caller only to
// "reload the file" costs it a full read to find that out.
func notFoundError(filePath, content, oldString string) error {
	report := closestRegion(content, oldString)
	if report == "" {
		return fmt.Errorf("old_string not found in %s. Make sure it matches the file content exactly, including whitespace and indentation. %s", filePath, staleFileHint)
	}
	return fmt.Errorf("old_string not found in %s. Make sure it matches the file content exactly, including whitespace and indentation. %s\n%s",
		filePath, staleFileHint, report)
}

// closestRegion describes where the file comes closest to containing oldString: the window
// with the same line count scoring highest on line equality ignoring leading/trailing
// whitespace, that score, and the first line that differs (expected vs found, quoted so the
// whitespace is visible). Empty when no window shares even one line.
func closestRegion(content, oldString string) string {
	fileLines := strings.Split(content, "\n")
	want := strings.Split(strings.TrimRight(oldString, " \t\r\n"), "\n")
	if len(want) == 0 || len(want) > len(fileLines) {
		return ""
	}
	// Trim once per line: the scan below compares windows, so the same file line is looked at
	// many times and re-trimming it each time would be the only real cost here.
	trimmed := make([]string, len(fileLines))
	for i, l := range fileLines {
		trimmed[i] = strings.TrimSpace(l)
	}
	wantTrimmed := make([]string, len(want))
	for i, l := range want {
		wantTrimmed[i] = strings.TrimSpace(l)
	}

	bestAt, bestScore := -1, 0
	for i := 0; i+len(want) <= len(fileLines); i++ {
		score := 0
		for j := range wantTrimmed {
			if trimmed[i+j] == wantTrimmed[j] {
				score++
			}
		}
		if score > bestScore {
			bestAt, bestScore = i, score
		}
	}
	if bestAt < 0 {
		// No window shares even one line. In prose that usually means LINE WRAPPING: the
		// caller re-flowed the paragraph while the file kept its own line breaks, so no line
		// boundary lines up. A long literal prefix of the first line is what tells that apart
		// from "this text is nowhere in the file".
		return prefixProbe(content, want[0])
	}

	var b strings.Builder
	fmt.Fprintf(&b, "closest region: lines %d-%d, %d of %d lines equal ignoring leading/trailing whitespace",
		bestAt+1, bestAt+len(want), bestScore, len(want))

	// Which line differs, and how, is the whole point of the report. Two shapes matter: the
	// text differs (an edited or re-wrapped line), or only the whitespace does (the classic
	// "one extra leading space" miss) — and the second one still needs both forms printed, or
	// the caller cannot see WHICH way its whitespace is off.
	diff := -1
	for j := range wantTrimmed {
		if trimmed[bestAt+j] != wantTrimmed[j] {
			diff = j
			break
		}
	}
	if diff < 0 {
		for j := range want {
			if fileLines[bestAt+j] != want[j] {
				diff = j
				break
			}
		}
		fmt.Fprintf(&b, "\n  every line of old_string IS in that region — the difference is WHITESPACE only (indentation, or spaces at the end of a line).")
	}
	if diff >= 0 {
		fmt.Fprintf(&b, "\n  first difference at line %d:\n    expected: %q\n    found:    %q",
			bestAt+diff+1, strutil.Truncate(want[diff], 120), strutil.Truncate(fileLines[bestAt+diff], 120))
	}
	return b.String()
}

// prefixProbe reports where the longest shared prefix of a wanted line sits in the file, so a
// re-wrapped anchor reads as "right place, different line breaks" instead of "not found".
// The prefix is shortened in steps because the first line is usually where the wrapping starts
// to differ; below minProbeRunes a match is noise (a short string is everywhere).
func prefixProbe(content, wantLine string) string {
	const minProbeRunes = 24
	runes := []rune(strings.TrimSpace(wantLine))
	for n := len(runes); n >= minProbeRunes; n -= 4 {
		probe := string(runes[:n])
		idx := strings.Index(content, probe)
		if idx < 0 {
			continue
		}
		line := strings.Count(content[:idx], "\n") + 1
		found := content[idx:]
		if nl := strings.IndexByte(found, '\n'); nl >= 0 {
			found = found[:nl]
		}
		return fmt.Sprintf("  the first %d characters of old_string ARE in the file, at line %d — the difference starts right after them. In a wrapped document this is LINE BREAKS: your lines and the file's do not break at the same place.\n    file's line %d: %q",
			n, line, line, strutil.Truncate(found, 160))
	}
	return ""
}

// matchLines names where an ambiguous anchor hits (up to maxMatches of them, then the count in
// the message takes over), so a caller can lengthen the anchor instead of guessing which of
// the occurrences the tool meant.
func matchLines(content, sub string) string {
	const maxMatches = 5
	var lines []string
	off := 0
	for len(lines) < maxMatches {
		i := strings.Index(content[off:], sub)
		if i < 0 {
			break
		}
		lines = append(lines, strconv.Itoa(strings.Count(content[:off+i], "\n")+1))
		off += i + len(sub)
	}
	if len(lines) == 0 {
		return "locations unknown"
	}
	return "lines " + strings.Join(lines, ", ")
}

// findActualString finds the matching string in fileContent, with fallbacks:
//  1. exact match (after curly-quote normalization)
//  2. trailing-whitespace-insensitive match — the model often drops trailing
//     spaces/newlines when copying old_string from a read
//
// Returns the actual substring from fileContent so replacements preserve the
// file's real bytes.
func findActualString(fileContent, searchString string) string {
	if actual, ok := findNormalized(fileContent, searchString); ok {
		return actual
	}

	// Trailing-whitespace fallback: strip trailing whitespace from the search
	// string and retry. The replaced range excludes the whitespace, which
	// stays untouched in the file. An all-whitespace search string would
	// degenerate to an empty match — reject it explicitly.
	trimmed := strings.TrimRight(searchString, " \t\r\n")
	if trimmed != "" && trimmed != searchString {
		if actual, ok := findNormalized(fileContent, trimmed); ok {
			return actual
		}
	}
	return ""
}

// findNormalized matches search inside the curly-quote-normalized content and
// maps the match back to the original content's byte range.
func findNormalized(fileContent, search string) (string, bool) {
	normalizedSearch := normalizeQuotes(search)
	normalizedFile := normalizeQuotes(fileContent)

	normIdx := strings.Index(normalizedFile, normalizedSearch)
	if normIdx == -1 {
		return "", false
	}

	// Map byte offsets in normalizedFile back to the original fileContent.
	// Walk both strings rune-by-rune in a single pass to find both boundaries.
	origIdx, origEnd := mapNormalizedRange(fileContent, normalizedFile, normIdx, len(normalizedSearch))
	return fileContent[origIdx:origEnd], true
}

// mapNormalizedRange converts a byte range [normStart, normStart+normLen) in the
// normalized string to the corresponding byte range in the original string by
// walking both strings rune-by-rune in a single pass.
func mapNormalizedRange(original, normalized string, normStart, normLen int) (int, int) {
	normPos := 0
	origPos := 0
	normEnd := normStart + normLen

	// Walk to normStart
	for normPos < normStart && origPos < len(original) {
		_, origRuneSize := utf8.DecodeRuneInString(original[origPos:])
		_, normRuneSize := utf8.DecodeRuneInString(normalized[normPos:])
		origPos += origRuneSize
		normPos += normRuneSize
	}
	origStart := origPos

	// Continue walking to normEnd
	for normPos < normEnd && origPos < len(original) {
		_, origRuneSize := utf8.DecodeRuneInString(original[origPos:])
		_, normRuneSize := utf8.DecodeRuneInString(normalized[normPos:])
		origPos += origRuneSize
		normPos += normRuneSize
	}
	return origStart, origPos
}

// curlyQuoteReplacer normalizes curly (smart) quotes to their straight ASCII equivalents.
// Allocated once at package level since the replacement pairs are constant.
var curlyQuoteReplacer = strings.NewReplacer(
	string(leftSingleCurlyQuote), "'",
	string(rightSingleCurlyQuote), "'",
	string(leftDoubleCurlyQuote), `"`,
	string(rightDoubleCurlyQuote), `"`,
)

// normalizeQuotes converts curly quotes to straight quotes.
func normalizeQuotes(s string) string {
	return curlyQuoteReplacer.Replace(s)
}

// diffFoldMinBodyChars is the size (old + new text, in characters) at which
// generateDiffSnippet folds the -/+ bodies into a count line.
//
// The two bodies are VERBATIM what the caller sent, and the API requires every
// tool_use argument to be re-sent with each request — so reading them back tells
// the reader nothing it does not already have, while the count lines that
// replace them cost ~160 bytes together. That is the break-even, and this sits
// just above it: a body under it is nearly free to include, and the inline form
// is the more useful one there (a one-line change rendered as "1 lines,
// identical to the old_string you sent" is noise about noise).
//
// It is a size decision only, never a limit, and never a safety net: the fold
// loses nothing (see generateDiffSnippet), and every caller for which the `-`
// side is NOT the text the caller sent passes foldBody=false and keeps both
// bodies whatever their size.
const diffFoldMinBodyChars = 300

// generateDiffSnippet produces a unified diff with +/- markers for changes.
//
// The `-` and `+` bodies are old_str and new_str VERBATIM, and both of them are
// already in the conversation: the tool_use arguments carry them, and the API
// requires those to be sent with every request. So on a large edit the result
// is a second copy of text the model itself just wrote — a 40-line function
// replayed as 40 `-` lines and 40 `+` lines. With foldBody set and the bodies
// over diffFoldMinBodyChars, each side collapses to one count line; what
// remains is the part that carries the only signal an editor's diff has here:
// the @@ header (did it land where I meant), the context lines, and the
// caller's tolerant-match note.
//
// foldBody must be false whenever the matched text is not what the caller sent
// (editExistingFile's tolerant match, GetDiff's preview): there the `-` body is
// the only copy of what actually matched, or a human is reading the whole diff.
func generateDiffSnippet(oldContent, oldStr, newStr string, foldBody bool) string {
	const contextLines = 3

	oldLines := strings.Split(oldContent, "\n")

	editStart := max(findLineIndex(oldContent, oldStr), 0)
	snippetStart := max(editStart-contextLines, 0)

	oldStrLines := strings.Count(oldStr, "\n") + 1
	newStrLines := strings.Count(newStr, "\n") + 1

	beforeEnd := min(editStart+oldStrLines+contextLines, len(oldLines))

	// Count how many lines actually changed
	changedLines := strings.Split(oldStr, "\n")
	newChangedLines := strings.Split(newStr, "\n")

	var b strings.Builder
	// Unified diff header
	fmt.Fprintf(&b, "@@ -%d,%d +%d,%d @@\n", editStart+1, oldStrLines, editStart+1, newStrLines)

	// Show context before
	for i := snippetStart; i < editStart; i++ {
		fmt.Fprintf(&b, " %d | %s\n", i+1, oldLines[i])
	}

	if foldBody && len(oldStr)+len(newStr) >= diffFoldMinBodyChars {
		// One line per side: range, count, and why the lines are not here.
		// The range is what a reader needs to re-read the region in the file.
		fmt.Fprintf(&b, "-%d-%d | [%d lines, identical to the old_string you sent — not repeated here]\n",
			editStart+1, editStart+oldStrLines, oldStrLines)
		fmt.Fprintf(&b, "+%d-%d | [%d lines, identical to the new_string you sent — not repeated here]\n",
			editStart+1, editStart+newStrLines, newStrLines)
	} else {
		// Show old lines (deleted) - prefix with -
		for i, line := range changedLines {
			lineNum := editStart + i + 1
			fmt.Fprintf(&b, "-%d | %s\n", lineNum, line)
		}

		// Show new lines (added) - prefix with +
		for i, line := range newChangedLines {
			lineNum := editStart + i + 1
			fmt.Fprintf(&b, "+%d | %s\n", lineNum, line)
		}
	}

	// Show context after
	for i := editStart + oldStrLines; i < beforeEnd; i++ {
		fmt.Fprintf(&b, " %d | %s\n", i+1, oldLines[i])
	}

	return b.String()
}

// findLineIndex returns the 0-indexed line number where substr first appears.
func findLineIndex(content, substr string) int {
	before, _, ok := strings.Cut(content, substr)
	if !ok {
		return -1
	}
	return strings.Count(before, "\n")
}
