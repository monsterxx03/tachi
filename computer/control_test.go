package computer

import (
	"context"
	"errors"
	"testing"
	"time"
)

func noWatch(t *testing.T) {
	t.Helper()
	old := watchEnabled
	watchEnabled = false
	t.Cleanup(func() { watchEnabled = old })
}

func TestControlLifecycle(t *testing.T) {
	noWatch(t)
	var seen []State
	SetObserver(func(st State) { seen = append(seen, st) })
	defer SetObserver(nil)

	BeginOperation(Window{App: "Notes"}, true)
	if st := CurrentState(); !st.Active || st.App != "Notes" {
		t.Fatalf("after BeginOperation: %+v", st)
	}
	SetAction("正在点击…")
	if st := CurrentState(); st.Action != "正在点击…" {
		t.Fatalf("SetAction: %+v", st)
	}

	Pause("测试暂停")
	if st := CurrentState(); !st.Paused || st.PauseReason != "测试暂停" {
		t.Fatalf("Pause: %+v", st)
	}
	done := make(chan error, 1)
	go func() { done <- WaitWhilePaused(context.Background()) }()
	select {
	case err := <-done:
		t.Fatalf("WaitWhilePaused returned while paused: %v", err)
	case <-time.After(30 * time.Millisecond):
	}
	Resume()
	if err := <-done; err != nil {
		t.Fatalf("after Resume: %v", err)
	}
	if CurrentState().Paused {
		t.Fatal("still paused after Resume")
	}

	Pause("again")
	done2 := make(chan error, 1)
	go func() { done2 <- WaitWhilePaused(context.Background()) }()
	time.Sleep(20 * time.Millisecond)
	Stop()
	if err := <-done2; !errors.Is(err, ErrStopped) {
		t.Fatalf("after Stop: %v, want ErrStopped", err)
	}

	EndOperation()
	if st := CurrentState(); st.Active || st.Paused || st.Action != "" || !st.Lingering {
		t.Fatalf("after EndOperation: %+v (want inactive but lingering)", st)
	}
	// 余辉到期（直接触发当前代次的计时器）才真正清空。
	ctl.mu.Lock()
	gen := ctl.lingerGen
	ctl.mu.Unlock()
	expireLinger(gen)
	if st := CurrentState(); st.Active || st.Lingering || st.App != "" {
		t.Fatalf("after linger expiry: %+v", st)
	}
	if len(seen) == 0 {
		t.Error("observer was never told about any change")
	}
}

// idleControl resets the shared control state to fully idle (tests in this file share it).
func idleControl(t *testing.T) {
	t.Helper()
	ctl.mu.Lock()
	ctl.lingerGen++
	ctl.st = State{}
	ctl.stopped = false
	ctl.correction = ""
	ctl.relocatedNotice = ""
	ctl.voiceHold = false
	ctl.mu.Unlock()
}

func TestPauseStopWhenIdleAreNoops(t *testing.T) {
	noWatch(t)
	idleControl(t)
	Pause("x")
	Stop()
	if st := CurrentState(); st.Paused || st.Active {
		t.Errorf("idle state changed by Pause/Stop: %+v", st)
	}
}

func TestWaitWhilePausedHonoursContext(t *testing.T) {
	noWatch(t)
	BeginOperation(Window{App: "X"}, true)
	defer EndOperation()
	Pause("paused")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := WaitWhilePaused(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("WaitWhilePaused(cancelled) = %v, want context.Canceled", err)
	}
}

