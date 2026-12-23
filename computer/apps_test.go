package computer

import "testing"

func TestRankApps(t *testing.T) {
	apps := []AppInfo{
		{Name: "Alpha", Bundle: "com.example.Alpha", Path: "/Applications/Alpha.app"},
		{Name: "Alpha_test", Bundle: "com.example.Alpha.testing", Path: "/Applications/Alpha_test.app"},
		{Name: "Google Chrome", Bundle: "com.google.Chrome", Path: "/Applications/Google Chrome.app"},
		{Name: "备忘录", Bundle: "com.apple.Notes", Path: "/System/Applications/Notes.app"},
	}
	cases := []struct {
		query string
		first string
	}{
		{"ALPHA_TEST", "Alpha_test"}, // 大小写不敏感
		{"alpha test", "Alpha_test"}, // 空格/下划线不敏感（compact 等值）
		{"alphatest", "Alpha_test"},
		{"gc", "Google Chrome"}, // 词首字母
		{"chrome", "Google Chrome"},
		{"com.google.Chrome", "Google Chrome"}, // bundle id 作为别名
		{"备忘录", "备忘录"},
		{"beiwanglu", "备忘录"}, // 拼音
	}
	for _, c := range cases {
		got := RankApps(apps, c.query)
		if len(got) == 0 || got[0].Name != c.first {
			t.Errorf("RankApps(%q) first = %+v, want %q", c.query, got, c.first)
		}
	}
	if got := RankApps(apps, ""); len(got) != 0 {
		t.Errorf("empty query should match nothing: %+v", got)
	}
	if got := RankApps(apps, "zzz-no-such-app"); len(got) != 0 {
		t.Errorf("garbage query should match nothing: %+v", got)
	}
}

// 匹配规则从桌面启动器搬来：这几个用例跟 launcher_test.go 里的是同一份口径。
func TestPinyinForms(t *testing.T) {
	cases := []struct {
		name     string
		initials string
		primary  string
		also     []string
	}{
		{name: "微信", initials: "wx", primary: "weixin"},
		{name: "哔哩哔哩", initials: "blbl", primary: "bilibili"},
		{name: "IINA", initials: "iina", primary: "iina"},
		{name: "Google Chrome", initials: "googlechrome", primary: "googlechrome"},
		{name: "微信 WeChat", initials: "wxwechat", primary: "weixinwechat"},
		{name: "网易云音乐", initials: "wyyyl", primary: "wangyiyunyinle", also: []string{"wangyiyunyinyue"}},
	}
	for _, c := range cases {
		forms := pinyinFormsOf(c.name)
		if forms.initials != c.initials {
			t.Errorf("pinyinFormsOf(%q).initials = %q, want %q", c.name, forms.initials, c.initials)
		}
		if len(forms.variants) == 0 || forms.variants[0] != c.primary {
			t.Errorf("pinyinFormsOf(%q).variants = %v, want the first to be %q", c.name, forms.variants, c.primary)
		}
		for _, want := range c.also {
			found := false
			for _, variant := range forms.variants {
				if variant == want {
					found = true
					break
				}
			}
			if !found {
				t.Errorf("pinyinFormsOf(%q).variants = %v, want it to include %q", c.name, forms.variants, want)
			}
		}
	}
}

func TestWordInitials(t *testing.T) {
	cases := map[string]string{
		"Google Chrome":          "gc",
		"Visual Studio Code":     "vsc",
		"IntelliJ IDEA Ultimate": "iiu",
		"iTerm2":                 "i",
		"1Password":              "1",
		"System Settings":        "ss",
		"Obsidian":               "o",
	}
	for name, want := range cases {
		if got := wordInitials(name); got != want {
			t.Errorf("wordInitials(%q) = %q, want %q", name, got, want)
		}
	}
}
