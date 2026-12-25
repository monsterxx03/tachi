// Package computer 是「电脑操作」的原生半边：哪几个窗口在屏幕上、一个应用的辅助功能树
// 里有什么、一张单窗口截图，以及一块可选的虚拟显示器与窗口搬运。
//
// 这里只做碰系统的那几件事——不注册工具、不做审批、不拦红线，那些决定留在调用方
// （工具层与桌面）。真实现是 macOS 的 cgo 文件；其它平台、以及关闭 cgo 的构建（无头宿主
// 就是，`CGO_ENABLED=0`）落到 native_stub.go，同样是 ErrUnsupported。无头构建因此天然没有
// 这组能力，不需要一个额外的构建标签。
package computer

import (
	"errors"
	"fmt"
)

// ErrUnsupported is what a build that cannot touch the desktop answers.
var ErrUnsupported = errors.New("computer use is not supported on this build")

// Kind is one of the two macOS permissions the capability needs.
type Kind string

const (
	// Accessibility 是读辅助功能树与发键鼠事件的那一项。
	Accessibility Kind = "accessibility"
	// ScreenCapture 是截窗口图的那一项。
	ScreenCapture Kind = "screenCapture"
)

// SettingsURL is the deep link a 「前往系统设置」 button opens for this permission.
//
// The URLs are in the dialog with no API behind them: macOS has no call that opens
// System Settings at a privacy pane, only the x-apple.systempreferences: scheme. 屏幕录制
// 从不弹询问（授权只能手工做），所以这个链接是那一项唯一能给的指引。
func (k Kind) SettingsURL() string {
	switch k {
	case Accessibility:
		return "x-apple.systempreferences:com.apple.preference.security?Privacy_Accessibility"
	case ScreenCapture:
		return "x-apple.systempreferences:com.apple.preference.security?Privacy_ScreenCapture"
	}
	return ""
}

// Permissions is what the two TCC grants say right now. Reading it never prompts:
// 屏幕录制本来就不弹询问，而辅助功能那项若在查询时弹框，打开设置页就会无缘无故要权限。
type Permissions struct {
	Accessibility bool
	ScreenCapture bool
}

// Ready reports whether both grants are in place.
func (p Permissions) Ready() bool { return p.Accessibility && p.ScreenCapture }

// Available reports whether this build can read the desktop at all.
func Available() bool { return nativeAvailable() }

// Status reads the two permission grants without prompting.
func Status() Permissions { return nativeStatus() }

// Window is one on-screen window as the window server sees it. The coordinates are
// the screen's global top-left-origin points — the same space the accessibility tree
// reports, so a click computed from a node's bounds lands on that node.
type Window struct {
	ID       uint32  `json:"id"`
	PID      int32   `json:"pid"`
	App      string  `json:"app"`
	Bundle   string  `json:"bundle"`
	Title    string  `json:"title"`
	Layer    int     `json:"layer"`
	OnScreen bool    `json:"onScreen"`
	X        float64 `json:"x"`
	Y        float64 `json:"y"`
	Width    float64 `json:"width"`
	Height   float64 `json:"height"`
}

// Windows lists the windows currently on screen, front-to-back.
func Windows() ([]Window, error) { return nativeWindows() }

// TreeOptions bounds one accessibility read. Accessibility calls are cross-process IPC
// and a deep tree can be thousands of nodes, so both a node budget and a depth cap are
// part of every read.
type TreeOptions struct {
	MaxNodes int
	MaxDepth int
}

const (
	// DefaultMaxNodes 是一次树读取的节点上限。到它之后只停不再往下走，调用方会看到
	// Truncated——一个被截断的树要说得出来，不然就像「这个窗口只有这么多东西」。
	DefaultMaxNodes = 400
	// DefaultMaxDepth 同时挡着深得离谱的自定义视图（以及理论上存在的环）。
	DefaultMaxDepth = 14
)

// norm fills in the defaults for a zero (or negative) field.
func (o TreeOptions) norm() TreeOptions {
	if o.MaxNodes <= 0 {
		o.MaxNodes = DefaultMaxNodes
	}
	if o.MaxDepth <= 0 {
		o.MaxDepth = DefaultMaxDepth
	}
	return o
}

// Bounds is one node's frame in screen coordinates.
type Bounds struct {
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
	Width  float64 `json:"width"`
	Height float64 `json:"height"`
}

