package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

const (
	readTerminalDefaultLines = 120
	readTerminalMaxLines     = 1000
	readTerminalMaxChars     = 16 * 1024
)

// UserTerminalInfo describes one user-opened auxiliary shell in a session.
type UserTerminalInfo struct {
	Name       string `json:"name"`
	Dir        string `json:"dir,omitempty"`
	Command    string `json:"command,omitempty"`
	Title      string `json:"title,omitempty"`
	Foreground string `json:"foreground,omitempty"`
	Running    bool   `json:"running"`
	Privacy    bool   `json:"privacy,omitempty"`
	EchoOff    bool   `json:"echoOff,omitempty"`
}

// UserTerminalSnapshot is a read-only plain-text snapshot of a user-opened shell.
type UserTerminalSnapshot struct {
	UserTerminalInfo
	Plain string `json:"plain"`
}

// UserTerminalProvider grants read-only visibility into user-opened auxiliary
// terminals hosted by the frontend (such as the desktop terminal panel).
type UserTerminalProvider interface {
	ListUserTerminals(sessionID string) []UserTerminalInfo
	ReadUserTerminal(sessionID, name string) (*UserTerminalSnapshot, error)
}

// ReadTerminalTool lets the model inspect recent plain-text output from a
// user-opened auxiliary terminal (read-only). Terminals with privacy mode
// enabled or with echo disabled (e.g. password prompts) are never readable.
type ReadTerminalTool struct {
	provider UserTerminalProvider
}

func NewReadTerminalTool(provider UserTerminalProvider) *ReadTerminalTool {
	return &ReadTerminalTool{provider: provider}
}

func (t *ReadTerminalTool) Name() string { return ToolNameReadTerminal }

func (t *ReadTerminalTool) Description() string {
	return "Read recent plain-text output from a user-opened auxiliary terminal in the current session (read-only). " +
		"Only applies to user-opened shells (e.g. shell-1); for AI-started background commands, use Bash(list_bg/wait_name) instead. " +
		"Terminals with privacy mode enabled or waiting for hidden/password input cannot be read. " +
		"Omit name when only one auxiliary terminal is open (or to list open terminals)."
}

func (t *ReadTerminalTool) Properties() map[string]PropertySchema {
	minLines := 1.0
	maxLines := float64(readTerminalMaxLines)
	minOffset := 0.0
	return map[string]PropertySchema{
		"name": {
			Type:        "string",
			Description: "Name of the user auxiliary terminal to read (e.g. shell-1). Optional if only one terminal is open.",
		},
		"tail_lines": {
			Type:        "integer",
			Description: fmt.Sprintf("Number of recent lines to return (default %d, max %d).", readTerminalDefaultLines, readTerminalMaxLines),
			Minimum:     &minLines,
			Maximum:     &maxLines,
			Default:     readTerminalDefaultLines,
		},
		"offset_from_end": {
			Type:        "integer",
			Description: "Number of lines from the bottom to skip before taking tail_lines, to page upward into earlier scrollback (default 0).",
			Minimum:     &minOffset,
			Default:     0,
		},
	}
}

func (t *ReadTerminalTool) Required() []string { return nil }
func (t *ReadTerminalTool) Parallel() bool     { return true }

type readTerminalArgs struct {
	Name          string `json:"name,omitempty"`
	TailLines     *int   `json:"tail_lines,omitempty"`
	OffsetFromEnd *int   `json:"offset_from_end,omitempty"`
}

