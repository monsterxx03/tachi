package browser

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"
)

// Action is one step of BrowserAct.
type Action struct {
	Type      string   `json:"type"` // click | dblclick | rightclick | hover | drag | type | press | scroll | select | check | uncheck | upload | dialog | back | forward | reload
	Ref       string   `json:"ref,omitempty"`
	ToRef     string   `json:"to_ref,omitempty"`    // drag destination element ref
	X         *float64 `json:"x,omitempty"`         // CSS viewport X coordinate (alternative to ref; drag start X)
	Y         *float64 `json:"y,omitempty"`         // CSS viewport Y coordinate (alternative to ref; drag start Y)
	ToX       *float64 `json:"to_x,omitempty"`      // drag destination CSS viewport X
	ToY       *float64 `json:"to_y,omitempty"`      // drag destination CSS viewport Y
	Button    string   `json:"button,omitempty"`    // click: left (default) | right | middle
	Steps     int      `json:"steps,omitempty"`     // drag: interpolation steps (default 12)
	Text      string   `json:"text,omitempty"`
	Key       string   `json:"key,omitempty"`
	Modifiers []string `json:"modifiers,omitempty"` // press only: cmd/ctrl/shift/alt
	Direction string   `json:"direction,omitempty"` // up | down | left | right
	Amount    float64  `json:"amount,omitempty"`
	Value     string   `json:"value,omitempty"` // select: option value
	Label     string   `json:"label,omitempty"` // select: option text
	Files     []string `json:"files,omitempty"` // upload: absolute paths on this machine
	Accept    *bool    `json:"accept,omitempty"` // dialog: true=OK, false=Cancel
}

type keyDef struct {
	Key  string
	Code string
	VK   int
	Text string
}

var specialKeys = map[string]keyDef{
	"enter":      {"Enter", "Enter", 13, "\r"},
	"tab":        {"Tab", "Tab", 9, ""},
	"escape":     {"Escape", "Escape", 27, ""},
	"esc":        {"Escape", "Escape", 27, ""},
	"backspace":  {"Backspace", "Backspace", 8, ""},
	"delete":     {"Delete", "Delete", 46, ""},
	"arrowup":    {"ArrowUp", "ArrowUp", 38, ""},
	"arrowdown":  {"ArrowDown", "ArrowDown", 40, ""},
	"arrowleft":  {"ArrowLeft", "ArrowLeft", 37, ""},
	"arrowright": {"ArrowRight", "ArrowRight", 39, ""},
	"home":       {"Home", "Home", 36, ""},
	"end":        {"End", "End", 35, ""},
	"pageup":     {"PageUp", "PageUp", 33, ""},
	"pagedown":   {"PageDown", "PageDown", 34, ""},
	"space":      {" ", "Space", 32, " "},
}

func (p *Page) conn() *cdpConn {
	return p.m.conn.Load()
}

// navigateStart sends Page.navigate without waiting for load completion so
// callers can release opMu before waiting.
func (p *Page) navigateStart(ctx context.Context, url string) error {
	c := p.conn()
	if c == nil {
		return fmt.Errorf("browser is not running")
	}
	var res struct {
		ErrorText string `json:"errorText"`
	}
	if err := c.callContext(ctx, p.SessionID, "Page.navigate", map[string]any{"url": url}, &res); err != nil {
		return err
	}
	if res.ErrorText != "" {
		return fmt.Errorf("navigate %s: %s", url, res.ErrorText)
	}
	return nil
}

func (p *Page) reloadStart(ctx context.Context) error {
	c := p.conn()
	if c == nil {
		return fmt.Errorf("browser is not running")
	}
	return c.callContext(ctx, p.SessionID, "Page.reload", nil, nil)
}

// historyDeltaStart navigates delta steps through session history (-1 back, +1
// forward) without waiting for load completion.
func (p *Page) historyDeltaStart(ctx context.Context, delta int) error {
	c := p.conn()
	if c == nil {
		return fmt.Errorf("browser is not running")
	}
	var res struct {
		CurrentIndex int `json:"currentIndex"`
		Entries      []struct {
			ID int64 `json:"id"`
		} `json:"entries"`
	}
	if err := c.callContext(ctx, p.SessionID, "Page.getNavigationHistory", nil, &res); err != nil {
		return err
	}
	idx := res.CurrentIndex + delta
	if idx < 0 || idx >= len(res.Entries) {
		return fmt.Errorf("no more history in that direction")
	}
	return c.callContext(ctx, p.SessionID, "Page.navigateToHistoryEntry", map[string]any{"entryId": res.Entries[idx].ID}, nil)
}

func (p *Page) reload(ctx context.Context) error {
	if err := p.reloadStart(ctx); err != nil {
		return err
	}
	p.waitReadyUnlocked(ctx, 15*time.Second)
	p.refreshInfo()
	return nil
}

func (p *Page) historyDelta(ctx context.Context, delta int) error {
	if err := p.historyDeltaStart(ctx, delta); err != nil {
		return err
	}
	p.waitReadyUnlocked(ctx, 15*time.Second)
	p.refreshInfo()
	return nil
}

func (p *Page) evaluate(expr string) (string, error) {
	return p.evaluateCtx(context.Background(), expr)
}

