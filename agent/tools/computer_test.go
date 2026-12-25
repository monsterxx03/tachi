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

func TestFormatComputerWindowsMarksFrontmostAndTopmost(t *testing.T) {
	wins := []computer.Window{
		{ID: 10, App: "Ghostty", Bundle: "com.mitchellh.ghostty", Title: "~/repos/tachi", PID: 100, Layer: 0, OnScreen: true},
		{ID: 20, App: "Chrome", Bundle: "com.google.Chrome", Title: "Docs", PID: 200, Layer: 0, OnScreen: true},
		{ID: 21, App: "Chrome", Bundle: "com.google.Chrome", Title: "Other", PID: 200, Layer: 0, OnScreen: true},
	}

	// Matching frontmost PID marks only the topmost window of that app.
	outFront := formatComputerWindowsWithFrontmost(wins, nil, 200)
	if !strings.Contains(outFront, "ordered front-to-back") {
		t.Errorf("expected front-to-back ordering note:\n%s", outFront)
	}
	if !strings.Contains(outFront, `window_id=20  app="Chrome"  bundle=com.google.Chrome  title="Docs"  pid=200  bounds=0,0 0x0  [frontmost]`) {
		t.Errorf("expected window 20 marked [frontmost]:\n%s", outFront)
	}
	if strings.Contains(outFront, `title="Other"  pid=200  bounds=0,0 0x0  [frontmost]`) {
		t.Errorf("only the first window of the frontmost app should be marked:\n%s", outFront)
	}
	if strings.Contains(outFront, "[topmost]") {
		t.Errorf("should not emit [topmost] when [frontmost] matched:\n%s", outFront)
	}

	// When the frontmost process has no listed layer-0 window (e.g. floating bar has focus),
	// mark the first listed window in z-order as [topmost].
	outTop := formatComputerWindowsWithFrontmost(wins, nil, 999)
	if !strings.Contains(outTop, `window_id=10  app="Ghostty"  bundle=com.mitchellh.ghostty  title="~/repos/tachi"  pid=100  bounds=0,0 0x0  [topmost]`) {
		t.Errorf("expected window 10 marked [topmost]:\n%s", outTop)
	}
	if strings.Contains(outTop, "[frontmost]") {
		t.Errorf("unexpected [frontmost] when PID did not match:\n%s", outTop)
	}
}

