package agent

import (
	"testing"

	"github.com/monsterxx03/tachi/session"
)

func TestLocalSessionSearcherExcludesCurrentConversation(t *testing.T) {
	store, err := session.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}
	sm := session.NewManagerWithStore(store, nil)

	cur, err := sm.New("alpha", t.TempDir())
	if err != nil {
		t.Fatalf("new current session: %v", err)
	}
	other, err := sm.New("alpha", t.TempDir())
	if err != nil {
		t.Fatalf("new other session: %v", err)
	}
	sm.SetCurrent(cur)

	p := &localSessionSearcher{manager: sm}
	got, err := p.SearchSessions(t.Context(), "", 0, 3)
	if err != nil {
		t.Fatalf("SearchSessions: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("expected only the non-current session, got %d", len(got))
	}
	if got[0].SessionID != other.ID {
		t.Fatalf("got session %q, want %q", got[0].SessionID, other.ID)
	}
}
