package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/monsterxx03/tachi/agent/agentref"
	"github.com/monsterxx03/tachi/agent/atfile"
	"github.com/monsterxx03/tachi/agent/sessionref"
	"github.com/monsterxx03/tachi/session"
)

// seedAtFileDir creates a directory with a couple of entries and makes it the
// process working directory, which is the root @-file completion searches.
func seedAtFileDir(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "readme.md"), []byte("x"), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "src"), 0o755))
	t.Chdir(dir)
}

func atLabels(matches []atMatch) []string {
	var out []string
	for _, m := range matches {
		out = append(out, m.Label)
	}
	return out
}

// staticAgentSource is the node namespace over a fixed peer list, the way a real one
// sits over node.PeerList.
func staticAgentSource(peers ...agentref.Peer) *agentref.Source {
	return agentref.New(func() []agentref.Peer { return peers })
}

// TestAtSessionCompletion covers the conversation namespace: "@session:" searches the
// session store, and Tab inserts the reference the expansion reads back — never the
// session's content.
func TestAtSessionCompletion(t *testing.T) {
	seedAtFileDir(t)
	dir := t.TempDir()
	store, err := session.NewFileStore(dir)
	require.NoError(t, err)
	other := &session.Session{
		ID: "2026-10-04-100000-hugo0001", Title: "安装Hugo",
		UpdatedAt: time.Date(2026, 10, 4, 20, 32, 0, 0, time.Local),
	}
	require.NoError(t, store.CreateSession(other))
	require.NoError(t, store.CreateSession(&session.Session{
		ID: "2026-10-04-200000-other002", Title: "别的会话",
	}))

	i := NewInputArea(10, "", nil)
	i.SetSessionSource(sessionref.New(store.ListSessions, dir))
	i.SetCurrentSession("2026-10-04-200000-other002")

	// The bare namespace opens on every OTHER conversation.
	i.textarea.SetValue("@session:")
	i.updateCompletions()
	require.Len(t, i.atMatches, 1, "the current session is not offered")
	assert.Equal(t, "@session:2026-10-04-100000-hugo0001", i.atMatches[0].Ref)
	assert.Contains(t, i.atMatches[0].Label, "安装Hugo")
	assert.Contains(t, i.atMatches[0].Label, "2026-10-04 20:32")

	// A query narrows it, and the file namespace is untouched by a session row.
	i.textarea.SetValue("@session:hugo")
	i.updateCompletions()
	require.Len(t, i.atMatches, 1)

	i, _ = i.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	assert.Equal(t, "@session:2026-10-04-100000-hugo0001 ", i.textarea.Value())
}

// Without a session store the namespace offers nothing — the file completion a
// frontend with no store still has keeps working.
func TestAtSessionCompletionWithoutAStore(t *testing.T) {
	seedAtFileDir(t)
	i := NewInputArea(10, "", nil)

	i.textarea.SetValue("@session:hugo")
	i.updateCompletions()

	assert.Nil(t, i.atMatches)
}

// TestAtFileCompletion covers the @-file completion flow end to end against a
// real directory: "@" lists the immediate entries, a partial name searches the
// tree, and Tab inserts the reference.
func TestAtFileCompletion(t *testing.T) {
	seedAtFileDir(t)
	i := NewInputArea(10, "", nil)

	i.textarea.SetValue("@")
	i.updateCompletions()
	require.NotNil(t, i.atMatches, "typing @ opens the completion list")
	// Namespace rows come first, then the file matches for the same (empty) query.
	var files []string
	for _, m := range i.atMatches {
		if !m.Prefix {
			files = append(files, m.Label)
		}
	}
	assert.ElementsMatch(t, []string{"src", "readme.md"}, files)

	i.textarea.SetValue("@readme")
	i.updateCompletions()
	require.NotEmpty(t, i.atMatches)

	i, _ = i.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	assert.Equal(t, "@readme.md ", i.textarea.Value(), "Tab accepts the match and appends a space")
	assert.Nil(t, i.atMatches, "the popup closes once the reference is complete")
}

