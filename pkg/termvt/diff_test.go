package termvt

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func applyDiffForTest(style string, rows []string, d FrameDiff) (string, []string) {
	nextStyle := style
	if d.Style != nil {
		nextStyle = *d.Style
	}
	if d.Full {
		return nextStyle, append([]string(nil), d.Rows...)
	}
	out := append([]string(nil), rows...)
	if d.DropTop > 0 {
		if d.DropTop >= len(out) {
			out = []string{}
		} else {
			out = out[d.DropTop:]
		}
	}
	if len(out) > d.TotalRows {
		out = out[:d.TotalRows]
	}
	for len(out) < d.TotalRows {
		out = append(out, "")
	}
	for _, p := range d.Patches {
		out[p.Index] = p.HTML
	}
	return nextStyle, out
}

func TestParseHTMLRows_RealGhosttyOutput(t *testing.T) {
	sc, err := NewScreen(80, 10)
	require.NoError(t, err)
	defer sc.Close()

	_, err = sc.Write([]byte("\x1b[32mhello\x1b[0m\r\nworld"))
	require.NoError(t, err)

	raw, err := sc.HTML()
	require.NoError(t, err)

	style, rows, ok := ParseHTMLRows(raw)
	require.True(t, ok)
	require.NotEmpty(t, style)
	require.NotContains(t, style, "<style")
	require.GreaterOrEqual(t, len(rows), 2)
	require.Contains(t, rows[0], "hello")
	require.Contains(t, rows[1], "world")
	require.True(t, HasVisibleRowContent(rows))
}

func TestComputeDiff_SingleLineAppendScrollAndFallback(t *testing.T) {
	// Initial frame is always full.
	rows1 := make([]string, 20)
	for i := range rows1 {
		rows1[i] = fmt.Sprintf("line-%d", i)
	}
	d0 := ComputeDiff("", nil, "css-v1", rows1)
	require.True(t, d0.Full)
	require.NotNil(t, d0.Style)
	require.Equal(t, "css-v1", *d0.Style)
	require.Equal(t, rows1, d0.Rows)

	// Typing one character on the last row produces a 1-row patch with no style resend.
	rows2 := append([]string(nil), rows1...)
	rows2[19] = "line-19a"
	d1 := ComputeDiff("css-v1", rows1, "css-v1", rows2)
	require.False(t, d1.Full)
	require.Nil(t, d1.Style)
	require.Equal(t, 0, d1.DropTop)
	require.Equal(t, 20, d1.TotalRows)
	require.Equal(t, []RowPatch{{Index: 19, HTML: "line-19a"}}, d1.Patches)
	st, applied := applyDiffForTest("css-v1", rows1, d1)
	require.Equal(t, "css-v1", st)
	require.Equal(t, rows2, applied)

	// Appending a line at the bottom emits only the new row.
	rows3 := append(append([]string(nil), rows2...), "line-20")
	d2 := ComputeDiff("css-v1", rows2, "css-v2", rows3)
	require.False(t, d2.Full)
	require.NotNil(t, d2.Style)
	require.Equal(t, "css-v2", *d2.Style)
	require.Equal(t, []RowPatch{{Index: 20, HTML: "line-20"}}, d2.Patches)
	st, applied = applyDiffForTest("css-v1", rows2, d2)
	require.Equal(t, "css-v2", st)
	require.Equal(t, rows3, applied)

	// Scrollback eviction (top 2 lines dropped, 2 new lines appended at bottom):
	// detected as DropTop=2 + only 2 patches instead of 21!
	rows4 := append(append([]string(nil), rows3[2:]...), "line-21", "line-22")
	d3 := ComputeDiff("css-v2", rows3, "css-v2", rows4)
	require.False(t, d3.Full)
	require.Equal(t, 2, d3.DropTop)
	require.Equal(t, len(rows4), d3.TotalRows)
	require.Len(t, d3.Patches, 2)
	_, applied = applyDiffForTest("css-v2", rows3, d3)
	require.Equal(t, rows4, applied)

	// Full-screen rewrite (>50% rows changed) falls back to Full=true.
	rows5 := make([]string, 20)
	for i := range rows5 {
		rows5[i] = fmt.Sprintf("vim-row-%d", i)
	}
	d4 := ComputeDiff("css-v2", rows4, "css-v2", rows5)
	require.True(t, d4.Full)
	require.Equal(t, rows5, d4.Rows)
}

func TestScreen_RenderSnapshotSkipsPlainText(t *testing.T) {
	sc, err := NewScreen(80, 12)
	require.NoError(t, err)
	defer sc.Close()

	_, err = sc.Write([]byte("hello render"))
	require.NoError(t, err)

	renderSnap, err := sc.RenderSnapshot()
	require.NoError(t, err)
	require.Empty(t, renderSnap.Plain)
	require.Contains(t, renderSnap.HTML, "hello render")

	plain, err := sc.PlainText()
	require.NoError(t, err)
	require.Equal(t, "hello render", strings.TrimSpace(plain))
}

func TestCoalescer_LeadingEdgeTrailingAndSerialized(t *testing.T) {
	var count atomic.Int32
	var active atomic.Int32
	var overlap atomic.Bool
	firstDone := make(chan time.Time, 1)

	c := NewCoalescer(60*time.Millisecond, func() {
		if active.Add(1) > 1 {
			overlap.Store(true)
		}
		n := count.Add(1)
		if n == 1 {
			firstDone <- time.Now()
		}
		time.Sleep(5 * time.Millisecond)
		active.Add(-1)
	})
	defer c.Stop()

	// First trigger must fire immediately (leading edge, far below 60ms interval).
	start := time.Now()
	c.Trigger()
	select {
	case fired := <-firstDone:
		require.Less(t, fired.Sub(start), 35*time.Millisecond)
	case <-time.After(time.Second):
		t.Fatal("leading edge did not fire")
	}

	// Burst of triggers inside cooldown should coalesce into one trailing invocation.
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c.Trigger()
		}()
	}
	wg.Wait()

	require.Eventually(t, func() bool {
		return count.Load() == 2
	}, time.Second, 10*time.Millisecond)
	time.Sleep(80 * time.Millisecond)
	require.Equal(t, int32(2), count.Load())
	require.False(t, overlap.Load(), "coalescer invocations must never overlap")

	// TriggerNow bypasses cooldown immediately.
	c.Trigger()
	require.Eventually(t, func() bool { return count.Load() == 3 }, time.Second, 5*time.Millisecond)
	nowStart := time.Now()
	c.TriggerNow()
	require.Eventually(t, func() bool { return count.Load() == 4 }, time.Second, 5*time.Millisecond)
	require.Less(t, time.Since(nowStart), 45*time.Millisecond)
}

func TestSession_CoalescedCtrlLClearsScrollback(t *testing.T) {
	sess, err := Start(context.Background(), StartOptions{
		Command: "/bin/sh",
		Args:    []string{"-c", `for i in $(seq 1 40); do echo "row-$i"; done; sleep 30`},
		Cols:    60,
		Rows:    10,
	})
	require.NoError(t, err)
	defer sess.Close()

	require.Eventually(t, func() bool {
		snap, serr := sess.RenderSnapshot()
		return serr == nil && snap.ScrollbackRows > 10
	}, 5*time.Second, 25*time.Millisecond)

	// Coalesced Ctrl+C + Ctrl+L in one WriteInput must still clear scrollback.
	_, err = sess.WriteInput([]byte{0x03, 0x0c})
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		snap, serr := sess.RenderSnapshot()
		return serr == nil && snap.ScrollbackRows == 0
	}, 3*time.Second, 20*time.Millisecond)
}
