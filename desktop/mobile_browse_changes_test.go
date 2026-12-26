package main

import (
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestMobileBrowseDirs(t *testing.T) {
	d, _ := newMobileApp(t)
	_, ts := mobileTestServer(t, d)

	root := t.TempDir()
	for _, sub := range []string{"alpha", "Beta", ".hidden", ".git"} {
		if err := os.MkdirAll(filepath.Join(root, sub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "plain.txt"), []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}

	code, out := mobileCall(t, ts, "GET", "/v1/fs/dirs?path="+url.QueryEscape(root), "secret", nil)
	if code != http.StatusOK {
		t.Fatalf("browse dirs = %d %v, want 200", code, out)
	}
	if out["canSelect"] != true {
		t.Fatalf("canSelect = %v, want true", out["canSelect"])
	}
	rawEntries, _ := out["entries"].([]any)
	var names []string
	for _, item := range rawEntries {
		m, _ := item.(map[string]any)
		names = append(names, m["name"].(string))
	}
	// Only directories (no plain.txt), no .git, visible sorted case-insensitively before hidden
	want := []string{"alpha", "Beta", ".hidden"}
	if len(names) != len(want) {
		t.Fatalf("entries = %v, want %v", names, want)
	}
	for i := range want {
		if names[i] != want[i] {
			t.Fatalf("entries[%d] = %q, want %q (all=%v)", i, names[i], want[i], names)
		}
	}

	// Wide root "/" should report canSelect=false
	code, rootOut := mobileCall(t, ts, "GET", "/v1/fs/dirs?path="+url.QueryEscape("/"), "secret", nil)
	if code != http.StatusOK {
		t.Fatalf("browse / = %d %v, want 200", code, rootOut)
	}
	if rootOut["canSelect"] != false || rootOut["cannotSelectReason"] == "" {
		t.Fatalf("browse / expected canSelect=false with reason, got %v", rootOut)
	}
}

func TestMobileSessionChanges(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	d, sm := newMobileApp(t)
	repo := t.TempDir()

	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=test",
			"GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=test",
			"GIT_COMMITTER_EMAIL=test@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}

	runGit("init")
	if err := os.WriteFile(filepath.Join(repo, "hello.txt"), []byte("line1\nline2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "hello.txt")
	runGit("commit", "-m", "init")

	// Modify tracked file and add untracked file
	if err := os.WriteFile(filepath.Join(repo, "hello.txt"), []byte("line1\nline2-edited\nline3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "new.txt"), []byte("brand new\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	s, err := sm.New("p", repo)
	if err != nil {
		t.Fatalf("new session: %v", err)
	}
	_, ts := mobileTestServer(t, d)

	code, out := mobileCall(t, ts, "GET", "/v1/sessions/"+s.ID+"/changes", "secret", nil)
	if code != http.StatusOK {
		t.Fatalf("changes = %d %v, want 200", code, out)
	}
	files, _ := out["files"].([]any)
	if len(files) != 2 {
		t.Fatalf("files count = %d, want 2 (%v)", len(files), out)
	}
}
