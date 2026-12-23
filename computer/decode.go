package computer

import (
	"encoding/json"
	"fmt"
)

// decodeWindows 把 C 侧写出的 JSON 解成结构体。空数组也要回一个非 nil 的切片：
// 「这台机器上一个窗口都没有」和「读不出来」在返回值里必须是两件事。
func decodeWindows(raw string) ([]Window, error) {
	var w []Window
	if err := json.Unmarshal([]byte(raw), &w); err != nil {
		return nil, fmt.Errorf("computer: decode windows: %w", err)
	}
	if w == nil {
		w = []Window{}
	}
	return w, nil
}

// decodeTree 同 decodeWindows：pid 是调用方给的（C 侧的窗口表里没有它，一个 app 的
// 全部窗口都属于那一个 pid）。
func decodeTree(raw string, pid int32) (*Tree, error) {
	var t Tree
	if err := json.Unmarshal([]byte(raw), &t); err != nil {
		return nil, fmt.Errorf("computer: decode tree: %w", err)
	}
	t.PID = pid
	if t.Windows == nil {
		t.Windows = []*WindowTree{}
	}
	return &t, nil
}
