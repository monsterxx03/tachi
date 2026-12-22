package browser

import "context"

// ActionCue describes an agent-driven spatial action (click, drag, hover, etc.)
// so the desktop browser panel can render a short-lived visual highlight where
// the AI acted.
type ActionCue struct {
	Scope string  `json:"scope,omitempty"`
	Kind  string  `json:"kind"` // click | dblclick | rightclick | hover | drag | type | scroll
	X     float64 `json:"x"`
	Y     float64 `json:"y"`
	ToX   float64 `json:"toX,omitempty"`
	ToY   float64 `json:"toY,omitempty"`
	PageW float64 `json:"pageW,omitempty"`
	PageH float64 `json:"pageH,omitempty"`
	Label string  `json:"label,omitempty"`
	Seq   int64   `json:"seq"`
}

// AddActionListener registers fn to be called whenever an AI tool performs a
// spatial action on a page (click, dblclick, rightclick, hover, drag, type, scroll).
func (m *Manager) AddActionListener(fn func(ActionCue)) {
	m.actionSubsMu.Lock()
	m.actionSubs = append(m.actionSubs, fn)
	m.actionSubsMu.Unlock()
}

func (m *Manager) emitActionCue(cue ActionCue) {
	m.actionSubsMu.RLock()
	subs := append([]func(ActionCue){}, m.actionSubs...)
	m.actionSubsMu.RUnlock()
	if len(subs) == 0 {
		return
	}
	cue.Seq = m.actionSeq.Add(1)
	for _, fn := range subs {
		fn(cue)
	}
}

func (p *Page) emitCue(ctx context.Context, kind, label string, x, y, toX, toY float64) {
	if !IsAgentContext(ctx) {
		return
	}
	pw, ph := p.pageDimensions()
	p.m.emitActionCue(ActionCue{
		Scope: p.Owner,
		Kind:  kind,
		X:     x,
		Y:     y,
		ToX:   toX,
		ToY:   toY,
		PageW: float64(pw),
		PageH: float64(ph),
		Label: label,
	})
}
