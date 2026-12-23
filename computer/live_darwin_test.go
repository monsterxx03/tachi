//go:build darwin && cgo

package computer

import (
	"bytes"
	"image/png"
	"testing"
)

// TestLiveDesktop 读一次这台机器的真实桌面：它是这个包的手工验算工具，不是 CI 的
// 断言 —— 没授权（或没窗口）就跳过，CI 上不会被当成失败。
func TestLiveDesktop(t *testing.T) {
	st := Status()
	t.Logf("status: %+v", st)
	if !st.Ready() {
		t.Skip("accessibility/screen capture not granted on this machine")
	}

	wins, err := Windows()
	if err != nil {
		t.Fatalf("Windows: %v", err)
	}
	t.Logf("windows: %d", len(wins))
	if len(wins) == 0 {
		t.Skip("no on-screen window")
	}
	w := wins[0]
	t.Logf("first: %+v", w)

	var wt *WindowTree
	var chosen Window
	for _, cand := range wins {
		if cand.Layer != 0 {
			continue
		}
		snap, err := SnapshotWindow(cand, TreeOptions{})
		if err != nil {
			continue
		}
		wt, chosen = snap, cand
		t.Logf("tree app=%s pid=%d title=%q nodes=%d truncated=%v", cand.App, cand.PID, wt.Title, wt.Nodes, wt.Truncated)
		if wt.Root != nil {
			t.Logf("root: role=%s title=%q children=%d actions=%v", wt.Root.Role, wt.Root.Title, len(wt.Root.Children), wt.Root.Actions)
		}
		if refs := countRefs(wt.Root); refs > 0 {
			t.Logf("refs: %d", refs)
		}
		break
	}
	if wt == nil {
		t.Skip("no window exposed an accessibility tree")
	}

	img, err := Screenshot(chosen.ID)
	if err != nil {
		t.Fatalf("Screenshot: %v", err)
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(img))
	if err != nil {
		t.Fatalf("screenshot not a png: %v", err)
	}
	t.Logf("screenshot: %d bytes, %dx%d", len(img), cfg.Width, cfg.Height)
}

func countRefs(n *Node) int {
	if n == nil {
		return 0
	}
	c := 0
	if n.Ref != "" {
		c++
	}
	for _, k := range n.Children {
		c += countRefs(k)
	}
	return c
}
