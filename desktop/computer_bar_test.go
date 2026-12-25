package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"

	"github.com/monsterxx03/tachi/agent"
	"github.com/monsterxx03/tachi/computer"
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
