package memory

import (
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Reverse-match scoring weights and thresholds.
//
// Second-leg automatic injection is intentionally strict (high-precision):
// a single distinctive trigger (weight 1.8) OR two normal triggers (2 x 1.0)
// clears the bar. Ambiguous queries inject nothing and let the main LLM use
// the thin catalog on demand.
const (
	triggerWeightSpecific = 1.8
	triggerWeightNormal   = 1.0
	autoMatchThreshold    = 1.8
	maxTriggersPerRecord  = 12
)

// genericStopTriggers are too broad to serve as reverse triggers: matching on
// "代码" or "file" would fire on nearly every user turn.
var genericStopTriggers = map[string]struct{}{
	"代码": {}, "文件": {}, "问题": {}, "设置": {}, "修复": {}, "功能": {}, "修改": {},
	"方案": {}, "优化": {}, "系统": {}, "测试": {}, "项目": {}, "界面": {}, "数据": {},
	"记录": {}, "用户": {}, "开发": {}, "工具": {}, "配置": {}, "模式": {}, "状态": {},
	"code": {}, "file": {}, "files": {}, "bug": {}, "fix": {}, "test": {}, "tests": {},
	"config": {}, "setting": {}, "settings": {}, "feature": {}, "issue": {}, "error": {},
	"system": {}, "project": {}, "user": {}, "tool": {}, "tools": {}, "update": {}, "change": {},
}

// NormalizeID normalizes an archive ID such as "p1", "#p1", or "P1" to "#p1".
func NormalizeID(id string) string {
	s := strings.ToLower(strings.TrimSpace(id))
	if s == "" {
		return ""
	}
	if !strings.HasPrefix(s, "#") {
		s = "#" + s
	}
	return s
}

// NormalizeTriggers cleans, deduplicates, and filters out overly generic or tiny triggers.
func NormalizeTriggers(triggers []string) []string {
	var out []string
	seen := make(map[string]struct{}, len(triggers))
	for _, raw := range triggers {
		t := strings.TrimSpace(raw)
		if t == "" {
			continue
		}
		lower := strings.ToLower(t)
		if utf8.RuneCountInString(lower) < 2 {
			continue
		}
		if _, generic := genericStopTriggers[lower]; generic {
			continue
		}
		if _, dup := seen[lower]; dup {
			continue
		}
		seen[lower] = struct{}{}
		out = append(out, t)
		if len(out) >= maxTriggersPerRecord {
			break
		}
	}
	return out
}

// MatchReverse performs second-leg reverse trigger matching against records.
// Instead of segmenting or LLM-extracting keywords from the user's message, it
// scans each record's pre-curated bilingual triggers against the raw query.
func MatchReverse(query string, records []MemoryRecord, domain string, exclude map[string]struct{}, limit int) []Entry {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" || len(records) == 0 || limit <= 0 {
		return nil
	}

	var hits []Entry
	for _, rec := range records {
		if _, skip := exclude[NormalizeID(rec.ID)]; skip {
			continue
		}
		score := scoreTriggersAgainstQuery(q, rec.Triggers)
		if score < autoMatchThreshold {
			continue
		}
		hits = append(hits, recordToEntry(rec, domain, score, "trigger"))
	}

	sortEntries(hits)
	if len(hits) > limit {
		hits = hits[:limit]
	}
	return hits
}

func scoreTriggersAgainstQuery(lowerQuery string, triggers []string) float64 {
	var total float64
	matched := make(map[string]struct{})
	for _, raw := range triggers {
		t := strings.ToLower(strings.TrimSpace(raw))
		if t == "" || utf8.RuneCountInString(t) < 2 {
			continue
		}
		if _, generic := genericStopTriggers[t]; generic {
			continue
		}
		if _, dup := matched[t]; dup {
			continue
		}
		if triggerMatchesQuery(lowerQuery, t) {
			matched[t] = struct{}{}
			if isHighSpecificityTrigger(t) {
				total += triggerWeightSpecific
			} else {
				total += triggerWeightNormal
			}
		}
	}
	return total
}

// triggerMatchesQuery matches ASCII triggers on word boundaries so "go" never
// hits "good" and "ui" never hits "build", while CJK/mixed triggers match as
// substrings.
func triggerMatchesQuery(lowerQuery, lowerTrigger string) bool {
	if isASCIIOnly(lowerTrigger) {
		return containsASCIIWord(lowerQuery, lowerTrigger)
	}
	return strings.Contains(lowerQuery, lowerTrigger)
}

func isASCIIOnly(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

func isASCIIWordByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_'
}

