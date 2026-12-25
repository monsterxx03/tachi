package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/monsterxx03/tachi/agent/tools"
	"github.com/monsterxx03/tachi/computer"
	"github.com/monsterxx03/tachi/llm"
)

// 电脑操作的门禁：红线 → 暂停 → 本会话已允许这个软件 → 问人。
//
// 它不走 permissions.bash / permissions.files 那套规则：电脑操作的授权单位是「软件」，
// 不是命令的形状也不是路径。一次询问的三种回答（允许一次 / 本会话都允许这个软件 / 拒绝）
// 由 ComputerApprover 带来——desktop 把它接在已有的待答表与审批卡上。

// ComputerApproval is one answer a computer-use ask can come back with.
type ComputerApproval int

const (
	// ComputerAllowOnce 只放行这一次调用。
	ComputerAllowOnce ComputerApproval = iota
	// ComputerAllowSession 本会话都允许操作这个软件（gate 记下它，之后不再问）。
	ComputerAllowSession
	// ComputerDeny 拒绝这次调用（不取消这一轮）。
	ComputerDeny
)

// ComputerApprover asks a human whether this application may be operated.
//
// preview 是 agent 写好的卡片正文（桌面原样显示，跟 Bash 的 askPreview 同一条规矩），
// app 是 bundle id —— 会话级「允许操作这个软件」记的就是它。
type ComputerApprover func(ctx context.Context, toolName, toolID, app, preview string) (ComputerApproval, error)

func (p *PermissionState) computerAppAllowed(app string) bool {
	if p == nil || app == "" {
		return false
	}
	p.computerMu.Lock()
	defer p.computerMu.Unlock()
	return p.computerAllowed[app]
}

func (p *PermissionState) allowComputerApp(app string) {
	if p == nil || app == "" {
		return
	}
	p.computerMu.Lock()
	defer p.computerMu.Unlock()
	if p.computerAllowed == nil {
		p.computerAllowed = make(map[string]bool)
	}
	p.computerAllowed[app] = true
}

// resetComputerApps forgets every per-app approval of this session (ClearSession).
func (p *PermissionState) resetComputerApps() {
	if p == nil {
		return
	}
	p.computerMu.Lock()
	p.computerAllowed = nil
	p.computerMu.Unlock()
}

// checkComputerPermission decides whether one computer-use call may proceed.
//
// It runs before the tool (agent/tool_executor.go), in both the sequential and the parallel
// paths, so a refusal lands before the window is read and shows up as a tool result rather
// than an error thrown out of the turn — the model gets told what was blocked and carries on.
//
// ComputerListWindows is NOT gated here: listing what is on screen asks nothing (a red-line
// app's window is filtered out by the tool itself rather than refused here). Snapshot and Act
// both carry a window_id and are gated the same way.
func (a *AIAgent) checkComputerPermission(ctx context.Context, tc llm.ToolCall, ch chan<- AgentEvent) (tools.ToolResult, bool, error) {
	if tc.Function.Name != tools.ToolNameComputerSnapshot && tc.Function.Name != tools.ToolNameComputerAct {
		return tools.ToolResult{}, false, nil
	}
	// A call to a tool that is not visible in this run (neither registered nor attached as
	// a run-scoped Computer Mode extra) is not ours to ask about: the invoke below will
	// report 「unknown tool」. Asking a user to approve an app for a call that cannot run
	// would be a card with no consequence.
	if a.Config.ToolRegistry == nil || !a.resolve(ctx).visible(tc.Function.Name) {
		return tools.ToolResult{}, false, nil
	}
	var in struct {
		WindowID uint32 `json:"window_id"`
	}
	if err := json.Unmarshal([]byte(tc.Function.Arguments), &in); err != nil || in.WindowID == 0 {
		return tools.ToolResult{}, false, nil // 参数的错误由工具自己报
	}
	wins, err := computer.Windows()
	if err != nil {
		return tools.ToolResult{}, false, nil
	}
	var win *computer.Window
	for i := range wins {
		if wins[i].ID == in.WindowID {
			win = &wins[i]
			break
		}
	}
	if win == nil {
		return tools.ToolResult{}, false, nil // 不存在的窗口由工具报「找不到，重新列一遍」
	}
	return a.gateComputerWindow(ctx, tc, *win)
}

