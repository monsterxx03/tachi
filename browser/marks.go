package browser

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/image/font"
	"golang.org/x/image/font/basicfont"
	"golang.org/x/image/math/fixed"
)

const (
	maxMarkedElements = 80
	maxMarkAttempts   = maxMarkedElements * 2
	markWorkers       = 8
	markBudget        = 5 * time.Second
	markBorderWidth   = 2
	markLabelHeight   = 15
	markLabelPadX     = 3
)

var (
	markBoxColor   = color.RGBA{R: 0xff, G: 0x3b, B: 0x30, A: 0xff}
	markLabelColor = color.RGBA{R: 0xff, G: 0xff, B: 0xff, A: 0xff}
)

// screenshotMark is one visible element box labelled with its snapshot ref.
type screenshotMark struct {
	Ref        string
	X, Y, W, H float64 // clamped to the captured viewport, CSS px
}

// refNumber extracts the N in "eN" (0 for anything else).
func refNumber(ref string) (int, bool) {
	if !strings.HasPrefix(ref, "e") || len(ref) < 2 {
		return 0, false
	}
	n, err := strconv.Atoi(ref[1:])
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

// markRects computes the visible bounding boxes of the refs from the last
// snapshot, in top-level CSS viewport pixels, clamped to a viewW x viewH
// viewport. Refs are ordered e1, e2, ... (natural numeric order).
func (p *Page) markRects(ctx context.Context, viewW, viewH int) []screenshotMark {
	c := p.conn()
	if c == nil || viewW <= 0 || viewH <= 0 {
		return nil
	}
	p.mu.Lock()
	refs := make(map[string]refTarget, len(p.refs))
	for k, v := range p.refs {
		refs[k] = v
	}
	p.mu.Unlock()
	if len(refs) == 0 {
		return nil
	}

	type entry struct {
		ref    string
		num    int
		target refTarget
	}
	entries := make([]entry, 0, len(refs))
	for ref, t := range refs {
		if n, ok := refNumber(ref); ok {
			entries = append(entries, entry{ref: ref, num: n, target: t})
		}
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].num < entries[j].num })
	if len(entries) > maxMarkAttempts {
		entries = entries[:maxMarkAttempts]
	}

	// Precompute frame viewport offsets once per distinct iframe instead of
	// repeating DOM.getFrameOwner / resolveNode for every element inside it.
	frameOffsets := make(map[string][2]float64)
	for _, e := range entries {
		if e.target.FrameID == "" {
			continue
		}
		if _, seen := frameOffsets[e.target.FrameID]; !seen {
			ox, oy := p.frameViewportOffset(c, e.target.FrameID, false)
			frameOffsets[e.target.FrameID] = [2]float64{ox, oy}
		}
	}

	const rectFn = `function() {
  const el = this.getBoundingClientRect ? this : this.parentElement;
  if (!el || !el.getBoundingClientRect) return '';
  const r = el.getBoundingClientRect();
  if (r.width <= 0 || r.height <= 0) return '';
  return JSON.stringify({x: r.left, y: r.top, w: r.width, h: r.height});
}`
	mctx, mcancel := context.WithTimeout(ctx, markBudget)
	defer mcancel()

	resolved := make([]screenshotMark, len(entries))
	jobs := make(chan int, len(entries))
	for i := range entries {
		jobs <- i
	}
	close(jobs)

	workers := markWorkers
	if len(entries) < workers {
		workers = len(entries)
	}
	var wg sync.WaitGroup
	wg.Add(workers)
	for w := 0; w < workers; w++ {
		go func() {
			defer wg.Done()
			for idx := range jobs {
				if mctx.Err() != nil {
					return
				}
				e := entries[idx]
				var raw string
				err := p.withNodeObject(mctx, e.target.SessionID, e.target.BackendDOMNodeID, func(c *cdpConn, objectID string) error {
					var res cdpEvalValueResult
					if err := c.callContext(mctx, e.target.SessionID, "Runtime.callFunctionOn", map[string]any{
						"objectId":            objectID,
						"functionDeclaration": rectFn,
						"returnByValue":       true,
					}, &res); err != nil {
						return err
					}
					raw = res.Result.Value
					return nil
				})
				if err != nil || strings.TrimSpace(raw) == "" {
					continue
				}
				var r struct {
					X float64 `json:"x"`
					Y float64 `json:"y"`
					W float64 `json:"w"`
					H float64 `json:"h"`
				}
				if json.Unmarshal([]byte(raw), &r) != nil || r.W <= 1 || r.H <= 1 {
					continue
				}
				off := frameOffsets[e.target.FrameID]
				x, y := r.X+off[0], r.Y+off[1]
				x0, y0 := max(0.0, x), max(0.0, y)
				x1, y1 := min(float64(viewW), x+r.W), min(float64(viewH), y+r.H)
				if x1-x0 < 2 || y1-y0 < 2 {
					continue
				}
				resolved[idx] = screenshotMark{Ref: e.ref, X: x0, Y: y0, W: x1 - x0, H: y1 - y0}
			}
		}()
	}
	wg.Wait()

	var marks []screenshotMark
	for _, m := range resolved {
		if m.Ref == "" {
			continue
		}
		marks = append(marks, m)
		if len(marks) >= maxMarkedElements {
			break
		}
	}
	return marks
}

