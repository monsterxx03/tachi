package termvt

import (
	"html"
	"strings"
	"sync"
	"time"
)

const (
	// ghosttyHTMLDivOpen is the root wrapper emitted by libghostty-vt's HTML formatter.
	ghosttyHTMLDivOpen     = `<div style="font-family: monospace; white-space: pre;">`
	ghosttyHTMLDivClose    = `</div>`
	ghosttyHTMLDivBoundary = ghosttyHTMLDivClose + ghosttyHTMLDivOpen

	// maxScrollShift bounds how far we scan for a top-of-scrollback eviction shift.
	maxScrollShift = 128
	// maxAnchorScan bounds how many leading rows we scan to find a non-empty anchor line.
	maxAnchorScan = 32
	// minFullFallbackRows avoids promoting tiny-screen edits to full frames prematurely.
	minFullFallbackRows = 8
)

// RowPatch replaces a single row after any DropTop eviction has been applied.
type RowPatch struct {
	Index int    `json:"i"`
	HTML  string `json:"h"`
}

// FrameDiff describes how to transform a prior (style, rows) frame into the next one.
type FrameDiff struct {
	Full      bool       `json:"full,omitempty"`
	Style     *string    `json:"style,omitempty"`
	DropTop   int        `json:"dropTop,omitempty"`
	TotalRows int        `json:"totalRows"`
	Rows      []string   `json:"rows,omitempty"`
	Patches   []RowPatch `json:"patches,omitempty"`
}

// ParseHTMLRows splits libghostty-vt's HTML output into pure CSS (without the
// surrounding <style> tags) and one HTML fragment per terminal row.
func ParseHTMLRows(raw string) (style string, rows []string, ok bool) {
	if raw == "" {
		return "", []string{}, false
	}
	endStyle := strings.Index(raw, "</style>")
	if endStyle < 0 {
		return "", nil, false
	}
	styleBlock := raw[:endStyle+len("</style>")]
	wrapped := raw[endStyle+len("</style>"):]
	if !strings.HasPrefix(wrapped, ghosttyHTMLDivOpen) || !strings.HasSuffix(wrapped, ghosttyHTMLDivClose) {
		return "", nil, false
	}
	// Extract pure CSS from <style ...>...</style>.
	if gt := strings.IndexByte(styleBlock, '>'); gt >= 0 && gt+1 <= endStyle {
		style = styleBlock[gt+1 : endStyle]
	}
	body := wrapped[len(ghosttyHTMLDivOpen) : len(wrapped)-len(ghosttyHTMLDivClose)]
	if strings.Contains(body, ghosttyHTMLDivBoundary) {
		body = strings.ReplaceAll(body, ghosttyHTMLDivBoundary, "\n")
	}
	rows = strings.Split(body, "\n")
	return style, rows, true
}

// PlainToRows escapes plain text into row HTML fragments so screens without
// styled HTML (e.g. adopted pipe processes) render through the same row pipeline.
func PlainToRows(plain string) []string {
	if plain == "" {
		return []string{}
	}
	lines := strings.Split(plain, "\n")
	rows := make([]string, len(lines))
	for i, line := range lines {
		rows[i] = html.EscapeString(line)
	}
	return rows
}

// HasVisibleRowContent reports whether at least one row contains visible non-space text.
func HasVisibleRowContent(rows []string) bool {
	for _, row := range rows {
		if rowHasVisibleText(row) {
			return true
		}
	}
	return false
}

func rowHasVisibleText(row string) bool {
	inTag := false
	for i := 0; i < len(row); i++ {
		c := row[i]
		if c == '<' {
			inTag = true
			continue
		}
		if c == '>' {
			inTag = false
			continue
		}
		if inTag {
			continue
		}
		if c != ' ' && c != '\t' && c != '\r' && c != '\n' {
			return true
		}
	}
	return false
}

// ComputeDiff produces a compact row-level diff from (prevStyle, prevRows) to
// (nextStyle, nextRows). It detects top-of-scrollback line evictions via DropTop
// and automatically falls back to a Full frame when more than half the rows changed.
func ComputeDiff(prevStyle string, prevRows []string, nextStyle string, nextRows []string) FrameDiff {
	if nextRows == nil {
		nextRows = []string{}
	}
	if prevRows == nil {
		st := nextStyle
		copied := append([]string(nil), nextRows...)
		return FrameDiff{
			Full:      true,
			Style:     &st,
			TotalRows: len(copied),
			Rows:      copied,
		}
	}

	dropTop := detectScrollShift(prevRows, nextRows)
	base := prevRows[dropTop:]

	var patches []RowPatch
	for i, row := range nextRows {
		if i >= len(base) || base[i] != row {
			patches = append(patches, RowPatch{Index: i, HTML: row})
		}
	}

	if len(nextRows) > minFullFallbackRows && len(patches) > len(nextRows)/2 {
		st := nextStyle
		copied := append([]string(nil), nextRows...)
		return FrameDiff{
			Full:      true,
			Style:     &st,
			TotalRows: len(copied),
			Rows:      copied,
		}
	}

	diff := FrameDiff{
		Full:      false,
		DropTop:   dropTop,
		TotalRows: len(nextRows),
		Patches:   patches,
	}
	if nextStyle != prevStyle {
		st := nextStyle
		diff.Style = &st
	}
	return diff
}

