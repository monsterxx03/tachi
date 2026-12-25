package computer

import "errors"

const (
	// VisualGridWidth / VisualGridHeight are the dimensions of the downsampled grayscale grid
	// used to detect whether a window's rendered pixels changed (64×36 = 2,304 tiles).
	VisualGridWidth  = 64
	VisualGridHeight = 36

	// VisualPixelThreshold is the per-tile luma delta (0..255) that counts as a real change
	// rather than subtle anti-aliasing / compression jitter.
	VisualPixelThreshold = 15

	// VisualMinChangedCells requires at least this many tiles to cross VisualPixelThreshold so
	// a single-cell blinking text caret does not falsely count as a UI transition.
	VisualMinChangedCells = 3
)

// VisualDiffMetrics summarizes pixel differences between two grayscale window grids.
type VisualDiffMetrics struct {
	ChangedCells int     // tiles whose luma delta >= VisualPixelThreshold
	MaxDelta     int     // largest single-tile luma delta (0..255)
	Ratio        float64 // fraction of tiles changed (0..1)
	Changed      bool    // true when the change exceeds the noise-filtered threshold
}

// VisualDiff compares two VisualGridWidth×VisualGridHeight grayscale grids from
// WindowVisualGrid.
func VisualDiff(prev, cur []byte) VisualDiffMetrics {
	n := len(prev)
	if n == 0 || n != len(cur) {
		return VisualDiffMetrics{}
	}
	changed := 0
	maxDelta := 0
	for i := 0; i < n; i++ {
		d := int(cur[i]) - int(prev[i])
		if d < 0 {
			d = -d
		}
		if d > maxDelta {
			maxDelta = d
		}
		if d >= VisualPixelThreshold {
			changed++
		}
	}
	return VisualDiffMetrics{
		ChangedCells: changed,
		MaxDelta:     maxDelta,
		Ratio:        float64(changed) / float64(n),
		Changed:      changed >= VisualMinChangedCells,
	}
}

// WindowVisualGrid captures a lightweight 64×36 grayscale snapshot of a single window via
// ScreenCaptureKit (in-memory, no disk or PNG/JPEG encoding). Returns ErrUnsupported when
// screen capture is unavailable or not permitted.
func WindowVisualGrid(windowID uint32) ([]byte, error) {
	if windowID == 0 {
		return nil, errors.New("computer: window id required")
	}
	if !DisplayCaptureAvailable() || !Status().ScreenCapture {
		return nil, ErrUnsupported
	}
	return nativeCaptureWindowLuma(windowID, VisualGridWidth, VisualGridHeight)
}

// ScreenshotJPEG captures a single window directly in memory via ScreenCaptureKit,
// hardware-scaled to width×height and JPEG-encoded (no shadow, no temp file, no subprocess).
// Quality defaults to 75 when <= 0 and is clamped to [30, 95]. Returns ErrUnsupported when
// ScreenCaptureKit is unavailable so callers can fall back to Screenshot (PNG).
func ScreenshotJPEG(windowID uint32, width, height, quality int) ([]byte, error) {
	if windowID == 0 {
		return nil, errors.New("computer: window id required")
	}
	if width <= 0 || height <= 0 {
		return nil, errors.New("computer: screenshot dimensions must be positive")
	}
	if !DisplayCaptureAvailable() || !Status().ScreenCapture {
		return nil, ErrUnsupported
	}
	if quality <= 0 {
		quality = 75
	}
	if quality < 30 {
		quality = 30
	}
	if quality > 95 {
		quality = 95
	}
	return nativeCaptureWindowJPEG(windowID, width, height, quality)
}
