package computer

import (
	"strings"
	"unicode"

	"github.com/mozillazg/go-pinyin"
)

// 应用名的匹配规则（从桌面启动器搬来的同一套）——启动器的排序与 ComputerLaunchApp 的
// 候选排序都走这里，不再各有一份。
//
// The tiers are ORDERED, and that order is the whole design: what a person types first is the
// beginning of a name ("chr" for Chrome), and a row that matches at the start must never sit below
// one that merely contains those letters somewhere. Usage only breaks ties INSIDE a tier.
const (
	// TierExact is the name itself (or an alias) — 「微信」 typed exactly.
	TierExact = 6
	// TierPrefix is a name that starts with what was typed.
	TierPrefix = 5
	// TierWord is the beginning of a word inside a multi-word name ("chr" → Google Chrome,
	// "gc" → Google Chrome), the start of the pinyin (wx → 微信), or the start of the initials.
	TierWord = 4
	// TierContains is a name with the query somewhere inside it.
	TierContains = 3
	// TierPinyinContains is a match inside the pinyin/initials rather than the name.
	TierPinyinContains = 2
	// TierSubsequence is the letters in order but not together ("gchrm" → Google Chrome).
	TierSubsequence = 1
)

// MinSubsequence is the shortest query the loose tier will answer: one letter matches nearly
// every app, and a list where everything matches is a list that says nothing.
const MinSubsequence = 2

// Matcher is one app's matchable names and derived keys (pinyin, words, initials), prepared once.
type Matcher struct {
	nameLower      string
	aliasesLower   []string
	compactName    string
	compactAliases []string
	pinyinInitials string
	pinyinVariants []string
	words          []string
	wordInitials   string
}

// NewMatcher prepares an app's name and aliases for matching. aliases usually carry the bundle
// name and other spellings; the launch tool also passes the bundle id as an alias so a bundle id
// is found the same way.
func NewMatcher(name string, aliases []string) Matcher {
	m := Matcher{nameLower: strings.ToLower(name), compactName: compactAppName(name)}
	m.aliasesLower = make([]string, 0, len(aliases))
	m.compactAliases = make([]string, 0, len(aliases))
	for _, alias := range aliases {
		m.aliasesLower = append(m.aliasesLower, strings.ToLower(alias))
		m.compactAliases = append(m.compactAliases, compactAppName(alias))
	}
	forms := pinyinFormsOf(name)
	m.pinyinInitials = forms.initials
	m.pinyinVariants = forms.variants
	m.words = nameWords(name)
	m.wordInitials = wordInitials(name)
	return m
}

