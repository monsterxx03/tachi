package main

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"github.com/monsterxx03/tachi/session"
)

func TestMobileRootsAndTree(t *testing.T) {
	d, sm := newMobileApp(t)
	workDir := t.TempDir()
	extraDir := t.TempDir()
	outside := t.TempDir()

	if err := os.WriteFile(filepath.Join(workDir, "notes.md"), []byte("# hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(workDir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(workDir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workDir, ".git", "HEAD"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(extraDir, "extra.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	s, err := sm.New("p", workDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.updateSessionMeta(s.ID, func(sess *session.Session) {
		sess.AdditionalDirs = []string{extraDir}
	}); err != nil {
		t.Fatal(err)
	}

	h := newMobileServer(d, "tok").handler()

	// 1. Roots: primary first, then the additional one, both existing.
	rec := mobileJSONReq(t, h, "GET", "/v1/sessions/"+s.ID+"/roots", "tok", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("roots = %d %s", rec.Code, rec.Body.String())
	}
	var roots struct {
		Primary string `json:"primary"`
		Roots   []struct {
			Path   string `json:"path"`
			Label  string `json:"label"`
			Exists bool   `json:"exists"`
		} `json:"roots"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &roots); err != nil {
		t.Fatal(err)
	}
	if roots.Primary != workDir || len(roots.Roots) != 2 {
		t.Fatalf("roots = %+v", roots)
	}
	if roots.Roots[0].Path != workDir || roots.Roots[1].Path != extraDir {
		t.Fatalf("root order = %+v", roots.Roots)
	}
	if !roots.Roots[0].Exists || !roots.Roots[1].Exists {
		t.Fatalf("roots exist flags = %+v", roots.Roots)
	}
	if roots.Roots[1].Label != filepath.Base(extraDir) {
		t.Fatalf("additional root label = %q, want %q", roots.Roots[1].Label, filepath.Base(extraDir))
	}

	// 2. Listing the primary: directories first, .git hidden, absolute paths, entries typed.
	rec = mobileJSONReq(t, h, "GET", "/v1/sessions/"+s.ID+"/tree?path="+url.QueryEscape(workDir), "tok", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("tree primary = %d %s", rec.Code, rec.Body.String())
	}
	var listing DirListingVO
	if err := json.Unmarshal(rec.Body.Bytes(), &listing); err != nil {
		t.Fatal(err)
	}
	if listing.Error != "" {
		t.Fatalf("tree primary error = %q", listing.Error)
	}
	if len(listing.Entries) != 2 {
		t.Fatalf("entries = %+v, want sub + notes.md", listing.Entries)
	}
	if listing.Entries[0].Name != "sub" || !listing.Entries[0].IsDir {
		t.Fatalf("first entry = %+v, want dir sub", listing.Entries[0])
	}
	if listing.Entries[1].Name != "notes.md" || listing.Entries[1].IsDir || listing.Entries[1].Path != filepath.Join(workDir, "notes.md") {
		t.Fatalf("second entry = %+v", listing.Entries[1])
	}

	// 3. Listing the additional root works too.
	rec = mobileJSONReq(t, h, "GET", "/v1/sessions/"+s.ID+"/tree?path="+url.QueryEscape(extraDir), "tok", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("tree extra = %d %s", rec.Code, rec.Body.String())
	}

	// 4. A path outside the roots is the same 403 the preview route answers.
	rec = mobileJSONReq(t, h, "GET", "/v1/sessions/"+s.ID+"/tree?path="+url.QueryEscape(outside), "tok", nil)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("tree outside = %d, want 403", rec.Code)
	}

	// 5. Relative / missing path is a bad request.
	rec = mobileJSONReq(t, h, "GET", "/v1/sessions/"+s.ID+"/tree?path="+url.QueryEscape("notes.md"), "tok", nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("tree relative = %d, want 400", rec.Code)
	}
	rec = mobileJSONReq(t, h, "GET", "/v1/sessions/"+s.ID+"/tree", "tok", nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("tree no path = %d, want 400", rec.Code)
	}

	// 6. A directory inside the roots that cannot be read answers 200 with a sentence to show.
	rec = mobileJSONReq(t, h, "GET", "/v1/sessions/"+s.ID+"/tree?path="+url.QueryEscape(filepath.Join(workDir, "gone")), "tok", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("tree missing dir = %d, want 200 with error", rec.Code)
	}
	var gone DirListingVO
	if err := json.Unmarshal(rec.Body.Bytes(), &gone); err != nil {
		t.Fatal(err)
	}
	if gone.Error == "" {
		t.Fatalf("tree missing dir = %+v, want an error sentence", gone)
	}

	// 7. Unknown session 404, no token 401.
	rec = mobileJSONReq(t, h, "GET", "/v1/sessions/nope/tree?path="+url.QueryEscape(workDir), "tok", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("tree unknown session = %d, want 404", rec.Code)
	}
	rec = mobileJSONReq(t, h, "GET", "/v1/sessions/"+s.ID+"/tree?path="+url.QueryEscape(workDir), "", nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("tree no token = %d, want 401", rec.Code)
	}
}
