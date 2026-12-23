package main

import (
	"fmt"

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
