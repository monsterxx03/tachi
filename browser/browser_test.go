package browser

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestFormatAXCompactTree(t *testing.T) {
	nodes := []axNode{
		{NodeID: "1", Role: axValue{"RootWebArea"}, Name: axValue{"Demo"}, ChildIDs: []string{"2", "3"}},
		{NodeID: "2", Role: axValue{"button"}, Name: axValue{"Run"}, BackendDOMNodeID: 100, Properties: []axProperty{{Name: "disabled", Value: axPropertyValue{Value: true}}}},
		{NodeID: "3", Role: axValue{"textbox"}, Name: axValue{"Search"}, Value: axValue{"abc"}, BackendDOMNodeID: 200},
		{NodeID: "4", Role: axValue{"StaticText"}, Name: axValue{"hello world"}},
	}
	got, refs := formatAX(nodes, detailStandard, "")
	wantLines := []string{
		`page "Demo"`,
		`- button "Run" [disabled] [e1]`,
		`- textbox "Search" value="abc" [e2]`,
	}
	for _, w := range wantLines {
		if !strings.Contains(got, w) {
			t.Errorf("snapshot missing %q; got:\n%s", w, got)
		}
	}
	if refs["e1"] != 100 || refs["e2"] != 200 {
		t.Errorf("refs = %v, want e1->100 e2->200", refs)
	}
}

func TestFormatDiff(t *testing.T) {
	before := "page \"A\"\n- button \"Go\" [e1]\n"
	after := "page \"A\"\n- button \"Go\" [e1]\n- text: done\n"
	got := formatDiff(before, after)
	if !strings.Contains(got, "text: done") {
		t.Errorf("diff should include the new line, got %q", got)
	}
	if strings.Contains(got, `button "Go"`) {
		t.Errorf("diff should not repeat unchanged lines, got %q", got)
	}
	if formatDiff(before, before) != "(page structure unchanged)" {
		t.Errorf("identical snapshots should report unchanged")
	}
}

// TestAgainstRealChrome is the end-to-end PoC check: it launches the local
// Chrome headless, reads a page, clicks by ref, types into an input, opens a
// second tab and receives screencast frames. Skipped when no Chrome exists.
func TestAgainstRealChrome(t *testing.T) {
	if _, err := findChrome(); err != nil {
		t.Skip("no Chrome found:", err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		switch r.URL.Path {
		case "/second":
			_, _ = w.Write([]byte(`<html><head><title>Second</title></head><body><h1>Second page</h1></body></html>`))
		default:
			_, _ = w.Write([]byte(`<html><head><title>POC</title></head><body>
<h1>Hello</h1>
<button id="b" onclick="document.getElementById('out').textContent='clicked'">Run</button>
<input id="q" aria-label="Search">
<div id="out"></div>
</body></html>`))
		}
	}))
	defer srv.Close()

	m := New(t.TempDir())
	defer m.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	// Subscribe before opening so the first navigation already streams frames.
	frames, unsub := m.SubscribeFrames()
	defer unsub()

	st, err := m.Open(ctx, srv.URL, false)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if !strings.Contains(st.URL, srv.URL) {
		t.Fatalf("state url = %q, want %q", st.URL, srv.URL)
	}

	snap, err := m.Snapshot(ctx, detailStandard, "", "")
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if !strings.Contains(snap, `page "POC"`) || !strings.Contains(snap, `button "Run"`) {
		t.Fatalf("snapshot missing expected content:\n%s", snap)
	}
	buttonRef := refOf(t, snap, `button "Run"`)
	inputRef := refOf(t, snap, `textbox "Search"`)

	diff, err := m.Act(ctx, []Action{{Type: "click", Ref: buttonRef}})
	if err != nil {
		t.Fatalf("Act click: %v", err)
	}
	if !strings.Contains(diff, "clicked") {
		t.Errorf("click diff should show the new text, got:\n%s", diff)
	}

	if _, err := m.Act(ctx, []Action{{Type: "type", Ref: inputRef, Text: "hello"}}); err != nil {
		t.Fatalf("Act type: %v", err)
	}
	snap2, err := m.Snapshot(ctx, detailStandard, "", "")
	if err != nil {
		t.Fatalf("Snapshot after type: %v", err)
	}
	if !strings.Contains(snap2, `value="hello"`) {
		t.Errorf("typed value should appear in snapshot:\n%s", snap2)
	}

	// A frame should have arrived over the screencast channel.
	select {
	case frame := <-frames:
		if len(frame) < 100 || frame[0] != 0xFF || frame[1] != 0xD8 {
			t.Errorf("first frame is not a JPEG (len=%d)", len(frame))
		}
	case <-time.After(10 * time.Second):
		t.Error("no screencast frame received")
	}

	// Second tab.
	if _, err := m.Open(ctx, srv.URL+"/second", true); err != nil {
		t.Fatalf("Open new tab: %v", err)
	}
	tabs, err := m.ListTabs(ctx)
	if err != nil {
		t.Fatalf("ListTabs: %v", err)
	}
	if len(tabs) != 2 {
		t.Fatalf("want 2 tabs, got %d: %+v", len(tabs), tabs)
	}
	if err := m.SelectTab(ctx, tabs[0].ID); err != nil {
		t.Fatalf("SelectTab: %v", err)
	}
	text, err := m.Snapshot(ctx, detailCompact, "text", "")
	if err != nil {
		t.Fatalf("Snapshot text: %v", err)
	}
	if !strings.Contains(text, "Hello") {
		t.Errorf("text of first tab should contain Hello, got %q", text)
	}

	// A viewer leaving and coming back must get a fresh screencast again (the panel is
	// closed and reopened): the stopped screencast has to be restarted, not assumed alive.
	unsub()
	frames2, unsub2 := m.SubscribeFrames()
	defer unsub2()
	if err := m.Reload(ctx); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	select {
	case frame := <-frames2:
		if len(frame) < 100 || frame[0] != 0xFF || frame[1] != 0xD8 {
			t.Errorf("frame after resubscribe is not a JPEG (len=%d)", len(frame))
		}
	case <-time.After(10 * time.Second):
		t.Error("no screencast frame after resubscribing")
	}
}