// Node is one accessibility element. Text fields hold what the element says when it is
// a string; a number or a checkbox's value is not read (它们的值对这棵树的作用是「能不能
// 点」和「叫什么」，见 Actions/Enabled).
type Node struct {
	// Ref is the element's handle, present only on operable nodes: those with an AXPress
	// action, and text inputs. It is derived from what the element looks like (role, label,
	// value, bounds), so the same unchanged element keeps the same ref across snapshots of
	// this window — pass it to the action functions (PressRef, RefCenter, …). A changed
	// element gets a new ref.
	Ref         string   `json:"ref"`
	Role        string   `json:"role"`
	Subrole     string   `json:"subrole"`
	Title       string   `json:"title"`
	Description string   `json:"description"`
	Value       string   `json:"value"`
	Identifier  string   `json:"identifier"`
	Enabled     *bool    `json:"enabled"`
	Bounds      *Bounds  `json:"bounds"`
	Actions     []string `json:"actions"`
	Children    []*Node  `json:"children"`
}

// WindowTree is one window of an application with its accessibility tree.
type WindowTree struct {
	WindowID  uint32  `json:"window_id,omitempty"`
	Title     string  `json:"title"`
	Bounds    *Bounds `json:"bounds"`
	Root      *Node   `json:"root"`
	Nodes     int     `json:"nodes"`
	Truncated bool    `json:"truncated"`
}

// Tree is every window of one application.
type Tree struct {
	PID     int32         `json:"pid"`
	Windows []*WindowTree `json:"windows"`
}

// SnapshotWindow reads the accessibility tree of one window — the AX window whose position,
// size and title are closest to the window-server window described by win — and remembers
// its operable elements under refs until the same window is snapshotted again.
//
// ref 由元素长相派生（见 refs.go），所以同一个没变的元素跨快照是同一个 ref；改头换面了
// （或窗口关了/应用退了）旧 ref 就找不到，调用会给出错误，让调用方重新快照。
func SnapshotWindow(win Window, opts TreeOptions) (*WindowTree, error) {
	return nativeSnapshot(win, opts)
}

// MouseButton is which button a click uses.
type MouseButton string

const (
	ButtonLeft   MouseButton = "left"
	ButtonRight  MouseButton = "right"
	ButtonMiddle MouseButton = "middle"
)

// RefCenter returns the screen-points centre of the element behind ref (from the window's
// last snapshot) — the point a synthetic click at that element should land on.
func RefCenter(windowID uint32, ref string) (x, y float64, err error) {
	return nativeRefCenter(windowID, ref)
}

// RefHasAction reports whether the element behind ref supports the named accessibility
// action (for example AXPress).
func RefHasAction(windowID uint32, ref, action string) bool {
	return nativeRefHasAction(windowID, ref, action)
}

// PressRef performs the element's AXPress action — clicking a control without moving the
// pointer at all: the preferred way when the control has one.
func PressRef(windowID uint32, ref string) error { return nativePressRef(windowID, ref) }

// SetRefValue writes text into the element behind ref (a text field whose value is settable).
func SetRefValue(windowID uint32, ref, text string) error {
	return nativeSetRefValue(windowID, ref, text)
}

// PressMenuItem presses a menu bar item of the application that owns win. path is the titles from
// the menu bar down: []string{"棋步", "放弃"} presses menu 棋步 → item 放弃; a nested submenu adds
// more parts ([]string{"File", "Export", "PDF"}). It goes through the accessibility menu bar
// (AXPress on the menu bar item and the item), so the app does not have to be frontmost — but the
// item has to be enabled right now. Failures name the level that did not match and the titles
// that level does have.
func PressMenuItem(win Window, path []string) error { return nativePressMenuItem(win.PID, path) }

// ClickAt posts a synthetic mouse click at a screen point (screen points, top-left origin).
// The pointer is moved there, the button is pressed count times (1 or 2 — 2 is a double click).
func ClickAt(x, y float64, button MouseButton, count int) error {
	return nativeClickAt(x, y, button, count)
}

// Drag presses the left button at the first point, moves to the second and releases.
func Drag(x1, y1, x2, y2 float64) error { return nativeDrag(x1, y1, x2, y2) }

// Scroll posts a wheel scroll at a screen point. Positive dy scrolls up (towards the top of
// the content), negative scrolls down; dx is horizontal.
func Scroll(x, y float64, dx, dy int) error { return nativeScroll(x, y, dx, dy) }

// TypeText types text as Unicode keyboard events — CJK included, without going through an
// input method's composition. It goes to whatever has keyboard focus.
func TypeText(text string) error { return nativeTypeText(text) }

