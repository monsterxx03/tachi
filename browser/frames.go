package browser

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
)

// refTarget locates a DOM element captured in a snapshot, whether it lives in
// the top-level document, a same-origin iframe, or a cross-origin OOPIF.
type refTarget struct {
	SessionID        string
	FrameID          string
	BackendDOMNodeID int
}

// frameMeta describes one frame discovered in the page's frame tree.
type frameMeta struct {
	ID             string
	ParentID       string
	SessionID      string // CDP session owning this frame's document
	ParentSession  string // CDP session owning the parent document (where the <iframe> element lives)
	Name           string
	URL            string
	OwnerBackendID int // backendNodeId of the <iframe> element in ParentSession (0 for top-level frame)
}

type cdpFrameTree struct {
	Frame struct {
		ID       string `json:"id"`
		ParentID string `json:"parentId"`
		Name     string `json:"name"`
		URL      string `json:"url"`
	} `json:"frame"`
	ChildFrames []cdpFrameTree `json:"childFrames"`
}

const maxSnapshotChildFrames = 20

// enableFrameAutoAttach tells Chrome to automatically attach flattened CDP
// sessions to out-of-process iframes (OOPIFs) inside sessionID so snapshot,
// text extraction and interactions can inspect cross-origin embedded frames.
func (m *Manager) enableFrameAutoAttach(c *cdpConn, sessionID string) {
	if c == nil || sessionID == "" {
		return
	}
	err := c.call(sessionID, "Target.setAutoAttach", map[string]any{
		"autoAttach":             true,
		"waitForDebuggerOnStart": false,
		"flatten":                true,
		"filter": []map[string]any{
			{"type": "iframe", "exclude": false},
		},
	}, nil)
	if err != nil {
		// Fallback for older Chrome builds that do not support filter.
		_ = c.call(sessionID, "Target.setAutoAttach", map[string]any{
			"autoAttach":             true,
			"waitForDebuggerOnStart": false,
			"flatten":                true,
		}, nil)
	}
}

func (p *Page) registerFrameSession(targetID, childSessionID string) {
	if targetID == "" || childSessionID == "" {
		return
	}
	p.mu.Lock()
	if p.frameSessions == nil {
		p.frameSessions = map[string]string{}
	}
	if p.frameTargetBySess == nil {
		p.frameTargetBySess = map[string]string{}
	}
	p.frameSessions[targetID] = childSessionID
	p.frameTargetBySess[childSessionID] = targetID
	p.mu.Unlock()
	p.m.ownerByFrameSession.Store(childSessionID, p)
}

func (p *Page) unregisterFrameSession(childSessionID string) {
	if childSessionID == "" {
		return
	}
	p.mu.Lock()
	if tid, ok := p.frameTargetBySess[childSessionID]; ok {
		delete(p.frameTargetBySess, childSessionID)
		if p.frameSessions[tid] == childSessionID {
			delete(p.frameSessions, tid)
		}
	}
	p.mu.Unlock()
	p.m.ownerByFrameSession.Delete(childSessionID)
}

func (p *Page) clearFrameSessions() {
	p.mu.Lock()
	sessions := make([]string, 0, len(p.frameTargetBySess))
	for sid := range p.frameTargetBySess {
		sessions = append(sessions, sid)
	}
	p.frameSessions = map[string]string{}
	p.frameTargetBySess = map[string]string{}
	p.mu.Unlock()
	for _, sid := range sessions {
		p.m.ownerByFrameSession.Delete(sid)
	}
}

func (p *Page) frameSessionFor(frameID string) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.frameSessions[frameID]
}