func (p *Page) evaluateCtx(ctx context.Context, expr string) (string, error) {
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
	if err := c.callContext(ctx, p.SessionID, "Runtime.evaluate", map[string]any{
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

// waitReady polls document.readyState until it is complete, the budget runs
// out, the tab disappears, or ctx is cancelled. Must be called WITHOUT opMu
// held so heavy pages never freeze panel input or tab switching.
func (p *Page) waitReady(ctx context.Context, budget time.Duration) {
	deadline := time.Now().Add(budget)
	for time.Now().Before(deadline) {
		if ctx.Err() != nil || !p.m.hasPage(p.TargetID) || p.hasPendingDialog() {
			return
		}
		state, err := p.evaluateCtx(ctx, "document.readyState")
		if err == nil && state == "complete" {
			return
		}
		sleepCtx(ctx, 100*time.Millisecond)
	}
}

// waitReadyUnlocked temporarily releases m.opMu while waiting for readyState so
// panel interactions (clicking tabs, closing tabs, scrolling) stay responsive
// during long page loads inside Act. Caller holds m.opMu.
func (p *Page) waitReadyUnlocked(ctx context.Context, budget time.Duration) {
	p.m.opMu.Unlock()
	p.waitReady(ctx, budget)
	p.m.opMu.Lock()
}

// sleepUnlocked temporarily releases m.opMu while sleeping. Caller holds m.opMu.
func (p *Page) sleepUnlocked(ctx context.Context, d time.Duration) {
	p.m.opMu.Unlock()
	sleepCtx(ctx, d)
	p.m.opMu.Lock()
}

func (p *Page) refreshInfo() {
	raw, err := p.evaluate("JSON.stringify({url: location.href, title: document.title})")
	if err != nil {
		return
	}
	var info struct {
		URL   string `json:"url"`
		Title string `json:"title"`
	}
	if json.Unmarshal([]byte(raw), &info) != nil {
		return
	}
	p.mu.Lock()
	p.url = info.URL
	p.title = info.Title
	p.mu.Unlock()
}

func (p *Page) innerText() (string, error) {
	return p.allVisibleText()
}

func (p *Page) axNodes() ([]axNode, error) {
	c := p.conn()
	if c == nil {
		return nil, fmt.Errorf("browser is not running")
	}
	var res struct {
		Nodes []axNode `json:"nodes"`
	}
	if err := c.call(p.SessionID, "Accessibility.getFullAXTree", nil, &res); err != nil {
		return nil, err
	}
	return res.Nodes, nil
}

func (p *Page) snapshot(detail, query string) (string, map[string]refTarget, error) {
	c := p.conn()
	if c == nil {
		return "", nil, fmt.Errorf("browser is not running")
	}
	mainID, _, childMetas := p.collectFrames()
	mainNodes, err := p.axNodesForFrame(c, p.SessionID, mainID, false)
	if err != nil {
		return "", nil, err
	}
	var children []childFrameAX
	byOwner := map[frameOwnerKey]*childFrameAX{}
	if len(childMetas) > 0 {
		children = make([]childFrameAX, 0, len(childMetas))
		for _, meta := range childMetas {
			isOOPIF := meta.SessionID != p.SessionID
			cnodes, cerr := p.axNodesForFrame(c, meta.SessionID, meta.ID, isOOPIF)
			if cerr != nil || len(cnodes) == 0 {
				continue
			}
			children = append(children, childFrameAX{meta: meta, nodes: cnodes})
		}
		for i := range children {
			cf := &children[i]
			if cf.meta.OwnerBackendID > 0 && cf.meta.ParentSession != "" {
				byOwner[frameOwnerKey{sessionID: cf.meta.ParentSession, backendID: cf.meta.OwnerBackendID}] = cf
			}
		}
	}
	text, refs := formatMultiFrameAX(mainNodes, p.SessionID, mainID, children, byOwner, detail, query)
	return text, refs, nil
}

func (p *Page) lookupRef(ref string) (refTarget, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if target, ok := p.refs[ref]; ok {
		if target.SessionID == "" {
			target.SessionID = p.SessionID
		}
		return target, nil
	}
	if target, ok := p.pickedRefs[ref]; ok {
		if target.SessionID == "" {
			target.SessionID = p.SessionID
		}
		return target, nil
	}
	return refTarget{}, fmt.Errorf("unknown element ref %q — take a fresh BrowserSnapshot first", ref)
}

func (p *Page) resolvePoint(ref string, x, y *float64) (float64, float64, error) {
	if strings.TrimSpace(ref) != "" {
		return p.centerOfRef(strings.TrimSpace(ref))
	}
	if x != nil && y != nil {
		return *x, *y, nil
	}
	return 0, 0, fmt.Errorf("requires ref or both x and y coordinates")
}

// doAction executes one BrowserAct step.
func (p *Page) doAction(ctx context.Context, a Action) error {
	switch strings.ToLower(a.Type) {
	case "click":
		return p.clickTarget(ctx, a.Ref, a.X, a.Y, a.Button)
	case "rightclick":
		return p.clickTarget(ctx, a.Ref, a.X, a.Y, "right")
	case "dblclick":
		return p.doubleClickTarget(ctx, a.Ref, a.X, a.Y)
	case "hover":
		return p.hoverTarget(ctx, a.Ref, a.X, a.Y)
	case "drag":
		return p.dragTarget(ctx, a)
	case "type":
		if strings.TrimSpace(a.Ref) != "" || (a.X != nil && a.Y != nil) {
			x, y, err := p.resolvePoint(a.Ref, a.X, a.Y)
			if err != nil {
				return err
			}
			p.emitCue(ctx, "type", "输入", x, y, 0, 0)
			p.mouseMove(x, y)
			p.mouseButton("mousePressed", x, y, "left")
			p.mouseButton("mouseReleased", x, y, "left")
			p.sleepUnlocked(ctx, 80*time.Millisecond)
		}
		p.insertText(a.Text)
		p.settle(ctx)
		return nil
	case "press":
		p.pressKeyMods(a.Key, a.Modifiers)
		p.settle(ctx)
		return nil
	case "scroll":
		if strings.TrimSpace(a.Ref) != "" && strings.TrimSpace(a.Direction) == "" {
			x, y, err := p.centerOfRef(strings.TrimSpace(a.Ref))
			if err == nil {
				p.emitCue(ctx, "scroll", "滚动", x, y, 0, 0)
			}
			return err
		}
		return p.scrollAt(ctx, a.Ref, a.X, a.Y, a.Direction, a.Amount)
	case "select":
		return p.selectRef(ctx, a.Ref, a.Value, a.Label)
	case "check":
		return p.checkRef(ctx, a.Ref, true)
	case "uncheck":
		return p.checkRef(ctx, a.Ref, false)
	case "upload":
		return p.uploadRef(ctx, a.Ref, a.Files)
	case "dialog":
		accept := a.Accept != nil && *a.Accept
		if err := p.handleDialog(ctx, accept, a.Text); err != nil {
			return err
		}
		p.settle(ctx)
		return nil
	case "back":
		return p.historyDelta(ctx, -1)
	case "forward":
		return p.historyDelta(ctx, 1)
	case "reload":
		return p.reload(ctx)
	default:
		return fmt.Errorf("unknown action type %q (want click, dblclick, rightclick, hover, drag, type, press, scroll, select, check, uncheck, upload, dialog, back, forward or reload)", a.Type)
	}
}

// settle gives the page a moment to react (navigation, re-render) before the
// next snapshot is taken, without holding opMu across the wait.
func (p *Page) settle(ctx context.Context) {
	p.sleepUnlocked(ctx, 200*time.Millisecond)
	p.waitReadyUnlocked(ctx, 5*time.Second)
}

// centerOfRef scrolls the element (and any ancestor iframes) to the viewport
// center and returns its center point in top-level CSS viewport pixels.
// Center, not top edge: scrollIntoViewIfNeeded aligns the element to the top,
// where a fixed site header covers it and the click lands on the header instead
// of the element.
func (p *Page) centerOfRef(ref string) (float64, float64, error) {
	if ref == "" {
		return 0, 0, fmt.Errorf("ref is required (take a fresh BrowserSnapshot first)")
	}
	target, err := p.lookupRef(ref)
	if err != nil {
		return 0, 0, err
	}
	c := p.conn()
	if c == nil {
		return 0, 0, fmt.Errorf("browser is not running")
	}

	// Scroll ancestor iframes into view first and compute their cumulative
	// top-level viewport offset.
	offX, offY := p.frameViewportOffset(c, target.FrameID, true)
	inChildFrame := len(p.ancestorFrames(target.FrameID)) > 0

	var resolved struct {
		Object struct {
			ObjectID string `json:"objectId"`
		} `json:"object"`
	}
	if c.call(target.SessionID, "DOM.resolveNode", map[string]any{"backendNodeId": target.BackendDOMNodeID}, &resolved) == nil && resolved.Object.ObjectID != "" {
		defer func() {
			_ = c.call(target.SessionID, "Runtime.releaseObject", map[string]any{"objectId": resolved.Object.ObjectID}, nil)
		}()
		_ = c.call(target.SessionID, "Runtime.callFunctionOn", map[string]any{
			"objectId":            resolved.Object.ObjectID,
			"functionDeclaration": "function(){ const el = this.scrollIntoView ? this : this.parentElement; if (el && el.scrollIntoView) el.scrollIntoView({block:'center', inline:'center', behavior:'instant'}); }",
			"returnByValue":       true,
		}, nil)
		// Recompute ancestor offset in case scrolling the inner element also scrolled the outer page.
		if inChildFrame {
			offX, offY = p.frameViewportOffset(c, target.FrameID, false)
		}
		// getBoundingClientRect is always relative to the element's own frame
		// viewport (whether main frame, same-origin iframe, or OOPIF), so adding
		// offX/offY consistently produces exact top-level viewport coordinates.
		var rectRes struct {
			Result struct {
				Value string `json:"value"`
			} `json:"result"`
		}
		if c.call(target.SessionID, "Runtime.callFunctionOn", map[string]any{
			"objectId":            resolved.Object.ObjectID,
			"functionDeclaration": "function(){ const el = this.getBoundingClientRect ? this : this.parentElement; if (!el || !el.getBoundingClientRect) return ''; const r = el.getBoundingClientRect(); if (r.width <= 0 || r.height <= 0) return ''; return JSON.stringify([r.left + r.width/2, r.top + r.height/2]); }",
			"returnByValue":       true,
		}, &rectRes) == nil && rectRes.Result.Value != "" {
			var pt [2]float64
			if json.Unmarshal([]byte(rectRes.Result.Value), &pt) == nil {
				return pt[0] + offX, pt[1] + offY, nil
			}
		}
	} else {
		_ = c.call(target.SessionID, "DOM.scrollIntoViewIfNeeded", map[string]any{"backendNodeId": target.BackendDOMNodeID}, nil)
	}
	var box struct {
		Model struct {
			Border []float64 `json:"border"`
		} `json:"model"`
	}
	if err := c.call(target.SessionID, "DOM.getBoxModel", map[string]any{"backendNodeId": target.BackendDOMNodeID}, &box); err == nil && len(box.Model.Border) >= 8 {
		q := box.Model.Border
		cx, cy := (q[0]+q[2]+q[4]+q[6])/4, (q[1]+q[3]+q[5]+q[7])/4
		if target.SessionID != p.SessionID {
			cx += offX
			cy += offY
		}
		return cx, cy, nil
	}
	return 0, 0, fmt.Errorf("element %s has no clickable box (hidden or detached?)", ref)
}

// callOnRef resolves an element ref to a remote object in its owning CDP
// session (main page or OOPIF) and runs fnDecl with `this` bound to it.
func (p *Page) callOnRef(ref, fnDecl string, args ...any) (string, error) {
	target, err := p.lookupRef(ref)
	if err != nil {
		return "", err
	}
	c := p.conn()
	if c == nil {
		return "", fmt.Errorf("browser is not running")
	}
	var resolved struct {
		Object struct {
			ObjectID string `json:"objectId"`
		} `json:"object"`
	}
	if err := c.call(target.SessionID, "DOM.resolveNode", map[string]any{"backendNodeId": target.BackendDOMNodeID}, &resolved); err != nil {
		return "", fmt.Errorf("element %s is gone (take a fresh BrowserSnapshot): %w", ref, err)
	}
	if resolved.Object.ObjectID == "" {
		return "", fmt.Errorf("element %s is gone (take a fresh BrowserSnapshot)", ref)
	}
	defer func() {
		_ = c.call(target.SessionID, "Runtime.releaseObject", map[string]any{"objectId": resolved.Object.ObjectID}, nil)
	}()
	arguments := make([]map[string]any, 0, len(args))
	for _, a := range args {
		arguments = append(arguments, map[string]any{"value": a})
	}
	var res struct {
		Result struct {
			Value string `json:"value"`
		} `json:"result"`
		ExceptionDetails *struct {
			Text string `json:"text"`
		} `json:"exceptionDetails"`
	}
	params := map[string]any{
		"objectId":            resolved.Object.ObjectID,
		"functionDeclaration": fnDecl,
		"returnByValue":       true,
	}
	if len(arguments) > 0 {
		params["arguments"] = arguments
	}
	if err := c.call(target.SessionID, "Runtime.callFunctionOn", params, &res); err != nil {
		return "", err
	}
	if res.ExceptionDetails != nil {
		return "", fmt.Errorf("script error: %s", res.ExceptionDetails.Text)
	}
	return res.Result.Value, nil
}

func (p *Page) clickTarget(ctx context.Context, ref string, xPtr, yPtr *float64, button string) error {
	x, y, err := p.resolvePoint(ref, xPtr, yPtr)
	if err != nil {
		return err
	}
	btn := strings.ToLower(strings.TrimSpace(button))
	if btn == "" {
		btn = "left"
	}
	switch btn {
	case "left", "right", "middle":
	default:
		return fmt.Errorf("unknown mouse button %q (want left, right or middle)", button)
	}
	cueKind, cueLabel := "click", "点击"
	if btn == "right" {
		cueKind, cueLabel = "rightclick", "右键"
	}
	p.emitCue(ctx, cueKind, cueLabel, x, y, 0, 0)
	p.mouseMove(x, y)
	p.mouseButton("mousePressed", x, y, btn)
	p.mouseButton("mouseReleased", x, y, btn)
	p.settle(ctx)
	return nil
}

func (p *Page) doubleClickTarget(ctx context.Context, ref string, xPtr, yPtr *float64) error {
	x, y, err := p.resolvePoint(ref, xPtr, yPtr)
	if err != nil {
		return err
	}
	p.emitCue(ctx, "dblclick", "双击", x, y, 0, 0)
	p.mouseMove(x, y)
	p.mouseButtonAt("mousePressed", x, y, "left", 1)
	p.mouseButtonAt("mouseReleased", x, y, "left", 1)
	p.mouseButtonAt("mousePressed", x, y, "left", 2)
	p.mouseButtonAt("mouseReleased", x, y, "left", 2)
	p.settle(ctx)
	return nil
}

func (p *Page) hoverTarget(ctx context.Context, ref string, xPtr, yPtr *float64) error {
	x, y, err := p.resolvePoint(ref, xPtr, yPtr)
	if err != nil {
		return err
	}
	p.emitCue(ctx, "hover", "悬停", x, y, 0, 0)
	p.mouseMove(x, y)
	// Hover menus usually open on the next animation frame.
	p.sleepUnlocked(ctx, 150*time.Millisecond)
	return nil
}

func (p *Page) dragTarget(ctx context.Context, a Action) error {
	x1, y1, err := p.resolvePoint(a.Ref, a.X, a.Y)
	if err != nil {
		return fmt.Errorf("drag start: %w", err)
	}
	x2, y2, err := p.resolvePoint(a.ToRef, a.ToX, a.ToY)
	if err != nil {
		return fmt.Errorf("drag destination (to_ref or to_x/to_y): %w", err)
	}
	steps := a.Steps
	if steps <= 0 {
		steps = 12
	}
	if steps < 2 {
		steps = 2
	}
	if steps > 40 {
		steps = 40
	}
	p.emitCue(ctx, "drag", "拖拽", x1, y1, x2, y2)
	p.mouseMove(x1, y1)
	p.mouseButtonFull("mousePressed", x1, y1, "left", 1, 1)
	for i := 1; i <= steps; i++ {
		if ctx.Err() != nil {
			p.mouseButtonFull("mouseReleased", x1+(x2-x1)*float64(i-1)/float64(steps), y1+(y2-y1)*float64(i-1)/float64(steps), "left", 1, 0)
			return ctx.Err()
		}
		t := float64(i) / float64(steps)
		ix := x1 + (x2-x1)*t
		iy := y1 + (y2-y1)*t
		p.mouseMoveButtons(ix, iy, 1)
		sleepCtx(ctx, 12*time.Millisecond)
	}
	p.mouseButtonFull("mouseReleased", x2, y2, "left", 1, 0)
	p.settle(ctx)
	return nil
}

// selectOptionFn sets a native <select> to the option matching label (text) or
// value and fires input/change so frameworks notice.
const selectOptionFn = `function(value, label) {
  if (this.tagName !== 'SELECT') return 'notselect';
  const opts = Array.from(this.options);
  const norm = (s) => (s || '').trim().toLowerCase();
  let idx = -1;
  if (label) idx = opts.findIndex(o => norm(o.text) === norm(label));
  if (idx < 0 && label) idx = opts.findIndex(o => norm(o.text).includes(norm(label)));
  if (idx < 0 && value) idx = opts.findIndex(o => o.value === value);
  if (idx < 0 && value) idx = opts.findIndex(o => norm(o.text) === norm(value));
  if (idx < 0) return 'nooption:' + opts.slice(0, 40).map(o => o.text.trim()).join(' | ');
  this.selectedIndex = idx;
  this.dispatchEvent(new Event('input', {bubbles: true}));
  this.dispatchEvent(new Event('change', {bubbles: true}));
  return 'ok:' + this.options[idx].text.trim();
}`

func (p *Page) selectRef(ctx context.Context, ref, value, label string) error {
	if value == "" && label == "" {
		return fmt.Errorf("select requires value or label (the option's value or visible text)")
	}
	out, err := p.callOnRef(ref, selectOptionFn, value, label)
	if err != nil {
		return err
	}
	switch {
	case out == "notselect":
		return fmt.Errorf("element %s is not a native dropdown; click it to open it, then click the option in a follow-up action", ref)
	case strings.HasPrefix(out, "nooption:"):
		want := label
		if want == "" {
			want = value
		}
		return fmt.Errorf("element %s has no option matching %q; options: %s", ref, want, strings.TrimPrefix(out, "nooption:"))
	case strings.HasPrefix(out, "ok:"):
		p.settle(ctx)
		return nil
	default:
		return fmt.Errorf("select %s: unexpected result %q", ref, out)
	}
}

const controlStateFn = `function() {
  const tag = this.tagName ? this.tagName.toLowerCase() : '';
  return JSON.stringify({tag: tag, type: (this.type || '').toLowerCase(), checked: !!this.checked});
}`

func (p *Page) checkRef(ctx context.Context, ref string, want bool) error {
	out, err := p.callOnRef(ref, controlStateFn)
	if err != nil {
		return err
	}
	var st struct {
		Tag     string `json:"tag"`
		Type    string `json:"type"`
		Checked bool   `json:"checked"`
	}
	if err := json.Unmarshal([]byte(out), &st); err != nil {
		return fmt.Errorf("check %s: unexpected result %q", ref, out)
	}
	if st.Tag != "input" || (st.Type != "checkbox" && st.Type != "radio") {
		return fmt.Errorf("element %s is not a checkbox or radio button", ref)
	}
	if st.Checked == want {
		return nil
	}
	if !want && st.Type == "radio" {
		return fmt.Errorf("element %s is a radio button and cannot be unchecked; choose another option instead", ref)
	}
	x, y, err := p.centerOfRef(ref)
	if err != nil {
		return err
	}
	p.emitCue(ctx, "click", "勾选", x, y, 0, 0)
	p.mouseMove(x, y)
	p.mouseButton("mousePressed", x, y, "left")
	p.mouseButton("mouseReleased", x, y, "left")
	p.settle(ctx)
	return nil
}

func (p *Page) uploadRef(ctx context.Context, ref string, files []string) error {
	if len(files) == 0 {
		return fmt.Errorf("upload requires files: absolute paths on this machine")
	}
	for _, f := range files {
		st, err := os.Stat(f)
		if err != nil {
			return fmt.Errorf("upload %s: %w", f, err)
		}
		if st.IsDir() {
			return fmt.Errorf("upload %s: is a directory", f)
		}
	}
	out, err := p.callOnRef(ref, controlStateFn)
	if err != nil {
		return err
	}
	var st struct {
		Tag  string `json:"tag"`
		Type string `json:"type"`
	}
	if err := json.Unmarshal([]byte(out), &st); err != nil || st.Tag != "input" || st.Type != "file" {
		return fmt.Errorf("element %s is not a file upload input", ref)
	}
	target, err := p.lookupRef(ref)
	if err != nil {
		return err
	}
	c := p.conn()
	if c == nil {
		return fmt.Errorf("browser is not running")
	}
	if err := c.call(target.SessionID, "DOM.setFileInputFiles", map[string]any{
		"files": files, "backendNodeId": target.BackendDOMNodeID,
	}, nil); err != nil {
		return fmt.Errorf("upload %s: %w", ref, err)
	}
	p.settle(ctx)
	return nil
}

func (p *Page) scrollAt(ctx context.Context, ref string, xPtr, yPtr *float64, direction string, amount float64) error {
	if amount <= 0 {
		amount = 400
	}
	var dx, dy float64
	switch strings.ToLower(direction) {
	case "up":
		dy = -amount
	case "down", "":
		dy = amount
	case "left":
		dx = -amount
	case "right":
		dx = amount
	default:
		return fmt.Errorf("unknown scroll direction %q", direction)
	}
	var sx, sy float64
	if xPtr != nil && yPtr != nil {
		sx, sy = *xPtr, *yPtr
	} else if strings.TrimSpace(ref) != "" {
		cx, cy, err := p.centerOfRef(strings.TrimSpace(ref))
		if err != nil {
			return err
		}
		sx, sy = cx, cy
	} else {
		raw, err := p.evaluate("JSON.stringify({w: innerWidth, h: innerHeight})")
		if err != nil {
			return err
		}
		var sz struct {
			W float64 `json:"w"`
			H float64 `json:"h"`
		}
		_ = json.Unmarshal([]byte(raw), &sz)
		if sz.W == 0 || sz.H == 0 {
			sz.W, sz.H = 800, 600
		}
		sx, sy = sz.W/2, sz.H/2
	}
	p.emitCue(ctx, "scroll", "滚动", sx, sy, 0, 0)
	p.wheel(sx, sy, dx, dy)
	p.settle(ctx)
	return nil
}

const (
	pointerCDPTimeout     = 2 * time.Second
	inputCDPTimeout       = 5 * time.Second
	wheelCDPTimeout       = 1200 * time.Millisecond
	wheelFallbackCooldown = 10 * time.Second
	wheelJSTimeout        = 1500 * time.Millisecond
)

func (p *Page) mouseMove(x, y float64) {
	p.mouseMoveButtonsCtx(context.Background(), x, y, 0)
}

func (p *Page) mouseMoveButtons(x, y float64, buttons int) {
	p.mouseMoveButtonsCtx(context.Background(), x, y, buttons)
}

func (p *Page) mouseMoveButtonsCtx(ctx context.Context, x, y float64, buttons int) {
	c := p.conn()
	if c == nil {
		return
	}
	btn := "none"
	switch {
	case buttons&1 != 0:
		btn = "left"
	case buttons&2 != 0:
		btn = "right"
	case buttons&4 != 0:
		btn = "middle"
	}
	tctx, tcancel := context.WithTimeout(ctx, pointerCDPTimeout)
	defer tcancel()
	dctx, dcancel := p.withDialogCancel(tctx)
	defer dcancel()
	_ = c.callContext(dctx, p.SessionID, "Input.dispatchMouseEvent", map[string]any{
		"type": "mouseMoved", "x": x, "y": y, "button": btn, "buttons": buttons,
	}, nil)
}

func buttonBit(button string) int {
	switch button {
	case "right":
		return 2
	case "middle":
		return 4
	default:
		return 1
	}
}

func (p *Page) mouseButton(kind string, x, y float64, button string) {
	p.mouseButtonAt(kind, x, y, button, 1)
}

func (p *Page) mouseButtonAt(kind string, x, y float64, button string, count int) {
	buttons := 0
	if kind == "mousePressed" {
		buttons = buttonBit(button)
	}
	p.mouseButtonFull(kind, x, y, button, count, buttons)
}

func (p *Page) mouseButtonFull(kind string, x, y float64, button string, count, buttons int) {
	p.mouseButtonFullCtx(context.Background(), kind, x, y, button, count, buttons)
}

func (p *Page) mouseButtonFullCtx(ctx context.Context, kind string, x, y float64, button string, count, buttons int) {
	c := p.conn()
	if c == nil {
		return
	}
	if button == "" {
		button = "left"
	}
	if count <= 0 {
		count = 1
	}
	tctx, tcancel := context.WithTimeout(ctx, inputCDPTimeout)
	defer tcancel()
	dctx, dcancel := p.withDialogCancel(tctx)
	defer dcancel()
	_ = c.callContext(dctx, p.SessionID, "Input.dispatchMouseEvent", map[string]any{
		"type": kind, "x": x, "y": y, "button": button, "buttons": buttons, "clickCount": count,
	}, nil)
}

func (p *Page) wheel(x, y, dx, dy float64) {
	p.wheelCtx(context.Background(), x, y, dx, dy)
}

func (p *Page) wheelCtx(ctx context.Context, x, y, dx, dy float64) {
	c := p.conn()
	if c == nil {
		return
	}
	p.mu.Lock()
	useJS := time.Now().Before(p.wheelFallbackUntil)
	p.mu.Unlock()
	if useJS {
		p.scrollAtPointJS(ctx, x, y, dx, dy)
		return
	}
	tctx, tcancel := context.WithTimeout(ctx, wheelCDPTimeout)
	defer tcancel()
	dctx, dcancel := p.withDialogCancel(tctx)
	defer dcancel()
	err := c.callContext(dctx, p.SessionID, "Input.dispatchMouseEvent", map[string]any{
		"type": "mouseWheel", "x": x, "y": y, "deltaX": dx, "deltaY": dy,
	}, nil)
	if err != nil && ctx.Err() == nil && !p.hasPendingDialog() {
		// Chrome's --headless=new compositor can stall indefinitely on
		// mouseWheel acks; temporarily fall back to DOM scrollBy so the panel
		// stays smooth instead of blocking opMu for 30s.
		//
		// Tradeoff: the timed-out CDP mouseWheel was already written to the
		// socket, so if Chrome was merely slow rather than wedged, that single
		// event may still be applied late alongside the fallback scroll. We
		// accept a possible one-time extra scroll on transition into cooldown
		// rather than stalling all browser input for 30s.
		p.mu.Lock()
		p.wheelFallbackUntil = time.Now().Add(wheelFallbackCooldown)
		p.mu.Unlock()
		p.scrollAtPointJS(ctx, x, y, dx, dy)
	}
}

func (p *Page) scrollAtPointJS(ctx context.Context, x, y, dx, dy float64) {
	if ctx.Err() != nil {
		return
	}
	c := p.conn()
	if c == nil {
		return
	}
	sctx, scancel := context.WithTimeout(ctx, wheelJSTimeout)
	defer scancel()

	sessionID := p.SessionID
	curX, curY := x, y
	var framesCollected bool
	var childFrames []frameMeta

	for depth := 0; depth < maxInspectFrameDepth; depth++ {
		raw, err := p.evaluateInSessionCtx(sctx, sessionID, scrollAtPointExpr(curX, curY, dx, dy))
		if err != nil || raw == "" {
			return
		}
		var res struct {
			CrossOrigin bool    `json:"crossOrigin"`
			FrameLeft   float64 `json:"frameLeft"`
			FrameTop    float64 `json:"frameTop"`
			FrameSrc    string  `json:"frameSrc"`
		}
		if json.Unmarshal([]byte(raw), &res) != nil || !res.CrossOrigin {
			return
		}
		if !p.hasFrameSessions() {
			return
		}
		if !framesCollected {
			_, _, childFrames = p.collectFrames()
			framesCollected = true
		}
		child, ok := p.matchChildFrame(sctx, c, sessionID, curX, curY, res.FrameSrc, childFrames)
		if !ok || child.SessionID == "" || child.SessionID == sessionID {
			return
		}
		curX -= res.FrameLeft
		curY -= res.FrameTop
		sessionID = child.SessionID
	}
}

func scrollAtPointExpr(x, y, dx, dy float64) string {
	return fmt.Sprintf(`(function(px, py, dx, dy) {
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
  function canScrollY(el, win, d) {
    if (!d || el.scrollHeight <= el.clientHeight + 1) return false;
    const ov = win.getComputedStyle(el).overflowY;
    if (ov !== 'auto' && ov !== 'scroll' && ov !== 'overlay') return false;
    return d > 0 ? (el.scrollTop + el.clientHeight < el.scrollHeight - 1) : (el.scrollTop > 0);
  }
  function canScrollX(el, win, d) {
    if (!d || el.scrollWidth <= el.clientWidth + 1) return false;
    const ov = win.getComputedStyle(el).overflowX;
    if (ov !== 'auto' && ov !== 'scroll' && ov !== 'overlay') return false;
    return d > 0 ? (el.scrollLeft + el.clientWidth < el.scrollWidth - 1) : (el.scrollLeft > 0);
  }
  let doc = document;
  let win = window;
  let cx = px, cy = py, ox = 0, oy = 0;
  let el = null;
  for (let depth = 0; depth < 6; depth++) {
    el = deepAt(doc, cx, cy);
    if (!el) break;
    const tag = (el.tagName || '').toLowerCase();
    if (tag === 'iframe' || tag === 'frame') {
      const r = el.getBoundingClientRect();
      const cs = win.getComputedStyle(el);
      const fl = r.left + (parseFloat(cs.borderLeftWidth) || 0) + (parseFloat(cs.paddingLeft) || 0);
      const ft = r.top + (parseFloat(cs.borderTopWidth) || 0) + (parseFloat(cs.paddingTop) || 0);
      let subDoc = null;
      try { subDoc = el.contentDocument; } catch (e) { subDoc = null; }
      if (subDoc && subDoc.documentElement) {
        ox += fl; oy += ft;
        cx -= fl; cy -= ft;
        doc = subDoc;
        win = subDoc.defaultView || win;
        continue;
      }
      return JSON.stringify({
        crossOrigin: true,
        frameLeft: fl + ox,
        frameTop: ft + oy,
        frameSrc: el.src || ''
      });
    }
    break;
  }
  while (el && el !== doc.body && el !== doc.documentElement) {
    if (canScrollY(el, win, dy) || canScrollX(el, win, dx)) {
      el.scrollBy(dx, dy);
      return JSON.stringify({crossOrigin: false, target: 'el'});
    }
    el = el.parentElement;
  }
  win.scrollBy(dx, dy);
  return JSON.stringify({crossOrigin: false, target: 'window'});
})(%g, %g, %g, %g)`, x, y, dx, dy)
}

func (p *Page) pressKey(name string) {
	c := p.conn()
	if c == nil {
		return
	}
	def, ok := specialKeys[strings.ToLower(strings.TrimSpace(name))]
	if !ok {
		// A single printable character is text, not a named key.
		if len([]rune(name)) == 1 {
			p.insertText(name)
			return
		}
		return
	}
	down := map[string]any{
		"type": "keyDown", "key": def.Key, "code": def.Code,
		"windowsVirtualKeyCode": def.VK, "nativeVirtualKeyCode": def.VK,
	}
	if def.Text != "" {
		down["text"] = def.Text
	}
	up := map[string]any{
		"type": "keyUp", "key": def.Key, "code": def.Code,
		"windowsVirtualKeyCode": def.VK, "nativeVirtualKeyCode": def.VK,
	}
	dctx, dcancel := p.withDialogCancel(context.Background())
	defer dcancel()
	_ = c.callContext(dctx, p.SessionID, "Input.dispatchKeyEvent", down, nil)
	_ = c.callContext(dctx, p.SessionID, "Input.dispatchKeyEvent", up, nil)
}

// modifierMask maps modifier names to CDP's Input modifier bitmask.
func modifierMask(mods []string) int {
	mask := 0
	for _, m := range mods {
		switch strings.ToLower(strings.TrimSpace(m)) {
		case "alt", "option":
			mask |= 1
		case "ctrl", "control":
			mask |= 2
		case "cmd", "command", "meta":
			mask |= 4
		case "shift":
			mask |= 8
		}
	}
	return mask
}

// pressKeyMods presses a key with modifier keys held (e.g. cmd+a). Without
// modifiers it falls back to pressKey.
func (p *Page) pressKeyMods(name string, mods []string) {
	mask := modifierMask(mods)
	if mask == 0 {
		p.pressKey(name)
		return
	}
	c := p.conn()
	if c == nil {
		return
	}
	def, ok := specialKeys[strings.ToLower(strings.TrimSpace(name))]
	if !ok {
		r := []rune(name)
		if len(r) != 1 {
			return
		}
		ch := string(r[0])
		d := keyDef{Key: ch, VK: int(r[0])}
		switch {
		case r[0] >= 'a' && r[0] <= 'z':
			d.Code = "Key" + strings.ToUpper(ch)
			d.VK = int(r[0] - 'a' + 'A')
		case r[0] >= 'A' && r[0] <= 'Z':
			d.Code = "Key" + ch
		case r[0] >= '0' && r[0] <= '9':
			d.Code = "Digit" + ch
		}
		def = d
	}
	down := map[string]any{
		"type": "keyDown", "key": def.Key, "code": def.Code,
		"windowsVirtualKeyCode": def.VK, "nativeVirtualKeyCode": def.VK,
		"modifiers": mask,
	}
	// Preserve text for Shift-only special keys (e.g. Shift+Enter newline in
	// textareas); omit text when Alt/Ctrl/Cmd is held.
	if def.Text != "" && mask&(1|2|4) == 0 {
		down["text"] = def.Text
	}
	up := map[string]any{
		"type": "keyUp", "key": def.Key, "code": def.Code,
		"windowsVirtualKeyCode": def.VK, "nativeVirtualKeyCode": def.VK,
		"modifiers": mask,
	}
	// Browser-level shortcuts (cmd/ctrl+a, cmd/ctrl+z, ...) are not reachable from a
	// raw key event in headless Chrome; the editing command is the one that
	// actually selects/undoes in the focused field.
	if mask&(2|4) != 0 {
		switch strings.ToLower(strings.TrimSpace(name)) {
		case "a":
			down["commands"] = []string{"selectAll"}
		case "z":
			if mask&8 != 0 {
				down["commands"] = []string{"redo"}
			} else {
				down["commands"] = []string{"undo"}
			}
		case "y":
			down["commands"] = []string{"redo"}
		case "c":
			down["commands"] = []string{"copy"}
		case "x":
			down["commands"] = []string{"cut"}
		case "v":
			down["commands"] = []string{"paste"}
		}
	}
	dctx, dcancel := p.withDialogCancel(context.Background())
	defer dcancel()
	_ = c.callContext(dctx, p.SessionID, "Input.dispatchKeyEvent", down, nil)
	_ = c.callContext(dctx, p.SessionID, "Input.dispatchKeyEvent", up, nil)
}

// copySelection reads the current text selection (never reading password inputs).
// When cut is true and non-empty text is selected inside an editable control, it
// also deletes the selection.
func (p *Page) copySelection(cut bool) (string, error) {
	const fn = `(function(doCut){
		const el = document.activeElement;
		if (el && (el.tagName === 'INPUT' || el.tagName === 'TEXTAREA')) {
			const type = (el.type || '').toLowerCase();
			if (type === 'password') return '';
			const start = el.selectionStart, end = el.selectionEnd;
			if (typeof start === 'number' && typeof end === 'number' && end > start) {
				const txt = el.value.slice(start, end);
				if (doCut && !el.readOnly && !el.disabled) {
					el.setRangeText('', start, end, 'start');
					el.dispatchEvent(new Event('input', {bubbles: true}));
				}
				return txt;
			}
		}
		const sel = window.getSelection ? window.getSelection() : null;
		const txt = sel ? sel.toString() : '';
		if (doCut && txt) {
			try { document.execCommand('delete'); } catch (e) {}
		}
		return txt;
	})`
	arg := "false"
	if cut {
		arg = "true"
	}
	return p.evaluate(fn + "(" + arg + ")")
}

func (p *Page) insertText(text string) {
	if text == "" {
		return
	}
	c := p.conn()
	if c == nil {
		return
	}
	_ = c.call(p.SessionID, "Input.insertText", map[string]any{"text": text}, nil)
}

func (p *Page) applyViewport(vp Viewport) {
	c := p.conn()
	if c == nil || vp.Width <= 0 || vp.Height <= 0 {
		return
	}
	if p.m.isAttached() && !p.Claimed {
		// Resize Tachi's dedicated Chrome window to match the desktop panel so
		// headed Chrome's screencast surface has the exact same aspect ratio
		// (no top/bottom letterboxing). Never resize the user's own Chrome
		// window for Claimed tabs.
		p.fitWindowToViewport(vp)
	}
	_ = c.call(p.SessionID, "Emulation.setDeviceMetricsOverride", map[string]any{
		"width":             vp.Width,
		"height":            vp.Height,
		"screenWidth":       vp.Width,
		"screenHeight":      vp.Height,
		"deviceScaleFactor": vp.DPR,
		"mobile":            false,
	}, nil)
}

func (p *Page) fitWindowToViewport(vp Viewport) {
	c := p.conn()
	if c == nil {
		return
	}
	var win struct {
		WindowID int `json:"windowId"`
		Bounds   struct {
			WindowState string `json:"windowState"`
		} `json:"bounds"`
	}
	if err := c.call("", "Browser.getWindowForTarget", map[string]any{"targetId": p.TargetID}, &win); err != nil || win.WindowID == 0 {
		return
	}
	if win.Bounds.WindowState != "" && win.Bounds.WindowState != "normal" {
		return
	}
	overheadW, overheadH := 0, 88
	if raw, err := p.evaluate("JSON.stringify({w: Math.max(0, window.outerWidth - window.innerWidth), h: Math.max(0, window.outerHeight - window.innerHeight)})"); err == nil {
		var d struct {
			W int `json:"w"`
			H int `json:"h"`
		}
		if json.Unmarshal([]byte(raw), &d) == nil && d.H > 0 && d.H < 300 {
			overheadW, overheadH = d.W, d.H
		}
	}
	_ = c.call("", "Browser.setWindowBounds", map[string]any{
		"windowId": win.WindowID,
		"bounds": map[string]any{
			"width":  vp.Width + overheadW,
			"height": vp.Height + overheadH,
		},
	}, nil)
}

func (p *Page) clearViewport(ctx context.Context) {
	c := p.conn()
	if c == nil {
		return
	}
	_ = c.callContext(ctx, p.SessionID, "Emulation.clearDeviceMetricsOverride", nil, nil)
}
