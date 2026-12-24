package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/monsterxx03/tachi/computer"
)

// ComputerLaunchAppTool finds an installed application by an approximate name and launches it.
type ComputerLaunchAppTool struct {
	DenyApps []string
	// BackgroundOnly opens the app with `open -g` (does not steal focus) and moves its new
	// window onto the virtual desktop when available (config computer.background_only).
	BackgroundOnly bool
}

func (t ComputerLaunchAppTool) Name() string { return ToolNameComputerLaunchApp }
func (t ComputerLaunchAppTool) Description() string {
	return "Find and launch an installed application on this Mac (macOS desktop). " +
		"'app' may be an approximate name: case, spaces, underscores and dots are ignored, substrings and in-order subsequences match, and the bundle id is searched too (e.g. \"alpha test\" finds Alpha_test, \"gc\" finds Google Chrome). " +
		"Red-line apps (Tachi itself, password managers, System Settings, …) are refused. " +
		"If several apps match equally, nothing is launched and the candidates are listed so you can be more specific. " +
		"The app is brought to the front normally; in background-only mode (computer.background_only) it is opened in the background and its new window is moved onto Tachi's virtual desktop (the screen the computer-view panel shows, not the user's screen) when that is available. " +
		"Returns the matched app and the window_id(s) of its window once one appears — ready for ComputerSnapshot / ComputerAct."
}
func (t ComputerLaunchAppTool) Properties() map[string]PropertySchema {
	return map[string]PropertySchema{
		"app": {
			Type:        "string",
			Description: "Application name or bundle id — approximate is fine, e.g. 'alpha test' or '备忘录'",
		},
	}
}
func (t ComputerLaunchAppTool) Required() []string { return []string{"app"} }
func (t ComputerLaunchAppTool) Parallel() bool     { return false }

func (t ComputerLaunchAppTool) ExecuteContext(ctx context.Context, args string) (string, error) {
	var in struct {
		App string `json:"app"`
	}
	if strings.TrimSpace(args) == "" {
		return "", errors.New("app is required")
	}
	if err := json.Unmarshal([]byte(args), &in); err != nil {
		return "", fmt.Errorf("invalid arguments: %w", err)
	}
	q := strings.TrimSpace(in.App)
	if q == "" {
		return "", errors.New("app is required")
	}
	apps, err := computer.InstalledApps()
	if err != nil {
		return "", err
	}
	ranked := computer.RankApps(apps, q)
	if len(ranked) == 0 {
		var names []string
		for i, a := range apps {
			if i >= 12 {
				break
			}
			names = append(names, a.Name)
		}
		return "", fmt.Errorf("no installed application matches %q. Installed apps include: %s", q, strings.Join(names, ", "))
	}
	if len(ranked) > 1 && ranked[1].Score == ranked[0].Score {
		var cs []string
		for i, a := range ranked {
			if i >= 4 {
				break
			}
			cs = append(cs, fmt.Sprintf("%s (%s)", a.Name, a.Bundle))
		}
		return "", fmt.Errorf("%q matches several applications equally: %s — call again with a more specific name", q, strings.Join(cs, "; "))
	}
	top := ranked[0]
	if reason, denied := computer.Denied(t.DenyApps, top.Name, top.Bundle); denied {
		return "", fmt.Errorf("%s (%s) is on the red-line deny list (%s): it cannot be launched or operated. Only the user can change that list in config",
			top.Name, top.Bundle, reason)
	}
	// 后台模式（computer.background_only）：把应用起在虚拟桌面上（与右侧「电脑画面」面板同一块
	// 屏），不占用户的屏幕。系统不支持虚拟屏时退化成原来的后台启动（留在用户当前屏幕上）。
	// 只搬这次新出现的窗口——应用本来就开着、已有窗口在用户屏上的，不动。
	useVirtual := false
	existing := map[uint32]bool{}
	backgroundOnly := computer.LiveBackgroundMode(t.BackgroundOnly)
	if backgroundOnly {
		if all, werr := computer.Windows(); werr == nil {
			for _, w := range all {
				if w.Layer == 0 && w.OnScreen && windowMatchesApp(w, top.AppInfo) {
					existing[w.ID] = true
				}
			}
		}
		if computer.VirtualDisplayAvailable() {
			if _, verr := computer.StartVirtualDisplay(); verr == nil {
				useVirtual = true
			}
		}
	}
	if err := computer.LaunchApp(top.AppInfo, backgroundOnly); err != nil {
		return "", err
	}
	// 等窗口出现（最多 3 秒）：新起或被带到前台的 app 都应有一个 layer 0 窗口。
	deadline := time.Now().Add(3 * time.Second)
	var wins []computer.Window
	for {
		all, werr := computer.Windows()
		if werr == nil {
			for _, w := range all {
				if w.Layer == 0 && w.OnScreen && windowMatchesApp(w, top.AppInfo) {
					wins = append(wins, w)
				}
			}
		}
		if len(wins) > 0 || time.Now().After(deadline) {
			break
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(150 * time.Millisecond):
		}
	}
	if len(wins) == 0 {
		return fmt.Sprintf("Launched %q (%s), but no on-screen window has appeared yet — call ComputerListWindows once a window shows up.", top.Name, top.Bundle), nil
	}
	// 新窗口搬到虚拟桌面上；后面的 bounds 用搬完的位置，模型算点击坐标才对得上。
	moved := map[uint32]computer.Bounds{}
	var moveErrs []string
	if useVirtual {
		for _, w := range wins {
			if existing[w.ID] {
				continue
			}
			b, merr := computer.MoveWindowToVirtualDisplay(w)
			if merr != nil {
				moveErrs = append(moveErrs, fmt.Sprintf("window_id=%d: %v", w.ID, merr))
				continue
			}
			moved[w.ID] = b
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Launched %q (%s). Windows on screen:\n", top.Name, top.Bundle)
	for i, w := range wins {
		if i >= 6 {
			break
		}
		x, y, ww, wh := w.X, w.Y, w.Width, w.Height
		if mb, ok := moved[w.ID]; ok {
			x, y, ww, wh = mb.X, mb.Y, mb.Width, mb.Height
		}
		fmt.Fprintf(&b, "  window_id=%d  title=%q  bounds=%d,%d %dx%d\n", w.ID, oneLine(w.Title, 50), int(x), int(y), int(ww), int(wh))
	}
	if len(moved) > 0 {
		b.WriteString("Moved onto Tachi's virtual desktop (the same screen the computer-view panel shows; bounds are in that screen's coordinates).\n")
	}
	for _, me := range moveErrs {
		fmt.Fprintf(&b, "Could not move %s onto the virtual desktop: %s\n", me, "it stays on the current screen")
	}
	b.WriteString("Use ComputerSnapshot or ComputerAct with one of those window_ids.")
	return b.String(), nil
}

// windowMatchesApp ties a window-server window back to the launched bundle: by bundle id when
// both have one (the usual case), else by the shared punctuation-insensitive compaction.
func windowMatchesApp(w computer.Window, app computer.AppInfo) bool {
	if app.Bundle != "" && w.Bundle != "" {
		return w.Bundle == app.Bundle
	}
	na, nw := computer.CompactAppName(app.Name), computer.CompactAppName(w.App)
	if na == "" || nw == "" {
		return false
	}
	return na == nw || strings.Contains(na, nw) || strings.Contains(nw, na)
}
