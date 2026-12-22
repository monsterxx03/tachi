package browser

import (
	"encoding/json"
	"fmt"
	"strings"
)

// axValue is CDP's AXValue.value, which the protocol types as `any`: Chrome
// sends a string for most roles but a number for range/date inputs (e.g.
// `"value":{"type":"number","value":5}`), and a bool for some switches.
// UnmarshalJSON normalizes every scalar to its string form so the rest of the
// snapshot code never sees a decode failure.
type axValue struct {
	Value string `json:"value"`
}

func (v *axValue) UnmarshalJSON(data []byte) error {
	var raw struct {
		Value json.RawMessage `json:"value"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	inner := strings.TrimSpace(string(raw.Value))
	if inner == "" || inner == "null" {
		v.Value = ""
		return nil
	}
	var s string
	if err := json.Unmarshal(raw.Value, &s); err == nil {
		v.Value = s
		return nil
	}
	v.Value = inner
	return nil
}

type axPropertyValue struct {
	Value any `json:"value"`
}

type axProperty struct {
	Name  string          `json:"name"`
	Value axPropertyValue `json:"value"`
}

// axNode is the subset of Accessibility.AXNode the snapshot formatter reads.
type axNode struct {
	NodeID           string       `json:"nodeId"`
	Ignored          bool         `json:"ignored"`
	Role             axValue      `json:"role"`
	Name             axValue      `json:"name"`
	Value            axValue      `json:"value"`
	ChildIDs         []string     `json:"childIds"`
	BackendDOMNodeID int          `json:"backendDOMNodeId"`
	Properties       []axProperty `json:"properties"`
}

const (
	detailCompact  = "compact"
	detailStandard = "standard"
	detailFull     = "full"

	maxNameRunes = 120
	maxTextRunes = 200
	maxValueRune = 80
	maxDepth     = 12
)

func detailCharLimit(detail string) int {
	switch detail {
	case detailCompact:
		return 4000
	case detailFull:
		return 30000
	default:
		return 12000
	}
}

// rolesSkipped are structural nodes that carry no meaning for the model. Their
// children are still visited. LayoutTable* are CSS/HTML layout wrappers (real
// data tables use role "table"/"row"/"cell" and are kept).
var rolesSkipped = map[string]bool{
	"none":            true,
	"generic":         true,
	"ignored":         true,
	"presentation":    true,
	"InlineTextBox":   true,
	"LineBreak":       true,
	"LayoutTable":     true,
	"LayoutTableRow":  true,
	"LayoutTableCell": true,
}

// stateProps are the AX properties worth printing as flags.
var stateProps = map[string]bool{
	"checked":  true,
	"pressed":  true,
	"expanded": true,
	"selected": true,
	"disabled": true,
	"required": true,
	"readonly": true,
}

type frameOwnerKey struct {
	sessionID string
	backendID int
}

type childFrameAX struct {
	meta  frameMeta
	nodes []axNode
}

// formatMultiFrameAX renders the main frame's AX tree and splices any child
// iframes (both same-origin and cross-origin OOPIFs) inline under their owning
// iframe element, assigning unified [eN] refs across all frames.
func formatMultiFrameAX(
	mainNodes []axNode,
	mainSessionID, mainFrameID string,
	children []childFrameAX,
	byOwner map[frameOwnerKey]*childFrameAX,
	detail, query string,
) (string, map[string]refTarget) {
	if len(mainNodes) == 0 && len(children) == 0 {
		return "(empty page)", map[string]refTarget{}
	}

	limit := detailCharLimit(detail)
	refs := map[string]refTarget{}
	visitedFrames := map[string]bool{}
	var sb strings.Builder

	var walkFrame func(nodes []axNode, sessionID, frameID string, baseDepth int, isChildFrame bool)
	walkFrame = func(nodes []axNode, sessionID, frameID string, baseDepth int, isChildFrame bool) {
		if len(nodes) == 0 || sb.Len() > limit {
			return
		}
		byID := make(map[string]*axNode, len(nodes))
		childOf := make(map[string]bool, len(nodes))
		for i := range nodes {
			n := &nodes[i]
			byID[n.NodeID] = n
			for _, c := range n.ChildIDs {
				childOf[c] = true
			}
		}
		root := &nodes[0]
		for i := range nodes {
			if !childOf[nodes[i].NodeID] {
				root = &nodes[i]
				break
			}
		}

		var walk func(n *axNode, depth int, parentName string)
		walk = func(n *axNode, depth int, parentName string) {
			if n == nil || sb.Len() > limit {
				return
			}
			role := n.Role.Value
			line := ""
			showChildrenAt := depth
			childParentName := parentName
			switch {
			case isChildFrame && role == "RootWebArea":
				// Flatten child frame's root directly under the parent's `- iframe` line.
				showChildrenAt = max(depth-1, baseDepth-1)
				childParentName = ""
			case n.Ignored || rolesSkipped[role]:
				// structural: skip the line, flatten children one level
				showChildrenAt = max(depth-1, 0)
			case role == "RootWebArea":
				name := cleanAXText(n.Name.Value)
				line = fmt.Sprintf("page %q", truncRunes(name, maxNameRunes))
				childParentName = ""
			case role == "StaticText":
				txt := cleanAXText(n.Name.Value)
				// Skip StaticText that simply repeats its emitted parent's label
				// (e.g. `- link "News" [e1]` followed by `text: News`).
				if txt != "" && txt != parentName {
					line = "text: " + truncRunes(txt, maxTextRunes)
				}
			default:
				name := cleanAXText(n.Name.Value)
				var b strings.Builder
				b.WriteString("- ")
				b.WriteString(role)
				if name != "" {
					fmt.Fprintf(&b, " %q", truncRunes(name, maxNameRunes))
				}
				if n.Value.Value != "" {
					fmt.Fprintf(&b, " value=%q", truncRunes(n.Value.Value, maxValueRune))
				}
				for _, p := range n.Properties {
					if !stateProps[p.Name] || p.Value.Value == nil {
						continue
					}
					flag := fmt.Sprintf("%v", p.Value.Value)
					if flag == "false" || flag == "" {
						continue
					}
					if flag == "true" {
						b.WriteString(" [" + p.Name + "]")
					} else {
						b.WriteString(" [" + p.Name + "=" + flag + "]")
					}
				}
				if n.BackendDOMNodeID > 0 {
					ref := fmt.Sprintf("e%d", len(refs)+1)
					refs[ref] = refTarget{
						SessionID:        sessionID,
						FrameID:          frameID,
						BackendDOMNodeID: n.BackendDOMNodeID,
					}
					b.WriteString(" [" + ref + "]")
				}
				line = b.String()
				childParentName = name
			}

			if line != "" && (query == "" || strings.Contains(strings.ToLower(line), strings.ToLower(query))) {
				indent := strings.Repeat("  ", min(max(showChildrenAt, 0), maxDepth))
				sb.WriteString(indent)
				sb.WriteString(line)
				sb.WriteByte('\n')
			}

			nextDepth := showChildrenAt + 1
			// If this node owns a child iframe (same-origin or OOPIF), splice the
			// child frame's accessibility tree right underneath it.
			if len(byOwner) > 0 && n.BackendDOMNodeID > 0 {
				if cf := byOwner[frameOwnerKey{sessionID: sessionID, backendID: n.BackendDOMNodeID}]; cf != nil && !visitedFrames[cf.meta.ID] {
					visitedFrames[cf.meta.ID] = true
					// If the owning iframe node itself was skipped/ignored, emit a clear header line.
					if line == "" {
						hdr := fmt.Sprintf("- iframe %q", frameLabel(cf.meta))
						if query == "" || strings.Contains(strings.ToLower(hdr), strings.ToLower(query)) {
							indent := strings.Repeat("  ", min(max(nextDepth, 0), maxDepth))
							sb.WriteString(indent)
							sb.WriteString(hdr)
							sb.WriteByte('\n')
						}
						walkFrame(cf.nodes, cf.meta.SessionID, cf.meta.ID, nextDepth+1, true)
					} else {
						walkFrame(cf.nodes, cf.meta.SessionID, cf.meta.ID, nextDepth, true)
					}
					return
				}
			}

			for _, cid := range n.ChildIDs {
				walk(byID[cid], nextDepth, childParentName)
			}
		}
		walk(root, baseDepth, "")
	}

	walkFrame(mainNodes, mainSessionID, mainFrameID, 0, false)

	// Any visible child frame whose <iframe> owner wasn't present in the parent's
	// AX tree is appended cleanly so embedded controls are never silently missed.
	for i := range children {
		cf := &children[i]
		if visitedFrames[cf.meta.ID] || len(cf.nodes) == 0 || sb.Len() > limit {
			continue
		}
		visitedFrames[cf.meta.ID] = true
		hdr := fmt.Sprintf("  - iframe %q\n", frameLabel(cf.meta))
		if query == "" || strings.Contains(strings.ToLower(hdr), strings.ToLower(query)) {
			sb.WriteString(hdr)
		}
		walkFrame(cf.nodes, cf.meta.SessionID, cf.meta.ID, 2, true)
	}

	out := sb.String()
	if strings.TrimSpace(out) == "" {
		out = "(no visible content)"
	}
	if sb.Len() > limit {
		out += "\n… (truncated; pass a detail level or filter with query)\n"
	}
	return out, refs
}

// cleanAXText strips Private Use Area icon-font glyphs (e.g. \ue619 used by
// web icon fonts) and collapses extra whitespace so snapshots stay readable.
func cleanAXText(s string) string {
	if s == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(s))
	prevSpace := true
	for _, r := range s {
		if (r >= 0xE000 && r <= 0xF8FF) || (r >= 0xF0000 && r <= 0xFFFFD) || (r >= 0x100000 && r <= 0x10FFFD) {
			continue
		}
		if r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == '\u00a0' {
			if !prevSpace {
				b.WriteByte(' ')
				prevSpace = true
			}
			continue
		}
		b.WriteRune(r)
		prevSpace = false
	}
	return strings.TrimSpace(b.String())
}

func truncRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// stripTrailingRef drops a trailing " [e12]" element ref so formatDiff does not
// treat every line after an inserted element as changed merely because its ref
// number shifted by one.
func stripTrailingRef(s string) string {
	if !strings.HasSuffix(s, "]") {
		return s
	}
	i := strings.LastIndex(s, " [e")
	if i < 0 {
		return s
	}
	digits := s[i+3 : len(s)-1]
	if len(digits) == 0 {
		return s
	}
	for _, r := range digits {
		if r < '0' || r > '9' {
			return s
		}
	}
	return s[:i]
}

// formatDiff returns the lines present in `after` but not in `before`, keeping
// the page's indentation, or a short "unchanged" note. It is intentionally
// line-set based: good enough for "what changed after I clicked" and far
// cheaper than shipping the whole tree back on every action.
func formatDiff(before, after string) string {
	seen := make(map[string]bool)
	for _, l := range strings.Split(before, "\n") {
		if t := strings.TrimSpace(l); t != "" {
			seen[stripTrailingRef(t)] = true
		}
	}
	var out []string
	for _, l := range strings.Split(after, "\n") {
		t := strings.TrimSpace(l)
		if t == "" || seen[stripTrailingRef(t)] {
			continue
		}
		out = append(out, l)
	}
	if len(out) == 0 {
		return "(page structure unchanged)"
	}
	const maxDiffLines = 120
	if len(out) > maxDiffLines {
		out = append(out[:maxDiffLines], "… (more changes omitted)")
	}
	return strings.Join(out, "\n")
}
