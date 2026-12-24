package tabref

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func tabsFixture() []Tab {
	return []Tab{
		{ID: "AAA111", Title: "应用日志", URL: "https://logs.example.com/app", Active: true},
		{ID: "BBB222", Title: "订单列表", URL: "https://shop.example.com/orders"},
		{ID: "CCC333", Title: "", URL: "https://blank.example.com/"},
	}
}

// An empty query is the picker's opening list: every open tab of the scope.
func TestSearchEmptyQueryListsEveryTab(t *testing.T) {
	s := New(tabsFixture)
	got := s.Search("", 0)
	assert.Len(t, got, 3)
	assert.Equal(t, "AAA111", got[0].ID)
	assert.True(t, got[0].Active)
}

// A query matches the title, the URL or the id — the three things a row shows or carries.
func TestSearchMatchesTitleURLAndID(t *testing.T) {
	s := New(tabsFixture)
	for _, tc := range []struct {
		name  string
		query string
		want  string
	}{
		{"title", "订单", "BBB222"},
		{"url", "logs.example", "AAA111"},
		{"id", "CCC", "CCC333"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := s.Search(tc.query, 10)
			if assert.NotEmpty(t, got) {
				assert.Equal(t, tc.want, got[0].ID)
			}
		})
	}
	assert.Empty(t, s.Search("no-such-tab", 10))
}

func TestSearchRespectsLimit(t *testing.T) {
	s := New(tabsFixture)
	assert.Len(t, s.Search("", 1), 1)
	assert.Len(t, s.Search("", 2), 2)
}

// Resolve takes the full id the picker inserts, or an unambiguous prefix; an
// ambiguous prefix resolves to nothing rather than a guess, and a closed tab
// (not in the list any more) resolves to nothing so the reference stays verbatim.
func TestResolveByIDOrUniquePrefix(t *testing.T) {
	s := New(func() []Tab {
		return append(tabsFixture(),
			Tab{ID: "CCC444", Title: "另一个", URL: "https://other.example.com/"})
	})
	got, ok := s.Resolve("BBB222")
	assert.True(t, ok)
	assert.Equal(t, "订单列表", got.Title)
	assert.Equal(t, "https://shop.example.com/orders", got.URL)

	got, ok = s.Resolve("BBB")
	assert.True(t, ok)
	assert.Equal(t, "BBB222", got.ID)

	_, ok = s.Resolve("CCC") // CCC333 and CCC444 both match
	assert.False(t, ok)

	_, ok = s.Resolve("closed")
	assert.False(t, ok)
	_, ok = s.Resolve("")
	assert.False(t, ok)

	var nilSource *Source
	_, ok = nilSource.Resolve("AAA")
	assert.False(t, ok)
	assert.Nil(t, nilSource.Search("", 0))
}

// The list is read per call: a tab opened or closed after the picker opened is
// reflected on the next search/resolve, not pinned at construction.
func TestSourceReadsTheListPerCall(t *testing.T) {
	current := []Tab{{ID: "OLD", Title: "旧标签", URL: "https://old.example.com/"}}
	s := New(func() []Tab { return current })

	got, ok := s.Resolve("OLD")
	assert.True(t, ok)
	assert.Equal(t, "旧标签", got.Title)

	current = []Tab{{ID: "NEW", Title: "新标签", URL: "https://new.example.com/"}}
	_, ok = s.Resolve("OLD")
	assert.False(t, ok)
	got, ok = s.Resolve("NEW")
	assert.True(t, ok)
	assert.Equal(t, "新标签", got.Title)
}
