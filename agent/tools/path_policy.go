package tools

import (
	"context"
	"path/filepath"
	"strings"

	"github.com/monsterxx03/tachi/pkg/fileutil"
)

// PathPolicy restricts WriteFile/EditFile to only write within allowed directories.
// When set in context, WriteFile/EditFile check the canonicalized absolute
// path against AllowedWriteDirs before proceeding.
type PathPolicy struct {
	AllowedWriteDirs []string // directories where writes are permitted
}

type pathPolicyKey struct{}

// WithPathPolicy attaches a PathPolicy to the context.
func WithPathPolicy(ctx context.Context, policy *PathPolicy) context.Context {
	return context.WithValue(ctx, pathPolicyKey{}, policy)
}

// GetPathPolicy retrieves the PathPolicy from context, or nil if none set.
func GetPathPolicy(ctx context.Context) *PathPolicy {
	if v, ok := ctx.Value(pathPolicyKey{}).(*PathPolicy); ok {
		return v
	}
	return nil
}

// CheckPath validates that absPath (with symlinks resolved via CanonicalPath)
// is within one of the allowed directories. Returns nil if allowed, or an error
// describing the violation.
func (p *PathPolicy) CheckPath(absPath string) error {
	if p == nil {
		return nil
	}
	cleanPath, err := fileutil.CanonicalPath(absPath)
	if err != nil {
		cleanPath = filepath.Clean(absPath)
	}
	sep := string(filepath.Separator)
	for _, dir := range p.AllowedWriteDirs {
		canonDir, err := fileutil.CanonicalPath(dir)
		if err != nil {
			canonDir = filepath.Clean(dir)
		}
		prefix := canonDir
		if !strings.HasSuffix(prefix, sep) {
			prefix += sep
		}
		if cleanPath == canonDir || strings.HasPrefix(cleanPath, prefix) {
			return nil
		}
	}
	return &PathPolicyError{Path: absPath, AllowedDirs: p.AllowedWriteDirs}
}

// PathPolicyError is returned when a write is denied by PathPolicy.
type PathPolicyError struct {
	Path        string
	AllowedDirs []string
}

func (e *PathPolicyError) Error() string {
	return "write denied by path policy: " + e.Path + " is outside allowed directories"
}
