package tools

import (
	"fmt"
	"strings"
	"sync"

	"github.com/monsterxx03/tachi/computer"
)

// 上一次 tree 快照渲染出来的行，按 window_id 记（和 computer 包的 ref store 同一个粒度）。
// 下一次快照只报跟它相比变了的行——没变的控件不再重发。ref 是内容派生的、跨快照稳定
// （computer/refs.go），所以模型手里那些没变的 ref 仍然指得对地方。
const (
	// computerTreeMemoWindows 是记住的快照窗口数上限：窗口会关、id 会变，记几个就够。
	computerTreeMemoWindows = 8
	// computerTreeDiffTooMuchPercent 是「变化太多就别发 diff」的阈值：变了超过这么大比例
	// 的窗口（切了页面、换了文件）整棵树并不比 diff 长多少，还少一堆 +/-。
	computerTreeDiffTooMuchPercent = 75
)

type computerTreeMemoState struct {
	mu    sync.Mutex
	order []uint32
	last  map[uint32][]string
}

var computerTreeMemo = &computerTreeMemoState{last: map[uint32][]string{}}

func (m *computerTreeMemoState) get(id uint32) ([]string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	lines, ok := m.last[id]
	return lines, ok
}

func (m *computerTreeMemoState) put(id uint32, lines []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.last[id]; !ok {
		m.order = append(m.order, id)
	}
	m.last[id] = lines
	for len(m.order) > computerTreeMemoWindows {
		delete(m.last, m.order[0])
		m.order = m.order[1:]
	}
}

// snapshotTreeOutput formats a tree snapshot for the model. The first snapshot of a window
// (or full=true) is the whole tree; after that only the lines that changed since the last
// snapshot of this window are listed.
func snapshotTreeOutput(win computer.Window, wt *computer.WindowTree, full bool) string {
	lines, shown, cut := renderComputerTreeLines(wt.Root, computerTreeMaxChars)
	prev, hadPrev := computerTreeMemo.get(win.ID)
	computerTreeMemo.put(win.ID, lines)
	if full || !hadPrev || len(lines) == 0 {
		return formatComputerTreeLines(win, wt, lines, shown, cut)
	}
	added, removed := diffComputerTreeLines(prev, lines)
	if len(added) == 0 && len(removed) == 0 {
		var b strings.Builder
		b.WriteString(computerTreeWindowLine(win, wt))
		b.WriteString(computerTreeNodesLine(wt))
		b.WriteString("No visible change since the last snapshot of this window.\n")
		return b.String()
	}
	// 变了大半个窗口：整棵树不比 diff 长多少，直接发整棵树。
	if (len(added)+len(removed))*100 >= len(lines)*computerTreeDiffTooMuchPercent {
		return formatComputerTreeLines(win, wt, lines, shown, cut)
	}
	return formatComputerTreeDiff(win, wt, added, removed, cut)
}

// diffComputerTreeLines returns the lines present in cur but not in prev (added) and those
// present in prev but not in cur (removed), each in its original order. 行里带 ref，同一行
// 就是同一个节点——重复行按出现次数算。
func diffComputerTreeLines(prev, cur []string) (added, removed []string) {
	left := map[string]int{}
	for _, l := range prev {
		left[l]++
	}
	for _, l := range cur {
		if left[l] > 0 {
			left[l]--
			continue
		}
		added = append(added, l)
	}
	right := map[string]int{}
	for _, l := range cur {
		right[l]++
	}
	for _, l := range prev {
		if right[l] > 0 {
			right[l]--
			continue
		}
		removed = append(removed, l)
	}
	return added, removed
}

// formatComputerTreeDiff renders only the changed lines: '+' for lines that appeared,
// '-' for lines that disappeared. 变化行太多时会被字符预算截断并说明。
func formatComputerTreeDiff(win computer.Window, wt *computer.WindowTree, added, removed []string, truncated bool) string {
	var b strings.Builder
	b.WriteString(computerTreeWindowLine(win, wt))
	if wt.Truncated || truncated {
		fmt.Fprintf(&b, "Accessibility tree (truncated, %d nodes): ", wt.Nodes)
	} else {
		fmt.Fprintf(&b, "Accessibility tree (%d nodes): ", wt.Nodes)
	}
	fmt.Fprintf(&b, "%d line(s) added, %d removed since the last snapshot of this window — unchanged nodes omitted (pass full=true to ComputerSnapshot for the whole tree):\n",
		len(added), len(removed))
	budget := computerTreeMaxChars
	write := func(mark string, lines []string) int {
		for i, l := range lines {
			if len(l)+len(mark)+1 > budget {
				return len(lines) - i
			}
			b.WriteString(mark)
			b.WriteString(l)
			budget -= len(l) + len(mark)
		}
		return 0
	}
	left := write("+ ", added)
	left += write("- ", removed)
	if left > 0 {
		fmt.Fprintf(&b, "… %d more changed line(s) omitted; pass full=true to ComputerSnapshot for the whole tree\n", left)
	}
	return b.String()
}
