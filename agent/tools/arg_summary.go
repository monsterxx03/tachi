package tools

import (
	"encoding/json"
	"fmt"
	"github.com/monsterxx03/tachi/pkg/strutil"
	"path"
	"sort"
	"strings"
)

// ToolArgsSummary extracts the key argument from a tool call's JSON args
// and returns a human-readable string. No truncation — callers apply
// their own length limits as needed.
//
// Returns the raw args JSON string if parsing fails.
func ToolArgsSummary(name, argsJSON string) string {
	var args map[string]any
	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
		return argsJSON
	}

	switch name {
	case ToolNameRead:
		if p, ok := args["path"].(string); ok {
			offset, hasOffset := toInt(args["offset"])
			limit, hasLimit := toInt(args["limit"])
			if hasOffset && offset > 0 {
				if hasLimit && limit > 0 {
					return fmt.Sprintf("%s L%d+%d", p, offset, limit)
				}
				return fmt.Sprintf("%s L%d", p, offset)
			}
			if hasLimit && limit > 0 {
				return fmt.Sprintf("%s +%d", p, limit)
			}
			return p
		}
	case ToolNameWrite, ToolNameEdit:
		if p, ok := args["path"].(string); ok {
			return p
		}
	case ToolNameGlob, ToolNameGrep:
		if p, ok := args["pattern"].(string); ok {
			return p
		}
	case ToolNameBash:
		if cmd, ok := args["command"].(string); ok {
			if bg, ok := args["background"].(bool); ok && bg {
				if name, ok := args["bg_name"].(string); ok && name != "" {
					return fmt.Sprintf("[bg:%s] %s", name, cmd)
				}
				return "[bg] " + cmd
			}
			return cmd
		}
	case ToolNameWebSearch:
		if q, ok := args["query"].(string); ok {
			return q
		}
	case ToolNameWebFetch:
		if u, ok := args["url"].(string); ok {
			return u
		}
	case ToolNameSubAgent:
		if prompt, ok := args["prompt"].(string); ok {
			if branch, ok := args["worktree_branch"].(string); ok && branch != "" {
				return fmt.Sprintf("[%s] %s", branch, prompt)
			}
			return prompt
		}
	case ToolNameSkill:
		if op, ok := args["operation"].(string); ok {
			if n, ok := args["name"].(string); ok {
				return op + " " + n
			}
			return op
		}
	case ToolNameMCPSearchTools:
		if q, ok := args["query"].(string); ok {
			return q
		}
	case ToolNameSendFile:
		if p, ok := args["path"].(string); ok {
			return p
		}
	case ToolNameNotifyUser:
		if m, ok := args["message"].(string); ok {
			return m
		}
	case ToolNameSavePlan:
		if t, ok := args["title"].(string); ok && strings.TrimSpace(t) != "" {
			return strings.TrimSpace(t)
		}
	case ToolNameBrowserOpen:
		if u, ok := args["url"].(string); ok && u != "" {
			if nt, _ := args["new_tab"].(bool); nt {
				return "[新标签] " + u
			}
			return u
		}
	case ToolNameBrowserSnapshot:
		return browserSnapshotSummary(args)
	case ToolNameBrowserAct:
		if s := browserActSummary(args); s != "" {
			return s
		}
	case ToolNameBrowserWait:
		if s := browserWaitSummary(args); s != "" {
			return s
		}
	case ToolNameBrowserEval:
		if script, ok := args["script"].(string); ok && strings.TrimSpace(script) != "" {
			return strutil.TruncateFitted(strutil.FirstLine(strings.TrimSpace(script)), 60)
		}
	case ToolNameBrowserTabs:
		action, _ := args["action"].(string)
		if action == "" {
			action = "list"
		}
		if id, _ := args["tab_id"].(string); id != "" {
			return action + " " + id
		}
		return action
	case ToolNameReadTerminal:
		name, _ := args["name"].(string)
		if name == "" {
			name = "list"
		}
		if n, ok := toInt(args["tail_lines"]); ok && n > 0 {
			return fmt.Sprintf("%s (tail %d)", name, n)
		}
		return name
	case ToolNameComputerListWindows:
		return "list"
	case ToolNameComputerSnapshot:
		mode, _ := args["mode"].(string)
		if mode == "" {
			mode = "tree"
		}
		if id, ok := toInt(args["window_id"]); ok && id > 0 {
			return fmt.Sprintf("window %d (%s)", id, mode)
		}
		return mode
	case ToolNameComputerLaunchApp:
		if app, ok := args["app"].(string); ok && app != "" {
			return oneLine(strings.TrimSpace(app), 40)
		}
		return ""
	case ToolNameComputerHandoff:
		if p, ok := args["prompt"].(string); ok && p != "" {
			return strutil.TruncateFitted(strutil.FirstLine(p), 60)
		}
		return ""
	case ToolNameComputerAct:
		if acts, ok := args["actions"].([]any); ok && len(acts) > 0 {
			if first, ok := acts[0].(map[string]any); ok {
				if t, ok := first["type"].(string); ok && t != "" {
					return fmt.Sprintf("%s ×%d", t, len(acts))
				}
			}
			return fmt.Sprintf("%d actions", len(acts))
		}
		return ""
	}
	// Fallback: format all top-level arguments for unknown tools.
	return formatFullArgs(args)
}

