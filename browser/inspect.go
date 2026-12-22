package browser

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/jpeg"
	"math"
	"net/url"
	"sort"
	"strings"
)

const (
	maxInspectFrameDepth       = 6
	maxPickedRefsPerPage       = 32
	pickScreenshotPaddingCSS   = 12
	pickScreenshotMaxWidthCSS  = 1200
	pickScreenshotMaxHeightCSS = 900
	pickScreenshotQuality      = 82
)

// ElementRect is an element's bounding box in top-level CSS viewport pixels.
type ElementRect struct {
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
	Width  float64 `json:"width"`
	Height float64 `json:"height"`
}

// ElementPreview is the lightweight hover-highlight payload returned while the
// user moves the pointer in element-picker mode.
type ElementPreview struct {
	Tag   string      `json:"tag"`
	Label string      `json:"label"`
	Rect  ElementRect `json:"rect"`
	PageW int         `json:"pageW,omitempty"`
	PageH int         `json:"pageH,omitempty"`
}

// PickedElement is the structured context extracted when the user clicks an
// element in element-picker mode to send it to the AI composer.
type PickedElement struct {
	Ref            string            `json:"ref,omitempty"`
	PageTitle      string            `json:"pageTitle,omitempty"`
	PageURL        string            `json:"pageUrl,omitempty"`
	FrameURL       string            `json:"frameUrl,omitempty"`
	Tag            string            `json:"tag"`
	Label          string            `json:"label"`
	Selector       string            `json:"selector"`
	Component      string            `json:"component,omitempty"`
	Text           string            `json:"text,omitempty"`
	LinkHref       string            `json:"linkHref,omitempty"`
	ContextText    string            `json:"contextText,omitempty"`
	Attrs          map[string]string `json:"attrs,omitempty"`
	Styles         map[string]string `json:"styles,omitempty"`
	HTML           string            `json:"html,omitempty"`
	Rect           ElementRect       `json:"rect"`
	ImageBase64    string            `json:"imageBase64,omitempty"`
	ImageMediaType string            `json:"imageMediaType,omitempty"`
	Source         string            `json:"source"`
	Summary        string            `json:"summary"`
}

// HoverElement locates the DOM element under top-level CSS viewport point
// (x, y) on the active tab for the caller's scope, returning its bounding box
// and short label for the panel's hover overlay. It does not mutate page state.
func (m *Manager) HoverElement(ctx context.Context, x, y float64) (*ElementPreview, error) {
	scope := ScopeFromContext(ctx)
	m.opMu.Lock()
	defer m.opMu.Unlock()
	if !m.alive() {
		return nil, nil
	}
	page := m.activePageForScopeLocked(scope)
	if page == nil {
		return nil, nil
	}
	return page.hoverElementLocked(ctx, x, y)
}

// PickElement inspects the DOM element under top-level CSS viewport point
// (x, y) on the active tab for the caller's scope, registers a reusable ref
// for BrowserAct/BrowserSnapshot, and returns a compact structured summary for
// the AI composer.
func (m *Manager) PickElement(ctx context.Context, x, y float64) (*PickedElement, error) {
	scope := ScopeFromContext(ctx)
	m.opMu.Lock()
	defer m.opMu.Unlock()
	if !m.alive() {
		return nil, fmt.Errorf("browser is not running")
	}
	page := m.activePageForScopeLocked(scope)
	if page == nil {
		return nil, fmt.Errorf("no active browser tab")
	}
	return page.pickElementLocked(ctx, x, y)
}

func (p *Page) pageDimensions() (int, int) {
	p.mu.Lock()
	pw, ph := p.deviceWidth, p.deviceHeight
	p.mu.Unlock()
	if (pw <= 0 || ph <= 0) && p.m != nil && p.m.viewportSet {
		pw, ph = p.m.viewport.Width, p.m.viewport.Height
	}
	return pw, ph
}

func (p *Page) hasFrameSessions() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.frameSessions) > 0
}

func (p *Page) registerPickedRef(target refTarget) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.pickedRefs == nil {
		p.pickedRefs = map[string]refTarget{}
	}
	p.pickSeq++
	ref := fmt.Sprintf("p%d", p.pickSeq)
	p.pickedRefs[ref] = target
	p.pickedOrder = append(p.pickedOrder, ref)
	for len(p.pickedOrder) > maxPickedRefsPerPage {
		old := p.pickedOrder[0]
		p.pickedOrder = p.pickedOrder[1:]
		delete(p.pickedRefs, old)
	}
	return ref
}

type hoverProbeResult struct {
	Found       bool        `json:"found"`
	CrossOrigin bool        `json:"crossOrigin"`
	Tag         string      `json:"tag"`
	Label       string      `json:"label"`
	Rect        ElementRect `json:"rect"`
	FrameLeft   float64     `json:"frameLeft"`
	FrameTop    float64     `json:"frameTop"`
	FrameSrc    string      `json:"frameSrc"`
}

