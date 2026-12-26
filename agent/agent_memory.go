package agent

import (
	"context"
	"fmt"

	"github.com/monsterxx03/tachi/agent/memory"
	"github.com/monsterxx03/tachi/pkg/strutil"
)

// MutateMemory implements tools.MemoryRecorder. It immediately applies an add,
// update, or delete to profile.md or memories.json under the domain lock and
// marks the reminder dirty so the updated profile/catalog takes effect on the
// next turn.
func (a *AIAgent) MutateMemory(ctx context.Context, req memory.MutateRequest) (*memory.MutateResult, error) {
	if a.Config.Memory == nil || a.Config.Memory.Backend == nil {
		return nil, fmt.Errorf("memory backend not configured")
	}

	if a.Config.SessionManager != nil {
		if sess := a.Config.SessionManager.Current(); sess != nil && req.Source == "" {
			req.Source = "session:" + sess.ID
		}
	}

	timeout := a.Config.FullConfig.Memory.Timeout
	if timeout <= 0 {
		timeout = memory.DomainLockTimeout
	}
	opCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	res, err := a.Config.Memory.Backend.Mutate(opCtx, req)
	if err != nil {
		a.Config.Logger.Error(ctx, "RecordMemory: mutate failed", err)
		return nil, err
	}

	if a.memoryReminder != nil {
		a.memoryReminder.MarkDirty(a.sessionID())
	}

	a.Config.Logger.Info(ctx, "RecordMemory: mutated",
		"action", string(res.Action),
		"target", string(res.Target),
		"domain", res.Domain,
		"id", res.ID,
		"content", strutil.Truncate(req.Content, 60))
	return res, nil
}