// gateComputerWindow is the decision itself, separated from the window lookup so tests can
// feed it a window without a real screen.
func (a *AIAgent) gateComputerWindow(ctx context.Context, tc llm.ToolCall, win computer.Window) (tools.ToolResult, bool, error) {
	var denyApps []string
	if a.Config.FullConfig != nil {
		denyApps = a.Config.FullConfig.Computer.DenyApps
	}

	// 1. 红线：不看模式、不看会话，永远拒绝。
	if pattern, denied := computer.Denied(denyApps, win.App, win.Bundle); denied {
		if a.Config.Logger != nil {
			a.Config.Logger.Info(ctx, "Agent: computer use blocked by red line",
				"app", win.App, "bundle", win.Bundle, "match", pattern)
		}
		return computerRefusal(fmt.Sprintf(
			"%s (%s) is on the computer-use red-line deny list (matched %s): this app can neither be operated nor screenshotted. "+
				"Only the user can change that list in config, so do not try another window or another way around it — "+
				"tell the user the app is blocked and carry on with the rest",
			win.App, win.Bundle, pattern)), true, nil
	}

	// 2. 暂停中 / 有待交出的纠正。
	//    - 常驻语音监听一开口按下的暂停（VoiceHoldPaused）：这条调用**等**它说完——是杂音就让
	//      按住松开、继续走后面的判定；是指令就把那句话作为「用户打断」交回给模型；是「停」就
	//      停在暂停里（等继续/纠正/停止，同一次进行中操作按下暂停时 WaitWhilePaused 的样子）。
	//    - 已经落下、还没被等走的纠正（PendingCorrection）：模型在流式输出时纠正就到了的那种，
	//      这条调用先把它拿走（WaitWhilePaused 立刻返回 *Correction），不照常执行。
	//    - 用户自己按的暂停：什么都不做，直到用户点「继续」。
	for st := computer.CurrentState(); st.Paused || computer.PendingCorrection(); st = computer.CurrentState() {
		if st.Paused && !computer.VoiceHoldPaused() {
			return computerRefusal(fmt.Sprintf(
				"computer use is paused by the user (%s) — nothing was done. Wait for the user to resume before trying again",
				st.PauseReason)), true, nil
		}
		err := computer.WaitWhilePaused(ctx)
		if err == nil {
			continue
		}
		var corr *computer.Correction
		if errors.As(err, &corr) {
			return tools.ToolResult{
				Status: tools.ToolResultSuccess,
				Output: fmt.Sprintf(
					"The user interrupted and said: %q. Nothing was done — stop and follow what the user said (take a fresh ComputerSnapshot before acting again).",
					corr.Text),
			}, true, nil
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return tools.ToolResult{}, false, err
		}
		return computerRefusal(fmt.Sprintf(
			"computer use is paused (%s) — nothing was done (%v)", st.PauseReason, err)), true, nil
	}

	// 「无需审批」（allowAllAsksEnabled）**不**参与：那个开关连无人值守的定时任务也会打开
	// （新建定时会话带 SkipApproval=true），走它放行就等于让人不在的定时任务在用户 Mac 上
	// 点击输入。这里只认「本会话允许过这个软件」和问人；没人可答（no-ask 的定时回合）时
	// 落到下面「没人可问」的拒绝。

	// 3. 本会话已经允许过这个软件。
	if a.PermState.computerAppAllowed(win.Bundle) {
		return tools.ToolResult{}, false, nil
	}

	// 4. 问人。只有「外部主体」（桌面端的审批卡）有人可以回答；其余入口（没有 approver
	// 的 TUI / channel / 子代理……）按没人可问拒绝——这些入口本来也不会注册这组工具，
	// 走到这里是兜底，不能让一个没有人回答的询问把这一轮挂死。
	approver := a.PermState.ComputerApprover
	if a.Config.PermissionMode != PermissionModeExternal || approver == nil {
		return computerRefusal(fmt.Sprintf(
			"Operating %s requires live user approval, but nobody can answer here (%s) — nothing was done. "+
				"Tell the user you were blocked and carry on with the rest", win.App, win.Bundle)), true, nil
	}

	preview := computerAskPreview(win)
	dec, err := approver(ctx, tc.Function.Name, tc.ID, win.Bundle, preview)
	if err != nil {
		return tools.ToolResult{Status: tools.ToolResultError, Err: err}, true, nil
	}
	switch dec {
	case ComputerAllowSession:
		a.PermState.allowComputerApp(win.Bundle)
		return tools.ToolResult{}, false, nil
	case ComputerAllowOnce:
		return tools.ToolResult{}, false, nil
	default:
		return computerRefusal(fmt.Sprintf(
			"The user denied this request to operate %s (%s); nothing was done. "+
				"Tell the user it was denied and carry on with the rest; do not send the same request for that window again",
			win.App, win.Bundle)), true, nil
	}
}

// AllowComputerAppForSession records 「本会话都允许操作这个软件」--- the same statement the
// gate writes when the approver answers ComputerAllowSession.
func (a *AIAgent) AllowComputerAppForSession(app string) { a.PermState.allowComputerApp(app) }

func computerRefusal(msg string) tools.ToolResult {
	return tools.ToolResult{Status: tools.ToolResultError, Err: fmt.Errorf("%s", msg)}
}

// computerAskPreview is the text the confirm card shows verbatim: the subject the user
// decides about — 「请求操作【某某软件】」 — then the facts that tell them which window.
func computerAskPreview(win computer.Window) string {
	window := win.Title
	if window == "" {
		window = "（无标题窗口）"
	}
	return fmt.Sprintf("请求操作【%s】\n\n应用：%s（%s）\n窗口：%s", win.App, win.App, win.Bundle, window)
}
