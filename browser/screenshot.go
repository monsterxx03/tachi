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
}

// ScreenshotResult holds the encoded screenshot bytes and page metadata.
type ScreenshotResult struct {
	Data      []byte
	MediaType string
	Title     string
	URL       string
	Width     int  // CSS viewport/capture width (matches BrowserAct x coordinate space)
	Height    int  // CSS viewport/capture height (matches BrowserAct y coordinate space)
	Clamped   bool // true if a full-page capture was capped at screenshotMaxFullHeight
}

// Screenshot captures a JPEG image of the active page (visible viewport by
// default, or a specific element when Ref is set, or the full scrollable page
// when FullPage is true).
func (m *Manager) Screenshot(ctx context.Context, opts ScreenshotOptions) (*ScreenshotResult, error) {
	opts.Ref = strings.TrimSpace(opts.Ref)
	if _, err := m.waitIfTakenOver(ctx); err != nil {
		return nil, err
	}
	scope := ScopeFromContext(ctx)
	m.opMu.Lock()
	defer m.opMu.Unlock()
	page, err := m.ensurePageForScopeLocked(scope)
	if err != nil {
		return nil, err
	}
	c := m.conn.Load()
	if c == nil {
		return nil, fmt.Errorf("browser is not running")
	}

	params := map[string]any{
		"format":  "jpeg",
		"quality": screenshotQuality,
	}
	clamped := false
	var capW, capH int

	switch {
	case opts.Ref != "":
		// Scroll the element (and any ancestor iframes) into view so lazy content/styles
		// render, then read its top-level document-relative box for CDP's clip rectangle.
		if _, _, err := page.centerOfRef(opts.Ref); err != nil {
			return nil, err
		}
		target, err := page.lookupRef(opts.Ref)
		if err != nil {
			return nil, err
		}
		raw, err := page.callOnRef(opts.Ref, elementClipFn)
		if err != nil {
			return nil, err
		}
		var box struct {
			Left float64 `json:"left"`
			Top  float64 `json:"top"`
			W    float64 `json:"w"`
			H    float64 `json:"h"`
		}
		if err := json.Unmarshal([]byte(raw), &box); err != nil || box.W <= 0 || box.H <= 0 {
			return nil, fmt.Errorf("element %s has no visible area to screenshot", opts.Ref)
		}
		offX, offY := page.frameViewportOffset(c, target.FrameID, false)
		var scrollXY [2]float64
		if sraw, serr := page.evaluate("JSON.stringify([window.scrollX || 0, window.scrollY || 0])"); serr == nil {
			_ = json.Unmarshal([]byte(sraw), &scrollXY)
		}
		clipX := math.Max(0, box.Left+offX+scrollXY[0])
		clipY := math.Max(0, box.Top+offY+scrollXY[1])
		if box.H > screenshotMaxFullHeight {
			box.H = screenshotMaxFullHeight
			clamped = true
		}
		capW, capH = int(math.Round(box.W)), int(math.Round(box.H))
		params["captureBeyondViewport"] = true
		params["clip"] = map[string]any{
			"x":      clipX,
			"y":      clipY,
			"width":  box.W,
			"height": box.H,
			"scale":  1,
		}
	case opts.FullPage:
		var metrics struct {
			CSSContentSize struct {
				Width  float64 `json:"width"`
				Height float64 `json:"height"`
			} `json:"cssContentSize"`
			ContentSize struct {
				Width  float64 `json:"width"`
				Height float64 `json:"height"`
			} `json:"contentSize"`
		}
		if err := c.callContext(ctx, page.SessionID, "Page.getLayoutMetrics", nil, &metrics); err != nil {
			return nil, fmt.Errorf("screenshot layout metrics: %w", err)
		}
		w, h := metrics.CSSContentSize.Width, metrics.CSSContentSize.Height
		if w <= 0 || h <= 0 {
			w, h = metrics.ContentSize.Width, metrics.ContentSize.Height
		}
		if w <= 0 || h <= 0 {
			return nil, fmt.Errorf("page has empty layout size")
		}
		if h > screenshotMaxFullHeight {
			h = screenshotMaxFullHeight
			clamped = true
		}
		capW, capH = int(math.Round(w)), int(math.Round(h))
		params["captureBeyondViewport"] = true
		params["clip"] = map[string]any{
			"x":      0,
			"y":      0,
			"width":  w,
			"height": h,
			"scale":  1,
		}
	default:
		// Capture the visible viewport at scale=1 so screenshot pixel coordinates
		// align 1:1 with CSS viewport coordinates used by BrowserAct(x, y), even
		// on Retina/HiDPI displays.
		var metrics struct {
			CSSVisualViewport struct {
				PageX        float64 `json:"pageX"`
				PageY        float64 `json:"pageY"`
				ClientWidth  float64 `json:"clientWidth"`
				ClientHeight float64 `json:"clientHeight"`
			} `json:"cssVisualViewport"`
			VisualViewport struct {
				PageX        float64 `json:"pageX"`
				PageY        float64 `json:"pageY"`
				ClientWidth  float64 `json:"clientWidth"`
				ClientHeight float64 `json:"clientHeight"`
			} `json:"visualViewport"`
		}
		if err := c.callContext(ctx, page.SessionID, "Page.getLayoutMetrics", nil, &metrics); err == nil {
			vp := metrics.CSSVisualViewport
			if vp.ClientWidth <= 0 || vp.ClientHeight <= 0 {
				vp = metrics.VisualViewport
			}
			if vp.ClientWidth > 0 && vp.ClientHeight > 0 {
				capW, capH = int(math.Round(vp.ClientWidth)), int(math.Round(vp.ClientHeight))
				params["clip"] = map[string]any{
					"x":      vp.PageX,
					"y":      vp.PageY,
					"width":  vp.ClientWidth,
					"height": vp.ClientHeight,
					"scale":  1,
				}
			}
		}
	}

	var res struct {
		Data string `json:"data"`
	}
	err = m.withScreencastPausedLocked(page, func() error {
		return c.callContext(ctx, page.SessionID, "Page.captureScreenshot", params, &res)
	})
	if err != nil {
		return nil, fmt.Errorf("capture screenshot: %w", err)
	}
	data, err := base64.StdEncoding.DecodeString(res.Data)
	if err != nil {
		return nil, fmt.Errorf("decode screenshot: %w", err)
	}
	page.refreshInfo()
	page.mu.Lock()
	title, url := page.title, page.url
	page.mu.Unlock()
	return &ScreenshotResult{
		Data:      data,
		MediaType: "image/jpeg",
		Title:     title,
		URL:       url,
		Width:     capW,
		Height:    capH,
		Clamped:   clamped,
	}, nil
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
