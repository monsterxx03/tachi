package main

// 电脑操作的审批：同一个待答表（d.asks）、同一张卡（agent:permission）、同一个
// AnswerPermission 绑定。不同的只有一处：「本会话都允许」在这里的意思是**这个软件**
// 本会话都允许，而不是把整个会话切到「无需审批」——所以这条回答由 gate 自己记
// （agent.AllowComputerAppForSession），这里不翻 AllowAllAsks、也不写 SkipApproval。

import (
	"context"
	"fmt"
	"time"

	"github.com/monsterxx03/tachi/agent"
	"github.com/monsterxx03/tachi/session"
)

// computerApprover builds the agent.ComputerApprover for one session's agent. `sm` is read
// at ask time (never captured) for the same reason permissionHandler does: compaction moves
// the conversation to a child session while the same agent keeps running, and a captured id
// would park the card on a conversation nobody is looking at.
//
// 电脑模式下默认进入「无需审批」（SkipApproval=true）：只要是交互式回合且处于电脑模式 +
// 无需审批，非红线软件直接放行（返回 AllowOnce，不写入永久白名单，用户手动切回需要审批后
// 会立即重新弹问）；红线软件与暂停态在到达这里之前已经被 gate 拦截，无人值守的定时任务也
// 过不了 askable(ctx) 和 isComputerModeSession。
func (d *desktopApp) computerApprover(sm *session.Manager) agent.ComputerApprover {
	return func(ctx context.Context, toolName, toolID, app, preview string) (agent.ComputerApproval, error) {
		id := ""
		if sm != nil {
			if cur := sm.Current(); cur != nil {
				id = cur.ID
			}
		}
		if askable(ctx) && d.isComputerModeSession(id) && d.skipApprovalFor(id) {
			return agent.ComputerAllowOnce, nil
		}
		return d.askComputerApp(ctx, id, toolName, toolID, app, preview)
	}
}

// askComputerApp parks the agent goroutine on a confirm card and turns the answer into a
// ComputerApproval. A cancelled context (Stop, the app going away) and an expired ask
// timeout both end the wait with a refusal, exactly like the Bash permission card.
func (d *desktopApp) askComputerApp(ctx context.Context, sessionID, toolName, toolID, app, preview string) (agent.ComputerApproval, error) {
	if !askable(ctx) {
		return agent.ComputerDeny, fmt.Errorf("approving computer use for %s needs an interactive confirmation card, but this run has no conversation turn to show one in; nothing was done (preview: %s)", app, preview)
	}
	answer := make(chan string, 1)
	d.registerAsk(&pendingAsk{
		kind:      askKindPermission,
		sessionID: sessionID,
		toolID:    toolID,
		toolName:  toolName,
		preview:   preview,
		answer:    answer,
	})
	defer d.dropAsk(sessionID, toolID)

	d.setSessionState(sessionID, AgentState{Status: StatusBusy, Label: "授权", Detail: "等待确认"})
	if d.hasUI() {
		d.emit("agent:permission", PermissionEvent{
			SessionID: sessionID,
			ToolID:    toolID,
			ToolName:  toolName,
			Kind:      permEventKind(toolName),
			Preview:   preview,
		})
	}
	d.notifyHost().notifyPermission(sessionID, app)

	var expired <-chan time.Time
	if d := agent.AskTimeoutFromCtx(ctx); d > 0 {
		timer := time.NewTimer(d)
		defer timer.Stop()
		expired = timer.C
	}
	select {
	case decision := <-answer:
		switch decision {
		case permAllowSession:
			return agent.ComputerAllowSession, nil
		case permDeny:
			return agent.ComputerDeny, nil
		default: // permAllowOnce
			return agent.ComputerAllowOnce, nil
		}
	case <-ctx.Done():
		return agent.ComputerDeny, ctx.Err()
	case <-expired:
		return agent.ComputerDeny, fmt.Errorf("approval did not arrive within %s — the user was not available, so %s was NOT operated",
			agent.AskTimeoutFromCtx(ctx), app)
	}
}