// TestCloseActiveTabRefits: closing the active tab must hand over to the remaining tab AND
// restart streaming for it. Before the fix the panel stayed blank: the closed tab's stream was
// gone and nothing started one for the tab that became active.
func TestCloseActiveTabRefits(t *testing.T) {
	if _, err := findChrome(); err != nil {
		t.Skip("no Chrome found:", err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<html><head><title>Tab</title></head><body><h1>Hello</h1></body></html>`))
	}))
	defer srv.Close()

	m := New(t.TempDir())
	defer m.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	frames, unsub := m.SubscribeFrames()
	defer unsub()
	drain := func() {
		for {
			select {
			case <-frames:
			default:
				return
			}
		}
	}

	if _, err := m.Open(ctx, srv.URL+"/a", false); err != nil {
		t.Fatalf("Open A: %v", err)
	}
	if _, err := m.Open(ctx, srv.URL+"/b", true); err != nil {
		t.Fatalf("Open B: %v", err)
	}
	tabs, _ := m.ListTabs(ctx)
	if len(tabs) != 2 {
		t.Fatalf("want 2 tabs, got %+v", tabs)
	}
	var activeB string
	for _, tab := range tabs {
		if tab.Active {
			activeB = tab.ID
		}
	}
	time.Sleep(300 * time.Millisecond)
	drain()

	if err := m.CloseTab(ctx, activeB); err != nil {
		t.Fatalf("CloseTab: %v", err)
	}
	tabs, _ = m.ListTabs(ctx)
	if len(tabs) != 1 || !tabs[0].Active {
		t.Fatalf("after closing the active tab, remaining tab should be active: %+v", tabs)
	}
	select {
	case frame := <-frames:
		if len(frame) < 100 || frame[0] != 0xFF || frame[1] != 0xD8 {
			t.Errorf("frame after close is not a JPEG (len=%d)", len(frame))
		}
	case <-time.After(8 * time.Second):
		t.Fatal("no screencast frame after closing the active tab (remaining tab never restarted streaming)")
	}
}

var refRE = regexp.MustCompile(`\[(e\d+)\]`)

// TestViewportFollowsActiveTab: Chrome keeps the device-metrics override per page, so a tab
// that was inactive while the panel was resized must be re-fitted when it becomes active again
// — otherwise its frames arrive at stale dimensions and look squashed.
func TestViewportFollowsActiveTab(t *testing.T) {
	if _, err := findChrome(); err != nil {
		t.Skip("no Chrome found:", err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<html><head><title>W</title></head><body>
<div id="w">loading</div>
<script>
function show(){document.getElementById('w').textContent='W'+window.innerWidth}
window.addEventListener('resize', show); show()
</script></body></html>`))
	}))
	defer srv.Close()

	m := New(t.TempDir())
	defer m.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	m.SetViewport(500, 400, 1)
	if _, err := m.Open(ctx, srv.URL, false); err != nil {
		t.Fatalf("Open: %v", err)
	}
	text, err := m.Snapshot(ctx, detailCompact, "text", "")
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if !strings.Contains(text, "W500") {
		t.Fatalf("first tab should be laid out at 500px, got %q", text)
	}
	// Open a second tab (it gets 500 too), widen the panel while it is active, then go back.
	if _, err := m.Open(ctx, srv.URL, true); err != nil {
		t.Fatalf("Open new tab: %v", err)
	}
	m.SetViewport(800, 400, 1)
	tabs, err := m.ListTabs(ctx)
	if err != nil || len(tabs) != 2 {
		t.Fatalf("ListTabs: %v %+v", err, tabs)
	}
	var first string
	for _, tab := range tabs {
		if !tab.Active {
			first = tab.ID
		}
	}
	if err := m.SelectTab(ctx, first); err != nil {
		t.Fatalf("SelectTab: %v", err)
	}
	// setDeviceMetricsOverride takes effect asynchronously (the page re-lays out and its
	// resize listener updates the text on the next task).
	time.Sleep(500 * time.Millisecond)
	text, err = m.Snapshot(ctx, detailCompact, "text", "")
	if err != nil {
		t.Fatalf("Snapshot after switch: %v", err)
	}
	if !strings.Contains(text, "W800") {
		t.Fatalf("re-activated tab should be refitted to 800px, got %q", text)
	}
}