// detectScrollShift detects when scrollback eviction dropped k rows from the top
// of prev so that prev[k:] aligns with next[:]. Returns 0 if no clear shift exists.
func detectScrollShift(prev, next []string) int {
	if len(prev) < 4 || len(next) < 4 {
		return 0
	}
	if prev[0] == next[0] && prev[1] == next[1] {
		return 0
	}
	// Pick the first non-empty row in next as an anchor so leading blank lines
	// don't produce false-positive shifts.
	anchor := -1
	scanLimit := min(len(next), maxAnchorScan)
	for i := 0; i < scanLimit; i++ {
		if next[i] != "" {
			anchor = i
			break
		}
	}
	if anchor < 0 {
		return 0
	}
	anchorVal := next[anchor]
	maxK := min(len(prev)-anchor-1, maxScrollShift)
	for k := 1; k <= maxK; k++ {
		if prev[anchor+k] != anchorVal {
			continue
		}
		// Verify surrounding rows align well enough to confirm a real scroll shift.
		overlap := min(len(prev)-k, len(next))
		if overlap < 3 {
			continue
		}
		checkEnd := min(overlap, anchor+8)
		matches := 0
		total := 0
		for j := 0; j < checkEnd; j++ {
			total++
			if prev[k+j] == next[j] {
				matches++
			}
		}
		if matches*4 >= total*3 {
			return k
		}
	}
	return 0
}

// Coalescer implements a leading-edge + trailing-edge serialized notifier.
// The first Trigger after an idle period runs fn immediately (0ms latency) on a
// background goroutine; bursts during the cooldown window coalesce into a single
// trailing invocation once the cooldown elapses. Invocations of fn never overlap.
type Coalescer struct {
	interval time.Duration
	fn       func()

	mu        sync.Mutex
	lastEmit  time.Time
	running   bool
	pending   bool
	immediate bool
	timer     *time.Timer
	closed    bool
}

// NewCoalescer creates a Coalescer that runs fn at most once per interval under
// continuous load while firing immediately on the leading edge after idle.
func NewCoalescer(interval time.Duration, fn func()) *Coalescer {
	return &Coalescer{
		interval: interval,
		fn:       fn,
	}
}

// Trigger requests an invocation of fn, firing immediately when idle or
// scheduling a trailing invocation after the cooldown window.
func (c *Coalescer) Trigger() {
	c.trigger(false)
}

// TriggerNow bypasses any remaining cooldown and runs fn as soon as possible,
// serialized with any in-flight invocation.
func (c *Coalescer) TriggerNow() {
	c.trigger(true)
}

func (c *Coalescer) trigger(immediate bool) {
	c.mu.Lock()
	if c.closed || c.fn == nil {
		c.mu.Unlock()
		return
	}
	c.pending = true
	if immediate {
		c.immediate = true
	}
	if c.running {
		c.mu.Unlock()
		return
	}
	var wait time.Duration
	if !c.lastEmit.IsZero() {
		wait = c.interval - time.Since(c.lastEmit)
	}
	if immediate || wait <= 0 {
		if c.timer != nil {
			c.timer.Stop()
			c.timer = nil
		}
		c.running = true
		c.pending = false
		c.immediate = false
		c.mu.Unlock()
		go c.runLoop()
		return
	}
	if c.timer == nil {
		c.timer = time.AfterFunc(wait, c.onTimer)
	}
	c.mu.Unlock()
}

func (c *Coalescer) onTimer() {
	c.mu.Lock()
	c.timer = nil
	if c.closed || c.running || !c.pending || c.fn == nil {
		c.mu.Unlock()
		return
	}
	c.running = true
	c.pending = false
	c.immediate = false
	c.mu.Unlock()
	c.runLoop()
}

func (c *Coalescer) runLoop() {
	for {
		c.fn()
		c.mu.Lock()
		c.lastEmit = time.Now()
		if c.closed || !c.pending {
			c.running = false
			c.mu.Unlock()
			return
		}
		if c.immediate {
			c.pending = false
			c.immediate = false
			c.mu.Unlock()
			continue
		}
		c.running = false
		if c.timer == nil {
			c.timer = time.AfterFunc(c.interval, c.onTimer)
		}
		c.mu.Unlock()
		return
	}
}

// Stop cancels any pending timer and prevents future invocations.
func (c *Coalescer) Stop() {
	c.mu.Lock()
	c.closed = true
	c.pending = false
	c.immediate = false
	if c.timer != nil {
		c.timer.Stop()
		c.timer = nil
	}
	c.mu.Unlock()
}
