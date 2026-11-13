package main

import (
	"testing"

	"github.com/monsterxx03/tachi/session"
)

// TestTailTurnRecords pins WHERE the reconciled segment starts: after the newest USER record.
//
// A steer is recorded as a user message of its own and splits the live turn into two cards, so
// taking the whole page would rebuild two cards' worth of parts into the newest one — the reader
// would watch the earlier half of the turn duplicate itself. What emitTurnRecords sends is exactly
// the card that just finished.
func TestTailTurnRecords(t *testing.T) {
	store, err := session.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}
	sm := session.NewManagerWithStore(store, nil)
	sess, err := sm.New("alpha", t.TempDir())
	if err != nil {
		t.Fatalf("new session: %v", err)
	}
	for _, m := range []*session.Message{
		{Type: session.MessageTypeUser, Content: "第一问"},
		{Type: session.MessageTypeAssistant, Content: "第一答"},
		{Type: session.MessageTypeUser, Content: "第二问"},
		{Type: session.MessageTypeToolCall, Name: "Bash", ToolCallID: "t1", Args: map[string]any{"command": "ls"}},
		{Type: session.MessageTypeToolResult, Name: "Bash", ToolCallID: "t1", Result: "a.txt"},
		{Type: session.MessageTypeAssistant, Content: "第二答"},
	} {
		if err := sm.AppendMessage(m); err != nil {
			t.Fatalf("AppendMessage: %v", err)
		}
	}

	d := newDesktopApp()
	raw, offset := d.tailTurnRecords(&sessionRun{sm: sm}, sess.ID)

	// The prompt itself is NOT part of the payload: the frontend drew that bubble already, and
	// buildTurns opens the assistant card from the first record it sees either way.
	if offset != 3 {
		t.Errorf("offset = %d, want 3 (the first record after the newest prompt)", offset)
	}
	roles := make([]session.MessageType, 0, len(raw))
	for _, m := range raw {
		roles = append(roles, m.Type)
	}
	want := []session.MessageType{
		session.MessageTypeToolCall,
		session.MessageTypeToolResult,
		session.MessageTypeAssistant,
	}
	if len(roles) != len(want) {
		t.Fatalf("records = %v, want %v", roles, want)
	}
	for i := range want {
		if roles[i] != want[i] {
			t.Fatalf("records = %v, want %v", roles, want)
		}
	}
}

// A turn that recorded nothing yet (an error before the first reply landed) must send NOTHING: the
// live card is the only account of that turn, and replacing its parts with an older turn's records
// would rewrite what the reader is looking at.
func TestTailTurnRecordsSendsNothingForAnEmptyTurn(t *testing.T) {
	store, err := session.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}
	sm := session.NewManagerWithStore(store, nil)
	sess, err := sm.New("alpha", t.TempDir())
	if err != nil {
		t.Fatalf("new session: %v", err)
	}
	for _, m := range []*session.Message{
		{Type: session.MessageTypeUser, Content: "上一问"},
		{Type: session.MessageTypeAssistant, Content: "上一答"},
		{Type: session.MessageTypeUser, Content: "这一问还没答"},
	} {
		if err := sm.AppendMessage(m); err != nil {
			t.Fatalf("AppendMessage: %v", err)
		}
	}

	d := newDesktopApp()
	if raw, _ := d.tailTurnRecords(&sessionRun{sm: sm}, sess.ID); len(raw) != 0 {
		t.Fatalf("got %d records for a turn with none of its own, want 0", len(raw))
	}
}
