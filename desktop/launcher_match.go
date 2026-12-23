//go:build !headless

package main

import "github.com/monsterxx03/tachi/computer"

// 应用名的匹配规则搬到了 root module 的 computer 包（computer/apps_match.go）——桌面启动器的
// 排序和 ComputerLaunchApp 的工具候选走同一份规则。这里只留旧名字的别名，launcher.go 与
// launcher_test.go 照旧读得懂。
const (
	tierExact          = computer.TierExact
	tierPrefix         = computer.TierPrefix
	tierWord           = computer.TierWord
	tierContains       = computer.TierContains
	tierPinyinContains = computer.TierPinyinContains
	tierSubsequence    = computer.TierSubsequence
	minSubsequence     = computer.MinSubsequence
)

func (a *launcherApp) matchTier(q string) (int, bool) {
	return a.matcher.MatchTier(q)
}

func normalizeQuery(q string) string { return computer.NormalizeQuery(q) }
