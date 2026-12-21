package browser

import (
	"context"
	"strings"
)

type scopeCtxKey struct{}
type agentCtxKey struct{}

// WithScope binds ctx to a conversation/owner scope so browser operations
// (Open, Snapshot, Act, Wait, Tabs, Screenshot, etc.) only see and act on tabs
// owned by that scope. An empty scope targets the legacy unscoped/global view.
func WithScope(ctx context.Context, scope string) context.Context {
	scope = strings.TrimSpace(scope)
	if scope == "" {
		return ctx
	}
	return context.WithValue(ctx, scopeCtxKey{}, scope)
}

// ScopeFromContext extracts the browser scope attached via WithScope, or ""
// when none is set.
func ScopeFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	s, _ := ctx.Value(scopeCtxKey{}).(string)
	return s
}

// WithAgent marks ctx as an AI-driven browser tool call (as opposed to direct
// user interaction from the desktop browser panel). Only agent-tagged calls
// pause when the user activates manual takeover and emit visual action cues.
func WithAgent(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, agentCtxKey{}, true)
}

// IsAgentContext reports whether ctx came from an AI browser tool call.
func IsAgentContext(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, _ := ctx.Value(agentCtxKey{}).(bool)
	return v
}

// WaitingNotice summarizes one conversation scope that currently needs user
// attention in the browser (human handoff, user takeover, or a blocking JS dialog).
type WaitingNotice struct {
	Scope  string `json:"scope"`
	Kind   string `json:"kind"` // handoff | takeover | dialog
	Prompt string `json:"prompt"`
}
