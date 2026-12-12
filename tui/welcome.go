package tui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/monsterxx03/tachi/pkg/strutil"
)

// WelcomeInfo holds static/cached metadata rendered in the cold-start screen
// when the chat history is empty. Populated on startup and refreshed on model
// or thinking-level changes (never touches disk during View()).
type WelcomeInfo struct {
	ProviderInfo  string
	ThinkingLevel string
	WorkDir       string
	GitBranch     string
}

// buildWelcomeInfo snapshots the current working directory and git branch once.
func buildWelcomeInfo(providerInfo, thinkingLevel string) WelcomeInfo {
	cwd, _ := os.Getwd()
	branch := detectGitBranch(cwd)
	return WelcomeInfo{
		ProviderInfo:  providerInfo,
		ThinkingLevel: thinkingLevel,
		WorkDir:       shortenHomePath(cwd),
		GitBranch:     branch,
	}
}

func shortenHomePath(p string) string {
	if p == "" {
		return ""
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return p
	}
	if p == home {
		return "~"
	}
	if strings.HasPrefix(p, home+string(filepath.Separator)) {
		return "~" + p[len(home):]
	}
	return p
}

// detectGitBranch reads .git/HEAD by walking up from dir without spawning git.
func detectGitBranch(dir string) string {
	if dir == "" {
		return ""
	}
	cur := dir
	for range 12 {
		gitPath := filepath.Join(cur, ".git")
		info, err := os.Stat(gitPath)
		if err == nil {
			var headPath string
			if info.IsDir() {
				headPath = filepath.Join(gitPath, "HEAD")
			} else {
				// Worktree / submodule: .git is a file containing "gitdir: <path>"
				if data, rerr := os.ReadFile(gitPath); rerr == nil {
					line := strings.TrimSpace(string(data))
					if target, ok := strings.CutPrefix(line, "gitdir:"); ok {
						target = strings.TrimSpace(target)
						if !filepath.IsAbs(target) {
							target = filepath.Join(cur, target)
						}
						headPath = filepath.Join(target, "HEAD")
					}
				}
			}
			if headPath != "" {
				if data, rerr := os.ReadFile(headPath); rerr == nil {
					line := strings.TrimSpace(string(data))
					if ref, ok := strings.CutPrefix(line, "ref: refs/heads/"); ok {
						return ref
					}
					if len(line) >= 7 {
						return line[:7]
					}
				}
			}
			return ""
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	return ""
}

// renderWelcome renders a clean, minimal welcome view filling exactly width x height.
func renderWelcome(info WelcomeInfo, width, height int) string {
	if width <= 0 || height <= 0 {
		return ""
	}

	// Ultra-compact fallback for tiny terminals.
	if height < 10 || width < 44 {
		line := welcomeBrandStyle.Render("◆ tachi") + "  " + welcomeSubtitleStyle.Render(info.ProviderInfo)
		return padOrClipHeight(lipgloss.PlaceHorizontal(width, lipgloss.Center, line), height)
	}

	boxWidth := min(max(width-8, 44), 76)
	innerW := boxWidth - 6 // border (2) + horizontal padding (4)

	var body strings.Builder

	// Title row
	title := welcomeBrandStyle.Render("◆ tachi") + "  " + welcomeSubtitleStyle.Render("AI Coding Agent")
	body.WriteString(title)
	body.WriteString("\n\n")

	// Session / workspace metadata
	if info.ProviderInfo != "" {
		maxModelW := max(innerW-10, 12)
		thinkSuffix := ""
		if info.ThinkingLevel != "" && info.ThinkingLevel != "default" {
			thinkTag := "think:" + info.ThinkingLevel
			maxModelW = max(maxModelW-len(thinkTag)-2, 10)
			thinkSuffix = "  " + thinkingBadgeStyle.UnsetBackground().Render(thinkTag)
		}
		modelPlain := strutil.TruncateFitted(info.ProviderInfo, maxModelW)
		body.WriteString(welcomeLabelStyle.Render("Model  ") + welcomeValueStyle.Render(modelPlain) + thinkSuffix)
		body.WriteString("\n")
	}
	if info.WorkDir != "" {
		maxDirW := max(innerW-10, 12)
		branchSuffix := ""
		if info.GitBranch != "" {
			branchTag := "⎇ " + info.GitBranch
			maxDirW = max(maxDirW-lipgloss.Width(branchTag)-2, 10)
			branchSuffix = "  " + toolResultOKStyle.Render(branchTag)
		}
		dirPlain := strutil.TruncateFitted(info.WorkDir, maxDirW)
		body.WriteString(welcomeLabelStyle.Render("Dir    ") + welcomeValueStyle.Render(dirPlain) + branchSuffix)
		body.WriteString("\n")
	}

	// Divider inside card
	body.WriteString("\n")
	body.WriteString(dividerRuleStyle.Render(strings.Repeat("─", max(innerW, 10))))
	body.WriteString("\n\n")

	// Quick hints
	hints := []struct{ key, desc string }{
		{"/model", "切换模型"},
		{"/sessions", "历史会话"},
		{"/mcp", "MCP 服务"},
		{"@ / #", "引用文件/会话"},
		{"Ctrl+O", "完整思考视图"},
		{"Ctrl+E", "展开/折叠过程"},
	}

	if innerW >= 54 {
		// Two-column layout
		half := innerW / 2
		for i := 0; i < len(hints); i += 2 {
			left := fmt.Sprintf("%s %s",
				welcomeKeyStyle.Width(10).Render(hints[i].key),
				welcomeSubtitleStyle.Render(hints[i].desc))
			right := ""
			if i+1 < len(hints) {
				right = fmt.Sprintf("%s %s",
					welcomeKeyStyle.Width(10).Render(hints[i+1].key),
					welcomeSubtitleStyle.Render(hints[i+1].desc))
			}
			gap := max(half-lipgloss.Width(left), 2)
			body.WriteString(left + strings.Repeat(" ", gap) + right)
			if i+2 < len(hints) {
				body.WriteString("\n")
			}
		}
	} else {
		for i, h := range hints {
			fmt.Fprintf(&body, "%s %s",
				welcomeKeyStyle.Width(10).Render(h.key),
				welcomeSubtitleStyle.Render(h.desc))
			if i < len(hints)-1 {
				body.WriteString("\n")
			}
		}
	}

	card := welcomeBoxStyle.Width(boxWidth).Render(body.String())
	placed := lipgloss.Place(width, height, lipgloss.Center, lipgloss.Center, card)
	return padOrClipHeight(placed, height)
}

// padOrClipHeight guarantees the returned string has exactly height lines.
func padOrClipHeight(s string, height int) string {
	if height <= 0 {
		return ""
	}
	lines := strings.Split(s, "\n")
	if len(lines) > height {
		return strings.Join(lines[:height], "\n")
	}
	for len(lines) < height {
		lines = append(lines, "")
	}
	return strings.Join(lines, "\n")
}
