package browser

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
)

// Per-page diagnostics captured from CDP events: console messages, uncaught
// exceptions, browser log entries and network requests. Everything is held in
// bounded ring buffers on the Page and cleared when the top-level document
// navigates. The read goroutine (handleDiagEvent) never takes opMu — a separate
// diagMu only guards these slices/maps, and no CDP call is made while holding it.
const (
	maxConsoleEntries = 200
	maxNetworkEntries = 200
	diagTextMaxRunes  = 500
	diagURLMaxRunes   = 300
	quietWindow       = 600 * time.Millisecond
	// pendingRequestGrace is how long a request that has not received response
	// headers may keep the network "busy" before it is treated as stalled or
	// long-lived (long-poll, blocked ad request, blob/data URL that never gets a
	// loadingFinished) and no longer blocks quiet.
	pendingRequestGrace = 5 * time.Second
	// busySummaryLimit caps how many still-busy requests a quiet timeout names.
	busySummaryLimit = 3
)

// networkEnableParams disables Chrome's in-memory response body caching because
// Tachi only tracks request metadata (URL, method, status, failure, timing) and
// never calls Network.getResponseBody.
var networkEnableParams = map[string]any{
	"maxTotalBufferSize":    0,
	"maxResourceBufferSize": 0,
}

// ConsoleEntry is one console call, uncaught exception or browser log line.
type ConsoleEntry struct {
	Level  string // log | info | warning | error | debug
	Text   string
	Source string // url:line when known
	At     time.Time
}

// NetworkRequest is one request observed for the page's current document.
type NetworkRequest struct {
	Method   string
	URL      string
	Type     string // CDP ResourceType: Document, XHR, Fetch, Script, ...
	Status   int
	Failed   string // non-empty for network-level failures (e.g. net::ERR_NAME_NOT_RESOLVED)
	Duration time.Duration
	Finished bool
	At       time.Time
}

type netRequestRecord struct {
	loaderID   string
	method     string
	url        string
	typ        string
	status     int
	failed     string
	started    time.Time
	responseAt time.Time // zero until responseReceived arrives
	duration   time.Duration
	finished   bool
}

// resetDiagnostics clears per-document diagnostics on top-level navigation.
// Because CDP fires Network.requestWillBeSent and Network.responseReceived for
// the new main document BEFORE Page.frameNavigated commits, records matching
// keepLoaderID are preserved so the new document's own request (including 4xx /
// 5xx responses) is never lost and its subsequent loadingFinished does not
// create a blank ghost entry.
// setDiagCapture records whether Network.enable / Log.enable succeeded on the
// page's main session. When they fail (e.g. a restricted attach-mode proxy
// rejects the domain) the console/network views and the quiet wait must say so
// instead of looking like a clean page.
func (p *Page) setDiagCapture(net, log bool) {
	p.diagMu.Lock()
	p.netEnabled = net
	p.logEnabled = log
	p.diagMu.Unlock()
}

func (p *Page) netCaptureEnabled() bool {
	p.diagMu.Lock()
	defer p.diagMu.Unlock()
	return p.netEnabled
}

func (p *Page) logCaptureEnabled() bool {
	p.diagMu.Lock()
	defer p.diagMu.Unlock()
	return p.logEnabled
}

func (p *Page) resetDiagnostics(keepLoaderID string) {
	p.diagMu.Lock()
	p.consoleLog = nil
	if keepLoaderID == "" || len(p.netOrder) == 0 {
		p.netRequests = nil
		p.netOrder = nil
		p.lastNetAt = time.Time{}
		p.diagMu.Unlock()
		return
	}
	keptReqs := make(map[string]*netRequestRecord)
	keptOrder := make([]string, 0, 4)
	var latest time.Time
	for _, id := range p.netOrder {
		rec := p.netRequests[id]
		if rec == nil || rec.loaderID != keepLoaderID {
			continue
		}
		keptReqs[id] = rec
		keptOrder = append(keptOrder, id)
		t := rec.started
		if rec.finished && rec.duration > 0 {
			t = t.Add(rec.duration)
		}
		if t.After(latest) {
			latest = t
		}
	}
	if len(keptOrder) == 0 {
		p.netRequests = nil
		p.netOrder = nil
		p.lastNetAt = time.Time{}
	} else {
		p.netRequests = keptReqs
		p.netOrder = keptOrder
		p.lastNetAt = latest
	}
	p.diagMu.Unlock()
}

