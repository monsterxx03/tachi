package computer

import "sort"

// AppIdentity is what a bundle calls itself: display name, aliases and bundle id (shared by the
// desktop launcher's catalog and ComputerLaunchApp).
type AppIdentity struct {
	Name     string   `json:"name"`
	Aliases  []string `json:"aliases,omitempty"`
	BundleID string   `json:"bundleId,omitempty"`
	// Stamp is the modification time of the Info.plist this entry was read from — an app update
	// rewrites it, which is how a cached entry is noticed to be stale.
	Stamp int64 `json:"stamp,omitempty"`
}

// AppInfo is one installed application bundle (see InstalledApps).
type AppInfo struct {
	Name    string   `json:"name"`
	Aliases []string `json:"aliases,omitempty"`
	Bundle  string   `json:"bundle"`
	Path    string   `json:"path"`
}

// RankedApp is an AppInfo with its match tier for one query (higher is better, see TierExact..).
type RankedApp struct {
	AppInfo
	Score int
}

// RankApps scores installed apps against a query using the SAME matcher as the desktop launcher
// (computer.NewMatcher / MatchTier): case/space/underscore/dot-insensitive exact, prefix, word
// initials, pinyin (beiwanglu → 备忘录), substring, subsequence, plus bundle id as an alias.
// Best tier first; ties go to the shorter name then alphabetical (callers decide if a tie is
// ambiguous).
func RankApps(apps []AppInfo, query string) []RankedApp {
	q := NormalizeQuery(query)
	if q == "" {
		return nil
	}
	var ranked []RankedApp
	for _, a := range apps {
		aliases := a.Aliases
		if a.Bundle != "" {
			aliases = append(append([]string{}, aliases...), a.Bundle)
		}
		m := NewMatcher(a.Name, aliases)
		tier, ok := m.MatchTier(q)
		if !ok || tier <= 0 {
			continue
		}
		ranked = append(ranked, RankedApp{AppInfo: a, Score: tier})
	}
	sort.SliceStable(ranked, func(i, j int) bool {
		if ranked[i].Score != ranked[j].Score {
			return ranked[i].Score > ranked[j].Score
		}
		li, lj := len([]rune(ranked[i].Name)), len([]rune(ranked[j].Name))
		if li != lj {
			return li < lj
		}
		return ranked[i].Name < ranked[j].Name
	})
	return ranked
}
