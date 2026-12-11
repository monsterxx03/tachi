package tools

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/coder/acp-go-sdk"
	"github.com/monsterxx03/tachi/agent/acpctx"
	"github.com/monsterxx03/tachi/llm"
)

const (
	maxFileSize  = 256 * 1024 // 256KB — inlined text, bounded to protect the context window
	maxLineChars = 2000       // per-line truncation for context safety
)

// ErrFileTooLarge creates an error when a file exceeds the size limit
func ErrFileTooLarge(actualSize, limitSize int64) error {
	return fmt.Errorf("file too large: %d bytes (limit: %d bytes)", actualSize, limitSize)
}

type cachedEntry struct {
	mtime time.Time
	size  int64
}

// ReadTool reads the contents of a file
type ReadTool struct {
	mu      sync.RWMutex
	cache   map[string]cachedEntry
	acpMode bool // true = route reads through ACP readTextFile when a connection is available
	tracker *FileTracker
}

// SetTracker attaches a session-scoped FileTracker shared with EditTool/WriteTool.
func (t *ReadTool) SetTracker(ft *FileTracker) { t.tracker = ft }

// ClearCache drops all cached file read entries (and any tracked file staleness
// records) so subsequent ReadFile calls return the full file contents again.
// Callers invoke this whenever earlier tool outputs leave the model's context
// (/compact, /trim, /rewind, /new).
func (t *ReadTool) ClearCache() {
	t.mu.Lock()
	clear(t.cache)
	t.mu.Unlock()
	t.tracker.Clear()
}

// SetACPMode enables ACP mode. In ACP mode ExecuteContext routes reads
// through conn.ReadTextFile (client-side file system) instead of the local
// filesystem.
func (t *ReadTool) SetACPMode(v bool) { t.acpMode = v }

// NewReadTool creates a ReadTool with initialized cache state.
func NewReadTool() *ReadTool {
	return &ReadTool{
		cache: make(map[string]cachedEntry),
	}
}

func (t *ReadTool) Name() string { return ToolNameRead }
func (t *ReadTool) Description() string {
	return "Read the contents of a text file. For image files (png, jpg, gif, webp), returns a " +
		"placeholder and makes the image available to vision-capable models. " +
		"Use offset (1-based; negative reads from the end, e.g. -100 = last 100 lines) and limit " +
		"to page through large files — truncated reads include a hint on how to continue. " +
		"Directories are not readable here; use the glob tool or bash ls instead. Do not use bash cat."
}
func (t *ReadTool) Properties() map[string]PropertySchema {
	return map[string]PropertySchema{
		"path":   {Type: "string", Description: "The path to the file to read"},
		"offset": {Type: "integer", Description: "Line number to start reading from (1-indexed, default: 1; negative reads from the end, e.g. -100 = last 100 lines)"},
		"limit":  {Type: "integer", Description: "Number of lines to read (default: all lines from offset)", Minimum: new(1.0)},
	}
}
func (t *ReadTool) Required() []string { return []string{"path"} }
func (t *ReadTool) Parallel() bool     { return true }

// detectImageMime determines whether a file is a supported image format.
// Uses file extension first, then validates with magic bytes.
// Returns the MIME type or empty string if not a supported image.
//
// The two halves are deliberately BOTH required: the extension says what the caller claims the file
// is, the magic bytes (llm.ImageMediaTypeForBytes, which recognises the formats with no name to
// lean on) say what it actually holds, and a file whose bytes disagree with its name is not an
// image this tool will hand to a model.
func detectImageMime(filePath string, data []byte) string {
	ext := strings.ToLower(path.Ext(filePath))
	mime, ok := llm.ImageMediaType(ext)
	if !ok {
		return ""
	}
	if llm.ImageMediaTypeForBytes(data) != mime {
		return ""
	}
	return mime
}

// acpFileReader is the slice of the client connection the Read tool uses.
// Narrowing it to an interface keeps the routing below testable without a live
// ACP connection (same pattern as the Bash tool's terminal connection).
type acpFileReader interface {
	ReadTextFile(ctx context.Context, req acp.ReadTextFileRequest) (acp.ReadTextFileResponse, error)
}

// readArgs are the Read tool's arguments.
type readArgs struct {
	Path   string `json:"path"`
	Offset int    `json:"offset"`
	Limit  int    `json:"limit"`
}