// annotateScreenshotMarks draws each mark's box and an "eN" label chip onto a
// JPEG screenshot so the model can match what it sees to snapshot refs.
func annotateScreenshotMarks(jpegData []byte, marks []screenshotMark) ([]byte, error) {
	if len(marks) == 0 {
		return jpegData, nil
	}
	img, err := jpeg.Decode(bytes.NewReader(jpegData))
	if err != nil {
		return nil, fmt.Errorf("decode screenshot for marks: %w", err)
	}
	bounds := img.Bounds()
	rgba := image.NewRGBA(image.Rect(0, 0, bounds.Dx(), bounds.Dy()))
	draw.Draw(rgba, rgba.Bounds(), img, bounds.Min, draw.Src)

	face := basicfont.Face7x13
	for _, m := range marks {
		x0 := int(m.X - float64(bounds.Min.X))
		y0 := int(m.Y - float64(bounds.Min.Y))
		x1 := int(m.X + m.W - float64(bounds.Min.X))
		y1 := int(m.Y + m.H - float64(bounds.Min.Y))
		strokeRect(rgba, x0, y0, x1, y1, markBorderWidth, markBoxColor)

		textW := font.MeasureString(face, m.Ref).Ceil()
		chipW := textW + markLabelPadX*2
		chipX := x0
		if chipX+chipW > rgba.Bounds().Dx() {
			chipX = rgba.Bounds().Dx() - chipW
		}
		chipY := y0 - markLabelHeight - 1
		if chipY < 0 {
			chipY = y0
		}
		if chipX < 0 {
			chipX = 0
		}
		fillRect(rgba, chipX, chipY, chipX+chipW, chipY+markLabelHeight, markBoxColor)
		d := font.Drawer{
			Dst:  rgba,
			Src:  image.NewUniform(markLabelColor),
			Face: face,
			Dot:  fixed.P(chipX+markLabelPadX, chipY+markLabelHeight-3),
		}
		d.DrawString(m.Ref)
	}

	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, rgba, &jpeg.Options{Quality: screenshotQuality}); err != nil {
		return nil, fmt.Errorf("encode marked screenshot: %w", err)
	}
	return buf.Bytes(), nil
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func fillRect(img *image.RGBA, x0, y0, x1, y1 int, c color.RGBA) {
	x0 = clampInt(x0, 0, img.Bounds().Dx())
	y0 = clampInt(y0, 0, img.Bounds().Dy())
	x1 = clampInt(x1, 0, img.Bounds().Dx())
	y1 = clampInt(y1, 0, img.Bounds().Dy())
	if x1 <= x0 || y1 <= y0 {
		return
	}
	draw.Draw(img, image.Rect(x0, y0, x1, y1), image.NewUniform(c), image.Point{}, draw.Src)
}

func strokeRect(img *image.RGBA, x0, y0, x1, y1, thickness int, c color.RGBA) {
	if thickness < 1 {
		thickness = 1
	}
	fillRect(img, x0, y0, x1, y0+thickness, c)
	fillRect(img, x0, y1-thickness, x1, y1, c)
	fillRect(img, x0, y0, x0+thickness, y1, c)
	fillRect(img, x1-thickness, y0, x1, y1, c)
}