func (t *ReadTerminalTool) ExecuteContext(ctx context.Context, args string) (string, error) {
	if t.provider == nil {
		return "", fmt.Errorf("user terminal inspection is not available in this session")
	}
	var a readTerminalArgs
	if strings.TrimSpace(args) != "" {
		if err := json.Unmarshal([]byte(args), &a); err != nil {
			return "", fmt.Errorf("invalid arguments: %w", err)
		}
	}

	sessionID := SessionIDFromCtx(ctx)
	if sessionID == "" {
		return "", fmt.Errorf("no active session to inspect terminals for")
	}

	name := strings.TrimSpace(a.Name)
	if name == "" {
		list := t.provider.ListUserTerminals(sessionID)
		switch len(list) {
		case 0:
			return "No user-opened auxiliary terminals are currently open in this session.", nil
		case 1:
			name = list[0].Name
		default:
			var b strings.Builder
			b.WriteString("Multiple user-opened auxiliary terminals are open; specify `name` to read one:")
			for _, item := range list {
				fmt.Fprintf(&b, "\n- %q", item.Name)
				if item.Dir != "" {
					fmt.Fprintf(&b, " (dir: %s", item.Dir)
					if item.Foreground != "" && item.Foreground != item.Command {
						fmt.Fprintf(&b, ", running: %s", item.Foreground)
					}
					if item.Privacy {
						b.WriteString(", privacy mode)")
					} else if item.EchoOff {
						b.WriteString(", hidden input)")
					} else {
						b.WriteString(")")
					}
				}
			}
			return b.String(), nil
		}
	}

	snap, err := t.provider.ReadUserTerminal(sessionID, name)
	if err != nil {
		return "", err
	}
	if snap == nil {
		return "", fmt.Errorf("terminal %q not found", name)
	}
	if snap.Privacy {
		return fmt.Sprintf("Terminal %q has privacy mode enabled; its output is hidden from the AI. Ask the user to turn off privacy mode or send the relevant output manually.", snap.Name), nil
	}
	if snap.EchoOff {
		return fmt.Sprintf("Terminal %q is currently waiting for hidden/password input (echo disabled); its output is temporarily hidden from the AI.", snap.Name), nil
	}

	tailLines := readTerminalDefaultLines
	if a.TailLines != nil {
		tailLines = *a.TailLines
	}
	if tailLines < 1 {
		tailLines = 1
	}
	if tailLines > readTerminalMaxLines {
		tailLines = readTerminalMaxLines
	}
	offset := 0
	if a.OffsetFromEnd != nil && *a.OffsetFromEnd > 0 {
		offset = *a.OffsetFromEnd
	}

	return formatUserTerminalSnapshot(snap, tailLines, offset), nil
}

func formatUserTerminalSnapshot(snap *UserTerminalSnapshot, tailLines, offsetFromEnd int) string {
	lines := splitTrimmedTerminalLines(snap.Plain)
	total := len(lines)

	var header strings.Builder
	fmt.Fprintf(&header, "Terminal: %s", snap.Name)
	if snap.Dir != "" {
		fmt.Fprintf(&header, " | dir: %s", snap.Dir)
	}
	if snap.Foreground != "" && snap.Foreground != snap.Command {
		fmt.Fprintf(&header, " | running: %s", snap.Foreground)
	} else if !snap.Running {
		header.WriteString(" | status: exited")
	}

	if total == 0 {
		header.WriteString("\n(terminal screen is empty)")
		return header.String()
	}

	end := total - offsetFromEnd
	if end < 0 {
		end = 0
	}
	start := end - tailLines
	if start < 0 {
		start = 0
	}

	if start >= end {
		fmt.Fprintf(&header, " | total lines: %d\n(no lines in requested range: offset_from_end=%d exceeds total lines)", total, offsetFromEnd)
		return header.String()
	}

	body := strings.Join(lines[start:end], "\n")
	truncated := false
	if len(body) > readTerminalMaxChars {
		body = tailByBytesUTF8(body, readTerminalMaxChars)
		truncated = true
	}

	fmt.Fprintf(&header, " | lines %d-%d of %d", start+1, end, total)
	if start > 0 {
		fmt.Fprintf(&header, " (%d earlier lines available via offset_from_end=%d)", start, total-start)
	}
	if truncated {
		header.WriteString(" [truncated to tail]")
	}
	header.WriteString("\n\n")
	header.WriteString(body)
	return header.String()
}

func splitTrimmedTerminalLines(plain string) []string {
	plain = strings.ReplaceAll(plain, "\r\n", "\n")
	raw := strings.Split(plain, "\n")
	for i := range raw {
		raw[i] = strings.TrimRight(raw[i], " \t")
	}
	end := len(raw)
	for end > 0 && raw[end-1] == "" {
		end--
	}
	return raw[:end]
}

func tailByBytesUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	cut := len(s) - maxBytes
	// Advance past any UTF-8 continuation bytes.
	for cut < len(s) && (s[cut]&0xc0) == 0x80 {
		cut++
	}
	if nl := strings.IndexByte(s[cut:], '\n'); nl >= 0 && nl < maxBytes/2 {
		cut += nl + 1
	}
	return s[cut:]
}