func (p *Page) appendConsole(level, text, source string) {
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	e := ConsoleEntry{
		Level:  level,
		Text:   truncRunes(text, diagTextMaxRunes),
		Source: truncRunes(source, diagURLMaxRunes),
		At:     time.Now(),
	}
	p.diagMu.Lock()
	if len(p.consoleLog) >= maxConsoleEntries {
		p.consoleLog = append(p.consoleLog[1:], e)
	} else {
		p.consoleLog = append(p.consoleLog, e)
	}
	p.diagMu.Unlock()
}

// netRecord returns the record for id, creating it (and trimming the oldest
// entry when the ring is full) if needed. Caller holds p.diagMu.
func (p *Page) netRecordLocked(id string) *netRequestRecord {
	if p.netRequests == nil {
		p.netRequests = map[string]*netRequestRecord{}
	}
	if rec := p.netRequests[id]; rec != nil {
		return rec
	}
	rec := &netRequestRecord{started: time.Now()}
	for len(p.netOrder) >= maxNetworkEntries {
		oldest := p.netOrder[0]
		p.netOrder = p.netOrder[1:]
		if cur := p.netRequests[oldest]; cur != nil && !cur.finished {
			// Evicted while still in flight: stop counting it as activity.
			cur.finished = true
		}
		delete(p.netRequests, oldest)
	}
	p.netRequests[id] = rec
	p.netOrder = append(p.netOrder, id)
	return rec
}

// networkQuiet reports whether nothing happened on the wire for at least
// quietWindow and nothing is about to make something happen. A request blocks
// quiet only while it is still waiting for response headers (and has not been
// waiting longer than pendingRequestGrace). Once headers arrived the request
// no longer blocks by itself: while body data is still arriving, lastNetAt
// keeps moving (Network.dataReceived), and a quiet wire means it finished or is
// a long-lived stream (long-poll, streaming download) that should not hold a
// page open forever. EventSource / WebSocket are excluded for the same reason.
func (p *Page) networkQuiet() bool {
	p.diagMu.Lock()
	defer p.diagMu.Unlock()
	now := time.Now()
	if !p.lastNetAt.IsZero() && now.Sub(p.lastNetAt) < quietWindow {
		return false
	}
	for _, rec := range p.netRequests {
		if rec == nil || rec.finished {
			continue
		}
		if rec.typ == "EventSource" || rec.typ == "WebSocket" {
			continue
		}
		if !rec.responseAt.IsZero() {
			continue
		}
		if now.Sub(rec.started) >= pendingRequestGrace {
			continue
		}
		return false
	}
	return true
}

// networkIdleFor is how long the wire has been quiet, or 0 when nothing was
// ever observed for this document.
func (p *Page) networkIdleFor() time.Duration {
	p.diagMu.Lock()
	defer p.diagMu.Unlock()
	if p.lastNetAt.IsZero() {
		return 0
	}
	return time.Since(p.lastNetAt)
}

