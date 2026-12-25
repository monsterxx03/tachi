package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"

	"github.com/monsterxx03/tachi/agent"
	"github.com/monsterxx03/tachi/agent/tools"
	"github.com/monsterxx03/tachi/computer"
	"github.com/monsterxx03/tachi/config"
)

func TestRectsOverlap(t *testing.T) {
	win := computer.Window{X: 100, Y: 100, Width: 400, Height: 300}
	cases := []struct {
		rect application.Rect
		want bool
	}{
		{application.Rect{X: 200, Y: 200, Width: 100, Height: 100}, true},
		{application.Rect{X: 0, Y: 0, Width: 50, Height: 50}, false},
		{application.Rect{X: 500, Y: 100, Width: 100, Height: 100}, false}, // touches the edge only
		{application.Rect{X: 0, Y: 0, Width: 2560, Height: 1440}, true},
	}
	for _, c := range cases {
		if got := rectsOverlap(c.rect, win); got != c.want {
			t.Errorf("rectsOverlap(%+v) = %v, want %v", c.rect, got, c.want)
		}
	}
}

func TestBarPositionBottomCentre(t *testing.T) {
	area := launcherArea{X: 0, Y: 25, Width: 1440, Height: 805}
	x, y := barPosition(area, 760, 44)
	if x != (1440-760)/2 {
		t.Errorf("x = %d, want %d", x, (1440-760)/2)
	}
	wantY := 25 + 805 - 44 - computerBarBottomInset
	if y != wantY {
		t.Errorf("y = %d, want %d", y, wantY)
	}
	// 加高后底部边距不变、向上伸展，不会掉进 Dock 下面。
	_, yTall := barPosition(area, 760, 88)
	if yTall+88 != y+44 {
		t.Errorf("tall bar bottom = %d, want %d (same bottom anchor)", yTall+88, y+44)
	}
}

func TestComputerStateVOCarriesHotkey(t *testing.T) {
	vo := computerStateVO(computer.State{Mode: true, Active: true, App: "Notes", Action: "正在点击…", Paused: true, PauseReason: "测试"})
	if !vo.Mode || !vo.Active || vo.App != "Notes" || vo.Action != "正在点击…" || !vo.Paused || vo.Reason != "测试" {
		t.Errorf("vo = %+v", vo)
	}
	if vo.StopHotkey == "" {
		t.Error("the bar needs the stop hotkey label")
	}
	if vo.PauseHotkey == "" {
		t.Error("the bar needs the pause hotkey label")
	}
	if vo.CanBackground != computer.VirtualDisplayAvailable() {
		t.Errorf("CanBackground = %v, want %v", vo.CanBackground, computer.VirtualDisplayAvailable())
	}
}

func TestComputerModeAutoExitsOnSessionSwitch(t *testing.T) {
	d := &desktopApp{}
	d.enterComputerMode("s1")
	if !d.isComputerModeSession("s1") || d.isComputerModeSession("s2") {
		t.Fatalf("expected s1 in computer mode")
	}
	if !computer.CurrentState().Mode {
		t.Fatalf("computer.State.Mode should be true after enterComputerMode")
	}
	// 切到同一会话不退出。
	d.exitComputerModeOnSwitch("s1")
	if !d.isComputerModeSession("s1") {
		t.Fatalf("switching to the same session should keep computer mode")
	}
	// 切到别的会话自动退出。
	d.exitComputerModeOnSwitch("s2")
	if d.isComputerModeSession("s1") || d.isComputerModeSession("s2") {
		t.Fatalf("switching to another session must exit computer mode")
	}
	if computer.CurrentState().Mode {
		t.Fatalf("computer.State.Mode should be false after session switch")
	}
}

