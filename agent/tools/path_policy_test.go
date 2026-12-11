package tools

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPathPolicy_CheckPath(t *testing.T) {
	policy := &PathPolicy{
		AllowedWriteDirs: []string{"/home/user/.tachi/memory", "/tmp/project/.tachi/memory"},
	}

	tests := []struct {
		path    string
		allowed bool
	}{
		{"/home/user/.tachi/memory/topics/design.md", true},
		{"/home/user/.tachi/memory/inbox.md", true},
		{"/home/user/.tachi/memory", true},
		{"/tmp/project/.tachi/memory/topics/arch.md", true},
		{"/home/user/.tachi/config.yaml", false},
		{"/etc/passwd", false},
		{"/home/user/.tachi/memoryfake/evil.md", false},
		{"/tmp/project/src/main.go", false},
	}

	for _, tt := range tests {
		err := policy.CheckPath(tt.path)
		if tt.allowed && err != nil {
			t.Errorf("CheckPath(%q): expected allowed, got error: %v", tt.path, err)
		}
		if !tt.allowed && err == nil {
			t.Errorf("CheckPath(%q): expected denied, got nil", tt.path)
		}
	}
}

func TestPathPolicy_Nil(t *testing.T) {
	var policy *PathPolicy
	if err := policy.CheckPath("/anything"); err != nil {
		t.Errorf("nil policy should allow everything, got: %v", err)
	}
}

func TestPathPolicy_Context(t *testing.T) {
	ctx := t.Context()

	// No policy in context.
	if p := GetPathPolicy(ctx); p != nil {
		t.Error("expected nil policy from bare context")
	}

	// Set policy.
	policy := &PathPolicy{AllowedWriteDirs: []string{"/tmp/mem"}}
	ctx = WithPathPolicy(ctx, policy)

	got := GetPathPolicy(ctx)
	if got == nil {
		t.Fatal("expected non-nil policy")
	}
	if len(got.AllowedWriteDirs) != 1 || got.AllowedWriteDirs[0] != "/tmp/mem" {
		t.Errorf("unexpected policy: %+v", got)
	}
}

func TestPathPolicy_TrailingSlash(t *testing.T) {
	// Ensure paths work with/without trailing slash.
	policy := &PathPolicy{
		AllowedWriteDirs: []string{"/tmp/memory/"},
	}

	absPath := filepath.Clean("/tmp/memory/topics/test.md")
	if err := policy.CheckPath(absPath); err != nil {
		t.Errorf("should allow path within dir (trailing slash): %v", err)
	}
}

func TestPathPolicy_BlocksSymlinkEscape(t *testing.T) {
	base := t.TempDir()
	allowed := filepath.Join(base, "allowed")
	outside := filepath.Join(base, "outside")
	if err := os.MkdirAll(allowed, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(allowed, "escape")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}

	policy := &PathPolicy{AllowedWriteDirs: []string{allowed}}
	if err := policy.CheckPath(filepath.Join(link, "secret.txt")); err == nil {
		t.Fatal("expected symlink escaping allowed dir to be denied")
	}
	if err := policy.CheckPath(filepath.Join(allowed, "ok.txt")); err != nil {
		t.Fatalf("expected normal file inside allowed dir to pass, got: %v", err)
	}
}
