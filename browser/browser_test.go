package browser

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestAXValueAcceptsNumericValue(t *testing.T) {
	// Chrome sends range inputs' AX value as a number; decoding must not fail.
	var nodes struct {
		Nodes []axNode `json:"nodes"`
	}
	raw := `{"nodes":[{"nodeId":"1","role":{"type":"string","value":"RootWebArea"},"name":{"type":"string","value":"Form"},"childIds":["2"]},{"nodeId":"2","role":{"type":"string","value":"slider"},"name":{"type":"string","value":"Range"},"value":{"type":"number","value":5}}]}`
	if err := json.Unmarshal([]byte(raw), &nodes); err != nil {
		t.Fatalf("unmarshal AX tree: %v", err)
	}
	if len(nodes.Nodes) != 2 || nodes.Nodes[1].Value.Value != "5" {
		t.Fatalf("slider value = %q, want \"5\"", nodes.Nodes[1].Value.Value)
	}
}

func TestFormatAXCompactTree(t *testing.T) {
	nodes := []axNode{
		{NodeID: "1", Role: axValue{"RootWebArea"}, Name: axValue{"Demo"}, ChildIDs: []string{"2", "3"}},
		{NodeID: "2", Role: axValue{"button"}, Name: axValue{"Run"}, BackendDOMNodeID: 100, Properties: []axProperty{{Name: "disabled", Value: axPropertyValue{Value: true}}}},
		{NodeID: "3", Role: axValue{"textbox"}, Name: axValue{"Search"}, Value: axValue{"abc"}, BackendDOMNodeID: 200},
		{NodeID: "4", Role: axValue{"StaticText"}, Name: axValue{"hello world"}},
	}
	got, refs := formatMultiFrameAX(nodes, "", "", nil, nil, detailStandard, "")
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
	if refs["e1"].BackendDOMNodeID != 100 || refs["e2"].BackendDOMNodeID != 200 {
		t.Errorf("refs = %v, want e1->100 e2->200", refs)
	}
}

