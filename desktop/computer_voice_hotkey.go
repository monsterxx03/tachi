package main

import (
	"os"
	"strings"
)

// 电脑模式下的全局语音快捷键：默认和主窗口保持一致（Cmd+Shift+M）。
// 进入电脑模式时注册为系统级快捷键（主窗口已最小化也能按），退出电脑模式立刻注销，
// 不在常规使用时抢占其他软件的 Cmd+Shift+M。
const (
	defaultComputerVoiceHotkey = "Cmd+Shift+M"
	computerVoiceHotkeyEnv     = "TACHI_COMPUTER_VOICE_HOTKEY"
)

func computerVoiceHotkey() string {
	if fromEnv := strings.TrimSpace(os.Getenv(computerVoiceHotkeyEnv)); fromEnv != "" {
		return fromEnv
	}
	return defaultComputerVoiceHotkey
}

// computerVoiceHotkeyLabel is what the bar prints on its voice button tooltip (⌘⇧M).
func computerVoiceHotkeyLabel() string { return hotkeyLabel(computerVoiceHotkey()) }
