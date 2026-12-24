package browser

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// SelectOption is one option of a native <select> the panel's own dropdown offers.
type SelectOption struct {
	Index    int    `json:"index"`
	Label    string `json:"label"`
	Selected bool   `json:"selected"`
	Disabled bool   `json:"disabled,omitempty"`
}

// SelectInfo is what a panel press on a native single-line <select> reports: the
// options the panel draws in its own dropdown.
type SelectInfo struct {
	Options []SelectOption `json:"options"`
}

// PanelMouseDown handles a press that came from the browser panel (agent clicks
// never come through here). A left press on a native single-line <select> returns
// that select's options and does NOT dispatch the press:
//
// Chrome's own select popup is browser UI, not page content. In managed (headless)
// mode it is invisible to the screencast — a click on a dropdown looked dead — and
// in attach mode it is drawn in the user's daily Chrome window, which raises that
// window and steals focus (attach mode must never pull it forward). So the panel
// draws its own dropdown from this report and calls ChooseSelectOption when the
// reader picks a row.
//
// Anything else (other buttons, non-select elements, disabled selects, <select
// multiple> / size>1 listboxes which are rendered in the page itself, or a failed
// probe) dispatches mousePressed exactly as before and returns nil.
func (m *Manager) PanelMouseDown(ctx context.Context, x, y float64, button string, clickCount, buttons int) *SelectInfo {
	if button == "" {
		button = "left"
	}
	if clickCount <= 0 {
		clickCount = 1
	}
	var info *SelectInfo
	m.withPage(func(p *Page) {
		if button == "left" {
			if si, err := p.selectAtLocked(ctx, x, y); err == nil && si != nil {
				info = si
				return
			}
		}
		p.mouseButtonFullCtx(ctx, "mousePressed", x, y, button, clickCount, buttons)
	})
	return info
}

// ChooseSelectOption picks the option at index on the native single-line <select>
// under the panel click point (re-located now, so a page that re-rendered between
// opening the panel's dropdown and choosing still resolves the same spot) and
// fires input/change so framework-controlled selects (React/Vue) see the change.
func (m *Manager) ChooseSelectOption(ctx context.Context, x, y float64, index int) error {
	var chooseErr error
	m.withPage(func(p *Page) {
		desc, err := p.descendFrames(ctx, x, y, hoverProbeExpr)
		if err != nil {
			chooseErr = fmt.Errorf("locate select: %w", err)
			return
		}
		if strings.TrimSpace(desc.raw) == "" || desc.sessionID == "" {
			chooseErr = fmt.Errorf("no element at (%.0f, %.0f)", x, y)
			return
		}
		res, err := p.evaluateInSessionCtx(ctx, desc.sessionID, chooseSelectExpr(desc.curX, desc.curY, index))
		if err != nil {
			chooseErr = fmt.Errorf("choose option: %w", err)
			return
		}
		switch res {
		case "ok":
			return
		case "missing":
			chooseErr = fmt.Errorf("no dropdown at (%.0f, %.0f)", x, y)
		case "disabled":
			chooseErr = fmt.Errorf("option %d is disabled", index)
		case "bad":
			chooseErr = fmt.Errorf("option %d is out of range", index)
		default:
			chooseErr = fmt.Errorf("choose option: %s", res)
		}
	})
	return chooseErr
}

// selectAtLocked reports the native single-line <select> under (x, y), walking
// into iframes the same way PickElement does. Any probe failure is reported as an
// error the caller ignores (a broken probe must not make clicks dead).
func (p *Page) selectAtLocked(ctx context.Context, x, y float64) (*SelectInfo, error) {
	desc, err := p.descendFrames(ctx, x, y, hoverProbeExpr)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(desc.raw) == "" || desc.sessionID == "" {
		return nil, nil
	}
	raw, err := p.evaluateInSessionCtx(ctx, desc.sessionID, selectAtExpr(desc.curX, desc.curY))
	if err != nil {
		return nil, err
	}
	var probe struct {
		Found   bool           `json:"found"`
		Options []SelectOption `json:"options"`
	}
	if json.Unmarshal([]byte(raw), &probe) != nil || !probe.Found || len(probe.Options) == 0 {
		return nil, nil
	}
	return &SelectInfo{Options: probe.Options}, nil
}

// selectAtExpr reads the dropdown options at (px, py). Only single-line dropdowns
// qualify: a <select multiple> or size>1 listbox is an inline list in the page,
// whose visible options already receive ordinary clicks through the screencast.
func selectAtExpr(px, py float64) string {
	return fmt.Sprintf(`(function(px, py) {
  %s
  const el = deepAt(document, px, py);
  const sel = el && el.closest ? el.closest('select') : null;
  if (!sel || sel.disabled || sel.multiple || sel.size > 1) return JSON.stringify({found: false});
  const options = [];
  for (let i = 0; i < sel.options.length; i++) {
    const o = sel.options[i];
    options.push({
      index: i,
      label: ((o.label || o.textContent || '') + '').replace(/\s+/g, ' ').trim(),
      selected: !!o.selected,
      disabled: !!o.disabled
    });
  }
  if (options.length === 0) return JSON.stringify({found: false});
  return JSON.stringify({found: true, options: options});
})(%g, %g)`, jsDeepAt, px, py)
}

// chooseSelectExpr sets the option and fires the events a native pick would.
func chooseSelectExpr(px, py float64, index int) string {
	return fmt.Sprintf(`(function(px, py, idx) {
  %s
  const el = deepAt(document, px, py);
  const sel = el && el.closest ? el.closest('select') : null;
  if (!sel || sel.multiple || sel.size > 1) return 'missing';
  if (idx < 0 || idx >= sel.options.length) return 'bad';
  if (sel.options[idx].disabled) return 'disabled';
  sel.focus();
  const desc = Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, 'selectedIndex');
  if (desc && desc.set) desc.set.call(sel, idx); else sel.selectedIndex = idx;
  sel.dispatchEvent(new Event('input', { bubbles: true }));
  sel.dispatchEvent(new Event('change', { bubbles: true }));
  return 'ok';
})(%g, %g, %d)`, jsDeepAt, px, py, index)
}