func (p *Page) hoverElementLocked(ctx context.Context, x, y float64) (*ElementPreview, error) {
	c := p.conn()
	if c == nil {
		return nil, nil
	}
	sessionID := p.SessionID
	curX, curY := x, y
	var offX, offY float64
	var framesCollected bool
	var childFrames []frameMeta

	for depth := 0; depth < maxInspectFrameDepth; depth++ {
		raw, err := p.evaluateInSessionCtx(ctx, sessionID, hoverProbeExpr(curX, curY))
		if err != nil || raw == "" {
			return nil, nil
		}
		var res hoverProbeResult
		if json.Unmarshal([]byte(raw), &res) != nil || !res.Found {
			return nil, nil
		}
		if res.CrossOrigin && p.hasFrameSessions() {
			if !framesCollected {
				_, _, childFrames = p.collectFrames()
				framesCollected = true
			}
			if child, ok := p.matchChildFrame(ctx, c, sessionID, curX, curY, res.FrameSrc, childFrames); ok && child.SessionID != "" && child.SessionID != sessionID {
				offX += res.FrameLeft
				offY += res.FrameTop
				curX -= res.FrameLeft
				curY -= res.FrameTop
				sessionID = child.SessionID
				continue
			}
		}
		if res.Rect.Width <= 0 || res.Rect.Height <= 0 {
			return nil, nil
		}
		pw, ph := p.pageDimensions()
		return &ElementPreview{
			Tag:   res.Tag,
			Label: res.Label,
			Rect: ElementRect{
				X:      res.Rect.X + offX,
				Y:      res.Rect.Y + offY,
				Width:  res.Rect.Width,
				Height: res.Rect.Height,
			},
			PageW: pw,
			PageH: ph,
		}, nil
	}
	return nil, nil
}

type pickJSResult struct {
	Tag         string            `json:"tag"`
	Label       string            `json:"label"`
	Selector    string            `json:"selector"`
	Component   string            `json:"component"`
	Text        string            `json:"text"`
	LinkHref    string            `json:"linkHref"`
	ContextText string            `json:"contextText"`
	Attrs       map[string]string `json:"attrs"`
	Styles      map[string]string `json:"styles"`
	HTML        string            `json:"html"`
	Rect        ElementRect       `json:"rect"`
	FrameURL    string            `json:"frameUrl"`
}