// networkBusySummary names up to limit requests that are currently keeping the
// network "busy" in the networkQuiet sense, so a quiet timeout can say what it
// was waiting for instead of leaving the caller guessing.
func (p *Page) networkBusySummary(limit int) string {
	p.diagMu.Lock()
	defer p.diagMu.Unlock()
	now := time.Now()
	type busyReq struct {
		age  time.Duration
		text string
	}
	var items []busyReq
	for _, id := range p.netOrder {
		rec := p.netRequests[id]
		if rec == nil || rec.finished {
			continue
		}
		if rec.typ == "EventSource" || rec.typ == "WebSocket" {
			continue
		}
		state := "waiting for response"
		if !rec.responseAt.IsZero() {
			state = "response body still streaming"
			if now.Sub(p.lastNetAt) >= quietWindow {
				continue
			}
		} else if now.Sub(rec.started) >= pendingRequestGrace {
			continue
		}
		method := rec.method
		if method == "" {
			method = "GET"
		}
		age := now.Sub(rec.started)
		items = append(items, busyReq{
			age:  age,
			text: fmt.Sprintf("%s %s (%s, %s)", method, truncRunes(rec.url, 120), state, age.Round(100*time.Millisecond)),
		})
	}
	if len(items) == 0 {
		return ""
	}
	sort.Slice(items, func(i, j int) bool { return items[i].age > items[j].age })
	if limit > 0 && len(items) > limit {
		items = items[:limit]
	}
	parts := make([]string, len(items))
	for i, it := range items {
		parts[i] = it.text
	}
	return strings.Join(parts, "; ")
}

func (p *Page) consoleEntries() []ConsoleEntry {
	p.diagMu.Lock()
	defer p.diagMu.Unlock()
	return append([]ConsoleEntry(nil), p.consoleLog...)
}

func (p *Page) networkRequests() []NetworkRequest {
	p.diagMu.Lock()
	defer p.diagMu.Unlock()
	out := make([]NetworkRequest, 0, len(p.netOrder))
	for _, id := range p.netOrder {
		rec := p.netRequests[id]
		if rec == nil {
			continue
		}
		out = append(out, NetworkRequest{
			Method:   rec.method,
			URL:      rec.url,
			Type:     rec.typ,
			Status:   rec.status,
			Failed:   rec.failed,
			Duration: rec.duration,
			Finished: rec.finished,
			At:       rec.started,
		})
	}
	return out
}

func (m *Manager) pageForEventSession(sessionID string) *Page {
	if v, ok := m.pageBySession.Load(sessionID); ok {
		return v.(*Page)
	}
	if v, ok := m.ownerByFrameSession.Load(sessionID); ok {
		return v.(*Page)
	}
	return nil
}

type consoleArg struct {
	Type        string          `json:"type"`
	Value       json.RawMessage `json:"value"`
	Description string          `json:"description"`
}

func formatConsoleArg(a consoleArg) string {
	if len(a.Value) > 0 {
		if a.Type == "string" {
			var s string
			if json.Unmarshal(a.Value, &s) == nil {
				return s
			}
		}
		return string(a.Value)
	}
	if a.Description != "" {
		return a.Description
	}
	return a.Type
}

func consoleLevel(t string) string {
	switch t {
	case "error", "assert":
		return "error"
	case "warning":
		return "warning"
	case "info":
		return "info"
	case "debug", "verbose":
		return "debug"
	default:
		return "log"
	}
}

type consoleCallFrame struct {
	URL          string `json:"url"`
	LineNumber   int    `json:"lineNumber"`
	ColumnNumber int    `json:"columnNumber"`
}

func frameSource(url string, line int) string {
	url = strings.TrimSpace(url)
	if url == "" {
		return ""
	}
	if line > 0 {
		return fmt.Sprintf("%s:%d", url, line)
	}
	return url
}

// isNetworkURL reports whether a request URL is a real network endpoint. blob:
// / data: / chrome-extension: URLs are local resources: they get a
// requestWillBeSent, but blob: never receives loadingFinished, so recording
// them would leave a permanently in-flight entry that blocks the quiet wait.
func isNetworkURL(rawURL string) bool {
	u := strings.ToLower(strings.TrimSpace(rawURL))
	return strings.HasPrefix(u, "http://") || strings.HasPrefix(u, "https://") ||
		strings.HasPrefix(u, "ws://") || strings.HasPrefix(u, "wss://")
}