// isImagePath reports whether path carries a supported image extension. The
// content is still validated (magic bytes) by whichever branch reads it — this
// only decides WHERE an image is read from.
func isImagePath(path string) bool {
	_, ok := llm.ImageMediaType(filepath.Ext(path))
	return ok
}

// routeToClient reports whether a read must go through the client's filesystem
// (ACP mode + a live client connection) — which is what lets clients like Zed
// serve unsaved editor buffers and show that a file is being read.
//
// Images are excluded: fs/read_text_file is text-only by protocol design (its
// response is a string, and clients refuse binary files outright), so an image
// can never come back through it. Reading those locally is what gets the pixels
// to the vision pipeline.
func routeToClient(acpMode, hasConn bool, path string) bool {
	return acpMode && hasConn && !isImagePath(path)
}

// readViaClient reads a text file through the client's filesystem. Image and
// binary handling below is a fallback for clients that hand back raw bytes over
// the text API anyway; images normally never reach this path.
func (t *ReadTool) readViaClient(ctx context.Context, conn acpFileReader, filePath string, args readArgs) (string, error) {
	resp, err := conn.ReadTextFile(ctx, acp.ReadTextFileRequest{
		SessionId: acpctx.SessionID(ctx),
		Path:      filePath,
	})
	if err != nil {
		return "", fmt.Errorf("ACP readTextFile failed: %w", err)
	}

	// Check for image files (by extension + magic bytes) — a client that returns
	// bytes for image extensions anyway still gets the image treatment.
	content := []byte(resp.Content)
	if mime := detectImageMime(filePath, content); mime != "" {
		sent := AddImageParts(ctx, []llm.ContentPart{
			{
				Type:      llm.ContentPartImage,
				MediaType: mime,
				Data:      base64.StdEncoding.EncodeToString(content),
			},
		})
		return imageToolResult(filepath.Base(filePath), mime, len(content), sent), nil
	}

	// Reject other binary files.
	if isBinaryFile(content) {
		return "", fmt.Errorf("this tool cannot read binary files; the file appears to be a binary file, please use appropriate tools for binary file analysis")
	}

	return formatReadOutput(strings.Split(resp.Content, "\n"), args.Offset, args.Limit), nil
}