// collectFrames inspects the page's frame tree (main frame, same-origin
// iframes, and cross-origin OOPIFs) and returns the main frame ID, metadata for
// every frame, and an ordered list of visible child frames.
//
// In Chromium's Site Isolation model, Page.getFrameTree only lists frames in
// the queried renderer process (same-origin local frames). Cross-origin OOPIFs
// live in separate targets attached via Target.setAutoAttach (p.frameSessions),
// so we walk both local frame trees and attached OOPIF sessions.
func (p *Page) collectFrames() (string, map[string]frameMeta, []frameMeta) {
	c := p.conn()
	if c == nil {
		return "", nil, nil
	}
	var treeRes struct {
		FrameTree cdpFrameTree `json:"frameTree"`
	}
	if err := c.call(p.SessionID, "Page.getFrameTree", nil, &treeRes); err != nil {
		return "", nil, nil
	}

	mainID := treeRes.FrameTree.Frame.ID
	byID := map[string]frameMeta{
		mainID: {
			ID:        mainID,
			SessionID: p.SessionID,
			Name:      treeRes.FrameTree.Frame.Name,
			URL:       treeRes.FrameTree.Frame.URL,
		},
	}
	var children []frameMeta

	addChild := func(parent frameMeta, fid, name, frameURL, childSess string) (frameMeta, bool) {
		if fid == "" || len(children) >= maxSnapshotChildFrames {
			return frameMeta{}, false
		}
		if _, seen := byID[fid]; seen {
			return frameMeta{}, false
		}
		ownerBackendID := 0
		var owner struct {
			BackendNodeID int `json:"backendNodeId"`
		}
		if c.call(parent.SessionID, "DOM.getFrameOwner", map[string]any{"frameId": fid}, &owner) == nil {
			ownerBackendID = owner.BackendNodeID
		}
		if ownerBackendID > 0 {
			if _, _, w, h, ok := p.frameElementBox(c, parent.SessionID, ownerBackendID); ok && (w < 2 || h < 2) {
				return frameMeta{}, false
			}
		}
		if childSess == "" {
			childSess = parent.SessionID
		}
		meta := frameMeta{
			ID:             fid,
			ParentID:       parent.ID,
			SessionID:      childSess,
			ParentSession:  parent.SessionID,
			Name:           name,
			URL:            frameURL,
			OwnerBackendID: ownerBackendID,
		}
		byID[fid] = meta
		children = append(children, meta)
		return meta, true
	}

	var walkLocal func(parent frameMeta, nodes []cdpFrameTree)
	walkLocal = func(parent frameMeta, nodes []cdpFrameTree) {
		for _, node := range nodes {
			if len(children) >= maxSnapshotChildFrames {
				return
			}
			fid := node.Frame.ID
			childSess := p.frameSessionFor(fid)
			if childSess == "" {
				childSess = parent.SessionID
			}
			meta, ok := addChild(parent, fid, node.Frame.Name, node.Frame.URL, childSess)
			if !ok {
				continue
			}
			if len(node.ChildFrames) > 0 {
				walkLocal(meta, node.ChildFrames)
			}
		}
	}
	walkLocal(byID[mainID], treeRes.FrameTree.ChildFrames)

	// Now merge out-of-process iframes (OOPIFs) attached to this page via
	// Target.setAutoAttach. Each OOPIF session's Page.getFrameTree reports its
	// frame.id, frame.parentId, name, url, and any local sub-frames inside it.
	p.mu.Lock()
	oopifs := make(map[string]string, len(p.frameSessions))
	for tid, sid := range p.frameSessions {
		oopifs[tid] = sid
	}
	p.mu.Unlock()

	type oopifInfo struct {
		targetID  string
		sessionID string
		tree      cdpFrameTree
	}
	var pending []oopifInfo
	for tid, sid := range oopifs {
		if _, seen := byID[tid]; seen {
			continue
		}
		var sub struct {
			FrameTree cdpFrameTree `json:"frameTree"`
		}
		if err := c.call(sid, "Page.getFrameTree", nil, &sub); err != nil || sub.FrameTree.Frame.ID == "" {
			continue
		}
		pending = append(pending, oopifInfo{targetID: tid, sessionID: sid, tree: sub.FrameTree})
	}

	// Resolve in passes so nested OOPIFs attach under their parent OOPIF once
	// the parent has been added to byID.
	for pass := 0; pass < 4 && len(pending) > 0; pass++ {
		var rest []oopifInfo
		progressed := false
		for _, item := range pending {
			f := item.tree.Frame
			parent, ok := byID[f.ParentID]
			if !ok {
				if pass == 3 {
					// Fallback: attach under main frame if parent wasn't resolved.
					parent = byID[mainID]
				} else {
					rest = append(rest, item)
					continue
				}
			}
			progressed = true
			meta, added := addChild(parent, f.ID, f.Name, f.URL, item.sessionID)
			if added && len(item.tree.ChildFrames) > 0 {
				walkLocal(meta, item.tree.ChildFrames)
			}
		}
		pending = rest
		if !progressed && pass < 2 {
			pass = 2 // jump to fallback pass
		}
	}

	p.mu.Lock()
	p.mainFrameID = mainID
	p.frames = byID
	p.mu.Unlock()
	return mainID, byID, children
}