// CompactAppName folds the differences a person does not think about when naming an app: case,
// spaces, tabs, underscores, dashes and dots ("Alpha_test" / "alpha test" → "alphatest").
// Matching uses it internally; callers that compare a window's app name against an AppInfo use it
// too so both sides agree on what counts as the same name.
func CompactAppName(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		switch r {
		case ' ', '\t', '_', '-', '.', '·', '　':
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func compactAppNameList(values []string) string { return strings.Join(values, "") }

func compactAppName(s string) string { return CompactAppName(s) }

// MatchTier reports how well an app answers a query, and whether it answers at all. q must
// already be normalized (lower-cased, trimmed — see NormalizeQuery).
func (m *Matcher) MatchTier(q string) (int, bool) {
	if q == "" {
		return TierExact, true
	}
	cq := compactAppName(q)
	if m.nameLower == q {
		return TierExact, true
	}
	for _, alias := range m.aliasesLower {
		if alias == q {
			return TierExact, true
		}
	}
	if cq != "" {
		if m.compactName == cq {
			return TierExact, true
		}
		for _, alias := range m.compactAliases {
			if alias == cq {
				return TierExact, true
			}
		}
	}
	if strings.HasPrefix(m.nameLower, q) {
		return TierPrefix, true
	}
	for _, alias := range m.aliasesLower {
		if strings.HasPrefix(alias, q) {
			return TierPrefix, true
		}
	}
	if cq != "" {
		if strings.HasPrefix(m.compactName, cq) {
			return TierPrefix, true
		}
		for _, alias := range m.compactAliases {
			if strings.HasPrefix(alias, cq) {
				return TierPrefix, true
			}
		}
	}
	if strings.HasPrefix(m.pinyinInitials, q) || strings.HasPrefix(m.wordInitials, q) {
		return TierWord, true
	}
	for _, word := range m.words {
		if strings.HasPrefix(word, q) {
			return TierWord, true
		}
	}
	for _, variant := range m.pinyinVariants {
		if strings.HasPrefix(variant, q) {
			return TierWord, true
		}
	}
	if strings.Contains(m.nameLower, q) {
		return TierContains, true
	}
	for _, alias := range m.aliasesLower {
		if strings.Contains(alias, q) {
			return TierContains, true
		}
	}
	if cq != "" {
		if strings.Contains(m.compactName, cq) {
			return TierContains, true
		}
		for _, alias := range m.compactAliases {
			if strings.Contains(alias, cq) {
				return TierContains, true
			}
		}
	}
	if strings.Contains(m.pinyinInitials, q) || strings.Contains(m.wordInitials, q) {
		return TierPinyinContains, true
	}
	for _, variant := range m.pinyinVariants {
		if strings.Contains(variant, q) {
			return TierPinyinContains, true
		}
	}
	if len([]rune(cq)) >= MinSubsequence && (isSubsequence(cq, m.compactName) || isSubsequence(cq, compactAppNameList(m.compactAliases)) || isSubsequence(cq, m.pinyinInitials)) {
		return TierSubsequence, true
	}
	return 0, false
}

// isSubsequence reports whether every rune of q appears in s, in order. Both must be lower-case.
func isSubsequence(q, s string) bool {
	qr := []rune(q)
	i := 0
	for _, r := range s {
		if i == len(qr) {
			return true
		}
		if r == qr[i] {
			i++
		}
	}
	return i == len(qr)
}

// pinyinArgs is the style names are converted with: no tones, and EVERY reading of a heteronym —
// the one the dictionary lists first is not always the one the app's name uses (音乐 is
// 「yinyue」, not 「yinle」).
var pinyinArgs = func() pinyin.Args {
	args := pinyin.NewArgs()
	args.Style = pinyin.Normal
	args.Heteronym = true
	return args
}()

// maxPinyinVariants bounds the readings a name is expanded into.
const maxPinyinVariants = 24

// pinyinForms is what a pinyin-typing reader might have typed for one name.
type pinyinForms struct {
	initials string
	variants []string
}

// pinyinFormsOf converts a name into those forms. Latin letters and digits are kept in both.
func pinyinFormsOf(name string) pinyinForms {
	readings := make([][]string, 0, len(name))
	var initials strings.Builder
	for _, r := range name {
		if unicode.Is(unicode.Han, r) {
			if pronunciations := pinyin.SinglePinyin(r, pinyinArgs); len(pronunciations) > 0 {
				lowered := make([]string, 0, len(pronunciations))
				for _, pronunciation := range pronunciations {
					if pronunciation != "" {
						lowered = append(lowered, strings.ToLower(pronunciation))
					}
				}
				if len(lowered) > 0 {
					readings = append(readings, lowered)
					initials.WriteString(lowered[0][:1])
					continue
				}
			}
		}
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			lower := string(unicode.ToLower(r))
			readings = append(readings, []string{lower})
			initials.WriteString(lower)
		}
	}

	if combinations(readings) > maxPinyinVariants {
		for i, choices := range readings {
			readings[i] = choices[:1]
		}
	}
	variants := []string{""}
	for _, choices := range readings {
		next := make([]string, 0, len(variants)*len(choices))
		for _, prefix := range variants {
			for _, choice := range choices {
				next = append(next, prefix+choice)
			}
		}
		variants = next
	}
	return pinyinForms{initials: initials.String(), variants: dedupe(variants)}
}

func combinations(readings [][]string) int {
	total := 1
	for _, choices := range readings {
		total *= len(choices)
		if total > maxPinyinVariants {
			return total
		}
	}
	return total
}

// nameWords is a name's words, lower-cased — 「Google Chrome」 is matched by "chrome" through
// these, which is the word a reader means when the bundle name carries a vendor prefix.
func nameWords(name string) []string {
	words := make([]string, 0, 4)
	var current strings.Builder
	flush := func() {
		if current.Len() > 0 {
			words = append(words, current.String())
			current.Reset()
		}
	}
	for _, r := range name {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			current.WriteRune(unicode.ToLower(r))
			continue
		}
		flush()
	}
	flush()
	return words
}

// wordInitials is the first letter of each word — "Google Chrome" → "gc".
func wordInitials(name string) string {
	var b strings.Builder
	for _, word := range nameWords(name) {
		b.WriteString(word[:1])
	}
	return b.String()
}

func dedupe(values []string) []string {
	seen := make(map[string]bool, len(values))
	out := values[:0]
	for _, value := range values {
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		out = append(out, value)
	}
	return out
}

// NormalizeQuery is what every comparison is made against: what a person typed, trimmed and
// lower-cased. Chinese is left as it is (case does not apply), which is what makes 「微信」 work
// without a special path.
func NormalizeQuery(q string) string {
	return strings.ToLower(strings.TrimSpace(q))
}
