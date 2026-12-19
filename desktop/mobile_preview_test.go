package main

import (
	"net/http"
	"net/url"
	"os"
	"path/filepath"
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
