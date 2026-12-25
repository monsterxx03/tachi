package computer

import (
	"context"
	"errors"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/monsterxx03/tachi/pkg/logger"
)

// State 是电脑操作此刻在做什么——给画它的人（桌面的状态浮条）看的那一份。
type State struct {
	Mode        bool   // 电脑模式已开启（浮条常驻待命，直到退出或切换会话）
	Active      bool   // 一条 ComputerAct 的动作序列正在跑
	Lingering   bool   // 最近有电脑工具活动、还在余辉期（浮条与避让保持，不随单次调用闪）
	App         string // 正在（或刚才）操作的应用名
	Action      string // 当前这一步的短句（中文，给人看）
	Paused      bool   // 被用户停住了，序列在等：继续或停止
	Handoff     bool   // 暂停是「交给你接管」（登录/密码/验证码/意外弹窗），不是用户动了键鼠
	PauseReason string // 为什么暂停（浮条上显示）
	Window      Window // 目标窗口（边框给主窗口避让用）
}

// ErrStopped is what a paused or running sequence gets when the user stops it.
var ErrStopped = errors.New("computer use was stopped by the user")

// Correction is what WaitWhilePaused returns when the user interrupted with a sentence
// (the 「插一句话纠正」 gesture in the status bar): the sequence stops there and the text
// is for the model to act on.
type Correction struct{ Text string }

func (c *Correction) Error() string { return "user interrupted: " + c.Text }

// 一处状态，两个读者：动作序列（WaitWhilePaused）和浮条（观察者）。所有改动都从这里过。
var ctl = struct {
	mu              sync.Mutex
	st              State
	stopped         bool
	correction      string // 「插一句话纠正」：非空时 WaitWhilePaused 把它带走并停下序列
	relocatedNotice string // 切后台并把窗口搬到虚拟屏后的提示：下一次 Snapshot 会清掉，否则下一次 Act 带走
	// voiceHold 是「暂停是听到你开口才按的」（PauseForVoice）：说完是咳嗽/杂音就自动松开
	// （ResumeVoicePause），听到的是「停」就转成普通暂停（ConfirmVoicePause）。
	voiceHold bool
	changed   chan struct{} // 关掉它叫醒所有等着的 WaitWhilePaused
	observer  func(State)
	lingerGen uint64 // 每次活动 +1；旧计时器到期看到代次不对就什么都不做
}{
	changed: make(chan struct{}),
}

// bgMode 是进程级的后台模式实时开关（0 = 未接管，退回工具自带的静态开关；1 = 关；2 = 开）。
// 桌面端启动与改设置时同步它，浮条一键「切后台」也在同一刻置位并立刻停掉键鼠监听——
// 不必等本轮对话结束后才延迟 ReloadTools。
var bgMode atomic.Int32

// SetBackgroundMode updates the process-wide background-only switch immediately.
// Turning it on stops the foreground user-activity watcher at once so the user's own mouse
// movement does not keep pausing the sequence after switching to background mode.
func SetBackgroundMode(on bool) {
	if on {
		bgMode.Store(2)
		stopActivityWatch()
		return
	}
	bgMode.Store(1)
}

// LiveBackgroundMode reports whether background-only mode is on right now. When the host has
// never called SetBackgroundMode (e.g. isolated tool tests), it falls back to the tool's own
// static BackgroundOnly flag.
func LiveBackgroundMode(fallback bool) bool {
	switch bgMode.Load() {
	case 1:
		return false
	case 2:
		return true
	default:
		return fallback
	}
}

// activityLinger 是最后一次电脑工具活动之后，浮条与桌面主窗口避让再保持多久。
// 它不是装饰：模型做完一个动作还要想一轮、截一次图才会再调下一个工具，这段间隔
// 通常 1–5 秒——没有余辉的话，浮条和「最小化/还原」就会按调用一次一闪。
const activityLinger = 8 * time.Second

// touchLingerLocked 续上余辉计时器（调用方持锁）。
func touchLingerLocked() {
	ctl.lingerGen++
	gen := ctl.lingerGen
	time.AfterFunc(activityLinger, func() { expireLinger(gen) })
}

