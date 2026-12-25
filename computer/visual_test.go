package computer

import "testing"

func TestVisualDiffIgnoresJitterAndCaretBlink(t *testing.T) {
	n := VisualGridWidth * VisualGridHeight
	base := make([]byte, n)
	for i := range base {
		base[i] = 100
	}

	// 1. 完全一致
	same := append([]byte(nil), base...)
	if m := VisualDiff(base, same); m.Changed || m.ChangedCells != 0 || m.MaxDelta != 0 {
		t.Fatalf("identical grids = %+v, want unchanged", m)
	}

	// 2. 全屏轻微压缩/抗锯齿抖动（< VisualPixelThreshold）
	jitter := append([]byte(nil), base...)
	for i := range jitter {
		if i%2 == 0 {
			jitter[i] += VisualPixelThreshold - 1
		}
	}
	if m := VisualDiff(base, jitter); m.Changed || m.ChangedCells != 0 {
		t.Fatalf("sub-threshold jitter = %+v, want unchanged", m)
	}

	// 3. 单个/两个格子变化（光标闪烁）不误报
	caret := append([]byte(nil), base...)
	caret[10] = 240
	caret[11] = 240
	if m := VisualDiff(base, caret); m.Changed || m.ChangedCells != 2 {
		t.Fatalf("2-cell caret blink = %+v, want unchanged", m)
	}

	// 4. 真实界面变化（>= VisualMinChangedCells 格超过阈值）立刻检出
	updated := append([]byte(nil), base...)
	for i := 0; i < VisualMinChangedCells; i++ {
		updated[100+i] = base[100+i] + VisualPixelThreshold
	}
	m := VisualDiff(base, updated)
	if !m.Changed || m.ChangedCells != VisualMinChangedCells || m.MaxDelta != VisualPixelThreshold {
		t.Fatalf("real visual change = %+v, want changed", m)
	}
}

func TestScreenshotJPEGValidation(t *testing.T) {
	if _, err := ScreenshotJPEG(0, 800, 600, 75); err == nil {
		t.Error("windowID=0 must fail")
	}
	if _, err := ScreenshotJPEG(1, 0, 600, 75); err == nil {
		t.Error("non-positive width must fail")
	}
	if _, err := ScreenshotJPEG(1, 800, -1, 75); err == nil {
		t.Error("non-positive height must fail")
	}
}
