package browser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
)

var errBrowserNotRunning = errors.New("browser is not running")

type cdpEvalValueResult struct {
	Result struct {
		Value string `json:"value"`
	} `json:"result"`
	ExceptionDetails *struct {
		Text string `json:"text"`
	} `json:"exceptionDetails"`
}

type cdpEvalObjectResult struct {
	Result struct {
		ObjectID string `json:"objectId"`
	} `json:"result"`
	ExceptionDetails *struct {
		Text string `json:"text"`
	} `json:"exceptionDetails"`
}

func (c *cdpConn) evalValue(ctx context.Context, sessionID, expr string) (string, error) {
	var res cdpEvalValueResult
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

func (c *cdpConn) evalObject(ctx context.Context, sessionID, expr string) (string, error) {
	var res cdpEvalObjectResult
	if err := c.callContext(ctx, sessionID, "Runtime.evaluate", map[string]any{
		"expression":    expr,
		"returnByValue": false,
	}, &res); err != nil {
		return "", err
	}
	if res.ExceptionDetails != nil {
		return "", fmt.Errorf("script error: %s", res.ExceptionDetails.Text)
	}
	return res.Result.ObjectID, nil
}

// withNodeObject resolves backendID in sessionID to a remote object, calls fn,
// and releases the remote object afterwards (using an uncancellable release
// call so Chrome does not leak object handles on cancellation).
func (p *Page) withNodeObject(ctx context.Context, sessionID string, backendID int, fn func(c *cdpConn, objectID string) error) error {
	c := p.conn()
	if c == nil {
		return errBrowserNotRunning
	}
	var resolved struct {
		Object struct {
			ObjectID string `json:"objectId"`
		} `json:"object"`
	}
	if err := c.callContext(ctx, sessionID, "DOM.resolveNode", map[string]any{"backendNodeId": backendID}, &resolved); err != nil {
		return err
	}
	if resolved.Object.ObjectID == "" {
		return fmt.Errorf("node %d could not be resolved", backendID)
	}
	defer func() {
		_ = c.call(sessionID, "Runtime.releaseObject", map[string]any{"objectId": resolved.Object.ObjectID}, nil)
	}()
	return fn(c, resolved.Object.ObjectID)
}

func decodeJSResult(what, raw string, out any) error {
	if err := json.Unmarshal([]byte(raw), out); err != nil {
		return fmt.Errorf("%s: unexpected result %q", what, truncRunes(raw, 200))
	}
	return nil
}

type boundedLines struct {
	sb    strings.Builder
	limit int
	note  string
	count int
}

func (b *boundedLines) add(line string) bool {
	if b.sb.Len()+len(line)+1 > b.limit {
		b.sb.WriteString(b.note)
		b.sb.WriteByte('\n')
		return false
	}
	b.sb.WriteString(line)
	b.sb.WriteByte('\n')
	b.count++
	return true
}

func (b *boundedLines) String() string {
	return strings.TrimRight(b.sb.String(), "\n")
}

type layoutMetrics struct {
	CSSContentSize struct {
		Width  float64 `json:"width"`
		Height float64 `json:"height"`
	} `json:"cssContentSize"`
	ContentSize struct {
		Width  float64 `json:"width"`
		Height float64 `json:"height"`
	} `json:"contentSize"`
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

func (m layoutMetrics) visualViewport() (pageX, pageY, w, h float64, ok bool) {
	vp := m.CSSVisualViewport
	if vp.ClientWidth <= 0 || vp.ClientHeight <= 0 {
		vp = m.VisualViewport
	}
	if vp.ClientWidth <= 0 || vp.ClientHeight <= 0 {
		return 0, 0, 0, 0, false
	}
	return vp.PageX, vp.PageY, vp.ClientWidth, vp.ClientHeight, true
}

func (m layoutMetrics) contentSize() (w, h float64, ok bool) {
	w, h = m.CSSContentSize.Width, m.CSSContentSize.Height
	if w <= 0 || h <= 0 {
		w, h = m.ContentSize.Width, m.ContentSize.Height
	}
	return w, h, w > 0 && h > 0
}

func (p *Page) getLayoutMetrics(ctx context.Context) (layoutMetrics, error) {
	c := p.conn()
	if c == nil {
		return layoutMetrics{}, errBrowserNotRunning
	}
	var m layoutMetrics
	if err := c.callContext(ctx, p.SessionID, "Page.getLayoutMetrics", nil, &m); err != nil {
		return layoutMetrics{}, err
	}
	return m, nil
}

// paddedClip computes a padded, clamped bounding box around rect inside
// [0, boundW] x [0, boundH] capped at pickScreenshotMaxWidthCSS x pickScreenshotMaxHeightCSS.
func paddedClip(rect ElementRect, boundW, boundH float64) (x0, y0, w, h float64, ok bool) {
	x0 = math.Max(0, rect.X-pickScreenshotPaddingCSS)
	y0 = math.Max(0, rect.Y-pickScreenshotPaddingCSS)
	x1 := math.Min(boundW, rect.X+rect.Width+pickScreenshotPaddingCSS)
	y1 := math.Min(boundH, rect.Y+rect.Height+pickScreenshotPaddingCSS)
	w, h = x1-x0, y1-y0
	if w < 8 || h < 8 {
		return 0, 0, 0, 0, false
	}
	if w > pickScreenshotMaxWidthCSS {
		cx := x0 + w/2
		w = pickScreenshotMaxWidthCSS
		x0 = math.Max(0, math.Min(boundW-w, cx-w/2))
	}
	if h > pickScreenshotMaxHeightCSS {
		cy := y0 + h/2
		h = pickScreenshotMaxHeightCSS
		y0 = math.Max(0, math.Min(boundH-h, cy-h/2))
	}
	return x0, y0, w, h, true
}

func (p *Page) storeSnapshot(text string, refs map[string]refTarget, asBaseline bool) {
	p.mu.Lock()
	p.refs = refs
	if asBaseline {
		p.lastSnapshot = text
	}
	p.mu.Unlock()
}

// forEachChildSession invokes fn once per distinct non-empty child frame
// session (skipping the main page session). Returning false stops iteration.
func (p *Page) forEachChildSession(children []frameMeta, fn func(cf frameMeta) bool) {
	seen := map[string]bool{p.SessionID: true}
	for _, cf := range children {
		if cf.SessionID == "" || seen[cf.SessionID] {
			continue
		}
		seen[cf.SessionID] = true
		if !fn(cf) {
			return
		}
	}
}

// withScopePage waits for any active user takeover BEFORE acquiring opMu
// (preserving the non-blocking panel invariant), resolves the scope's page, and
// invokes fn with opMu held. fn must NOT call waitReadyUnlocked/sleepUnlocked.
func (m *Manager) withScopePage(ctx context.Context, fn func(p *Page) error) error {
	if _, err := m.waitIfTakenOver(ctx); err != nil {
		return err
	}
	scope := ScopeFromContext(ctx)
	m.opMu.Lock()
	defer m.opMu.Unlock()
	page, err := m.ensurePageForScopeLocked(scope)
	if err != nil {
		return err
	}
	return fn(page)
}

// Shared JS snippets embedded into CDP evaluations across inspect/read/page.
const (
	jsDeepAt = `function deepAt(doc, x, y) {
    let el = doc.elementFromPoint(x, y);
    let guard = 0;
    while (el && el.shadowRoot && guard++ < 8) {
      const inner = el.shadowRoot.elementFromPoint(x, y);
      if (!inner || inner === el) break;
      el = inner;
    }
    return el;
  }`

	jsIsVisible = `const isVisible = (el) => {
      if (el.hidden) return false;
      const cs = win.getComputedStyle(el);
      if (cs.display === 'none' || cs.visibility === 'hidden') return false;
      const r = el.getBoundingClientRect();
      return r.width > 0 || r.height > 0;
    };`

	jsWalkSameOriginIframes = `for (const f of doc.querySelectorAll('iframe')) {
      try {
        const r = f.getBoundingClientRect();
        if (r.width < 2 || r.height < 2) continue;
        if (f.contentDocument) walk(f.contentDocument, depth + 1);
      } catch (e) {}
    }`
)

type crossOriginHop struct {
	CrossOrigin bool    `json:"crossOrigin"`
	FrameLeft   float64 `json:"frameLeft"`
	FrameTop    float64 `json:"frameTop"`
	FrameSrc    string  `json:"frameSrc"`
}

type frameDescentResult struct {
	sessionID string
	frameID   string
	frameURL  string
	curX      float64
	curY      float64
	offX      float64
	offY      float64
	raw       string
}

// descendFrames evaluates expr(curX, curY) starting from the main frame and
// follows cross-origin OOPIFs whenever the returned JSON reports crossOrigin:true.
func (p *Page) descendFrames(ctx context.Context, x, y float64, expr func(x, y float64) string) (frameDescentResult, error) {
	c := p.conn()
	if c == nil {
		return frameDescentResult{}, errBrowserNotRunning
	}
	p.mu.Lock()
	mainFrameID := p.mainFrameID
	p.mu.Unlock()
	res := frameDescentResult{
		sessionID: p.SessionID,
		frameID:   mainFrameID,
		curX:      x,
		curY:      y,
	}
	var framesCollected bool
	var childFrames []frameMeta
	for depth := 0; depth < maxInspectFrameDepth; depth++ {
		raw, err := p.evaluateInSessionCtx(ctx, res.sessionID, expr(res.curX, res.curY))
		if err != nil {
			return res, err
		}
		res.raw = raw
		if raw == "" {
			return res, nil
		}
		var hop crossOriginHop
		if json.Unmarshal([]byte(raw), &hop) != nil || !hop.CrossOrigin || !p.hasFrameSessions() {
			return res, nil
		}
		if !framesCollected {
			_, _, childFrames = p.collectFrames()
			framesCollected = true
		}
		child, ok := p.matchChildFrame(ctx, c, res.sessionID, res.curX, res.curY, hop.FrameSrc, childFrames)
		if !ok || child.SessionID == "" || child.SessionID == res.sessionID {
			return res, nil
		}
		res.offX += hop.FrameLeft
		res.offY += hop.FrameTop
		res.curX -= hop.FrameLeft
		res.curY -= hop.FrameTop
		res.sessionID = child.SessionID
		res.frameID = child.ID
		res.frameURL = child.URL
	}
	return res, nil
}
