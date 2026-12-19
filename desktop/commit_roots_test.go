package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSplitCommitArgs(t *testing.T) {
	assert.Equal(t, []string{"a", "b"}, splitCommitArgs("  a  b "))
	assert.Equal(t, []string{"/one/two", "/with space/root"}, splitCommitArgs(`/one/two "/with space/root"`))
	assert.Empty(t, splitCommitArgs("   "))
	assert.Equal(t, []string{"all"}, splitCommitArgs("all"))
}

// A session with one root is not a multi-root session: /commit keeps its old
// single-root behaviour, whatever is typed after it.
func TestResolveCommitRoots_SingleRootIsNotMulti(t *testing.T) {
	_, svc, sid := newRootsApp(t, t.TempDir())
	roots, refusal := svc.desk.resolveCommitRoots(sid, "")
	assert.Nil(t, roots)
	assert.Empty(t, refusal)
	roots, refusal = svc.desk.resolveCommitRoots(sid, "whatever")
	assert.Nil(t, roots)
	assert.Empty(t, refusal)
}

func TestResolveCommitRoots_MultiRoot(t *testing.T) {
	primary := filepath.Join(t.TempDir(), "alpha")
	second := filepath.Join(t.TempDir(), "beta")
	require.NoError(t, os.MkdirAll(primary, 0o755))
	require.NoError(t, os.MkdirAll(second, 0o755))
	d, svc, sid := newRootsApp(t, primary)
	if res := svc.AddSessionRoots(sid, []string{second}); res != "ok" {
		t.Fatalf("AddSessionRoots = %q, want ok", res)
	}

	choices := d.commitRootChoices(sid)
	require.Len(t, choices, 2)
	assert.Equal(t, commitPrimaryLabel, choices[0].Label)
	assert.Equal(t, "beta", choices[1].Label)

	// Bare /commit is refused — the run must not guess which repositories to write in.
	roots, refusal := d.resolveCommitRoots(sid, "")
	assert.Nil(t, roots)
	assert.Contains(t, refusal, commitPrimaryLabel)
	assert.Contains(t, refusal, "beta")
	assert.Contains(t, refusal, "all")

	// all / 所有 selects everything.
	for _, tok := range []string{"all", "ALL", "所有"} {
		roots, refusal = d.resolveCommitRoots(sid, tok)
		assert.Empty(t, refusal, tok)
		assert.Len(t, roots, 2, tok)
	}

	// Labels, base names, paths and 1-based positions all name a root.
	for _, tok := range []string{
		commitPrimaryLabel, filepath.Base(primary), primary,
	} {
		roots, refusal = d.resolveCommitRoots(sid, tok)
		assert.Empty(t, refusal, tok)
		if assert.Len(t, roots, 1, tok) {
			assert.Equal(t, primary, roots[0].Dir, tok)
		}
	}
	for _, tok := range []string{"beta", second, "2"} {
		roots, refusal = d.resolveCommitRoots(sid, tok)
		assert.Empty(t, refusal, tok)
		if assert.Len(t, roots, 1, tok) {
			assert.Equal(t, second, roots[0].Dir, tok)
		}
	}

	// Several roots, in argument order, deduplicated.
	roots, refusal = d.resolveCommitRoots(sid, "beta 主目录 beta")
	assert.Empty(t, refusal)
	require.Len(t, roots, 2)
	assert.Equal(t, second, roots[0].Dir)
	assert.Equal(t, primary, roots[1].Dir)

	// An unknown name refuses and lists what is accepted.
	roots, refusal = d.resolveCommitRoots(sid, "gamma")
	assert.Nil(t, roots)
	assert.True(t, strings.Contains(refusal, "gamma") && strings.Contains(refusal, "beta") && strings.Contains(refusal, "all"), refusal)
}
