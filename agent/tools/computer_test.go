package tools

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"strings"
	"testing"
	"time"

	"github.com/monsterxx03/tachi/computer"
)

func TestFormatComputerWindowsFilters(t *testing.T) {
	wins := []computer.Window{
		{ID: 1, App: "Notes", Bundle: "com.apple.Notes", Title: "My Note", Layer: 0, OnScreen: true,
			X: 0, Y: 30, Width: 800, Height: 600},
		{ID: 2, App: "1Password", Bundle: "com.1password.1password", Title: "Vault", Layer: 0, OnScreen: true},
		{ID: 3, App: "控制中心", Bundle: "com.apple.controlcenter", Title: "Battery", Layer: 25, OnScreen: true},
		{ID: 4, App: "Hidden", Bundle: "com.example.hidden", Title: "Hidden", Layer: 0, OnScreen: false},
	}
	out := formatComputerWindows(wins, nil)
	if !strings.Contains(out, "window_id=1") || !strings.Contains(out, `"My Note"`) {
		t.Errorf("the standard window is missing:\n%s", out)
	}
	if strings.Contains(out, "1Password") || strings.Contains(out, "Vault") {
		t.Errorf("a red-line app must not appear:\n%s", out)
	}
	if strings.Contains(out, "Battery") || strings.Contains(out, "Hidden") {
		t.Errorf("non-layer-0 / off-screen windows must not be listed:\n%s", out)
	}
	if !strings.Contains(out, "1 other window(s) are not listed") {
		t.Errorf("hidden count missing:\n%s", out)
	}
}

func TestFormatComputerWindowsEmpty(t *testing.T) {
	if got := formatComputerWindows(nil, nil); got != "No application windows are on screen." {
		t.Errorf("empty = %q", got)
	}
}

func TestFormatComputerWindowsRespectsConfiguredDeny(t *testing.T) {
	wins := []computer.Window{
		{ID: 1, App: "Notes", Bundle: "com.apple.Notes", Title: "N", Layer: 0, OnScreen: true},
	}
	if out := formatComputerWindows(wins, []string{"com.apple.Notes"}); strings.Contains(out, "window_id=1") {
		t.Errorf("a configured deny list must drop the window:\n%s", out)
	}
}

