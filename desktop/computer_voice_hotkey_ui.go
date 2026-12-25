//go:build !headless

package main

import (
	"context"

	"github.com/monsterxx03/tachi/pkg/logger"
)

// enableComputerVoiceHotkey registers Cmd+Shift+M globally while Computer Mode is active,
// so the user can trigger voice input (and steer an ongoing computer operation) even while
// Tachi's main window is minimised and another app is frontmost.
func (d *desktopApp) enableComputerVoiceHotkey() {
	hotkey := computerVoiceHotkey()
	if hotkey == "" || demoEnabled() || d.app == nil || !d.voiceInputAvailable() {
		return
	}
	d.computerVoiceHotkeyMu.Lock()
	defer d.computerVoiceHotkeyMu.Unlock()
	if d.computerVoiceHotkeyOn {
		return
	}
	err := d.app.GlobalShortcut.Register(hotkey, func() {
		if err := d.toggleComputerBarVoice(); err != nil {
			d.voiceNotice(err.Error())
		}
	})
	if err != nil {
		logger.New("desktop").Warn(context.Background(),
			"desktop: computer-mode voice hotkey is unavailable — the bar's mic button still works",
			"hotkey", hotkey, "error", err)
		return
	}
	d.computerVoiceHotkeyOn = true
}

// disableComputerVoiceHotkey unregisters the global Cmd+Shift+M shortcut when leaving
// Computer Mode (or shutting down), returning the key to other apps and main-window keydown.
func (d *desktopApp) disableComputerVoiceHotkey() {
	hotkey := computerVoiceHotkey()
	if hotkey == "" || d.app == nil {
		return
	}
	d.computerVoiceHotkeyMu.Lock()
	defer d.computerVoiceHotkeyMu.Unlock()
	if !d.computerVoiceHotkeyOn {
		return
	}
	_ = d.app.GlobalShortcut.Unregister(hotkey)
	d.computerVoiceHotkeyOn = false
}
