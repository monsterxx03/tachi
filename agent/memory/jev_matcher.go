package memory

import (
	"context"
	"errors"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/monsterxx03/tachi/agent/memory/jevmatch"
	"github.com/monsterxx03/tachi/config"
	"github.com/monsterxx03/tachi/llm"
	"github.com/monsterxx03/tachi/pkg/jev"
	"github.com/monsterxx03/tachi/pkg/logger"
	"github.com/monsterxx03/tachi/pkg/strutil"
)

const (
	jevMemoryMaxQuestions  = 500
	defaultJevMemoryBudget = 6 * time.Second
)

// JevMatcher scores archive candidates against a query using TypeSafe Jev.
// Follows docs/agents/jev.md:
//   - Always degrades to local matching on error or timeout
//   - Chunks by cfg.Jev.QuestionsPerRequest()
//   - Logs one INFO line with sorted answers ("#p1=0.912, #p2=-")
//   - Records every call into llm.UsageRecorder via llm.RecordJevUsage
type JevMatcher struct {
	judge     jev.Judge
	cfg       *config.Config
	usage     *llm.UsageRecorder
	sessionID func() string
	budget    time.Duration
	logger    *logger.Logger
}

// NewJevMatcher builds a JevMatcher. Returns nil when judge is nil.
func NewJevMatcher(judge jev.Judge, cfg *config.Config, usage *llm.UsageRecorder, sessionID func() string, budget time.Duration, l *logger.Logger) *JevMatcher {
	if judge == nil {
		return nil
	}
	if budget <= 0 {
		budget = defaultJevMemoryBudget
	}
	return &JevMatcher{
		judge:     judge,
		cfg:       cfg,
		usage:     usage,
		sessionID: sessionID,
		budget:    budget,
		logger:    l,
	}
}

type domainRecord struct {
	domain string
	rec    MemoryRecord
}

// Score evaluates candidates against query and returns entries clearing threshold.
func (m *JevMatcher) Score(ctx context.Context, query string, candidates []domainRecord, threshold float64, limit int) ([]Entry, error) {
	if m == nil || m.judge == nil {
		return nil, errors.New("jev memory matcher not configured")
	}
	if len(candidates) == 0 || limit <= 0 {
		return nil, nil
	}

	sorted := make([]domainRecord, len(candidates))
	copy(sorted, candidates)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].rec.ID < sorted[j].rec.ID })

	if len(sorted) > jevMemoryMaxQuestions {
		sorted = sorted[:jevMemoryMaxQuestions]
	}

	evalCtx, cancel := context.WithTimeout(ctx, m.budget)
	defer cancel()

	per := m.questionsPerRequest()
	chunks := (len(sorted) + per - 1) / per
	probs := make(map[string]float64, len(sorted))

	for start := 0; start < len(sorted); {
		end := min(start+per, len(sorted))
		chunk := sorted[start:end]
		questions := make(map[string]jev.Question, len(chunk))
		for _, c := range chunk {
			questions[c.rec.ID] = jevmatch.Question(jevmatch.Candidate{
				ID:       c.rec.ID,
				Domain:   c.domain,
				Title:    c.rec.Title,
				Triggers: c.rec.Triggers,
			})
		}

		resp, err := m.judge.Evaluate(evalCtx, query, questions)
		if err != nil {
			return nil, err
		}
		m.logAnswers(evalCtx, query, chunk, resp, start/per+1, chunks, threshold)
		m.recordUsage(evalCtx, resp)

		for _, c := range chunk {
			if a, ok := resp.Answers[c.rec.ID]; ok && a.Noul != nil {
				probs[c.rec.ID] = *a.Noul
			}
		}
		start = end
	}

	var hits []Entry
	for _, c := range sorted {
		p, ok := probs[c.rec.ID]
		if !ok || p < threshold {
			continue
		}
		hits = append(hits, recordToEntry(c.rec, c.domain, p, "jev"))
	}
	sortEntries(hits)
	if len(hits) > limit {
		hits = hits[:limit]
	}
	return hits, nil
}

func (m *JevMatcher) questionsPerRequest() int {
	if m.cfg == nil {
		return config.JevConfig{}.QuestionsPerRequest()
	}
	return m.cfg.Jev.QuestionsPerRequest()
}

func (m *JevMatcher) logAnswers(ctx context.Context, query string, chunk []domainRecord, resp *jev.Response, idx, total int, threshold float64) {
	if resp == nil {
		return
	}
	l := m.logger
	if l == nil {
		l = logger.FromContext(ctx)
	}
	l.Info(ctx, "Memory: jev judged archive candidates",
		"query", strutil.Truncate(query, 120),
		"model", resp.Model,
		"chunk", strconv.Itoa(idx)+"/"+strconv.Itoa(total),
		"questions", len(chunk),
		"threshold", threshold,
		"input_tokens", resp.Usage.InputTokens,
		"output_tokens", resp.Usage.OutputTokens,
		"answers", formatJevAnswers(chunk, resp))
}

func formatJevAnswers(chunk []domainRecord, resp *jev.Response) string {
	type scored struct {
		id  string
		p   float64
		got bool
	}
	list := make([]scored, 0, len(chunk))
	for _, c := range chunk {
		s := scored{id: c.rec.ID}
		if a, ok := resp.Answers[c.rec.ID]; ok && a.Noul != nil {
			s.p, s.got = *a.Noul, true
		}
		list = append(list, s)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].got != list[j].got {
			return list[i].got
		}
		if list[i].p != list[j].p {
			return list[i].p > list[j].p
		}
		return list[i].id < list[j].id
	})
	var b strings.Builder
	for i, s := range list {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(s.id)
		b.WriteByte('=')
		if !s.got {
			b.WriteByte('-')
			continue
		}
		b.WriteString(strconv.FormatFloat(s.p, 'f', 3, 64))
	}
	return b.String()
}

func (m *JevMatcher) recordUsage(ctx context.Context, resp *jev.Response) {
	if m.usage == nil || resp == nil {
		return
	}
	var jevCfg config.JevConfig
	if m.cfg != nil {
		jevCfg = m.cfg.Jev
	}
	sid := ""
	if m.sessionID != nil {
		sid = m.sessionID()
	}
	err := llm.RecordJevUsage(m.usage, jevCfg, llm.USDToCNYRate(m.cfg), m.judge.Model(),
		sid, resp.Usage.InputTokens, resp.Usage.OutputTokens, time.Now())
	if err != nil && m.logger != nil {
		m.logger.Warn(ctx, "Memory: jev usage not recorded", "err", err)
	}
}
