package main

import (
	"strings"
	"testing"
)

// /btw is offered to the composer's palette, and its refusal path never pretends a turn
// started: no session means no note, and the answer says so.
func TestBtwIsOfferedAndRefusesWithoutASession(t *testing.T) {
	svc := &AgentService{desk: newDesktopApp()}

	seen := false
	for _, c := range svc.ListCommands() {
		if c.Name == commandBtw {
			seen = true
		}
	}
	if !seen {
		t.Fatal("/btw is missing from ListCommands() — the palette would never offer it")
	}

	for _, in := range []string{"/btw", "/btw   这个函数为什么这么写"} {
		if got := svc.RunCommand(in); !strings.Contains(got, "没有活跃会话") {
			t.Errorf("RunCommand(%q) = %q, want a no-session refusal", in, got)
		}
	}
}

// The parse is the desktop composer's own, so the question travels as one argument — the note
// reads it verbatim, spaces and all.
func TestParseBtwKeepsTheWholeQuestion(t *testing.T) {
	name, args, refusal := parseCommand("/btw  why does  this fail? ")
	if refusal != "" {
		t.Fatalf("parseCommand refused: %q", refusal)
	}
	if name != commandBtw {
		t.Fatalf("name = %q, want %q", name, commandBtw)
	}
	if args != "why does  this fail?" {
		t.Errorf("args = %q, want the question verbatim", args)
	}
}

// A note is not a turn: abandoning one that never started (or already finished) is a no-op,
// and it must not disturb the run map.
func TestCancelBtwIsSafeWithoutANote(t *testing.T) {
	d := newDesktopApp()
	d.cancelBtw("no-such-session")
	if len(d.btwRuns) != 0 {
		t.Errorf("btwRuns = %v, want empty", d.btwRuns)
	}
}