func TestCorrectCarriesSentence(t *testing.T) {
	noWatch(t)
	BeginOperation(Window{App: "X"}, true)
	defer EndOperation()
	Pause("paused")

	done := make(chan error, 1)
	go func() { done <- WaitWhilePaused(context.Background()) }()
	time.Sleep(20 * time.Millisecond)
	Correct("  点左边那个按钮  ")
	select {
	case err := <-done:
		var corr *Correction
		if !errors.As(err, &corr) || corr.Text != "点左边那个按钮" {
			t.Fatalf("WaitWhilePaused = %v, want Correction with the trimmed text", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Correct did not wake the waiter")
	}
	if st := CurrentState(); st.Paused || st.Handoff {
		t.Errorf("correction should clear the paused flags: %+v", st)
	}
}

func TestCorrectWhenIdleIsNoop(t *testing.T) {
	noWatch(t)
	idleControl(t)
	Correct("nobody is waiting")
	if st := CurrentState(); st.Active || st.Paused {
		t.Errorf("idle state changed by Correct: %+v", st)
	}
	if err := WaitWhilePaused(context.Background()); err != nil {
		t.Errorf("an idle Correct leaked into the next wait: %v", err)
	}
}

func TestSecondOperationIsRefused(t *testing.T) {
	noWatch(t)
	if !BeginOperation(Window{App: "A"}, true) {
		t.Fatal("first BeginOperation was refused")
	}
	defer EndOperation()
	if BeginOperation(Window{App: "B"}, true) {
		t.Fatal("a second operation must be refused while one is running")
	}
	if BeginHandoff(Window{App: "B"}, "p") {
		t.Fatal("a handoff must be refused while an operation is running")
	}
	if st := CurrentState(); st.App != "A" {
		t.Errorf("the refused begin must not touch the running state: %+v", st)
	}
	EndOperation()
	if !BeginOperation(Window{App: "B"}, true) {
		t.Fatal("lease should be free again after EndOperation")
	}
}

func TestTouchKeepsLingeringAcrossCalls(t *testing.T) {
	noWatch(t)
	BeginOperation(Window{App: "Notes", Title: "N"}, true)
	EndOperation()
	if st := CurrentState(); !st.Lingering || st.App != "Notes" {
		t.Fatalf("after EndOperation: %+v", st)
	}
	// 快照/列窗口再来一声：续上余辉并更新 app。
	w := Window{App: "Notes", Title: "N", ID: 7}
	Touch(&w)
	if st := CurrentState(); !st.Lingering || st.App != "Notes" || st.Window.ID != 7 {
		t.Fatalf("after Touch: %+v", st)
	}
	Touch(nil)
	if !CurrentState().Lingering {
		t.Fatal("Touch(nil) must keep the lingering state")
	}
	ctl.mu.Lock()
	gen := ctl.lingerGen
	ctl.mu.Unlock()
	expireLinger(gen)
	if st := CurrentState(); st.Lingering || st.App != "" {
		t.Fatalf("after linger expiry: %+v", st)
	}
	// 空闲时 Touch(nil) 不会凭空把浮条叫出来。
	Touch(nil)
	if CurrentState().Lingering {
		t.Fatal("Touch(nil) while idle must not start a lingering strip")
	}
}

func TestLingeringPauseStopAndCorrectCarryIntoNextOperation(t *testing.T) {
	noWatch(t)
	idleControl(t)

	// 空档里按暂停：下一次操作一开始就停在暂停上。
	BeginOperation(Window{App: "Notes"}, true)
	EndOperation()
	if st := CurrentState(); !st.Lingering || st.Active {
		t.Fatalf("after EndOperation: %+v", st)
	}
	Pause("空档暂停")
	if st := CurrentState(); !st.Paused {
		t.Fatalf("Pause in the lingering gap did nothing: %+v", st)
	}
	BeginOperation(Window{App: "Notes"}, true)
	if st := CurrentState(); !st.Active || !st.Paused || st.PauseReason != "空档暂停" {
		t.Fatalf("the lingering pause did not carry into BeginOperation: %+v", st)
	}
	done := make(chan error, 1)
	go func() { done <- WaitWhilePaused(context.Background()) }()
	select {
	case err := <-done:
		t.Fatalf("WaitWhilePaused returned while carried pause held: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
	Resume()
	if err := <-done; err != nil {
		t.Fatalf("after Resume: %v", err)
	}
	EndOperation()

	// 空档里按停止：余辉结束，下一次操作的第一步就当 stopped。
	Stop()
	if st := CurrentState(); st.Active || st.Lingering || st.Paused {
		t.Fatalf("Stop in the lingering gap should end the lingering state: %+v", st)
	}
	BeginOperation(Window{App: "Notes"}, true)
	if err := WaitWhilePaused(context.Background()); !errors.Is(err, ErrStopped) {
		t.Fatalf("carried stop: WaitWhilePaused = %v, want ErrStopped", err)
	}
	EndOperation()
	if err := WaitWhilePaused(context.Background()); err != nil {
		t.Fatalf("an idle stop leaked into the next wait: %v", err)
	}

	// 空档里纠正：下一次操作第一步就把这句话交回。
	Pause("x")
	Correct("  点左边那个按钮  ")
	BeginOperation(Window{App: "Notes"}, true)
	err := WaitWhilePaused(context.Background())
	var corr *Correction
	if !errors.As(err, &corr) || corr.Text != "点左边那个按钮" {
		t.Fatalf("carried correction: WaitWhilePaused = %v, want the trimmed Correction", err)
	}
	EndOperation()
	idleControl(t)
}

func TestLiveBackgroundModeFallbackAndOverride(t *testing.T) {
	noWatch(t)
	prev := bgMode.Load()
	t.Cleanup(func() { bgMode.Store(prev) })

	bgMode.Store(0)
	if !LiveBackgroundMode(true) || LiveBackgroundMode(false) {
		t.Fatal("unset bgMode should return the caller's fallback")
	}
	SetBackgroundMode(true)
	if !LiveBackgroundMode(false) {
		t.Fatal("SetBackgroundMode(true) should override fallback=false")
	}
	SetBackgroundMode(false)
	if LiveBackgroundMode(true) {
		t.Fatal("SetBackgroundMode(false) should override fallback=true")
	}
}

func TestWindowMovedToVirtualDisplayWakesAndClearsOnSnapshot(t *testing.T) {
	noWatch(t)
	idleControl(t)
	t.Cleanup(func() { idleControl(t) })

	// 1. 正在跑且被鼠标移动暂停时切后台：更新窗口位置、解除暂停、立刻唤醒并带回搬运提示。
	BeginOperation(Window{ID: 10, App: "Notes", X: 100, Y: 100, Width: 400, Height: 300}, true)
	Pause("检测到你在动鼠标或键盘")
	done := make(chan error, 1)
	go func() { done <- WaitWhilePaused(context.Background()) }()
	time.Sleep(20 * time.Millisecond)

	moved := Window{ID: 10, App: "Notes", X: -1860, Y: 60, Width: 400, Height: 300}
	WindowMovedToVirtualDisplay(moved, "moved to virtual display")
	select {
	case err := <-done:
		var corr *Correction
		if !errors.As(err, &corr) || corr.Text != "moved to virtual display" {
			t.Fatalf("WaitWhilePaused = %v, want relocated Correction", err)
		}
	case <-time.After(time.Second):
		t.Fatal("WindowMovedToVirtualDisplay did not wake WaitWhilePaused")
	}
	if st := CurrentState(); st.Paused || st.Window.X != -1860 {
		t.Fatalf("state after move = %+v", st)
	}
	EndOperation()

	// 2. 余辉期切后台后，如果模型先调了 ComputerSnapshot（Touch），搬运提示会被清掉，
	// 下一次 BeginOperation 不会误打断。
	WindowMovedToVirtualDisplay(moved, "moved during linger")
	Touch(&moved)
	BeginOperation(moved, false)
	if err := WaitWhilePaused(context.Background()); err != nil {
		t.Fatalf("after Touch cleared relocation notice, WaitWhilePaused = %v, want nil", err)
	}
	EndOperation()

	// 3. 余辉期切后台后，如果模型没重新 Snapshot 就直接 BeginOperation，第一步会被提醒重拍。
	WindowMovedToVirtualDisplay(moved, "stale coords")
	BeginOperation(moved, false)
	err := WaitWhilePaused(context.Background())
	var corr *Correction
	if !errors.As(err, &corr) || corr.Text != "stale coords" {
		t.Fatalf("without Touch, WaitWhilePaused = %v, want stale coords Correction", err)
	}
	EndOperation()
}

func TestSetModePersistsAcrossOperationsAndStopsOnExit(t *testing.T) {
	noWatch(t)
	idleControl(t)
	t.Cleanup(func() { idleControl(t) })

	SetMode(true)
	if st := CurrentState(); !st.Mode || st.Active {
		t.Fatalf("after SetMode(true): %+v", st)
	}
	BeginOperation(Window{ID: 1, App: "Notes"}, false)
	if st := CurrentState(); !st.Mode || !st.Active {
		t.Fatalf("BeginOperation must keep Mode=true: %+v", st)
	}
	EndOperation()
	if st := CurrentState(); !st.Mode || st.Active || !st.Lingering {
		t.Fatalf("EndOperation must keep Mode=true: %+v", st)
	}

	// 正在跑时退出电脑模式：立刻停止并唤醒 WaitWhilePaused。
	BeginOperation(Window{ID: 1, App: "Notes"}, false)
	Pause("paused")
	done := make(chan error, 1)
	go func() { done <- WaitWhilePaused(context.Background()) }()
	time.Sleep(20 * time.Millisecond)
	SetMode(false)
	select {
	case err := <-done:
		if !errors.Is(err, ErrStopped) {
			t.Fatalf("WaitWhilePaused = %v, want ErrStopped", err)
		}
	case <-time.After(time.Second):
		t.Fatal("SetMode(false) did not wake WaitWhilePaused")
	}
	if st := CurrentState(); st.Mode {
		t.Fatalf("Mode still true after SetMode(false): %+v", st)
	}
	EndOperation()
}

func TestPauseFromWatchDoesNotLeakIntoLingering(t *testing.T) {
	noWatch(t)
	SetObserver(nil)
	t.Cleanup(func() { SetMode(false) })
	win := Window{ID: 1, App: "Google Chrome"}
	if !BeginOperation(win, false) {
		t.Fatal("BeginOperation failed")
	}
	pauseFromWatch("mouse_move dist=50")
	if st := CurrentState(); !st.Paused {
		t.Fatalf("pauseFromWatch must pause active op: %+v", st)
	}
	Resume()
	if st := CurrentState(); st.Paused {
		t.Fatalf("Resume must clear pause: %+v", st)
	}
	EndOperation()

	// 余辉空档里晚到的 watch 事件不能把下一次操作误暂停。
	pauseFromWatch("late mouse_move dist=50")
	if st := CurrentState(); st.Paused {
		t.Fatalf("pauseFromWatch must not pause during Lingering: %+v", st)
	}
	if !BeginOperation(win, false) {
		t.Fatal("second BeginOperation failed")
	}
	if st := CurrentState(); st.Paused {
		t.Fatalf("next BeginOperation must not inherit a stale watch pause: %+v", st)
	}
	EndOperation()
}

func TestTogglePause(t *testing.T) {
	noWatch(t)
	SetObserver(nil)
	t.Cleanup(func() { SetMode(false) })

	// 空闲时 TogglePause 应为空操作。
	if TogglePause("你按了暂停") {
		t.Fatal("TogglePause when idle must return false")
	}

	win := Window{ID: 1, App: "Google Chrome"}
	if !BeginOperation(win, false) {
		t.Fatal("BeginOperation failed")
	}
	if !TogglePause("你按了暂停") {
		t.Fatal("first TogglePause must pause")
	}
	if st := CurrentState(); !st.Paused || st.PauseReason != "你按了暂停" {
		t.Fatalf("after first TogglePause: %+v", st)
	}
	if TogglePause("你按了暂停") {
		t.Fatal("second TogglePause must resume and return false")
	}
	if st := CurrentState(); st.Paused {
		t.Fatalf("after second TogglePause: %+v", st)
	}
	EndOperation()
}

// TestPauseForVoiceHoldsAndReleases 钉的是「一开口先按住、说完杂音自动松开、听到「停」定住」。
// 用户自己按的暂停不能被语音的自动松开带走。
func TestPauseForVoiceHoldsAndReleases(t *testing.T) {
	noWatch(t)
	idleControl(t)
	if PauseForVoice() {
		t.Fatal("空闲时 PauseForVoice 不应生效")
	}

	BeginOperation(Window{App: "Notes"}, true)
	defer EndOperation()
	if !PauseForVoice() {
		t.Fatal("操作进行中 PauseForVoice 应该按住")
	}
	if st := CurrentState(); !st.Paused || st.PauseReason == "" {
		t.Fatalf("PauseForVoice 之后: %+v", st)
	}
	if !VoiceHoldPaused() {
		t.Error("PauseForVoice 之后 VoiceHoldPaused 应为 true")
	}
	ResumeVoicePause()
	if CurrentState().Paused {
		t.Fatal("ResumeVoicePause 之后还停着")
	}
	if VoiceHoldPaused() {
		t.Error("ResumeVoicePause 之后 VoiceHoldPaused 应为 false")
	}

	if !PauseForVoice() {
		t.Fatal("第二次 PauseForVoice 应该按住")
	}
	ConfirmVoicePause("听到你说「停」，已暂停")
	if st := CurrentState(); !st.Paused || st.PauseReason != "听到你说「停」，已暂停" {
		t.Fatalf("ConfirmVoicePause 之后: %+v", st)
	}
	if VoiceHoldPaused() {
		t.Error("ConfirmVoicePause 之后不再是语音按住（VoiceHoldPaused 应为 false）")
	}
	ResumeVoicePause()
	if !CurrentState().Paused {
		t.Fatal("ConfirmVoicePause 之后 ResumeVoicePause 不该松开")
	}
	Resume()

	// 用户自己按的暂停：语音的 PauseForVoice 不接管，ResumeVoicePause 也不松开它。
	Pause("用户暂停")
	if PauseForVoice() {
		t.Fatal("已经暂停（用户按的）时 PauseForVoice 不该接管")
	}
	ResumeVoicePause()
	if !CurrentState().Paused {
		t.Fatal("ResumeVoicePause 不该松开用户按的暂停")
	}
	Resume()
}

// TestPauseForVoiceInLingerCarriesIntoNextOperation：余辉里（模型两串动作之间）一开口也要按住，
// 而且要带进下一场操作；ResumeVoicePause 再松开它。
func TestPauseForVoiceInLingerCarriesIntoNextOperation(t *testing.T) {
	noWatch(t)
	idleControl(t)
	BeginOperation(Window{App: "Notes"}, true)
	EndOperation()
	if !CurrentState().Lingering {
		t.Fatal("EndOperation 之后应当在余辉里")
	}
	if !PauseForVoice() {
		t.Fatal("余辉里 PauseForVoice 应该按住")
	}
	if !BeginOperation(Window{App: "Notes"}, true) {
		t.Fatal("BeginOperation 失败")
	}
	defer EndOperation()
	if !CurrentState().Paused {
		t.Fatal("语音按的暂停没有带进下一场操作")
	}
	ResumeVoicePause()
	if CurrentState().Paused {
		t.Fatal("ResumeVoicePause 之后仍暂停")
	}
}

func TestClearPendingStopReleasesLingerLatch(t *testing.T) {
	noWatch(t)
	idleControl(t)
	t.Cleanup(func() { idleControl(t) })

	win := Window{ID: 1, App: "Finder"}
	if !BeginOperation(win, false) {
		t.Fatal("BeginOperation failed")
	}
	EndOperation()

	// Stopping during the lingering gap latches stopped for the same turn,
	// but starting a brand-new user turn (ClearPendingStop) must release it.
	Stop()
	ClearPendingStop()

	if !BeginOperation(win, false) {
		t.Fatal("next turn BeginOperation failed")
	}
	if err := WaitWhilePaused(context.Background()); err != nil {
		t.Fatalf("next turn WaitWhilePaused = %v, want nil after ClearPendingStop", err)
	}
	EndOperation()
}

func TestTakePendingCorrection(t *testing.T) {
	noWatch(t)
	idleControl(t)
	t.Cleanup(func() { idleControl(t) })

	// 活跃操作进行中不该被 TakePendingCorrection 抢走（该由 WaitWhilePaused 接走）。
	win := Window{ID: 1, App: "Safari"}
	if !BeginOperation(win, false) {
		t.Fatal("BeginOperation failed")
	}
	Correct("先等等看上面")
	if got := TakePendingCorrection(); got != "" {
		t.Fatalf("TakePendingCorrection while Active = %q, want empty", got)
	}
	EndOperation()

	// 操作刚结束、在余辉里落下的纠正（模型正输出最后一句，不再调工具）：
	// TakePendingCorrection 取走一次并清空。
	Correct("把这个视频暂停")
	if !PendingCorrection() {
		t.Fatal("expected PendingCorrection = true")
	}
	if got := TakePendingCorrection(); got != "把这个视频暂停" {
		t.Fatalf("TakePendingCorrection = %q, want %q", got, "把这个视频暂停")
	}
	if PendingCorrection() {
		t.Error("PendingCorrection should be false after TakePendingCorrection")
	}
	if got := TakePendingCorrection(); got != "" {
		t.Errorf("second TakePendingCorrection = %q, want empty", got)
	}
}