// TestAtFileCompletionAfterNewline pins the widened trigger rule: a reference
// typed at the start of a new line completes just like one after a space.
func TestAtFileCompletionAfterNewline(t *testing.T) {
	seedAtFileDir(t)
	i := NewInputArea(10, "", nil)

	i.textarea.SetValue("看一下\n@readme")
	i.updateCompletions()

	require.NotEmpty(t, i.atMatches)
	assert.Contains(t, atLabels(i.atMatches), "readme.md")
}

// TestAtFileCompletionNotTriggeredMidWord ensures a bare email-like "@" inside
// a word is not treated as a reference.
func TestAtFileCompletionNotTriggeredMidWord(t *testing.T) {
	seedAtFileDir(t)
	i := NewInputArea(10, "", nil)

	i.textarea.SetValue("mail@readme")
	i.updateCompletions()

	assert.Nil(t, i.atMatches)
}

// A bare '@' offers the namespace rows first (so the spelling does not have to be remembered)
// and still lists the working directory's files; picking a namespace row opens it rather than
// ending the reference — a trailing space would close it before the reader typed anything.
func TestAtNamespacesMixedWithFiles(t *testing.T) {
	seedAtFileDir(t)
	i := NewInputArea(10, "", nil)
	i.SetAgentSource(staticAgentSource(agentref.Peer{
		Label: "nas", Name: "nas", NodeID: "cd726b44aa11bb22",
	}))

	i.textarea.SetValue("@")
	i.updateCompletions()

	require.GreaterOrEqual(t, len(i.atMatches), 4)
	assert.Equal(t, []string{"@agent:", "@session:"}, atLabels(i.atMatches[:2]))
	assert.True(t, i.atMatches[0].Prefix)
	assert.Contains(t, i.atMatches[0].Note, "节点")
	var files []string
	for _, m := range i.atMatches[2:] {
		files = append(files, m.Label)
	}
	assert.ElementsMatch(t, []string{"src", "readme.md"}, files)

	// Typing part of a prefix narrows the namespace rows; files matching the same text stay.
	i.textarea.SetValue("@s")
	i.updateCompletions()
	var prefixLabels []string
	for _, m := range i.atMatches {
		if m.Prefix {
			prefixLabels = append(prefixLabels, m.Label)
		}
	}
	assert.Equal(t, []string{"@session:"}, prefixLabels)

	// Tab on the first row inserts the prefix, keeps the popup up, and re-reads the SAME
	// reference — so what it now shows is that namespace's rows.
	i.textarea.SetValue("@")
	i.updateCompletions()
	i, _ = i.Update(tea.KeyPressMsg{Code: tea.KeyTab})

	assert.Equal(t, "@agent:", i.textarea.Value(), "a namespace row opens the reference, it does not end it")
	require.NotNil(t, i.atMatches, "the popup stays up on the namespace it just opened")
	assert.True(t, i.atMatches[0].Agent)
	assert.Contains(t, i.atMatches[0].Label, "nas")
}

