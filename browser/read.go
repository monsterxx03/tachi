package browser

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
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
	if _, err := m.waitIfTakenOver(ctx); err != nil {
		return "", err
	}
	scope := ScopeFromContext(ctx)
	m.opMu.Lock()
	defer m.opMu.Unlock()
	page, err := m.ensurePageForScopeLocked(scope)
	if err != nil {
		return "", err
	}
	raw, err := page.callOnRef(ref, elementInfoFn)
	if err != nil {
		return "", err
	}
	var info elementInfo
	if err := json.Unmarshal([]byte(raw), &info); err != nil {
		return "", fmt.Errorf("read %s: unexpected result %q", ref, raw)
	}
	return formatElementInfo(ref, info), nil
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
	if _, err := m.waitIfTakenOver(ctx); err != nil {
		return "", err
	}
	scope := ScopeFromContext(ctx)
	m.opMu.Lock()
	defer m.opMu.Unlock()
	page, err := m.ensurePageForScopeLocked(scope)
	if err != nil {
		return "", err
	}
	raw, err := page.evaluate("(" + linksFn + ")()")
	if err != nil {
		return "", err
	}
	var links [][2]string
	if err := json.Unmarshal([]byte(raw), &links); err != nil {
		return "", fmt.Errorf("links: unexpected result %q", truncRunes(raw, 200))
	}
	// Also collect links inside cross-origin OOPIFs.
	if _, _, children := page.collectFrames(); len(children) > 0 {
		seenSess := map[string]bool{page.SessionID: true}
		seenPair := make(map[string]bool, len(links))
		for _, l := range links {
			seenPair[l[0]+"\t"+l[1]] = true
		}
		for _, cf := range children {
			if cf.SessionID == "" || seenSess[cf.SessionID] || len(links) >= 400 {
				continue
			}
			seenSess[cf.SessionID] = true
			subRaw, serr := page.evaluateInSession(cf.SessionID, "("+linksFn+")()")
			if serr != nil {
				continue
			}
			var sub [][2]string
			if json.Unmarshal([]byte(subRaw), &sub) != nil {
				continue
			}
			for _, l := range sub {
				key := l[0] + "\t" + l[1]
				if seenPair[key] {
					continue
				}
				seenPair[key] = true
				links = append(links, l)
				if len(links) >= 400 {
					break
				}
			}
		}
	}
	q := strings.ToLower(strings.TrimSpace(query))
	limit := detailCharLimit(detail)
	var b strings.Builder
	count := 0
	for _, l := range links {
		text, href := l[0], l[1]
		if q != "" && !strings.Contains(strings.ToLower(text), q) && !strings.Contains(strings.ToLower(href), q) {
			continue
		}
		line := "- " + href
		if text != "" {
			line = fmt.Sprintf("- %q -> %s", text, href)
		}
		if b.Len()+len(line)+1 > limit {
			b.WriteString("… (truncated; filter with query or use a bigger detail)\n")
			break
		}
		b.WriteString(line)
		b.WriteByte('\n')
		count++
	}
	if count == 0 {
		if q != "" {
			return fmt.Sprintf("(no links matching %q)", query), nil
		}
		return "(no links on this page)", nil
	}
	return strings.TrimRight(b.String(), "\n"), nil
}

const linksFn = `function() {
  const out = [];
  const seen = new Set();
  const walk = (doc, depth) => {
    if (!doc || depth > 4 || out.length >= 400) return;
    const win = doc.defaultView || window;
    const isVisible = (el) => {
      if (el.hidden) return false;
      const cs = win.getComputedStyle(el);
      if (cs.display === 'none' || cs.visibility === 'hidden') return false;
      const r = el.getBoundingClientRect();
      return r.width > 0 || r.height > 0;
    };
    for (const a of doc.querySelectorAll('a[href]')) {
      if (!isVisible(a)) continue;
      const href = a.href || '';
      if (!href || href.indexOf('javascript:') === 0) continue;
      const text = (a.innerText || a.getAttribute('aria-label') || a.title || '').trim().replace(/\s+/g, ' ');
      const line = text + '\t' + href;
      if (seen.has(line)) continue;
      seen.add(line);
      out.push([text.slice(0, 120), href]);
      if (out.length >= 400) return;
    }
    for (const f of doc.querySelectorAll('iframe')) {
      try {
        const r = f.getBoundingClientRect();
        if (r.width < 2 || r.height < 2) continue;
        if (f.contentDocument) walk(f.contentDocument, depth + 1);
      } catch (e) {}
    }
  };
  walk(document, 0);
  return JSON.stringify(out);
}`

// FormFields lists the fillable controls on the page with their labels,
// current values and state, so the model can see what a form already holds
// before acting on it. Refs come from BrowserSnapshot.
func (m *Manager) FormFields(ctx context.Context, detail string) (string, error) {
	if _, err := m.waitIfTakenOver(ctx); err != nil {
		return "", err
	}
	scope := ScopeFromContext(ctx)
	m.opMu.Lock()
	defer m.opMu.Unlock()
	page, err := m.ensurePageForScopeLocked(scope)
	if err != nil {
		return "", err
	}
	raw, err := page.evaluate("(" + formFieldsFn + ")()")
	if err != nil {
		return "", err
	}
	var fields []formField
	if err := json.Unmarshal([]byte(raw), &fields); err != nil {
		return "", fmt.Errorf("forms: unexpected result %q", truncRunes(raw, 200))
	}
	// Also collect form fields inside cross-origin OOPIFs.
	if _, _, children := page.collectFrames(); len(children) > 0 {
		seenSess := map[string]bool{page.SessionID: true}
		for _, cf := range children {
			if cf.SessionID == "" || seenSess[cf.SessionID] || len(fields) >= 120 {
				continue
			}
			seenSess[cf.SessionID] = true
			subRaw, serr := page.evaluateInSession(cf.SessionID, "("+formFieldsFn+")()")
			if serr != nil {
				continue
			}
			var sub []formField
			if json.Unmarshal([]byte(subRaw), &sub) != nil {
				continue
			}
			fields = append(fields, sub...)
			if len(fields) > 120 {
				fields = fields[:120]
			}
		}
	}
	if len(fields) == 0 {
		return "(no form fields on this page)", nil
	}
	limit := detailCharLimit(detail)
	var b strings.Builder
	for _, f := range fields {
		line := f.format()
		if b.Len()+len(line)+1 > limit {
			b.WriteString("… (truncated; pass a bigger detail)\n")
			break
		}
		b.WriteString(line)
		b.WriteByte('\n')
	}
	return strings.TrimRight(b.String(), "\n"), nil
}

const formFieldsFn = `function() {
  const out = [];
  const walk = (doc, depth) => {
    if (!doc || depth > 4 || out.length >= 120) return;
    const win = doc.defaultView || window;
    const isVisible = (el) => {
      if (el.hidden) return false;
      const cs = win.getComputedStyle(el);
      if (cs.display === 'none' || cs.visibility === 'hidden') return false;
      const r = el.getBoundingClientRect();
      return r.width > 0 || r.height > 0;
    };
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
      if (out.length >= 120) return;
    }
    for (const f of doc.querySelectorAll('iframe')) {
      try {
        const r = f.getBoundingClientRect();
        if (r.width < 2 || r.height < 2) continue;
        if (f.contentDocument) walk(f.contentDocument, depth + 1);
      } catch (e) {}
    }
  };
  walk(document, 0);
  return JSON.stringify(out);
}`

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
