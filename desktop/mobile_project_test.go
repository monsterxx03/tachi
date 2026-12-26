package main

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

func TestMobileCreateProject(t *testing.T) {
	d, _ := newMobileApp(t)
	m, ts := mobileTestServer(t, d)
	c := newMobileConn(m, nil)
	c.out = make(chan []byte, 4)
	m.mu.Lock()
	m.conns[c] = struct{}{}
	m.mu.Unlock()

	base := t.TempDir()
	primary := filepath.Join(base, "my-app")
	extra := filepath.Join(base, "shared")
	if err := os.MkdirAll(extra, 0o755); err != nil {
		t.Fatalf("mkdir extra: %v", err)
	}

	// primary does not exist yet: mobile should create it, derive default name, and broadcast projects_changed.
	code, out := mobileCall(t, ts, "POST", "/v1/projects", "secret", map[string]any{
		"name":       "",
		"primary":    primary,
		"additional": []string{extra},
	})
	if code != http.StatusOK {
		t.Fatalf("create project = %d %v, want 200", code, out)
	}
	proj, _ := out["project"].(map[string]any)
	if proj == nil || proj["name"] != "my-app" || proj["runnable"] != true || proj["id"] == "" {
		t.Fatalf("unexpected project payload: %v", out)
	}
	if info, err := os.Stat(primary); err != nil || !info.IsDir() {
		t.Fatalf("expected primary dir to be created: %v", err)
	}

	select {
	case b := <-c.out:
		var ev map[string]any
		_ = json.Unmarshal(b, &ev)
		if ev["type"] != mobileEvProjectsChanged {
			t.Fatalf("event = %v, want projects_changed", ev)
		}
	default:
		t.Fatal("creating project did not broadcast projects_changed")
	}

	// GET /v1/projects should now list it.
	code, listOut := mobileCall(t, ts, "GET", "/v1/projects", "secret", nil)
	if code != http.StatusOK {
		t.Fatalf("list projects = %d %v, want 200", code, listOut)
	}
	items, _ := listOut["projects"].([]any)
	if len(items) != 1 {
		t.Fatalf("projects count = %d, want 1", len(items))
	}
}

func TestMobileCreateProjectRefusals(t *testing.T) {
	d, _ := newMobileApp(t)
	_, ts := mobileTestServer(t, d)

	base := t.TempDir()
	dirA := filepath.Join(base, "proj-a")
	dirB := filepath.Join(base, "proj-b")
	if err := os.MkdirAll(dirA, 0o755); err != nil {
		t.Fatal(err)
	}

	// Empty primary
	if code, out := mobileCall(t, ts, "POST", "/v1/projects", "secret", map[string]any{
		"name":    "foo",
		"primary": "   ",
	}); code != http.StatusBadRequest || out["error"] != "bad_project_dir" {
		t.Errorf("empty primary = %d %v, want 400 bad_project_dir", code, out)
	}

	// Wide root "/"
	if code, out := mobileCall(t, ts, "POST", "/v1/projects", "secret", map[string]any{
		"name":    "root",
		"primary": "/",
	}); code != http.StatusBadRequest || out["error"] != "bad_project_dir" {
		t.Errorf("wide root = %d %v, want 400 bad_project_dir", code, out)
	}

	// Create first project with explicit name
	if code, out := mobileCall(t, ts, "POST", "/v1/projects", "secret", map[string]any{
		"name":    "alpha",
		"primary": dirA,
	}); code != http.StatusOK {
		t.Fatalf("first create = %d %v, want 200", code, out)
	}

	// Duplicate name should be refused BEFORE creating dirB on disk
	if code, out := mobileCall(t, ts, "POST", "/v1/projects", "secret", map[string]any{
		"name":    "alpha",
		"primary": dirB,
	}); code != http.StatusConflict || out["error"] != "project_name_taken" {
		t.Errorf("duplicate name = %d %v, want 409 project_name_taken", code, out)
	}
	if _, err := os.Stat(dirB); !os.IsNotExist(err) {
		t.Errorf("dirB should not have been created on duplicate name refusal")
	}
}

func TestMobileUpdateAndDeleteProject(t *testing.T) {
	d, _ := newMobileApp(t)
	_, ts := mobileTestServer(t, d)

	base := t.TempDir()
	dirA := filepath.Join(base, "proj-a")
	dirB := filepath.Join(base, "proj-b")
	extra := filepath.Join(base, "extra")
	for _, dir := range []string{dirA, dirB, extra} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	code, created := mobileCall(t, ts, "POST", "/v1/projects", "secret", map[string]any{
		"name":    "alpha",
		"primary": dirA,
	})
	if code != http.StatusOK {
		t.Fatalf("create alpha = %d %v", code, created)
	}
	projID := created["project"].(map[string]any)["id"].(string)

	// Create a second project to test duplicate name conflict on update.
	if code, out := mobileCall(t, ts, "POST", "/v1/projects", "secret", map[string]any{
		"name":    "beta",
		"primary": dirB,
	}); code != http.StatusOK {
		t.Fatalf("create beta = %d %v", code, out)
	}

	// Create a session bound to alpha.
	code, sessOut := mobileCall(t, ts, "POST", "/v1/sessions", "secret", map[string]any{
		"projectId": projID,
	})
	if code != http.StatusOK {
		t.Fatalf("create session = %d %v", code, sessOut)
	}
	sessID := sessOut["session"].(map[string]any)["id"].(string)

	// Duplicate name on update refused
	if code, out := mobileCall(t, ts, "POST", "/v1/projects/"+projID, "secret", map[string]any{
		"name":    "beta",
		"primary": dirA,
	}); code != http.StatusConflict || out["error"] != "project_name_taken" {
		t.Errorf("rename conflict = %d %v, want 409 project_name_taken", code, out)
	}

	// Update name, primary, and additional dirs
	newPrimary := filepath.Join(base, "proj-a-moved")
	code, updated := mobileCall(t, ts, "POST", "/v1/projects/"+projID, "secret", map[string]any{
		"name":       "alpha-renamed",
		"primary":    newPrimary,
		"additional": []string{extra},
	})
	if code != http.StatusOK {
		t.Fatalf("update project = %d %v", code, updated)
	}
	up := updated["project"].(map[string]any)
	if up["name"] != "alpha-renamed" || up["runnable"] != true {
		t.Fatalf("unexpected updated payload: %v", updated)
	}
	if rec := d.sessionRecord(sessID); rec == nil || rec.ProjectID != projID {
		t.Fatalf("member session should still reference project %s", projID)
	}

	// Delete project: detaches member session and removes project
	if code, out := mobileCall(t, ts, "DELETE", "/v1/projects/"+projID, "secret", nil); code != http.StatusOK {
		t.Fatalf("delete project = %d %v", code, out)
	}
	if rec := d.sessionRecord(sessID); rec == nil || rec.ProjectID != "" {
		t.Fatalf("member session should be detached after delete, got projectID=%q", rec.ProjectID)
	}
	if code, out := mobileCall(t, ts, "DELETE", "/v1/projects/"+projID, "secret", nil); code != http.StatusNotFound || out["error"] != "no_project" {
		t.Errorf("second delete = %d %v, want 404 no_project", code, out)
	}
}
