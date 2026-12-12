package agent

import "context"

// oneOffMarkKey marks the context of a run that is NOT part of the conversation: a one-off
// command run (/commit, /review, dream, titling), whose prompt is its own template and whose
// transcript is a sidecar file.
//
// It rides on the context because that is what makes it per-run: the same agent may run a
// conversation turn and a one-off run at overlapping times, so a field on the agent would
// describe the wrong run. Same shape, and the same reason, as withToolView.
type oneOffMarkKey struct{}

// withOneOff marks ctx as a one-off run's context.
func withOneOff(ctx context.Context) context.Context {
	return context.WithValue(ctx, oneOffMarkKey{}, true)
}

// isOneOff reports whether ctx belongs to a one-off run.
func isOneOff(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	marked, _ := ctx.Value(oneOffMarkKey{}).(bool)
	return marked
}
