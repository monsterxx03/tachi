//go:build !headless

package main

import (
	"testing"

	"github.com/monsterxx03/tachi/computer"
)

// The keyword is the FIRST token, alone or followed by whitespace — a prefix match on the bytes
// would take 「电脑管家」 away from an app search.
func TestLauncherComputerQuery(t *testing.T) {
	cases := []struct {
		query string
		text  string
		ok    bool
	}{
		{"电脑", "", true},
		{"电脑模式", "", true},
		{"computer", "", true},
		{"COMPUTER", "", true},
		{"dm", "", true},
		{"  电脑  ", "", true},
		{"电脑 帮我找信号 2 第二集", "帮我找信号 2 第二集", true},
		{"电脑模式 帮我找", "帮我找", true},
		{"computer open safari", "open safari", true},
		{"电脑管家", "", false},
		{"电脑模式X", "", false},
		{"帮我 电脑", "", false},
		{"", "", false},
	}
	for _, c := range cases {
		text, ok := launcherComputerQuery(c.query)
		if ok != c.ok || text != c.text {
			t.Errorf("launcherComputerQuery(%q) = (%q, %v), want (%q, %v)", c.query, text, ok, c.text, c.ok)
		}
	}
}

// The row says which state the machine is in, in the same words the mockups pinned: ready, one or
// both grants missing, and already in the mode.
func TestLauncherComputerItem(t *testing.T) {
	full := computer.Permissions{Accessibility: true, ScreenCapture: true}
	none := computer.Permissions{}
	noAX := computer.Permissions{ScreenCapture: true}
	noSC := computer.Permissions{Accessibility: true}

	if _, ok := launcherComputerItem("", false, false, full); ok {
		t.Error("an unsupported build must not offer the row")
	}

	ready, ok := launcherComputerItem("", false, true, full)
	if !ok || ready.Kind != launcherKindComputer || ready.Name != "进入电脑模式" || ready.Detail != "⏎ 进入" || ready.Verb != "进入" || ready.Notice != "" {
		t.Errorf("ready row = %+v, ok=%v", ready, ok)
	}
	withText, ok := launcherComputerItem("帮我找信号 2 第二集", false, true, full)
	if !ok || withText.Name != "进入电脑模式并说：帮我找信号 2 第二集" {
		t.Errorf("sentence row = %+v, ok=%v", withText, ok)
	}
	inMode, ok := launcherComputerItem("", true, true, full)
	if !ok || inMode.Name != "正在电脑模式" || inMode.Detail != "⏎ 回到浮条" || inMode.Verb != "回到浮条" {
		t.Errorf("already-in-mode row = %+v, ok=%v", inMode, ok)
	}

	missing := []struct {
		perms computer.Permissions
		want  string
	}{
		{none, "需要先授权「辅助功能」和「屏幕录制」"},
		{noAX, "需要先授权「辅助功能」"},
		{noSC, "需要先授权「屏幕录制」"},
	}
	for _, m := range missing {
		it, ok := launcherComputerItem("帮我找", false, true, m.perms)
		if !ok || it.Detail != "⏎ 去系统设置" || it.Verb != "去系统设置" || it.Notice != m.want {
			t.Errorf("missing-grant row for %+v = %+v (notice %q), ok=%v; want notice %q", m.perms, it, it.Notice, ok, m.want)
		}
	}
}

// A launcher without a process behind it never offers the row: an entry that can only fail is
// worse than an empty list.
func TestLauncherListSkipsComputerRowWithoutDesk(t *testing.T) {
	l := newLauncher()
	l.apps = []*launcherApp{appFixture("Zed")}
	if items := l.list("电脑"); len(items) != 0 {
		t.Errorf("got %+v, want no rows", items)
	}
}