func expireLinger(gen uint64) {
	ctl.mu.Lock()
	if ctl.lingerGen != gen || ctl.st.Active || ctl.st.Paused || !ctl.st.Lingering {
		ctl.mu.Unlock()
		return
	}
	ctl.st.Lingering = false
	ctl.st.App = ""
	ctl.st.Window = Window{}
	ctl.relocatedNotice = ""
	broadcastLocked()
	st, obs := ctl.st, ctl.observer
	ctl.mu.Unlock()
	if obs != nil {
		obs(st)
	}
	// 活跃期结束：虚拟桌面上没窗口、也没人围观时就把那块屏收掉（共享屏，有窗口时留着）。
	CloseVirtualDisplayIfIdle()
}

// SetBeginHook installs a callback run synchronously at the start of every operation / handoff,
// before the first action. The desktop uses it to move its own main window out of the way:
// the observer is pumped on another goroutine, so without a synchronous hook the first click
// could still find the Tachi window sitting on the point ("covered by Tachi") — that happened
// in a real Numbers trace when the linger had just restored the window.
func SetBeginHook(fn func(Window)) {
	beginHook.mu.Lock()
	beginHook.fn = fn
	beginHook.mu.Unlock()
}

var beginHook struct {
	mu sync.Mutex
	fn func(Window)
}

func runBeginHook(win Window) {
	beginHook.mu.Lock()
	fn := beginHook.fn
	beginHook.mu.Unlock()
	if fn != nil {
		fn(win)
	}
}

// Touch marks computer-use activity on a window: the status bar and the desktop's window
// avoidance stay up across tool calls instead of flickering once per action.
//
// win == nil means 「no particular window」（ComputerListWindows）—— it only extends a strip
// that is already up. win != nil（ComputerSnapshot）also updates which app is being shown.
func Touch(win *Window) {
	ctl.mu.Lock()
	if win == nil && !ctl.st.Lingering && !ctl.st.Active {
		ctl.mu.Unlock()
		return
	}
	changed := false
	if win != nil {
		if ctl.st.App != win.App || ctl.st.Window != *win {
			changed = true
		}
		ctl.st.App = win.App
		ctl.st.Window = *win
		// 模型已经重新读了窗口（ComputerSnapshot），拿到了搬运后的新坐标，搬运提示不必再打断后续动作。
		ctl.relocatedNotice = ""
	}
	if !ctl.st.Active && !ctl.st.Lingering {
		ctl.st.Lingering = true
		changed = true
	}
	touchLingerLocked()
	st, obs := ctl.st, ctl.observer
	ctl.mu.Unlock()
	if changed && obs != nil {
		obs(st)
	}
}

func broadcastLocked() {
	close(ctl.changed)
	ctl.changed = make(chan struct{})
}

// SetObserver installs the one callback told about every state change. The desktop's
// status bar installs it once at startup; nil (the default) is fine everywhere else.
func SetObserver(fn func(State)) {
	ctl.mu.Lock()
	ctl.observer = fn
	ctl.mu.Unlock()
}

// SetMode turns Computer Mode on or off. When on, the floating status bar stays visible at
// the bottom of the screen in standby even between operations. Turning it off also stops any
// active or lingering operation.
func SetMode(on bool) {
	ctl.mu.Lock()
	if ctl.st.Mode == on && (on || (!ctl.st.Active && !ctl.st.Lingering)) {
		ctl.mu.Unlock()
		return
	}
	ctl.st.Mode = on
	if !on {
		if ctl.st.Active {
			ctl.stopped = true
		} else {
			ctl.stopped = false
			ctl.st.Lingering = false
			ctl.st.App = ""
			ctl.st.Window = Window{}
			ctl.lingerGen++
		}
		ctl.st.Paused = false
		ctl.st.Handoff = false
		ctl.st.PauseReason = ""
		ctl.correction = ""
		ctl.relocatedNotice = ""
		ctl.voiceHold = false
		broadcastLocked()
	}
	st, obs := ctl.st, ctl.observer
	ctl.mu.Unlock()
	if !on {
		stopActivityWatch()
	}
	if obs != nil {
		obs(st)
	}
}

