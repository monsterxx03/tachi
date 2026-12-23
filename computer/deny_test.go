package computer

import "testing"

func TestDeniedDefaultList(t *testing.T) {
	cases := []struct {
		app, bundle string
		want        bool
	}{
		{"1Password", "com.1password.1password", true},
		{"密码", "com.apple.Passwords", true},
		{"钥匙串访问", "com.apple.keychainaccess", true},
		{"系统设置", "com.apple.systempreferences", true},
		{"Tachi", "com.monsterxx03.tachi.desktop", true},
		{"招商银行", "com.cmbchina.unknown", true},
		{"支付宝", "com.alipay.mac", true},
		{"备忘录", "com.apple.Notes", false},
		{"Safari", "com.apple.Safari", false},
		{"", "", false},
	}
	for _, c := range cases {
		if _, got := Denied(nil, c.app, c.bundle); got != c.want {
			t.Errorf("Denied(%q, %q) = %v, want %v", c.app, c.bundle, got, c.want)
		}
	}
}

func TestDeniedConfiguredAppendsToDefaults(t *testing.T) {
	// 用户写了清单：是在默认清单之外追加，不是替换。
	reason, got := Denied([]string{"com.apple.Notes"}, "备忘录", "com.apple.Notes")
	if !got || reason != "com.apple.Notes" {
		t.Errorf("configured deny missed: got %v reason %q", got, reason)
	}
	// 默认清单照样生效（密码管理器、系统设置、银行名关键词）。
	if _, got := Denied([]string{"com.apple.Notes"}, "1Password", "com.1password.1password"); !got {
		t.Error("user list must not remove the default password-manager rules")
	}
	if _, got := Denied([]string{"com.apple.Notes"}, "招商银行", "com.cmbchina.unknown"); !got {
		t.Error("default name hints must still apply next to a user list")
	}
	// 固定红线（Tachi 自己、系统授权弹窗）任何清单都去不掉：空列表、用户清单都不行。
	for _, configured := range [][]string{nil, {}, {"com.apple.Notes"}} {
		if _, got := Denied(configured, "Tachi", "com.monsterxx03.tachi.desktop"); !got {
			t.Errorf("configured=%v: Tachi itself must stay on the fixed red line", configured)
		}
		if _, got := Denied(configured, "SecurityAgent", "com.apple.SecurityAgent"); !got {
			t.Errorf("configured=%v: the system authorization dialog must stay on the fixed red line", configured)
		}
	}
}

func TestDeniedGlob(t *testing.T) {
	if _, got := Denied([]string{"com.example.*"}, "X", "com.example.foo"); !got {
		t.Error("glob should match")
	}
	if _, got := Denied([]string{"com.example.*"}, "X", "com.other.foo"); got {
		t.Error("glob must not match another bundle")
	}
	// 非法的 glob 不 panic、不匹配。
	if _, got := Denied([]string{"["}, "X", "com.example.foo"); got {
		t.Error("invalid pattern must not match")
	}
}