func (p *Page) pickElementLocked(ctx context.Context, x, y float64) (*PickedElement, error) {
	c := p.conn()
	if c == nil {
		return nil, fmt.Errorf("browser is not running")
	}
	sessionID := p.SessionID
	p.mu.Lock()
	frameID := p.mainFrameID
	p.mu.Unlock()
	curX, curY := x, y
	var offX, offY float64
	var frameURL string
	var framesCollected bool
	var childFrames []frameMeta

	for depth := 0; depth < maxInspectFrameDepth; depth++ {
		raw, err := p.evaluateInSessionCtx(ctx, sessionID, hoverProbeExpr(curX, curY))
		if err != nil {
			return nil, fmt.Errorf("inspect element: %w", err)
		}
		var probe hoverProbeResult
		if json.Unmarshal([]byte(raw), &probe) != nil || !probe.Found {
			return nil, fmt.Errorf("no element found at (%.0f, %.0f)", x, y)
		}
		if probe.CrossOrigin && p.hasFrameSessions() {
			if !framesCollected {
				_, _, childFrames = p.collectFrames()
				framesCollected = true
			}
			if child, ok := p.matchChildFrame(ctx, c, sessionID, curX, curY, probe.FrameSrc, childFrames); ok && child.SessionID != "" && child.SessionID != sessionID {
				offX += probe.FrameLeft
				offY += probe.FrameTop
				curX -= probe.FrameLeft
				curY -= probe.FrameTop
				sessionID = child.SessionID
				frameID = child.ID
				frameURL = child.URL
				continue
			}
		}
		break
	}

	objectID, err := p.resolveElementObjectAt(ctx, c, sessionID, curX, curY)
	if err != nil || objectID == "" {
		if err != nil {
			return nil, fmt.Errorf("locate element: %w", err)
		}
		return nil, fmt.Errorf("no element found at (%.0f, %.0f)", x, y)
	}
	defer func() {
		_ = c.call(sessionID, "Runtime.releaseObject", map[string]any{"objectId": objectID}, nil)
	}()

	var ref string
	var described struct {
		Node struct {
			BackendNodeID int `json:"backendNodeId"`
		} `json:"node"`
	}
	if err := c.callContext(ctx, sessionID, "DOM.describeNode", map[string]any{"objectId": objectID}, &described); err == nil && described.Node.BackendNodeID > 0 {
		ref = p.registerPickedRef(refTarget{
			SessionID:        sessionID,
			FrameID:          frameID,
			BackendDOMNodeID: described.Node.BackendNodeID,
		})
	}

	var callRes struct {
		Result struct {
			Value string `json:"value"`
		} `json:"result"`
		ExceptionDetails *struct {
			Text string `json:"text"`
		} `json:"exceptionDetails"`
	}
	if err := c.callContext(ctx, sessionID, "Runtime.callFunctionOn", map[string]any{
		"objectId":            objectID,
		"functionDeclaration": pickElementDetailsFn,
		"returnByValue":       true,
	}, &callRes); err != nil {
		return nil, fmt.Errorf("read picked element: %w", err)
	}
	if callRes.ExceptionDetails != nil {
		return nil, fmt.Errorf("read picked element: %s", callRes.ExceptionDetails.Text)
	}
	var details pickJSResult
	if err := json.Unmarshal([]byte(callRes.Result.Value), &details); err != nil || details.Tag == "" {
		return nil, fmt.Errorf("failed to parse picked element")
	}

	p.refreshInfo()
	p.mu.Lock()
	pageTitle, pageURL := p.title, p.url
	p.mu.Unlock()
	if frameURL == "" && details.FrameURL != "" && details.FrameURL != pageURL {
		frameURL = details.FrameURL
	}

	rect := ElementRect{
		X:      math.Round(details.Rect.X + offX),
		Y:      math.Round(details.Rect.Y + offY),
		Width:  math.Round(details.Rect.Width),
		Height: math.Round(details.Rect.Height),
	}
	picked := &PickedElement{
		Ref:         ref,
		PageTitle:   pageTitle,
		PageURL:     pageURL,
		FrameURL:    frameURL,
		Tag:         details.Tag,
		Label:       details.Label,
		Selector:    details.Selector,
		Component:   details.Component,
		Text:        details.Text,
		LinkHref:    details.LinkHref,
		ContextText: details.ContextText,
		Attrs:       details.Attrs,
		Styles:      details.Styles,
		HTML:        details.HTML,
		Rect:        rect,
	}
	if imgB64 := p.capturePickedClipLocked(ctx, c, rect); imgB64 != "" {
		picked.ImageBase64 = imgB64
		picked.ImageMediaType = "image/jpeg"
	}
	picked.Source = formatPickedSource(pageURL)
	picked.Summary = formatPickedSummary(picked)
	return picked, nil
}

// capturePickedClipLocked captures a lightweight JPEG crop around a picked
// element's visible viewport rect without scrolling the page. When a live
// screencast frame is already cached for this page, it crops directly in memory
// to avoid calling Page.captureScreenshot concurrently with Page.startScreencast
// (which can stall Chrome's headless screencast compositor).
func (p *Page) capturePickedClipLocked(ctx context.Context, c *cdpConn, rect ElementRect) string {
	if c == nil || rect.Width < 4 || rect.Height < 4 {
		return ""
	}
	if p.m != nil {
		if b64 := p.cropFromCachedFrame(rect); b64 != "" {
			return b64
		}
	}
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
	if err := c.callContext(ctx, p.SessionID, "Page.getLayoutMetrics", nil, &metrics); err != nil {
		return ""
	}
	vp := metrics.CSSVisualViewport
	if vp.ClientWidth <= 0 || vp.ClientHeight <= 0 {
		vp = metrics.VisualViewport
	}
	if vp.ClientWidth <= 0 || vp.ClientHeight <= 0 {
		return ""
	}
	x0 := math.Max(0, rect.X-pickScreenshotPaddingCSS)
	y0 := math.Max(0, rect.Y-pickScreenshotPaddingCSS)
	x1 := math.Min(vp.ClientWidth, rect.X+rect.Width+pickScreenshotPaddingCSS)
	y1 := math.Min(vp.ClientHeight, rect.Y+rect.Height+pickScreenshotPaddingCSS)
	w := x1 - x0
	h := y1 - y0
	if w < 8 || h < 8 {
		return ""
	}
	if w > pickScreenshotMaxWidthCSS {
		cx := x0 + w/2
		w = pickScreenshotMaxWidthCSS
		x0 = math.Max(0, math.Min(vp.ClientWidth-w, cx-w/2))
	}
	if h > pickScreenshotMaxHeightCSS {
		cy := y0 + h/2
		h = pickScreenshotMaxHeightCSS
		y0 = math.Max(0, math.Min(vp.ClientHeight-h, cy-h/2))
	}
	var res struct {
		Data string `json:"data"`
	}
	call := func() error {
		return c.callContext(ctx, p.SessionID, "Page.captureScreenshot", map[string]any{
			"format":  "jpeg",
			"quality": pickScreenshotQuality,
			"clip": map[string]any{
				"x":      vp.PageX + x0,
				"y":      vp.PageY + y0,
				"width":  w,
				"height": h,
				"scale":  1,
			},
		}, &res)
	}
	var err error
	if p.m != nil {
		err = p.m.withScreencastPausedLocked(p, call)
	} else {
		err = call()
	}
	if err != nil {
		return ""
	}
	return res.Data
}