// ClearPendingStop clears any stop / pause / correction latched during the lingering gap
// between operations (when no operation is currently active). Call this when a new user
// turn begins so stopping the previous turn never spills into and aborts the new turn's
// first computer action.
func ClearPendingStop() {
	ctl.mu.Lock()
	if ctl.st.Active {
		ctl.mu.Unlock()
		return
	}
	changed := ctl.stopped || ctl.correction != "" || ctl.st.Paused || ctl.st.Handoff || ctl.st.PauseReason != ""
	ctl.stopped = false
	ctl.correction = ""
	ctl.st.Paused = false
	ctl.st.Handoff = false
	ctl.st.PauseReason = ""
	ctl.voiceHold = false
	var st State
	var obs func(State)
	if changed {
		broadcastLocked()
		st, obs = ctl.st, ctl.observer
	}
	ctl.mu.Unlock()
	if changed && obs != nil {
		obs(st)
	}
}

// CurrentState returns a copy of the state right now.
func CurrentState() State {
	ctl.mu.Lock()
	defer ctl.mu.Unlock()
	return ctl.st
}

// BeginOperation claims the single computer-use lease for one ComputerAct sequence on win.
// It returns false when another sequence is already running — one operation at a time for the
// whole process (two sessions interleaving would otherwise clear each other's state, hide the
// bar, turn off the activity watcher and make Stop a no-op while clicks are still going out).
// On success State stops being zero (the bar appears on that).
//
// watchUserInput controls the activity watcher (moving the mouse / pressing a key pauses the
// sequence): true for normal operations, false for background-only ones
// (computer.background_only) — those use only background paths (AX press, post-to-pid text,
// AX value set, `open -g`) that never bring the app to the front or touch the real pointer,
// so the user going about their own work is not a conflict and must not pause it.
//
// A pause / stop / correction pressed in the lingering gap between two tool calls (Pause,
// Stop and Correct work while Lingering too) is carried into this sequence, so it takes
// effect at the first step.
func BeginOperation(win Window, watchUserInput bool) bool {
	ctl.mu.Lock()
	if ctl.st.Active {
		ctl.mu.Unlock()
		return false
	}
	mode := ctl.st.Mode
	paused, reason := ctl.st.Paused, ctl.st.PauseReason
	stopped, correction, relocated := ctl.stopped, ctl.correction, ctl.relocatedNotice
	ctl.st = State{Mode: mode, Active: true, Lingering: true, App: win.App, Window: win}
	if paused {
		ctl.st.Paused = true
		ctl.st.PauseReason = reason
	}
	ctl.stopped = stopped
	ctl.correction = correction
	ctl.relocatedNotice = relocated
	touchLingerLocked()
	broadcastLocked()
	st, obs := ctl.st, ctl.observer
	ctl.mu.Unlock()
	runBeginHook(win)
	if watchUserInput {
		startActivityWatch()
	}
	if obs != nil {
		obs(st)
	}
	return true
}

// SetAction says what step the sequence is on now (a short phrase for the bar).
func SetAction(text string) {
	ctl.mu.Lock()
	if !ctl.st.Active || ctl.st.Action == text {
		ctl.mu.Unlock()
		return
	}
	ctl.st.Action = text
	st, obs := ctl.st, ctl.observer
	ctl.mu.Unlock()
	if obs != nil {
		obs(st)
	}
}

