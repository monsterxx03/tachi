package browser

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

const (
	maxLinks      = 400
	maxFormFields = 120
)

// ReadElement returns details of one element, resolved from a snapshot ref:
// its tag, text, current value, link target and form state (checked, disabled,
// dropdown options). It answers "what does this element actually show" without
// shipping the whole page tree again.
func (m *Manager) ReadElement(ctx context.Context, ref string) (string, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return "", fmt.Errorf("ref is required (e.g. e12 from the last BrowserSnapshot)")
	}
	var out string
	err := m.withScopePage(ctx, func(page *Page) error {
		raw, err := page.callOnRef(ctx, ref, elementInfoFn)
		if err != nil {
			return err
		}
		var info elementInfo
		if err := decodeJSResult("read "+ref, raw, &info); err != nil {
			return err
		}
		out = formatElementInfo(ref, info)
		return nil
	})
	return out, err
}

const elementInfoFn = `function() {
  const el = this;
  const out = {tag: el.tagName ? el.tagName.toLowerCase() : '', attrs: {}};
  for (const a of ['role', 'type', 'name', 'href', 'src', 'target', 'placeholder', 'aria-label', 'title', 'alt']) {
    const v = el.getAttribute ? el.getAttribute(a) : null;
    if (v) out.attrs[a] = v;
  }
  if (out.attrs.href && el.href) out.attrs.href = el.href;
  if (out.attrs.src && el.src) out.attrs.src = el.src;
  const text = (el.innerText || el.textContent || '').trim();
  if (text) out.text = text.slice(0, 600);
  const tag = out.tag;
  if (tag === 'input' || tag === 'textarea' || tag === 'select') {
    const type = (el.type || '').toLowerCase();
    if (type === 'password') out.value = el.value ? '(filled, hidden)' : '';
    else out.value = (el.value || '').slice(0, 300);
  }
  if (typeof el.checked === 'boolean') out.checked = el.checked;
  if (el.disabled) out.disabled = true;
  if (tag === 'select') {
    out.options = Array.from(el.options).slice(0, 60).map(o => ({text: o.text.trim(), selected: o.selected}));
  }
  return JSON.stringify(out);
}`

type elementInfo struct {
	Tag      string            `json:"tag"`
	Attrs    map[string]string `json:"attrs"`
	Text     string            `json:"text"`
	Value    string            `json:"value"`
	Checked  *bool             `json:"checked"`
	Disabled bool              `json:"disabled"`
	Options  []struct {
		Text     string `json:"text"`
		Selected bool   `json:"selected"`
	} `json:"options"`
}

func formatElementInfo(ref string, info elementInfo) string {
	var b strings.Builder
	fmt.Fprintf(&b, "element %s\n", ref)
	if info.Tag != "" {
		fmt.Fprintf(&b, "tag: %s\n", info.Tag)
	}
	for _, a := range []string{"role", "type", "name", "href", "src", "target", "placeholder", "aria-label", "title", "alt"} {
		if v := info.Attrs[a]; v != "" {
			fmt.Fprintf(&b, "%s: %s\n", a, v)
		}
	}
	if info.Text != "" {
		fmt.Fprintf(&b, "text: %s\n", truncRunes(info.Text, 600))
	}
	if info.Value != "" {
		fmt.Fprintf(&b, "value: %q\n", info.Value)
	}
	if info.Checked != nil {
		fmt.Fprintf(&b, "checked: %t\n", *info.Checked)
	}
	if info.Disabled {
		b.WriteString("disabled: true\n")
	}
	if len(info.Options) > 0 {
		opts := make([]string, 0, len(info.Options))
		for _, o := range info.Options {
			if o.Selected {
				opts = append(opts, o.Text+" (selected)")
			} else {
				opts = append(opts, o.Text)
			}
		}
		fmt.Fprintf(&b, "options: %s\n", strings.Join(opts, " | "))
	}
	return strings.TrimRight(b.String(), "\n")
}