// handleDiagEvent consumes the console / log / network CDP events that feed the
// diagnostics buffers. It runs on the CDP read goroutine and must never block
// on a CDP call or take opMu. Returns true when the event was consumed.
func (m *Manager) handleDiagEvent(sessionID, method string, params json.RawMessage) bool {
	switch method {
	case "Runtime.consoleAPICalled":
		var p struct {
			Type       string       `json:"type"`
			Args       []consoleArg `json:"args"`
			StackTrace *struct {
				CallFrames []consoleCallFrame `json:"callFrames"`
			} `json:"stackTrace"`
		}
		if json.Unmarshal(params, &p) != nil {
			return true
		}
		page := m.pageForEventSession(sessionID)
		if page == nil {
			return true
		}
		parts := make([]string, 0, len(p.Args))
		for _, a := range p.Args {
			parts = append(parts, formatConsoleArg(a))
		}
		source := ""
		if p.StackTrace != nil && len(p.StackTrace.CallFrames) > 0 {
			f := p.StackTrace.CallFrames[0]
			source = frameSource(f.URL, f.LineNumber+1) // CDP lines are 0-based
		}
		page.appendConsole(consoleLevel(p.Type), strings.Join(parts, " "), source)
		return true
	case "Runtime.exceptionThrown":
		var p struct {
			ExceptionDetails struct {
				Text       string `json:"text"`
				URL        string `json:"url"`
				LineNumber int    `json:"lineNumber"`
				Exception  *struct {
					Description string `json:"description"`
				} `json:"exception"`
			} `json:"exceptionDetails"`
		}
		if json.Unmarshal(params, &p) != nil {
			return true
		}
		page := m.pageForEventSession(sessionID)
		if page == nil {
			return true
		}
		text := p.ExceptionDetails.Text
		if p.ExceptionDetails.Exception != nil && p.ExceptionDetails.Exception.Description != "" {
			text = p.ExceptionDetails.Exception.Description
		}
		page.appendConsole("error", text, frameSource(p.ExceptionDetails.URL, p.ExceptionDetails.LineNumber+1))
		return true
	case "Log.entryAdded":
		var p struct {
			Entry struct {
				Source     string `json:"source"`
				Level      string `json:"level"`
				Text       string `json:"text"`
				URL        string `json:"url"`
				LineNumber *int   `json:"lineNumber"`
			} `json:"entry"`
		}
		if json.Unmarshal(params, &p) != nil {
			return true
		}
		page := m.pageForEventSession(sessionID)
		if page == nil {
			return true
		}
		text := p.Entry.Text
		if p.Entry.Source != "" && p.Entry.Source != "javascript" {
			text = p.Entry.Source + ": " + text
		}
		line := 0
		if p.Entry.LineNumber != nil && *p.Entry.LineNumber >= 0 {
			line = *p.Entry.LineNumber + 1 // CDP lines are 0-based
		}
		page.appendConsole(consoleLevel(p.Entry.Level), text, frameSource(p.Entry.URL, line))
		return true
	case "Network.requestWillBeSent":
		var p struct {
			RequestID string `json:"requestId"`
			LoaderID  string `json:"loaderId"`
			Type      string `json:"type"`
			Request   struct {
				URL    string `json:"url"`
				Method string `json:"method"`
			} `json:"request"`
		}
		if json.Unmarshal(params, &p) != nil || p.RequestID == "" {
			return true
		}
		if !isNetworkURL(p.Request.URL) {
			return true
		}
		page := m.pageForEventSession(sessionID)
		if page == nil {
			return true
		}
		now := time.Now()
		page.diagMu.Lock()
		rec := page.netRecordLocked(p.RequestID)
		if p.LoaderID != "" {
			rec.loaderID = p.LoaderID
		}
		rec.method = p.Request.Method
		rec.url = p.Request.URL
		if p.Type != "" {
			rec.typ = p.Type
		}
		rec.started = now
		rec.responseAt = time.Time{} // a redirect hop starts a fresh wait for headers
		page.lastNetAt = now
		page.diagMu.Unlock()
		return true
	case "Network.responseReceived":
		var p struct {
			RequestID string `json:"requestId"`
			Type      string `json:"type"`
			Response  struct {
				URL    string `json:"url"`
				Status int    `json:"status"`
			} `json:"response"`
		}
		if json.Unmarshal(params, &p) != nil || p.RequestID == "" {
			return true
		}
		page := m.pageForEventSession(sessionID)
		if page == nil {
			return true
		}
		now := time.Now()
		page.diagMu.Lock()
		rec := page.netRequests[p.RequestID]
		if rec == nil {
			page.diagMu.Unlock()
			return true
		}
		rec.status = p.Response.Status
		if p.Type != "" {
			rec.typ = p.Type
		}
		if rec.url == "" {
			rec.url = p.Response.URL
		}
		if rec.responseAt.IsZero() {
			rec.responseAt = now
		}
		page.lastNetAt = now
		page.diagMu.Unlock()
		return true
	case "Network.dataReceived":
		var p struct {
			RequestID string `json:"requestId"`
		}
		if json.Unmarshal(params, &p) != nil || p.RequestID == "" {
			return true
		}
		page := m.pageForEventSession(sessionID)
		if page == nil {
			return true
		}
		page.diagMu.Lock()
		if rec := page.netRequests[p.RequestID]; rec != nil && !rec.finished {
			page.lastNetAt = time.Now()
		}
		page.diagMu.Unlock()
		return true
	case "Network.loadingFinished":
		var p struct {
			RequestID string `json:"requestId"`
		}
		if json.Unmarshal(params, &p) != nil || p.RequestID == "" {
			return true
		}
		page := m.pageForEventSession(sessionID)
		if page == nil {
			return true
		}
		now := time.Now()
		page.diagMu.Lock()
		rec := page.netRequests[p.RequestID]
		if rec == nil {
			page.diagMu.Unlock()
			return true
		}
		rec.finished = true
		rec.duration = now.Sub(rec.started)
		page.lastNetAt = now
		page.diagMu.Unlock()
		return true
	case "Network.loadingFailed":
		var p struct {
			RequestID string `json:"requestId"`
			ErrorText string `json:"errorText"`
			Canceled  bool   `json:"canceled"`
			Type      string `json:"type"`
		}
		if json.Unmarshal(params, &p) != nil || p.RequestID == "" {
			return true
		}
		page := m.pageForEventSession(sessionID)
		if page == nil {
			return true
		}
		now := time.Now()
		page.diagMu.Lock()
		rec := page.netRequests[p.RequestID]
		if rec == nil {
			page.diagMu.Unlock()
			return true
		}
		rec.finished = true
		rec.duration = now.Sub(rec.started)
		rec.failed = p.ErrorText
		if rec.failed == "" && p.Canceled {
			rec.failed = "canceled"
		}
		if p.Type != "" && rec.typ == "" {
			rec.typ = p.Type
		}
		page.lastNetAt = now
		page.diagMu.Unlock()
		return true
	}
	return false
}

