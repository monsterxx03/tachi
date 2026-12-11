//go:build !headless

package main

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/monsterxx03/tachi/pkg/logger"
)

// The system-wide key that brings the main window back.
//
// ⌘W only HIDES the window (main.go's WindowClosing hook), so the process goes on running with
// nothing on screen, and the ways back are the tray, the Dock, a notification and a second launch.
// This is the one that is a KEY — and it has to be a GLOBAL key: a hidden window belongs to an app
// that is not frontmost, so nothing the app itself listens for can be pressed.
//
// A global key is taken from every other application, which is why the default is ⌘⌃T rather than
// ⌘T (new tab in every browser, terminal and editor), and why it can be switched off:
// desktop_ui.json's `windowHotkey` — absent = the default, "" = off — or TACHI_WINDOW_HOTKEY for one
// run. What was bound is written into the tray's 「打开主窗口」, which is also where a key that could
// not be bound is said out loud: the log of a login-item launch is not something a reader sees.
const (
	defaultWindowHotkey = "Cmd+Ctrl+T"
	windowHotkeyEnv     = "TACHI_WINDOW_HOTKEY"
)

// hotkeySymbols spells the modifiers the way a Mac menu does. Wails' own spelling ("Cmd+Ctrl+T") is
// what gets registered and stored; only the label is translated.
var hotkeySymbols = map[string]string{
	"cmd":     "⌘",
	"command": "⌘",
	"ctrl":    "⌃",
	"control": "⌃",
	"option":  "⌥",
	"alt":     "⌥",
	"shift":   "⇧",
	"space":   "空格",
}

// windowHotkey is the shortcut this run will try to bind, or "" for none.
func windowHotkey() string {
	if fromEnv := strings.TrimSpace(os.Getenv(windowHotkeyEnv)); fromEnv != "" {
		return fromEnv
	}
	// A pointer, so that "never chosen" (the default) and "switched off" (an empty string) stay two
	// different answers in a file that is edited by hand.
	if stored := loadUIState().WindowHotkey; stored != nil {
		return strings.TrimSpace(*stored)
	}
	return defaultWindowHotkey
}

// hotkeyLabel renders an accelerator for a menu (⌘⌃T).
func hotkeyLabel(hotkey string) string {
	parts := strings.Split(hotkey, "+")
	for i, part := range parts {
		if symbol, ok := hotkeySymbols[strings.ToLower(strings.TrimSpace(part))]; ok {
			parts[i] = symbol
		}
	}
	return strings.Join(parts, "")
}

// installWindowHotkey binds the key, once the app is up.
//
// It is registered from ApplicationStarted rather than from main's setup because Wails only QUEUES
// a shortcut registered before the app runs and binds it later: a key the system or another
// application already owns would then not come back as an error here — it would go to the app's
// error handler, which this never sees, and the tray would keep saying nothing.
func (d *desktopApp) installWindowHotkey() {
	hotkey := windowHotkey()
	if hotkey == "" || demoEnabled() {
		// A scripted run must never take a system-wide key that belongs to the reader — the same
		// rule the launcher's own key follows.
		return
	}

	err := d.app.GlobalShortcut.Register(hotkey, func() { d.revealWindow() })
	if err != nil {
		logger.New("desktop").Warn(context.Background(),
			"desktop: the key that reopens the window is unavailable — the tray's 「打开主窗口」 is the way in",
			"hotkey", hotkey, "err", err.Error())
	}
	if d.trayReveal == nil {
		return
	}
	if err != nil {
		d.trayReveal.SetLabel(fmt.Sprintf("打开主窗口（%s 不可用）", hotkeyLabel(hotkey)))
		return
	}
	d.trayReveal.SetLabel("打开主窗口 " + hotkeyLabel(hotkey))
}