func containsASCIIWord(haystack, needle string) bool {
	if needle == "" || len(needle) > len(haystack) {
		return false
	}
	needStartBoundary := isASCIIWordByte(needle[0])
	needEndBoundary := isASCIIWordByte(needle[len(needle)-1])

	offset := 0
	for {
		idx := strings.Index(haystack[offset:], needle)
		if idx < 0 {
			return false
		}
		pos := offset + idx
		end := pos + len(needle)
		startOK := !needStartBoundary || pos == 0 || !isASCIIWordByte(haystack[pos-1])
		endOK := !needEndBoundary || end == len(haystack) || !isASCIIWordByte(haystack[end])
		if startOK && endOK {
			return true
		}
		offset = pos + 1
	}
}

func isHighSpecificityTrigger(lowerTrigger string) bool {
	if strings.ContainsAny(lowerTrigger, "./-_:@⌘⌥⌃⇧") {
		return true
	}
	if isASCIIOnly(lowerTrigger) {
		// Words like "tailnet", "wails", "bark", "ntfy", "sherpa", "jev" (3+ chars when technical?
		// Keep 3+ chars high-specificity only for non-common acronyms or 4+ chars generally).
		return len(lowerTrigger) >= 4 || lowerTrigger == "mcp" || lowerTrigger == "jev" || lowerTrigger == "acp" || lowerTrigger == "tui" || lowerTrigger == "cli" || lowerTrigger == "stt" || lowerTrigger == "vad" || lowerTrigger == "lsp"
	}
	return utf8.RuneCountInString(lowerTrigger) >= 3
}

// SearchLocal searches archive records for an explicit MemoryRecall(action="search")
// query. Unlike MatchReverse, it also searches titles and contents with a lower
// threshold because the LLM explicitly asked to search.
func SearchLocal(query string, records []MemoryRecord, domain string, limit int) []Entry {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" || len(records) == 0 || limit <= 0 {
		return nil
	}

	terms := extractSearchTerms(q)
	var hits []Entry
	for _, rec := range records {
		score := scoreTriggersAgainstQuery(q, rec.Triggers)
		lowerTitle := strings.ToLower(rec.Title)
		lowerContent := strings.ToLower(rec.Content)

		if strings.Contains(lowerTitle, q) {
			score += 2.5
		} else if strings.Contains(lowerContent, q) {
			score += 1.5
		}

		for _, term := range terms {
			if triggerMatchesQuery(lowerTitle, term) {
				score += 1.2
			}
			for _, tr := range rec.Triggers {
				if triggerMatchesQuery(strings.ToLower(tr), term) {
					score += 1.0
					break
				}
			}
			if triggerMatchesQuery(lowerContent, term) {
				score += 0.5
			}
		}

		if score <= 0 {
			continue
		}
		hits = append(hits, recordToEntry(rec, domain, score, "search"))
	}

	sortEntries(hits)
	if len(hits) > limit {
		hits = hits[:limit]
	}
	return hits
}

func extractSearchTerms(lowerQuery string) []string {
	var terms []string
	seen := make(map[string]struct{})
	add := func(s string) {
		s = strings.TrimSpace(s)
		if utf8.RuneCountInString(s) < 2 {
			return
		}
		if _, dup := seen[s]; dup {
			return
		}
		seen[s] = struct{}{}
		terms = append(terms, s)
	}

	// Split into ASCII tokens and contiguous CJK runs.
	var asciiBuf strings.Builder
	var cjkRun []rune
	flushASCII := func() {
		if asciiBuf.Len() > 0 {
			add(asciiBuf.String())
			asciiBuf.Reset()
		}
	}
	flushCJK := func() {
		if len(cjkRun) == 0 {
			return
		}
		add(string(cjkRun))
		if len(cjkRun) > 2 {
			for i := 0; i+2 <= len(cjkRun); i++ {
				add(string(cjkRun[i : i+2]))
			}
		}
		cjkRun = cjkRun[:0]
	}

	for _, r := range lowerQuery {
		switch {
		case unicode.Is(unicode.Han, r):
			flushASCII()
			cjkRun = append(cjkRun, r)
		case r < utf8.RuneSelf && (unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-' || r == '.'):
			flushCJK()
			asciiBuf.WriteRune(r)
		default:
			flushASCII()
			flushCJK()
		}
	}
	flushASCII()
	flushCJK()
	return terms
}

func recordToEntry(rec MemoryRecord, domain string, score float64, matchedBy string) Entry {
	ts := rec.UpdatedAt.Unix()
	if rec.UpdatedAt.IsZero() {
		ts = rec.CreatedAt.Unix()
	}
	return Entry{
		ID:        rec.ID,
		Domain:    domain,
		Title:     rec.Title,
		Content:   rec.Content,
		Triggers:  rec.Triggers,
		Timestamp: ts,
		Score:     score,
		MatchedBy: matchedBy,
	}
}

func sortEntries(entries []Entry) {
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].Score != entries[j].Score {
			return entries[i].Score > entries[j].Score
		}
		if entries[i].Timestamp != entries[j].Timestamp {
			return entries[i].Timestamp > entries[j].Timestamp
		}
		return entries[i].ID < entries[j].ID
	})
}
