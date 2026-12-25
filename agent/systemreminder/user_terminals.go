package systemreminder

import (
	"context"
	"fmt"
	"strings"
	"sync"
)

// UserTerminal is one user-opened auxiliary shell visible in the session's
// terminal panel.
type UserTerminal struct {
	Name       string
	Dir        string
	Command    string
	Foreground string
	Running    bool
	Privacy    bool
	EchoOff    bool
}

// UserTerminalProvider reports open user-opened auxiliary shells for a session.
type UserTerminalProvider interface {
	UserTerminals(sessionID string) []UserTerminal
}

// UserTerminalsReminder tells the model which user-opened auxiliary terminals
// are open in the current session, so when the user asks to check terminal
// output or errors, the model knows they exist and can read them via
// ReadTerminal (respecting privacy mode).
//
// Change-detected per session: stays silent across turns while the set of open
// terminals and their key status stay unchanged.
type UserTerminalsReminder struct {
	Provider UserTerminalProvider
	// EnabledCtx, when set, is checked with the turn's context so runs whose
	// toolView hides ReadTerminal (e.g. Computer Mode) stay silent without
	// disturbing remembered snapshots.
	EnabledCtx func(context.Context) bool

	mu   sync.Mutex
	last map[string]string
}

// Reset clears remembered terminal snapshots so a fresh or compacted session
// re-injects any currently open user terminals on its next turn.
func (r *UserTerminalsReminder) Reset() {
	r.mu.Lock()
	r.last = nil
	r.mu.Unlock()
}

func (r *UserTerminalsReminder) Generate(ctx context.Context, rctx Context) []string {
	if r.Provider == nil || rctx.IsOneOff || rctx.IsToolResult || rctx.SessionID == "" {
		return nil
	}
	if r.EnabledCtx != nil && !r.EnabledCtx(ctx) {
		return nil
	}

	terms := r.Provider.UserTerminals(rctx.SessionID)
	text := renderUserTerminals(terms)

	r.mu.Lock()
	defer r.mu.Unlock()
	if r.last == nil {
		r.last = make(map[string]string, 1)
	}
	if text == "" {
		delete(r.last, rctx.SessionID)
		return nil
	}
	if r.last[rctx.SessionID] == text {
		return nil
	}
	r.last[rctx.SessionID] = text
	return []string{text}
}

func renderUserTerminals(terms []UserTerminal) string {
	if len(terms) == 0 {
		return ""
	}

	var b strings.Builder
	b.WriteString("User-opened auxiliary terminals currently open in this session:")
	for _, t := range terms {
		fmt.Fprintf(&b, "\n- %q", t.Name)
		var meta []string
		if dir := strings.TrimSpace(t.Dir); dir != "" {
			meta = append(meta, "dir: "+dir)
		}
		fg := strings.TrimSpace(t.Foreground)
		cmd := strings.TrimSpace(t.Command)
		if fg != "" && fg != cmd {
			meta = append(meta, "running: "+fg)
		} else if !t.Running {
			meta = append(meta, "exited")
		}
		if t.Privacy {
			meta = append(meta, "privacy mode — output hidden")
		} else if t.EchoOff {
			meta = append(meta, "waiting for hidden/password input — output hidden")
		}
		if len(meta) > 0 {
			fmt.Fprintf(&b, " (%s)", strings.Join(meta, ", "))
		}
	}
	b.WriteString("\nUse ReadTerminal(name=...) to inspect a terminal's recent output (read-only; terminals in privacy mode or waiting for hidden input cannot be read).")
	return b.String()
}
