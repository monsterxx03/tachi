package computer

import (
	"path"
	"strings"
)

// DefaultDenyApps 是硬红线：这些应用既不能操作也不能截图（窗口列表里也不出现）。
//
// 匹配的是 bundle id 的 glob（path.Match：`*` 匹配任意字符，bundle id 里没有 `/`）。
// 用户把 `computer.deny_apps` 写进 config.yaml 就整份替换掉这份默认清单——「只能在全局
// 配置文件里手工调整」就是它的意思：清单是用户的，代码只提供默认值。
var DefaultDenyApps = []string{
	"com.apple.Passwords",         // 密码（macOS 15+ 的 Passwords 应用）
	"com.apple.keychainaccess",    // 钥匙串访问
	"com.apple.systempreferences", // 系统设置：隐私与安全性、登录密码、Apple 账户都在里面
	"com.1password.*",
	"com.agilebits.*",
	"com.bitwarden.*",
	"com.lastpass.*",
	"com.dashlane.*",
}

// fixedDenyApps 永远生效，不受 computer.deny_apps 影响：Tachi 自己（设置页、权限规则、
// 审批卡都在它里面——AXPress 那条路不要求窗口在前台，放开它就能对着自己的确认卡点「允许」）
// 与系统授权/密码/生物识别弹窗。用户写了什么清单都去不掉这些。
var fixedDenyApps = []string{
	"com.monsterxx03.tachi.desktop",
	"com.apple.SecurityAgent",
	"com.apple.LocalAuthentication.UIAgent",
	"com.apple.CoreAuthenticationUI",
	"com.apple.authorizationhost*",
}

// DefaultDenyNames 是默认清单的另一半：应用名里带这些词就禁。
//
// 银行、证券、支付类应用没有稳定的 bundle id（各银行自己起名，还有版本换代），按名字里
// 的那几个词拦是唯一能覆盖它们的办法。它也只在用默认清单时生效——用户自己写了
// `computer.deny_apps`，那说的就是他列的那份。
var DefaultDenyNames = []string{"银行", "证券", "支付", "钱包", "密码", "Bank", "Securities", "Passwords", "Wallet"}

// Denied 回答一个应用是否踩了硬红线，以及踩的是哪条（给拒绝消息用）。
//
// 顺序：固定红线（永远）→ 默认清单（bundle id glob + 应用名关键词，永远）→ 用户在
// config.yaml 的 computer.deny_apps 里写的追加项。用户的清单是**追加**而不是替换：
// 一条删不掉默认清单，也删不掉 Tachi 自己/系统授权弹窗那两条固定红线。
func Denied(configured []string, app, bundle string) (reason string, denied bool) {
	if reason, denied := matchPatterns(fixedDenyApps, bundle); denied {
		return reason, true
	}
	if reason, denied := matchPatterns(DefaultDenyApps, bundle); denied {
		return reason, true
	}
	for _, word := range DefaultDenyNames {
		if word != "" && strings.Contains(app, word) {
			return "应用名包含「" + word + "」", true
		}
	}
	return matchPatterns(configured, bundle)
}

func matchPatterns(patterns []string, bundle string) (string, bool) {
	if bundle == "" {
		return "", false
	}
	for _, p := range patterns {
		if p == "" {
			continue
		}
		if ok, err := path.Match(p, bundle); err == nil && ok {
			return p, true
		}
	}
	return "", false
}
