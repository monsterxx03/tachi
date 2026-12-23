package computer

import (
	"fmt"
	"strings"
)

// keyCodes maps the key names a call may use to macOS virtual key codes (ANSI layout).
// 名称之外的东西（比如 "f5"）不认——名单就是契约，报错里能列出它。
var keyCodes = map[string]uint16{
	"return": 36, "enter": 36, "tab": 48, "space": 49, "delete": 51, "backspace": 51,
	"escape": 53, "esc": 53, "forwarddelete": 117,
	"left": 123, "right": 124, "down": 125, "up": 126,
	"home": 115, "end": 119, "pageup": 116, "pagedown": 121,
	"a": 0, "s": 1, "d": 2, "f": 3, "h": 4, "g": 5, "z": 6, "x": 7, "c": 8, "v": 9,
	"b": 11, "q": 12, "w": 13, "e": 14, "r": 15, "y": 16, "t": 17,
	"1": 18, "2": 19, "3": 20, "4": 21, "6": 22, "5": 23, "=": 24, "9": 25, "7": 26,
	"-": 27, "8": 28, "0": 29, "]": 30, "o": 31, "u": 32, "[": 33, "i": 34, "p": 35,
	"l": 37, "j": 38, "'": 39, "k": 40, ";": 41, "\\": 42, ",": 43, "/": 44, "n": 45,
	"m": 46, ".": 47, "`": 50,
}

// modifierFlags maps modifier names to CGEventFlags bits.
var modifierFlags = map[string]uint64{
	"cmd": 1 << 20, "command": 1 << 20,
	"shift": 1 << 17,
	"alt":   1 << 19, "option": 1 << 19,
	"ctrl": 1 << 18, "control": 1 << 18,
}

// PressKey sends one key press with optional modifiers ("cmd", "shift", "alt", "ctrl").
//
// key 是 keyCodes 里的名字（return / tab / escape / 方向键 / 字母数字 / 常见标点）；
// 修饰键组合出快捷键，比如 PressKey("a", []string{"cmd"}) 是 ⌘A。
func PressKey(key string, modifiers []string) error {
	name := strings.ToLower(strings.TrimSpace(key))
	code, ok := keyCodes[name]
	if !ok {
		return fmt.Errorf("unknown key %q (want a key name like return, tab, escape, up/down/left/right, space, delete, a-z, 0-9 or , . / ; ' [ ] - = `)", key)
	}
	var flags uint64
	for _, m := range modifiers {
		f, ok := modifierFlags[strings.ToLower(strings.TrimSpace(m))]
		if !ok {
			return fmt.Errorf("unknown modifier %q (want cmd, shift, alt or ctrl)", m)
		}
		flags |= f
	}
	return nativePressKey(code, flags)
}
