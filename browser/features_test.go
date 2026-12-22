package browser

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestRealisticUserAgent(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fixture")
	}
	fake := filepath.Join(t.TempDir(), "fake-chrome")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\necho 'Google Chrome 159.0.8154.108'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	ua := realisticUserAgent(fake)
	if !strings.Contains(ua, "Chrome/159.0.0.0") || !strings.Contains(ua, "Mozilla/5.0") {
		t.Errorf("user agent = %q, want normal Chrome UA with major 159", ua)
	}
	if strings.Contains(ua, "Headless") {
		t.Errorf("user agent %q must not mention Headless", ua)
	}
	if got := realisticUserAgent(filepath.Join(t.TempDir(), "missing")); got != "" {
		t.Errorf("missing binary should yield empty UA, got %q", got)
	}
}

func TestFormatEvalResult(t *testing.T) {
	cases := []struct {
		name                 string
		typ                  string
		value                string
		desc, unserializable string
		want                 string
	}{
		{"string", "string", `"hello"`, "", "", "hello"},
		{"number", "number", "42", "", "", "42"},
		{"object", "object", `{"a":1}`, "", "", `{"a":1}`},
		{"undefined", "undefined", "", "", "", "undefined"},
		{"description only", "object", "", "Promise", "", "Promise"},
		{"unserializable", "number", "", "", "NaN", "NaN"},
		{"empty", "", "", "", "", "(no result)"},
	}
	for _, tc := range cases {
		var raw json.RawMessage
		if tc.value != "" {
			raw = json.RawMessage(tc.value)
		}
		if got := formatEvalResult(tc.typ, raw, tc.desc, tc.unserializable); got != tc.want {
			t.Errorf("%s: formatEvalResult = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestKeepRecentLines(t *testing.T) {
	lines := []string{"aaaaaaaaaa", "bbbbbbbbbb", "cccccccccc", "dddddddddd"}
	got, omitted := keepRecentLines(lines, 25)
	if omitted != 2 || len(got) != 3 || got[0] != "… (2 earlier entries omitted)" || got[1] != "cccccccccc" || got[2] != "dddddddddd" {
		t.Errorf("keepRecentLines = %#v omitted=%d", got, omitted)
	}
	// Exactly one omitted entry must still be reported (the notice line is not an entry).
	got, omitted = keepRecentLines(lines, 15)
	if omitted != 3 || len(got) != 2 || got[0] != "… (3 earlier entries omitted)" || got[1] != "dddddddddd" {
		t.Errorf("keepRecentLines tight = %#v omitted=%d", got, omitted)
	}
	if all, omitted := keepRecentLines(lines, 1000); omitted != 0 || len(all) != 4 {
		t.Errorf("keepRecentLines with room should keep everything, got %#v omitted=%d", all, omitted)
	}
}

func TestDiagCaptureFlags(t *testing.T) {
	p := &Page{}
	if p.netCaptureEnabled() || p.logCaptureEnabled() {
		t.Fatal("capture must be reported off until the domains are enabled")
	}
	p.setDiagCapture(true, false)
	if !p.netCaptureEnabled() || p.logCaptureEnabled() {
		t.Fatal("setDiagCapture did not record net/log separately")
	}
}

func TestConsoleFormatting(t *testing.T) {
	if got := formatConsoleArg(consoleArg{Type: "string", Value: json.RawMessage(`"hi"`)}); got != "hi" {
		t.Errorf("string arg = %q", got)
	}
	if got := formatConsoleArg(consoleArg{Type: "number", Value: json.RawMessage(`7`)}); got != "7" {
		t.Errorf("number arg = %q", got)
	}
	if got := formatConsoleArg(consoleArg{Type: "object", Description: "Object"}); got != "Object" {
		t.Errorf("description arg = %q", got)
	}
	if consoleLevel("warning") != "warning" || consoleLevel("assert") != "error" || consoleLevel("debug") != "debug" || consoleLevel("log") != "log" {
		t.Error("consoleLevel mapping changed")
	}
}

func TestNetworkQuietRules(t *testing.T) {
	t.Run("waiting for response blocks", func(t *testing.T) {
		p := &Page{}
		p.diagMu.Lock()
		rec := p.netRecordLocked("r1")
		rec.url = "https://example.test/slow"
		p.lastNetAt = time.Now().Add(-time.Second)
		p.diagMu.Unlock()
		if p.networkQuiet() {
			t.Fatal("a request still waiting for response headers must block quiet")
		}
	})
	t.Run("response received and wire quiet does not block", func(t *testing.T) {
		p := &Page{}
		p.diagMu.Lock()
		rec := p.netRecordLocked("r1")
		rec.url = "https://example.test/stream"
		rec.started = time.Now()
		rec.responseAt = time.Now()
		p.lastNetAt = time.Now().Add(-2 * quietWindow)
		p.diagMu.Unlock()
		if !p.networkQuiet() {
			t.Fatal("a streaming response with a quiet wire should not block quiet")
		}
	})
	t.Run("stalled request past the grace period does not block", func(t *testing.T) {
		p := &Page{}
		p.diagMu.Lock()
		rec := p.netRecordLocked("r1")
		rec.url = "https://example.test/stalled"
		rec.started = time.Now().Add(-pendingRequestGrace - time.Second)
		p.lastNetAt = time.Now().Add(-pendingRequestGrace - time.Second)
		p.diagMu.Unlock()
		if !p.networkQuiet() {
			t.Fatal("a request past pendingRequestGrace must stop blocking quiet")
		}
	})
	t.Run("recent wire activity keeps quiet off", func(t *testing.T) {
		p := &Page{}
		p.diagMu.Lock()
		rec := p.netRecordLocked("r1")
		rec.url = "https://example.test/stream"
		rec.responseAt = time.Now()
		p.lastNetAt = time.Now()
		p.diagMu.Unlock()
		if p.networkQuiet() {
			t.Fatal("recent data activity must hold quiet off")
		}
	})
}

func TestNetworkBusySummary(t *testing.T) {
	p := &Page{}
	p.diagMu.Lock()
	rec := p.netRecordLocked("r1")
	rec.method = "POST"
	rec.url = "https://example.test/api/submit"
	p.diagMu.Unlock()
	got := p.networkBusySummary(3)
	if !strings.Contains(got, "POST https://example.test/api/submit") || !strings.Contains(got, "waiting for response") {
		t.Errorf("networkBusySummary = %q", got)
	}
	p.diagMu.Lock()
	rec.responseAt = time.Now()
	rec.started = time.Now()
	p.lastNetAt = time.Now()
	p.diagMu.Unlock()
	if got := p.networkBusySummary(3); !strings.Contains(got, "still streaming") {
		t.Errorf("networkBusySummary streaming = %q", got)
	}
}

func TestIsNetworkURL(t *testing.T) {
	for _, u := range []string{"https://a.test", "http://a.test", "wss://a.test/ws"} {
		if !isNetworkURL(u) {
			t.Errorf("%q should count as a network URL", u)
		}
	}
	for _, u := range []string{"blob:https://www.bilibili.com/x", "data:text/javascript,1", "chrome-extension://abc/x.js", "about:blank"} {
		if isNetworkURL(u) {
			t.Errorf("%q must not count as a network URL", u)
		}
	}
}

func TestBlobRequestNotRecorded(t *testing.T) {
	m := New(t.TempDir())
	page := &Page{m: m}
	m.pageBySession.Store("s1", page)
	m.handleDiagEvent("s1", "Network.requestWillBeSent", json.RawMessage(`{"requestId":"b1","type":"Script","request":{"url":"blob:https://www.bilibili.com/deadbeef","method":"GET"}}`))
	if len(page.netOrder) != 0 {
		t.Fatalf("blob: request must not be recorded, got %#v", page.netOrder)
	}
	m.handleDiagEvent("s1", "Network.requestWillBeSent", json.RawMessage(`{"requestId":"h1","type":"XHR","request":{"url":"https://api.test/x","method":"GET"}}`))
	if len(page.netOrder) != 1 {
		t.Fatalf("http request should be recorded, got %#v", page.netOrder)
	}
}

func TestNetworkQuietTransitions(t *testing.T) {
	p := &Page{}
	if !p.networkQuiet() {
		t.Fatal("fresh page should be quiet")
	}
	p.diagMu.Lock()
	rec := p.netRecordLocked("r1")
	rec.url = "https://example.test/"
	p.lastNetAt = time.Now()
	p.diagMu.Unlock()
	if p.networkQuiet() {
		t.Fatal("in-flight request must keep the page busy")
	}
	p.diagMu.Lock()
	rec.finished = true
	p.lastNetAt = time.Now().Add(-2 * quietWindow)
	p.diagMu.Unlock()
	if !p.networkQuiet() {
		t.Fatal("finished request with an old activity timestamp should be quiet")
	}
	// Long-lived EventSource stream must not keep networkQuiet false forever.
	p.diagMu.Lock()
	sse := p.netRecordLocked("r-sse")
	sse.url = "https://example.test/events"
	sse.typ = "EventSource"
	p.lastNetAt = time.Now().Add(-2 * quietWindow)
	p.diagMu.Unlock()
	if !p.networkQuiet() {
		t.Fatal("in-flight EventSource stream should not block networkQuiet")
	}
	p.diagMu.Lock()
	rec2 := p.netRecordLocked("r2")
	rec2.url = "https://example.test/2"
	p.lastNetAt = time.Now()
	p.diagMu.Unlock()
	if p.networkQuiet() {
		t.Fatal("recent activity must hold quiet off")
	}
}

func TestDiagnosticsResetAndNoGhostRecords(t *testing.T) {
	m := &Manager{}
	p := &Page{}
	m.pageBySession.Store("sess-1", p)

	// Old document request + new document request before frameNavigated commits.
	m.handleDiagEvent("sess-1", "Network.requestWillBeSent", json.RawMessage(`{"requestId":"old-1","loaderId":"loader-old","type":"Fetch","request":{"url":"https://a.test/old","method":"GET"}}`))
	m.handleDiagEvent("sess-1", "Network.requestWillBeSent", json.RawMessage(`{"requestId":"new-doc","loaderId":"loader-new","type":"Document","request":{"url":"https://a.test/page","method":"GET"}}`))
	m.handleDiagEvent("sess-1", "Network.responseReceived", json.RawMessage(`{"requestId":"new-doc","type":"Document","response":{"url":"https://a.test/page","status":500}}`))

	// Navigation commits with loader-new: old-1 drops, new-doc survives.
	p.resetDiagnostics("loader-new")

	// Late loadingFinished for old-1 (already dropped) must NOT create a ghost record.
	m.handleDiagEvent("sess-1", "Network.loadingFinished", json.RawMessage(`{"requestId":"old-1"}`))
	// Normal loadingFinished for new-doc updates the kept record.
	m.handleDiagEvent("sess-1", "Network.loadingFinished", json.RawMessage(`{"requestId":"new-doc"}`))

	reqs := p.networkRequests()
	if len(reqs) != 1 {
		t.Fatalf("expected 1 kept request, got %d: %#v", len(reqs), reqs)
	}
	if reqs[0].URL != "https://a.test/page" || reqs[0].Status != 500 || !reqs[0].Finished {
		t.Fatalf("unexpected kept request: %#v", reqs[0])
	}

	// Log.entryAdded uses 0-based line numbers when present and omits line when absent.
	m.handleDiagEvent("sess-1", "Log.entryAdded", json.RawMessage(`{"entry":{"source":"network","level":"error","text":"failed","url":"https://a.test/app.js","lineNumber":0}}`))
	m.handleDiagEvent("sess-1", "Log.entryAdded", json.RawMessage(`{"entry":{"source":"security","level":"warning","text":"mixed","url":"https://a.test/page"}}`))
	entries := p.consoleEntries()
	if len(entries) != 2 {
		t.Fatalf("expected 2 log entries, got %d", len(entries))
	}
	if entries[0].Source != "https://a.test/app.js:1" {
		t.Errorf("0-based line 0 should format as :1, got %q", entries[0].Source)
	}
	if entries[1].Source != "https://a.test/page" {
		t.Errorf("omitted lineNumber should omit :line, got %q", entries[1].Source)
	}
}

func TestAnnotateScreenshotMarks(t *testing.T) {
	// A small plain white JPEG; drawing marks must change it and still decode.
	src := newTestJPEG(t, 200, 120)
	marks := []screenshotMark{
		{Ref: "e1", X: 20, Y: 20, W: 60, H: 30},
		{Ref: "e12", X: 0, Y: 0, W: 50, H: 20}, // label would clip at the top-left
	}
	out, err := annotateScreenshotMarks(src, marks)
	if err != nil {
		t.Fatalf("annotateScreenshotMarks: %v", err)
	}
	if bytes.Equal(out, src) {
		t.Fatal("marks did not change the image")
	}
	img, err := jpeg.Decode(bytes.NewReader(out))
	if err != nil {
		t.Fatalf("decode annotated: %v", err)
	}
	if img.Bounds().Dx() != 200 || img.Bounds().Dy() != 120 {
		t.Fatalf("size changed: %v", img.Bounds())
	}
	// The border pixel of e1's box should be the red mark colour, not white.
	r, g, b, _ := img.At(20, 20).RGBA()
	if r>>8 < 0xc0 || g>>8 > 0x60 || b>>8 > 0x60 {
		t.Fatalf("expected red border at (20,20), got rgb(%d,%d,%d)", r>>8, g>>8, b>>8)
	}
}

func makeUniformImage(w, h int) image.Image {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(img, img.Bounds(), image.NewUniform(color.White), image.Point{}, draw.Src)
	return img
}

func newTestJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := makeUniformImage(w, h)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatalf("encode test jpeg: %v", err)
	}
	return buf.Bytes()
}

func TestWaitDescribeSelectorAndQuiet(t *testing.T) {
	got := describeWait(WaitOptions{Selector: "#result", Quiet: true})
	if !strings.Contains(got, `selector "#result"`) || !strings.Contains(got, "network") {
		t.Errorf("describeWait = %q", got)
	}
	got = describeWait(WaitOptions{Selector: ".spin", Gone: true})
	if !strings.Contains(got, "disappear") {
		t.Errorf("describeWait gone = %q", got)
	}
}

// TestDiagnosticsMarksWaitEval drives a real Chrome through the new features:
// console/network capture, numbered-mark screenshots, selector/quiet waits, and
// BrowserEval.
func TestDiagnosticsMarksWaitEval(t *testing.T) {
	if _, err := findChrome(); err != nil {
		t.Skip("no Chrome found:", err)
	}
	page := `<!doctype html><html><head><title>Features</title></head><body>
<h1>Features page</h1>
<button id="load" aria-label="Load data">Load data</button>
<div id="result"></div>
<div class="dup" style="display:none">hidden first</div>
<div class="dup">visible second</div>
<iframe id="child" src="/frame" style="width:200px;height:60px"></iframe>
<script>
document.getElementById('load').addEventListener('click', function(){
  fetch('/api/slow').then(r => r.json()).then(d => {
    console.error('boom ' + d.v);
    document.getElementById('result').textContent = 'done ' + d.v;
  });
  fetch('/api/fail');
  setTimeout(function(){
    var el = document.createElement('div');
    el.id = 'late';
    el.textContent = 'late content';
    document.body.appendChild(el);
  }, 500);
});
</script></body></html>`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/slow":
			time.Sleep(250 * time.Millisecond)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"v":42}`))
		case "/api/fail":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("nope"))
		case "/frame":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(`<!doctype html><html><body><span id="in-frame">inside iframe</span></body></html>`))
		case "/doc-500":
			w.WriteHeader(http.StatusInternalServerError)
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(`<!doctype html><html><head><title>Broken</title></head><body>Server error</body></html>`))
		default:
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(page))
		}
	}))
	defer srv.Close()

	m := New(t.TempDir())
	defer m.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	if _, err := m.Open(ctx, srv.URL, false); err != nil {
		t.Fatalf("Open: %v", err)
	}
	snap, err := m.Snapshot(ctx, detailStandard, "", "")
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	ref := refOf(t, snap, `button "Load data"`)

	// Marks screenshot: numbered boxes matching snapshot refs.
	plain, err := m.Screenshot(ctx, ScreenshotOptions{})
	if err != nil {
		t.Fatalf("Screenshot plain: %v", err)
	}
	marked, err := m.Screenshot(ctx, ScreenshotOptions{Marks: true})
	if err != nil {
		t.Fatalf("Screenshot marks: %v", err)
	}
	if marked.Marks == 0 {
		t.Fatal("expected at least one marked element")
	}
	if bytes.Equal(plain.Data, marked.Data) {
		t.Fatal("marked screenshot should differ from the plain one")
	}

	// Selector wait: second matching element is visible even though the first is display:none.
	if _, err := m.Wait(ctx, WaitOptions{Selector: ".dup", Timeout: 5 * time.Second}); err != nil {
		t.Fatalf("Wait .dup with hidden first match: %v", err)
	}
	// Selector wait inside same-origin iframe.
	if _, err := m.Wait(ctx, WaitOptions{Selector: "#in-frame", Timeout: 5 * time.Second}); err != nil {
		t.Fatalf("Wait #in-frame: %v", err)
	}
	// Invalid CSS selector must fail fast instead of waiting out the full timeout.
	badStart := time.Now()
	if _, err := m.Wait(ctx, WaitOptions{Selector: "button:contains('x')", Timeout: 10 * time.Second}); err == nil || !strings.Contains(err.Error(), "invalid selector") {
		t.Fatalf("invalid selector err = %v", err)
	} else if elapsed := time.Since(badStart); elapsed > 3*time.Second {
		t.Fatalf("invalid selector waited %v instead of failing fast", elapsed)
	}

	// A blob: script is a local resource whose request never gets a
	// loadingFinished; quiet must ignore it instead of timing out.
	if out, err := m.Eval(ctx, `(() => { const b = URL.createObjectURL(new Blob(['window.__blobLoaded = 1'], {type: 'text/javascript'})); const s = document.createElement('script'); s.src = b; document.head.appendChild(s); return 'ok'; })()`); err != nil || out != "ok" {
		t.Fatalf("inject blob script: %q, %v", out, err)
	}
	if _, err := m.Wait(ctx, WaitOptions{Quiet: true, Timeout: 10 * time.Second}); err != nil {
		t.Fatalf("Wait quiet with a pending blob: %v", err)
	}

	// Click triggers async fetches, a console.error and a late DOM node.
	if _, err := m.Act(ctx, []Action{{Type: "click", Ref: ref}}); err != nil {
		t.Fatalf("Act click: %v", err)
	}
	// Selector wait: #late appears after 500ms.
	if _, err := m.Wait(ctx, WaitOptions{Selector: "#late", Timeout: 10 * time.Second}); err != nil {
		t.Fatalf("Wait selector: %v", err)
	}
	// Quiet wait: no requests in flight and nothing on the wire for a beat.
	if _, err := m.Wait(ctx, WaitOptions{Quiet: true, Timeout: 10 * time.Second}); err != nil {
		t.Fatalf("Wait quiet: %v", err)
	}

	console, err := m.ConsoleLog(ctx, detailStandard, "")
	if err != nil {
		t.Fatalf("ConsoleLog: %v", err)
	}
	if !strings.Contains(console, "boom 42") || !strings.Contains(console, "[error]") {
		t.Errorf("console log missing the page error:\n%s", console)
	}
	if strings.Contains(console, "not enabled") {
		t.Errorf("console should not report capture disabled on a working page:\n%s", console)
	}
	netAll, err := m.NetworkLog(ctx, detailStandard, "", false)
	if err != nil {
		t.Fatalf("NetworkLog: %v", err)
	}
	if !strings.Contains(netAll, "/api/slow") || !strings.Contains(netAll, "/api/fail") {
		t.Errorf("network log missing requests:\n%s", netAll)
	}
	if strings.Contains(netAll, "not enabled") {
		t.Errorf("network log should not report capture disabled on a working page:\n%s", netAll)
	}
	if strings.Contains(netAll, "PENDING GET  ") {
		t.Errorf("network log must not contain blank ghost entries:\n%s", netAll)
	}
	netFail, err := m.NetworkLog(ctx, detailStandard, "", true)
	if err != nil {
		t.Fatalf("NetworkLog failed: %v", err)
	}
	if !strings.Contains(netFail, "500") || !strings.Contains(netFail, "/api/fail") || strings.Contains(netFail, "/api/slow") {
		t.Errorf("failed_only should list just the 500:\n%s", netFail)
	}

	// BrowserEval runs the script directly (no separate switch or approval).
	if out, err := m.Eval(ctx, `document.title`); err != nil || out != "Features" {
		t.Fatalf("Eval = %q, %v", out, err)
	}
	// Plain objects serialize cleanly as JSON.
	if out, err := m.Eval(ctx, `({a: 1, b: [2, 3]})`); err != nil || out != `{"a":1,"b":[2,3]}` {
		t.Fatalf("object Eval = %q, %v", out, err)
	}
	// Non-serializable DOM elements and circular objects degrade cleanly instead of a raw CDP error.
	if out, err := m.Eval(ctx, `document.body`); err != nil || !strings.Contains(out, "not JSON-serializable") {
		t.Fatalf("DOM node Eval = %q, %v", out, err)
	}
	if out, err := m.Eval(ctx, `(() => { const x = {}; x.self = x; return x; })()`); err != nil || !strings.Contains(out, "not JSON-serializable") {
		t.Fatalf("circular Eval = %q, %v", out, err)
	}
	// A script that throws surfaces the error instead of hanging.
	if _, err := m.Eval(ctx, `(function(){ throw new Error('kaput') })()`); err == nil || !strings.Contains(err.Error(), "kaput") {
		t.Fatalf("throwing Eval err = %v", err)
	}
	// Async work: promises are awaited WITHOUT holding opMu (other ops stay unblocked).
	slowDone := make(chan string, 1)
	slowErr := make(chan error, 1)
	go func() {
		out, err := m.Eval(ctx, `new Promise(r => setTimeout(() => r('later'), 600))`)
		slowDone <- out
		slowErr <- err
	}()
	time.Sleep(100 * time.Millisecond)
	probeStart := time.Now()
	if _, err := m.ConsoleLog(ctx, detailCompact, ""); err != nil {
		t.Fatalf("concurrent ConsoleLog during slow Eval: %v", err)
	}
	if elapsed := time.Since(probeStart); elapsed > 400*time.Millisecond {
		t.Fatalf("slow Eval appears to have blocked opMu (%v)", elapsed)
	}
	if err := <-slowErr; err != nil {
		t.Fatalf("async Eval err: %v", err)
	}
	if out := <-slowDone; out != "later" {
		t.Fatalf("async Eval = %q, want later", out)
	}

	// Synchronous confirm() inside Eval returns the dialog notice immediately instead of hanging 30s.
	dlgStart := time.Now()
	dlgOut, err := m.Eval(ctx, `confirm('Proceed?')`)
	if err != nil {
		t.Fatalf("Eval confirm err: %v", err)
	}
	if !strings.Contains(dlgOut, "confirm") || !strings.Contains(dlgOut, "Proceed?") {
		t.Fatalf("expected pending dialog notice, got:\n%s", dlgOut)
	}
	if elapsed := time.Since(dlgStart); elapsed > 5*time.Second {
		t.Fatalf("Eval confirm hung for %v", elapsed)
	}
	if err := m.HandleDialog(ctx, false, ""); err != nil {
		t.Fatalf("HandleDialog dismiss: %v", err)
	}

	// Navigating to a 500 main document must preserve its 500 status in NetworkLog.
	if _, err := m.Open(ctx, srv.URL+"/doc-500", false); err != nil {
		t.Fatalf("Open /doc-500: %v", err)
	}
	docFail, err := m.NetworkLog(ctx, detailStandard, "", true)
	if err != nil {
		t.Fatalf("NetworkLog /doc-500 failed: %v", err)
	}
	if !strings.Contains(docFail, "500") || !strings.Contains(docFail, "/doc-500") {
		t.Errorf("main document 500 was lost on navigation:\n%s", docFail)
	}
}
