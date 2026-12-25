package main

import (
	"os"
	"strings"
)

// 电脑操作的全局暂停/继续切换快捷键：默认 Cmd+Alt+,（逗号=暂停，与急停 Cmd+Alt+. 句号紧邻成对，
// 避开 Chrome 等浏览器的 ⌘⌥P 系统打印快捷键）。
const (
	defaultComputerPauseHotkey = "Cmd+Alt+,"
	computerPauseHotkeyEnv     = "TACHI_COMPUTER_PAUSE_HOTKEY"
)

func computerPauseHotkey() string {
	if fromEnv := strings.TrimSpace(os.Getenv(computerPauseHotkeyEnv)); fromEnv != "" {
		return fromEnv
	}
	return defaultComputerPauseHotkey
}

// computerPauseHotkeyLabel is what the bar shows on its pause/resume tooltip (⌘⌥,).
func computerPauseHotkeyLabel() string { return hotkeyLabel(computerPauseHotkey()) }
