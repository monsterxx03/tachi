package computer

import "testing"

// buttonX 给每个标题一个固定的屏幕位置：插进去的按钮不会把原来那些按钮的位置挤动
// （真要是位置也变了，那是另一个元素——位置在身份里）。
var buttonX = map[string]float64{"Save": 10, "Cancel": 90, "Help": 170, "Close": 90, "Preview": 250}

func refTree(buttons ...string) *Node {
	root := &Node{Role: "AXWindow", Children: []*Node{{Role: "AXGroup"}}}
	group := root.Children[0]
	for i, title := range buttons {
		group.Children = append(group.Children, &Node{
			Ref: "e" + string(rune('1'+i)), Role: "AXButton", Title: title,
			Bounds: &Bounds{X: buttonX[title], Y: 40, Width: 60, Height: 24},
		})
	}
	return root
}

func refsOf(n *Node, out map[string]string) {
	if n == nil {
		return
	}
	if n.Ref != "" {
		out[n.Title] = n.Ref
	}
	for _, c := range n.Children {
		refsOf(c, out)
	}
}

func TestStabilizeRefsKeepsRefsForUnchangedElements(t *testing.T) {
	first := refTree("Save", "Cancel", "Help")
	stabilizeRefs(first)
	a := map[string]string{}
	refsOf(first, a)

	// 同样的树、同样的顺序 → 同一个 ref。
	second := refTree("Save", "Cancel", "Help")
	stabilizeRefs(second)
	b := map[string]string{}
	refsOf(second, b)
	for title, ref := range a {
		if b[title] != ref {
			t.Errorf("%s: ref changed between identical snapshots: %q -> %q", title, ref, b[title])
		}
	}

	// 前面插进一个新按钮：没变的元素必须还是原来的 ref（顺序编号会整体平移）。
	inserted := refTree("Preview", "Save", "Cancel", "Help")
	stabilizeRefs(inserted)
	c := map[string]string{}
	refsOf(inserted, c)
	for _, title := range []string{"Save", "Cancel", "Help"} {
		if c[title] != a[title] {
			t.Errorf("%s: ref moved after an element was inserted before it: %q -> %q", title, a[title], c[title])
		}
	}
	if c["Preview"] == "" || c["Preview"] == a["Save"] {
		t.Errorf("the new button got ref %q", c["Preview"])
	}

	// 改了一个按钮的名字：只有它拿新 ref。
	renamed := refTree("Save", "Close", "Help")
	stabilizeRefs(renamed)
	d := map[string]string{}
	refsOf(renamed, d)
	if d["Close"] == a["Cancel"] {
		t.Errorf("a renamed button must not keep the old ref")
	}
	if d["Save"] != a["Save"] || d["Help"] != a["Help"] {
		t.Errorf("untouched neighbours changed ref: %v vs %v", d, a)
	}
}

func TestStabilizeRefsDisambiguatesIdenticalNodes(t *testing.T) {
	root := &Node{Role: "AXWindow", Children: []*Node{
		{Ref: "e1", Role: "AXButton", Title: "OK", Bounds: &Bounds{Width: 40, Height: 20}},
		{Ref: "e2", Role: "AXButton", Title: "OK", Bounds: &Bounds{Width: 40, Height: 20}},
	}}
	stabilizeRefs(root)
	r1, r2 := root.Children[0].Ref, root.Children[1].Ref
	if r1 == "" || r2 == "" || r1 == r2 {
		t.Errorf("two identical nodes must get distinct refs: %q %q", r1, r2)
	}
}
