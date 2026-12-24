package main

import (
	"testing"

	"github.com/wailsapp/wails/v3/pkg/application"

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
