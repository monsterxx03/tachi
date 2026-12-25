//go:build darwin && cgo

package computer

import (
	"bytes"
	"image/jpeg"
	"image/png"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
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

	t0 := time.Now()
	img, err := Screenshot(chosen.ID)
	if err != nil {
		t.Fatalf("Screenshot: %v", err)
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(img))
	if err != nil {
		t.Fatalf("screenshot not a png: %v", err)
	}
	t.Logf("screenshot PNG: %d bytes, %dx%d (%v)", len(img), cfg.Width, cfg.Height, time.Since(t0).Round(time.Millisecond))

	if DisplayCaptureAvailable() && chosen.Width > 0 && chosen.Height > 0 {
		t1 := time.Now()
		jimg, jerr := ScreenshotJPEG(chosen.ID, int(math.Round(chosen.Width)), int(math.Round(chosen.Height)), 75)
		if jerr != nil {
			t.Fatalf("ScreenshotJPEG: %v", jerr)
		}
		jcfg, jcerr := jpeg.DecodeConfig(bytes.NewReader(jimg))
		if jcerr != nil {
			t.Fatalf("ScreenshotJPEG not a jpeg: %v", jcerr)
		}
		t.Logf("screenshot JPEG (SCK): %d bytes, %dx%d (%v)", len(jimg), jcfg.Width, jcfg.Height, time.Since(t1).Round(time.Millisecond))
	}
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

// TestLiveVirtualDisplay 手工验算「虚拟显示器 + 窗口搬运」：建一块虚拟屏、把一个真实窗口
// 搬上去、再搬回来、销毁。它会短暂改显示器布局、会挪动你正在用的一个窗口，所以必须显式开：
//
//	TACHI_LIVE_VIRTUAL_DISPLAY=1 go test -run TestLiveVirtualDisplay -v ./computer
//
// 默认跳过——`go test ./computer` 不该打断你正在用的电脑。
func TestLiveVirtualDisplay(t *testing.T) {
	if os.Getenv("TACHI_LIVE_VIRTUAL_DISPLAY") != "1" {
		t.Skip("set TACHI_LIVE_VIRTUAL_DISPLAY=1 to run the live virtual-display check")
	}
	if !Status().Ready() {
		t.Skip("accessibility/screen capture not granted on this machine")
	}
	if !VirtualDisplayAvailable() {
		t.Skip("virtual display is not available on this macOS")
	}

	vd, err := StartVirtualDisplay()
	if err != nil {
		t.Fatalf("StartVirtualDisplay: %v", err)
	}
	defer func() { _ = vd.Close() }()
	t.Logf("virtual display id=%d bounds=%+v", vd.ID(), vd.Bounds())
	b := vd.Bounds()
	if b.Width != VirtualDisplayWidth || b.Height != VirtualDisplayHeight {
		t.Errorf("virtual display bounds = %+v, want %dx%d", b, VirtualDisplayWidth, VirtualDisplayHeight)
	}
	if same, serr := StartVirtualDisplay(); serr != nil || same != vd {
		t.Errorf("a second StartVirtualDisplay must hand back the same shared display, got %v err=%v", same, serr)
	}

	// 采集这块虚拟屏：来几帧 JPEG，尺寸就是请求的 960×540。
	if !DisplayCaptureAvailable() {
		t.Log("display capture is not available on this macOS — skipping the capture half")
	} else {
		cap, err := StartDisplayCapture(vd.ID(), CaptureOptions{})
		if err != nil {
			t.Fatalf("StartDisplayCapture: %v", err)
		}
		start := time.Now()
		var first []byte
		for first == nil {
			select {
			case frame, ok := <-cap.Frames():
				if !ok {
					t.Fatalf("capture closed before delivering a frame")
				}
				first = frame
			case <-time.After(3 * time.Second):
				t.Fatalf("no frame within 3s")
			}
		}
		cfg, err := jpeg.DecodeConfig(bytes.NewReader(first))
		if err != nil {
			t.Fatalf("frame is not a readable JPEG: %v", err)
		}
		t.Logf("capture: first frame %d bytes %dx%d after %s", len(first), cfg.Width, cfg.Height, time.Since(start))
		if cfg.Width != defaultCaptureWidth || cfg.Height != defaultCaptureHeight {
			t.Errorf("capture size = %dx%d, want %dx%d", cfg.Width, cfg.Height, defaultCaptureWidth, defaultCaptureHeight)
		}
		_ = cap.Close()
	}

	// 搬一个真实窗口过去再搬回来。挑最小的那个标准窗口，尽量不打扰。
	wins, err := Windows()
	if err != nil {
		t.Fatalf("Windows: %v", err)
	}
	var target *Window
	for i := range wins {
		w := &wins[i]
		if w.Layer != 0 || !w.OnScreen || w.Width < 200 || w.Height < 150 || w.App == "Tachi" {
			continue
		}
		if target == nil || w.Width*w.Height < target.Width*target.Height {
			target = w
		}
	}
	if target == nil {
		t.Skip("no suitable window to move")
	}
	origX, origY, origW, origH := target.X, target.Y, target.Width, target.Height
	// 窗口比虚拟屏还大时先缩小再搬：否则系统会把标题栏夹在菜单栏下，位置落不准。
	const margin = 60
	w, h := origW, origH
	if w > b.Width-2*margin {
		w = b.Width - 2*margin
	}
	if h > b.Height-2*margin {
		h = b.Height - 2*margin
	}
	tx, ty := b.X+margin, b.Y+margin
	fresh := func() *Window {
		ws, _ := Windows()
		for i := range ws {
			if ws[i].ID == target.ID {
				return &ws[i]
			}
		}
		return nil
	}
	restore := func() {
		// 先搬回原显示器，再改回原大小：在虚拟屏上改回大尺寸会被夹。
		if cur := fresh(); cur != nil {
			_ = MoveWindow(*cur, origX, origY)
			_ = ResizeWindow(*cur, origW, origH)
		}
	}
	defer restore()
	if w != origW || h != origH {
		if err := ResizeWindow(*target, w, h); err != nil {
			t.Fatalf("ResizeWindow: %v", err)
		}
	}
	t.Logf("moving %s window id=%d from %.0f,%.0f %.0fx%.0f to %.0f,%.0f %.0fx%.0f",
		target.App, target.ID, origX, origY, origW, origH, tx, ty, w, h)
	cur := fresh()
	if cur == nil {
		t.Fatalf("window disappeared")
	}
	if err := MoveWindow(*cur, tx, ty); err != nil {
		t.Fatalf("MoveWindow: %v", err)
	}
	waitWindowAt(t, target.ID, tx, ty)
	restore()
	waitWindowAt(t, target.ID, origX, origY)

	if !vd.Alive() {
		t.Errorf("a freshly started virtual display should report Alive")
	}
	if err := vd.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if got := vd.Bounds(); got.Width != 0 {
		t.Errorf("the display should be gone after Close, bounds=%+v", got)
	}
	if vd.Alive() {
		t.Errorf("a closed virtual display should not report Alive")
	}

	// 陈旧句柄恢复：进程以为手里还有一块、系统那块却已经不在了（睡眠唤醒 / 显示器重排），
	// 再 Start 应该把它当陈旧的丢掉重建，而不是报「已有一块」。
	vd3, err := StartVirtualDisplay()
	if err != nil {
		t.Fatalf("StartVirtualDisplay (recovery setup): %v", err)
	}
	nativeVirtualDisplayStop() // 模拟系统把屏收走：底层对象释放，Go 侧还记着 vd3
	if vd3.Alive() {
		t.Errorf("a display the system dropped should not report Alive")
	}
	vd4, err := StartVirtualDisplay()
	if err != nil {
		t.Fatalf("StartVirtualDisplay over a stale handle: %v", err)
	}
	if !vd4.Alive() {
		t.Errorf("the replacement virtual display should report Alive")
	}
	_ = vd4.Close()
}

// waitWindowAt 轮询窗口列表直到窗口回到 (x, y)。AX 设置位置后窗口服务器的窗口列表要过
// 几十毫秒才跟上（实测 ~20ms），所以不能设置完立刻断言。
func waitWindowAt(t *testing.T, id uint32, x, y float64) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	var last *Window
	for {
		wins, err := Windows()
		if err == nil {
			for i := range wins {
				if wins[i].ID == id {
					last = &wins[i]
					break
				}
			}
		}
		if last != nil && math.Abs(last.X-x) <= 3 && math.Abs(last.Y-y) <= 3 {
			return
		}
		if time.Now().After(deadline) {
			t.Errorf("window %d did not land at %.0f,%.0f (last: %+v)", id, x, y, last)
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestLiveBackgroundInput 手工验算两条后台直控路径：按坐标的辅助功能命中测试＋AXPress，
// 以及把键盘事件直接投给目标进程。它会后台启动 TextEdit 开一个临时文件（不切前台），
// 所以必须显式开：
//
//	TACHI_LIVE_BACKGROUND_INPUT=1 go test -run TestLiveBackgroundInput -v ./computer
func TestLiveBackgroundInput(t *testing.T) {
	if os.Getenv("TACHI_LIVE_BACKGROUND_INPUT") != "1" {
		t.Skip("set TACHI_LIVE_BACKGROUND_INPUT=1 to run the live background-input check")
	}
	if !Status().Accessibility {
		t.Skip("accessibility is not granted on this machine")
	}
	// 不想动用户自己的 TextEdit 窗口：已经开着就跳过。
	if wins, err := Windows(); err == nil {
		for _, w := range wins {
			if w.Bundle == "com.apple.TextEdit" {
				t.Skip("TextEdit is already running — not touching the user's windows")
			}
		}
	}

	doc := filepath.Join(t.TempDir(), "tachi-live-bg.txt")
	if err := os.WriteFile(doc, []byte("live background input\n"), 0o644); err != nil {
		t.Fatalf("write temp doc: %v", err)
	}
	before := map[uint32]bool{}
	if wins, err := Windows(); err == nil {
		for _, w := range wins {
			before[w.ID] = true
		}
	}
	if err := exec.Command("open", "-g", "-a", "TextEdit", doc).Run(); err != nil {
		t.Skipf("could not launch TextEdit in the background: %v", err)
	}
	var win *Window
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		if wins, err := Windows(); err == nil {
			for i := range wins {
				if wins[i].Bundle == "com.apple.TextEdit" && wins[i].Layer == 0 && wins[i].OnScreen && !before[wins[i].ID] {
					win = &wins[i]
					break
				}
			}
		}
		if win != nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if win == nil {
		t.Skip("TextEdit window never appeared")
	}
	pid := win.PID
	t.Cleanup(func() {
		if p, err := os.FindProcess(int(pid)); err == nil {
			_ = p.Kill()
		}
	})
	// 等窗口开窗动画结束，再按 id 重新取一次 bounds（动画中的 CG 矩形有偏移）。
	time.Sleep(700 * time.Millisecond)
	if wins, err := Windows(); err == nil {
		for i := range wins {
			if wins[i].ID == win.ID {
				win = &wins[i]
			}
		}
	}

	// 1) 键盘事件直接投进进程（TextEdit 的文档区是焦点）——先打字再点按钮，因为按到某个
	//    会弹面板的按钮之后焦点窗口就变成那个面板了。
	const marker = "bg-输入-ok"
	if err := PostTextToWindow(*win, marker); err != nil {
		t.Fatalf("PostTextToWindow: %v", err)
	}
	time.Sleep(400 * time.Millisecond)
	wt2, err := SnapshotWindow(*win, TreeOptions{})
	if err != nil {
		t.Fatalf("SnapshotWindow after typing: %v", err)
	}
	found := false
	var walk2 func(*Node)
	walk2 = func(n *Node) {
		if n == nil || found {
			return
		}
		if strings.Contains(n.Value, marker) {
			found = true
			return
		}
		for _, c := range n.Children {
			walk2(c)
		}
	}
	walk2(wt2.Root)
	if !found {
		t.Errorf("the posted text %q did not show up in TextEdit's tree", marker)
	}

	// 2) 按坐标命中一个可 AXPress 的控件并按下去。
	wt, err := SnapshotWindow(*win, TreeOptions{})
	if err != nil {
		t.Fatalf("SnapshotWindow: %v", err)
	}
	var btn *Node
	var walk func(*Node)
	walk = func(n *Node) {
		if n == nil || btn != nil {
			return
		}
		if n.Bounds != nil && n.Bounds.Width > 0 && n.Bounds.Height > 0 {
			for _, act := range n.Actions {
				if act == "AXPress" {
					btn = n
					break
				}
			}
		}
		for _, c := range n.Children {
			walk(c)
		}
	}
	walk(wt.Root)
	if btn == nil {
		t.Skip("TextEdit exposed no pressable control to probe")
	}
	cx := btn.Bounds.X + btn.Bounds.Width/2
	cy := btn.Bounds.Y + btn.Bounds.Height/2
	label, err := PressElementAtPoint(*win, cx, cy)
	if err != nil {
		t.Fatalf("PressElementAtPoint at %.0f,%.0f: %v", cx, cy, err)
	}
	t.Logf("PressElementAtPoint at %.0f,%.0f -> %s", cx, cy, label)

}
