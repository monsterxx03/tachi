package tools

import (
	"fmt"
	"math"
	"strings"
	"sync"
	"time"
)

const (
	// computerLoopMaxWindows / History bound per-window action history used for loop & stall checks.
	computerLoopMaxWindows = 8
	computerLoopMaxHistory = 8
	// computerLoopWindowTTL resets a window's loop state after idle time so unrelated later tasks
	// never inherit stale repeat counts.
	computerLoopWindowTTL = 2 * time.Minute
	// computerLoopCoordTolerance is the screen-point radius within which two clicks/drags are
	// treated as hitting the same spot (avoids bucket boundary seams).
	computerLoopCoordTolerance = 10.0
)

type computerUIProgress int

const (
	uiProgressUnknown computerUIProgress = iota
	uiProgressChanged
	uiProgressUnchanged
)

type actionStepKey struct {
	kind   string
	detail string
	hasXY  bool
	x, y   float64
	hasXY2 bool
	x2, y2 float64
}

func (a actionStepKey) matches(b actionStepKey) bool {
	if a.kind != b.kind || a.detail != b.detail || a.hasXY != b.hasXY || a.hasXY2 != b.hasXY2 {
		return false
	}
	if a.hasXY && math.Hypot(a.x-b.x, a.y-b.y) > computerLoopCoordTolerance {
		return false
	}
	if a.hasXY2 && math.Hypot(a.x2-b.x2, a.y2-b.y2) > computerLoopCoordTolerance {
		return false
	}
	return true
}

type computerActionEntry struct {
	steps    []actionStepKey
	label    string
	isWait   bool
	isScroll bool
	progress computerUIProgress
}

func (e computerActionEntry) matches(other computerActionEntry) bool {
	if len(e.steps) != len(other.steps) {
		return false
	}
	for i := range e.steps {
		if !e.steps[i].matches(other.steps[i]) {
			return false
		}
	}
	return true
}

type computerWindowLoopState struct {
	updatedAt         time.Time
	entries           []computerActionEntry
	consecutiveStalls int
	consecutiveWaits  int
}

type computerLoopGuardState struct {
	mu      sync.Mutex
	windows map[uint32]*computerWindowLoopState
}

var computerLoopGuard = &computerLoopGuardState{
	windows: map[uint32]*computerWindowLoopState{},
}

func (g *computerLoopGuardState) reset(windowID uint32) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.windows, windowID)
}

func (g *computerLoopGuardState) record(windowID uint32, actions []computerAction, progress computerUIProgress, now time.Time) string {
	if len(actions) == 0 {
		return ""
	}
	if now.IsZero() {
		now = time.Now()
	}

	// Actions that don't normally alter the target window's content (activate, copy shortcut)
	// should not count as UI stalls when the window's tree/pixels remain unchanged.
	if progress == uiProgressUnchanged && actionsExpectNoVisualChange(actions) {
		progress = uiProgressUnknown
	}

	entry := summarizeActionBatch(actions, progress)

	g.mu.Lock()
	defer g.mu.Unlock()

	ws := g.windows[windowID]
	if ws == nil || now.Sub(ws.updatedAt) > computerLoopWindowTTL {
		ws = &computerWindowLoopState{}
		g.windows[windowID] = ws
		for len(g.windows) > computerLoopMaxWindows {
			var oldestID uint32
			var oldestAt time.Time
			first := true
			for id, st := range g.windows {
				if id == windowID {
					continue
				}
				if first || st.updatedAt.Before(oldestAt) {
					oldestID, oldestAt, first = id, st.updatedAt, false
				}
			}
			if first {
				break
			}
			delete(g.windows, oldestID)
		}
	}
	ws.updatedAt = now

	if entry.isWait {
		ws.consecutiveWaits++
	} else {
		ws.consecutiveWaits = 0
		ws.entries = append(ws.entries, entry)
		if len(ws.entries) > computerLoopMaxHistory {
			ws.entries = ws.entries[len(ws.entries)-computerLoopMaxHistory:]
		}
		switch progress {
		case uiProgressUnchanged:
			ws.consecutiveStalls++
		case uiProgressChanged, uiProgressUnknown:
			ws.consecutiveStalls = 0
		}
	}

	return diagnoseLoopState(ws, entry, progress)
}