// frameElementBox returns the content-box origin (x, y) and dimensions (w, h)
// of an <iframe> element in its parent frame's viewport coordinates.
func (p *Page) frameElementBox(c *cdpConn, parentSession string, backendID int) (x, y, w, h float64, ok bool) {
	if c == nil || parentSession == "" || backendID <= 0 {
		return 0, 0, 0, 0, false
	}
	var resolved struct {
		Object struct {
			ObjectID string `json:"objectId"`
		} `json:"object"`
	}
	if err := c.call(parentSession, "DOM.resolveNode", map[string]any{"backendNodeId": backendID}, &resolved); err != nil || resolved.Object.ObjectID == "" {
		return 0, 0, 0, 0, false
	}
	defer func() {
		_ = c.call(parentSession, "Runtime.releaseObject", map[string]any{"objectId": resolved.Object.ObjectID}, nil)
	}()
	var res struct {
		Result struct {
			Value string `json:"value"`
		} `json:"result"`
	}
	const fn = `function(){
		if (!this || !this.getBoundingClientRect) return '';
		const r = this.getBoundingClientRect();
		const cs = getComputedStyle(this);
		if (cs.display === 'none' || cs.visibility === 'hidden') return JSON.stringify([0,0,0,0]);
		const bl = parseFloat(cs.borderLeftWidth) || 0;
		const bt = parseFloat(cs.borderTopWidth) || 0;
		const pl = parseFloat(cs.paddingLeft) || 0;
		const pt = parseFloat(cs.paddingTop) || 0;
		return JSON.stringify([r.left + bl + pl, r.top + bt + pt, r.width, r.height]);
	}`
	if err := c.call(parentSession, "Runtime.callFunctionOn", map[string]any{
		"objectId":            resolved.Object.ObjectID,
		"functionDeclaration": fn,
		"returnByValue":       true,
	}, &res); err != nil || res.Result.Value == "" {
		return 0, 0, 0, 0, false
	}
	var box [4]float64
	if json.Unmarshal([]byte(res.Result.Value), &box) != nil {
		return 0, 0, 0, 0, false
	}
	return box[0], box[1], box[2], box[3], true
}

// ancestorFrames returns the ordered chain of child frames from the outermost
// iframe down to targetFrameID (empty when targetFrameID is the top-level frame).
func (p *Page) ancestorFrames(targetFrameID string) []frameMeta {
	p.mu.Lock()
	mainID := p.mainFrameID
	frames := p.frames
	p.mu.Unlock()
	if targetFrameID == "" || targetFrameID == mainID || len(frames) == 0 {
		return nil
	}
	var chain []frameMeta
	seen := map[string]bool{}
	cur := targetFrameID
	for cur != "" && cur != mainID && !seen[cur] {
		seen[cur] = true
		meta, ok := frames[cur]
		if !ok {
			break
		}
		chain = append(chain, meta)
		cur = meta.ParentID
	}
	// Reverse so outermost iframe comes first.
	for i, j := 0, len(chain)-1; i < j; i, j = i+1, j-1 {
		chain[i], chain[j] = chain[j], chain[i]
	}
	return chain
}

// scrollIntoViewInSession scrolls backendID into the center of sessionID's viewport.
func scrollIntoViewInSession(c *cdpConn, sessionID string, backendID int) {
	if c == nil || sessionID == "" || backendID <= 0 {
		return
	}
	var resolved struct {
		Object struct {
			ObjectID string `json:"objectId"`
		} `json:"object"`
	}
	if c.call(sessionID, "DOM.resolveNode", map[string]any{"backendNodeId": backendID}, &resolved) == nil && resolved.Object.ObjectID != "" {
		defer func() {
			_ = c.call(sessionID, "Runtime.releaseObject", map[string]any{"objectId": resolved.Object.ObjectID}, nil)
		}()
		_ = c.call(sessionID, "Runtime.callFunctionOn", map[string]any{
			"objectId":            resolved.Object.ObjectID,
			"functionDeclaration": "function(){ const el = this.scrollIntoView ? this : this.parentElement; if (el && el.scrollIntoView) el.scrollIntoView({block:'center', inline:'center', behavior:'instant'}); }",
			"returnByValue":       true,
		}, nil)
		return
	}
	_ = c.call(sessionID, "DOM.scrollIntoViewIfNeeded", map[string]any{"backendNodeId": backendID}, nil)
}