// ConsoleLog formats the page's recent console messages, exceptions and log
// entries (newest entries kept when the detail budget runs out).
func (m *Manager) ConsoleLog(ctx context.Context, detail, query string) (string, error) {
	if detail == "" {
		detail = detailStandard
	}
	q := strings.ToLower(strings.TrimSpace(query))
	var out string
	err := m.withScopePage(ctx, func(page *Page) error {
		entries := page.consoleEntries()
		total := 0
		lines := make([]string, 0, len(entries))
		for _, e := range entries {
			line := fmt.Sprintf("[%s] %s", e.Level, e.Text)
			if e.Source != "" {
				line += " (" + e.Source + ")"
			}
			if q != "" && !strings.Contains(strings.ToLower(line), q) {
				continue
			}
			total++
			lines = append(lines, line)
		}
		logOK := page.logCaptureEnabled()
		if total == 0 {
			if q != "" {
				out = fmt.Sprintf("(no console messages matching %q)", query)
			} else {
				out = "(no console messages)"
			}
			if !logOK {
				out += "\nNote: browser log capture is not enabled for this tab (console calls and uncaught exceptions are still shown)."
			}
			return nil
		}
		kept, omitted := keepRecentLines(lines, detailCharLimit(detail))
		header := fmt.Sprintf("Console (%d):", total)
		if omitted > 0 {
			header = fmt.Sprintf("Console (%d, showing last %d):", total, total-omitted)
		}
		out = header + "\n" + strings.Join(kept, "\n")
		if !logOK {
			out = "Note: browser log capture is not enabled for this tab (console calls and uncaught exceptions are still shown).\n" + out
		}
		return nil
	})
	return out, err
}

