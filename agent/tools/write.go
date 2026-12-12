package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/coder/acp-go-sdk"
	"github.com/monsterxx03/tachi/agent/acpctx"
	"github.com/monsterxx03/tachi/pkg/fileutil"
)

// WriteTool writes content to a file
type WriteTool struct {
	acpMode bool // true = route writes through ACP writeTextFile when a connection is available
	tracker *FileTracker
}

// SetTracker attaches a session-scoped FileTracker for external-edit detection.
func (t *WriteTool) SetTracker(ft *FileTracker) { t.tracker = ft }

// SetACPMode enables ACP mode. In ACP mode ExecuteContext routes writes
// through conn.WriteTextFile (client-side file system) instead of the local
// filesystem.
func (t *WriteTool) SetACPMode(v bool) { t.acpMode = v }

// NewWriteTool creates a WriteTool.
func NewWriteTool() *WriteTool { return &WriteTool{} }

func (t *WriteTool) Name() string { return ToolNameWrite }
func (t *WriteTool) Description() string {
	return "Create a new file or completely overwrite an existing file (parent directories are created automatically). Prefer " + ToolNameEdit + " for incremental changes to existing files."
}
func (t *WriteTool) Properties() map[string]PropertySchema {
	return map[string]PropertySchema{
		"path":    {Type: "string", Description: "Path to write to (absolute or relative to the working directory)"},
		"content": {Type: "string", Description: "Full file content to write"},
	}
}
func (t *WriteTool) Required() []string { return []string{"path", "content"} }
func (t *WriteTool) Parallel() bool     { return false }

func (t *WriteTool) ExecuteContext(ctx context.Context, args string) (string, error) {
	var argsMap struct {
		Path    string `json:"path"`
		Content string `json:"content"`
	}
	if err := json.Unmarshal([]byte(args), &argsMap); err != nil {
		return "", fmt.Errorf("invalid arguments: %w", err)
	}

	filePath := ResolvePath(ctx, argsMap.Path)

	// Enforce path policy (used by Dream sub-agent sandbox).
	if policy := GetPathPolicy(ctx); policy != nil {
		absPath, _ := filepath.Abs(filePath)
		if err := policy.CheckPath(absPath); err != nil {
			return "", err
		}
	}

	// In ACP mode, route through ACP client for Zed inline diff + accept/reject.
	if t.acpMode {
		if conn := acpctx.Conn(ctx); conn != nil {
			_, err := conn.WriteTextFile(ctx, acp.WriteTextFileRequest{
				SessionId: acpctx.SessionID(ctx),
				Path:      filePath,
				Content:   argsMap.Content,
			})
			if err != nil {
				return "", fmt.Errorf("ACP writeTextFile failed: %w", err)
			}
			return fmt.Sprintf("Successfully wrote via ACP to %s (%d bytes)", argsMap.Path, len(argsMap.Content)), nil
		}
	}

	// Detect external modifications when overwriting a previously read file.
	sessionID := SessionIDFromCtx(ctx)
	if err := t.tracker.CheckFresh(sessionID, filePath); err != nil {
		return "", err
	}

	// Preserve existing file mode (e.g. executable scripts) when overwriting.
	perm := os.FileMode(0o644)
	if info, err := os.Stat(filePath); err == nil {
		perm = info.Mode().Perm()
	}

	if err := fileutil.AtomicWriteFile(filePath, []byte(argsMap.Content), 0o755, perm); err != nil {
		return "", fmt.Errorf("failed to write file: %w", err)
	}
	t.tracker.RecordStat(sessionID, filePath)

	return fmt.Sprintf("Successfully wrote to %s (%d bytes)", argsMap.Path, len(argsMap.Content)), nil
}
