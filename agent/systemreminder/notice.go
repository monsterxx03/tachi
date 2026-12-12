package systemreminder

import (
	"context"
	"sync"
)

// maxNoticesPerConversation bounds what one conversation can accumulate. A note nobody reads
// (no turn follows) must not grow without end; the oldest goes first, because the newest news is
// what a turn most needs.
const maxNoticesPerConversation = 4

// NoticeBox carries one-shot notes for a conversation's NEXT turn: news that came from outside
// the conversation but is about it — a /commit that ran as a separate one-off task, for one.
//
// It is a queue, not state: Take removes what it returns, so a note is told exactly once (the
// same contract as tasks.Queue, for the same reason — two tellings are one too many). Notes are
// keyed by the logical conversation because one agent may host several (the TUI keeps one across
// sessions), and news about one must not turn up in another's turn.
//
// The zero value is usable.
type NoticeBox struct {
	mu      sync.Mutex
	pending map[string][]string
}

// Add appends one note for conversation. Empty notes are ignored, and so is a nil box: callers
// post news without a nil check at every site.
func (b *NoticeBox) Add(conversation, note string) {
	if b == nil || note == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.pending == nil {
		b.pending = make(map[string][]string)
	}
	notes := append(b.pending[conversation], note)
	if len(notes) > maxNoticesPerConversation {
		notes = notes[len(notes)-maxNoticesPerConversation:]
	}
	b.pending[conversation] = notes
}

// Take removes and returns the notes waiting for conversation, oldest first. Empty means there
// is nothing to say.
func (b *NoticeBox) Take(conversation string) []string {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	notes := b.pending[conversation]
	if len(notes) == 0 {
		return nil
	}
	delete(b.pending, conversation)
	return notes
}

// NoticeReminder injects what the box holds for this conversation (see NoticeBox).
//
// It stays silent inside a one-off run (rctx.IsOneOff): that run's prompt is a command's own
// template and its transcript is a sidecar file, so a note about the conversation would be spent
// on a reader that is not there — and, taking being destructive, lost for the turn that follows.
type NoticeReminder struct {
	Box *NoticeBox
}

func (r NoticeReminder) Generate(_ context.Context, rctx Context) []string {
	if rctx.IsOneOff || r.Box == nil {
		return nil
	}
	return r.Box.Take(rctx.LogicalConversation)
}