type subImager interface {
	SubImage(r image.Rectangle) image.Image
}

func (p *Page) cropFromCachedFrame(rect ElementRect) string {
	frame := p.m.cachedFrameForPage(p)
	if len(frame) == 0 {
		return ""
	}
	pw, ph := p.pageDimensions()
	if pw <= 0 || ph <= 0 {
		return ""
	}
	img, err := jpeg.Decode(bytes.NewReader(frame))
	if err != nil {
		return ""
	}
	si, ok := img.(subImager)
	if !ok {
		return ""
	}
	bounds := img.Bounds()
	imgW, imgH := float64(bounds.Dx()), float64(bounds.Dy())
	if imgW <= 0 || imgH <= 0 {
		return ""
	}
	pageW, pageH := float64(pw), float64(ph)
	x0 := math.Max(0, rect.X-pickScreenshotPaddingCSS)
	y0 := math.Max(0, rect.Y-pickScreenshotPaddingCSS)
	x1 := math.Min(pageW, rect.X+rect.Width+pickScreenshotPaddingCSS)
	y1 := math.Min(pageH, rect.Y+rect.Height+pickScreenshotPaddingCSS)
	w, h := x1-x0, y1-y0
	if w < 8 || h < 8 {
		return ""
	}
	if w > pickScreenshotMaxWidthCSS {
		cx := x0 + w/2
		w = pickScreenshotMaxWidthCSS
		x0 = math.Max(0, math.Min(pageW-w, cx-w/2))
	}
	if h > pickScreenshotMaxHeightCSS {
		cy := y0 + h/2
		h = pickScreenshotMaxHeightCSS
		y0 = math.Max(0, math.Min(pageH-h, cy-h/2))
	}
	sx, sy := imgW/pageW, imgH/pageH
	cropRect := image.Rect(
		bounds.Min.X+int(math.Floor(x0*sx)),
		bounds.Min.Y+int(math.Floor(y0*sy)),
		bounds.Min.X+int(math.Ceil((x0+w)*sx)),
		bounds.Min.Y+int(math.Ceil((y0+h)*sy)),
	).Intersect(bounds)
	if cropRect.Dx() < 8 || cropRect.Dy() < 8 {
		return ""
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, si.SubImage(cropRect), &jpeg.Options{Quality: pickScreenshotQuality}); err != nil {
		return ""
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

func (p *Page) evaluateInSessionCtx(ctx context.Context, sessionID, expr string) (string, error) {
	c := p.conn()
	if c == nil {
		return "", fmt.Errorf("browser is not running")
	}
	var res struct {
		Result struct {
			Value string `json:"value"`
		} `json:"result"`
		ExceptionDetails *struct {
			Text string `json:"text"`
		} `json:"exceptionDetails"`
	}
	if err := c.callContext(ctx, sessionID, "Runtime.evaluate", map[string]any{
		"expression":    expr,
		"returnByValue": true,
	}, &res); err != nil {
		return "", err
	}
	if res.ExceptionDetails != nil {
		return "", fmt.Errorf("script error: %s", res.ExceptionDetails.Text)
	}
	return res.Result.Value, nil
}

func (p *Page) resolveElementObjectAt(ctx context.Context, c *cdpConn, sessionID string, x, y float64) (string, error) {
	var res struct {
		Result struct {
			ObjectID string `json:"objectId"`
		} `json:"result"`
		ExceptionDetails *struct {
			Text string `json:"text"`
		} `json:"exceptionDetails"`
	}
	if err := c.callContext(ctx, sessionID, "Runtime.evaluate", map[string]any{
		"expression":    resolveElementExpr(x, y),
		"returnByValue": false,
	}, &res); err != nil {
		return "", err
	}
	if res.ExceptionDetails != nil {
		return "", fmt.Errorf("script error: %s", res.ExceptionDetails.Text)
	}
	return res.Result.ObjectID, nil
}

func (p *Page) matchChildFrame(ctx context.Context, c *cdpConn, parentSession string, x, y float64, frameSrc string, children []frameMeta) (frameMeta, bool) {
	if len(children) == 0 {
		return frameMeta{}, false
	}
	if objID, err := p.resolveElementObjectAt(ctx, c, parentSession, x, y); err == nil && objID != "" {
		defer func() {
			_ = c.call(parentSession, "Runtime.releaseObject", map[string]any{"objectId": objID}, nil)
		}()
		var desc struct {
			Node struct {
				BackendNodeID int `json:"backendNodeId"`
			} `json:"node"`
		}
		if c.callContext(ctx, parentSession, "DOM.describeNode", map[string]any{"objectId": objID}, &desc) == nil && desc.Node.BackendNodeID > 0 {
			for _, cf := range children {
				if cf.ParentSession == parentSession && cf.OwnerBackendID == desc.Node.BackendNodeID {
					return cf, true
				}
			}
		}
	}
	if frameSrc != "" {
		for _, cf := range children {
			if cf.ParentSession == parentSession && cf.URL == frameSrc {
				return cf, true
			}
		}
	}
	return frameMeta{}, false
}

func formatPickedSource(pageURL string) string {
	if u, err := url.Parse(strings.TrimSpace(pageURL)); err == nil && u.Host != "" {
		return "网页元素 · " + u.Host
	}
	return "网页元素"
}

func formatPickedSummary(el *PickedElement) string {
	var b strings.Builder
	headline := strings.TrimSpace(el.Label)
	if headline == "" {
		headline = el.Tag
	}
	b.WriteString(headline)

	if el.PageTitle != "" || el.PageURL != "" {
		b.WriteString("\n页面: ")
		switch {
		case el.PageTitle != "" && el.PageURL != "":
			fmt.Fprintf(&b, "%s (%s)", el.PageTitle, el.PageURL)
		case el.PageURL != "":
			b.WriteString(el.PageURL)
		default:
			b.WriteString(el.PageTitle)
		}
	}
	if el.FrameURL != "" && el.FrameURL != el.PageURL {
		fmt.Fprintf(&b, "\niframe: %s", el.FrameURL)
	}
	if el.Ref != "" {
		fmt.Fprintf(&b, "\n引用: %s（可直接用于 BrowserAct / BrowserSnapshot）", el.Ref)
	}
	if el.Selector != "" {
		fmt.Fprintf(&b, "\n选择器: %s", el.Selector)
	}
	if el.Component != "" {
		fmt.Fprintf(&b, "\n组件: %s", el.Component)
	}
	if el.Rect.Width > 0 && el.Rect.Height > 0 {
		fmt.Fprintf(&b, "\n位置尺寸: x=%.0f, y=%.0f, %.0f×%.0f", el.Rect.X, el.Rect.Y, el.Rect.Width, el.Rect.Height)
	}
	if el.Text != "" {
		fmt.Fprintf(&b, "\n文本: %s", truncRunes(el.Text, 300))
	}
	if el.LinkHref != "" && el.LinkHref != el.Attrs["href"] {
		fmt.Fprintf(&b, "\n链接: %s", truncRunes(el.LinkHref, 240))
	}
	if el.ContextText != "" && el.ContextText != el.Text {
		fmt.Fprintf(&b, "\n周边上下文: %s", truncRunes(el.ContextText, 240))
	}
	if len(el.Attrs) > 0 {
		attrOrder := []string{"id", "role", "type", "name", "data-testid", "aria-label", "placeholder", "href", "src", "title", "alt", "value", "class"}
		seen := map[string]bool{}
		var parts []string
		for _, k := range attrOrder {
			if v := strings.TrimSpace(el.Attrs[k]); v != "" {
				parts = append(parts, fmt.Sprintf("%s=%q", k, truncRunes(v, 120)))
				seen[k] = true
			}
		}
		var extra []string
		for k := range el.Attrs {
			if !seen[k] {
				extra = append(extra, k)
			}
		}
		sort.Strings(extra)
		for _, k := range extra {
			if v := strings.TrimSpace(el.Attrs[k]); v != "" {
				parts = append(parts, fmt.Sprintf("%s=%q", k, truncRunes(v, 120)))
			}
		}
		if len(parts) > 0 {
			fmt.Fprintf(&b, "\n属性: %s", strings.Join(parts, " | "))
		}
	}
	if len(el.Styles) > 0 {
		styleOrder := []string{
			"display", "position", "flex-direction", "justify-content", "align-items", "gap",
			"padding", "margin", "font-size", "font-weight", "color", "background-color", "border", "border-radius",
		}
		var parts []string
		for _, k := range styleOrder {
			if v := strings.TrimSpace(el.Styles[k]); v != "" {
				parts = append(parts, fmt.Sprintf("%s: %s", k, v))
			}
		}
		if len(parts) > 0 {
			fmt.Fprintf(&b, "\n样式: %s", strings.Join(parts, "; "))
		}
	}
	if el.HTML != "" {
		fmt.Fprintf(&b, "\nHTML: %s", el.HTML)
	}
	return b.String()
}

func hoverProbeExpr(x, y float64) string {
	return fmt.Sprintf(`(function(px, py) {
  function deepAt(doc, x, y) {
    let el = doc.elementFromPoint(x, y);
    let guard = 0;
    while (el && el.shadowRoot && guard++ < 8) {
      const inner = el.shadowRoot.elementFromPoint(x, y);
      if (!inner || inner === el) break;
      el = inner;
    }
    return el;
  }
  function shortLabel(el) {
    const tag = (el.tagName || '').toLowerCase();
    let head = tag;
    if (el.id) {
      head += '#' + el.id.slice(0, 24);
    } else if (typeof el.className === 'string' && el.className.trim()) {
      const cls = el.className.trim().split(/\s+/).filter(Boolean).slice(0, 2);
      if (cls.length) head += '.' + cls.join('.').slice(0, 32);
    }
    const text = (el.getAttribute && (el.getAttribute('aria-label') || el.getAttribute('placeholder')) || el.innerText || el.textContent || '').replace(/\s+/g, ' ').trim();
    if (text && tag !== 'html' && tag !== 'body') {
      const snip = text.length > 18 ? text.slice(0, 18) + '…' : text;
      return head + '「' + snip + '」';
    }
    return head;
  }
  let doc = document;
  let cx = px, cy = py, ox = 0, oy = 0;
  let el = null;
  for (let depth = 0; depth < 6; depth++) {
    el = deepAt(doc, cx, cy);
    if (!el) return JSON.stringify({found: false});
    const tag = (el.tagName || '').toLowerCase();
    if (tag === 'iframe' || tag === 'frame') {
      const r = el.getBoundingClientRect();
      const cs = (el.ownerDocument.defaultView || window).getComputedStyle(el);
      const fl = r.left + (parseFloat(cs.borderLeftWidth) || 0) + (parseFloat(cs.paddingLeft) || 0);
      const ft = r.top + (parseFloat(cs.borderTopWidth) || 0) + (parseFloat(cs.paddingTop) || 0);
      let subDoc = null;
      try { subDoc = el.contentDocument; } catch (e) { subDoc = null; }
      if (subDoc && subDoc.documentElement) {
        ox += fl; oy += ft;
        cx -= fl; cy -= ft;
        doc = subDoc;
        continue;
      }
      return JSON.stringify({
        found: true,
        crossOrigin: true,
        tag: tag,
        label: shortLabel(el),
        rect: {x: r.left + ox, y: r.top + oy, width: r.width, height: r.height},
        frameLeft: fl + ox,
        frameTop: ft + oy,
        frameSrc: el.src || ''
      });
    }
    break;
  }
  if (!el) return JSON.stringify({found: false});
  const r = el.getBoundingClientRect();
  return JSON.stringify({
    found: true,
    crossOrigin: false,
    tag: (el.tagName || '').toLowerCase(),
    label: shortLabel(el),
    rect: {x: r.left + ox, y: r.top + oy, width: r.width, height: r.height}
  });
})(%g, %g)`, x, y)
}

func resolveElementExpr(x, y float64) string {
	return fmt.Sprintf(`(function(px, py) {
  function deepAt(doc, x, y) {
    let el = doc.elementFromPoint(x, y);
    let guard = 0;
    while (el && el.shadowRoot && guard++ < 8) {
      const inner = el.shadowRoot.elementFromPoint(x, y);
      if (!inner || inner === el) break;
      el = inner;
    }
    return el;
  }
  let doc = document;
  let cx = px, cy = py;
  let el = null;
  for (let depth = 0; depth < 6; depth++) {
    el = deepAt(doc, cx, cy);
    if (!el) return null;
    const tag = (el.tagName || '').toLowerCase();
    if (tag === 'iframe' || tag === 'frame') {
      const r = el.getBoundingClientRect();
      const cs = (el.ownerDocument.defaultView || window).getComputedStyle(el);
      const fl = r.left + (parseFloat(cs.borderLeftWidth) || 0) + (parseFloat(cs.paddingLeft) || 0);
      const ft = r.top + (parseFloat(cs.borderTopWidth) || 0) + (parseFloat(cs.paddingTop) || 0);
      let subDoc = null;
      try { subDoc = el.contentDocument; } catch (e) { subDoc = null; }
      if (subDoc && subDoc.documentElement) {
        cx -= fl; cy -= ft;
        doc = subDoc;
        continue;
      }
    }
    break;
  }
  return el;
})(%g, %g)`, x, y)
}

const pickElementDetailsFn = `function() {
  const el = this;
  if (!el || !el.tagName) return '{}';
  const doc = el.ownerDocument || document;
  const win = doc.defaultView || window;
  const tag = el.tagName.toLowerCase();

  function cssEscape(s) {
    if (win.CSS && typeof win.CSS.escape === 'function') return win.CSS.escape(s);
    return String(s).replace(/([^a-zA-Z0-9_-])/g, '\\$1');
  }

  function buildSelector(node) {
    const parts = [];
    let cur = node;
    for (let depth = 0; cur && cur.nodeType === 1 && depth < 5; depth++) {
      const t = cur.tagName.toLowerCase();
      if (t === 'html') break;
      if (cur.id) {
        const idSel = '#' + cssEscape(cur.id);
        try {
          if (doc.querySelectorAll(idSel).length === 1) {
            parts.unshift(idSel);
            break;
          }
        } catch (e) {}
      }
      const testId = cur.getAttribute && cur.getAttribute('data-testid');
      if (testId) {
        const tidSel = '[data-testid="' + testId.replace(/"/g, '\\"') + '"]';
        try {
          if (doc.querySelectorAll(tidSel).length === 1) {
            parts.unshift(tidSel);
            break;
          }
        } catch (e) {}
      }
      let seg = t;
      if (typeof cur.className === 'string' && cur.className.trim()) {
        const cls = cur.className.trim().split(/\s+/).filter(c => c && !/^[:\[]/.test(c)).slice(0, 2);
        if (cls.length) seg += '.' + cls.map(cssEscape).join('.');
      }
      const parent = cur.parentElement;
      if (parent) {
        let sameTag = 0, idx = 0;
        for (let i = 0; i < parent.children.length; i++) {
          const ch = parent.children[i];
          if (ch.tagName === cur.tagName) {
            sameTag++;
            if (ch === cur) idx = sameTag;
          }
        }
        if (sameTag > 1) seg += ':nth-of-type(' + idx + ')';
      }
      parts.unshift(seg);
      if (t === 'body') break;
      try {
        if (doc.querySelectorAll(parts.join(' > ')).length === 1) break;
      } catch (e) {}
      cur = parent;
    }
    return parts.join(' > ');
  }

  function detectComponent(node) {
    try {
      let cur = node;
      for (let hops = 0; cur && hops < 12; hops++, cur = cur.parentElement) {
        const keys = Object.keys(cur);
        const fk = keys.find(k => k.startsWith('__reactFiber$') || k.startsWith('__reactInternalInstance$'));
        if (fk) {
          let fiber = cur[fk];
          for (let f = 0; fiber && f < 25; f++, fiber = fiber.return) {
            const tp = fiber.type;
            const name = tp && (typeof tp === 'function' ? (tp.displayName || tp.name) : (typeof tp === 'object' && tp ? (tp.displayName || (tp.render && (tp.render.displayName || tp.render.name))) : ''));
            if (name && name[0] === name[0].toUpperCase() && !/^Anonymous/.test(name)) {
              const src = fiber._debugSource;
              if (src && src.fileName) {
                return name + ' (' + src.fileName + (src.lineNumber ? ':' + src.lineNumber : '') + ')';
              }
              return name;
            }
          }
          break;
        }
        const vc = cur.__vueParentComponent;
        if (vc && vc.type) {
          const name = vc.type.name || vc.type.__name || '';
          const file = vc.type.__file || '';
          if (name || file) return name && file ? name + ' (' + file + ')' : (name || file);
        }
      }
    } catch (e) {}
    return '';
  }

  function computeRect(node) {
    const r = node.getBoundingClientRect();
    let ox = 0, oy = 0;
    let w = win;
    for (let guard = 0; guard < 6; guard++) {
      let fe = null;
      try { fe = w.frameElement; } catch (e) { fe = null; }
      if (!fe) break;
      const fr = fe.getBoundingClientRect();
      const fwin = (fe.ownerDocument && fe.ownerDocument.defaultView) || window;
      const fcs = fwin.getComputedStyle(fe);
      ox += fr.left + (parseFloat(fcs.borderLeftWidth) || 0) + (parseFloat(fcs.paddingLeft) || 0);
      oy += fr.top + (parseFloat(fcs.borderTopWidth) || 0) + (parseFloat(fcs.paddingTop) || 0);
      w = fwin;
    }
    return {x: r.left + ox, y: r.top + oy, width: r.width, height: r.height};
  }

  const attrs = {};
  for (const a of ['id', 'class', 'role', 'type', 'name', 'data-testid', 'aria-label', 'placeholder', 'href', 'src', 'title', 'alt']) {
    const v = el.getAttribute ? el.getAttribute(a) : null;
    if (v && v.trim()) attrs[a] = v.trim().slice(0, 200);
  }
  if (attrs.href && el.href) attrs.href = String(el.href).slice(0, 240);
  if (attrs.src && el.src) attrs.src = String(el.src).slice(0, 240);
  if (tag === 'input' || tag === 'textarea' || tag === 'select') {
    const tp = (el.type || '').toLowerCase();
    if (tp === 'password') {
      if (el.value) attrs.value = '(hidden)';
    } else if (el.value) {
      attrs.value = String(el.value).slice(0, 200);
    }
  }

  const text = (el.innerText || el.textContent || '').replace(/\s+/g, ' ').trim().slice(0, 400);

  // Enclosing link (e.g. clicking a cover <img> or icon inside an <a href>).
  let linkHref = '';
  let linkTitle = '';
  if (tag !== 'a' && el.closest) {
    const anchor = el.closest('a[href]');
    if (anchor) {
      if (anchor.href) linkHref = String(anchor.href).slice(0, 240);
      linkTitle = ((anchor.getAttribute && (anchor.getAttribute('title') || anchor.getAttribute('aria-label'))) || anchor.innerText || '').replace(/\s+/g, ' ').trim().slice(0, 120);
    }
  }

  // When the picked element itself carries little or no visible text (common for
  // <img>, <svg>, icons, thumbnails), walk up a few ancestors to grab the nearby
  // card/item title and summary text so the AI knows what it belongs to.
  let contextText = '';
  if (text.length < 8 && tag !== 'html' && tag !== 'body') {
    const vpArea = Math.max(1, (win.innerWidth || 1000) * (win.innerHeight || 800));
    let cur = el.parentElement;
    for (let depth = 0; cur && depth < 6; depth++, cur = cur.parentElement) {
      const ct = (cur.tagName || '').toLowerCase();
      if (ct === 'body' || ct === 'html' || ct === 'main') break;
      const cr = cur.getBoundingClientRect ? cur.getBoundingClientRect() : null;
      if (cr && cr.width * cr.height > vpArea * 0.65) break;
      const t = (cur.innerText || '').replace(/\s+/g, ' ').trim();
      if (t.length >= 4 && t.length <= 420 && t !== text) {
        contextText = t.slice(0, 240);
        // Stop once we reach a semantic item/card container or have enough context.
        if (ct === 'article' || ct === 'li' || ct === 'a' || ct === 'button' || ct === 'figure' || t.length >= 16) {
          break;
        }
      }
    }
    if (!contextText && linkTitle) contextText = linkTitle;
  }

  let label = tag;
  if (el.id) {
    label += '#' + el.id.slice(0, 24);
  } else if (typeof el.className === 'string' && el.className.trim()) {
    const cls = el.className.trim().split(/\s+/).filter(Boolean).slice(0, 2);
    if (cls.length) label += '.' + cls.join('.').slice(0, 32);
  }
  const shortText = (attrs['aria-label'] || attrs.placeholder || attrs.alt || attrs.title || text || linkTitle || contextText || '').trim();
  if (shortText && tag !== 'html' && tag !== 'body') {
    label += '「' + (shortText.length > 24 ? shortText.slice(0, 24) + '…' : shortText) + '」';
  }

  const styles = {};
  try {
    const cs = win.getComputedStyle(el);
    const keep = [
      'display', 'position', 'flex-direction', 'justify-content', 'align-items', 'gap',
      'padding', 'margin', 'font-size', 'font-weight', 'color', 'background-color', 'border', 'border-radius'
    ];
    for (const k of keep) {
      const v = (cs.getPropertyValue(k) || '').trim();
      if (!v) continue;
      if (k === 'position' && v === 'static') continue;
      if ((k === 'padding' || k === 'margin' || k === 'border-radius') && v === '0px') continue;
      if (k === 'gap' && (v === 'normal' || v === '0px')) continue;
      if (k === 'background-color' && (v === 'rgba(0, 0, 0, 0)' || v === 'transparent')) continue;
      if (k === 'border' && /^0px\b/.test(v)) continue;
      if ((k === 'flex-direction' || k === 'justify-content' || k === 'align-items') && !/flex|grid/.test(cs.display || '')) continue;
      if (k === 'font-weight' && (v === '400' || v === 'normal')) continue;
      styles[k] = v;
    }
  } catch (e) {}

  let html = '';
  try {
    const clone = el.cloneNode(true);
    const scrub = (node) => {
      if (!node || node.nodeType !== 1) return;
      if (node.attributes) {
        const drop = [];
        for (let i = 0; i < node.attributes.length; i++) {
          const name = node.attributes[i].name;
          if (/^on/i.test(name)) drop.push(name);
        }
        for (const name of drop) node.removeAttribute(name);
      }
      if (node.children) {
        const limit = Math.min(node.children.length, 20);
        for (let i = 0; i < limit; i++) scrub(node.children[i]);
      }
    };
    scrub(clone);
    html = (clone.outerHTML || '').replace(/\s+/g, ' ').replace(/data:[^"'\s>]{40,}/g, 'data:…').trim();
    if (html.length > 500) html = html.slice(0, 500) + '…';
  } catch (e) {}

  return JSON.stringify({
    tag: tag,
    label: label,
    selector: buildSelector(el),
    component: detectComponent(el),
    text: text,
    linkHref: linkHref,
    contextText: contextText,
    attrs: attrs,
    styles: styles,
    html: html,
    rect: computeRect(el),
    frameUrl: (doc.location && doc.location.href) || ''
  });
}`