// Links lists the links on the page (visible text -> absolute URL), optionally
// filtered by query. It is the cheap way to answer "what can I click through
// to" without reading the whole tree.
func (m *Manager) Links(ctx context.Context, detail, query string) (string, error) {
	var links [][2]string
	err := m.withScopePage(ctx, func(page *Page) error {
		expr := "(" + linksFn + ")()"
		raw, err := page.evaluateCtx(ctx, expr)
		if err != nil {
			return err
		}
		if err := decodeJSResult("links", raw, &links); err != nil {
			return err
		}
		// Also collect links inside cross-origin OOPIFs.
		if _, _, children := page.collectFrames(); len(children) > 0 {
			seenPair := make(map[string]bool, len(links))
			for _, l := range links {
				seenPair[l[0]+"\t"+l[1]] = true
			}
			page.forEachChildSession(children, func(cf frameMeta) bool {
				if len(links) >= maxLinks {
					return false
				}
				subRaw, serr := page.evaluateInSessionCtx(ctx, cf.SessionID, expr)
				if serr != nil {
					return true
				}
				var sub [][2]string
				if json.Unmarshal([]byte(subRaw), &sub) != nil {
					return true
				}
				for _, l := range sub {
					key := l[0] + "\t" + l[1]
					if seenPair[key] {
						continue
					}
					seenPair[key] = true
					links = append(links, l)
					if len(links) >= maxLinks {
						return false
					}
				}
				return true
			})
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	q := strings.ToLower(strings.TrimSpace(query))
	out := boundedLines{
		limit: detailCharLimit(detail),
		note:  "… (truncated; filter with query or use a bigger detail)",
	}
	for _, l := range links {
		text, href := l[0], l[1]
		if q != "" && !strings.Contains(strings.ToLower(text), q) && !strings.Contains(strings.ToLower(href), q) {
			continue
		}
		line := "- " + href
		if text != "" {
			line = fmt.Sprintf("- %q -> %s", text, href)
		}
		if !out.add(line) {
			break
		}
	}
	if out.count == 0 {
		if q != "" {
			return fmt.Sprintf("(no links matching %q)", query), nil
		}
		return "(no links on this page)", nil
	}
	return out.String(), nil
}

var linksFn = fmt.Sprintf(`function() {
  const out = [];
  const seen = new Set();
  const walk = (doc, depth) => {
    if (!doc || depth > 4 || out.length >= %d) return;
    const win = doc.defaultView || window;
    %s
    for (const a of doc.querySelectorAll('a[href]')) {
      if (!isVisible(a)) continue;
      const href = a.href || '';
      if (!href || href.indexOf('javascript:') === 0) continue;
      const text = (a.innerText || a.getAttribute('aria-label') || a.title || '').trim().replace(/\s+/g, ' ');
      const line = text + '\t' + href;
      if (seen.has(line)) continue;
      seen.add(line);
      out.push([text.slice(0, 120), href]);
      if (out.length >= %d) return;
    }
    %s
  };
  walk(document, 0);
  return JSON.stringify(out);
}`, maxLinks, jsIsVisible, maxLinks, jsWalkSameOriginIframes)

// FormFields lists the fillable controls on the page with their labels,
// current values and state, so the model can see what a form already holds
// before acting on it. Refs come from BrowserSnapshot.
func (m *Manager) FormFields(ctx context.Context, detail string) (string, error) {
	var fields []formField
	err := m.withScopePage(ctx, func(page *Page) error {
		expr := "(" + formFieldsFn + ")()"
		raw, err := page.evaluateCtx(ctx, expr)
		if err != nil {
			return err
		}
		if err := decodeJSResult("forms", raw, &fields); err != nil {
			return err
		}
		// Also collect form fields inside cross-origin OOPIFs.
		if _, _, children := page.collectFrames(); len(children) > 0 {
			page.forEachChildSession(children, func(cf frameMeta) bool {
				if len(fields) >= maxFormFields {
					return false
				}
				subRaw, serr := page.evaluateInSessionCtx(ctx, cf.SessionID, expr)
				if serr != nil {
					return true
				}
				var sub []formField
				if json.Unmarshal([]byte(subRaw), &sub) != nil {
					return true
				}
				fields = append(fields, sub...)
				if len(fields) > maxFormFields {
					fields = fields[:maxFormFields]
					return false
				}
				return true
			})
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	if len(fields) == 0 {
		return "(no form fields on this page)", nil
	}
	out := boundedLines{
		limit: detailCharLimit(detail),
		note:  "… (truncated; pass a bigger detail)",
	}
	for _, f := range fields {
		if !out.add(f.format()) {
			break
		}
	}
	return out.String(), nil
}

var formFieldsFn = fmt.Sprintf(`function() {
  const out = [];
  const walk = (doc, depth) => {
    if (!doc || depth > 4 || out.length >= %d) return;
    const win = doc.defaultView || window;
    %s
    const labelFor = (el) => {
      let l = el.getAttribute('aria-label') || el.getAttribute('placeholder') || '';
      if (!l && el.id) {
        try {
          const lab = doc.querySelector('label[for="' + CSS.escape(el.id) + '"]');
          if (lab) l = lab.innerText;
        } catch (e) {}
      }
      if (!l && el.closest) {
        const wrap = el.closest('label');
        if (wrap) l = wrap.innerText;
      }
      if (!l) l = el.getAttribute('name') || '';
      return (l || '').trim().replace(/\s+/g, ' ').slice(0, 100);
    };
    for (const el of doc.querySelectorAll('input, textarea, select')) {
      const tag = el.tagName.toLowerCase();
      const type = (el.type || '').toLowerCase();
      if (tag === 'input' && type === 'hidden') continue;
      if (!isVisible(el)) continue;
      const f = {tag: tag, type: tag === 'select' ? '' : type, label: labelFor(el)};
      if (tag === 'select') {
        f.value = Array.from(el.selectedOptions).map(o => o.text.trim()).join(', ');
        f.options = Array.from(el.options).slice(0, 40).map(o => o.text.trim());
      } else if (type === 'checkbox' || type === 'radio') {
        f.checked = el.checked;
      } else {
        f.value = type === 'password' ? (el.value ? '(filled)' : '') : (el.value || '').slice(0, 100);
      }
      if (el.disabled) f.disabled = true;
      out.push(f);
      if (out.length >= %d) return;
    }
    %s
  };
  walk(document, 0);
  return JSON.stringify(out);
}`, maxFormFields, jsIsVisible, maxFormFields, jsWalkSameOriginIframes)

type formField struct {
	Tag      string   `json:"tag"`
	Type     string   `json:"type"`
	Label    string   `json:"label"`
	Value    string   `json:"value"`
	Checked  *bool    `json:"checked"`
	Disabled bool     `json:"disabled"`
	Options  []string `json:"options"`
}

func (f formField) format() string {
	var b strings.Builder
	b.WriteString("- ")
	b.WriteString(f.Tag)
	if f.Type != "" && f.Type != f.Tag {
		fmt.Fprintf(&b, "(%s)", f.Type)
	}
	if f.Label != "" {
		fmt.Fprintf(&b, " %q", f.Label)
	}
	if f.Checked != nil {
		if *f.Checked {
			b.WriteString(" [checked]")
		} else {
			b.WriteString(" [unchecked]")
		}
	}
	if f.Value != "" && f.Checked == nil {
		fmt.Fprintf(&b, " value=%q", f.Value)
	}
	if len(f.Options) > 0 {
		fmt.Fprintf(&b, " options=[%s]", strings.Join(f.Options, " | "))
	}
	if f.Disabled {
		b.WriteString(" [disabled]")
	}
	return b.String()
}