func TestFormatComputerTree(t *testing.T) {
	yes := true
	win := computer.Window{ID: 7, App: "Notes", Bundle: "com.apple.Notes", Title: "Doc",
		X: 0, Y: 30, Width: 800, Height: 600}
	wt := &computer.WindowTree{
		Title: "Doc",
		Root: &computer.Node{
			Role: "AXWindow", Subrole: "AXStandardWindow", Title: "Doc", Enabled: &yes,
			Children: []*computer.Node{
				{Role: "AXButton", Title: "Save", Enabled: &yes,
					Actions: []string{"AXPress"},
					Bounds:  &computer.Bounds{X: 10, Y: 40, Width: 60, Height: 24}},
				{Role: "AXTextField", Value: "hello\nworld"},
			},
		},
		Nodes: 3,
	}
	out := formatComputerTree(win, wt)
	for _, want := range []string{
		`Window: Notes — "Doc"`, "window_id=7",
		"Accessibility tree (3 nodes):",
		`AXWindow/AXStandardWindow "Doc"`,
		`  AXButton "Save" @10,40 60x24 actions=[AXPress]`,
		`  AXTextField "hello world"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("tree output missing %q:\n%s", want, out)
		}
	}
}

func TestFormatComputerTreeTruncatedNote(t *testing.T) {
	win := computer.Window{ID: 1, App: "X"}
	wt := &computer.WindowTree{Truncated: true, Nodes: computer.DefaultMaxNodes,
		Root: &computer.Node{Role: "AXWindow"}}
	out := formatComputerTree(win, wt)
	if !strings.Contains(out, "truncated at 400 nodes") {
		t.Errorf("truncation must be said out loud:\n%s", out)
	}
}

func TestOneLine(t *testing.T) {
	if got := oneLine("a\n  b\tc", 100); got != "a b c" {
		t.Errorf("oneLine = %q", got)
	}
	if got := oneLine("abcdef", 3); got != "abc…" {
		t.Errorf("oneLine cut = %q", got)
	}
}

func fptr(v float64) *float64 { return &v }

func TestRunComputerActionValidation(t *testing.T) {
	win := computer.Window{ID: 1, X: 0, Y: 30, Width: 400, Height: 300}
	cases := []computerAction{
		{Type: "click"},
		{Type: "click", Button: "side", X: fptr(1), Y: fptr(1)},
		{Type: "click", Count: 3, X: fptr(1), Y: fptr(1)},
		{Type: "type"},
		{Type: "key"},
		{Type: "scroll"},
		{Type: "drag", X: fptr(1), Y: fptr(1)},
		{Type: "nope"},
	}
	for _, a := range cases {
		if _, err := runComputerAction(context.Background(), win, a, false); err == nil {
			t.Errorf("action %+v: expected an error", a)
		}
	}
}

func TestDownscalePNG(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 4, 4))
	for y := 0; y < 4; y++ {
		for x := 0; x < 4; x++ {
			src.SetRGBA(x, y, color.RGBA{255, 255, 255, 255})
		}
	}
	src.SetRGBA(0, 0, color.RGBA{0, 0, 0, 255}) // 2x2 平均下来 (0,0) 是 3/4 白
	var buf bytes.Buffer
	if err := png.Encode(&buf, src); err != nil {
		t.Fatal(err)
	}
	out, w, h, err := downscalePNG(buf.Bytes(), 2, 2)
	if err != nil || w != 2 || h != 2 {
		t.Fatalf("downscalePNG: %v %dx%d", err, w, h)
	}
	img, err := png.Decode(bytes.NewReader(out))
	if err != nil {
		t.Fatal(err)
	}
	r, _, _, _ := img.At(0, 0).RGBA()
	if v := r >> 8; v < 190 || v > 192 {
		t.Errorf("box average of 3/4 white = %d, want ~191", v)
	}
	r2, _, _, _ := img.At(1, 0).RGBA()
	if r2>>8 != 255 {
		t.Errorf("all-white block = %d, want 255", r2>>8)
	}
	// 尺寸已经等于目标时原样返回。
	same, sw, sh, err := downscalePNG(buf.Bytes(), 4, 4)
	if err != nil || sw != 4 || sh != 4 || !bytes.Equal(same, buf.Bytes()) {
		t.Errorf("no-op downscale should return the original bytes")
	}
}

func TestComputerActRejectsUnknownSnapshotMode(t *testing.T) {
	_, err := (ComputerActTool{}).ExecuteContext(context.Background(),
		`{"window_id":1,"actions":[{"type":"click","x":1,"y":1}],"snapshot":"bogus"}`)
	if err == nil || !strings.Contains(err.Error(), "unknown snapshot mode") {
		t.Fatalf("err = %v, want unknown snapshot mode rejection", err)
	}
}

func TestPressWithoutRefIsRejected(t *testing.T) {
	if _, err := actionClick(computer.Window{ID: 1}, computerAction{Type: "press"}, false); err == nil {
		t.Fatal("press without a ref must be rejected")
	}
}

func TestComputerLaunchAppRejectsEmpty(t *testing.T) {
	if _, err := (ComputerLaunchAppTool{}).ExecuteContext(context.Background(), `{}`); err == nil {
		t.Fatal("empty app must be rejected")
	}
}

func TestWindowMatchesApp(t *testing.T) {
	app := computer.AppInfo{Name: "Alpha_test", Bundle: "com.example.Alpha.testing"}
	if !windowMatchesApp(computer.Window{Bundle: "com.example.Alpha.testing", App: "Alpha_test"}, app) {
		t.Error("bundle id should match")
	}
	if windowMatchesApp(computer.Window{Bundle: "com.example.Beta", App: "Beta"}, app) {
		t.Error("a different bundle must not match")
	}
	nameOnly := computer.AppInfo{Name: "Alpha_test"}
	if !windowMatchesApp(computer.Window{App: "Alpha Test"}, nameOnly) {
		t.Error("name matching should ignore case/space/underscore")
	}
}

func TestSnapshotTreeOutputDiffsAgainstLastSnapshot(t *testing.T) {
	win := computer.Window{ID: 90001, App: "Notes", Bundle: "com.apple.Notes", Title: "Doc", Width: 800, Height: 600}
	wt := func(button string) *computer.WindowTree {
		return &computer.WindowTree{Title: "Doc", Nodes: 3, Root: &computer.Node{
			Role: "AXWindow",
			Children: []*computer.Node{
				{Role: "AXButton", Title: button, Ref: "eabc", Actions: []string{"AXPress"},
					Bounds: &computer.Bounds{X: 10, Y: 40, Width: 60, Height: 24}},
				{Role: "AXStaticText", Title: "body", Ref: "edef"},
			},
		}}
	}

	first := snapshotTreeOutput(win, wt("Save"), false)
	if !strings.Contains(first, "Accessibility tree (3 nodes):") || !strings.Contains(first, `"Save"`) || !strings.Contains(first, `"body"`) {
		t.Fatalf("the first snapshot of a window must be the whole tree:\n%s", first)
	}

	same := snapshotTreeOutput(win, wt("Save"), false)
	if !strings.Contains(same, "No visible change") {
		t.Errorf("an unchanged snapshot must say so instead of resending the tree:\n%s", same)
	}
	if strings.Contains(same, `"body"`) {
		t.Errorf("an unchanged snapshot must not resend nodes:\n%s", same)
	}

	diff := snapshotTreeOutput(win, wt("Delete"), false)
	if !strings.Contains(diff, `+ `) || !strings.Contains(diff, `"Delete"`) {
		t.Errorf("changed line missing from the diff:\n%s", diff)
	}
	if !strings.Contains(diff, `- `) || !strings.Contains(diff, `"Save"`) {
		t.Errorf("removed line missing from the diff:\n%s", diff)
	}
	if strings.Contains(diff, `"body"`) {
		t.Errorf("unchanged node must be omitted from the diff:\n%s", diff)
	}

	full := snapshotTreeOutput(win, wt("Delete"), true)
	if !strings.Contains(full, `"body"`) || strings.Contains(full, "+ ") {
		t.Errorf("full=true must return the whole tree:\n%s", full)
	}
}

func TestSnapshotTreeOutputFallsBackToFullTreeOnBigChange(t *testing.T) {
	win := computer.Window{ID: 90002, App: "Notes"}
	build := func(titles ...string) *computer.WindowTree {
		wt := &computer.WindowTree{Title: "Doc", Nodes: len(titles) + 1, Root: &computer.Node{Role: "AXWindow"}}
		for _, s := range titles {
			wt.Root.Children = append(wt.Root.Children, &computer.Node{Role: "AXButton", Title: s})
		}
		return wt
	}
	snapshotTreeOutput(win, build("a", "b", "c", "d"), false)
	out := snapshotTreeOutput(win, build("w", "x", "y", "z"), false)
	if strings.Contains(out, "+ ") && strings.Contains(out, "- ") {
		t.Errorf("when most of the tree changed it should be sent whole, not as a diff:\n%s", out)
	}
	for _, want := range []string{`"w"`, `"z"`} {
		if !strings.Contains(out, want) {
			t.Errorf("full tree missing %q:\n%s", want, out)
		}
	}
}

func TestDiffComputerTreeLines(t *testing.T) {
	added, removed := diffComputerTreeLines(
		[]string{"a\n", "b\n", "b\n", "c\n"},
		[]string{"a\n", "b\n", "d\n"},
	)
	if len(added) != 1 || added[0] != "d\n" {
		t.Errorf("added = %q", added)
	}
	if len(removed) != 2 || removed[0] != "b\n" || removed[1] != "c\n" {
		t.Errorf("removed = %q", removed)
	}
}

func TestWaitForChangeReturnsWhenTheTreeChanges(t *testing.T) {
	calls := 0
	fp := func(computer.Window) (uint64, error) {
		calls++
		if calls < 3 {
			return 7, nil
		}
		return 8, nil
	}
	out, err := waitForChange(context.Background(), computer.Window{ID: 1}, 2*time.Second, fp)
	if err != nil {
		t.Fatalf("waitForChange: %v", err)
	}
	if !strings.Contains(out, "UI changed") {
		t.Errorf("out = %q, want a change report", out)
	}
}

func TestWaitForChangeTimesOut(t *testing.T) {
	fp := func(computer.Window) (uint64, error) { return 7, nil }
	out, err := waitForChange(context.Background(), computer.Window{ID: 1}, 50*time.Millisecond, fp)
	if err != nil {
		t.Fatalf("waitForChange: %v", err)
	}
	if !strings.Contains(out, "no visible change") {
		t.Errorf("out = %q, want a timeout report", out)
	}
}

func TestWaitForChangeFallsBackWhenItCannotRead(t *testing.T) {
	fp := func(computer.Window) (uint64, error) { return 0, computer.ErrUnsupported }
	out, err := waitForChange(context.Background(), computer.Window{ID: 1}, 50*time.Millisecond, fp)
	if err != nil {
		t.Fatalf("waitForChange: %v", err)
	}
	if !strings.Contains(out, "could not watch") {
		t.Errorf("out = %q, want a fallback notice", out)
	}
}

func makeLumaGrid(val byte) []byte {
	g := make([]byte, computer.VisualGridWidth*computer.VisualGridHeight)
	for i := range g {
		g[i] = val
	}
	return g
}

func TestWaitForWindowChangeDetectsPixelChangeWithStaticTree(t *testing.T) {
	// 画布/游戏场景：辅助功能树指纹一直不变，但窗口像素变了——必须能感知到。
	calls := 0
	probe := func(computer.Window) (windowProbeState, error) {
		calls++
		g := makeLumaGrid(100)
		if calls >= 3 {
			for i := 0; i < computer.VisualMinChangedCells+2; i++ {
				g[50+i] = 180
			}
		}
		return windowProbeState{hasTree: true, treeHash: 42, visual: g}, nil
	}
	out, err := waitForWindowChange(context.Background(), computer.Window{ID: 1}, 2*time.Second, probe)
	if err != nil {
		t.Fatalf("waitForWindowChange: %v", err)
	}
	if !strings.Contains(out, "UI changed") {
		t.Errorf("out = %q, want pixel change detection", out)
	}
}

func TestSettleWithProbeWaitsForPixelAnimationToSettle(t *testing.T) {
	// 模拟动作后画面还在连续刷新（前 3 次像素在变，后 2 次静止）：
	// settleWithProbe 应等到动画停下且连续 2 次静止才返回。
	before := windowProbeState{hasTree: true, treeHash: 1, visual: makeLumaGrid(20)}
	frames := []byte{60, 100, 140, 140, 140}
	idx := 0
	probe := func(computer.Window) (windowProbeState, error) {
		v := frames[len(frames)-1]
		if idx < len(frames) {
			v = frames[idx]
		}
		idx++
		return windowProbeState{hasTree: true, treeHash: 1, visual: makeLumaGrid(v)}, nil
	}
	settleWithProbe(context.Background(), computer.Window{ID: 1}, &before, probe,
		10*time.Millisecond, 200*time.Millisecond, time.Second, 2)
	if idx < 5 {
		t.Errorf("probe called %d times, want >= 5 (wait for animation to finish + 2 quiet ticks)", idx)
	}
}

func TestSettleWithProbeSkipsFirstChangeWaitWhenBeforeAlreadyChanged(t *testing.T) {
	// 快速响应的界面：动作结束瞬间画面就已经和动手前不同了，不需要白等 firstChangeWait，
	// 只要确认 2 次安静采样就立刻返回。
	before := windowProbeState{hasTree: true, treeHash: 1, visual: makeLumaGrid(20)}
	after := windowProbeState{hasTree: true, treeHash: 1, visual: makeLumaGrid(120)}
	probe := func(computer.Window) (windowProbeState, error) { return after, nil }
	start := time.Now()
	settleWithProbe(context.Background(), computer.Window{ID: 1}, &before, probe,
		10*time.Millisecond, 500*time.Millisecond, time.Second, 2)
	if elapsed := time.Since(start); elapsed >= 250*time.Millisecond {
		t.Errorf("elapsed = %v, should not have waited for firstChangeWait when before already changed", elapsed)
	}
}

func TestBackgroundOnlyRefusesForegroundActions(t *testing.T) {
	win := computer.Window{ID: 1, PID: 12345, App: "Notes", Width: 400, Height: 300}
	f := 10.0
	cases := []computerAction{
		{Type: "scroll", Dy: -3, X: &f, Y: &f},
		{Type: "drag", X: &f, Y: &f, X2: &f, Y2: &f},
		{Type: "key", Key: "a"},
		{Type: "paste", Text: "hi"},
		{Type: "activate"},
	}
	for _, a := range cases {
		_, err := runComputerAction(context.Background(), win, a, true)
		if err == nil {
			t.Errorf("action %+v: expected a background-only refusal", a)
			continue
		}
		if !strings.Contains(err.Error(), "background-only") {
			t.Errorf("action %+v: error should name background-only mode, got %v", a, err)
		}
	}
}

func TestBackgroundOnlyTypeRefusalNamesMode(t *testing.T) {
	// 目标不在前台（桩构建 FrontmostPID 恒为 0）→ 后台投递在桩构建上必然失败，应该给出
	// background-only 的拒绝而不是去激活目标。
	win := computer.Window{ID: 1, PID: 12345, App: "Notes", Width: 400, Height: 300}
	_, err := runComputerAction(context.Background(), win, computerAction{Type: "type", Text: "hi"}, true)
	if err == nil || !strings.Contains(err.Error(), "background-only") {
		t.Fatalf("err = %v, want a background-only refusal", err)
	}
}

func TestBackgroundOnlyClickRefusalNamesMode(t *testing.T) {
	// 桩构建里按坐标命中测试返回 ErrUnsupported → 后台按不了 → background-only 直接拒，
	// 而不是回退到前台合成点击。
	win := computer.Window{ID: 1, PID: 12345, App: "Notes", Width: 400, Height: 300}
	x, y := 120.0, 150.0
	_, err := runComputerAction(context.Background(), win, computerAction{Type: "click", X: &x, Y: &y}, true)
	if err == nil || !strings.Contains(err.Error(), "background-only") {
		t.Fatalf("err = %v, want a background-only refusal", err)
	}
}