func TestFormatAXNoiseReduction(t *testing.T) {
	nodes := []axNode{
		{NodeID: "1", Role: axValue{"RootWebArea"}, Name: axValue{"Demo"}, ChildIDs: []string{"2"}},
		{NodeID: "2", Role: axValue{"LayoutTable"}, ChildIDs: []string{"3"}},
		{NodeID: "3", Role: axValue{"LayoutTableRow"}, ChildIDs: []string{"4"}},
		{NodeID: "4", Role: axValue{"LayoutTableCell"}, Name: axValue{"News"}, ChildIDs: []string{"5", "7"}},
		{NodeID: "5", Role: axValue{"link"}, Name: axValue{"\ue619 新闻"}, BackendDOMNodeID: 10, ChildIDs: []string{"6"}},
		{NodeID: "6", Role: axValue{"StaticText"}, Name: axValue{"新闻"}},
		{NodeID: "7", Role: axValue{"link"}, Name: axValue{"标题"}, BackendDOMNodeID: 20, ChildIDs: []string{"8", "9"}},
		{NodeID: "8", Role: axValue{"StaticText"}, Name: axValue{"\ue619"}},
		{NodeID: "9", Role: axValue{"StaticText"}, Name: axValue{"补充说明"}},
	}
	got, refs := formatMultiFrameAX(nodes, "", "", nil, nil, detailStandard, "")
	if strings.Contains(got, "LayoutTable") {
		t.Errorf("LayoutTable wrappers should be skipped, got:\n%s", got)
	}
	if strings.Contains(got, "\ue619") {
		t.Errorf("PUA icon glyphs should be stripped, got:\n%s", got)
	}
	if strings.Contains(got, "text: 新闻") {
		t.Errorf("duplicate StaticText matching parent link name should be omitted, got:\n%s", got)
	}
	if !strings.Contains(got, `- link "新闻" [e1]`) {
		t.Errorf("cleaned link should remain with e1, got:\n%s", got)
	}
	if !strings.Contains(got, "text: 补充说明") {
		t.Errorf("distinct child text must be preserved, got:\n%s", got)
	}
	if refs["e1"].BackendDOMNodeID != 10 || refs["e2"].BackendDOMNodeID != 20 {
		t.Errorf("refs = %v, want e1->10 e2->20", refs)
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

	// Inserting an element near the top shifts every following [eN] ref by +1;
	// formatDiff must not dump all unchanged shifted lines as diffs.
	shifted := "page \"A\"\n- alert \"Saved\" [e1]\n- button \"Go\" [e2]\n"
	gotShifted := formatDiff(before, shifted)
	if !strings.Contains(gotShifted, `alert "Saved" [e1]`) {
		t.Errorf("diff should include inserted alert with its new ref, got %q", gotShifted)
	}
	if strings.Contains(gotShifted, `button "Go"`) {
		t.Errorf("diff should ignore ref-only shifts on unchanged elements, got %q", gotShifted)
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
		"localhost:3000":        "http://localhost:3000",
		"127.0.0.1:8080/api":    "http://127.0.0.1:8080/api",
		"[::1]:5173":            "http://[::1]:5173",
		"app.localhost:3000":    "http://app.localhost:3000",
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

// TestActTargetBlankAdoptsNewTab: clicking a target=_blank link inside Act must
// adopt the newly opened tab right away and return its snapshot, instead of
// returning "(page structure unchanged)" on the old tab.
func TestActTargetBlankAdoptsNewTab(t *testing.T) {
	if _, err := findChrome(); err != nil {
		t.Skip("no Chrome found:", err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if r.URL.Path == "/child" {
			_, _ = w.Write([]byte(`<html><head><title>Child Tab</title></head><body><h1>Child Content</h1></body></html>`))
			return
		}
		_, _ = w.Write([]byte(`<html><head><title>Parent Tab</title></head><body><a href="/child" target="_blank">Open Child</a></body></html>`))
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
	out, err := m.Act(ctx, []Action{{Type: "click", Ref: refOf(t, snap, `link "Open Child"`)}})
	if err != nil {
		t.Fatalf("Act click target=_blank: %v", err)
	}
	if !strings.Contains(out, "Opened new tab") || !strings.Contains(out, "Child Content") {
		t.Errorf("Act should report the newly opened tab and its snapshot, got:\n%s", out)
	}
	tabs, err := m.ListTabs(ctx)
	if err != nil || len(tabs) != 2 {
		t.Fatalf("expected 2 tabs, got err=%v tabs=%+v", err, tabs)
	}
	if st := m.State(); !strings.Contains(st.URL, "/child") || st.Title != "Child Tab" {
		t.Errorf("active state should reflect child tab, got %+v", st)
	}
}

// TestSPANavigationAndEditing: SPA pushState updates State().URL/Title;
// Shift+Enter inserts a newline in a textarea; CopySelection copies normal
// inputs and refuses password fields; query-filtered snapshots keep lastSnapshot
// intact and filter text mode.
func TestSPANavigationAndEditing(t *testing.T) {
	if _, err := findChrome(); err != nil {
		t.Skip("no Chrome found:", err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<html><head><title>Home</title></head><body>
<button id="go" onclick="history.pushState({}, '', '/spa/route'); document.title='SPA Route';">Go SPA</button>
<textarea id="ta" aria-label="Editor">line1</textarea>
<input id="pw" type="password" aria-label="Secret" value="s3cr3t">
<p>alpha line</p><p>beta target</p>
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
	// Text mode query filter.
	filtered, err := m.Snapshot(ctx, detailCompact, "text", "beta")
	if err != nil {
		t.Fatalf("Snapshot text query: %v", err)
	}
	if !strings.Contains(filtered, "beta target") || strings.Contains(filtered, "alpha line") {
		t.Errorf("text query filter failed, got:\n%s", filtered)
	}

	snap, err := m.Snapshot(ctx, detailStandard, "", "")
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	// SPA pushState navigation should update State().URL and Title.
	if _, err := m.Act(ctx, []Action{{Type: "click", Ref: refOf(t, snap, `button "Go SPA"`)}}); err != nil {
		t.Fatalf("Act SPA click: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		st := m.State()
		if strings.Contains(st.URL, "/spa/route") && st.Title == "SPA Route" {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if st := m.State(); !strings.Contains(st.URL, "/spa/route") || st.Title != "SPA Route" {
		t.Errorf("SPA navigation should update state, got %+v", st)
	}

	// Shift+Enter inserts a newline in textarea, and CopySelection reads it.
	if _, err := m.Act(ctx, []Action{
		{Type: "click", Ref: refOf(t, snap, `textbox "Editor"`)},
		{Type: "press", Key: "End"},
		{Type: "press", Key: "Enter", Modifiers: []string{"shift"}},
		{Type: "type", Text: "line2"},
		{Type: "press", Key: "a", Modifiers: []string{"cmd"}},
	}); err != nil {
		t.Fatalf("Act editor: %v", err)
	}
	copied, err := m.CopySelection(false)
	if err != nil {
		t.Fatalf("CopySelection: %v", err)
	}
	if copied != "line1\nline2" {
		t.Errorf("CopySelection = %q, want %q", copied, "line1\nline2")
	}

	// Password fields must never be exposed by CopySelection.
	if _, err := m.Act(ctx, []Action{
		{Type: "click", Ref: refOf(t, snap, `textbox "Secret"`)},
		{Type: "press", Key: "a", Modifiers: []string{"cmd"}},
	}); err != nil {
		t.Fatalf("Act secret: %v", err)
	}
	secret, err := m.CopySelection(false)
	if err != nil {
		t.Fatalf("CopySelection password: %v", err)
	}
	if secret != "" {
		t.Errorf("CopySelection must not leak password value, got %q", secret)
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

// TestTabOpsNotBlockedBySlowLoad: a slow-loading page must not hold opMu across
// waitReady (up to 15s), so switching or closing tabs responds immediately.
func TestTabOpsNotBlockedBySlowLoad(t *testing.T) {
	if _, err := findChrome(); err != nil {
		t.Skip("no Chrome found:", err)
	}
	releaseSlow := make(chan struct{})
	defer close(releaseSlow)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/slow":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(`<html><head><title>Slow</title></head><body><h1>Slow</h1><script src="/hang.js"></script></body></html>`))
		case "/hang.js":
			w.Header().Set("Content-Type", "application/javascript")
			select {
			case <-releaseSlow:
			case <-r.Context().Done():
			}
			_, _ = w.Write([]byte(`// done`))
		default:
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(`<html><head><title>Fast</title></head><body><h1>Fast</h1></body></html>`))
		}
	}))
	defer srv.Close()

	m := New(t.TempDir())
	defer m.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	if _, err := m.Open(ctx, srv.URL+"/fast", false); err != nil {
		t.Fatalf("Open fast: %v", err)
	}
	tabs, _ := m.ListTabs(ctx)
	if len(tabs) != 1 {
		t.Fatalf("want 1 tab, got %+v", tabs)
	}
	fastID := tabs[0].ID

	// Start opening the slow page in a new tab; it will hang in waitReady until
	// the tab is closed or releaseSlow is closed.
	openDone := make(chan error, 1)
	go func() {
		_, err := m.Open(ctx, srv.URL+"/slow", true)
		openDone <- err
	}()

	// Wait until the slow tab appears in State().
	var slowID string
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		for _, tab := range m.State().Tabs {
			if tab.ID != fastID {
				slowID = tab.ID
				break
			}
		}
		if slowID != "" {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if slowID == "" {
		t.Fatal("slow tab never appeared")
	}

	// Switching back to the fast tab and closing the slow tab must NOT wait for
	// the slow page's 15s waitReady budget.
	t0 := time.Now()
	if err := m.SelectTab(ctx, fastID); err != nil {
		t.Fatalf("SelectTab while slow tab loading: %v", err)
	}
	if err := m.CloseTab(ctx, slowID); err != nil {
		t.Fatalf("CloseTab while slow tab loading: %v", err)
	}
	if elapsed := time.Since(t0); elapsed > 3*time.Second {
		t.Fatalf("SelectTab+CloseTab took %s (blocked by slow load waitReady?)", elapsed)
	}
	select {
	case <-openDone:
	case <-time.After(3 * time.Second):
		t.Fatal("Open on closed slow tab did not exit promptly")
	}
}

// TestScreenshotModesAndCookiePersistence verifies viewport, element, and
// full-page screenshots against real Chrome, and confirms graceful Close()
// persists cookies across a full browser restart.
func TestScreenshotModesAndCookiePersistence(t *testing.T) {
	if _, err := findChrome(); err != nil {
		t.Skip("no Chrome found:", err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if r.URL.Path == "/set-cookie" {
			http.SetCookie(w, &http.Cookie{Name: "tachi_sess", Value: "logged_in", Path: "/", MaxAge: 3600})
		}
		_, _ = w.Write([]byte(`<html><head><title>Shot</title><style>
body{margin:0;padding:16px}
#card{width:240px;height:120px;background:#2563eb;color:#fff;display:flex;align-items:center;justify-content:center}
</style></head><body>
<div id="card" role="region" aria-label="ChartCard">Chart</div>
<div style="height:2200px"></div>
<div id="ck"></div>
<script>document.getElementById('ck').textContent='COOKIE:'+document.cookie;</script>
</body></html>`))
	}))
	defer srv.Close()

	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	m := New(dir)
	m.SetViewport(800, 600, 1)
	if _, err := m.Open(ctx, srv.URL+"/set-cookie", false); err != nil {
		m.Close()
		t.Fatalf("Open: %v", err)
	}

	// 1. Viewport screenshot.
	vpShot, err := m.Screenshot(ctx, ScreenshotOptions{})
	if err != nil {
		m.Close()
		t.Fatalf("Screenshot viewport: %v", err)
	}
	vpCfg, err := jpeg.DecodeConfig(bytes.NewReader(vpShot.Data))
	if err != nil {
		m.Close()
		t.Fatalf("decode viewport jpeg: %v", err)
	}
	if vpCfg.Width != 800 || vpCfg.Height != 600 {
		t.Errorf("viewport screenshot = %dx%d, want 800x600", vpCfg.Width, vpCfg.Height)
	}

	// 2. Element screenshot by ref.
	snap, err := m.Snapshot(ctx, detailStandard, "", "")
	if err != nil {
		m.Close()
		t.Fatalf("Snapshot: %v", err)
	}
	elShot, err := m.Screenshot(ctx, ScreenshotOptions{Ref: refOf(t, snap, `region "ChartCard"`)})
	if err != nil {
		m.Close()
		t.Fatalf("Screenshot element: %v", err)
	}
	elCfg, err := jpeg.DecodeConfig(bytes.NewReader(elShot.Data))
	if err != nil {
		m.Close()
		t.Fatalf("decode element jpeg: %v", err)
	}
	if elCfg.Width < 220 || elCfg.Width > 260 || elCfg.Height < 100 || elCfg.Height > 140 {
		t.Errorf("element screenshot = %dx%d, want ~240x120", elCfg.Width, elCfg.Height)
	}

	// 3. Full-page screenshot should be taller than the 600px viewport.
	fullShot, err := m.Screenshot(ctx, ScreenshotOptions{FullPage: true})
	if err != nil {
		m.Close()
		t.Fatalf("Screenshot full page: %v", err)
	}
	fullCfg, err := jpeg.DecodeConfig(bytes.NewReader(fullShot.Data))
	if err != nil {
		m.Close()
		t.Fatalf("decode full jpeg: %v", err)
	}
	if fullCfg.Height < 2000 {
		t.Errorf("full-page screenshot height = %d, want >= 2000", fullCfg.Height)
	}

	// 4. Graceful Close() and relaunch on the same profile dir should preserve cookies.
	m.Close()

	m2 := New(dir)
	defer m2.Close()
	if _, err := m2.Open(ctx, srv.URL+"/", false); err != nil {
		t.Fatalf("relaunch Open: %v", err)
	}
	text, err := m2.Snapshot(ctx, detailCompact, "text", "")
	if err != nil {
		t.Fatalf("relaunch Snapshot: %v", err)
	}
	if !strings.Contains(text, "COOKIE:tachi_sess=logged_in") {
		t.Errorf("cookie did not survive graceful Chrome restart; page text:\n%s", text)
	}
}

// TestHandoffFlow verifies that Handoff exposes active prompt state without
// holding opMu, returns refreshed page content on Continue, and reports Cancel.
func TestHandoffFlow(t *testing.T) {
	if _, err := findChrome(); err != nil {
		t.Skip("no Chrome found:", err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if r.URL.Path == "/logged-in" {
			_, _ = w.Write([]byte(`<html><head><title>Dashboard</title></head><body><h1>Welcome back</h1></body></html>`))
			return
		}
		_, _ = w.Write([]byte(`<html><head><title>Login</title></head><body><h1>Scan QR</h1></body></html>`))
	}))
	defer srv.Close()

	m := New(t.TempDir())
	defer m.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	if _, err := m.Open(ctx, srv.URL+"/login", false); err != nil {
		t.Fatalf("Open: %v", err)
	}

	resCh := make(chan string, 1)
	errCh := make(chan error, 1)
	go func() {
		out, err := m.Handoff(ctx, "请扫码登录", 15*time.Second)
		if err != nil {
			errCh <- err
			return
		}
		resCh <- out
	}()

	// Wait for handoff banner state to appear.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if st := m.State(); st.Handoff != nil && st.Handoff.Active && st.Handoff.Prompt == "请扫码登录" {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if st := m.State(); st.Handoff == nil || !st.Handoff.Active {
		t.Fatalf("expected active handoff in State, got %+v", st.Handoff)
	}

	// Simulate user navigating to logged-in page while handoff is waiting (must not block on opMu).
	if _, err := m.Open(ctx, srv.URL+"/logged-in", false); err != nil {
		t.Fatalf("Open during handoff: %v", err)
	}
	m.ResolveHandoff(true)

	select {
	case err := <-errCh:
		t.Fatalf("Handoff error: %v", err)
	case out := <-resCh:
		if !strings.Contains(out, "User completed browser handoff") || !strings.Contains(out, "Welcome back") {
			t.Errorf("Handoff output missing refreshed page:\n%s", out)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Handoff did not resume after ResolveHandoff(true)")
	}
	if st := m.State(); st.Handoff != nil {
		t.Errorf("Handoff should be cleared after completion, got %+v", st.Handoff)
	}

	// Verify Cancel path.
	go func() {
		out, err := m.Handoff(ctx, "请过验证码", 15*time.Second)
		if err != nil {
			errCh <- err
			return
		}
		resCh <- out
	}()
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if st := m.State(); st.Handoff != nil && st.Handoff.Active {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	m.ResolveHandoff(false)
	select {
	case err := <-errCh:
		t.Fatalf("Handoff cancel error: %v", err)
	case out := <-resCh:
		if !strings.Contains(out, "cancelled") {
			t.Errorf("expected cancelled message, got:\n%s", out)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Handoff did not resume after ResolveHandoff(false)")
	}
}

// TestDialogsAlertConfirmPrompt verifies alerts are recorded and auto-accepted,
// while confirm/prompt pause cleanly without deadlocking and can be answered by
// either BrowserAct(dialog) or Manager.HandleDialog (panel UI).
func TestDialogsAlertConfirmPrompt(t *testing.T) {
	if _, err := findChrome(); err != nil {
		t.Skip("no Chrome found:", err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<html><head><title>Dialogs</title></head><body>
<button id="a" onclick="alert('hello alert'); document.getElementById('out').textContent='after-alert'">Alert</button>
<button id="c" onclick="document.getElementById('out').textContent='confirm=' + confirm('Delete item?')">Confirm</button>
<button id="p" onclick="document.getElementById('out').textContent='prompt=' + prompt('Your name?', 'guest')">Prompt</button>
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

	// 1. Alert: auto-accepted and reported to the model.
	out, err := m.Act(ctx, []Action{{Type: "click", Ref: refOf(t, snap, `button "Alert"`)}})
	if err != nil {
		t.Fatalf("Act alert: %v", err)
	}
	if !strings.Contains(out, "hello alert") || !strings.Contains(out, "after-alert") {
		t.Errorf("alert output should include dialog note and page change, got:\n%s", out)
	}

	// 2. Confirm: does NOT auto-accept or hang; surfaces dialog to State and Act output.
	snap, _ = m.Snapshot(ctx, detailStandard, "", "")
	t0 := time.Now()
	out, err = m.Act(ctx, []Action{{Type: "click", Ref: refOf(t, snap, `button "Confirm"`)}})
	if err != nil {
		t.Fatalf("Act confirm: %v", err)
	}
	if elapsed := time.Since(t0); elapsed > 5*time.Second {
		t.Fatalf("Act on confirm blocked for %s (should return promptly)", elapsed)
	}
	if !strings.Contains(out, "Delete item?") {
		t.Errorf("confirm output should report the dialog message, got:\n%s", out)
	}
	if st := m.State(); st.Dialog == nil || st.Dialog.Type != "confirm" || st.Dialog.Message != "Delete item?" {
		t.Fatalf("State.Dialog = %+v, want confirm 'Delete item?'", st.Dialog)
	}

	// Dismiss confirm via BrowserAct dialog action.
	f := false
	out, err = m.Act(ctx, []Action{{Type: "dialog", Accept: &f}})
	if err != nil {
		t.Fatalf("Act dialog dismiss: %v", err)
	}
	if !strings.Contains(out, "confirm=false") {
		t.Errorf("after dismissing confirm, expected confirm=false, got:\n%s", out)
	}
	if st := m.State(); st.Dialog != nil {
		t.Errorf("State.Dialog should be nil after handling, got %+v", st.Dialog)
	}

	// 3. Prompt: answered via HandleDialog (panel path) with custom input text.
	snap, _ = m.Snapshot(ctx, detailStandard, "", "")
	out, err = m.Act(ctx, []Action{{Type: "click", Ref: refOf(t, snap, `button "Prompt"`)}})
	if err != nil {
		t.Fatalf("Act prompt: %v", err)
	}
	if !strings.Contains(out, "Your name?") {
		t.Errorf("prompt output should report prompt message, got:\n%s", out)
	}
	if err := m.HandleDialog(ctx, true, "Will"); err != nil {
		t.Fatalf("HandleDialog prompt: %v", err)
	}
	text, err := m.Snapshot(ctx, detailCompact, "text", "")
	if err != nil {
		t.Fatalf("Snapshot after prompt: %v", err)
	}
	if !strings.Contains(text, "prompt=Will") {
		t.Errorf("expected prompt=Will on page, got:\n%s", text)
	}
}

// TestDownloadsTrackedToDir verifies Chrome downloads land in DownloadDir(),
// update State.Downloads, report paths in FormatDownloads(), and can be dismissed.
func TestDownloadsTrackedToDir(t *testing.T) {
	if _, err := findChrome(); err != nil {
		t.Skip("no Chrome found:", err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/dl" {
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("Content-Disposition", `attachment; filename="report.txt"`)
			_, _ = w.Write([]byte("hello download body"))
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<html><head><title>DL</title></head><body><a href="/dl" download="report.txt">Download Report</a></body></html>`))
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
	if _, err := m.Act(ctx, []Action{{Type: "click", Ref: refOf(t, snap, `link "Download Report"`)}}); err != nil {
		t.Fatalf("Act download click: %v", err)
	}

	var done DownloadInfo
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		for _, dl := range m.Downloads() {
			if dl.State == "completed" {
				done = dl
				break
			}
		}
		if done.State == "completed" {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if done.State != "completed" {
		t.Fatalf("download never completed; downloads = %+v", m.Downloads())
	}
	if done.Filename != "report.txt" || done.Path == "" {
		t.Fatalf("unexpected download info: %+v", done)
	}
	raw, err := os.ReadFile(done.Path)
	if err != nil {
		t.Fatalf("read downloaded file %s: %v", done.Path, err)
	}
	if string(raw) != "hello download body" {
		t.Errorf("downloaded content = %q, want %q", string(raw), "hello download body")
	}
	if formatted := m.FormatDownloads(); !strings.Contains(formatted, "report.txt") || !strings.Contains(formatted, done.Path) {
		t.Errorf("FormatDownloads missing file/path:\n%s", formatted)
	}
	m.DismissDownload(done.ID)
	if st := m.State(); len(st.Downloads) != 0 {
		t.Errorf("dismissed download should be hidden from State.Downloads, got %+v", st.Downloads)
	}
}

// TestScopedTabsIsolation verifies per-conversation tab ownership:
//   - Conversation A and B each get their own tabs and never overwrite or see
//     each other's tabs.
//   - B operating in the background (Open, Snapshot, Act, target=_blank,
//     Screenshot, CloseTab) does not hijack A's active tab or panel screencast.
//   - Cross-scope SelectTab / CloseTab are refused.
//   - SetViewScope switches the panel view cleanly (including to an empty scope
//     with 0 tabs) and closing a scope's last tab never jumps into another
//     scope's tab.
//   - Per-scope Handoff resolves independently per conversation.
//   - CloseScope removes only that conversation's tabs.
func TestScopedTabsIsolation(t *testing.T) {
	if _, err := findChrome(); err != nil {
		t.Skip("no Chrome found:", err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		switch r.URL.Path {
		case "/a":
			_, _ = w.Write([]byte(`<html><head><title>ConvA</title></head><body><h1>Alpha Page</h1><button onclick="document.getElementById('o').textContent='alpha-clicked'">ClickA</button><div id="o"></div></body></html>`))
		case "/b":
			_, _ = w.Write([]byte(`<html><head><title>ConvB</title></head><body><h1>Beta Page</h1><button onclick="document.getElementById('o').textContent='beta-clicked'">ClickB</button><a href="/b2" target="_blank">OpenB2</a><div id="o"></div></body></html>`))
		case "/b2":
			_, _ = w.Write([]byte(`<html><head><title>ConvB2</title></head><body><h1>Beta Popup</h1></body></html>`))
		default:
			_, _ = w.Write([]byte(`<html><head><title>Default</title></head><body><h1>Default</h1></body></html>`))
		}
	}))
	defer srv.Close()

	m := New(t.TempDir())
	defer m.Close()

	baseCtx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	ctxA := WithScope(baseCtx, "conv-a")
	ctxB := WithScope(baseCtx, "conv-b")

	// Panel is viewing conv-a while conv-a and conv-b both work.
	m.SetViewScope("conv-a")
	frames, unsub := m.SubscribeFramesOnly()
	defer unsub()

	stA, err := m.Open(ctxA, srv.URL+"/a", false)
	if err != nil {
		t.Fatalf("Open A: %v", err)
	}
	if len(stA.Tabs) != 1 || stA.Tabs[0].Owner != "conv-a" {
		t.Fatalf("unexpected A tabs: %+v", stA.Tabs)
	}
	tabA := stA.Active

	// Conv B opens in the background: must get its own tab and NOT steal conv-a's
	// displayed tab or overwrite tabA.
	stB, err := m.Open(ctxB, srv.URL+"/b", false)
	if err != nil {
		t.Fatalf("Open B: %v", err)
	}
	if len(stB.Tabs) != 1 || stB.Tabs[0].Owner != "conv-b" || stB.Active == tabA {
		t.Fatalf("unexpected B tabs: %+v (tabA=%s)", stB.Tabs, tabA)
	}
	tabB := stB.Active

	// Panel must still be viewing tabA.
	if st := m.StateForScope("conv-a"); st.Active != tabA || len(st.Tabs) != 1 {
		t.Fatalf("conv-a state polluted: %+v", st)
	}
	if g := m.State(); g.Active != tabA || len(g.Tabs) != 2 {
		t.Fatalf("global active should remain tabA (%s) with 2 total tabs, got active=%s tabs=%d", tabA, g.Active, len(g.Tabs))
	}

	// Cross-scope SelectTab and CloseTab must be rejected.
	if err := m.SelectTab(ctxB, tabA); err == nil {
		t.Errorf("conv-b must not be allowed to SelectTab(tabA)")
	}
	if err := m.CloseTab(ctxB, tabA); err == nil {
		t.Errorf("conv-b must not be allowed to CloseTab(tabA)")
	}
	if err := m.CloseTab(ctxA, tabB); err == nil {
		t.Errorf("conv-a must not be allowed to CloseTab(tabB)")
	}

	// Background conv-b can Snapshot, Act (click), Screenshot, and spawn a
	// target=_blank tab — all without affecting conv-a.
	snapB, err := m.Snapshot(ctxB, detailStandard, "", "")
	if err != nil {
		t.Fatalf("Snapshot B: %v", err)
	}
	if !strings.Contains(snapB, "Beta Page") {
		t.Fatalf("Snapshot B missing Beta Page:\n%s", snapB)
	}
	diffB, err := m.Act(ctxB, []Action{{Type: "click", Ref: refOf(t, snapB, `button "ClickB"`)}})
	if err != nil {
		t.Fatalf("Act B click: %v", err)
	}
	if !strings.Contains(diffB, "beta-clicked") {
		t.Errorf("Act B click diff missing beta-clicked:\n%s", diffB)
	}
	shotB, err := m.Screenshot(ctxB, ScreenshotOptions{})
	if err != nil {
		t.Fatalf("Screenshot B in background: %v", err)
	}
	if len(shotB.Data) < 100 || shotB.Data[0] != 0xFF || shotB.Data[1] != 0xD8 {
		t.Errorf("Screenshot B invalid JPEG (len=%d)", len(shotB.Data))
	}
	snapB2, err := m.Snapshot(ctxB, detailStandard, "", "")
	if err != nil {
		t.Fatalf("Snapshot B2: %v", err)
	}
	popupOut, err := m.Act(ctxB, []Action{{Type: "click", Ref: refOf(t, snapB2, `link "OpenB2"`)}})
	if err != nil {
		t.Fatalf("Act B target=_blank: %v", err)
	}
	if !strings.Contains(popupOut, "Beta Popup") {
		t.Errorf("expected conv-b to adopt target=_blank tab with Beta Popup, got:\n%s", popupOut)
	}
	tabsB, _ := m.ListTabs(ctxB)
	if len(tabsB) != 2 {
		t.Fatalf("conv-b should have 2 tabs after target=_blank, got %+v", tabsB)
	}
	tabsA, _ := m.ListTabs(ctxA)
	if len(tabsA) != 1 || tabsA[0].ID != tabA {
		t.Fatalf("conv-a should still have only tabA, got %+v", tabsA)
	}
	if g := m.State(); g.Active != tabA {
		t.Fatalf("panel active tab was hijacked by background conv-b popup: got %s, want %s", g.Active, tabA)
	}

	// Conv A's snapshot and actions still hit Alpha Page.
	snapA, err := m.Snapshot(ctxA, detailStandard, "", "")
	if err != nil {
		t.Fatalf("Snapshot A: %v", err)
	}
	if !strings.Contains(snapA, "Alpha Page") {
		t.Fatalf("Snapshot A missing Alpha Page:\n%s", snapA)
	}

	// Switching panel view to conv-b streams conv-b's active tab.
	drain := func() {
		for {
			select {
			case <-frames:
			default:
				return
			}
		}
	}
	drain()
	m.SetViewScope("conv-b")
	select {
	case frame := <-frames:
		if len(frame) < 100 || frame[0] != 0xFF || frame[1] != 0xD8 {
			t.Errorf("conv-b frame is not JPEG (len=%d)", len(frame))
		}
	case <-time.After(10 * time.Second):
		t.Error("no screencast frame after SetViewScope(conv-b)")
	}

	// Switching panel view to an empty scope leaves active empty and shows 0 tabs.
	m.SetViewScope("conv-empty")
	if stEmpty := m.StateForScope("conv-empty"); len(stEmpty.Tabs) != 0 || stEmpty.Active != "" {
		t.Errorf("empty scope should have 0 tabs and empty active, got %+v", stEmpty)
	}
	if g := m.State(); g.Active != "" {
		t.Errorf("global displayed active should be empty when viewing empty scope, got %q", g.Active)
	}

	// Per-scope Handoff: conv-a and conv-b wait independently; resolving conv-a
	// must NOT resolve conv-b.
	handoffA := make(chan string, 1)
	handoffB := make(chan string, 1)
	go func() {
		out, err := m.Handoff(ctxA, "login A", 10*time.Second)
		if err != nil {
			handoffA <- "ERR:" + err.Error()
			return
		}
		handoffA <- out
	}()
	go func() {
		out, err := m.Handoff(ctxB, "login B", 10*time.Second)
		if err != nil {
			handoffB <- "ERR:" + err.Error()
			return
		}
		handoffB <- out
	}()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if m.StateForScope("conv-a").Handoff != nil && m.StateForScope("conv-b").Handoff != nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if st := m.StateForScope("conv-a"); st.Handoff == nil || st.Handoff.Prompt != "login A" {
		t.Fatalf("expected conv-a handoff 'login A', got %+v", st.Handoff)
	}
	if st := m.StateForScope("conv-b"); st.Handoff == nil || st.Handoff.Prompt != "login B" {
		t.Fatalf("expected conv-b handoff 'login B', got %+v", st.Handoff)
	}
	m.ResolveHandoffForScope("conv-a", true)
	select {
	case out := <-handoffA:
		if !strings.Contains(out, "Alpha Page") {
			t.Errorf("conv-a handoff output missing Alpha Page: %s", out)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("conv-a handoff did not resolve")
	}
	select {
	case out := <-handoffB:
		t.Fatalf("conv-b handoff should still be waiting, got early result: %s", out)
	case <-time.After(150 * time.Millisecond):
	}
	m.ResolveHandoffForScope("conv-b", true)
	select {
	case out := <-handoffB:
		if !strings.Contains(out, "Beta Popup") {
			t.Errorf("conv-b handoff output missing Beta Popup: %s", out)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("conv-b handoff did not resolve")
	}

	// Closing conv-a's last tab while viewing conv-a must NOT jump into conv-b.
	m.SetViewScope("conv-a")
	if err := m.CloseTab(ctxA, tabA); err != nil {
		t.Fatalf("CloseTab(tabA): %v", err)
	}
	if st := m.StateForScope("conv-a"); len(st.Tabs) != 0 || st.Active != "" {
		t.Errorf("after closing conv-a's last tab, conv-a should be empty, got %+v", st)
	}
	if g := m.State(); g.Active != "" {
		t.Errorf("closing conv-a's last tab must not jump panel view to conv-b, got active=%q", g.Active)
	}

	// CloseScope("conv-b") closes all of conv-b's remaining tabs cleanly.
	m.CloseScope(baseCtx, "conv-b")
	if tabs, _ := m.ListTabs(ctxB); len(tabs) != 0 {
		t.Errorf("CloseScope(conv-b) left tabs behind: %+v", tabs)
	}
}

// TestAttachModeLifecycleAndClaim simulates connecting Tachi to a user's
// already-running Chrome browser:
//   - Pre-existing user tabs are ignored (never listed or overwritten).
//   - Scoped Open/Snapshot/Act work normally and stream frames with CSS page size.
//   - ListExternalTabs discovers the user's pre-existing tab and ClaimTab imports
//     it into the conversation so the agent can read it.
//   - Closing a claimed tab detaches it without closing it in the external Chrome.
//   - Closing Manager / switching mode disconnects without killing the external Chrome.
func TestAttachModeLifecycleAndClaim(t *testing.T) {
	chromePath, err := findChrome()
	if err != nil {
		t.Skip("no Chrome found:", err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		switch r.URL.Path {
		case "/user":
			_, _ = w.Write([]byte(`<html><head><title>UserTab</title></head><body><h1>My Daily Tab</h1></body></html>`))
		case "/ai":
			_, _ = w.Write([]byte(`<html><head><title>AITab</title></head><body><h1>Agent Tab</h1></body></html>`))
		default:
			_, _ = w.Write([]byte(`<html><head><title>Blank</title></head><body>ok</body></html>`))
		}
	}))
	defer srv.Close()

	// Spin up an independent "daily Chrome" instance and open a user tab in it.
	extDir := t.TempDir()
	extCmd, extExit, extWS, err := launchChrome(chromePath, extDir)
	if err != nil {
		t.Fatalf("launch external chrome: %v", err)
	}
	extConn, err := dialCDP(extWS, nil)
	if err != nil {
		_ = extCmd.Process.Kill()
		<-extExit
		t.Fatalf("dial external chrome: %v", err)
	}
	defer closeExternalChrome(extConn, extCmd, extExit)

	var userTarget struct {
		TargetID string `json:"targetId"`
	}
	if err := extConn.call("", "Target.createTarget", map[string]any{"url": srv.URL + "/user"}, &userTarget); err != nil {
		t.Fatalf("create user tab: %v", err)
	}
	// Give the user tab a moment to load its title/URL.
	time.Sleep(400 * time.Millisecond)

	m := New(t.TempDir())
	m.SetAttachURL(extWS)
	m.SetMode(ModeAttach)
	defer m.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	ctxA := WithScope(ctx, "conv-a")
	m.SetViewScope("conv-a")

	frames, unsub := m.SubscribeFramesOnly()
	defer unsub()

	if err := m.EnsureStartedContext(ctx); err != nil {
		t.Fatalf("EnsureStartedContext attach: %v", err)
	}
	// Pre-existing user tab must NOT appear in conv-a's tabs.
	if tabs, err := m.ListTabs(ctxA); err != nil || len(tabs) != 0 {
		t.Fatalf("expected 0 managed tabs initially, got %+v (err=%v)", tabs, err)
	}

	// Open a Tachi-managed tab in conv-a; must not touch userTarget.
	st, err := m.Open(ctxA, srv.URL+"/ai", false)
	if err != nil {
		t.Fatalf("Open in attach mode: %v", err)
	}
	if st.Mode != ModeAttach || len(st.Tabs) != 1 || st.Tabs[0].ID == userTarget.TargetID {
		t.Fatalf("unexpected attach state after Open: %+v", st)
	}
	select {
	case frame := <-frames:
		if len(frame) < 100 || frame[0] != 0xFF || frame[1] != 0xD8 {
			t.Errorf("attach frame not JPEG (len=%d)", len(frame))
		}
	case <-time.After(10 * time.Second):
		t.Error("no screencast frame in attach mode")
	}

	// External tabs list should include the user's daily tab.
	extTabs, err := m.ListExternalTabs(ctx)
	if err != nil {
		t.Fatalf("ListExternalTabs: %v", err)
	}
	foundUser := false
	for _, et := range extTabs {
		if et.ID == userTarget.TargetID {
			foundUser = true
			break
		}
	}
	if !foundUser {
		t.Fatalf("expected userTarget %s in external tabs, got %+v", userTarget.TargetID, extTabs)
	}

	// Claiming the user tab brings it into conv-a so Snapshot reads it.
	if _, err := m.ClaimTab(ctxA, userTarget.TargetID); err != nil {
		t.Fatalf("ClaimTab: %v", err)
	}
	snap, err := m.Snapshot(ctxA, detailCompact, "text", "")
	if err != nil {
		t.Fatalf("Snapshot claimed tab: %v", err)
	}
	if !strings.Contains(snap, "My Daily Tab") {
		t.Errorf("claimed tab snapshot missing 'My Daily Tab':\n%s", snap)
	}

	// Closing the claimed tab detaches it WITHOUT closing it in the external Chrome.
	if err := m.CloseTab(ctxA, userTarget.TargetID); err != nil {
		t.Fatalf("CloseTab(claimed): %v", err)
	}
	var afterTargets struct {
		TargetInfos []struct {
			TargetID string `json:"targetId"`
		} `json:"targetInfos"`
	}
	if err := extConn.call("", "Target.getTargets", nil, &afterTargets); err != nil {
		t.Fatalf("external Target.getTargets: %v", err)
	}
	stillOpen := false
	for _, ti := range afterTargets.TargetInfos {
		if ti.TargetID == userTarget.TargetID {
			stillOpen = true
			break
		}
	}
	if !stillOpen {
		t.Errorf("closing a claimed tab must detach it, not close it in the user's Chrome")
	}

	// Switching mode / closing Manager must NOT terminate the external Chrome.
	m.SetMode(ModeManaged)
	m.Close()
	select {
	case exitErr := <-extExit:
		t.Fatalf("external Chrome was terminated on disconnect: %v", exitErr)
	case <-time.After(200 * time.Millisecond):
	}
	if err := extConn.call("", "Target.getTargets", nil, &afterTargets); err != nil {
		t.Fatalf("external Chrome should still respond after detach: %v", err)
	}
}

// TestAttachClaimKeepsUserTabInFront verifies that streaming a tab from the
// user's daily Chrome never activates it: the user's active tab stays active
// (switching Tachi sessions must not pull the daily Chrome window forward),
// and the claimed background tab still renders frames for the panel.
func TestAttachClaimKeepsUserTabInFront(t *testing.T) {
	chromePath, err := findChrome()
	if err != nil {
		t.Skip("no Chrome found:", err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<html><head><title>Tab</title></head><body><h1>Tab</h1>
<canvas id="c" width="200" height="200"></canvas>
<script>const g=document.getElementById('c').getContext('2d');let n=0;setInterval(()=>{g.fillStyle=n%2?'red':'blue';g.fillRect(0,0,200,200);n++},50)</script>
</body></html>`))
	}))
	defer srv.Close()

	extDir := t.TempDir()
	extCmd, extExit, extWS, err := launchChrome(chromePath, extDir)
	if err != nil {
		t.Fatalf("launch external chrome: %v", err)
	}
	extConn, err := dialCDP(extWS, nil)
	if err != nil {
		_ = extCmd.Process.Kill()
		<-extExit
		t.Fatalf("dial external chrome: %v", err)
	}
	defer closeExternalChrome(extConn, extCmd, extExit)

	var userTab, claimedTab struct {
		TargetID string `json:"targetId"`
	}
	if err := extConn.call("", "Target.createTarget", map[string]any{"url": srv.URL + "/user"}, &userTab); err != nil {
		t.Fatalf("create user tab: %v", err)
	}
	if err := extConn.call("", "Target.createTarget", map[string]any{"url": srv.URL + "/claim"}, &claimedTab); err != nil {
		t.Fatalf("create claimed tab: %v", err)
	}
	// The user is looking at userTab; claimedTab sits in the background.
	if err := extConn.call("", "Target.activateTarget", map[string]any{"targetId": userTab.TargetID}, nil); err != nil {
		t.Fatalf("activate user tab: %v", err)
	}
	time.Sleep(400 * time.Millisecond)

	m := New(t.TempDir())
	m.SetAttachURL(extWS)
	m.SetMode(ModeAttach)
	defer m.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	ctxA := WithScope(ctx, "conv-a")
	m.SetViewScope("conv-a")
	frames, unsub := m.SubscribeFramesOnly()
	defer unsub()
	if err := m.EnsureStartedContext(ctx); err != nil {
		t.Fatalf("EnsureStartedContext: %v", err)
	}
	if _, err := m.ClaimTab(ctxA, claimedTab.TargetID); err != nil {
		t.Fatalf("ClaimTab: %v", err)
	}
	select {
	case frame := <-frames:
		if len(frame) < 100 || frame[0] != 0xFF || frame[1] != 0xD8 {
			t.Errorf("claimed tab frame not JPEG (len=%d)", len(frame))
		}
	case <-time.After(10 * time.Second):
		t.Error("no screencast frame from claimed background tab")
	}

	var att struct {
		SessionID string `json:"sessionId"`
	}
	if err := extConn.call("", "Target.attachToTarget", map[string]any{"targetId": userTab.TargetID, "flatten": true}, &att); err != nil {
		t.Fatalf("attach user tab: %v", err)
	}
	var eval struct {
		Result struct {
			Value string `json:"value"`
		} `json:"result"`
	}
	if err := extConn.call(att.SessionID, "Runtime.evaluate", map[string]any{
		"expression":    "document.visibilityState",
		"returnByValue": true,
	}, &eval); err != nil {
		t.Fatalf("evaluate visibilityState: %v", err)
	}
	if eval.Result.Value != "visible" {
		t.Errorf("user's active tab visibilityState = %q, want visible: streaming a claimed tab must not activate it", eval.Result.Value)
	}
}

// TestAttachNewTabNeverRaisesDailyChrome verifies that opening a tab from Tachi in attach mode
// leaves the user's daily Chrome exactly as it was: the tab lands in the user's existing window
// (no dedicated window, which would raise itself) and in the background (the user's tab stays
// the visible one). Focus stealing is a GUI effect that cannot be asserted headlessly; this pins
// the two CDP choices that cause it.
func TestAttachNewTabNeverRaisesDailyChrome(t *testing.T) {
	chromePath, err := findChrome()
	if err != nil {
		t.Skip("no Chrome found:", err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<html><head><title>UserTab</title></head><body><h1>user</h1></body></html>`))
	}))
	defer srv.Close()

	extDir := t.TempDir()
	extCmd, extExit, extWS, err := launchChrome(chromePath, extDir)
	if err != nil {
		t.Fatalf("launch external chrome: %v", err)
	}
	extConn, err := dialCDP(extWS, nil)
	if err != nil {
		_ = extCmd.Process.Kill()
		<-extExit
		t.Fatalf("dial external chrome: %v", err)
	}
	defer closeExternalChrome(extConn, extCmd, extExit)

	var userTab struct {
		TargetID string `json:"targetId"`
	}
	if err := extConn.call("", "Target.createTarget", map[string]any{"url": srv.URL + "/user"}, &userTab); err != nil {
		t.Fatalf("create user tab: %v", err)
	}
	if err := extConn.call("", "Target.activateTarget", map[string]any{"targetId": userTab.TargetID}, nil); err != nil {
		t.Fatalf("activate user tab: %v", err)
	}
	time.Sleep(400 * time.Millisecond)

	m := New(t.TempDir())
	m.SetAttachURL(extWS)
	m.SetMode(ModeAttach)
	defer m.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	scoped := WithScope(ctx, "conv-newtab")
	m.SetViewScope("conv-newtab")
	if err := m.EnsureStartedContext(ctx); err != nil {
		t.Fatalf("EnsureStartedContext: %v", err)
	}
	for i := 0; i < 2; i++ {
		if _, err := m.NewTab(scoped); err != nil {
			t.Fatalf("NewTab #%d: %v", i+1, err)
		}
	}

	// The user's own tab is still the one on screen in their Chrome.
	var att struct {
		SessionID string `json:"sessionId"`
	}
	if err := extConn.call("", "Target.attachToTarget", map[string]any{"targetId": userTab.TargetID, "flatten": true}, &att); err != nil {
		t.Fatalf("attach user tab: %v", err)
	}
	var eval struct {
		Result struct {
			Value string `json:"value"`
		} `json:"result"`
	}
	if err := extConn.call(att.SessionID, "Runtime.evaluate", map[string]any{
		"expression":    "document.visibilityState",
		"returnByValue": true,
	}, &eval); err != nil {
		t.Fatalf("evaluate visibilityState: %v", err)
	}
	if eval.Result.Value != "visible" {
		t.Errorf("user's active tab visibilityState = %q, want visible: a Tachi tab must not take the user's place", eval.Result.Value)
	}

	// Every tab Tachi opened lives in the user's window — a new window would be raised in front.
	st := m.StateForScope("conv-newtab")
	if len(st.Tabs) != 2 {
		t.Fatalf("expected 2 owned tabs, got %d: %+v", len(st.Tabs), st.Tabs)
	}
	windowOf := func(targetID string) int {
		t.Helper()
		var res struct {
			WindowID int `json:"windowId"`
		}
		if err := extConn.call("", "Browser.getWindowForTarget", map[string]any{"targetId": targetID}, &res); err != nil {
			t.Fatalf("getWindowForTarget(%s): %v", targetID, err)
		}
		return res.WindowID
	}
	userWin := windowOf(userTab.TargetID)
	for _, tab := range st.Tabs {
		if w := windowOf(tab.ID); w != userWin {
			t.Errorf("tab %s is in window %d, want the user's window %d (a new window raises Chrome and steals focus)", tab.ID, w, userWin)
		}
	}
}

// TestAudioMuteToggle verifies that managed Chrome starts muted by default,
// keeps media elements muted even when page scripts try to unmute them, and
// dynamically unmutes/re-mutes live pages and subsequent navigations without
// restarting Chrome.
func TestAudioMuteToggle(t *testing.T) {
	if _, err := findChrome(); err != nil {
		t.Skip("no Chrome found:", err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<html><head><title>Audio</title></head><body>
<video id="v"></video>
<script>
  const v = document.getElementById('v');
  v.muted = false;
</script>
</body></html>`))
	}))
	defer srv.Close()

	m := New(t.TempDir())
	defer m.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	if !m.Muted() {
		t.Fatalf("manager should start muted by default")
	}
	st, err := m.Open(ctx, srv.URL, false)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if !st.Muted {
		t.Fatalf("State.Muted = false, want true")
	}

	readVideoMuted := func() string {
		t.Helper()
		m.opMu.Lock()
		defer m.opMu.Unlock()
		p := m.activePageLocked()
		out, err := p.evaluate("String(document.getElementById('v').muted)")
		if err != nil {
			t.Fatalf("evaluate video.muted: %v", err)
		}
		return out
	}

	if got := readVideoMuted(); got != "true" {
		t.Fatalf("video.muted while manager muted = %q, want true", got)
	}

	m.SetMuted(ctx, false)
	if m.Muted() || m.State().Muted {
		t.Fatalf("manager should be unmuted after SetMuted(false)")
	}
	if got := readVideoMuted(); got != "false" {
		t.Fatalf("video.muted after SetMuted(false) = %q, want false", got)
	}

	// Navigating to a fresh page while unmuted keeps it unmuted.
	if _, err := m.Open(ctx, srv.URL+"?p=2", false); err != nil {
		t.Fatalf("Open second page: %v", err)
	}
	if got := readVideoMuted(); got != "false" {
		t.Fatalf("video.muted on fresh page while unmuted = %q, want false", got)
	}

	// Re-muting immediately mutes the live video element again.
	m.SetMuted(ctx, true)
	if got := readVideoMuted(); got != "true" {
		t.Fatalf("video.muted after SetMuted(true) = %q, want true", got)
	}
}

// TestIframeSnapshotAndInteract verifies that Snapshot, Act (click/type/select),
// ReadElement, and Wait work seamlessly across BOTH same-origin iframes and
// cross-origin out-of-process iframes (OOPIFs).
func TestIframeSnapshotAndInteract(t *testing.T) {
	if _, err := findChrome(); err != nil {
		t.Skip("no Chrome found:", err)
	}

	// Second server on a distinct origin (different loopback port) -> forces Chrome OOPIF.
	crossSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<html><head><title>CrossFrame</title></head>
<body style="margin:0;padding:12px;">
  <input id="x-in" aria-label="Cross Input" />
  <select id="x-sel" aria-label="Cross Plan">
    <option value="free">Free</option>
    <option value="pro">Pro</option>
  </select>
  <button id="x-btn" onclick="document.getElementById('x-out').textContent='CROSS_OK:' + document.getElementById('x-in').value + ':' + document.getElementById('x-sel').value">Cross Submit</button>
  <p id="x-out">cross-idle</p>
</body></html>`))
	}))
	defer crossSrv.Close()

	// Use 127.0.0.1 vs localhost so Chrome treats the two servers as genuinely
	// cross-site (triggering real OOPIF site isolation).
	crossURL := strings.Replace(crossSrv.URL, "127.0.0.1", "localhost", 1)

	mainSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if r.URL.Path == "/same" {
			_, _ = w.Write([]byte(`<html><head><title>SameFrame</title></head>
<body style="margin:0;padding:12px;">
  <input id="s-in" aria-label="Same Input" />
  <button id="s-btn" onclick="document.getElementById('s-out').textContent='SAME_OK:' + document.getElementById('s-in').value">Same Submit</button>
  <p id="s-out">same-idle</p>
</body></html>`))
			return
		}
		_, _ = fmt.Fprintf(w, `<html><head><title>HostPage</title></head>
<body style="margin:0;padding:24px;">
  <h1>Host Header</h1>
  <iframe name="SameBox" src="/same" style="display:block;width:420px;height:120px;border:6px solid #ccc;padding:8px;margin-bottom:16px;"></iframe>
  <iframe name="CrossBox" src="%s" style="display:block;width:420px;height:140px;border:6px solid #ccc;padding:8px;"></iframe>
</body></html>`, crossURL)
	}))
	defer mainSrv.Close()

	m := New(t.TempDir())
	defer m.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	actx := WithAgent(WithScope(ctx, "iframe-conv"))

	m.SetViewport(700, 600, 1)
	if _, err := m.Open(actx, mainSrv.URL, false); err != nil {
		t.Fatalf("Open: %v", err)
	}
	// Give child frames a brief moment to finish loading.
	time.Sleep(400 * time.Millisecond)

	snap, err := m.Snapshot(actx, detailStandard, "", "")
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	for _, want := range []string{"Host Header", "Same Submit", "Cross Submit", "Same Input", "Cross Input"} {
		if !strings.Contains(snap, want) {
			t.Fatalf("snapshot missing %q:\n%s", want, snap)
		}
	}

	// Interact inside same-origin iframe.
	sameInRef := refOf(t, snap, `Same Input`)
	sameBtnRef := refOf(t, snap, `Same Submit`)
	if _, err := m.Act(actx, []Action{
		{Type: "type", Ref: sameInRef, Text: "hello"},
		{Type: "click", Ref: sameBtnRef},
	}); err != nil {
		t.Fatalf("Act in same-origin iframe: %v", err)
	}
	if _, err := m.Wait(actx, WaitOptions{Text: "SAME_OK:hello", Timeout: 5 * time.Second}); err != nil {
		t.Fatalf("Wait for same-origin iframe text: %v", err)
	}

	// Refresh snapshot and interact inside cross-origin OOPIF iframe.
	snap, err = m.Snapshot(actx, detailStandard, "", "")
	if err != nil {
		t.Fatalf("Snapshot 2: %v", err)
	}
	crossInRef := refOf(t, snap, `Cross Input`)
	crossSelRef := refOf(t, snap, `Cross Plan`)
	crossBtnRef := refOf(t, snap, `Cross Submit`)

	if info, err := m.ReadElement(actx, crossBtnRef); err != nil || !strings.Contains(info, "Cross Submit") {
		t.Fatalf("ReadElement in OOPIF = (%q, %v), want Cross Submit", info, err)
	}

	if _, err := m.Act(actx, []Action{
		{Type: "type", Ref: crossInRef, Text: "world"},
		{Type: "select", Ref: crossSelRef, Label: "Pro"},
		{Type: "click", Ref: crossBtnRef},
	}); err != nil {
		t.Fatalf("Act in cross-origin OOPIF iframe: %v", err)
	}
	if _, err := m.Wait(actx, WaitOptions{Text: "CROSS_OK:world:pro", Timeout: 5 * time.Second}); err != nil {
		t.Fatalf("Wait for cross-origin OOPIF text: %v", err)
	}

	// Mode=text must include text from both child frames.
	txt, err := m.Snapshot(actx, detailStandard, "text", "")
	if err != nil {
		t.Fatalf("Snapshot text: %v", err)
	}
	if !strings.Contains(txt, "SAME_OK:hello") || !strings.Contains(txt, "CROSS_OK:world:pro") {
		t.Fatalf("text snapshot missing iframe content:\n%s", txt)
	}
}

// closeExternalChrome shuts down a test-launched Chrome cleanly via CDP
// Browser.close so its storage/renderer subprocesses finish exiting before
// t.TempDir() removes the profile directory (SIGKILL alone races on Linux).
func closeExternalChrome(conn *cdpConn, cmd *exec.Cmd, exitCh <-chan error) {
	if conn != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = conn.callContext(ctx, "", "Browser.close", nil, nil)
		cancel()
		conn.close()
	}
	if cmd == nil {
		return
	}
	select {
	case <-exitCh:
	case <-time.After(2 * time.Second):
		_ = cmd.Process.Kill()
		<-exitCh
	}
}

// TestCoordinateClickRightClickDragAndActionCues verifies coordinate-based
// click, rightclick, dblclick, drag, HiDPI 1:1 screenshot CSS coordinates, and
// ActionCue notifications for agent actions.
func TestCoordinateClickRightClickDragAndActionCues(t *testing.T) {
	if _, err := findChrome(); err != nil {
		t.Skip("no Chrome found:", err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		// user-select:none mirrors real drawing/drag pads: on Linux Blink,
		// dblclick selects an empty div range and the next mousedown+move then
		// triggers native HTML5 dragstart, swallowing mouseup.
		_, _ = w.Write([]byte(`<html><head><title>CanvasCoords</title></head>
<body style="margin:0;padding:0;">
  <div id="pad" style="position:fixed;left:40px;top:40px;width:480px;height:280px;background:#eef;user-select:none;"></div>
  <div id="log" style="position:fixed;left:0;top:330px;"></div>
  <script>
    const pad = document.getElementById('pad');
    const log = document.getElementById('log');
    const events = [];
    const flush = () => { log.textContent = events.join(' | '); };
    pad.addEventListener('click', (e) => { events.push('click:' + Math.round(e.clientX) + ',' + Math.round(e.clientY)); flush(); });
    pad.addEventListener('dblclick', (e) => { events.push('dbl:' + Math.round(e.clientX) + ',' + Math.round(e.clientY)); flush(); });
    pad.addEventListener('contextmenu', (e) => { e.preventDefault(); events.push('ctx:' + Math.round(e.clientX) + ',' + Math.round(e.clientY)); flush(); });
    let dragging = false, startX = 0, startY = 0, moves = 0;
    pad.addEventListener('mousedown', (e) => {
      if (e.button === 0) { dragging = true; startX = e.clientX; startY = e.clientY; moves = 0; }
    });
    window.addEventListener('mousemove', (e) => {
      if (dragging) moves++;
    });
    window.addEventListener('mouseup', (e) => {
      if (!dragging) return;
      dragging = false;
      const dx = Math.round(e.clientX - startX);
      const dy = Math.round(e.clientY - startY);
      if (Math.abs(dx) > 20 || Math.abs(dy) > 20) {
        events.push('drag:' + dx + ',' + dy + ':m' + moves);
        flush();
      }
    });
  </script>
</body></html>`))
	}))
	defer srv.Close()

	m := New(t.TempDir())
	defer m.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	actx := WithAgent(WithScope(ctx, "coord-conv"))

	var cueMu sync.Mutex
	var cues []ActionCue
	m.AddActionListener(func(c ActionCue) {
		cueMu.Lock()
		cues = append(cues, c)
		cueMu.Unlock()
	})

	// Use DPR=2 to verify screenshots report 1:1 CSS viewport dimensions.
	m.SetViewport(600, 400, 2)
	if _, err := m.Open(actx, srv.URL, false); err != nil {
		t.Fatalf("Open: %v", err)
	}

	shot, err := m.Screenshot(actx, ScreenshotOptions{})
	if err != nil {
		t.Fatalf("Screenshot: %v", err)
	}
	if shot.Width != 600 || shot.Height != 400 {
		t.Fatalf("Screenshot CSS size = %dx%d, want 600x400", shot.Width, shot.Height)
	}

	f := func(v float64) *float64 { return &v }
	if _, err := m.Act(actx, []Action{
		{Type: "click", X: f(120), Y: f(110)},
		{Type: "rightclick", X: f(200), Y: f(130)},
		{Type: "dblclick", X: f(260), Y: f(150)},
		{Type: "drag", X: f(100), Y: f(200), ToX: f(340), ToY: f(240), Steps: 8},
	}); err != nil {
		t.Fatalf("Act coords: %v", err)
	}

	txt, err := m.Snapshot(actx, detailStandard, "text", "")
	if err != nil {
		t.Fatalf("Snapshot text: %v", err)
	}
	for _, want := range []string{"click:120,110", "ctx:200,130", "dbl:260,150", "drag:240,40:"} {
		if !strings.Contains(txt, want) {
			t.Fatalf("missing %q in page log: %q", want, txt)
		}
	}

	cueMu.Lock()
	gotCues := append([]ActionCue(nil), cues...)
	cueMu.Unlock()
	if len(gotCues) < 4 {
		t.Fatalf("got %d action cues, want >= 4: %+v", len(gotCues), gotCues)
	}
	wantKinds := []string{"click", "rightclick", "dblclick", "drag"}
	for i, wk := range wantKinds {
		if gotCues[i].Kind != wk {
			t.Errorf("cue[%d].Kind = %q, want %q", i, gotCues[i].Kind, wk)
		}
	}
	if gotCues[3].ToX != 340 || gotCues[3].ToY != 240 {
		t.Errorf("drag cue end = (%.0f, %.0f), want (340, 240)", gotCues[3].ToX, gotCues[3].ToY)
	}
}

// TestUserTakeoverPausesAgentAllowsUser verifies that clicking manual takeover
// pauses AI tool calls immediately, leaves user panel operations completely
// responsive, surfaces a waiting notice once AI pauses, and resumes cleanly
// with fresh page state when the user hands control back.
func TestUserTakeoverPausesAgentAllowsUser(t *testing.T) {
	if _, err := findChrome(); err != nil {
		t.Skip("no Chrome found:", err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if r.URL.Path == "/user-page" {
			_, _ = w.Write([]byte(`<html><head><title>UserPage</title></head><body><p>User took over and navigated here</p></body></html>`))
			return
		}
		_, _ = w.Write([]byte(`<html><head><title>StartPage</title></head><body><button id="b" onclick="document.body.dataset.clicked='yes'">Run</button></body></html>`))
	}))
	defer srv.Close()

	m := New(t.TempDir())
	defer m.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	scope := "takeover-conv"
	userCtx := WithScope(ctx, scope)
	agentCtx := WithAgent(WithScope(ctx, scope))

	if _, err := m.Open(agentCtx, srv.URL, false); err != nil {
		t.Fatalf("Open: %v", err)
	}
	snap, err := m.Snapshot(agentCtx, detailCompact, "", "")
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	btnRef := refOf(t, snap, `Run`)

	// User clicks "Takeover".
	m.SetTakeoverForScope(scope, true)
	if !m.StateForScope(scope).UserTakeover {
		t.Fatalf("StateForScope.UserTakeover = false, want true")
	}

	// Start an AI Act call; it must pause instead of clicking the button.
	actDone := make(chan struct {
		out string
		err error
	}, 1)
	go func() {
		out, err := m.Act(agentCtx, []Action{{Type: "click", Ref: btnRef}})
		actDone <- struct {
			out string
			err error
		}{out, err}
	}()

	// Wait briefly for the AI goroutine to enter takeover wait.
	deadline := time.Now().Add(3 * time.Second)
	sawWaiting := false
	for time.Now().Before(deadline) {
		for _, w := range m.State().Waiting {
			if w.Scope == scope && w.Kind == "takeover" {
				sawWaiting = true
				break
			}
		}
		if sawWaiting {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !sawWaiting {
		t.Fatalf("expected waiting notice kind=takeover while AI is paused")
	}

	// Verify Act is still paused.
	select {
	case res := <-actDone:
		t.Fatalf("Act returned prematurely while taken over: out=%q err=%v", res.out, res.err)
	case <-time.After(100 * time.Millisecond):
	}

	// User panel navigation (no WithAgent) must NOT block during takeover.
	if _, err := m.Open(userCtx, srv.URL+"/user-page", false); err != nil {
		t.Fatalf("user Open during takeover failed: %v", err)
	}

	// User hands control back to AI.
	m.SetTakeoverForScope(scope, false)
	if m.StateForScope(scope).UserTakeover {
		t.Fatalf("StateForScope.UserTakeover = true after resume, want false")
	}

	select {
	case res := <-actDone:
		if res.err != nil {
			t.Fatalf("Act after resume returned error: %v", res.err)
		}
		if !strings.Contains(res.out, "User took over") || !strings.Contains(res.out, "UserPage") {
			t.Fatalf("unexpected resume report: %q", res.out)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Act did not resume after user handed control back")
	}
}

func TestFormatPickedSummaryAndSource(t *testing.T) {
	if got := formatPickedSource("https://app.example.com:8443/dashboard"); got != "网页元素 · app.example.com:8443" {
		t.Fatalf("formatPickedSource = %q", got)
	}
	if got := formatPickedSource(""); got != "网页元素" {
		t.Fatalf("formatPickedSource empty = %q", got)
	}
	el := &PickedElement{
		Ref:         "p1",
		PageTitle:   "Console",
		PageURL:     "https://app.example.com/settings",
		Tag:         "button",
		Label:       "button.primary「保存」",
		Selector:    "button.primary",
		Component:   "SaveButton (src/Settings.tsx:42)",
		Text:        "保存",
		LinkHref:    "https://app.example.com/save",
		ContextText: "保存设置卡片",
		Attrs:       map[string]string{"type": "submit", "data-testid": "save-btn"},
		Styles:      map[string]string{"display": "inline-flex", "font-size": "14px", "color": "rgb(255, 255, 255)"},
		HTML:        `<button type="submit" class="primary">保存</button>`,
		Rect:        ElementRect{X: 20, Y: 40, Width: 96, Height: 36},
	}
	summary := formatPickedSummary(el)
	for _, want := range []string{
		"button.primary「保存」",
		"页面: Console (https://app.example.com/settings)",
		"引用: p1",
		"选择器: button.primary",
		"组件: SaveButton (src/Settings.tsx:42)",
		"位置尺寸: x=20, y=40, 96×36",
		"文本: 保存",
		"链接: https://app.example.com/save",
		"周边上下文: 保存设置卡片",
		`data-testid="save-btn"`,
		"font-size: 14px",
		`HTML: <button type="submit"`,
	} {
		if !strings.Contains(summary, want) {
			t.Errorf("summary missing %q:\n%s", want, summary)
		}
	}
}

func TestHoverAndPickElement(t *testing.T) {
	if _, err := findChrome(); err != nil {
		t.Skip("no local Chrome found")
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<!doctype html>
<html><head><title>PickerTest</title><style>
  body { margin: 0; padding: 0; }
  #cta {
    position: fixed; left: 40px; top: 30px; width: 140px; height: 44px;
    background: rgb(37, 99, 235); color: rgb(255, 255, 255);
    font-size: 15px; border-radius: 8px; border: none;
  }
  iframe {
    position: fixed; left: 40px; top: 120px; width: 260px; height: 100px; border: 0;
  }
  .video-card {
    position: fixed; left: 360px; top: 30px; width: 220px;
  }
  .video-card img {
    display: block; width: 220px; height: 120px; background: #1e293b;
  }
</style></head>
<body>
  <button id="cta" data-testid="submit-cta" type="button" onclick="document.getElementById('status').textContent='clicked'">立即提交</button>
  <div id="status">idle</div>
  <article class="video-card">
    <a class="cover-link" href="/video/BV1test"><img src="data:image/svg+xml,<svg xmlns='http://www.w3.org/2000/svg' width='220' height='120'><rect width='220' height='120' fill='%232563eb'/></svg>" alt="" onload="window.__noisyHandler && window.__noisyHandler(this)"></a>
    <div class="video-title">测试视频标题演示</div>
  </article>
  <iframe src="/child"></iframe>
</body></html>`))
	})
	mux.HandleFunc("/child", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<!doctype html>
<html><body style="margin:0;padding:0;">
  <button id="inner-btn" style="position:fixed;left:10px;top:10px;width:120px;height:36px;">子框按钮</button>
</body></html>`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	m := New(t.TempDir())
	defer m.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	scoped := WithScope(ctx, "conv-pick")

	m.SetViewScope("conv-pick")
	frames, unsub := m.SubscribeFramesOnly()
	defer unsub()

	m.SetViewport(800, 600, 1)
	if _, err := m.Open(scoped, srv.URL, false); err != nil {
		t.Fatalf("Open: %v", err)
	}
	// Wait for at least one screencast frame so PickElement exercises in-memory cropping.
	select {
	case <-frames:
	case <-time.After(5 * time.Second):
		t.Fatal("no initial screencast frame before PickElement")
	}

	// 1. Hover over the main-document button at (100, 50).
	preview, err := m.HoverElement(scoped, 100, 50)
	if err != nil {
		t.Fatalf("HoverElement: %v", err)
	}
	if preview == nil {
		t.Fatal("HoverElement returned nil preview")
	}
	if preview.Tag != "button" || !strings.Contains(preview.Label, "立即提交") {
		t.Errorf("unexpected preview: %+v", preview)
	}
	if preview.Rect.X < 35 || preview.Rect.X > 45 || preview.Rect.Y < 25 || preview.Rect.Y > 35 || preview.Rect.Width < 130 {
		t.Errorf("unexpected preview rect: %+v", preview.Rect)
	}

	// 2. Pick the button and verify extracted context + reusable ref.
	picked, err := m.PickElement(scoped, 100, 50)
	if err != nil {
		t.Fatalf("PickElement: %v", err)
	}
	if picked.Tag != "button" || picked.Ref == "" {
		t.Fatalf("unexpected picked element: %+v", picked)
	}
	if !strings.Contains(picked.Selector, "#cta") {
		t.Errorf("selector = %q, want #cta", picked.Selector)
	}
	if picked.Attrs["data-testid"] != "submit-cta" {
		t.Errorf("attrs = %+v, want data-testid=submit-cta", picked.Attrs)
	}
	if picked.Styles["font-size"] != "15px" || !strings.Contains(picked.Styles["background-color"], "37, 99, 235") {
		t.Errorf("styles = %+v", picked.Styles)
	}
	if !strings.Contains(picked.Source, "网页元素") || !strings.Contains(picked.Summary, picked.Ref) {
		t.Errorf("source=%q summary=%q", picked.Source, picked.Summary)
	}
	if picked.ImageBase64 == "" || picked.ImageMediaType != "image/jpeg" {
		t.Errorf("expected cropped JPEG screenshot on picked element, got media=%q len=%d", picked.ImageMediaType, len(picked.ImageBase64))
	}
	if strings.Contains(picked.HTML, "onclick=") {
		t.Errorf("expected inline event handler stripped from HTML, got %q", picked.HTML)
	}

	// 2b. Pick a textless cover <img> inside a video card: must include link href,
	// enclosing card text, cropped screenshot, and strip noisy onload script.
	coverPicked, err := m.PickElement(scoped, 450, 80)
	if err != nil {
		t.Fatalf("PickElement cover img: %v", err)
	}
	if coverPicked.Tag != "img" {
		t.Fatalf("coverPicked.Tag = %q, want img", coverPicked.Tag)
	}
	if !strings.Contains(coverPicked.LinkHref, "/video/BV1test") {
		t.Errorf("coverPicked.LinkHref = %q, want /video/BV1test", coverPicked.LinkHref)
	}
	if !strings.Contains(coverPicked.ContextText, "测试视频标题演示") {
		t.Errorf("coverPicked.ContextText = %q, want 测试视频标题演示", coverPicked.ContextText)
	}
	if !strings.Contains(coverPicked.Label, "测试视频标题演示") {
		t.Errorf("coverPicked.Label = %q, want fallback label with card title", coverPicked.Label)
	}
	if strings.Contains(coverPicked.HTML, "onload=") {
		t.Errorf("expected onload stripped from cover HTML, got %q", coverPicked.HTML)
	}
	if coverPicked.ImageBase64 == "" {
		t.Errorf("expected cropped screenshot for cover img")
	}

	// 3. The picked ref must work directly with BrowserAct even before any Snapshot.
	if _, err := m.Act(WithAgent(scoped), []Action{{Type: "click", Ref: picked.Ref}}); err != nil {
		t.Fatalf("Act on picked ref %s: %v", picked.Ref, err)
	}
	txt, err := m.Snapshot(scoped, detailStandard, "text", "")
	if err != nil {
		t.Fatalf("Snapshot text: %v", err)
	}
	if !strings.Contains(txt, "clicked") {
		t.Fatalf("expected clicked status after acting on picked ref, got:\n%s", txt)
	}

	// 4. Hover & pick inside the embedded iframe (frame at 40,120; button at +10,+10 -> 100,145).
	childPreview, err := m.HoverElement(scoped, 100, 145)
	if err != nil {
		t.Fatalf("HoverElement iframe: %v", err)
	}
	if childPreview == nil || childPreview.Tag != "button" || !strings.Contains(childPreview.Label, "子框按钮") {
		t.Fatalf("unexpected iframe preview: %+v", childPreview)
	}
	if childPreview.Rect.X < 45 || childPreview.Rect.X > 55 || childPreview.Rect.Y < 125 || childPreview.Rect.Y > 135 {
		t.Errorf("unexpected iframe preview rect (expected ~50,130): %+v", childPreview.Rect)
	}
	childPicked, err := m.PickElement(scoped, 100, 145)
	if err != nil {
		t.Fatalf("PickElement iframe: %v", err)
	}
	if childPicked.Tag != "button" || !strings.Contains(childPicked.Text, "子框按钮") || !strings.Contains(childPicked.FrameURL, "/child") {
		t.Errorf("unexpected iframe picked element: %+v", childPicked)
	}
}

func TestPickElementsInRect(t *testing.T) {
	if _, err := findChrome(); err != nil {
		t.Skip("no local Chrome found")
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<!doctype html>
<html><head><title>MarqueeTest</title><style>
  body { margin: 0; padding: 0; }
  .item { position: fixed; left: 40px; width: 240px; height: 36px; background: rgb(238, 238, 238);
          display: flex; align-items: center; padding: 0 10px; font-size: 14px; }
  #i1 { top: 20px; }
  #i2 { top: 70px; }
  #i3 { top: 120px; }
</style></head>
<body>
  <div id="i1" class="item">第一项</div>
  <div id="i2" class="item">第二项</div>
  <div id="i3" class="item">第三项</div>
</body></html>`))
	}))
	defer srv.Close()

	m := New(t.TempDir())
	defer m.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	scoped := WithScope(ctx, "conv-marquee")
	m.SetViewScope("conv-marquee")
	frames, unsub := m.SubscribeFramesOnly()
	defer unsub()
	m.SetViewport(800, 600, 1)
	if _, err := m.Open(scoped, srv.URL, false); err != nil {
		t.Fatalf("Open: %v", err)
	}
	// One screencast frame first, so the cropped screenshots come from the cached frame.
	select {
	case <-frames:
	case <-time.After(5 * time.Second):
		t.Fatal("no initial screencast frame before PickElementsInRect")
	}

	// A marquee enclosing the three cards picks each one, in reading order, each with its own ref.
	picked, err := m.PickElementsInRect(scoped, ElementRect{X: 30, Y: 10, Width: 280, Height: 160})
	if err != nil {
		t.Fatalf("PickElementsInRect: %v", err)
	}
	if len(picked) != 3 {
		t.Fatalf("expected 3 elements, got %d: %+v", len(picked), picked)
	}
	refs := map[string]bool{}
	for i, el := range picked {
		if el.Tag != "div" || el.Ref == "" {
			t.Errorf("element %d: unexpected tag/ref: %+v", i, el)
		}
		if refs[el.Ref] {
			t.Errorf("element %d reuses ref %q", i, el.Ref)
		}
		refs[el.Ref] = true
		if !strings.Contains(el.Summary, el.Ref) || !strings.Contains(el.Source, "网页元素") {
			t.Errorf("element %d: summary/source missing ref: %q / %q", i, el.Summary, el.Source)
		}
		if el.ImageBase64 == "" {
			t.Errorf("element %d: expected a cropped screenshot", i)
		}
		// Every picked element is ENCLOSED by the marquee.
		if el.Rect.X < 30-2 || el.Rect.Y < 10-2 || el.Rect.X+el.Rect.Width > 30+280+2 || el.Rect.Y+el.Rect.Height > 10+160+2 {
			t.Errorf("element %d sticks out of the marquee: %+v", i, el.Rect)
		}
	}
	if !strings.Contains(picked[0].Text, "第一项") || !strings.Contains(picked[1].Text, "第二项") || !strings.Contains(picked[2].Text, "第三项") {
		t.Errorf("expected reading order 第一项/第二项/第三项, got %q / %q / %q", picked[0].Text, picked[1].Text, picked[2].Text)
	}

	// A marquee that encloses nothing fully falls back to the element under its centre.
	partial, err := m.PickElementsInRect(scoped, ElementRect{X: 35, Y: 110, Width: 40, Height: 40})
	if err != nil {
		t.Fatalf("PickElementsInRect partial: %v", err)
	}
	if len(partial) != 1 || !strings.Contains(partial[0].Selector, "#i3") {
		t.Errorf("partial marquee should fall back to the centre element (#i3), got %+v", partial)
	}
}

