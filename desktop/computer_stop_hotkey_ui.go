//go:build !headless

package main

import (
	"context"

	"github.com/monsterxx03/tachi/computer"
	"github.com/monsterxx03/tachi/pkg/logger"
)

// installComputerStopHotkey binds the emergency stop key, once the app is up (same reason as
// installWindowHotkey: a shortcut bound before the app runs is only queued, so a key owned by
// someone else would not come back as an error here). A failure is only a warning — the bar's
// 停止 button is the other way to stop.
func (d *desktopApp) installComputerStopHotkey() {
	hotkey := computerStopHotkey()
	if hotkey == "" || demoEnabled() {
		return
	}
	err := d.app.GlobalShortcut.Register(hotkey, func() { computer.Stop() })
	if err != nil {
		logger.New("desktop").Warn(context.Background(),
			"desktop: computer-use stop hotkey is unavailable — the bar's 停止 button still works",
			"hotkey", hotkey, "error", err)
	}
}
