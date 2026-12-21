package browser

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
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
	Clamped   bool // true if a full-page capture was capped at screenshotMaxFullHeight
}

// Screenshot captures a JPEG image of the active page (visible viewport by
// default, or a specific element when Ref is set, or the full scrollable page
// when FullPage is true).
func (m *Manager) Screenshot(ctx context.Context, opts ScreenshotOptions) (*ScreenshotResult, error) {
	opts.Ref = strings.TrimSpace(opts.Ref)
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

	switch {
	case opts.Ref != "":
		// Scroll the element into view so lazy content/styles render, then read
		// its document-relative box for CDP's clip rectangle.
		if _, _, err := page.centerOfRef(opts.Ref); err != nil {
			return nil, err
		}
		raw, err := page.callOnRef(opts.Ref, elementClipFn)
		if err != nil {
			return nil, err
		}
		var box struct {
			X float64 `json:"x"`
			Y float64 `json:"y"`
			W float64 `json:"w"`
			H float64 `json:"h"`
		}
		if err := json.Unmarshal([]byte(raw), &box); err != nil || box.W <= 0 || box.H <= 0 {
			return nil, fmt.Errorf("element %s has no visible area to screenshot", opts.Ref)
		}
		if box.H > screenshotMaxFullHeight {
			box.H = screenshotMaxFullHeight
			clamped = true
		}
		params["captureBeyondViewport"] = true
		params["clip"] = map[string]any{
			"x":      box.X,
			"y":      box.Y,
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
		params["captureBeyondViewport"] = true
		params["clip"] = map[string]any{
			"x":      0,
			"y":      0,
			"width":  w,
			"height": h,
			"scale":  1,
		}
	}

	var res struct {
		Data string `json:"data"`
	}
	if err := c.callContext(ctx, page.SessionID, "Page.captureScreenshot", params, &res); err != nil {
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
		Clamped:   clamped,
	}, nil
}

const elementClipFn = `function() {
  const el = this.getBoundingClientRect ? this : this.parentElement;
  if (!el || !el.getBoundingClientRect) return '{}';
  const r = el.getBoundingClientRect();
  return JSON.stringify({
    x: Math.max(0, r.left + (window.scrollX || 0)),
    y: Math.max(0, r.top + (window.scrollY || 0)),
    w: r.width,
    h: r.height
  });
}`