func (t *ReadTool) ExecuteContext(ctx context.Context, args string) (string, error) {
	var argsMap readArgs
	if err := json.Unmarshal([]byte(args), &argsMap); err != nil {
		return "", fmt.Errorf("invalid arguments: %w", err)
	}

	filePath := ResolvePath(ctx, argsMap.Path)

	if isBlockedDevicePath(filePath) {
		return "", fmt.Errorf("cannot read from blocked device path: %s", argsMap.Path)
	}

	// In ACP mode, route through ACP client so Zed shows which file is being read
	// (images excepted — see routeToClient).
	conn := acpctx.Conn(ctx)
	if routeToClient(t.acpMode, conn != nil, filePath) {
		return t.readViaClient(ctx, conn, filePath, argsMap)
	}

	// Check file size before reading.
	// When limit is specified, the output is bounded, so we skip the size check.
	// Without limit (full file or offset-to-EOF), enforce maxFileSize to prevent
	// blowing up the context window.
	//
	// Images get their own, much larger budget: they are attached as base64
	// content parts rather than inlined as text, so the text cap would only
	// reject ordinary screenshots (and still leave the context untouched).
	info, err := os.Stat(filePath)
	if err != nil {
		return "", fmt.Errorf("failed to stat file: %w", err)
	}
	if info.IsDir() {
		return "", fmt.Errorf("cannot read directory: %s. Use glob to find files or bash ls to list contents", argsMap.Path)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("cannot read non-regular file (FIFO/socket/device): %s", argsMap.Path)
	}
	if isImagePath(filePath) {
		if info.Size() > llm.MaxImageSize {
			return "", ErrFileTooLarge(info.Size(), llm.MaxImageSize)
		}
	} else if argsMap.Limit <= 0 && info.Size() > maxFileSize {
		err := ErrFileTooLarge(info.Size(), maxFileSize)
		if lines := countLines(filePath); lines > 0 {
			return "", fmt.Errorf("%w. File has ~%d lines — use offset/limit to read it in parts", err, lines)
		}
		return "", fmt.Errorf("%w. Use offset/limit to read it in parts", err)
	}

	// Check cache: if the file hasn't changed since last read in this session,
	// return a short hint. Keying by session ID isolates sessions sharing one
	// ReadTool (e.g. TUI switching sessions); ClearCache drops entries when
	// earlier tool outputs leave context (/compact, /trim, /rewind, /new).
	sessionID := SessionIDFromCtx(ctx)
	key := readCacheKey(sessionID, filePath, argsMap.Offset, argsMap.Limit)
	t.mu.RLock()
	if cached, ok := t.cache[key]; ok {
		if cached.mtime.Equal(info.ModTime()) && cached.size == info.Size() {
			t.mu.RUnlock()
			return formatCacheHit(info.ModTime()), nil
		}
	}
	t.mu.RUnlock()

	// For large text files (> maxFileSize) read with a bounded non-negative
	// offset/limit, stream lines directly instead of reading the entire file
	// into memory (prevents OOM on multi-hundred-MB logs).
	if !isImagePath(filePath) && argsMap.Limit > 0 && argsMap.Offset >= 0 && info.Size() > maxFileSize {
		result, err := streamBoundedRead(filePath, argsMap.Offset, argsMap.Limit)
		if err != nil {
			return "", err
		}
		t.mu.Lock()
		t.cache[key] = cachedEntry{mtime: info.ModTime(), size: info.Size()}
		t.mu.Unlock()
		t.tracker.Record(sessionID, filePath, info.ModTime(), info.Size())
		return result, nil
	}

	content, err := os.ReadFile(filePath)
	if err != nil {
		return "", fmt.Errorf("failed to read file: %w", err)
	}

	// Check for image files first (by extension + magic bytes), before the
	// generic binary check. This ensures images are always detected even if
	// they happen to lack null bytes in the first 8KB (some JPEGs, etc.).
	if mime := detectImageMime(filePath, content); mime != "" {
		sent := AddImageParts(ctx, []llm.ContentPart{
			{
				Type:      llm.ContentPartImage,
				MediaType: mime,
				Data:      base64.StdEncoding.EncodeToString(content),
			},
		})
		return imageToolResult(filepath.Base(filePath), mime, len(content), sent), nil
	}

	// Not an image — reject other binary files.
	if isBinaryFile(content) {
		return "", fmt.Errorf("this tool cannot read binary files; the file appears to be a binary file, please use appropriate tools for binary file analysis")
	}

	result := formatReadOutput(strings.Split(string(content), "\n"), argsMap.Offset, argsMap.Limit)

	// Update cache & file tracker
	t.mu.Lock()
	t.cache[key] = cachedEntry{
		mtime: info.ModTime(),
		size:  info.Size(),
	}
	t.mu.Unlock()
	t.tracker.Record(sessionID, filePath, info.ModTime(), info.Size())

	return result, nil
}

// formatReadOutput computes the line window (with negative-offset tail reads),
// truncates over-long lines, and appends actionable hints when the read was
// truncated or offset was out of range.
func formatReadOutput(lines []string, offset, limit int) string {
	total := len(lines)

	// strings.Split on content ending with "\n" yields a phantom trailing
	// empty element; drop it so line counts and tail offsets match what the
	// user sees (e.g. offset=-1 must return the real last line, not "").
	if total > 1 && lines[total-1] == "" {
		lines = lines[:total-1]
		total--
	}

	start := 0
	switch {
	case offset < 0:
		start = total + offset
		if start < 0 {
			start = 0
		}
	case offset > 0:
		start = offset - 1
	}
	if start >= total {
		return fmt.Sprintf("[Offset %d is beyond the end of the file (%d lines total).]", offset, total)
	}

	end := total
	if limit > 0 {
		end = start + limit
		if end > total {
			end = total
		}
	}

	// Truncate over-long lines (minified files etc.) and enforce a total output
	// byte budget (maxFileSize) so a huge limit cannot blow up the context window.
	truncatedLines := 0
	out := make([]string, 0, end-start)
	totalBytes := 0
	actualEnd := start
	byteCapped := false
	for _, line := range lines[start:end] {
		if len(line) > maxLineChars {
			if runes := []rune(line); len(runes) > maxLineChars {
				line = string(runes[:maxLineChars]) + "..."
				truncatedLines++
			}
		}
		added := len(line)
		if len(out) > 0 {
			added++ // joining '\n'
		}
		if len(out) > 0 && totalBytes+added > maxFileSize {
			byteCapped = true
			break
		}
		out = append(out, line)
		totalBytes += added
		actualEnd++
	}

	result := strings.Join(out, "\n")
	var hints []string
	if actualEnd < total {
		hints = append(hints, fmt.Sprintf("Showing lines %d-%d of %d. Use offset=%d to continue.", start+1, actualEnd, total, actualEnd+1))
	}
	if byteCapped {
		hints = append(hints, fmt.Sprintf("output capped at %d bytes", maxFileSize))
	}
	if truncatedLines > 0 {
		hints = append(hints, fmt.Sprintf("%d long line(s) truncated to %d chars", truncatedLines, maxLineChars))
	}
	if len(hints) > 0 {
		result += "\n\n[" + strings.Join(hints, "; ") + "]"
	}
	return result
}