// actionsExpectNoVisualChange reports whether every action in the batch legitimately produces
// no visual change inside the target window (e.g. activate, copy to clipboard).
func actionsExpectNoVisualChange(actions []computerAction) bool {
	for _, a := range actions {
		switch a.Type {
		case "activate":
			continue
		case "key":
			if strings.EqualFold(strings.TrimSpace(a.Key), "c") && len(a.Modifiers) == 1 && strings.EqualFold(a.Modifiers[0], "cmd") {
				continue
			}
			return false
		default:
			return false
		}
	}
	return true
}

func summarizeActionBatch(actions []computerAction, progress computerUIProgress) computerActionEntry {
	steps := make([]actionStepKey, 0, len(actions))
	labels := make([]string, 0, len(actions))
	allWait := true
	allScroll := true
	for _, a := range actions {
		if a.Type != "wait" {
			allWait = false
		}
		if a.Type != "scroll" {
			allScroll = false
		}
		step, label := actionStepAndLabel(a)
		steps = append(steps, step)
		labels = append(labels, label)
	}
	return computerActionEntry{
		steps:    steps,
		label:    strings.Join(labels, " -> "),
		isWait:   allWait,
		isScroll: allScroll,
		progress: progress,
	}
}

func actionStepAndLabel(a computerAction) (actionStepKey, string) {
	switch a.Type {
	case "click", "press":
		btn := strings.ToLower(strings.TrimSpace(a.Button))
		if btn == "" {
			btn = "left"
		}
		cnt := a.Count
		if cnt <= 0 {
			cnt = 1
		}
		if a.Ref != "" {
			return actionStepKey{kind: "click", detail: fmt.Sprintf("%s:%d:ref=%s", btn, cnt, a.Ref)}, fmt.Sprintf("click(%s)", a.Ref)
		}
		if a.X != nil && a.Y != nil {
			return actionStepKey{kind: "click", detail: fmt.Sprintf("%s:%d", btn, cnt), hasXY: true, x: *a.X, y: *a.Y}, fmt.Sprintf("click(%.0f,%.0f)", *a.X, *a.Y)
		}
		return actionStepKey{kind: "click"}, "click"
	case "drag":
		if a.FromRef != "" || a.ToRef != "" {
			d := fmt.Sprintf("%s->%s", a.FromRef, a.ToRef)
			return actionStepKey{kind: "drag", detail: d}, "drag:" + d
		}
		x1, y1 := firstCoord(a.X, a.FromX), firstCoord(a.Y, a.FromY)
		x2, y2 := firstCoord(a.X2, a.ToX), firstCoord(a.Y2, a.ToY)
		return actionStepKey{kind: "drag", hasXY: true, x: x1, y: y1, hasXY2: true, x2: x2, y2: y2},
			fmt.Sprintf("drag(%.0f,%.0f->%.0f,%.0f)", x1, y1, x2, y2)
	case "scroll":
		dir := strings.ToLower(strings.TrimSpace(a.Direction))
		if dir == "" {
			switch {
			case a.Dy > 0:
				dir = "up"
			case a.Dy < 0:
				dir = "down"
			case a.Dx > 0:
				dir = "right"
			case a.Dx < 0:
				dir = "left"
			}
		}
		return actionStepKey{kind: "scroll", detail: dir}, "scroll(" + dir + ")"
	case "type", "paste":
		text := a.Text
		if len(text) > 24 {
			text = text[:24]
		}
		return actionStepKey{kind: a.Type, detail: text}, fmt.Sprintf("%s(%d chars)", a.Type, len([]rune(a.Text)))
	case "key":
		mods := strings.Join(a.Modifiers, "+")
		k := strings.ToLower(strings.TrimSpace(a.Key))
		if mods != "" {
			d := mods + "+" + k
			return actionStepKey{kind: "key", detail: d}, fmt.Sprintf("key(%s)", d)
		}
		return actionStepKey{kind: "key", detail: k}, fmt.Sprintf("key(%s)", k)
	case "wait":
		return actionStepKey{kind: "wait"}, "wait"
	default:
		return actionStepKey{kind: a.Type}, a.Type
	}
}

