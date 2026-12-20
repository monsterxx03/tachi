package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The remote page reads the other machine's tree and files through the protocol's own three
// endpoints; this pins the mapping into the desktop VOs (so the page can mount the same tree
// column) and that a refusal keeps the protocol code.
func TestRemoteRootsTreeAndPreview(t *testing.T) {
	tempBaseDir(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/sessions/s1/roots":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"primary": "/work/repo",
				"roots": []map[string]any{
					{"path": "/work/repo", "label": "", "exists": true},
					{"path": "/work/docs", "label": "docs", "exists": true},
				},
			})
		case "/v1/sessions/s1/tree":
			if r.URL.Query().Get("path") != "/work/repo" {
				http.Error(w, `{"error":"forbidden"}`, http.StatusForbidden)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"path": "/work/repo", "root": "/work/repo", "total": 1,
				"entries": []map[string]any{{"name": "README.md", "path": "/work/repo/README.md", "isDir": false, "kind": "markdown"}},
			})
		case "/v1/sessions/s1/preview":
			switch r.URL.Query().Get("path") {
			case "/work/repo/README.md":
				_, _ = w.Write([]byte("# hello\n"))
			default:
				http.Error(w, `{"error":"forbidden"}`, http.StatusForbidden)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	d := &desktopApp{}
	if err := d.saveRemoteHosts([]remoteHost{{ID: "h1", Name: "nas", URLs: []string{srv.URL}, Token: "t"}}); err != nil {
		t.Fatal(err)
	}
	s := &AgentService{desk: d}

	roots, why := s.RemoteRoots("h1", "s1")
	if why != "" || roots.Primary != "/work/repo" || len(roots.Additional) != 1 || roots.Additional[0].Label != "docs" {
		t.Fatalf("RemoteRoots = %+v, %q", roots, why)
	}
	dir, why := s.RemoteListDir("h1", "s1", "/work/repo")
	if why != "" || len(dir.Entries) != 1 || dir.Entries[0].Name != "README.md" {
		t.Fatalf("RemoteListDir = %+v, %q", dir, why)
	}
	if _, why := s.RemoteListDir("h1", "s1", "/etc"); why != "forbidden" {
		t.Fatalf("RemoteListDir(outside) = %q, want forbidden", why)
	}
	vo, why := s.RemotePreviewFile("h1", "s1", "/work/repo/README.md")
	if why != "" || vo.Kind != kindMarkdown || !strings.Contains(vo.Text, "hello") {
		t.Fatalf("RemotePreviewFile = %+v, %q", vo, why)
	}
	if _, why := s.RemotePreviewFile("h1", "s1", "/etc/passwd"); why != "forbidden" {
		t.Fatalf("RemotePreviewFile(forbidden) = %q", why)
	}
}

// previewFromBytes shares the local kind table: an image rides as a data URL, a PDF says it is
// not previewable here, a NUL-bearing .log is binary, and a .csv is a table.
func TestPreviewFromBytes(t *testing.T) {
	img := previewFromBytes("/w/a.png", []byte{0x89, 'P', 'N', 'G', 1})
	if img.Kind != kindImage || !img.Previewable || !strings.HasPrefix(img.DataURL, "data:image/png;base64,") {
		t.Fatalf("image = %+v", img)
	}
	pdf := previewFromBytes("/w/a.pdf", []byte("%PDF-1.4"))
	if pdf.Kind != kindPDF || pdf.Previewable {
		t.Fatalf("pdf = %+v", pdf)
	}
	bin := previewFromBytes("/w/a.log", []byte("abc\x00def"))
	if bin.Kind != kindBinary || bin.Previewable {
		t.Fatalf("binary = %+v", bin)
	}
	csv := previewFromBytes("/w/a.csv", []byte("a,b\n1,2\n"))
	if csv.Kind != kindCSV || len(csv.Rows) != 2 || csv.Text != "" {
		t.Fatalf("csv = %+v", csv)
	}
}

// Against the REAL mobile interface (not a stub): a file in the session's workspace must come
// back through /roots → /tree → /preview the way the page calls them.
func TestRemoteTreePreviewAgainstTheRealInterface(t *testing.T) {
	d, sm := newMobileApp(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("# hi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := sm.New("", dir)
	if err != nil {
		t.Fatalf("new session: %v", err)
	}
	_, ts := mobileTestServer(t, d)
	client := &desktopApp{}
	if err := client.saveRemoteHosts([]remoteHost{{ID: "h1", Name: "nas", URLs: []string{ts.URL}, Token: "secret"}}); err != nil {
		t.Fatal(err)
	}
	svc := &AgentService{desk: client}
	roots, why := svc.RemoteRoots("h1", s.ID)
	if why != "" {
		t.Fatalf("RemoteRoots: %s", why)
	}
	t.Logf("roots = %+v", roots)
	dir2, why := svc.RemoteListDir("h1", s.ID, roots.Primary)
	if why != "" {
		t.Fatalf("RemoteListDir: %s", why)
	}
	t.Logf("dir = %+v", dir2)
	if len(dir2.Entries) == 0 {
		t.Fatal("no entries listed")
	}
	vo, why := svc.RemotePreviewFile("h1", s.ID, dir2.Entries[0].Path)
	if why != "" {
		t.Fatalf("RemotePreviewFile: %s", why)
	}
	t.Logf("preview = %+v", vo)
}

// The remote client must not ask for gzip: an older host declares the uncompressed Content-Length
// on the compressed preview body, and Go's transparent decoder then reads short (unexpected EOF).
func TestRemoteClientDoesNotAskForGzip(t *testing.T) {
	tempBaseDir(t)
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("Accept-Encoding")
		_, _ = w.Write([]byte("# hi\n"))
	}))
	defer srv.Close()
	d := &desktopApp{}
	if err := d.saveRemoteHosts([]remoteHost{{ID: "h1", Name: "nas", URLs: []string{srv.URL}, Token: "t"}}); err != nil {
		t.Fatal(err)
	}
	s := &AgentService{desk: d}
	if _, why := s.RemotePreviewFile("h1", "s1", "/w/README.md"); why != "" {
		t.Fatalf("RemotePreviewFile = %q", why)
	}
	if got != "" {
		t.Fatalf("Accept-Encoding = %q, want none", got)
	}
}
