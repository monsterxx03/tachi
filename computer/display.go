package computer

import (
	"errors"
	"math"
	"sync"
	"time"
)

// 虚拟显示器：一块不在用户屏幕上的屏幕（主屏左侧，实测由系统安置），用私有类
// CGVirtualDisplay 创建——只有 macOS + cgo 的原生层能做，其它构建落到 native_stub.go
// 的 ErrUnsupported / Available() == false。它的一生：StartVirtualDisplay → 把窗口
// MoveWindow 过去 → 画面由 ScreenCaptureKit 抓（不属于这个包）→ Close。
//
// 实测的硬参数（见 docs/2026-12-23-macos-computer-use-phase3-design.md）：
//   - maxPixels 必须是「逻辑尺寸 × 倍率」，否则系统给的是 1 倍屏；屏上的 NSScreen
//     backingScaleFactor 只有在 maxPixels 够大且 hiDPI = 1 时才是 2。
//   - 显式释放后显示器随即从系统的显示器表里消失（进程退出也一样）。
const (
	// VirtualDisplayWidth/Height 是虚拟屏的逻辑分辨率（点）。
	VirtualDisplayWidth  = 1920
	VirtualDisplayHeight = 1080
	// VirtualDisplayScale 是 HiDPI 倍率：屏上内容按 2 倍渲染（实际像素 3840×2160）。
	VirtualDisplayScale = 2
)

// VirtualDisplay is the one virtual display a process holds. At most one can exist per
// process — a second StartVirtualDisplay is refused until the first is Closed.
type VirtualDisplay struct {
	id uint32
}

var (
	virtualDisplayMu sync.Mutex
	activeVDisplay   *VirtualDisplay
	// origWinBounds records each window's main-screen frame before MoveWindowToVirtualDisplay
	// moved it, so 「切前台」 can put it back where it came from.
	origWinBounds = map[uint32]Bounds{}
)

// VirtualDisplayAvailable reports whether this build/macOS can create a virtual display.
// Missing private classes (a future macOS that drops them) report false — callers should
// then fall back to operating on the user's own screens.
func VirtualDisplayAvailable() bool { return nativeVirtualDisplayAvailable() }

// StartVirtualDisplay returns the process's virtual display, creating it when there is none
// (or when the system dropped the previous one). The screen is shared: the side-panel viewer
// and app launches in background-only mode use the same one, so a second call hands back the
// running display instead of refusing.
func StartVirtualDisplay() (*VirtualDisplay, error) {
	virtualDisplayMu.Lock()
	defer virtualDisplayMu.Unlock()
	if activeVDisplay != nil {
		if activeVDisplay.Alive() {
			return activeVDisplay, nil
		}
		// 系统把它收走了（睡眠唤醒、显示器重排等）：当陈旧的清掉再建一块。
		nativeVirtualDisplayStop()
		activeVDisplay = nil
	}
	id, err := nativeVirtualDisplayStart(VirtualDisplayWidth, VirtualDisplayHeight, VirtualDisplayScale)
	if err != nil {
		return nil, err
	}
	vd := &VirtualDisplay{id: id}
	activeVDisplay = vd
	return vd, nil
}

// ID is the CGDirectDisplayID the window server assigned to this display.
func (v *VirtualDisplay) ID() uint32 {
	if v == nil {
		return 0
	}
	return v.id
}

// Alive reports whether the display is still in the window server's active display list.
// After sleep/wake or a display reconfiguration the system may have dropped it behind our
// back — a stale handle then answers false, and StartVirtualDisplay can build a fresh one.
func (v *VirtualDisplay) Alive() bool {
	if v == nil {
		return false
	}
	return nativeVirtualDisplayAlive(v.id)
}

// Bounds returns the display's rectangle in screen points (top-left origin — the same
// coordinate space as Window bounds and AX positions). Zero if the display is gone.
func (v *VirtualDisplay) Bounds() Bounds {
	if v == nil {
		return Bounds{}
	}
	return nativeVirtualDisplayBounds(v.id)
}

// Close destroys the virtual display and waits for the window server to drop it. It is
// idempotent; windows still sitting on the display are left to the caller to move back first.
// Prefer CloseVirtualDisplayIfIdle: the display is shared and other users may still need it.
func (v *VirtualDisplay) Close() error {
	if v == nil {
		return nil
	}
	virtualDisplayMu.Lock()
	defer virtualDisplayMu.Unlock()
	if activeVDisplay != v {
		return nil
	}
	nativeVirtualDisplayStop()
	activeVDisplay = nil
	return nil
}

