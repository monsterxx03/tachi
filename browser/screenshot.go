package browser

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"strings"
)

const (
	screenshotQuality       = 85
	screenshotMaxFullHeight = 8000 // CSS px cap so infinite-scroll pages cannot OOM Chrome
)

// ScreenshotOptions controls what Manager.Screenshot captures.
type ScreenshotOptions struct {
	Ref      string // optional element ref from the last snapshot; captures just that element
	FullPage bool   // capture the full scrollable page (ignored when Ref is set)
	Marks    bool   // overlay numbered eN boxes for visible snapshot refs (viewport captures only)
}

// ScreenshotResult holds the encoded screenshot bytes and page metadata.
type ScreenshotResult struct {
	Data      []byte
	MediaType string
	Title     string
	URL       string
	Width     int    // CSS viewport/capture width (matches BrowserAct x coordinate space)
	Height    int    // CSS viewport/capture height (matches BrowserAct y coordinate space)
	Clamped   bool   // true if a full-page capture was capped at screenshotMaxFullHeight
	Marks     int    // number of numbered eN boxes drawn onto a marks screenshot
	MarkError string // non-empty when marks were requested but drawing them failed
}

// Screenshot captures a JPEG image of the active page (visible viewport by
// default, or a specific element when Ref is set, or the full scrollable page
// when FullPage is true).
func (m *Manager) Screenshot(ctx context.Context, opts ScreenshotOptions) (*ScreenshotResult, error) {
	opts.Ref = strings.TrimSpace(opts.Ref)
	var out *ScreenshotResult
	err := m.withScopePage(ctx, func(page *Page) error {
		c := m.conn.Load()
		if c == nil {
			return errBrowserNotRunning
		}

		params := map[string]any{
			"format":  "jpeg",
			"quality": screenshotQuality,
		}
		var capW, capH int
		var clamped bool
		var err error

		switch {
		case opts.Ref != "":
			capW, capH, clamped, err = page.clipForRef(ctx, c, opts.Ref, params)
		case opts.FullPage:
			capW, capH, clamped, err = page.clipForFullPage(ctx, params)
		default:
			capW, capH = page.clipForViewport(ctx, params)
		}
		if err != nil {
			return err
		}

		var marks []screenshotMark
		if opts.Marks && opts.Ref == "" && !opts.FullPage && capW > 0 && capH > 0 {
			marks = page.markRects(ctx, capW, capH)
		}

		var res struct {
			Data string `json:"data"`
		}
		err = m.withScreencastPausedLocked(page, func() error {
			return c.callContext(ctx, page.SessionID, "Page.captureScreenshot", params, &res)
		})
		if err != nil {
			return fmt.Errorf("capture screenshot: %w", err)
		}
		data, err := base64.StdEncoding.DecodeString(res.Data)
		if err != nil {
			return fmt.Errorf("decode screenshot: %w", err)
		}
		var markErr string
		if len(marks) > 0 {
			if annotated, aerr := annotateScreenshotMarks(data, marks); aerr == nil {
				data = annotated
			} else {
				markErr = aerr.Error()
				marks = nil
			}
		}
		page.refreshInfo()
		page.mu.Lock()
		title, url := page.title, page.url
		page.mu.Unlock()
		out = &ScreenshotResult{
			Data:      data,
			MediaType: "image/jpeg",
			Title:     title,
			URL:       url,
			Width:     capW,
			Height:    capH,
			Clamped:   clamped,
			Marks:     len(marks),
			MarkError: markErr,
		}
		return nil
	})
	return out, err
}

func (p *Page) clipForRef(ctx context.Context, c *cdpConn, ref string, params map[string]any) (capW, capH int, clamped bool, err error) {
	// Scroll the element (and any ancestor iframes) into view so lazy content/styles
	// render, then read its top-level document-relative box for CDP's clip rectangle.
	if _, _, err := p.centerOfRef(ctx, ref); err != nil {
		return 0, 0, false, err
	}
	target, err := p.lookupRef(ref)
	if err != nil {
		return 0, 0, false, err
	}
	raw, err := p.callOnRef(ctx, ref, elementClipFn)
	if err != nil {
		return 0, 0, false, err
	}
	var box struct {
		Left float64 `json:"left"`
		Top  float64 `json:"top"`
		W    float64 `json:"w"`
		H    float64 `json:"h"`
	}
	if err := json.Unmarshal([]byte(raw), &box); err != nil || box.W <= 0 || box.H <= 0 {
		return 0, 0, false, fmt.Errorf("element %s has no visible area to screenshot", ref)
	}
	offX, offY := p.frameViewportOffset(c, target.FrameID, false)
	var scrollXY [2]float64
	if sraw, serr := p.evaluateCtx(ctx, "JSON.stringify([window.scrollX || 0, window.scrollY || 0])"); serr == nil {
		_ = json.Unmarshal([]byte(sraw), &scrollXY)
	}
	clipX := math.Max(0, box.Left+offX+scrollXY[0])
	clipY := math.Max(0, box.Top+offY+scrollXY[1])
	if box.H > screenshotMaxFullHeight {
		box.H = screenshotMaxFullHeight
		clamped = true
	}
	params["captureBeyondViewport"] = true
	params["clip"] = map[string]any{
		"x":      clipX,
		"y":      clipY,
		"width":  box.W,
		"height": box.H,
		"scale":  1,
	}
	return int(math.Round(box.W)), int(math.Round(box.H)), clamped, nil
}

func (p *Page) clipForFullPage(ctx context.Context, params map[string]any) (capW, capH int, clamped bool, err error) {
	metrics, err := p.getLayoutMetrics(ctx)
	if err != nil {
		return 0, 0, false, fmt.Errorf("screenshot layout metrics: %w", err)
	}
	w, h, ok := metrics.contentSize()
	if !ok {
		return 0, 0, false, fmt.Errorf("page has empty layout size")
	}
	if h > screenshotMaxFullHeight {
		h = screenshotMaxFullHeight
		clamped = true
	}
	params["captureBeyondViewport"] = true
	params["clip"] = map[string]any{
		"x":      0,
		"y":      0,
		"width":  w,
		"height": h,
		"scale":  1,
	}
	return int(math.Round(w)), int(math.Round(h)), clamped, nil
}

func (p *Page) clipForViewport(ctx context.Context, params map[string]any) (capW, capH int) {
	// Capture the visible viewport at scale=1 so screenshot pixel coordinates
	// align 1:1 with CSS viewport coordinates used by BrowserAct(x, y), even
	// on Retina/HiDPI displays.
	metrics, err := p.getLayoutMetrics(ctx)
	if err != nil {
		return 0, 0
	}
	px, py, w, h, ok := metrics.visualViewport()
	if !ok {
		return 0, 0
	}
	params["clip"] = map[string]any{
		"x":      px,
		"y":      py,
		"width":  w,
		"height": h,
		"scale":  1,
	}
	return int(math.Round(w)), int(math.Round(h))
}

const elementClipFn = `function() {
  const el = this.getBoundingClientRect ? this : this.parentElement;
  if (!el || !el.getBoundingClientRect) return '{}';
  const r = el.getBoundingClientRect();
  return JSON.stringify({
    left: r.left,
    top: r.top,
    w: r.width,
    h: r.height
  });
}`
