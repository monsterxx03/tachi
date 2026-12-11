package main

import (
	"os"
	"testing"

	"github.com/monsterxx03/tachi/config"
)

// The key comes from three places, and one of the answers is "no key at all": a global shortcut
// takes the combination from every other application, so switching it off has to be possible
// without deleting the file. An empty string in desktop_ui.json is that answer and must not fall
// back to the default.
func TestWindowHotkey(t *testing.T) {
	config.SetBaseDir(t.TempDir())
	t.Cleanup(func() { config.SetBaseDir("") })
	t.Setenv(windowHotkeyEnv, "")

	if got := windowHotkey(); got != defaultWindowHotkey {
		t.Errorf("nothing chosen: %q, want the default %q", got, defaultWindowHotkey)
	}

	write := func(body string) {
		t.Helper()
		if err := os.WriteFile(uiStatePath(), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	write(`{"windowHotkey":"Cmd+Shift+K"}`)
	if got := windowHotkey(); got != "Cmd+Shift+K" {
		t.Errorf("a chosen key: %q, want Cmd+Shift+K", got)
	}

	write(`{"windowHotkey":""}`)
	if got := windowHotkey(); got != "" {
		t.Errorf("an empty stored key: %q, want none", got)
	}

	t.Setenv(windowHotkeyEnv, "Ctrl+Alt+W")
	if got := windowHotkey(); got != "Ctrl+Alt+W" {
		t.Errorf("the environment's key: %q, want Ctrl+Alt+W", got)
	}
}

// The tray label spells the key the way a Mac menu does; what is registered and stored stays in
// Wails' own spelling.
func TestHotkeyLabel(t *testing.T) {
	cases := map[string]string{
		"Cmd+Ctrl+T":  "⌘⌃T",
		"Cmd+Space":   "⌘空格",
		"Ctrl+Alt+W":  "⌃⌥W",
		"Cmd+Shift+K": "⌘⇧K",
		"F5":          "F5",
	}
	for hotkey, want := range cases {
		if got := hotkeyLabel(hotkey); got != want {
			t.Errorf("hotkeyLabel(%q) = %q, want %q", hotkey, got, want)
		}
	}
}
