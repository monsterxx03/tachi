package main

import (
	"os"
	"strings"
)

// 全局急停键：电脑操作进行中一按立刻停手（computer.Stop）。
//
// 固定在 Cmd+Alt+. 而不是做成设置项：急停键是肌肉记忆，不该让用户在慌乱中现找；重绑定
// 留到以后需要时再说，TACHI_COMPUTER_STOP_HOTKEY 只给测试/临时换键用。
const (
	defaultComputerStopHotkey = "Cmd+Alt+."
	computerStopHotkeyEnv     = "TACHI_COMPUTER_STOP_HOTKEY"
)

func computerStopHotkey() string {
	if fromEnv := strings.TrimSpace(os.Getenv(computerStopHotkeyEnv)); fromEnv != "" {
		return fromEnv
	}
	return defaultComputerStopHotkey
}

// computerStopHotkeyLabel is what the bar prints next to its buttons (⌘⌥.).
func computerStopHotkeyLabel() string { return hotkeyLabel(computerStopHotkey()) }