// streamBoundedRead streams lines [offset, offset+limit) from a large file
// without reading the whole file into memory. Enforces binary detection on the
// first 8KB, per-line truncation, and the maxFileSize output cap.
func streamBoundedRead(filePath string, offset, limit int) (string, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return "", fmt.Errorf("failed to read file: %w", err)
	}
	defer f.Close()

	// Probe first 8KB for binary content before streaming.
	probe := make([]byte, 8192)
	n, perr := f.Read(probe)
	if perr != nil && perr != io.EOF {
		return "", fmt.Errorf("failed to read file: %w", perr)
	}
	if isBinaryFile(probe[:n]) {
		return "", fmt.Errorf("this tool cannot read binary files; the file appears to be a binary file, please use appropriate tools for binary file analysis")
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return "", fmt.Errorf("failed to seek file: %w", err)
	}

	startLine := 1
	if offset > 0 {
		startLine = offset
	}
	endLine := startLine + limit - 1

	r := bufio.NewReaderSize(f, 64*1024)
	var out []string
	totalBytes := 0
	truncatedLines := 0
	lineNum := 0
	lastIncluded := 0
	hasMore := false
	byteCapped := false

	for {
		rawLine, rerr := r.ReadString('\n')
		if len(rawLine) == 0 && rerr == io.EOF {
			break
		}
		if rerr != nil && rerr != io.EOF {
			return "", fmt.Errorf("failed to read file: %w", rerr)
		}
		lineNum++
		if lineNum < startLine {
			if rerr == io.EOF {
				break
			}
			continue
		}
		if lineNum > endLine {
			hasMore = true
			break
		}
		line := strings.TrimSuffix(rawLine, "\n")
		if len(line) > maxLineChars {
			if runes := []rune(line); len(runes) > maxLineChars {
				line = string(runes[:maxLineChars]) + "..."
				truncatedLines++
			}
		}
		added := len(line)
		if len(out) > 0 {
			added++
		}
		if len(out) > 0 && totalBytes+added > maxFileSize {
			hasMore = true
			byteCapped = true
			break
		}
		out = append(out, line)
		totalBytes += added
		lastIncluded = lineNum
		if rerr == io.EOF {
			break
		}
	}

	if len(out) == 0 {
		return fmt.Sprintf("[Offset %d is beyond the end of the file (%d lines total).]", offset, lineNum), nil
	}

	// When more lines remain, count remaining newlines in O(1) memory (capped at
	// maxCountedLines) so the hint includes the exact total line count when small
	// enough to count cheaply, without loading the file into RAM.
	totalLines := lineNum
	if hasMore {
		buf := make([]byte, 64*1024)
		sawRemaining := false
		var lastByte byte
		for totalLines < maxCountedLines {
			rn, cerr := r.Read(buf)
			if rn > 0 {
				sawRemaining = true
				lastByte = buf[rn-1]
				totalLines += bytes.Count(buf[:rn], []byte{'\n'})
			}
			if cerr != nil {
				break
			}
		}
		if sawRemaining && lastByte != '\n' && totalLines < maxCountedLines {
			totalLines++
		}
	}

	result := strings.Join(out, "\n")
	var hints []string
	if hasMore {
		if totalLines < maxCountedLines {
			hints = append(hints, fmt.Sprintf("Showing lines %d-%d of %d. Use offset=%d to continue.", startLine, lastIncluded, totalLines, lastIncluded+1))
		} else {
			hints = append(hints, fmt.Sprintf("Showing lines %d-%d of %d+. Use offset=%d to continue.", startLine, lastIncluded, maxCountedLines, lastIncluded+1))
		}
	}
	if byteCapped {
		hints = append(hints, fmt.Sprintf("output capped at %d bytes", maxFileSize))
	}
	if truncatedLines > 0 {
		hints = append(hints, fmt.Sprintf("%d long line(s) truncated to %d chars", truncatedLines, maxLineChars))
	}
	if len(hints) > 0 {
		result += "\n\n[" + strings.Join(hints, "; ") + "]"
	}
	return result, nil
}