// A node row carries the three things a reader needs to tell machines apart: what the node is
// called, the identity THIS machine pinned — which is the string the model must hand to
// DelegateTask, and therefore what the row's reference inserts — and what the last look found.
func TestAtAgentCompletion(t *testing.T) {
	seedAtFileDir(t)
	i := NewInputArea(10, "", nil)
	i.SetAgentSource(staticAgentSource(
		agentref.Peer{Label: "ugreen-nas", Name: "ugreen-nas", NodeID: "cd726b446c34386e",
			Note: "家里的 NAS", Description: "A Tachi node", Reachable: true, Checked: true},
		agentref.Peer{Name: "hk-vps"},
	))

	i.textarea.SetValue("@agent:")
	i.updateCompletions()
	// Only the machine this machine can NAME is offered: this picker inserts references, and a
	// reference carries an identity (agentref.Search).
	require.Len(t, i.atMatches, 1)

	// The reference IS the identity: that is what the tool argument takes, and the scan reads back
	// exactly what the row inserts.
	assert.Equal(t, "@agent:cd726b446c34386e", i.atMatches[0].Ref)
	assert.Contains(t, i.atMatches[0].Label, "ugreen-nas", "the row says what the node is called")
	assert.Contains(t, i.atMatches[0].Label, "cd726b44", "the pinned identity, truncated for the row")
	assert.Contains(t, i.atMatches[0].Label, "可用")
	assert.Equal(t, "A Tachi node", i.atMatches[0].Note)

	// A query narrows it, and Tab finishes the reference with a space.
	i.textarea.SetValue("@agent:ugreen")
	i.updateCompletions()
	require.Len(t, i.atMatches, 1)
	i, _ = i.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	assert.Equal(t, "@agent:cd726b446c34386e ", i.textarea.Value())
}

// '#' is no longer a reference mark: it is ordinary text — no popup, nothing to expand. This is
// what keeps "#include", "#123" and a heading out of the way.
func TestHashIsPlainText(t *testing.T) {
	seedAtFileDir(t)
	i := NewInputArea(10, "", nil)
	i.SetAgentSource(staticAgentSource(agentref.Peer{Name: "nas", NodeID: "aa11bb22aa11bb22aa11bb22aa11bb22"}))

	for _, value := range []string{"#include", "#123", "#x:y", "C@agent:nas"} {
		i.textarea.SetValue(value)
		i.updateCompletions()
		assert.Nil(t, i.atMatches, "no popup over %q", value)
	}
}

// One message may hold several references — files and entities alike — and the popup follows the one the
// CARET is in — not "the reference", which stops being a thing the moment there are two.
func TestSeveralReferencesFollowTheCaret(t *testing.T) {
	seedAtFileDir(t)
	i := NewInputArea(10, "", nil)
	i.SetAgentSource(staticAgentSource(agentref.Peer{Name: "nas", NodeID: "aa11bb22aa11bb22aa11bb22aa11bb22"}))

	i.textarea.SetValue("@agent:nas 和 @readme")
	i.textarea.CursorEnd()
	i.updateCompletions()

	require.NotNil(t, i.atMatches)
	assert.Equal(t, "readme", i.atQuery, "the last reference is the one being edited")
	assert.Equal(t, byte('@'), i.atMark)
	assert.Contains(t, atLabels(i.atMatches), "readme.md")

	// And the row inserts into THAT reference, leaving the earlier one alone.
	i, _ = i.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	assert.Equal(t, "@agent:nas 和 @readme.md ", i.textarea.Value())
}

// A picker row's reference must be one the scan reads back: what the popup offers and what the
// backend routes are the same spelling, or the feature is a pair of near-misses.
func TestPickerRowsInsertSpellingTheScannerKnows(t *testing.T) {
	seedAtFileDir(t)
	i := NewInputArea(10, "", nil)
	i.SetAgentSource(staticAgentSource(agentref.Peer{Name: "nas", NodeID: "aa11bb22aa11bb22"}))

	i.textarea.SetValue("@")
	i.updateCompletions()
	var prefixRows int
	for _, m := range i.atMatches {
		if !m.Prefix {
			continue
		}
		prefixRows++
		require.NotEmpty(t, m.Ref)
		assert.Equal(t, byte('@'), m.Ref[0])
		ns, _ := atfile.QueryNamespace(strings.TrimPrefix(m.Ref, "@"))
		assert.NotEqual(t, atfile.NamespaceNone, ns,
			"%q opens the namespace it claims to, as the expansion scan reads it", m.Ref)
	}
	assert.Equal(t, 2, prefixRows, "@agent: and @session: rows")
}