// TestClickUnderFixedHeader pins the scroll strategy: an element below the fold must be
// scrolled to the viewport center. scrollIntoViewIfNeeded only brings it to the top edge, where
// a fixed site header (bilibili's nav, most sticky toolbars) covers it and the click misses.
func TestClickUnderFixedHeader(t *testing.T) {
	if _, err := findChrome(); err != nil {
		t.Skip("no Chrome found:", err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<html><head><title>Sticky</title><style>
header{position:fixed;top:0;left:0;right:0;height:120px;background:#333;z-index:10}
</style></head><body>
<header><a href="/wrong">nav</a></header>
<div style="height:2000px"></div>
<button id="hit" onclick="document.getElementById('out').textContent='ok'">Hit</button>
<div id="out"></div>
</body></html>`))
	}))
	defer srv.Close()

	m := New(t.TempDir())
	defer m.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if _, err := m.Open(ctx, srv.URL, false); err != nil {
		t.Fatalf("Open: %v", err)
	}
	snap, err := m.Snapshot(ctx, detailStandard, "", "")
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	ref := refOf(t, snap, `button "Hit"`)
	diff, err := m.Act(ctx, []Action{{Type: "click", Ref: ref}})
	if err != nil {
		t.Fatalf("Act: %v", err)
	}
	if !strings.Contains(diff, "ok") {
		t.Fatalf("click under a fixed header missed the button; diff:\n%s", diff)
	}
}

// toolsFixturePage is the page the richer-tool tests drive. It loads its content
// asynchronously (600ms), has links, a form with every control kind, a hover
// menu and a double-click target.
const toolsFixturePage = `<html><head><title>Tools</title><style>
#hover{position:relative}
#menu{display:none;position:absolute;left:140px;top:0;white-space:nowrap}
#hover:hover #menu{display:block}
</style></head><body>
<h1>Tools page</h1>
<div id="loading">loading...</div>
<div id="loaded"></div>
<a href="/second">Second page</a> <a href="/other">Other page</a>
<input id="name" aria-label="Name" value="initial">
<textarea aria-label="Notes">hi</textarea>
<label><input type="checkbox" id="cb"> Agree</label>
<select aria-label="City"><option value="bj">Beijing</option><option value="sh" selected>Shanghai</option></select>
<div id="hover" role="button" aria-label="Hover target">Hover me<span id="menu">hidden menu</span></div>
<button id="dbl" ondblclick="document.getElementById('msg').textContent='double hit'">Double</button>
<input type="file" id="f" aria-label="Upload">
<div id="msg"></div>
<div id="out"></div>
<script>
setTimeout(function(){
  document.getElementById('loading').remove();
  document.getElementById('loaded').textContent='Loaded result';
}, 600);
document.getElementById('cb').addEventListener('change', function(){
  document.getElementById('out').textContent = 'agree=' + this.checked;
});
document.querySelector('select').addEventListener('change', function(){
  document.getElementById('out').textContent = 'city=' + this.value;
});
</script></body></html>`

func toolsFixtureServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if r.URL.Path == "/second" {
			_, _ = w.Write([]byte(`<html><head><title>Second</title></head><body><h1>Second page</h1></body></html>`))
			return
		}
		_, _ = w.Write([]byte(toolsFixturePage))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// TestWaitAndRead: BrowserWait waits for async content to appear (and a loading
// message to disappear); links/forms/element read the page without dumping the
// whole tree.
func TestWaitAndRead(t *testing.T) {
	if _, err := findChrome(); err != nil {
		t.Skip("no Chrome found:", err)
	}
	srv := toolsFixtureServer(t)
	m := New(t.TempDir())
	defer m.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	if _, err := m.Open(ctx, srv.URL, false); err != nil {
		t.Fatalf("Open: %v", err)
	}
	// The fixture removes "loading..." and inserts "Loaded result" after 600ms.
	got, err := m.Wait(ctx, WaitOptions{Text: "Loaded result", Timeout: 5 * time.Second})
	if err != nil {
		t.Fatalf("Wait text appear: %v", err)
	}
	if !strings.Contains(got, "Loaded result") || !strings.Contains(got, "Tools") {
		t.Errorf("Wait result should report what it waited for and the page, got:\n%s", got)
	}
	if _, err := m.Wait(ctx, WaitOptions{Text: "loading...", Gone: true, Timeout: 3 * time.Second}); err != nil {
		t.Fatalf("Wait text gone: %v", err)
	}
	if _, err := m.Wait(ctx, WaitOptions{Text: "never appears here", Timeout: 500 * time.Millisecond}); err == nil {
		t.Error("Wait should time out for text that never appears")
	} else if !strings.Contains(err.Error(), "timed out") {
		t.Errorf("timeout error should say so, got: %v", err)
	}

	links, err := m.Links(ctx, detailCompact, "")
	if err != nil {
		t.Fatalf("Links: %v", err)
	}
	if !strings.Contains(links, `"Second page" -> `+srv.URL+`/second`) {
		t.Errorf("links should list text -> URL, got:\n%s", links)
	}
	filtered, err := m.Links(ctx, detailCompact, "other")
	if err != nil {
		t.Fatalf("Links filtered: %v", err)
	}
	if !strings.Contains(filtered, "/other") || strings.Contains(filtered, "/second") {
		t.Errorf("query should filter links, got:\n%s", filtered)
	}

	forms, err := m.FormFields(ctx, detailStandard)
	if err != nil {
		t.Fatalf("FormFields: %v", err)
	}
	for _, want := range []string{
		`input(text) "Name" value="initial"`,
		`textarea "Notes" value="hi"`,
		`input(checkbox) "Agree" [unchecked]`,
		`select "City" value="Shanghai" options=[Beijing | Shanghai]`,
		`input(file) "Upload"`,
	} {
		if !strings.Contains(forms, want) {
			t.Errorf("forms missing %q, got:\n%s", want, forms)
		}
	}

	snap, err := m.Snapshot(ctx, detailStandard, "", "")
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	nameRef := refOf(t, snap, `textbox "Name"`)
	info, err := m.ReadElement(ctx, nameRef)
	if err != nil {
		t.Fatalf("ReadElement input: %v", err)
	}
	for _, want := range []string{"tag: input", `value: "initial"`, "aria-label: Name"} {
		if !strings.Contains(info, want) {
			t.Errorf("element info missing %q, got:\n%s", want, info)
		}
	}
	selectRef := refOf(t, snap, `combobox "City"`)
	info, err = m.ReadElement(ctx, selectRef)
	if err != nil {
		t.Fatalf("ReadElement select: %v", err)
	}
	if !strings.Contains(info, "options: Beijing | Shanghai (selected)") {
		t.Errorf("select element info should list options with the selected one marked, got:\n%s", info)
	}
}

// TestRicherActions: select, check/uncheck, hover, double-click, keyboard
// shortcuts, upload and back/forward through BrowserAct.
func TestRicherActions(t *testing.T) {
	if _, err := findChrome(); err != nil {
		t.Skip("no Chrome found:", err)
	}
	srv := toolsFixtureServer(t)
	m := New(t.TempDir())
	defer m.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	if _, err := m.Open(ctx, srv.URL, false); err != nil {
		t.Fatalf("Open: %v", err)
	}
	snap := func() string {
		s, err := m.Snapshot(ctx, detailStandard, "", "")
		if err != nil {
			t.Fatalf("Snapshot: %v", err)
		}
		return s
	}

	// select by label fires change → #out shows the option value.
	s := snap()
	diff, err := m.Act(ctx, []Action{{Type: "select", Ref: refOf(t, s, `combobox "City"`), Label: "Beijing"}})
	if err != nil {
		t.Fatalf("Act select: %v", err)
	}
	if !strings.Contains(diff, "city=bj") {
		t.Errorf("select should fire change and show city=bj, diff:\n%s", diff)
	}
	if _, err := m.Act(ctx, []Action{{Type: "select", Ref: refOf(t, snap(), `combobox "City"`), Label: "Nowhere"}}); err == nil || !strings.Contains(err.Error(), "Beijing") {
		t.Errorf("select with unknown option should list available options, got: %v", err)
	}

	// check / uncheck a checkbox.
	s = snap()
	cbRef := refOf(t, s, `checkbox "Agree"`)
	if diff, err := m.Act(ctx, []Action{{Type: "check", Ref: cbRef}}); err != nil || !strings.Contains(diff, "agree=true") {
		t.Errorf("Act check: err=%v diff:\n%s", err, diff)
	}
	if info, err := m.ReadElement(ctx, refOf(t, snap(), `checkbox "Agree"`)); err != nil || !strings.Contains(info, "checked: true") {
		t.Errorf("checkbox should read checked after check: err=%v info:\n%s", err, info)
	}
	if _, err := m.Act(ctx, []Action{{Type: "uncheck", Ref: refOf(t, snap(), `checkbox "Agree"`)}}); err != nil {
		t.Fatalf("Act uncheck: %v", err)
	}
	if info, err := m.ReadElement(ctx, refOf(t, snap(), `checkbox "Agree"`)); err != nil || !strings.Contains(info, "checked: false") {
		t.Errorf("checkbox should read unchecked after uncheck: err=%v info:\n%s", err, info)
	}

	// hover reveals a CSS hover menu.
	s = snap()
	if strings.Contains(s, "hidden menu") {
		t.Fatal("hover menu should start hidden")
	}
	if _, err := m.Act(ctx, []Action{{Type: "hover", Ref: refOf(t, s, `button "Hover target"`)}}); err != nil {
		t.Fatalf("Act hover: %v", err)
	}
	if s = snap(); !strings.Contains(s, "hidden menu") {
		t.Errorf("hover should reveal the menu, snapshot:\n%s", s)
	}

	// double-click fires ondblclick.
	if diff, err := m.Act(ctx, []Action{{Type: "dblclick", Ref: refOf(t, snap(), `button "Double"`)}}); err != nil || !strings.Contains(diff, "double hit") {
		t.Errorf("Act dblclick: err=%v diff:\n%s", err, diff)
	}

	// cmd+a selects the whole input.
	if _, err := m.Act(ctx, []Action{
		{Type: "click", Ref: refOf(t, snap(), `textbox "Name"`)},
		{Type: "press", Key: "a", Modifiers: []string{"cmd"}},
	}); err != nil {
		t.Fatalf("Act cmd+a: %v", err)
	}
	m.opMu.Lock()
	page := m.activePageLocked()
	raw, err := page.evaluate("JSON.stringify([document.getElementById('name').selectionStart, document.getElementById('name').selectionEnd])")
	m.opMu.Unlock()
	if err != nil {
		t.Fatalf("evaluate selection: %v", err)
	}
	if raw != "[0,7]" {
		t.Errorf("cmd+a should select the whole input (0..7), got %s", raw)
	}

	// upload attaches a local file to a file input.
	file := filepath.Join(t.TempDir(), "note.txt")
	if err := os.WriteFile(file, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Act(ctx, []Action{{Type: "upload", Ref: refOf(t, snap(), `button "Upload"`), Files: []string{file}}}); err != nil {
		t.Fatalf("Act upload: %v", err)
	}
	m.opMu.Lock()
	raw, err = page.evaluate("(()=>{const f=document.getElementById('f').files; return f.length ? f[0].name : ''})()")
	m.opMu.Unlock()
	if err != nil || raw != "note.txt" {
		t.Errorf("upload should attach note.txt, got %q (err=%v)", raw, err)
	}

	// back / forward through history as actions.
	if _, err := m.Act(ctx, []Action{{Type: "click", Ref: refOf(t, snap(), `link "Second page"`)}}); err != nil {
		t.Fatalf("Act click link: %v", err)
	}
	if s = snap(); !strings.Contains(s, "Second page") || !strings.Contains(s, `page "Second"`) {
		t.Fatalf("clicking the link should navigate to the second page:\n%s", s)
	}
	diff, err = m.Act(ctx, []Action{{Type: "back"}})
	if err != nil {
		t.Fatalf("Act back: %v", err)
	}
	if !strings.Contains(diff, "Tools page") {
		t.Errorf("back should return to the tools page, diff:\n%s", diff)
	}
	diff, err = m.Act(ctx, []Action{{Type: "forward"}})
	if err != nil {
		t.Fatalf("Act forward: %v", err)
	}
	if !strings.Contains(diff, `page "Second"`) {
		t.Errorf("forward should go back to the second page, diff:\n%s", diff)
	}
}

func TestNormalizeURL(t *testing.T) {
	ok := map[string]string{
		"example.com":           "https://example.com",
		"  example.com  ":       "https://example.com",
		"https://a.test/b":      "https://a.test/b",
		"http://localhost:3000": "http://localhost:3000",
		"about:blank":           "about:blank",
	}
	for in, want := range ok {
		got, err := normalizeURL(in)
		if err != nil || got != want {
			t.Errorf("normalizeURL(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"file:///etc/passwd", "chrome://settings", "javascript:alert(1)", "data:text/html,hi", "view-source:https://a.test"} {
		if _, err := normalizeURL(bad); err == nil {
			t.Errorf("normalizeURL(%q) should be rejected", bad)
		}
	}
}

// TestOpenNewTabFreshBrowser: Open with new_tab on a fresh browser must not leave
// an extra about:blank tab behind.
func TestOpenNewTabFreshBrowser(t *testing.T) {
	if _, err := findChrome(); err != nil {
		t.Skip("no Chrome found:", err)
	}
	srv := toolsFixtureServer(t)
	m := New(t.TempDir())
	defer m.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if _, err := m.Open(ctx, srv.URL, true); err != nil {
		t.Fatalf("Open new tab: %v", err)
	}
	tabs, err := m.ListTabs(ctx)
	if err != nil {
		t.Fatalf("ListTabs: %v", err)
	}
	if len(tabs) != 1 {
		t.Fatalf("want exactly 1 tab on a fresh browser with new_tab, got %d: %+v", len(tabs), tabs)
	}
}

func refOf(t *testing.T, snap, linePrefix string) string {
	t.Helper()
	for _, line := range strings.Split(snap, "\n") {
		if strings.Contains(line, linePrefix) {
			if m := refRE.FindStringSubmatch(line); m != nil {
				return m[1]
			}
		}
	}
	t.Fatalf("no ref found for %q in snapshot:\n%s", linePrefix, snap)
	return ""
}