// BeginHandoff enters the handoff state: the sequence has reached something only the user
// can do (login, password, verification code, payment confirmation, an unexpected dialog).
// Active+paused with prompt as the reason; the bar shows it and waits for 继续 / 停止 — and
// the activity watcher is not started (the user is about to move the mouse on purpose).
func BeginHandoff(win Window, prompt string) bool {
	ctl.mu.Lock()
	if ctl.st.Active {
		ctl.mu.Unlock()
		return false
	}
	mode := ctl.st.Mode
	ctl.st = State{Mode: mode, Active: true, Lingering: true, App: win.App, Window: win, Paused: true, Handoff: true, PauseReason: prompt}
	ctl.stopped = false
	ctl.correction = ""
	touchLingerLocked()
	broadcastLocked()
	st, obs := ctl.st, ctl.observer
	ctl.mu.Unlock()
	runBeginHook(win)
	if obs != nil {
		obs(st)
	}
	return true
}

// EndOperation ends the sequence: the activity watcher stops, the paused/stopped latches are
// cleared (a stop ends THIS sequence, not the capability), and the strip enters its linger
// period — it stays (with the app name, no action text) until activityLinger passes without
// another computer tool call, so consecutive calls are one continuous strip.
func EndOperation() {
	stopActivityWatch()
	ctl.mu.Lock()
	ctl.st.Active = false
	ctl.st.Paused = false
	ctl.st.Handoff = false
	ctl.st.PauseReason = ""
	ctl.st.Action = ""
	ctl.stopped = false
	ctl.correction = ""
	ctl.voiceHold = false
	ctl.st.Lingering = true
	touchLingerLocked()
	broadcastLocked()
	st, obs := ctl.st, ctl.observer
	ctl.mu.Unlock()
	if obs != nil {
		obs(st)
	}
}

// Pause parks the running sequence until Resume or Stop. reason is shown to the user.
// It also works in the lingering gap between two tool calls (the model is thinking or taking
// a snapshot): the pause is carried into the next BeginOperation, which then waits at its
// first step. A no-op when nothing is running or lingering (the hotkey pressed at rest does
// nothing).
func Pause(reason string) {
	ctl.mu.Lock()
	if ctl.st.Paused || (!ctl.st.Active && !ctl.st.Lingering) {
		ctl.mu.Unlock()
		return
	}
	ctl.voiceHold = false
	ctl.st.Paused = true
	ctl.st.PauseReason = reason
	broadcastLocked()
	st, obs := ctl.st, ctl.observer
	ctl.mu.Unlock()
	if obs != nil {
		obs(st)
	}
}

// PauseForVoice 在常驻监听刚检测到人声时就按暂停——不等整句识别完：
// 「它正在点鼠标、你一开口它就先停住」是语音打断的样子。
//
// 只在真的在跑（Active）或者余辉里（Lingering，模型两串动作之间）生效。
// 已经暂停（用户按的暂停 / 接管 / 上一次语音）时不接管那个暂停，返回 false：
// 调用方据此知道这次「按住」是自己的，说完是杂音只松开自己按的那次。
func PauseForVoice() bool {
	ctl.mu.Lock()
	if ctl.st.Paused || ctl.stopped || (!ctl.st.Active && !ctl.st.Lingering) {
		ctl.mu.Unlock()
		return false
	}
	ctl.st.Paused = true
	ctl.st.PauseReason = "听到你说话，先停一下"
	ctl.voiceHold = true
	broadcastLocked()
	st, obs := ctl.st, ctl.observer
	ctl.mu.Unlock()
	if obs != nil {
		obs(st)
	}
	return true
}

// VoiceHoldPaused 报告当前的暂停是不是常驻语音监听一开口按下的那次（PauseForVoice）。
//
// gate 用它区分两种暂停：「用户自己按的暂停」新调用直接拒绝；「语音按住」那条调用该等一下——
// 说完是杂音就放行、是指令就把那句话作为纠正交回给模型（WaitWhilePaused 返回 *Correction）。
func VoiceHoldPaused() bool {
	ctl.mu.Lock()
	defer ctl.mu.Unlock()
	return ctl.voiceHold && ctl.st.Paused
}

