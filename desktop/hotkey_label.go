package main

import "strings"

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
