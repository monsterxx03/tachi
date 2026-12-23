package computer

import (
	"fmt"
	"hash/fnv"
	"strconv"
	"strings"
)

// 元素编号（ref）是内容派生的、跨快照稳定的：同一个元素只要长相没变，几次快照下来都是
// 同一个 ref。理由是「快照只报变化了什么」——没变的节点不会重发，模型手里那个旧的 ref
// 必须还指得对地方。顺序编号做不到这一点：中间插进一个可操作节点，后面所有 ref 都会
// 平移，旧 ref 会静默指到别的控件上。
//
// 身份 = 角色 + 子角色 + identifier + 标题 + 描述 + 值 + 屏幕矩形。任何一项变了（按钮
// 改了名字、文本框内容变了）就是新身份、拿新 ref——那种节点本来也会出现在「变化」里。

// nodeRefKey 是一个节点可用于认「还是不是同一个元素」的键。
func nodeRefKey(n *Node) string {
	var b strings.Builder
	b.WriteString(n.Role)
	b.WriteByte('|')
	b.WriteString(n.Subrole)
	b.WriteByte('|')
	b.WriteString(n.Identifier)
	b.WriteByte('|')
	b.WriteString(n.Title)
	b.WriteByte('|')
	b.WriteString(n.Description)
	b.WriteByte('|')
	b.WriteString(n.Value)
	if n.Bounds != nil {
		fmt.Fprintf(&b, "|%d,%d,%d,%d", int(n.Bounds.X), int(n.Bounds.Y), int(n.Bounds.Width), int(n.Bounds.Height))
	}
	return b.String()
}

// stabilizeRefs 把一次快照里按遍历顺序给的 e1..eN 改写成内容派生的 ref，并返回
// 旧编号 → 新 ref（nativeSnapshot 靠它把 C 侧按顺序给出的句柄挂到新 ref 上）。
func stabilizeRefs(root *Node) map[string]string {
	renamed := map[string]string{}
	seen := map[string]int{}
	taken := map[string]bool{}
	var walk func(*Node)
	walk = func(n *Node) {
		if n == nil {
			return
		}
		if n.Ref != "" {
			base := nodeRefKey(n)
			occurrence := seen[base]
			seen[base] = occurrence + 1
			// 同一身份出现多次时按出现次序区分；撞到同一个哈希（极少）再加盐重算。
			for salt := 0; ; salt++ {
				key := base
				if occurrence > 0 {
					key += fmt.Sprintf("#%d", occurrence)
				}
				if salt > 0 {
					key += fmt.Sprintf("!%d", salt)
				}
				ref := "e" + hash36(key)
				if !taken[ref] {
					taken[ref] = true
					renamed[n.Ref] = ref
					n.Ref = ref
					break
				}
			}
		}
		for _, c := range n.Children {
			walk(c)
		}
	}
	walk(root)
	return renamed
}

func hash36(s string) string {
	h := fnv.New32a()
	_, _ = h.Write([]byte(s))
	return strconv.FormatUint(uint64(h.Sum32()), 36)
}