// PostTextToWindow types text into win without bringing its application to the front or
// touching the pointer: Unicode keyboard events are posted straight to the app's process
// (CGEventPostToPid), where they land on the app's own focused window / first responder.
// It first checks that focused window really is win — the events would otherwise go
// somewhere else inside the same app.
func PostTextToWindow(win Window, text string) error {
	if win.PID <= 0 {
		return errors.New("computer: invalid window")
	}
	if text == "" {
		return nil
	}
	if !FocusedWindowMatches(win) {
		return fmt.Errorf("the window is not the focused window of %s — background keyboard events would land somewhere else", win.App)
	}
	return nativePostText(win.PID, text)
}

// PressElementAtPoint presses the accessibility element of win's application at screen point
// x,y through AXPress: no pointer movement and no activation — it still works when another
// app's window covers that point. The hit is checked to belong to win's own window: if another
// window of the SAME app (its popup/panel) covers the point, that element is refused and the
// error names that window. The returned label names the element (e.g. AXButton "Save").
// Controls without AXPress (canvas, custom views) come back as an error, and the caller has
// to decide whether to fall back to a synthetic click.
func PressElementAtPoint(win Window, x, y float64) (string, error) {
	return nativePressElementAtPoint(win, x, y)
}

// WindowFingerprint returns a hash of the window's accessibility tree content without
// assigning refs or touching the ref store — for polling whether the UI changed / has
// settled after an action.
func WindowFingerprint(win Window) (uint64, error) { return nativeWindowFingerprint(win) }

// Activate brings the application to the front and raises the window described by win.
func Activate(win Window) error { return nativeActivate(win) }

// MoveWindow moves the window described by win so its top-left corner sits at screen
// position x,y (points, top-left origin — the same space as Window bounds and AX
// positions). It goes through the window's AX position attribute: the app is not
// activated and the pointer is not moved. Some apps clamp or ignore position changes —
// that comes back as an error naming where the window actually ended up.
//
// 窗口比目标显示器还大时先 ResizeWindow 再搬：否则系统会把标题栏夹在菜单栏下，位置落不准。
// 返回后窗口服务器的窗口列表还要过几十毫秒才跟上（实测 ~20ms），马上读 Windows() 可能还是旧位置。
func MoveWindow(win Window, x, y float64) error {
	return nativeSetWindowFrame(win, true, x, y, false, 0, 0)
}

// ResizeWindow sets the window's size to w×h points through its AX size attribute, without
// activating the app. Windows that the app looks after minimum sizes or ignores come back as
// an error naming the actual size.
func ResizeWindow(win Window, w, h float64) error {
	return nativeSetWindowFrame(win, false, 0, 0, true, w, h)
}

// FrontmostPID returns the pid of the frontmost application (0 when unknown). Synthetic
// keyboard input lands on whatever app this names — so it is also the guard that decides
// whether typing is about to go where the caller thinks it goes.
func FrontmostPID() int32 { return nativeFrontmostPID() }

// FocusedWindowMatches reports whether the application's focused window is the one behind win
// (same position/size, and the same title when both have one).
func FocusedWindowMatches(win Window) bool { return nativeFocusedWindowMatches(win) }

// CueWindowTitle is the window title the desktop gives its pre-click highlight ring.
// TopWindowAt skips it: that window ignores mouse events (it cannot capture a click) and it
// sits exactly on the point being checked — counting it would make a second click look covered.
const CueWindowTitle = "Tachi cursor cue"

// TopWindowAt returns the frontmost on-screen window covering a screen point, in the window
// server's front-to-back order. Synthetic clicks land on that window — a caller about to click
// must check it is the window it means.
//
// 不只层 0：浮条（NSFloatingWindowLevel，层 3）与启动器、其他应用的浮动面板都是真实接点击的。
// 排除的只有两种：负层（桌面、通知中心的部件，在下面）、以及层号很大的指针窗口（只画指针
// 不接点击）；再加一个我们自己那个忽略鼠标事件的高亮圈（CueWindowTitle）。
func TopWindowAt(x, y float64) (Window, bool) {
	wins, err := Windows()
	if err != nil {
		return Window{}, false
	}
	for _, w := range wins {
		if !w.OnScreen || w.Layer < 0 || w.Layer >= 1000 {
			continue
		}
		if w.Title == CueWindowTitle {
			continue
		}
		if x >= w.X && x < w.X+w.Width && y >= w.Y && y < w.Y+w.Height {
			return w, true
		}
	}
	return Window{}, false
}