// PendingCorrection 报告有没有一条已经落下、还没被交给模型的纠正（语音插话或「纠正」）。
//
// gate 在放行一条电脑工具调用之前看它：模型可能正在流式输出时纠正就到了（没人在
// WaitWhilePaused 上等），下一条调用该先把这句话拿走，而不是照常执行。ComputerSnapshot
// 本身不走 WaitWhilePaused，它是靠这里接上的。
func PendingCorrection() bool {
	ctl.mu.Lock()
	defer ctl.mu.Unlock()
	return ctl.correction != ""
}

// TakePendingCorrection removes and returns a correction that no WaitWhilePaused picked up
// (e.g. a voice or bar interruption that arrived while the model was streaming its final
// answer, so the turn ended without another computer tool call to consume it).
// Returns "" when an operation is still active or when there is no pending correction.
func TakePendingCorrection() string {
	ctl.mu.Lock()
	defer ctl.mu.Unlock()
	if ctl.st.Active || ctl.correction == "" {
		return ""
	}
	text := ctl.correction
	ctl.correction = ""
	return text
}

// ResumeVoicePause 松开 PauseForVoice 按下的暂停（说出来的只是咳嗽/杂音/没认出来）。
// 不是语音按的暂停（用户自己按的）一律不动。
func ResumeVoicePause() {
	ctl.mu.Lock()
	if !ctl.voiceHold {
		ctl.mu.Unlock()
		return
	}
	ctl.voiceHold = false
	if !ctl.st.Paused {
		ctl.mu.Unlock()
		return
	}
	nativeWatchReanchor()
	ctl.st.Paused = false
	ctl.st.PauseReason = ""
	if ctl.st.Lingering && !ctl.st.Active {
		touchLingerLocked()
	}
	broadcastLocked()
	st, obs := ctl.st, ctl.observer
	ctl.mu.Unlock()
	if obs != nil {
		obs(st)
	}
}

// ConfirmVoicePause 把语音按住的那次暂停定住（听到的是「停 / 别动」）：之后和用户自己按的
// 暂停一样，等继续/纠正/停止才放行。
func ConfirmVoicePause(reason string) {
	ctl.mu.Lock()
	if !ctl.voiceHold {
		ctl.mu.Unlock()
		return
	}
	ctl.voiceHold = false
	if !ctl.st.Paused {
		ctl.mu.Unlock()
		return
	}
	if strings.TrimSpace(reason) != "" {
		ctl.st.PauseReason = reason
	}
	broadcastLocked()
	st, obs := ctl.st, ctl.observer
	ctl.mu.Unlock()
	if obs != nil {
		obs(st)
	}
}

// TogglePause switches between paused and running when an operation is active or lingering.
// It returns true if it paused, false if it resumed or was a no-op (idle).
func TogglePause(reason string) bool {
	ctl.mu.Lock()
	if ctl.st.Paused {
		nativeWatchReanchor()
		ctl.voiceHold = false
		ctl.st.Paused = false
		ctl.st.PauseReason = ""
		if ctl.st.Lingering && !ctl.st.Active {
			touchLingerLocked()
		}
		broadcastLocked()
		st, obs := ctl.st, ctl.observer
		ctl.mu.Unlock()
		if obs != nil {
			obs(st)
		}
		return false
	}
	if !ctl.st.Active && !ctl.st.Lingering {
		ctl.mu.Unlock()
		return false
	}
	ctl.voiceHold = false
	ctl.st.Paused = true
	ctl.st.PauseReason = reason
	broadcastLocked()
	st, obs := ctl.st, ctl.observer
	ctl.mu.Unlock()
	if obs != nil {
		obs(st)
	}
	return true
}

// Resume lets a paused sequence go on. The activity watcher's flag and movement anchor
// are reset BEFORE clearing Paused so the mouse move / click the user just used to hit
// 「继续」 cannot be picked up by the 50ms poll ticker and immediately pause again.
func Resume() {
	ctl.mu.Lock()
	if !ctl.st.Paused {
		ctl.mu.Unlock()
		return
	}
	nativeWatchReanchor()
	ctl.voiceHold = false
	ctl.st.Paused = false
	ctl.st.PauseReason = ""
	if ctl.st.Lingering && !ctl.st.Active {
		// 余辉里按的暂停没在跑；继续了就把余辉计时重新接上，让它可以正常过去。
		touchLingerLocked()
	}
	broadcastLocked()
	st, obs := ctl.st, ctl.observer
	ctl.mu.Unlock()
	if obs != nil {
		obs(st)
	}
}

