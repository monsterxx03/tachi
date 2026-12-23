package computer

import "sync"

// 点击前的高亮提示：工具在合成点击发出之前调 CueClick，桌面的那一端在落点闪一个极轻的圈，
// 让看着屏幕的人知道它下一步要动哪儿。只是一个提示，失败无声。

var cue = struct {
	mu sync.Mutex
	fn func(x, y float64)
}{}

// SetCueObserver installs the one callback told where a click is about to land. nil disables it.
func SetCueObserver(fn func(x, y float64)) {
	cue.mu.Lock()
	cue.fn = fn
	cue.mu.Unlock()
}

// CueClick tells the observer a click is about to land at a screen point (points). It is
// synchronous: the ring is up before the click it announces is posted.
func CueClick(x, y float64) {
	cue.mu.Lock()
	fn := cue.fn
	cue.mu.Unlock()
	if fn != nil {
		fn(x, y)
	}
}