func firstCoord(primary, fallback *float64) float64 {
	if primary != nil {
		return *primary
	}
	if fallback != nil {
		return *fallback
	}
	return 0
}

// detectActionCycle checks whether the trailing non-wait entries form a repeating cycle of
// length 1, 2 or 3 (e.g. A->A, A->B->A->B, A->B->C->A->B->C).
func detectActionCycle(entries []computerActionEntry) int {
	n := len(entries)
	for k := 1; k <= 3; k++ {
		if n < 2*k {
			continue
		}
		match := true
		for i := 0; i < k; i++ {
			if !entries[n-k+i].matches(entries[n-2*k+i]) {
				match = false
				break
			}
		}
		if match {
			return k
		}
	}
	return 0
}

func diagnoseLoopState(ws *computerWindowLoopState, latest computerActionEntry, progress computerUIProgress) string {
	// 1. Pure wait stall.
	if latest.isWait {
		if ws.consecutiveWaits >= 2 && progress != uiProgressChanged {
			return fmt.Sprintf(
				"WARNING: Waited %d consecutive times with no progress. Check ComputerListWindows for any dialog/popup blocking progress, inspect the current window (screenshot or full=true tree), switch strategy, or call ComputerHandoff instead of waiting again.",
				ws.consecutiveWaits,
			)
		}
		return ""
	}

	// 2. Repeating / oscillating action cycle.
	if k := detectActionCycle(ws.entries); k > 0 {
		// Repeating scroll down/up while the page IS moving is normal paging, not a loop.
		if k == 1 && latest.isScroll && progress == uiProgressChanged {
			return ""
		}
		// For k=1, require either confirmed no-change OR >= 3 consecutive identical calls so a
		// deliberate double step (e.g. clicking "Next" twice when snapshot wasn't requested) isn't noisy.
		repeatCount := 1
		for i := len(ws.entries) - 2; i >= 0 && ws.entries[i].matches(latest); i-- {
			repeatCount++
		}
		if k >= 2 {
			parts := make([]string, k)
			for i := 0; i < k; i++ {
				parts[i] = ws.entries[len(ws.entries)-k+i].label
			}
			return fmt.Sprintf(
				"WARNING: Oscillating %d-step action loop detected (%s). Unless you are intentionally repeating a pattern across different items, abandon this sequence and try a different approach (check the screenshot/crosshair, inspect full=true tree, dismiss overlays with Escape, use keyboard shortcuts, or use shell tools if applicable).",
				k, strings.Join(parts, " -> "),
			)
		}
		if progress == uiProgressUnchanged || repeatCount >= 3 {
			if progress == uiProgressUnchanged {
				return fmt.Sprintf(
					"WARNING: Repeated action detected (%s ×%d) and the window's UI/pixels did not visibly change. Do NOT repeat the same action again — check the red crosshair or full=true tree, try a different target, use 'paste' instead of 'type' if input was ignored, or switch strategy.",
					latest.label, repeatCount,
				)
			}
			return fmt.Sprintf(
				"WARNING: Repeated the same action %d times in a row (%s). Verify whether the task is making real progress; if stuck, abandon this approach and switch strategy.",
				repeatCount, latest.label,
			)
		}
	}

	// 3. Consecutive UI stalls (different actions, still zero visible change).
	if ws.consecutiveStalls >= 2 {
		return fmt.Sprintf(
			"WARNING: The window's UI and pixels did not visibly change across the last %d checked action calls. If you expected a visible update here, inputs may not be reaching the target control (wrong focus/coordinates, Electron ignoring 'type' -> use 'paste', or a modal/popup blocking it) — re-inspect before retrying (avoid blindly re-clicking submit/send/toggle buttons).",
			ws.consecutiveStalls,
		)
	}

	// 4. Single-step no visible change notice (prevents blind toggle re-clicks).
	if progress == uiProgressUnchanged {
		return "Note: the window's UI and pixels did not visibly change after these actions — the click/key may not have taken effect (or the app is still loading). Verify carefully before repeating a toggle action."
	}

	return ""
}