// NetworkLog formats the page's recent network requests. failedOnly keeps only
// failures (network errors or HTTP status >= 400).
func (m *Manager) NetworkLog(ctx context.Context, detail, query string, failedOnly bool) (string, error) {
	if detail == "" {
		detail = detailStandard
	}
	q := strings.ToLower(strings.TrimSpace(query))
	var out string
	err := m.withScopePage(ctx, func(page *Page) error {
		reqs := page.networkRequests()
		total, inflight := 0, 0
		lines := make([]string, 0, len(reqs))
		for _, r := range reqs {
			if !r.Finished {
				inflight++
			}
			if failedOnly && r.Failed == "" && r.Status > 0 && r.Status < 400 {
				continue
			}
			if failedOnly && r.Failed == "" && r.Status == 0 {
				continue
			}
			line := formatNetworkRequest(r)
			if q != "" && !strings.Contains(strings.ToLower(line), q) {
				continue
			}
			total++
			lines = append(lines, line)
		}
		captureOK := page.netCaptureEnabled()
		if total == 0 {
			switch {
			case !captureOK:
				out = "(no network requests — network capture is not enabled for this tab)"
			case q != "":
				out = fmt.Sprintf("(no network requests matching %q)", query)
			case failedOnly:
				out = "(no failed network requests)"
			default:
				out = "(no network requests)"
			}
			return nil
		}
		kept, omitted := keepRecentLines(lines, detailCharLimit(detail))
		header := fmt.Sprintf("Network (%d requests, %d in flight):", total, inflight)
		if failedOnly {
			header = fmt.Sprintf("Network failed requests (%d, %d in flight):", total, inflight)
		}
		if omitted > 0 {
			header = fmt.Sprintf("%s (showing last %d)", strings.TrimSuffix(header, ":"), total-omitted) + ":"
		}
		out = header + "\n" + strings.Join(kept, "\n")
		if !captureOK {
			out = "Note: network capture is not enabled for this tab; the list may be incomplete.\n" + out
		}
		return nil
	})
	return out, err
}

func formatNetworkRequest(r NetworkRequest) string {
	method := r.Method
	if method == "" {
		method = "GET"
	}
	typ := ""
	if r.Type != "" {
		typ = " [" + r.Type + "]"
	}
	var b strings.Builder
	switch {
	case r.Failed != "":
		fmt.Fprintf(&b, "FAILED %s %s%s — %s", method, truncRunes(r.URL, diagURLMaxRunes), typ, r.Failed)
	case r.Status > 0:
		fmt.Fprintf(&b, "%d %s %s%s", r.Status, method, truncRunes(r.URL, diagURLMaxRunes), typ)
	default:
		fmt.Fprintf(&b, "PENDING %s %s%s", method, truncRunes(r.URL, diagURLMaxRunes), typ)
	}
	if r.Finished && r.Duration > 0 {
		fmt.Fprintf(&b, " %dms", r.Duration.Milliseconds())
	}
	return b.String()
}

// keepRecentLines keeps as many trailing lines as fit the character budget, so
// the newest entries (the ones near the failure) survive truncation. It returns
// the lines to print (a notice line is prepended when anything was dropped) and
// how many original lines were omitted — the notice line is not counted as an
// entry, so callers can report "showing last N" accurately.
func keepRecentLines(lines []string, limit int) (kept []string, omitted int) {
	if limit <= 0 {
		return lines, 0
	}
	used := 0
	start := len(lines)
	for i := len(lines) - 1; i >= 0; i-- {
		n := len(lines[i]) + 1
		if used+n > limit && i != len(lines)-1 {
			break
		}
		used += n
		start = i
	}
	if start == 0 {
		return lines, 0
	}
	out := append([]string(nil), lines[start:]...)
	return append([]string{fmt.Sprintf("… (%d earlier entries omitted)", start)}, out...), start
}