// ToolArgsTitle builds a concise title for tool call display (e.g. Zed's ACP
// tool card). Uses base filename for paths and truncates long strings.
func ToolArgsTitle(name, argsJSON string) string {
	var args map[string]any
	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
		return name
	}

	switch name {
	case ToolNameRead, ToolNameWrite, ToolNameEdit:
		if p, ok := args["path"].(string); ok {
			return path.Base(p)
		}
	case ToolNameGlob, ToolNameGrep:
		if p, ok := args["pattern"].(string); ok {
			return TruncateForTitle(p, 50)
		}
	case ToolNameBash:
		if cmd, ok := args["command"].(string); ok {
			if bg, ok := args["background"].(bool); ok && bg {
				if name, ok := args["bg_name"].(string); ok && name != "" {
					return TruncateForTitle(fmt.Sprintf("[bg:%s] %s", name, cmd), 60)
				}
				return TruncateForTitle("[bg] "+cmd, 60)
			}
			return TruncateForTitle(cmd, 60)
		}
	case ToolNameWebSearch:
		if q, ok := args["query"].(string); ok {
			return TruncateForTitle(q, 50)
		}
	case ToolNameWebFetch:
		if u, ok := args["url"].(string); ok {
			return TruncateForTitle(u, 50)
		}
	case ToolNameSubAgent:
		if prompt, ok := args["prompt"].(string); ok {
			return TruncateForTitle(prompt, 50)
		}
	case ToolNameSkill:
		if op, ok := args["operation"].(string); ok {
			if n, ok := args["name"].(string); ok {
				return fmt.Sprintf("%s %s", op, n)
			}
			return op
		}
	case ToolNameMCPSearchTools:
		if q, ok := args["query"].(string); ok {
			return TruncateForTitle(q, 50)
		}
	case ToolNameSendFile:
		if p, ok := args["path"].(string); ok {
			return path.Base(p)
		}
	case ToolNameNotifyUser:
		if m, ok := args["message"].(string); ok {
			return TruncateForTitle(m, 50)
		}
	case ToolNameBrowserOpen, ToolNameBrowserSnapshot, ToolNameBrowserAct, ToolNameBrowserWait, ToolNameBrowserTabs, ToolNameBrowserEval, ToolNameReadTerminal,
		ToolNameComputerListWindows, ToolNameComputerSnapshot, ToolNameComputerAct, ToolNameComputerHandoff, ToolNameComputerLaunchApp:
		if s := ToolArgsSummary(name, argsJSON); s != "" {
			return TruncateForTitle(s, 60)
		}
	}
	// Fallback: use the first key=value pair from the args.
	return formatFullArgsTitle(args)
}

// TruncateForTitle truncates s to maxLen runes, taking only the first line
// and appending "…" if truncated.
func TruncateForTitle(s string, maxLen int) string {
	return strutil.TruncateFitted(strutil.FirstLine(s), maxLen)
}

// toInt converts an any value to int. Accepts float64 (JSON number),
// int, and int64.
func toInt(v any) (int, bool) {
	switch n := v.(type) {
	case float64:
		return int(n), true
	case int:
		return n, true
	case int64:
		return int(n), true
	}
	return 0, false
}

// formatFullArgs formats all top-level args as "key1=value1, key2=value2".
// Values are converted to strings and truncated. Returns empty string if no args.
func formatFullArgs(args map[string]any) string {
	if len(args) == 0 {
		return ""
	}
	var parts []string
	for k, v := range args {
		s := strutil.TruncateFitted(fmt.Sprint(v), 40)
		parts = append(parts, k+"="+s)
	}
	// Sort for deterministic output.
	sort.Strings(parts)
	return strings.Join(parts, ", ")
}

// formatFullArgsTitle returns a short title from the first arg key-value pair.
func formatFullArgsTitle(args map[string]any) string {
	for k, v := range args {
		s := fmt.Sprint(v)
		return TruncateForTitle(k+": "+s, 50)
	}
	return ""
}

