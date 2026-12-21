package browser

import (
	"context"
	"strings"
)

type scopeCtxKey struct{}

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

// WaitingNotice summarizes one conversation scope that currently needs user
// attention in the browser (human handoff or a blocking JS dialog).
type WaitingNotice struct {
	Scope  string `json:"scope"`
	Kind   string `json:"kind"` // handoff | dialog
	Prompt string `json:"prompt"`
}