// TestPanelSelectDropdown pins the panel's own dropdown for native <select> elements: a panel
// left-press on a single-line select reports its options instead of dispatching the press (the
// native popup is browser UI — invisible headless, window-raising in attach mode), choosing an
// option sets it and fires input/change, and everything else still gets a normal mousePressed.
func TestPanelSelectDropdown(t *testing.T) {
	if _, err := findChrome(); err != nil {
		t.Skip("no local Chrome found")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<!doctype html>
<html><head><title>SelectTest</title><style>
  body { margin: 0; }
  #sel { position: fixed; left: 40px; top: 40px; width: 200px; height: 32px; }
  #btn { position: fixed; left: 40px; top: 100px; width: 120px; height: 32px; }
  #multi { position: fixed; left: 40px; top: 160px; width: 120px; height: 80px; }
</style></head>
<body>
  <select id="sel"><option value="a">甲</option><option value="b" selected>乙</option><option value="c" disabled>丙</option></select>
  <button id="btn" type="button">按钮</button>
  <select id="multi" multiple><option value="m1">m1</option><option value="m2">m2</option></select>
  <script>
    window.__downs = 0;
    document.addEventListener('mousedown', function() { window.__downs++; });
    window.__changes = [];
    document.getElementById('sel').addEventListener('input', function(e) { window.__changes.push('input:' + e.target.value); });
    document.getElementById('sel').addEventListener('change', function(e) { window.__changes.push('change:' + e.target.value); });
  </script>
</body></html>`))
	}))
	defer srv.Close()

	m := New(t.TempDir())
	defer m.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	scoped := WithScope(ctx, "conv-select")
	m.SetViewScope("conv-select")
	m.SetViewport(800, 600, 1)
	if _, err := m.Open(scoped, srv.URL, false); err != nil {
		t.Fatalf("Open: %v", err)
	}

	pageState := func() (downs int, value string, changes []string) {
		t.Helper()
		raw, err := m.Eval(scoped, `JSON.stringify({downs: window.__downs, value: document.getElementById('sel').value, changes: window.__changes})`)
		if err != nil {
			t.Fatalf("Eval state: %v", err)
		}
		var st struct {
			Downs   int      `json:"downs"`
			Value   string   `json:"value"`
			Changes []string `json:"changes"`
		}
		if err := json.Unmarshal([]byte(raw), &st); err != nil {
			t.Fatalf("parse state %q: %v", raw, err)
		}
		return st.Downs, st.Value, st.Changes
	}

	// 1. A left press on the single-line <select> reports its options and sends no press.
	info := m.PanelMouseDown(scoped, 100, 56, "left", 1, 1)
	if info == nil {
		t.Fatal("PanelMouseDown on <select> = nil, want options")
	}
	if len(info.Options) != 3 {
		t.Fatalf("options = %+v, want 3", info.Options)
	}
	if info.Options[1].Label != "乙" || !info.Options[1].Selected || info.Options[2].Label != "丙" || !info.Options[2].Disabled {
		t.Errorf("unexpected options: %+v", info.Options)
	}
	if downs, _, _ := pageState(); downs != 0 {
		t.Errorf("page saw %d mousedowns, want 0: the press must not be dispatched", downs)
	}

	// 2. Choosing an option sets it and fires input/change (so framework selects update).
	if err := m.ChooseSelectOption(scoped, 100, 56, 0); err != nil {
		t.Fatalf("ChooseSelectOption: %v", err)
	}
	_, value, changes := pageState()
	if value != "a" {
		t.Errorf("select value = %q, want a", value)
	}
	if len(changes) != 2 || changes[0] != "input:a" || changes[1] != "change:a" {
		t.Errorf("events = %v, want [input:a change:a]", changes)
	}

	// 3. A disabled option is refused.
	if err := m.ChooseSelectOption(scoped, 100, 56, 2); err == nil {
		t.Error("ChooseSelectOption on a disabled option succeeded, want an error")
	}
	if _, value, _ := pageState(); value != "a" {
		t.Errorf("select value changed after refused choose: %q", value)
	}

	// 4. A non-select target still gets a normal mousePressed.
	if got := m.PanelMouseDown(scoped, 100, 116, "left", 1, 1); got != nil {
		t.Errorf("PanelMouseDown on <button> = %+v, want nil", got)
	}
	if downs, _, _ := pageState(); downs != 1 {
		t.Errorf("page saw %d mousedowns after button press, want 1", downs)
	}

	// 5. A <select multiple> is an inline listbox (rendered in the page), not a popup — it is
	// not intercepted.
	if got := m.PanelMouseDown(scoped, 100, 200, "left", 1, 1); got != nil {
		t.Errorf("PanelMouseDown on <select multiple> = %+v, want nil", got)
	}
	if downs, _, _ := pageState(); downs != 2 {
		t.Errorf("page saw %d mousedowns after multiple-select press, want 2", downs)
	}
}

func TestScreencastSurvivesScreenshotAndReopen(t *testing.T) {
	if _, err := findChrome(); err != nil {
		t.Skip("no local Chrome found")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<!doctype html><html><body style="margin:0;background:#1d4ed8;color:#fff;font-size:28px;padding:40px;">
  <button id="toggle" onclick="document.body.style.background='#dc2626';document.getElementById('msg').textContent='changed'">Change</button>
  <div id="msg">initial</div>
</body></html>`))
	}))
	defer srv.Close()

	m := New(t.TempDir())
	defer m.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	scoped := WithScope(ctx, "conv-stream")

	m.SetViewScope("conv-stream")
	frames, unsub := m.SubscribeFramesOnly()
	m.SetViewport(640, 480, 1)
	if _, err := m.Open(scoped, srv.URL, false); err != nil {
		unsub()
		t.Fatalf("Open: %v", err)
	}

	waitFrame := func(ch <-chan []byte, label string) {
		t.Helper()
		select {
		case f := <-ch:
			if len(f) < 100 || f[0] != 0xFF || f[1] != 0xD8 {
				t.Fatalf("%s: invalid jpeg len=%d", label, len(f))
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: timed out waiting for screencast frame", label)
		}
	}

	waitFrame(frames, "initial open")

	// Taking a CDP Screenshot while streaming must pause and cleanly resume screencast.
	if _, err := m.Screenshot(scoped, ScreenshotOptions{}); err != nil {
		unsub()
		t.Fatalf("Screenshot: %v", err)
	}
	// Drain any buffered frame, mutate the page, and confirm fresh frames keep arriving.
	for {
		select {
		case <-frames:
			continue
		default:
		}
		break
	}
	if _, err := m.Act(scoped, []Action{{Type: "click", X: ptrFloat(60), Y: ptrFloat(55)}}); err != nil {
		unsub()
		t.Fatalf("Act click: %v", err)
	}
	waitFrame(frames, "after Screenshot + page mutation")

	// Closing and reopening the panel on a now-static page must still emit a fresh keyframe.
	unsub()
	frames2, unsub2 := m.SubscribeFramesOnly()
	defer unsub2()
	if err := m.EnsureStartedContext(ctx); err != nil {
		t.Fatalf("EnsureStartedContext reopen: %v", err)
	}
	waitFrame(frames2, "reopen static page")
}

func TestCDPWriteErrorClosesConnection(t *testing.T) {
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer ws.Close()
		for {
			if _, _, err := ws.ReadMessage(); err != nil {
				return
			}
		}
	}))
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	ws, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	// Construct cdpConn without starting readLoop so ONLY callContext's write
	// error path can close conn.done.
	conn := &cdpConn{
		ws:      ws,
		pending: make(map[int64]chan *cdpMessage),
		done:    make(chan struct{}),
		ackCh:   make(chan screencastAck, 1),
	}
	defer conn.close()

	_ = ws.Close()
	if err := conn.call("", "Browser.getVersion", nil, nil); err == nil {
		t.Fatal("expected write error on closed socket")
	} else if !strings.Contains(err.Error(), "connection closed") {
		t.Fatalf("expected connection closed hint in err, got %v", err)
	}
	select {
	case <-conn.done:
	default:
		t.Fatal("expected c.done to be closed immediately after write error")
	}
}

func ptrFloat(v float64) *float64 { return &v }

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