// WindowOnVirtualDisplay reports whether win currently overlaps the active virtual display.
func WindowOnVirtualDisplay(win Window) bool {
	if win.Width <= 0 || win.Height <= 0 {
		return false
	}
	virtualDisplayMu.Lock()
	vd := activeVDisplay
	var b Bounds
	if vd != nil && vd.Alive() {
		b = vd.Bounds()
	}
	virtualDisplayMu.Unlock()
	if b.Width <= 0 || b.Height <= 0 {
		return false
	}
	return win.X < b.X+b.Width && b.X < win.X+win.Width && win.Y < b.Y+b.Height && b.Y < win.Y+win.Height
}

// VirtualDisplayWindows returns all layer-0 app windows currently sitting on the active
// virtual display.
func VirtualDisplayWindows() []Window {
	virtualDisplayMu.Lock()
	vd := activeVDisplay
	var b Bounds
	if vd != nil && vd.Alive() {
		b = vd.Bounds()
	}
	virtualDisplayMu.Unlock()
	if b.Width <= 0 || b.Height <= 0 {
		return nil
	}
	wins, err := Windows()
	if err != nil {
		return nil
	}
	var out []Window
	for _, w := range wins {
		if w.Layer != 0 || w.Width <= 0 || w.Height <= 0 {
			continue
		}
		if w.X < b.X+b.Width && b.X < w.X+w.Width && w.Y < b.Y+b.Height && b.Y < w.Y+w.Height {
			out = append(out, w)
		}
	}
	return out
}

// VirtualDisplayOccupied reports whether any app window (layer 0) still sits on the virtual
// display. An occupied display is kept even when nobody is watching it.
func VirtualDisplayOccupied() bool {
	virtualDisplayMu.Lock()
	vd := activeVDisplay
	var b Bounds
	if vd != nil && vd.Alive() {
		b = vd.Bounds()
	}
	virtualDisplayMu.Unlock()
	if b.Width <= 0 || b.Height <= 0 {
		return false
	}
	wins, err := Windows()
	if err != nil {
		// 读不到窗口列表时宁可留着：别把还停在上面的窗口连带收掉。
		return true
	}
	for _, w := range wins {
		if w.Layer != 0 || w.Width <= 0 || w.Height <= 0 {
			continue
		}
		if w.X < b.X+b.Width && b.X < w.X+w.Width && w.Y < b.Y+b.Height && b.Y < w.Y+w.Height {
			return true
		}
	}
	return false
}

// CloseVirtualDisplayIfIdle closes the process's virtual display when it exists, no capture is
// reading it and no app window sits on it. Returns true when it closed.
func CloseVirtualDisplayIfIdle() bool {
	virtualDisplayMu.Lock()
	vd := activeVDisplay
	if vd == nil {
		virtualDisplayMu.Unlock()
		return false
	}
	if !vd.Alive() {
		nativeVirtualDisplayStop()
		activeVDisplay = nil
		virtualDisplayMu.Unlock()
		return true
	}
	virtualDisplayMu.Unlock()
	if displayCaptureActive() || VirtualDisplayOccupied() {
		return false
	}
	virtualDisplayMu.Lock()
	defer virtualDisplayMu.Unlock()
	if activeVDisplay != vd {
		return false
	}
	nativeVirtualDisplayStop()
	activeVDisplay = nil
	return true
}

const (
	virtualDisplayMargin = 60.0
	mainDisplayFallbackX = 80.0
	mainDisplayFallbackY = 80.0
)

func boundsOverlap(a, b Bounds) bool {
	return a.Width > 0 && a.Height > 0 && b.Width > 0 && b.Height > 0 &&
		a.X < b.X+b.Width && b.X < a.X+a.Width && a.Y < b.Y+b.Height && b.Y < a.Y+a.Height
}