func TestClampAndFormatFixedWait(t *testing.T) {
	if actual, clamped := clampFixedWait(0); actual != 0.3 || clamped {
		t.Errorf("zero wait = (%v, %v), want (0.3, false)", actual, clamped)
	}
	if actual, clamped := clampFixedWait(4.5); actual != 4.5 || clamped {
		t.Errorf("normal wait = (%v, %v), want (4.5, false)", actual, clamped)
	}
	if got := formatFixedWaitResult(4.5, 4.5, false); got != "waited 4.5s" {
		t.Errorf("unclamped msg = %q", got)
	}
	actual, clamped := clampFixedWait(25)
	if actual != 10 || !clamped {
		t.Fatalf("over-cap wait = (%v, %v), want (10, true)", actual, clamped)
	}
	got := formatFixedWaitResult(25, actual, clamped)
	for _, want := range []string{"waited 10.0s", "capped from 25.0s", "until_change=true", "30s"} {
		if !strings.Contains(got, want) {
			t.Errorf("clamped wait msg %q missing %q", got, want)
		}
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
		if _, _, err := runComputerAction(context.Background(), win, a, false, nil); err == nil {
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
	if _, _, err := actionClick(computer.Window{ID: 1}, computerAction{Type: "press"}, false, nil); err == nil {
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
	progress := settleWithProbe(context.Background(), computer.Window{ID: 1}, &before, probe,
		10*time.Millisecond, 200*time.Millisecond, time.Second, 2)
	if progress != uiProgressChanged {
		t.Errorf("progress = %v, want uiProgressChanged", progress)
	}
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
	progress := settleWithProbe(context.Background(), computer.Window{ID: 1}, &before, probe,
		10*time.Millisecond, 500*time.Millisecond, time.Second, 2)
	if progress != uiProgressChanged {
		t.Errorf("progress = %v, want uiProgressChanged", progress)
	}
	if elapsed := time.Since(start); elapsed >= 250*time.Millisecond {
		t.Errorf("elapsed = %v, should not have waited for firstChangeWait when before already changed", elapsed)
	}
}

func TestSettleWithProbeReportsUnchangedWhenNoTransition(t *testing.T) {
	before := windowProbeState{hasTree: true, treeHash: 1, visual: makeLumaGrid(50)}
	probe := func(computer.Window) (windowProbeState, error) { return before, nil }
	progress := settleWithProbe(context.Background(), computer.Window{ID: 1}, &before, probe,
		10*time.Millisecond, 40*time.Millisecond, 200*time.Millisecond, 2)
	if progress != uiProgressUnchanged {
		t.Errorf("progress = %v, want uiProgressUnchanged", progress)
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
		_, _, err := runComputerAction(context.Background(), win, a, true, nil)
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
	_, _, err := runComputerAction(context.Background(), win, computerAction{Type: "type", Text: "hi"}, true, nil)
	if err == nil || !strings.Contains(err.Error(), "background-only") {
		t.Fatalf("err = %v, want a background-only refusal", err)
	}
}

func TestBackgroundOnlyClickRefusalNamesMode(t *testing.T) {
	// 桩构建里按坐标命中测试返回 ErrUnsupported → 后台按不了 → background-only 直接拒，
	// 而不是回退到前台合成点击。
	win := computer.Window{ID: 1, PID: 12345, App: "Notes", Width: 400, Height: 300}
	x, y := 120.0, 150.0
	_, _, err := runComputerAction(context.Background(), win, computerAction{Type: "click", X: &x, Y: &y}, true, nil)
	if err == nil || !strings.Contains(err.Error(), "background-only") {
		t.Fatalf("err = %v, want a background-only refusal", err)
	}
}

func TestScreenshotTargetSizeCapsAtInlineEdge(t *testing.T) {
	if w, h := screenshotTargetSize(1200, 800); w != 1200 || h != 800 {
		t.Errorf("normal window = %dx%d, want 1200x800", w, h)
	}
	w, h := screenshotTargetSize(1920, 1080)
	if w != 1568 || h != 882 {
		t.Errorf("large window = %dx%d, want 1568x882", w, h)
	}
}

func TestScreenPointToImagePixelAndCrosshairAnnotation(t *testing.T) {
	win := computer.Window{ID: 1, X: 100, Y: 50, Width: 200, Height: 100}
	ix, iy, ok := screenPointToImagePixel(win, 200, 100, 150, 75)
	if !ok || ix != 50 || iy != 25 {
		t.Fatalf("1:1 map = (%d,%d,%v), want (50,25,true)", ix, iy, ok)
	}
	// 缩放到一半分辨率时，坐标也应等比映射。
	ix2, iy2, ok2 := screenPointToImagePixel(win, 100, 50, 150, 75)
	if !ok2 || ix2 != 25 || iy2 != 13 {
		t.Fatalf("scaled map = (%d,%d,%v), want (25,13,true)", ix2, iy2, ok2)
	}
	if _, _, outOK := screenPointToImagePixel(win, 200, 100, 50, 75); outOK {
		t.Error("point outside window must return ok=false")
	}

	// 画红十字到纯白图上，验证中心和外圈变成了高饱和红色。
	src := image.NewRGBA(image.Rect(0, 0, 100, 100))
	for y := 0; y < 100; y++ {
		for x := 0; x < 100; x++ {
			src.SetRGBA(x, y, color.RGBA{255, 255, 255, 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, src); err != nil {
		t.Fatal(err)
	}
	marked, mw, mh, err := annotateScreenshotCrosshair(buf.Bytes(), 50, 50)
	if err != nil || mw != 100 || mh != 100 {
		t.Fatalf("annotateScreenshotCrosshair: %v %dx%d", err, mw, mh)
	}
	decoded, _, err := image.Decode(bytes.NewReader(marked))
	if err != nil {
		t.Fatalf("decode marked jpeg: %v", err)
	}
	r, g, b, _ := decoded.At(50, 50).RGBA()
	if r>>8 < 180 || g>>8 > 100 || b>>8 > 100 {
		t.Errorf("center pixel = (%d,%d,%d), want bright red", r>>8, g>>8, b>>8)
	}
}

func TestPointerMemoExpiresAndConsumesOnce(t *testing.T) {
	memo := &computerPointerMemoState{last: map[uint32]pointerMarker{}}
	now := time.Now()
	memo.set(42, pointerMarker{X: 10, Y: 20, Action: "click", At: now})
	if pt, ok := memo.take(42, now.Add(5*time.Second)); !ok || pt.X != 10 || pt.Y != 20 {
		t.Fatalf("expected stored pointer, got %+v %v", pt, ok)
	}
	if _, ok := memo.take(42, now.Add(6*time.Second)); ok {
		t.Fatal("pointer memo must be consumed once")
	}
	memo.set(42, pointerMarker{X: 10, Y: 20, Action: "click", At: now})
	if _, ok := memo.take(42, now.Add(computerPointerMemoTTL+time.Second)); ok {
		t.Fatal("expired pointer memo must not be returned")
	}

	// 回归测试：单窗口连续 20 轮 set → take / clear 不得因淘汰账本重复堆积而失效。
	for i := 0; i < 20; i++ {
		ts := now.Add(time.Duration(i) * time.Second)
		memo.set(42, pointerMarker{X: float64(10 + i), Y: 20, Action: "click", At: ts})
		pt, ok := memo.take(42, ts.Add(time.Second))
		if !ok || pt.X != float64(10+i) {
			t.Fatalf("round %d: expected stored pointer, got %+v ok=%v", i+1, pt, ok)
		}
	}
}

func TestComputerLoopGuardDetectsRepeatsCyclesAndStalls(t *testing.T) {
	guard := &computerLoopGuardState{windows: map[uint32]*computerWindowLoopState{}}
	now := time.Now()

	// 1. 合法连续滚动（且画面在变化）：不应告警。
	scrollDown := []computerAction{{Type: "scroll", Direction: "down"}}
	for i := 0; i < 4; i++ {
		if w := guard.record(100, scrollDown, uiProgressChanged, now.Add(time.Duration(i)*time.Second)); w != "" {
			t.Fatalf("legitimate paging scroll should not warn, got: %s", w)
		}
	}

	// 2. 点击附近坐标（10pt 半径内视为同一位置）且画面无变化：第 1 次给轻提示，第 2 次立刻给重复告警。
	guard.reset(101)
	w1 := guard.record(101, []computerAction{{Type: "click", X: fptr(200), Y: fptr(300)}}, uiProgressUnchanged, now)
	if !strings.Contains(w1, "Note:") {
		t.Errorf("first unchanged click should return a gentle note, got: %q", w1)
	}
	w2 := guard.record(101, []computerAction{{Type: "click", X: fptr(202), Y: fptr(299)}}, uiProgressUnchanged, now.Add(time.Second))
	if !strings.Contains(w2, "WARNING: Repeated action detected") {
		t.Errorf("second unchanged near-same click should trigger repeat warning, got: %q", w2)
	}

	// 3. 2 步振荡循环（A -> B -> A -> B）：告警。
	guard.reset(102)
	actA := []computerAction{{Type: "click", Ref: "e1"}}
	actB := []computerAction{{Type: "key", Key: "escape"}}
	_ = guard.record(102, actA, uiProgressChanged, now)
	_ = guard.record(102, actB, uiProgressChanged, now.Add(time.Second))
	_ = guard.record(102, actA, uiProgressChanged, now.Add(2*time.Second))
	wOsc := guard.record(102, actB, uiProgressChanged, now.Add(3*time.Second))
	if !strings.Contains(wOsc, "WARNING: Oscillating 2-step action loop") {
		t.Errorf("2-step oscillation must warn, got: %q", wOsc)
	}

	// 4. 不同动作但连续 2 次画面全无变化：报停滞警告。
	guard.reset(103)
	_ = guard.record(103, []computerAction{{Type: "click", Ref: "e1"}}, uiProgressUnchanged, now)
	wStall := guard.record(103, []computerAction{{Type: "type", Text: "hello"}}, uiProgressUnchanged, now.Add(time.Second))
	if !strings.Contains(wStall, "WARNING: The window's UI and pixels did not visibly change") {
		t.Errorf("consecutive stalls must warn, got: %q", wStall)
	}

	// 5. activate / Cmd+C 这类本身不改窗口内容的动作不应误报画面停滞。
	guard.reset(105)
	if w := guard.record(105, []computerAction{{Type: "activate"}}, uiProgressUnchanged, now); w != "" {
		t.Errorf("activate should not trigger unchanged warning, got: %q", w)
	}
	if w := guard.record(105, []computerAction{{Type: "key", Key: "c", Modifiers: []string{"cmd"}}}, uiProgressUnchanged, now.Add(time.Second)); w != "" {
		t.Errorf("cmd+c copy should not trigger unchanged warning, got: %q", w)
	}

	// 6. 连续 2 次纯 wait 无进展：报 wait 停滞警告。
	guard.reset(104)
	if w := guard.record(104, []computerAction{{Type: "wait", Seconds: 1}}, uiProgressUnchanged, now); w != "" {
		t.Errorf("1st wait should not warn yet, got: %q", w)
	}
	wWait := guard.record(104, []computerAction{{Type: "wait", Seconds: 1}}, uiProgressUnchanged, now.Add(2*time.Second))
	if !strings.Contains(wWait, "Waited 2 consecutive times") {
		t.Errorf("2nd wait must warn, got: %q", wWait)
	}
}

func TestFormatComputerWindowsIncludesModalDialogsAndExcludesProtected(t *testing.T) {
	wins := []computer.Window{
		{ID: 100, App: "NetAuthAgent", Bundle: "com.apple.NetAuthAgent", Title: "选择您要在“ugreen.local”上装载的宗卷", PID: 6284, Layer: 8, OnScreen: true, Width: 420, Height: 260},
		{ID: 101, App: "SecurityAgent", Bundle: "com.apple.SecurityAgent", Title: "密码", PID: 99, Layer: 8, OnScreen: true, Width: 400, Height: 200},
		{ID: 102, App: "控制中心", Bundle: "com.apple.controlcenter", Title: "Wi-Fi", PID: 88, Layer: 8, OnScreen: true, Width: 300, Height: 300},
		{ID: 103, App: "Tooltip", Bundle: "com.example.app", Title: "hint", PID: 77, Layer: 3, OnScreen: true, Width: 40, Height: 20},
		{ID: 104, App: "访达", Bundle: "com.apple.finder", Title: "最近使用", PID: 767, Layer: 0, OnScreen: true, Width: 920, Height: 436},
	}
	out := formatComputerWindowsWithFrontmost(wins, nil, 6284)
	if !strings.Contains(out, "window_id=100") || !strings.Contains(out, "[dialog]  [frontmost]") {
		t.Fatalf("expected non-sensitive modal dialog to be listed as [dialog] [frontmost], got:\n%s", out)
	}
	if strings.Contains(out, "window_id=101") || strings.Contains(out, "SecurityAgent") {
		t.Fatalf("SecurityAgent must remain hidden, got:\n%s", out)
	}
	if strings.Contains(out, "window_id=102") || strings.Contains(out, "window_id=103") {
		t.Fatalf("system chrome and tiny tooltips must be excluded, got:\n%s", out)
	}
	if !strings.Contains(out, "window_id=104") {
		t.Fatalf("normal Finder window must still be listed, got:\n%s", out)
	}
}
