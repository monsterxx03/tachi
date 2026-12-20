package main

import (
	"compress/gzip"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/monsterxx03/tachi/session"
)

func TestMobilePreviewFileAllowlist(t *testing.T) {
	d, sm := newMobileApp(t)
	workDir := t.TempDir()
	otherDir := t.TempDir()

	wsFile := filepath.Join(workDir, "notes.md")
	if err := os.WriteFile(wsFile, []byte("# hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	citedFile := filepath.Join(otherDir, "shot.png")
	if err := os.WriteFile(citedFile, []byte("PNGDATA"), 0o644); err != nil {
		t.Fatal(err)
	}
	secretFile := filepath.Join(otherDir, "secret.txt")
	if err := os.WriteFile(secretFile, []byte("nope"), 0o644); err != nil {
		t.Fatal(err)
	}

	s, err := sm.New("p", workDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := sm.AppendMessage(&session.Message{
		Type: session.MessageTypeAssistant, Content: "截图：[shot.png](file://" + citedFile + ")",
	}); err != nil {
		t.Fatal(err)
	}

	m := newMobileServer(d, "tok")
	h := m.handler()

	// 1. Workspace file is allowed.
	rec := mobileJSONReq(t, h, "GET", "/v1/sessions/"+s.ID+"/preview?path="+url.QueryEscape(wsFile), "tok", nil)
	if rec.Code != http.StatusOK || rec.Body.String() != "# hello\n" {
		t.Fatalf("workspace file = (%d, %q)", rec.Code, rec.Body.String())
	}

	// 2. File explicitly cited via file:// link in assistant message is allowed.
	rec = mobileJSONReq(t, h, "GET", "/v1/sessions/"+s.ID+"/preview?path="+url.QueryEscape(citedFile), "tok", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Header().Get("Content-Type"), "image/png") || rec.Body.String() != "PNGDATA" {
		t.Fatalf("cited file = (%d, %q, %q)", rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
	}

	// 3. Uncited file outside workspace is forbidden.
	rec = mobileJSONReq(t, h, "GET", "/v1/sessions/"+s.ID+"/preview?path="+url.QueryEscape(secretFile), "tok", nil)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("uncited file = %d, want 403", rec.Code)
	}

	// 4. Missing file returns 404.
	rec = mobileJSONReq(t, h, "GET", "/v1/sessions/"+s.ID+"/preview?path="+url.QueryEscape(filepath.Join(workDir, "missing.txt")), "tok", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing file = %d, want 404", rec.Code)
	}
}

// A phone's fetch sends Accept-Encoding: gzip, so the preview route answers through the gzip
// middleware. It used to declare the UNCOMPRESSED length as Content-Length, which made every
// preview read stop early ("取不到这个文件了" on the phone). The decoded body must arrive whole
// and the declared length must not contradict the compressed bytes.
func TestMobilePreviewGzippedResponseIsComplete(t *testing.T) {
	d, sm := newMobileApp(t)
	workDir := t.TempDir()
	var body strings.Builder
	for i := 0; i < 300; i++ {
		body.WriteString("a line of source code that compresses well\n")
	}
	file := filepath.Join(workDir, "big.go")
	if err := os.WriteFile(file, []byte(body.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := sm.New("p", workDir)
	if err != nil {
		t.Fatal(err)
	}
	_, ts := mobileTestServer(t, d)

	req, err := http.NewRequest(http.MethodGet, ts.URL+"/v1/sessions/"+s.ID+"/preview?path="+url.QueryEscape(file), nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer secret")
	req.Header.Set("Accept-Encoding", "gzip")
	resp, err := (&http.Client{Transport: &http.Transport{}}).Do(req)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Encoding") != "gzip" {
		t.Fatalf("status=%d encoding=%q", resp.StatusCode, resp.Header.Get("Content-Encoding"))
	}
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read compressed body: %v", err)
	}
	// Content-Length, if present, describes the wire bytes (the compressed body), never the file.
	if cl := resp.Header.Get("Content-Length"); cl != "" && cl != strconv.Itoa(len(raw)) {
		t.Fatalf("Content-Length = %s but compressed body is %d bytes", cl, len(raw))
	}
	zr, err := gzip.NewReader(strings.NewReader(string(raw)))
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}
	decoded, err := io.ReadAll(zr)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if string(decoded) != body.String() {
		t.Fatalf("decoded %d bytes, want %d", len(decoded), body.Len())
	}
}