// MoveWindowToVirtualDisplay moves win onto the virtual display: windows too large for it are
// shrunk first (leaving virtualDisplayMargin on every side), then it is placed at the
// top-left with that margin. The app is not activated and the pointer is not moved. Returns
// the window's bounds as read back from the window server.
func MoveWindowToVirtualDisplay(win Window) (Bounds, error) {
	vd, err := StartVirtualDisplay()
	if err != nil {
		return Bounds{}, err
	}
	b := vd.Bounds()
	if b.Width <= 0 || b.Height <= 0 {
		return Bounds{}, errors.New("computer: virtual display has no bounds")
	}
	orig := Bounds{X: win.X, Y: win.Y, Width: win.Width, Height: win.Height}
	if !boundsOverlap(orig, b) {
		virtualDisplayMu.Lock()
		origWinBounds[win.ID] = orig
		virtualDisplayMu.Unlock()
	}
	w, h := win.Width, win.Height
	maxW, maxH := b.Width-2*virtualDisplayMargin, b.Height-2*virtualDisplayMargin
	if w > maxW {
		w = maxW
	}
	if h > maxH {
		h = maxH
	}
	if w != win.Width || h != win.Height {
		if err := ResizeWindow(win, w, h); err != nil {
			return Bounds{}, err
		}
		// 改完大小后按旧矩形就找不到那个 AXWindow 了：重新读一遍窗口列表拿新矩形。
		if fresh, ok := waitWindow(win.ID, 600*time.Millisecond, func(cw Window) bool {
			return math.Abs(cw.Width-w) <= 2 && math.Abs(cw.Height-h) <= 2
		}); ok {
			win = fresh
		}
	}
	tx, ty := b.X+virtualDisplayMargin, b.Y+virtualDisplayMargin
	if err := MoveWindow(win, tx, ty); err != nil {
		return Bounds{}, err
	}
	// 窗口服务器的列表要过几十毫秒才跟上；短轮询读回落位后的矩形，读不到就用目标位置。
	if fresh, ok := waitWindow(win.ID, 600*time.Millisecond, func(cw Window) bool {
		return math.Abs(cw.X-tx) <= 2 && math.Abs(cw.Y-ty) <= 2
	}); ok {
		return Bounds{X: fresh.X, Y: fresh.Y, Width: fresh.Width, Height: fresh.Height}, nil
	}
	return Bounds{X: tx, Y: ty, Width: w, Height: h}, nil
}

// MoveWindowFromVirtualDisplay moves win from the virtual display back onto the main screen,
// restoring its recorded pre-move frame when available (or placing it at a safe top-left
// fallback on the main display).
func MoveWindowFromVirtualDisplay(win Window) (Bounds, error) {
	virtualDisplayMu.Lock()
	orig, hasOrig := origWinBounds[win.ID]
	delete(origWinBounds, win.ID)
	var vdBounds Bounds
	if activeVDisplay != nil && activeVDisplay.Alive() {
		vdBounds = activeVDisplay.Bounds()
	}
	virtualDisplayMu.Unlock()

	tx, ty := mainDisplayFallbackX, mainDisplayFallbackY
	tw, th := win.Width, win.Height
	if hasOrig && !boundsOverlap(orig, vdBounds) {
		tx, ty = orig.X, orig.Y
		if orig.Width > 0 && orig.Height > 0 {
			tw, th = orig.Width, orig.Height
		}
	}

	if err := MoveWindow(win, tx, ty); err != nil {
		return Bounds{}, err
	}
	cur := win
	if fresh, ok := waitWindow(win.ID, 600*time.Millisecond, func(cw Window) bool {
		return math.Abs(cw.X-tx) <= 2 && math.Abs(cw.Y-ty) <= 2
	}); ok {
		cur = fresh
	} else {
		cur.X, cur.Y = tx, ty
	}
	if tw > 0 && th > 0 && (math.Abs(cur.Width-tw) > 2 || math.Abs(cur.Height-th) > 2) {
		if err := ResizeWindow(cur, tw, th); err == nil {
			if fresh, ok := waitWindow(win.ID, 600*time.Millisecond, func(cw Window) bool {
				return math.Abs(cw.Width-tw) <= 2 && math.Abs(cw.Height-th) <= 2
			}); ok {
				cur = fresh
			} else {
				cur.Width, cur.Height = tw, th
			}
		}
	}
	return Bounds{X: cur.X, Y: cur.Y, Width: cur.Width, Height: cur.Height}, nil
}

// waitWindow polls the window list until the window with id satisfies match or the timeout
// passes.
func waitWindow(id uint32, timeout time.Duration, match func(Window) bool) (Window, bool) {
	deadline := time.Now().Add(timeout)
	for {
		if wins, err := Windows(); err == nil {
			for _, cw := range wins {
				if cw.ID == id && match(cw) {
					return cw, true
				}
			}
		}
		if time.Now().After(deadline) {
			return Window{}, false
		}
		time.Sleep(20 * time.Millisecond)
	}
}