func browserSnapshotSummary(args map[string]any) string {
	mode, _ := args["mode"].(string)
	if mode == "" {
		mode = "tree"
	}
	parts := []string{mode}
	if ref, _ := args["ref"].(string); ref != "" {
		parts = append(parts, ref)
	}
	if fp, _ := args["full_page"].(bool); fp && mode == "screenshot" {
		parts = append(parts, "(full)")
	}
	if marks, _ := args["marks"].(bool); marks && mode == "screenshot" {
		parts = append(parts, "(marks)")
	}
	if fo, _ := args["failed_only"].(bool); fo && mode == "network" {
		parts = append(parts, "(failed)")
	}
	if q, _ := args["query"].(string); strings.TrimSpace(q) != "" {
		parts = append(parts, fmt.Sprintf("%q", q))
	}
	if detail, _ := args["detail"].(string); detail != "" && detail != "standard" {
		parts = append(parts, "("+detail+")")
	}
	return strings.Join(parts, " ")
}

func browserActSummary(args map[string]any) string {
	raw, ok := args["actions"].([]any)
	if !ok || len(raw) == 0 {
		return ""
	}
	var parts []string
	for i, item := range raw {
		if i >= 4 {
			parts = append(parts, fmt.Sprintf("+%d", len(raw)-i))
			break
		}
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		typ, _ := m["type"].(string)
		if typ == "" {
			continue
		}
		ref, _ := m["ref"].(string)
		switch typ {
		case "type":
			txt, _ := m["text"].(string)
			txt = strutil.TruncateFitted(txt, 24)
			if ref != "" {
				parts = append(parts, fmt.Sprintf("type %s %q", ref, txt))
			} else {
				parts = append(parts, fmt.Sprintf("type %q", txt))
			}
		case "press":
			key, _ := m["key"].(string)
			if mods, ok := m["modifiers"].([]any); ok && len(mods) > 0 {
				var ms []string
				for _, mv := range mods {
					if s, ok := mv.(string); ok && s != "" {
						ms = append(ms, s)
					}
				}
				if len(ms) > 0 {
					key = strings.Join(ms, "+") + "+" + key
				}
			}
			parts = append(parts, "press "+key)
		case "scroll":
			if ref != "" {
				parts = append(parts, "scroll "+ref)
			} else if dir, _ := m["direction"].(string); dir != "" {
				parts = append(parts, "scroll "+dir)
			} else {
				parts = append(parts, "scroll")
			}
		case "select":
			opt, _ := m["label"].(string)
			if opt == "" {
				opt, _ = m["value"].(string)
			}
			if ref != "" && opt != "" {
				parts = append(parts, fmt.Sprintf("select %s %q", ref, strutil.TruncateFitted(opt, 24)))
			} else if ref != "" {
				parts = append(parts, "select "+ref)
			} else {
				parts = append(parts, "select")
			}
		case "dialog":
			if acc, _ := m["accept"].(bool); acc {
				parts = append(parts, "dialog accept")
			} else {
				parts = append(parts, "dialog dismiss")
			}
		default:
			if ref != "" {
				parts = append(parts, typ+" "+ref)
			} else {
				parts = append(parts, typ)
			}
		}
	}
	return strings.Join(parts, ", ")
}

func browserWaitSummary(args map[string]any) string {
	if handoff, _ := args["handoff"].(bool); handoff {
		if p, _ := args["prompt"].(string); strings.TrimSpace(p) != "" {
			return fmt.Sprintf("等待人工接管：%q", strutil.TruncateFitted(strings.TrimSpace(p), 40))
		}
		return "等待人工接管"
	}
	var parts []string
	if txt, _ := args["text"].(string); strings.TrimSpace(txt) != "" {
		if gone, _ := args["gone"].(bool); gone {
			parts = append(parts, fmt.Sprintf("等待消失 %q", strutil.TruncateFitted(txt, 30)))
		} else {
			parts = append(parts, fmt.Sprintf("等待 %q", strutil.TruncateFitted(txt, 30)))
		}
	}
	if u, _ := args["url"].(string); strings.TrimSpace(u) != "" {
		parts = append(parts, fmt.Sprintf("URL 含 %q", strutil.TruncateFitted(u, 30)))
	}
	if sel, _ := args["selector"].(string); strings.TrimSpace(sel) != "" {
		if gone, _ := args["gone"].(bool); gone {
			parts = append(parts, fmt.Sprintf("等待元素消失 %q", strutil.TruncateFitted(sel, 30)))
		} else {
			parts = append(parts, fmt.Sprintf("等待元素 %q", strutil.TruncateFitted(sel, 30)))
		}
	}
	if quiet, _ := args["quiet"].(bool); quiet {
		parts = append(parts, "等待网络空闲")
	}
	return strings.Join(parts, " · ")
}
