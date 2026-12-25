package computer

import (
	"strings"
	"testing"
)

func TestPermissionsReady(t *testing.T) {
	if (Permissions{Accessibility: true}).Ready() {
		t.Error("only accessibility is not ready")
	}
	if (Permissions{ScreenCapture: true}).Ready() {
		t.Error("only screen capture is not ready")
	}
	if !(Permissions{Accessibility: true, ScreenCapture: true}).Ready() {
		t.Error("both grants are ready")
	}
}

func TestSettingsURL(t *testing.T) {
	for _, k := range []Kind{Accessibility, ScreenCapture} {
		if got := k.SettingsURL(); !strings.HasPrefix(got, "x-apple.systempreferences:") {
			t.Errorf("%s settings URL = %q", k, got)
		}
	}
	if (Kind("nope")).SettingsURL() != "" {
		t.Error("an unknown kind must have no URL")
	}
}

func TestTreeOptionsNorm(t *testing.T) {
	o := TreeOptions{}.norm()
	if o.MaxNodes != DefaultMaxNodes || o.MaxDepth != DefaultMaxDepth {
		t.Errorf("zero options = %+v, want the defaults", o)
	}
	o = TreeOptions{MaxNodes: 5, MaxDepth: 2}.norm()
	if o.MaxNodes != 5 || o.MaxDepth != 2 {
		t.Errorf("explicit options were overwritten: %+v", o)
	}
}

func TestDecodeWindows(t *testing.T) {
	raw := `[{"id":215267,"pid":21871,"app":"Tachi","bundle":"com.example.app","title":"Tachi",
		"layer":0,"onScreen":true,"x":0.50,"y":30.00,"width":2550.00,"height":1400.00},
		{"id":7,"pid":9,"app":"Foo","bundle":null,"title":null,"layer":25,"onScreen":false,
		"x":0,"y":0,"width":0,"height":0}]`
	wins, err := decodeWindows(raw)
	if err != nil {
		t.Fatalf("decodeWindows: %v", err)
	}
	if len(wins) != 2 {
		t.Fatalf("len = %d, want 2", len(wins))
	}
	if wins[0].ID != 215267 || wins[0].PID != 21871 || wins[0].Bundle != "com.example.app" {
		t.Errorf("first window = %+v", wins[0])
	}
	if wins[0].X != 0.5 || wins[0].Width != 2550 {
		t.Errorf("bounds = %+v", wins[0])
	}
	if wins[1].Bundle != "" || wins[1].Title != "" || wins[1].OnScreen {
		t.Errorf("null strings must decode to empty: %+v", wins[1])
	}
}

func TestDecodeWindowsEmpty(t *testing.T) {
	wins, err := decodeWindows("[]")
	if err != nil {
		t.Fatalf("decodeWindows: %v", err)
	}
	if wins == nil || len(wins) != 0 {
		t.Errorf("an empty list must be a non-nil empty slice: %#v", wins)
	}
}

func TestDecodeTree(t *testing.T) {
	raw := `{"windows":[{"title":"Doc","bounds":{"x":1.00,"y":2.00,"width":3.00,"height":4.00},
		"root":{"role":"AXWindow","subrole":"AXStandardWindow","title":"Doc","description":null,
			"enabled":true,"bounds":{"x":1.00,"y":2.00,"width":3.00,"height":4.00},
			"actions":["AXRaise"],"children":[{"role":"AXButton","title":"Save","value":null,
			"enabled":false,"actions":["AXPress"]}]},
		"nodes":2,"truncated":false}]}`
	tree, err := decodeTree(raw, 42)
	if err != nil {
		t.Fatalf("decodeTree: %v", err)
	}
	if tree.PID != 42 {
		t.Errorf("pid = %d, want 42", tree.PID)
	}
	if len(tree.Windows) != 1 {
		t.Fatalf("windows = %d, want 1", len(tree.Windows))
	}
	wt := tree.Windows[0]
	if wt.Title != "Doc" || wt.Nodes != 2 || wt.Truncated {
		t.Errorf("window = %+v", wt)
	}
	if wt.Root == nil || wt.Root.Role != "AXWindow" || wt.Root.Enabled == nil || !*wt.Root.Enabled {
		t.Fatalf("root = %+v", wt.Root)
	}
	if wt.Root.Bounds == nil || wt.Root.Bounds.Width != 3 {
		t.Errorf("root bounds = %+v", wt.Root.Bounds)
	}
	if len(wt.Root.Children) != 1 || wt.Root.Children[0].Title != "Save" {
		t.Fatalf("children = %+v", wt.Root.Children)
	}
	if wt.Root.Children[0].Enabled == nil || *wt.Root.Children[0].Enabled {
		t.Errorf("button enabled = %v, want false", wt.Root.Children[0].Enabled)
	}
}

func TestDecodeTreeEmpty(t *testing.T) {
	tree, err := decodeTree(`{"windows":[]}`, 7)
	if err != nil {
		t.Fatalf("decodeTree: %v", err)
	}
	if tree.Windows == nil || len(tree.Windows) != 0 {
		t.Errorf("an app with no window must decode to an empty non-nil slice: %#v", tree.Windows)
	}
}

func TestPickWindowTreePicksClosest(t *testing.T) {
	win := Window{Title: "Doc", X: 100, Y: 100, Width: 800, Height: 600}
	other := &WindowTree{Title: "Other", Bounds: &Bounds{X: 0, Y: 0, Width: 300, Height: 200}}
	match := &WindowTree{Title: "Doc", Bounds: &Bounds{X: 100, Y: 100, Width: 800, Height: 600}}
	if got := pickWindowTree([]*WindowTree{other, match}, win); got != match {
		t.Error("pickWindowTree must choose the closest window")
	}
	if got := pickWindowTree(nil, win); got != nil {
		t.Error("no windows must pick nil")
	}
}

func TestPickWindowTreePrefersWindowID(t *testing.T) {
	// Chrome 播音频时 CG 标题带引号和小喇叭，AX 标题带 "- 正在播放音频 - Google Chrome"；
	// 只要 CGWindowID 一致，就算标题不同、有两个同尺寸窗口，也必须精准命中目标窗口。
	win := Window{ID: 11094, Title: "“视频标题_哔哩哔哩_bilibili”🔊", X: 0, Y: 30, Width: 1920, Height: 1050}
	other := &WindowTree{WindowID: 11095, Title: win.Title, Bounds: &Bounds{X: 0, Y: 30, Width: 1920, Height: 1050}}
	match := &WindowTree{WindowID: 11094, Title: "视频标题_哔哩哔哩_bilibili - 正在播放音频 - Google Chrome", Bounds: &Bounds{X: 0, Y: 30, Width: 1920, Height: 1050}}
	if got := pickWindowTree([]*WindowTree{other, match}, win); got != match {
		t.Errorf("pickWindowTree must prefer exact WindowID match, got %+v", got)
	}
}

func TestPressKeyRejectsUnknown(t *testing.T) {
	if err := PressKey("nosuchkey", nil); err == nil {
		t.Error("unknown key must be an error")
	}
	if err := PressKey("a", []string{"hyper"}); err == nil {
		t.Error("unknown modifier must be an error")
	}
}
