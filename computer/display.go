package computer

import (
	"errors"
	"sync"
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
)

// VirtualDisplayAvailable reports whether this build/macOS can create a virtual display.
// Missing private classes (a future macOS that drops them) report false — callers should
// then fall back to operating on the user's own screens.
func VirtualDisplayAvailable() bool { return nativeVirtualDisplayAvailable() }

// StartVirtualDisplay creates the virtual display (Logic size VirtualDisplayWidth×Height,
// HiDPI backing). It returns an error when one is already running in this process.
func StartVirtualDisplay() (*VirtualDisplay, error) {
	virtualDisplayMu.Lock()
	defer virtualDisplayMu.Unlock()
	if activeVDisplay != nil {
		// 还在就拒；系统把它收走了（睡眠唤醒、显示器重排等）就当陈旧的清掉再建一块。
		if activeVDisplay.Alive() {
			return nil, errors.New("a virtual display is already running — close it first")
		}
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
