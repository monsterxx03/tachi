//go:build darwin && cgo

package computer

import "testing"

func TestTitlesCompat(t *testing.T) {
	cases := []struct {
		name string
		ax   string
		want string
		ok   bool
	}{
		{
			name: "chrome playing audio",
			ax:   "2027，让 AI定制你的 Mac 桌面🙋♂️_哔哩哔哩_bilibili - 正在播放音频 - Google Chrome",
			want: "“2027，让 AI定制你的 Mac 桌面🙋♂️_哔哩哔哩_bilibili”🔊",
			ok:   true,
		},
		{
			name: "chrome muted audio",
			ax:   "Example Video - Audio muted - Google Chrome",
			want: `"Example Video"🔇`,
			ok:   true,
		},
		{
			name: "notes suffix",
			ax:   "iCloud全部备忘录 – 65个备忘录",
			want: "iCloud全部备忘录",
			ok:   true,
		},
		{
			name: "exact match",
			ax:   "Safari浏览器",
			want: "Safari浏览器",
			ok:   true,
		},
		{
			name: "unrelated windows",
			ax:   "Settings",
			want: "“2027，让 AI定制你的 Mac 桌面🙋♂️_哔哩哔哩_bilibili”🔊",
			ok:   false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := nativeTitlesCompat(tc.ax, tc.want); got != tc.ok {
				t.Errorf("nativeTitlesCompat(%q, %q) = %v, want %v", tc.ax, tc.want, got, tc.ok)
			}
		})
	}
}

func TestFocusedWindowMatchesByWindowID(t *testing.T) {
	if !Status().Accessibility {
		t.Skip("accessibility not granted on this machine")
	}
	pid := FrontmostPID()
	if pid <= 0 {
		t.Skip("no frontmost app")
	}
	wins, err := Windows()
	if err != nil {
		t.Fatalf("Windows: %v", err)
	}
	var front *Window
	for i := range wins {
		if wins[i].PID == pid && wins[i].Layer == 0 && wins[i].OnScreen {
			front = &wins[i]
			break
		}
	}
	if front == nil {
		t.Skip("no normal on-screen window for frontmost app")
	}
	if !FocusedWindowMatches(*front) {
		t.Skip("frontmost app's top window is not its AXFocusedWindow right now")
	}

	// 即使窗口服务器标题被改成完全不相等的形态（模拟 Chrome 播音频加引号+小喇叭或页面切标题），
	// 只要 CGWindowID 一致，仍应判定为同一个焦点窗口。
	renamed := *front
	renamed.Title = "“完全不一样的标题”🔊"
	if !FocusedWindowMatches(renamed) {
		t.Errorf("FocusedWindowMatches must match by CGWindowID %d even when title differs", renamed.ID)
	}

	// 换成不存在的 window_id 时，必须拒绝（不能错认成别的窗口）。
	wrongID := *front
	wrongID.ID = 0x7fffffff
	if FocusedWindowMatches(wrongID) {
		t.Errorf("FocusedWindowMatches must reject a different CGWindowID")
	}
}
