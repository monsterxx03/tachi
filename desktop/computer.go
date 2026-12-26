package main

import (
	"fmt"
	"strings"

	"github.com/monsterxx03/tachi/computer"
)

// ComputerStatusVO is what the settings page's 电脑操作 card draws: whether this build
// can do it at all, and the two system grants as they stand right now.
type ComputerStatusVO struct {
	Supported     bool `json:"supported"`
	Accessibility bool `json:"accessibility"`
	ScreenCapture bool `json:"screenCapture"`
}

// GetComputerStatus reads the two TCC grants. Reading never prompts (see computer.Permissions),
// so opening the settings page cannot ask for anything on its own — the card says what is
// missing and offers the jump; the user does the granting.
func (s *AgentService) GetComputerStatus() ComputerStatusVO {
	st := computer.Status()
	return ComputerStatusVO{
		Supported:     computer.Available(),
		Accessibility: st.Accessibility,
		ScreenCapture: st.ScreenCapture,
	}
}

// OpenComputerPermission opens System Settings at the page of one of the two grants — the
// 「前往系统设置」 button on the card. kind is computer.Accessibility or computer.ScreenCapture.
func (s *AgentService) OpenComputerPermission(kind string) error {
	k := computer.Kind(kind)
	url := k.SettingsURL()
	if url == "" {
		return fmt.Errorf("未知的权限：%q", kind)
	}
	return openPermissionSettings(url)
}

// missingComputerGrants names the system grants a Computer Mode entry still lacks, in the order
// the permission card lists them (accessibility, then screen capture).
func missingComputerGrants(p computer.Permissions) []string {
	var names []string
	if !p.Accessibility {
		names = append(names, "辅助功能")
	}
	if !p.ScreenCapture {
		names = append(names, "屏幕录制")
	}
	return names
}

// quotedComputerGrants writes those names the way the reader sees them: 「辅助功能」和「屏幕录制」.
func quotedComputerGrants(names []string) string {
	quoted := make([]string, len(names))
	for i, n := range names {
		quoted[i] = "「" + n + "」"
	}
	return strings.Join(quoted, "和")
}

// missingComputerGrantsMessage builds the refusal sentence for an entry that lacks grants:
// 「进入电脑模式前，需要先授权「辅助功能」和「屏幕录制」」.
func missingComputerGrantsMessage(p computer.Permissions) string {
	names := missingComputerGrants(p)
	if len(names) == 0 {
		return ""
	}
	return "进入电脑模式前，需要先授权" + quotedComputerGrants(names)
}
