//go:build !headless

package main

// The launcher's way into 「电脑模式」: a keyword row above the app matches, and ⌘↩ from anywhere
// in the box. Both call the same entry (LauncherService.Computer), so the two gestures cannot end
// up doing different things.
//
// The rules:
//
//   - the keyword is the FIRST token, alone or followed by whitespace: 电脑 / 电脑模式 / computer /
//     dm. Typing 电脑管家 to find that app stays an app search — a prefix match on the bytes would
//     steal the word out from under the app row the reader was aiming at.
//   - whatever follows the keyword is the first sentence: 「电脑 帮我找信号 2」 enters the mode and
//     sends 「帮我找信号 2」 in the same breath. ⌘↩ with no keyword treats the whole box as that
//     sentence (empty box = just enter the mode).
//   - every entry starts a NEW conversation (a normal session, not Quick: the reader can find it
//     in the sidebar afterwards). The window's current conversation is never reused, and
//     「切换会话自动退出电脑模式」 stays true because the new session is the one the window opens.
//   - the two grants are checked here exactly as the main window's button checks them. Missing
//     grants are named in the row and in the hint bar; Enter jumps to the first missing page in
//     System Settings, the same jump the settings card offers.
//   - already in Computer Mode: the row says so, and Enter only hides the panel to show the bar —
//     a second entry never discards the running mode or opens a second session.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode"

	"github.com/monsterxx03/tachi/computer"
)

// launcherKindComputer marks the Computer Mode row — see LauncherItem.Kind.
const launcherKindComputer = "computer"

// launcherComputerKeywords are the first tokens that ask for Computer Mode. ASCII spellings match
// case-insensitively (the token is lowercased before the check).
var launcherComputerKeywords = map[string]bool{
	"电脑":       true,
	"电脑模式":     true,
	"computer": true,
	"dm":       true,
}

// launcherComputerQuery splits a launcher query into (keyword, rest). ok=false means "not a
// Computer Mode query": the query goes on being an application search.
func launcherComputerQuery(raw string) (text string, ok bool) {
	q := strings.TrimSpace(raw)
	if q == "" {
		return "", false
	}
	// The first whitespace separates the keyword from the sentence. Bytes are fine as the split
	// point: whitespace is ASCII, and the keyword itself is matched on the whole token.
	end := strings.IndexFunc(q, unicode.IsSpace)
	token := q
	if end >= 0 {
		token = q[:end]
	}
	if !launcherComputerKeywords[strings.ToLower(token)] {
		return "", false
	}
	if end < 0 {
		return "", true
	}
	return strings.TrimSpace(q[end:]), true
}

// launcherComputerItem builds the row for a Computer Mode query from the machine's state (passed
// in, so launcher_computer_test.go can pin every combination without real TCC grants).
func launcherComputerItem(text string, mode, available bool, perms computer.Permissions) (LauncherItem, bool) {
	if !available {
		return LauncherItem{}, false
	}
	if mode {
		return LauncherItem{Kind: launcherKindComputer, Name: "正在电脑模式", Detail: "⏎ 回到浮条", Verb: "回到浮条"}, true
	}
	if !perms.Ready() {
		return LauncherItem{
			Kind:   launcherKindComputer,
			Name:   "进入电脑模式",
			Detail: "⏎ 去系统设置",
			Verb:   "去系统设置",
			Notice: "需要先授权" + quotedComputerGrants(missingComputerGrants(perms)),
		}, true
	}
	name := "进入电脑模式"
	if text != "" {
		name += "并说：" + text
	}
	return LauncherItem{Kind: launcherKindComputer, Name: name, Detail: "⏎ 进入", Verb: "进入"}, true
}

// computerRow is what list() prepends for a Computer Mode query. No desk (a launcher not wired to
// the process yet) offers no row: an entry that can only fail is worse than no entry.
func (l *launcher) computerRow(query string) (LauncherItem, bool) {
	text, ok := launcherComputerQuery(query)
	if !ok || l.desk == nil {
		return LauncherItem{}, false
	}
	return launcherComputerItem(text, computer.CurrentState().Mode, computer.Available(), computer.Status())
}