// pauseFromWatch pauses an actively running sequence when the user-activity watcher saw
// real input. Unlike Pause(), it never leaks a pause into the Lingering gap after an
// operation has already finished, and it logs the exact triggering event for diagnosis.
func pauseFromWatch(detail string) {
	ctl.mu.Lock()
	if !ctl.st.Active || ctl.st.Paused {
		ctl.mu.Unlock()
		return
	}
	ctl.st.Paused = true
	ctl.st.PauseReason = "检测到你在动鼠标或键盘"
	broadcastLocked()
	st, obs := ctl.st, ctl.observer
	ctl.mu.Unlock()
	logger.New("computer").Info(context.Background(), "computer: paused by user activity",
		"app", st.App, "window_id", st.Window.ID, "detail", detail)
	if obs != nil {
		obs(st)
	}
}

// Stop is the emergency stop: the running sequence stops at its next step — and if it is
// parked in WaitWhilePaused it wakes at once with ErrStopped. Pressed in the lingering gap
// between two tool calls it ends the lingering state and arms the stop for the next
// BeginOperation (its first step wakes at once with ErrStopped); if no new operation starts
// within activityLinger the arming lapses, so a later unrelated task is not stopped.
func Stop() {
	ctl.mu.Lock()
	if !ctl.st.Active {
		if !ctl.st.Lingering || ctl.stopped {
			ctl.mu.Unlock()
			return
		}
		ctl.stopped = true
		ctl.st.Paused = false
		ctl.st.PauseReason = ""
		ctl.correction = ""
		ctl.relocatedNotice = ""
		ctl.voiceHold = false
		ctl.st.Lingering = false
		ctl.st.App = ""
		ctl.st.Window = Window{}
		ctl.lingerGen++
		gen := ctl.lingerGen
		time.AfterFunc(activityLinger, func() {
			ctl.mu.Lock()
			if !ctl.st.Active && ctl.lingerGen == gen {
				ctl.stopped = false
			}
			ctl.mu.Unlock()
		})
		broadcastLocked()
		st, obs := ctl.st, ctl.observer
		ctl.mu.Unlock()
		if obs != nil {
			obs(st)
		}
		CloseVirtualDisplayIfIdle()
		return
	}
	ctl.stopped = true
	ctl.st.Paused = false
	ctl.st.PauseReason = ""
	ctl.correction = ""
	ctl.relocatedNotice = ""
	ctl.voiceHold = false
	broadcastLocked()
	st, obs := ctl.st, ctl.observer
	ctl.mu.Unlock()
	if obs != nil {
		obs(st)
	}
}

// Correct is the 「插一句话纠正」 gesture: the running sequence stops where it is and the
// user's sentence goes back to the waiter (WaitWhilePaused returns *Correction). In the
// lingering gap it is carried into the next BeginOperation. No-op when nothing is running or
// lingering.
func Correct(text string) {
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	ctl.mu.Lock()
	if !ctl.st.Active && !ctl.st.Lingering {
		ctl.mu.Unlock()
		return
	}
	ctl.correction = text
	ctl.relocatedNotice = ""
	ctl.st.Paused = false
	ctl.st.PauseReason = ""
	ctl.st.Handoff = false
	ctl.voiceHold = false
	if ctl.st.Lingering && !ctl.st.Active {
		touchLingerLocked()
	}
	broadcastLocked()
	st, obs := ctl.st, ctl.observer
	ctl.mu.Unlock()
	if obs != nil {
		obs(st)
	}
}

