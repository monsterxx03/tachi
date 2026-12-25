//go:build !headless

package main

import (
	"context"

	"github.com/monsterxx03/tachi/computer"
	"github.com/monsterxx03/tachi/pkg/logger"
)

// installComputerPauseHotkey binds the global pause/resume toggle key once the app is up,
// mirroring installComputerStopHotkey so Cmd+Alt+, works both inside Computer Mode and during
// regular-chat computer actions without leaking to the frontmost app.
func (d *desktopApp) installComputerPauseHotkey() {
	hotkey := computerPauseHotkey()
	if hotkey == "" || demoEnabled() || d.app == nil {
		return
	}
	err := d.app.GlobalShortcut.Register(hotkey, func() {
		d.blurComputerBar()
		computer.TogglePause("你按了暂停")
	})
	if err != nil {
		logger.New("desktop").Warn(context.Background(),
			"desktop: computer-use pause hotkey is unavailable — the bar's 暂停/继续 button still works",
			"hotkey", hotkey, "error", err)
	}
}
