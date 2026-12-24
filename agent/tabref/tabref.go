// Package tabref resolves @tab: references and backs the browser-tab picker:
// "which tab is this" is answered from the built-in browser's own tab list for
// the conversation's scope, never from a second copy of it.
//
// A tab is a POINTER, not content, exactly like @session: and @agent: — a row carries its
// title and URL (what a reader picks it by), and the model reads or drives the
// page itself with the browser tools (BrowserTabs / BrowserSnapshot / BrowserAct).
// A tab that has closed by the time a message is sent does not resolve, and its
// reference stays verbatim.
package tabref

import (
	"slices"
	"strings"

	"github.com/monsterxx03/tachi/agent/atfile"
	"github.com/monsterxx03/tachi/pkg/strutil"
)

// DefaultLimit caps how many rows a search returns when the caller names no
// limit, matching the other reference pickers.
const DefaultLimit = 20

// Tab is one open tab of the built-in browser, as much as a reference needs.
type Tab struct {
	ID     string
	Title  string
	URL    string
	Active bool
}

// Source resolves and searches one conversation scope's browser tabs.
type Source struct {
	list func() []Tab
}

// New returns a Source over the tabs list returns. The caller binds the list to
// ONE conversation's browser scope (browser.Manager.StateForScope); a nil list
// means the namespace offers nothing.
func New(list func() []Tab) *Source { return &Source{list: list} }

// Search ranks the tabs whose title, URL or id matches query — an empty query
// keeps every tab (the picker's opening list). The limit is applied after ranking.
func (s *Source) Search(query string, limit int) []atfile.TabTarget {
	if s == nil || s.list == nil {
		return nil
	}
	tabs := s.list()
	type scored struct {
		target atfile.TabTarget
		score  int
	}
	ranked := make([]scored, 0, len(tabs))
	for _, tab := range tabs {
		score, ok := matchScore(query, tab)
		if !ok {
			continue
		}
		ranked = append(ranked, scored{target: targetOf(tab), score: score})
	}
	slices.SortStableFunc(ranked, func(a, b scored) int {
		return b.score - a.score
	})
	if limit <= 0 {
		limit = DefaultLimit
	}
	if len(ranked) > limit {
		ranked = ranked[:limit]
	}
	out := make([]atfile.TabTarget, len(ranked))
	for i, r := range ranked {
		out[i] = r.target
	}
	return out
}

// Resolve accepts a full tab id or an unambiguous prefix of one — the picker
// inserts the whole id, and a prefix is what someone retyping part of one from a
// transcript has. An ambiguous prefix resolves to nothing rather than a guess.
func (s *Source) Resolve(ref string) (atfile.TabTarget, bool) {
	if s == nil || s.list == nil {
		return atfile.TabTarget{}, false
	}
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return atfile.TabTarget{}, false
	}
	var matched *Tab
	for _, tab := range s.list() {
		if tab.ID == ref {
			return targetOf(tab), true
		}
		if !strings.HasPrefix(tab.ID, ref) {
			continue
		}
		if matched != nil {
			return atfile.TabTarget{}, false // ambiguous
		}
		copied := tab
		matched = &copied
	}
	if matched == nil {
		return atfile.TabTarget{}, false
	}
	return targetOf(*matched), true
}

func targetOf(tab Tab) atfile.TabTarget {
	return atfile.TabTarget{ID: tab.ID, Title: tab.Title, URL: tab.URL, Active: tab.Active}
}

func matchScore(query string, tab Tab) (int, bool) {
	if strings.TrimSpace(query) == "" {
		return 0, true
	}
	best, ok := strutil.FuzzyScore(query, tab.Title)
	for _, candidate := range []string{tab.URL, tab.ID} {
		if candidate == "" {
			continue
		}
		if score, hit := strutil.FuzzyScore(query, candidate); hit && (!ok || score > best) {
			best, ok = score, true
		}
	}
	return best, ok
}