// WindowMovedToVirtualDisplay records that the currently operated window was moved onto the
// virtual display (the floating bar's 「切后台」 button): it updates the tracked window bounds
// (so the desktop stops treating the window as overlapping the main window), clears any
// accidental mouse-movement pause, and notifies an active or upcoming ComputerAct to take a
// fresh snapshot at the window's new virtual-desktop coordinates. If the model takes a
// ComputerSnapshot first, Touch clears the pending notice so it is not interrupted twice.
func WindowMovedToVirtualDisplay(win Window, notice string) {
	ctl.mu.Lock()
	if win.ID != 0 {
		ctl.st.Window = win
		if win.App != "" {
			ctl.st.App = win.App
		}
	}
	if ctl.st.Active || ctl.st.Lingering {
		ctl.st.Paused = false
		ctl.st.Handoff = false
		ctl.st.PauseReason = ""
		ctl.voiceHold = false
		if n := strings.TrimSpace(notice); n != "" && ctl.correction == "" {
			ctl.relocatedNotice = n
		}
		if ctl.st.Lingering && !ctl.st.Active {
			touchLingerLocked()
		}
		broadcastLocked()
	}
	st, obs := ctl.st, ctl.observer
	ctl.mu.Unlock()
	if obs != nil {
		obs(st)
	}
}

// WaitWhilePaused blocks while the capability is paused. nil = go on; *Correction = the user
// interrupted with a sentence; ErrStopped = the user stopped; ctx.Err() = cancelled.
func WaitWhilePaused(ctx context.Context) error {
	for {
		ctl.mu.Lock()
		if ctl.correction != "" {
			text := ctl.correction
			ctl.correction = ""
			ctl.mu.Unlock()
			return &Correction{Text: text}
		}
		if ctl.relocatedNotice != "" {
			text := ctl.relocatedNotice
			ctl.relocatedNotice = ""
			ctl.mu.Unlock()
			return &Correction{Text: text}
		}
		if ctl.stopped {
			ctl.mu.Unlock()
			return ErrStopped
		}
		if !ctl.st.Paused {
			ctl.mu.Unlock()
			return nil
		}
		ch := ctl.changed
		ctl.mu.Unlock()
		select {
		case <-ch:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// ── 用户活动监听 ────────────────────────────────────────────────────────────

// 操作进行时用一个 listenOnly 的 CGEventTap 看用户有没有动键鼠：一有动作就把序列暂停
// （design：只要检测到用户主动大幅移动鼠标或按下键盘，AI 立刻暂停让出控制权）。
//
// 我们自己的合成事件带一个 user-data 标记（tachi_mark_synthetic），监听忽略它们——
// 少了这一条，每个动作都会触发「用户活动」而把自己暂停。

type activityWatch struct {
	mu       sync.Mutex
	running  bool
	done     chan struct{}
	pollDone chan struct{}
}

var watch activityWatch

// watchEnabled 是给测试关监听用的开关（真机上操作之外的鼠标移动会让测试里的暂停状态乱掉）。
var watchEnabled = true

const watchPollInterval = 50 * time.Millisecond

func startActivityWatch() {
	watch.mu.Lock()
	defer watch.mu.Unlock()
	if watch.running || !nativeAvailable() || !watchEnabled {
		return
	}
	ready := make(chan bool, 1)
	done := make(chan struct{})
	pollDone := make(chan struct{})
	go func() {
		// 事件 tap 挂在线程自己的 run loop 上：建它和跑它必须在同一个 OS 线程。
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		if !nativeWatchStart() {
			ready <- false
			close(done)
			return
		}
		ready <- true
		nativeWatchRun()
		close(done)
	}()
	if !<-ready {
		return
	}
	watch.running = true
	watch.done = done
	watch.pollDone = pollDone
	go func() {
		defer close(pollDone)
		t := time.NewTicker(watchPollInterval)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				select {
				case <-done:
					return
				default:
				}
				if detail, ok := nativeWatchTake(); ok {
					pauseFromWatch(detail)
				}
			}
		}
	}()
}

func stopActivityWatch() {
	watch.mu.Lock()
	defer watch.mu.Unlock()
	if !watch.running {
		return
	}
	nativeWatchStop()
	<-watch.done
	<-watch.pollDone
	watch.running = false
}