// frameViewportOffset returns the cumulative top-left viewport offset of
// targetFrameID relative to the top-level page viewport.
func (p *Page) frameViewportOffset(c *cdpConn, targetFrameID string, scrollOwners bool) (float64, float64) {
	chain := p.ancestorFrames(targetFrameID)
	if len(chain) == 0 {
		return 0, 0
	}
	var ox, oy float64
	for _, fm := range chain {
		ownerID := fm.OwnerBackendID
		if ownerID <= 0 && fm.ParentSession != "" {
			var owner struct {
				BackendNodeID int `json:"backendNodeId"`
			}
			if c.call(fm.ParentSession, "DOM.getFrameOwner", map[string]any{"frameId": fm.ID}, &owner) == nil {
				ownerID = owner.BackendNodeID
			}
		}
		if ownerID <= 0 {
			continue
		}
		if scrollOwners {
			scrollIntoViewInSession(c, fm.ParentSession, ownerID)
		}
		if fx, fy, _, _, ok := p.frameElementBox(c, fm.ParentSession, ownerID); ok {
			ox += fx
			oy += fy
		}
	}
	return ox, oy
}

func (p *Page) axNodesForFrame(c *cdpConn, sessionID, frameID string, isOOPIF bool) ([]axNode, error) {
	var params map[string]any
	if frameID != "" && !isOOPIF {
		params = map[string]any{"frameId": frameID}
	}
	var res struct {
		Nodes []axNode `json:"nodes"`
	}
	if err := c.call(sessionID, "Accessibility.getFullAXTree", params, &res); err != nil {
		if params != nil {
			// Fallback without frameId for older Chrome / root frame edge cases.
			if err2 := c.call(sessionID, "Accessibility.getFullAXTree", nil, &res); err2 == nil {
				return res.Nodes, nil
			}
		}
		return nil, err
	}
	return res.Nodes, nil
}

func frameLabel(meta frameMeta) string {
	if name := cleanAXText(meta.Name); name != "" {
		return truncRunes(name, maxNameRunes)
	}
	if meta.URL != "" && meta.URL != "about:blank" && !strings.HasPrefix(meta.URL, "about:srcdoc") {
		if u, err := url.Parse(meta.URL); err == nil && u.Host != "" {
			path := u.Path
			if len(path) > 40 {
				path = path[:40] + "…"
			}
			return u.Host + path
		}
		return truncRunes(meta.URL, 60)
	}
	return "embedded frame"
}

// evaluateInSession evaluates expr in sessionID and returns its string value.
func (p *Page) evaluateInSession(sessionID, expr string) (string, error) {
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
	if err := c.call(sessionID, "Runtime.evaluate", map[string]any{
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

// allVisibleText returns visible text from the top-level document plus any
// visible same-origin and cross-origin child iframes.
func (p *Page) allVisibleText() (string, error) {
	const textWithSameOriginFramesJS = `(function(){
		const parts = [];
		const walk = (doc, depth) => {
			if (!doc || depth > 4) return;
			const t = doc.body ? (doc.body.innerText || '').trim() : '';
			if (t) parts.push(t);
			for (const f of doc.querySelectorAll('iframe')) {
				try {
					const r = f.getBoundingClientRect();
					if (r.width < 2 || r.height < 2) continue;
					if (f.contentDocument) walk(f.contentDocument, depth + 1);
				} catch (e) {}
			}
		};
		walk(document, 0);
		return parts.join('\n\n');
	})()`

	mainText, err := p.evaluate(textWithSameOriginFramesJS)
	if err != nil {
		return "", err
	}
	_, _, children := p.collectFrames()
	if len(children) == 0 {
		return mainText, nil
	}
	var b strings.Builder
	if strings.TrimSpace(mainText) != "" {
		b.WriteString(mainText)
	}
	seenSess := map[string]bool{p.SessionID: true}
	for _, cf := range children {
		if cf.SessionID == "" || seenSess[cf.SessionID] {
			continue
		}
		seenSess[cf.SessionID] = true
		sub, err := p.evaluateInSession(cf.SessionID, textWithSameOriginFramesJS)
		if err != nil || strings.TrimSpace(sub) == "" {
			continue
		}
		if b.Len() > 0 {
			b.WriteString("\n\n")
		}
		fmt.Fprintf(&b, "[iframe %s]\n%s", frameLabel(cf), strings.TrimSpace(sub))
	}
	return b.String(), nil
}