// enterComputerMode is the one entry both launcher gestures call.
//
// The order matters: the session and its agent exist BEFORE the mode binds to it (a mode whose
// session cannot start a turn would have the bar up and refuse every line typed into it), and the
// panel hides only after the entry succeeded — a failure has to stay visible in the hint row.
// The first sentence goes through submitComputerBarMessage so it takes the same path as anything
// typed into the bar afterwards (a paused/lingering state is resumed first, a new turn starts).
func (l *launcher) enterComputerMode(query string) EnterComputerModeResultVO {
	d := l.desk
	if d == nil {
		return EnterComputerModeResultVO{Message: "启动器还没有连上 Tachi"}
	}
	if computer.CurrentState().Mode {
		if d.refreshComputerBar != nil {
			d.refreshComputerBar()
		}
		l.hide()
		return EnterComputerModeResultVO{OK: true}
	}
	if !computer.Available() {
		return EnterComputerModeResultVO{Message: "当前设备不支持电脑模式（仅 macOS 桌面端可用）"}
	}
	if perms := computer.Status(); !perms.Ready() {
		// Jump to the FIRST missing grant, one page at a time: System Settings has one pane per
		// grant, and the next attempt names the other one.
		kind := computer.Accessibility
		if perms.Accessibility {
			kind = computer.ScreenCapture
		}
		l.hide()
		if err := openPermissionSettings(kind.SettingsURL()); err != nil {
			return EnterComputerModeResultVO{
				Message:              err.Error(),
				MissingAccessibility: !perms.Accessibility,
				MissingScreenCapture: !perms.ScreenCapture,
			}
		}
		return EnterComputerModeResultVO{
			Message:              missingComputerGrantsMessage(perms),
			MissingAccessibility: !perms.Accessibility,
			MissingScreenCapture: !perms.ScreenCapture,
		}
	}

	text := strings.TrimSpace(query)
	if rest, ok := launcherComputerQuery(query); ok {
		text = rest
	}
	sid, err := l.newComputerModeSession()
	if err != nil {
		return EnterComputerModeResultVO{Message: err.Error()}
	}
	// The main window opens on it (so after leaving the mode the reader lands on what the
	// assistant just did). Then the mode binds to it.
	d.openSession(sid)
	d.enterComputerMode(sid)
	l.hide()
	if text != "" {
		if res := d.submitComputerBarMessage(text); res != "sent" && res != "queued" && res != "corrected" {
			return EnterComputerModeResultVO{Message: res}
		}
	}
	return EnterComputerModeResultVO{OK: true}
}

// newComputerModeSession starts the fresh conversation a launcher-entered Computer Mode runs in:
// an ordinary session (sidebar-visible, NOT Quick) in the launcher's workspace, prepared so its
// first turn can start at once.
func (l *launcher) newComputerModeSession() (string, error) {
	d := l.desk
	cfg := d.config()
	if cfg == nil {
		return "", errors.New("还没有可用的配置，先在主窗口的设置里填好模型")
	}
	wd, err := launcherWorkspace(d, "电脑模式")
	if err != nil {
		return "", err
	}
	sm := d.newSessionManager()
	if sm == nil {
		return "", errors.New("打不开会话目录")
	}
	sess, err := sm.New(cfg.DefaultProviderName(), wd)
	if err != nil {
		return "", fmt.Errorf("新建会话失败：%v", err)
	}
	if _, err := d.prepareSession(context.Background(), sess.ID); err != nil {
		return "", fmt.Errorf("这个会话没能准备好：%v", err)
	}
	d.setSessionState(sess.ID, AgentState{Status: StatusIdle, Label: "空闲", Detail: "电脑模式"})
	d.emitSessionsChanged(sess.ID)
	return sess.ID, nil
}
