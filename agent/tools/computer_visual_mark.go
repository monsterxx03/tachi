package tools

import (
	"bytes"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	_ "image/png"
	"math"
	"sync"
	"time"

	"github.com/monsterxx03/tachi/computer"
	"github.com/monsterxx03/tachi/llm"
)

const (
	// computerScreenshotJPEGQuality is the default JPEG quality for native window screenshots:
	// crisp UI text at a fraction of PNG size.
	computerScreenshotJPEGQuality = 75
	// computerCrosshairJPEGQuality is slightly higher when re-encoding after drawing the red
	// crosshair so the marker stays razor-sharp against UI text.
	computerCrosshairJPEGQuality = 78

	// computerPointerMemoMaxWindows / TTL bound the remembered last pointer landing point
	// across a separate ComputerAct → ComputerSnapshot(mode="screenshot") pair.
	computerPointerMemoMaxWindows = 8
	computerPointerMemoTTL        = 15 * time.Second
)

// pointerMarker records where the last pointer action landed on a window (in screen points).
type pointerMarker struct {
	X, Y   float64
	Action string
	At     time.Time
}

type computerPointerMemoState struct {
	mu   sync.Mutex
	last map[uint32]pointerMarker
}

var computerPointerMemo = &computerPointerMemoState{last: map[uint32]pointerMarker{}}

func (m *computerPointerMemoState) set(windowID uint32, pt pointerMarker) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if pt.At.IsZero() {
		pt.At = time.Now()
	}
	m.last[windowID] = pt
	for len(m.last) > computerPointerMemoMaxWindows {
		var oldestID uint32
		var oldestAt time.Time
		first := true
		for id, entry := range m.last {
			if id == windowID {
				continue
			}
			if first || entry.At.Before(oldestAt) {
				oldestID, oldestAt, first = id, entry.At, false
			}
		}
		if first {
			break
		}
		delete(m.last, oldestID)
	}
}

func (m *computerPointerMemoState) clear(windowID uint32) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.last, windowID)
}

func (m *computerPointerMemoState) take(windowID uint32, now time.Time) (pointerMarker, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	pt, ok := m.last[windowID]
	if !ok {
		return pointerMarker{}, false
	}
	delete(m.last, windowID)
	if now.Sub(pt.At) > computerPointerMemoTTL {
		return pointerMarker{}, false
	}
	return pt, true
}

// screenshotTargetSize computes the pixel dimensions to capture a window at:
// normally 1 image pixel = 1 screen point, capped at llm.InlineImageEdge so AddImageParts /
// llm.FitImage does not silently re-scale the image behind takeScreenshot's coordinate math.
func screenshotTargetSize(winWidth, winHeight float64) (int, int) {
	w := int(math.Round(winWidth))
	h := int(math.Round(winHeight))
	if w <= 0 || h <= 0 {
		return 0, 0
	}
	longest := w
	if h > longest {
		longest = h
	}
	if longest <= llm.InlineImageEdge {
		return w, h
	}
	scale := float64(llm.InlineImageEdge) / float64(longest)
	tw := int(math.Round(float64(w) * scale))
	th := int(math.Round(float64(h) * scale))
	if tw < 1 {
		tw = 1
	}
	if th < 1 {
		th = 1
	}
	return tw, th
}

// screenPointToImagePixel maps a screen point (x, y) inside win to pixel coordinates on a
// screenshot of size imgW×imgH. Returns ok=false when the point falls outside the window.
func screenPointToImagePixel(win computer.Window, imgW, imgH int, x, y float64) (ix, iy int, ok bool) {
	if win.Width <= 0 || win.Height <= 0 || imgW <= 0 || imgH <= 0 {
		return 0, 0, false
	}
	rx := x - win.X
	ry := y - win.Y
	if rx < 0 || ry < 0 || rx > win.Width || ry > win.Height {
		return 0, 0, false
	}
	ix = int(math.Round(rx * float64(imgW) / win.Width))
	iy = int(math.Round(ry * float64(imgH) / win.Height))
	if ix < 0 {
		ix = 0
	} else if ix >= imgW {
		ix = imgW - 1
	}
	if iy < 0 {
		iy = 0
	} else if iy >= imgH {
		iy = imgH - 1
	}
	return ix, iy, true
}

// annotateScreenshotCrosshair draws a crisp red crosshair (with a white contrast ring) at
// (ix, iy) on imgData and returns JPEG-encoded bytes.
func annotateScreenshotCrosshair(imgData []byte, ix, iy int) ([]byte, int, int, error) {
	src, _, err := image.Decode(bytes.NewReader(imgData))
	if err != nil {
		return nil, 0, 0, err
	}
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(dst, dst.Bounds(), src, b.Min, draw.Src)
	drawCrosshair(dst, ix, iy)
	var out bytes.Buffer
	if err := jpeg.Encode(&out, dst, &jpeg.Options{Quality: computerCrosshairJPEGQuality}); err != nil {
		return nil, 0, 0, err
	}
	return out.Bytes(), w, h, nil
}

// drawCrosshair paints a high-contrast red crosshair centered at (cx, cy):
// - outer white halo ring (r=15..16) so it stands out on dark UIs
// - inner bright red ring (r=12..14)
// - four red tick lines extending outside the ring (leaving the center readable)
// - a small 3px-radius red center dot marking the exact landing pixel.
func drawCrosshair(img draw.Image, cx, cy int) {
	b := img.Bounds()
	set := func(x, y int, c color.RGBA) {
		if x >= b.Min.X && x < b.Max.X && y >= b.Min.Y && y < b.Max.Y {
			img.Set(x, y, c)
		}
	}
	white := color.RGBA{255, 255, 255, 255}
	red := color.RGBA{255, 32, 32, 255}

	const outerR = 16
	for dy := -outerR; dy <= outerR; dy++ {
		for dx := -outerR; dx <= outerR; dx++ {
			d2 := dx*dx + dy*dy
			switch {
			case d2 >= 15*15 && d2 <= 16*16:
				set(cx+dx, cy+dy, white)
			case d2 >= 12*12 && d2 < 15*15:
				set(cx+dx, cy+dy, red)
			case d2 <= 2*2:
				set(cx+dx, cy+dy, red)
			case d2 <= 3*3:
				set(cx+dx, cy+dy, white)
			}
		}
	}

	// Horizontal and vertical ticks outside the ring (with a 1px white outline).
	for d := 10; d <= 22; d++ {
		for _, sign := range []int{-1, 1} {
			// Horizontal arms
			set(cx+sign*d, cy-2, white)
			set(cx+sign*d, cy+2, white)
			set(cx+sign*d, cy-1, red)
			set(cx+sign*d, cy, red)
			set(cx+sign*d, cy+1, red)
			// Vertical arms
			set(cx-2, cy+sign*d, white)
			set(cx+2, cy+sign*d, white)
			set(cx-1, cy+sign*d, red)
			set(cx, cy+sign*d, red)
			set(cx+1, cy+sign*d, red)
		}
	}
}