// countLines streams a file counting newlines with a fixed-size buffer, so
// memory stays bounded regardless of line length. Returns 0 when the count
// could not be determined.
const maxCountedLines = 1_000_000

func countLines(path string) int {
	f, err := os.Open(path)
	if err != nil {
		return 0
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, 64*1024)
	buf := make([]byte, 64*1024)
	n := 0
	for n < maxCountedLines {
		read, err := r.Read(buf)
		if read > 0 {
			n += bytes.Count(buf[:read], []byte{'\n'})
		}
		if err != nil {
			break
		}
	}
	return n
}

func readCacheKey(sessionID, path string, offset, limit int) string {
	return fmt.Sprintf("%s|%s|%d|%d", sessionID, path, offset, limit)
}

func formatCacheHit(mtime time.Time) string {
	return fmt.Sprintf(
		"[File unchanged since last read (mtime: %s). "+
			"The content is identical to your earlier ReadFile result for this path. "+
			"Please refer to your previous tool call output.]",
		mtime.Format("2006-01-02T15:04:05-07:00"),
	)
}

var blockedDevicePaths = map[string]bool{
	"/dev/zero":    true,
	"/dev/random":  true,
	"/dev/urandom": true,
	"/dev/full":    true,
	"/dev/stdin":   true,
	"/dev/tty":     true,
	"/dev/console": true,
	"/dev/stdout":  true,
	"/dev/stderr":  true,
	"/dev/fd/0":    true,
	"/dev/fd/1":    true,
	"/dev/fd/2":    true,
}

func isBlockedDevicePath(filePath string) bool {
	if blockedDevicePaths[filePath] {
		return true
	}
	// /proc/self/fd/0-2 and /proc/<pid>/fd/0-2 are Linux aliases for stdio
	if len(filePath) >= 11 && filePath[:6] == "/proc/" {
		if len(filePath) >= 10 && (filePath[len(filePath)-5:] == "/fd/0" || filePath[len(filePath)-5:] == "/fd/1" || filePath[len(filePath)-5:] == "/fd/2") {
			return true
		}
	}
	return false
}

// isBinaryFile checks if the content appears to be binary
// by looking for null bytes (\x00)
func isBinaryFile(content []byte) bool {
	checkLen := min(len(content), 8000)
	return bytes.Contains(content[:checkLen], []byte{0})
}

// imageToolResult is what the Read tool returns for an image, and it describes the
// image that was actually SENT rather than the file that was opened.
//
// The two differ whenever the image was over the inline budget and AddImageParts
// downscaled it. Saying "4724195 bytes" after sending 166KB would make the next
// oversized-request complaint impossible to understand, so the note names both the
// file and the smaller thing that went out.
func imageToolResult(name, mediaType string, fileBytes int, sent []llm.ContentPart) string {
	if len(sent) != 1 {
		// Nothing attached (no carrier) — describe the file, which is all there was.
		return fmt.Sprintf("[Image: %s, %s, %d bytes]", name, mediaType, fileBytes)
	}
	sentBytes := len(sent[0].Data) * 3 / 4
	if sent[0].MediaType == mediaType && sentBytes == fileBytes {
		return fmt.Sprintf("[Image: %s, %s, %d bytes, %d base64 chars]",
			name, mediaType, fileBytes, len(sent[0].Data))
	}
	return fmt.Sprintf("[Image: %s, %s, %d bytes → 已缩放到 %d 字节的 %s 后发送]",
		name, mediaType, fileBytes, sentBytes, sent[0].MediaType)
}
