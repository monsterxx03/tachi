package computer

import (
	"errors"
	"sync"
	"time"
)

// 屏幕采集：把一块显示器的画面循环拍成 JPEG 帧（ScreenCaptureKit，macOS 14+ 的
// SCScreenshotManager）。给虚拟桌面围观面板用：默认 960×540、10fps、质量 60
// （实测一帧约 105KB，质量 70 要 138KB）。
//
// 实测一帧的代价约 20ms 采集 + 3ms JPEG 编码，所以是「Go 里一个定时循环每次调一次同步
// 抓取」，不是 SCStream 的回调流 —— 少一层回调生命周期，10fps 完全跑得下。
const (
	defaultCaptureWidth   = 960
	defaultCaptureHeight  = 540
	defaultCaptureFPS     = 10
	defaultCaptureQuality = 60
	maxCaptureFPS         = 30
	// captureMaxFailures 是连续抓取失败多少次之后结束采集（显示器没了/权限被收回）。
	captureMaxFailures = 10
)

// CaptureOptions bounds one display capture. Zero fields take the defaults above.
type CaptureOptions struct {
	Width   int
	Height  int
	FPS     int
	Quality int // JPEG quality 1-100
}

func (o CaptureOptions) normalize() CaptureOptions {
	if o.Width <= 0 || o.Height <= 0 {
		o.Width, o.Height = defaultCaptureWidth, defaultCaptureHeight
	}
	if o.FPS <= 0 {
		o.FPS = defaultCaptureFPS
	}
	if o.FPS > maxCaptureFPS {
		o.FPS = maxCaptureFPS
	}
	if o.Quality <= 0 {
		o.Quality = defaultCaptureQuality
	}
	if o.Quality > 100 {
		o.Quality = 100
	}
	return o
}

// DisplayCapture is a running capture of one display. Frames are JPEG bytes; only the
// newest unread frame is kept (a slow consumer drops older ones instead of building a backlog).
type DisplayCapture struct {
	displayID uint32
	frames    chan []byte
	stop      chan struct{}
	done      chan struct{}
	closeOnce sync.Once
}

// DisplayCaptureAvailable reports whether this build/macOS can capture a display.
func DisplayCaptureAvailable() bool { return nativeDisplayCaptureAvailable() }

// StartDisplayCapture starts capturing displayID. It grabs one frame synchronously first, so
// a missing display or a denied screen-recording permission fails here instead of in the loop.
func StartDisplayCapture(displayID uint32, opts CaptureOptions) (*DisplayCapture, error) {
	if !DisplayCaptureAvailable() {
		return nil, ErrUnsupported
	}
	if displayID == 0 {
		return nil, errors.New("computer: invalid display id")
	}
	o := opts.normalize()
	if _, err := nativeCaptureDisplayJPEG(displayID, o.Width, o.Height, o.Quality); err != nil {
		return nil, err
	}
	c := &DisplayCapture{
		displayID: displayID,
		frames:    make(chan []byte, 1),
		stop:      make(chan struct{}),
		done:      make(chan struct{}),
	}
	noteDisplayCapture(+1)
	go c.loop(o)
	return c, nil
}

// Frames returns the JPEG frame channel. It is closed when the capture stops (Close, or
// failing captureMaxFailures times in a row).
func (c *DisplayCapture) Frames() <-chan []byte { return c.frames }

// DisplayID is the display this capture reads.
func (c *DisplayCapture) DisplayID() uint32 { return c.displayID }

func (c *DisplayCapture) loop(o CaptureOptions) {
	defer noteDisplayCapture(-1)
	defer close(c.done)
	defer close(c.frames)
	interval := time.Second / time.Duration(o.FPS)
	failures := 0
	for {
		start := time.Now()
		if data, err := nativeCaptureDisplayJPEG(c.displayID, o.Width, o.Height, o.Quality); err == nil {
			failures = 0
			c.publish(data)
		} else {
			failures++
			if failures >= captureMaxFailures {
				return
			}
		}
		wait := interval - time.Since(start)
		if wait < 0 {
			wait = 0
		}
		select {
		case <-c.stop:
			return
		case <-time.After(wait):
		}
	}
}

// publish hands out the newest frame without ever blocking: an unread frame is replaced.
func (c *DisplayCapture) publish(data []byte) {
	select {
	case c.frames <- data:
		return
	default:
	}
	select {
	case <-c.frames:
	default:
	}
	select {
	case c.frames <- data:
	default:
	}
}

// displayCaptureActive reports whether any display capture is running in this process (a
// capture holds the virtual display open while the side-panel viewer watches it).
func displayCaptureActive() bool {
	displayCaptureCount.Lock()
	defer displayCaptureCount.Unlock()
	return displayCaptureCount.n > 0
}

func noteDisplayCapture(delta int) {
	displayCaptureCount.Lock()
	displayCaptureCount.n += delta
	displayCaptureCount.Unlock()
}

var displayCaptureCount struct {
	sync.Mutex
	n int
}

// Close stops the capture loop and waits for it to exit. Idempotent.
func (c *DisplayCapture) Close() error {
	c.closeOnce.Do(func() { close(c.stop) })
	<-c.done
	return nil
}
