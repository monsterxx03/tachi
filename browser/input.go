package browser

import (
	"context"
)

// --- panel input (frames go out through SubscribeFrames; input comes back in) ---

// SetViewport tells Chrome the CSS viewport size the panel is drawing at.
func (m *Manager) SetViewport(width, height int, dpr float64) {
	if width <= 0 || height <= 0 {
		return
	}
	if dpr <= 0 || dpr > 4 {
		dpr = 1
	}
	vp := Viewport{Width: min(width, 3840), Height: min(height, 3840), DPR: dpr}
	m.opMu.Lock()
	defer m.opMu.Unlock()
	if m.viewportSet && m.viewport == vp {
		return
	}
	m.viewport = vp
	m.viewportSet = true
	if page := m.activePageLocked(); page != nil {
		page.applyViewport(vp)
	}
}

// MouseMoveButtonsContext dispatches a mouse move that cancels if ctx ends.
func (m *Manager) MouseMoveButtonsContext(ctx context.Context, x, y float64, buttons int) {
	m.withPage(func(p *Page) { p.mouseMoveButtonsCtx(ctx, x, y, buttons) })
}

// MouseDownAtContext dispatches a mouse press at (x, y) that cancels if ctx ends.
func (m *Manager) MouseDownAtContext(ctx context.Context, x, y float64, button string, clickCount, buttons int) {
	m.withPage(func(p *Page) { p.mouseButtonFullCtx(ctx, "mousePressed", x, y, button, clickCount, buttons) })
}

// MouseUpAtContext dispatches a mouse release at (x, y) that cancels if ctx ends.
func (m *Manager) MouseUpAtContext(ctx context.Context, x, y float64, button string, clickCount, buttons int) {
	m.withPage(func(p *Page) { p.mouseButtonFullCtx(ctx, "mouseReleased", x, y, button, clickCount, buttons) })
}

// WheelContext dispatches a scroll wheel at (x, y) that cancels if ctx ends
// and falls back to DOM scrolling if Chrome's mouseWheel compositor stalls.
func (m *Manager) WheelContext(ctx context.Context, x, y, deltaX, deltaY float64) {
	m.withPage(func(p *Page) { p.wheelCtx(ctx, x, y, deltaX, deltaY) })
}

// KeyPress dispatches a named key (Enter, Tab, Escape, Backspace, arrows…).
func (m *Manager) KeyPress(name string) {
	m.withPage(func(p *Page) { p.pressKey(name) })
}

// KeyPressMods dispatches a key with optional modifier names (cmd/ctrl/shift/alt).
func (m *Manager) KeyPressMods(name string, mods []string) {
	m.withPage(func(p *Page) { p.pressKeyMods(name, mods) })
}

// CopySelection returns the active page's current text selection (and deletes it
// when cut is true). Password input values are never returned.
func (m *Manager) CopySelection(cut bool) (string, error) {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	if !m.alive() {
		return "", nil
	}
	page := m.activePageLocked()
	if page == nil {
		return "", nil
	}
	return page.copySelection(cut)
}

// InsertText inserts text into the focused element.
func (m *Manager) InsertText(text string) {
	m.withPage(func(p *Page) { p.insertText(text) })
}

func (m *Manager) withPage(fn func(p *Page)) {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	if !m.alive() {
		return
	}
	page := m.activePageLocked()
	if page == nil {
		return
	}
	fn(page)
}