func TestComputerBarStateVOIncludesSessionAgentAndSteers(t *testing.T) {
	d := newTestApp()
	d.enterComputerMode("s1")
	t.Cleanup(func() { d.exitComputerMode() })

	d.mu.Lock()
	r := d.getRun("s1")
	r.running = true
	r.state = AgentState{Status: StatusToolRunning, Label: "执行", Detail: "调用 ComputerSnapshot", Waiting: "等待授权"}
	r.pendingSteers = []string{"先点右上角"}
	d.mu.Unlock()

	vo := d.computerBarStateVO(computer.CurrentState())
	if vo.SessionID != "s1" || !vo.AgentRunning || vo.AgentStatus != string(StatusToolRunning) || vo.AgentDetail != "调用 ComputerSnapshot" || vo.AgentWaiting != "等待授权" {
		t.Fatalf("unexpected agent fields in VO: %+v", vo)
	}
	if len(vo.QueuedSteers) != 1 || vo.QueuedSteers[0] != "先点右上角" {
		t.Fatalf("QueuedSteers = %v, want [先点右上角]", vo.QueuedSteers)
	}
	if vo.VoiceHotkey == "" {
		t.Fatal("VoiceHotkey should not be empty")
	}
}

func TestComputerBarSubmitQueuesSteerAndInjectsAtSteerCheck(t *testing.T) {
	d := newTestApp()
	d.enterComputerMode("s1")
	t.Cleanup(func() { d.exitComputerMode() })

	steerCh := make(chan agent.SteerInput, 1)
	d.mu.Lock()
	r := d.getRun("s1")
	r.running = true
	r.steerCh = steerCh
	d.mu.Unlock()

	if got := d.submitComputerBarMessage("改成浅色主题"); got != "queued" {
		t.Fatalf("submitComputerBarMessage = %q, want queued", got)
	}
	if got := d.submitComputerBarMessage("再保存一下"); got != "queued" {
		t.Fatalf("second submitComputerBarMessage = %q, want queued", got)
	}

	// 到达 steer_check 时，后端应立刻把浮条排队的插话写入 steerCh，无需等待最小化窗口的 webview。
	d.handleEventIn("s1", agent.AgentEvent{Type: agent.AgentEventSteerCheck}, laneTranscript)

	select {
	case in := <-steerCh:
		want := "改成浅色主题\n再保存一下"
		if in.Text != want || in.Display != want {
			t.Fatalf("steer input = (%q, %q), want (%q, %q)", in.Text, in.Display, want, want)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for steer input at SteerCheck")
	}

	d.mu.Lock()
	rem := len(r.pendingSteers)
	d.mu.Unlock()
	if rem != 0 {
		t.Fatalf("pendingSteers should be drained after SteerCheck, left %d", rem)
	}
}

func TestComputerBarClearQueuedSteers(t *testing.T) {
	d := newTestApp()
	d.enterComputerMode("s1")
	t.Cleanup(func() { d.exitComputerMode() })

	d.mu.Lock()
	r := d.getRun("s1")
	r.running = true
	r.steerCh = make(chan agent.SteerInput, 1)
	d.mu.Unlock()

	if got := d.submitComputerBarMessage("临时插话"); got != "queued" {
		t.Fatalf("submit = %q, want queued", got)
	}
	d.clearComputerBarSteers()
	vo := d.computerBarStateVO(computer.CurrentState())
	if len(vo.QueuedSteers) != 0 {
		t.Fatalf("QueuedSteers after clear = %v, want empty", vo.QueuedSteers)
	}
}

func TestComputerBarVoiceTargetRoutesToSteerQueue(t *testing.T) {
	f := &fakeVoice{samples: []int16{1, 2, 3}, text: "标题改成明天待办"}
	d := newVoiceApp(f)
	d.enterComputerMode("s1")
	t.Cleanup(func() { d.exitComputerMode() })

	d.mu.Lock()
	r := d.getRun("s1")
	r.running = true
	r.steerCh = make(chan agent.SteerInput, 1)
	d.mu.Unlock()

	if err := d.toggleVoiceWithTarget(voiceTargetComputerBar); err != nil {
		t.Fatalf("start computer-bar voice: %v", err)
	}
	if err := d.toggleVoiceWithTarget(voiceTargetComputerBar); err != nil {
		t.Fatalf("stop computer-bar voice: %v", err)
	}
	waitVoiceState(t, d, voiceIdle)

	d.mu.Lock()
	got := append([]string(nil), r.pendingSteers...)
	d.mu.Unlock()
	if len(got) != 1 || got[0] != "标题改成明天待办" {
		t.Fatalf("pendingSteers = %v, want [标题改成明天待办]", got)
	}
}

func TestComputerBarSubmitCorrectsWhenPaused(t *testing.T) {
	d := newTestApp()
	d.enterComputerMode("s1")
	t.Cleanup(func() {
		computer.EndOperation()
		d.exitComputerMode()
	})

	// 纠正只有真有一轮在跑时才有人接（WaitWhilePaused 正等在工具调用里）。
	d.mu.Lock()
	r := d.getRun("s1")
	r.running = true
	d.mu.Unlock()

	if !computer.BeginOperation(computer.Window{ID: 1, App: "Notes"}, false) {
		t.Fatal("BeginOperation returned false")
	}
	computer.Pause("你点了暂停")

	if got := d.submitComputerBarMessage("点左边那个按钮"); got != "corrected" {
		t.Fatalf("submitComputerBarMessage while paused = %q, want corrected", got)
	}
	err := computer.WaitWhilePaused(context.Background())
	var corr *computer.Correction
	if !errors.As(err, &corr) || corr.Text != "点左边那个按钮" {
		t.Fatalf("WaitWhilePaused = %v, want Correction(点左边那个按钮)", err)
	}
}

// TestComputerBarSubmitReleasesStalePauseWithoutRunningTurn：暂停还留着（余辉/语音定住的残留），
// 但那一轮早就结束了——这时话不该被当成「纠正」（没人读，等于丢了），而是先松开暂停、当新
// 消息发出去。
func TestComputerBarSubmitReleasesStalePauseWithoutRunningTurn(t *testing.T) {
	d := newTestApp()
	d.enterComputerMode("s1")
	t.Cleanup(func() {
		d.stopSimulatedTurn()
		computer.EndOperation()
		d.exitComputerMode()
	})

	if !computer.BeginOperation(computer.Window{ID: 1, App: "Notes"}, false) {
		t.Fatal("BeginOperation returned false")
	}
	computer.Pause("听到你说「停」，已暂停")

	got := d.submitComputerBarMessage("暂停视频")
	if got == "corrected" {
		t.Fatal("没有在跑的一轮时不该走纠正（那句话没人读）")
	}
	if computer.CurrentState().Paused {
		t.Error("没有在跑的一轮时，残留的暂停应该被松开")
	}
	if computer.PendingCorrection() {
		t.Error("不该留下纠正")
	}
}

func TestComputerBarEffectiveSizeClampsHeight(t *testing.T) {
	u := newComputerUI()
	st := computer.State{Mode: true}

	u.requestedH = 0
	if _, h := u.effectiveBarSizeLocked(st); h != computerBarHeight {
		t.Fatalf("default height = %d, want %d", h, computerBarHeight)
	}
	u.requestedH = 180
	if _, h := u.effectiveBarSizeLocked(st); h != 180 {
		t.Fatalf("requested height = %d, want 180", h)
	}
	u.requestedH = 999
	if _, h := u.effectiveBarSizeLocked(st); h != computerBarMaxHeight {
		t.Fatalf("clamped height = %d, want %d", h, computerBarMaxHeight)
	}
}

func TestBarPositionForCustomAndMultiMonitor(t *testing.T) {
	primary := launcherScreenArea{
		Bounds: launcherArea{X: 0, Y: 0, Width: 1440, Height: 900},
		Work:   launcherArea{X: 0, Y: 25, Width: 1440, Height: 805},
	}
	secondary := launcherScreenArea{
		Bounds: launcherArea{X: 1440, Y: 0, Width: 1920, Height: 1080},
		Work:   launcherArea{X: 1440, Y: 25, Width: 1920, Height: 1055},
	}
	screens := []launcherScreenArea{primary, secondary}

	// nil custom position falls back to bottom-centre of primary screen.
	x, y, ok := barPositionFor(screens, nil, 760, 44)
	wantX, wantY := barPosition(primary.Work, 760, 44)
	if ok || x != wantX || y != wantY {
		t.Fatalf("nil custom = (%d,%d,%v), want (%d,%d,false)", x, y, ok, wantX, wantY)
	}

	// Dragged position keeps bottom anchor as the bar grows upward and shrinks back.
	custom := &computerBarPos{X: 600, Bottom: 780}
	x1, y1, ok := barPositionFor(screens, custom, 760, 44)
	if !ok || x1 != 600 || y1 != 736 {
		t.Fatalf("custom 44px = (%d,%d,%v), want (600,736,true)", x1, y1, ok)
	}
	x2, y2, ok := barPositionFor(screens, custom, 760, 140)
	if !ok || x2 != 600 || y2 != 640 || y2+140 != 780 {
		t.Fatalf("custom 140px = (%d,%d,%v), want (600,640,true) keeping bottom=780", x2, y2, ok)
	}

	// Dragged near top edge: expanding tall clamps y to Work.Y without altering custom.Bottom,
	// so collapsing back returns to the exact user position.
	nearTop := &computerBarPos{X: 300, Bottom: 79} // y=35 when h=44
	_, yTall, ok := barPositionFor(screens, nearTop, 760, 140)
	if !ok || yTall != primary.Work.Y {
		t.Fatalf("near-top expanded y = (%d,%v), want (%d,true)", yTall, ok, primary.Work.Y)
	}
	_, yCollapsed, ok := barPositionFor(screens, nearTop, 760, 44)
	if !ok || yCollapsed != 35 {
		t.Fatalf("near-top collapsed y = (%d,%v), want (35,true)", yCollapsed, ok)
	}

	// Secondary monitor: stays on secondary work area and clamps right edge there.
	onSecond := &computerBarPos{X: 2800, Bottom: 900}
	xs, ys, ok := barPositionFor(screens, onSecond, 760, 44)
	wantMaxX := secondary.Work.X + secondary.Work.Width - 760
	if !ok || xs != wantMaxX || ys != 856 {
		t.Fatalf("secondary screen = (%d,%d,%v), want (%d,856,true)", xs, ys, ok, wantMaxX)
	}

	// Unplugged monitor: falls back to primary bottom-centre with validCustom=false.
	xf, yf, ok := barPositionFor([]launcherScreenArea{primary}, onSecond, 760, 44)
	if ok || xf != wantX || yf != wantY {
		t.Fatalf("off-screen fallback = (%d,%d,%v), want (%d,%d,false)", xf, yf, ok, wantX, wantY)
	}
}

func TestComputerBarPosPersistenceRoundTrip(t *testing.T) {
	prev := config.BaseDir()
	config.SetBaseDir(t.TempDir())
	t.Cleanup(func() { config.SetBaseDir(prev) })
	d := &desktopApp{}

	if _, ok := startupComputerBarPos(); ok {
		t.Fatal("fresh ui state should not have a saved computer bar position")
	}

	want := computerBarPos{X: 420, Bottom: 790}
	d.SetComputerBarPos(&want)
	got, ok := startupComputerBarPos()
	if !ok || got != want {
		t.Fatalf("startupComputerBarPos = (%+v, %v), want (%+v, true)", got, ok, want)
	}

	d.SetComputerBarPos(nil)
	if _, ok := startupComputerBarPos(); ok {
		t.Fatal("clearing computer bar position should remove it from ui state")
	}
}

func TestComputerBarStaleSaveTimerDoesNotOverwriteReset(t *testing.T) {
	prev := config.BaseDir()
	config.SetBaseDir(t.TempDir())
	t.Cleanup(func() { config.SetBaseDir(prev) })
	d := &desktopApp{}
	u := newComputerUI()
	u.desk = d

	// Simulate a drag that armed a save timer at generation 1, then immediately reset
	// before the stale timer callback runs.
	u.mu.Lock()
	pos := computerBarPos{X: 500, Bottom: 760}
	u.customPos = &pos
	u.posGen++
	staleGen := u.posGen
	u.mu.Unlock()

	u.applyResetPosition()
	// Even if the stale timer callback had already fired and runs after reset,
	// generation checking must drop it so disk stays cleared.
	u.persistPosIfCurrent(staleGen)

	if got, ok := startupComputerBarPos(); ok {
		t.Fatalf("stale save timer overwrote reset: got %+v", got)
	}
}

func TestComputerBarCanExitModeOnClose(t *testing.T) {
	d := newTestApp()
	d.enterComputerMode("s1")
	t.Cleanup(func() { d.exitComputerMode() })

	u := newComputerUI()
	u.desk = d

	// Idle in Computer Mode: Esc / close may exit Computer Mode cleanly.
	if !u.canExitModeOnClose(computer.State{Mode: true}) {
		t.Fatal("idle computer mode should allow exiting on close")
	}
	// Not in Computer Mode: nothing to exit.
	if u.canExitModeOnClose(computer.State{Mode: false, Lingering: true}) {
		t.Fatal("non-computer-mode lingering bar should not trigger exit")
	}
	// Active or paused computer operation: keep bar visible.
	if u.canExitModeOnClose(computer.State{Mode: true, Active: true}) {
		t.Fatal("active operation must not exit on Esc")
	}
	if u.canExitModeOnClose(computer.State{Mode: true, Paused: true}) {
		t.Fatal("paused operation must not exit on Esc")
	}
	// Running LLM turn in the computer-mode session: keep bar visible.
	d.mu.Lock()
	d.getRun("s1").running = true
	d.mu.Unlock()
	if u.canExitModeOnClose(computer.State{Mode: true}) {
		t.Fatal("running agent turn must not exit on Esc")
	}
}

func TestComputerBarPendingAskAndAnswerQuestion(t *testing.T) {
	d := newTestApp()
	d.enterComputerMode("s1")
	t.Cleanup(func() { d.exitComputerMode() })

	respCh := make(chan tools.AskUserResult, 1)
	ag := &agent.AIAgent{
		Channels: agent.RuntimeChannels{
			AskUserResp: respCh,
		},
	}
	d.mu.Lock()
	r := d.getRun("s1")
	r.running = true
	r.agent = ag
	r.state = AgentState{Status: StatusBusy, Label: "提问", Detail: "等待回答", Waiting: waitingQuestion}
	d.mu.Unlock()

	qs := []tools.Question{{
		Header:   "确认",
		Question: "要发到哪个群？",
		Options:  []tools.QuestionOption{{Label: "产品群"}, {Label: "研发群"}},
	}}
	d.registerAsk(&pendingAsk{
		kind:      askKindAskUser,
		sessionID: "s1",
		toolID:    "ask_1",
		toolName:  tools.ToolNameAskUser,
		questions: qs,
	})

	vo := d.computerBarStateVO(computer.CurrentState())
	if vo.PendingAsk == nil || vo.PendingAsk.ToolID != "ask_1" || len(vo.PendingAsk.Questions) != 1 || vo.PendingAsk.Questions[0].Question != "要发到哪个群？" {
		t.Fatalf("PendingAsk = %+v, want ask_1", vo.PendingAsk)
	}

	svc := &ComputerService{desk: d}
	if res := svc.AnswerQuestion("s1", map[string]string{"要发到哪个群？": "研发群"}); res != "ok" {
		t.Fatalf("AnswerQuestion = %q, want ok", res)
	}
	select {
	case got := <-respCh:
		if got.Answers["要发到哪个群？"] != "研发群" {
			t.Fatalf("AskUserResp = %+v, want 研发群", got.Answers)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for AskUserResp")
	}

	voAfter := d.computerBarStateVO(computer.CurrentState())
	if voAfter.PendingAsk != nil {
		t.Fatalf("PendingAsk after answer = %+v, want nil", voAfter.PendingAsk)
	}
}

func TestHasPendingAskExcluding(t *testing.T) {
	d := newTestApp()
	d.registerAsk(&pendingAsk{kind: askKindPermission, sessionID: "s1", toolID: "p1"})
	d.registerAsk(&pendingAsk{kind: askKindPermission, sessionID: "s1", toolID: "p2"})

	if !d.hasPendingAskExcluding("s1", "p1") {
		t.Fatal("expected p2 to still count as pending when excluding p1")
	}
	d.dropAsk("s1", "p2")
	if d.hasPendingAskExcluding("s1", "p1") {
		t.Fatal("expected no remaining pending asks when excluding the only one")
	}
}

func TestComputerBarMainWindowFrontTracking(t *testing.T) {
	u := newComputerUI()
	if u.mainWindowFrontLocked() {
		t.Fatal("fresh computerUI should not report main window front")
	}
	u.setMainFocused(true)
	u.mu.Lock()
	front := u.mainWindowFrontLocked()
	u.mu.Unlock()
	if !front {
		t.Fatal("mainWindowFrontLocked should be true after setMainFocused(true)")
	}
	u.setMainFocused(false)
	u.mu.Lock()
	front = u.mainWindowFrontLocked()
	u.mu.Unlock()
	if front {
		t.Fatal("mainWindowFrontLocked should be false after setMainFocused(false)")
	}
}

func TestMobileComputerControlAndState(t *testing.T) {
	d := newTestApp()
	d.enterComputerMode("s1")
	t.Cleanup(func() {
		computer.EndOperation()
		d.exitComputerMode()
	})

	st := d.mobileComputerState()
	if !st.Mode || st.SessionID != "s1" {
		t.Fatalf("mobileComputerState = %+v, want Mode=true SessionID=s1", st)
	}

	if !computer.BeginOperation(computer.Window{ID: 7, App: "Safari"}, false) {
		t.Fatal("BeginOperation returned false")
	}
	computer.SetAction("正在点击…")

	st, code, msg := d.mobileComputerControl("pause", "")
	if code != 0 || msg != "" || !st.Paused || st.App != "Safari" {
		t.Fatalf("pause = (%+v, %d, %q), want paused Safari", st, code, msg)
	}

	// Empty correction text must be rejected with 400.
	if _, code, msg := d.mobileComputerControl("correct", "   "); code != 400 || msg != "bad_request" {
		t.Fatalf("empty correct = (%d, %q), want (400, bad_request)", code, msg)
	}

	st, code, msg = d.mobileComputerControl("correct", "点右边那个链接")
	if code != 0 || msg != "" || st.Paused {
		t.Fatalf("correct = (%+v, %d, %q), want unpaused", st, code, msg)
	}
	err := computer.WaitWhilePaused(context.Background())
	var corr *computer.Correction
	if !errors.As(err, &corr) || corr.Text != "点右边那个链接" {
		t.Fatalf("WaitWhilePaused = %v, want Correction(点右边那个链接)", err)
	}

	if _, code, msg := d.mobileComputerControl("unknown", ""); code != 400 || msg != "bad_request" {
		t.Fatalf("unknown action = (%d, %q), want (400, bad_request)", code, msg)
	}
}
