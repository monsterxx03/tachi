package agent

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/monsterxx03/tachi/agent/hooks"
	"github.com/monsterxx03/tachi/agent/permission"
	"github.com/monsterxx03/tachi/agent/permission/jevfiles"
	"github.com/monsterxx03/tachi/agent/tools"
	"github.com/monsterxx03/tachi/llm"
)

// Asking the human at the console is one shape, and it is written here once.
//
// Every gate that can interrupt a turn needs the same three steps: fire the
// permission-request hook, hand the frontend a confirmation card carrying the
// AGENT-rendered preview, and park until the answer arrives or the turn is
// cancelled. Three gates do it (the bash ask, the MCP search cost card, the file
// tools' judgment ask) and they must not drift: the TUI and the desktop both key
// their chrome off this event pair, and a card that skipped the hook would leave
// the transcript without the permission event the other one has.
//
// What it deliberately does NOT do is decide what an answer MEANS. Whether a
// refusal aborts the turn (the bash ask) or merely refuses this call (the file
// tools'), and which session-wide switch an 「本会话全部允许」 flips, stay with each
// gate — that is where those differences belong, and a helper that guessed one
// would silently give the others its own semantics.
//
// NOTE for parallel callers: the answer channel is per AGENT and holds one
// answer, so a gate that can run inside a parallel group must serialize its park
// (PermissionState.askMu) — two cards waiting at once would race for a single
// keystroke.
func (a *AIAgent) askFrontend(ctx context.Context, tc llm.ToolCall, preview string, ch chan<- AgentEvent) (ConfirmResponse, error) {
	a.dispatchEvent(ctx, hooks.EventPermissionRequest, hooks.Payload{
		ToolName: tc.Function.Name,
		ToolID:   tc.ID,
		ToolArgs: tc.Function.Arguments,
	})
	ch <- AgentEvent{
		Type:     AgentEventToolConfirmation,
		ToolName: tc.Function.Name,
		ToolID:   tc.ID,
		ToolArgs: tc.Function.Arguments,
		ToolDiff: preview,
	}

	// A run woken by a finished task may have nobody at the terminal. The bound
	// lives on the RUN (agent.WithAskTimeout); without one this waits for the user,
	// which is right for a turn they just sent.
	var expired <-chan time.Time
	if d := AskTimeoutFromCtx(ctx); d > 0 {
		timer := time.NewTimer(d)
		defer timer.Stop()
		expired = timer.C
	}
	select {
	case resp := <-a.Channels.ConfirmResp:
		return resp, nil
	case <-ctx.Done():
		return ConfirmDeny, ctx.Err()
	case <-expired:
		return ConfirmDeny, fmt.Errorf("approval did not arrive within %s — the user was not available, "+
			"so the action was NOT performed. Say what was blocked and carry on without it, or put the "+
			"question in your reply", AskTimeoutFromCtx(ctx))
	}
}

var errAskUserTimeout = errors.New("ask user timed out")

// askUserFrontend emits AgentEventAskUser and blocks until the interactive
// frontend supplies answers on AskUserResp, the run is cancelled, or the
// per-run ask timeout expires.
func (a *AIAgent) askUserFrontend(ctx context.Context, toolID, toolArgs string, questions []tools.Question, ch chan<- AgentEvent) (tools.AskUserResult, error) {
	a.dispatchEvent(ctx, hooks.EventAskUserQuestion, hooks.Payload{
		ToolName: tools.ToolNameAskUser,
		ToolID:   toolID,
	})
	select {
	case ch <- AgentEvent{
		Type:      AgentEventAskUser,
		ToolName:  tools.ToolNameAskUser,
		ToolID:    toolID,
		ToolArgs:  toolArgs,
		Questions: questions,
	}:
	case <-ctx.Done():
		return tools.AskUserResult{}, ctx.Err()
	}

	// The wait is bounded when the RUN says so (a turn woken by a finished
	// task: the user may be asleep). Without a bound this blocks forever,
	// which is right for a turn the user just sent.
	var askDeadline <-chan time.Time
	if d := AskTimeoutFromCtx(ctx); d > 0 {
		timer := time.NewTimer(d)
		defer timer.Stop()
		askDeadline = timer.C
	}
	select {
	case resp := <-a.Channels.AskUserResp:
		a.dispatchEvent(ctx, hooks.EventAskUserResponse, hooks.Payload{
			ToolName: tools.ToolNameAskUser,
			ToolID:   toolID,
		})
		return resp, nil
	case <-ctx.Done():
		return tools.AskUserResult{}, ctx.Err()
	case <-askDeadline:
		return tools.AskUserResult{}, fmt.Errorf("%w: AskUserQuestion got no answer within %s — the user was not available. "+
			"Put the question in your reply and finish instead of waiting",
			errAskUserTimeout, AskTimeoutFromCtx(ctx))
	}
}

// fileToolNames maps a tool call's name onto the two things the file gate needs:
// the policy's tool identifier (which rule set applies) and the judgment's Tool
// (which tool the question is asked about). Read-like tools (Grep, Glob,
// SendFile) share the FileToolRead policy so files.read.deny/ask cannot be
// bypassed by reading or exfiltrating denied paths through them.
func fileToolNames(name string) (permission.FileTool, jevfiles.Tool, bool) {
	switch name {
	case tools.ToolNameRead, tools.ToolNameGrep, tools.ToolNameGlob, tools.ToolNameSendFile:
		return permission.FileToolRead, jevfiles.ToolRead, true
	case tools.ToolNameWrite:
		return permission.FileToolWrite, jevfiles.ToolWrite, true
	case tools.ToolNameEdit:
		return permission.FileToolEdit, jevfiles.ToolEdit, true
	}
	return 0, "", false
}
