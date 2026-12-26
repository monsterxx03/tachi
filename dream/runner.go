package dream

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/monsterxx03/tachi/agent"
	"github.com/monsterxx03/tachi/agent/memory"
	"github.com/monsterxx03/tachi/config"
	"github.com/monsterxx03/tachi/llm"
	"github.com/monsterxx03/tachi/pkg/logger"
	"github.com/monsterxx03/tachi/session"
)

// RunConfig holds the parameters needed to execute a dream consolidation or migration run.
type RunConfig struct {
	FallbackProvider llm.Provider
	DreamProvider    string
	Config           *config.Config
	Recorder         *llm.UsageRecorder
	MaxIter          int // kept for config compatibility; single-call dream ignores it
	MaxTokens        int
	MaxMessageChars  int
	Logger           *logger.Logger
	OnProgress       func(string) // optional human-readable progress callback (CLI / /dream)
}

// RunDream runs one lightweight consolidation pass for plan.
//
// If the domain still has unmigrated legacy files, it runs MigrateDomain first
// so every machine upgrades seamlessly without manual steps.
func RunDream(ctx context.Context, plan Plan, cfg RunConfig, loadMessages func(id string) ([]session.Message, error)) (State, error) {
	l := cfg.Logger
	if l == nil {
		l = logger.Default()
	}
	l = l.With("source", "dream:run")

	provider, err := resolveAndWrapProvider(cfg)
	if err != nil {
		return State{}, err
	}

	globalDir := filepath.Join(config.BaseDir(), "memory")
	_ = EnsureMemoryDir(globalDir)
	_ = EnsureMemoryDir(plan.Group.MemoryRoot)

	// Step 0: automatic one-time legacy migration if needed.
	var migratedState State
	effectiveLastState := plan.LastState
	if memory.NeedsMigration(plan.Group.MemoryRoot) {
		l.Info(ctx, "legacy memory detected — running automatic cleanup migration",
			"domain", plan.Group.Domain, "memory_root", plan.Group.MemoryRoot)
		mres, merr := migrateDomainUnlocked(ctx, MigrateOptions{
			Domain:     plan.Group.Domain,
			Root:       plan.Group.Root,
			MemoryRoot: plan.Group.MemoryRoot,
			GlobalDir:  globalDir,
			RunConfig:  cfg,
		}, provider)
		if merr != nil {
			l.Error(ctx, "automatic legacy migration failed", merr, "domain", plan.Group.Domain)
			return State{}, merr
		}
		// Reload state.json because migration carries over legacy last_dream_at
		// and session_watermarks from last_dream.json — preventing this pass from
		// re-dreaming months of already-consolidated sessions.
		effectiveLastState = LoadState(plan.Group.MemoryRoot)
		migratedState.Migrated = true
		migratedState.MigratedAt = time.Now()
		migratedState.MigrationSummary = mres.Summary()
	}

	// Capture snapshotAt BEFORE reading profiles, archives, or sessions so:
	//   1. Any live chat edit made while Dream thinks is protected by conflictGuard.
	//   2. Any message arriving after snapshotAt stays eligible for the next Dream.
	snapshotAt := time.Now()

	summaryBudget := 0
	pruneStaleDays := 60
	if cfg.Config != nil {
		summaryBudget = cfg.Config.Dream.MaxSummaryChars
		if cfg.Config.Memory.PruneStaleDays > 0 {
			pruneStaleDays = cfg.Config.Memory.PruneStaleDays
		}
	}

	summaries, through := buildSessionSummaries(
		plan.ActiveSessions, loadMessages, effectiveLastState, cfg.MaxMessageChars, summaryBudget, snapshotAt, l)

	if len(summaries) == 0 {
		st := migratedState
		st.LastDreamAt = snapshotAt
		if !effectiveLastState.LastDreamAt.IsZero() && len(through) == 0 {
			st.LastDreamAt = effectiveLastState.LastDreamAt
		}
		st.SessionWatermarks = mergeWatermarks(effectiveLastState.SessionWatermarks, through)
		return st, nil
	}

	globalProfile, _ := memory.ReadProfile(globalDir)
	globalArchive, _ := memory.ReadArchive(globalDir)
	var projectProfile []string
	var projectArchive *memory.ArchiveData
	if plan.Group.Domain == memory.DomainProject {
		projectProfile, _ = memory.ReadProfile(plan.Group.MemoryRoot)
		projectArchive, _ = memory.ReadArchive(plan.Group.MemoryRoot)
	}

	sysPrompt, userPrompt := BuildDreamPrompts(
		plan, globalProfile, globalArchive, projectProfile, projectArchive,
		summaries, cfg.MaxMessageChars, pruneStaleDays,
	)

	callCtx := llm.WithUsageKind(ctx, llm.UsageKindDream)
	maxTokens := dreamMaxOutputTokens(cfg.MaxTokens)
	content, err := chatComplete(callCtx, provider, []llm.Message{
		{Role: "system", Content: sysPrompt},
		{Role: "user", Content: userPrompt},
	}, llm.ChatOptions{
		MaxTokens: maxTokens,
		Thinking:  new(false),
	})
	if err != nil {
		return State{}, fmt.Errorf("dream llm call: %w", err)
	}

	out, err := ParseConsolidationOutput(content)
	if err != nil {
		return State{}, err
	}

	// Tag source on all ops and apply with snapshotAt conflict protection.
	tagOpsSource(out.GlobalOps, "dream")
	tagOpsSource(out.ProjectOps, "dream")

	var totalAdded, totalUpdated, totalDeleted int
	if len(out.GlobalOps) > 0 {
		s, err := memory.ApplyOps(ctx, globalDir, memory.IDPrefixGlobal, out.GlobalOps, snapshotAt)
		if err != nil {
			return State{}, fmt.Errorf("dream apply global ops: %w", err)
		}
		totalAdded += s.Added
		totalUpdated += s.Updated
		totalDeleted += s.Deleted
	}
	if plan.Group.Domain == memory.DomainProject && len(out.ProjectOps) > 0 {
		s, err := memory.ApplyOps(ctx, plan.Group.MemoryRoot, memory.IDPrefixProject, out.ProjectOps, snapshotAt)
		if err != nil {
			return State{}, fmt.Errorf("dream apply project ops: %w", err)
		}
		totalAdded += s.Added
		totalUpdated += s.Updated
		totalDeleted += s.Deleted
	}

	st := migratedState
	st.LastDreamAt = snapshotAt
	st.SessionsDreamed = len(summaries)
	st.Added = totalAdded
	st.Updated = totalUpdated
	st.Deleted = totalDeleted
	st.SessionWatermarks = mergeWatermarks(effectiveLastState.SessionWatermarks, through)

	l.Info(ctx, "completed lightweight dream",
		"domain", plan.Group.Domain, "sessions", len(summaries),
		"added", totalAdded, "updated", totalUpdated, "deleted", totalDeleted,
		"summary", out.Summary)
	return st, nil
}

func tagOpsSource(ops []memory.Op, src string) {
	for i := range ops {
		if ops[i].Source == "" {
			ops[i].Source = src
		}
	}
}

// dreamMaxOutputTokens picks a generous ceiling for structured JSON ops so
// responses are never truncated mid-object.
func dreamMaxOutputTokens(configured int) int {
	const (
		defaultDreamMaxTokens = 8192
		capDreamMaxTokens     = 16384
	)
	if configured <= 0 {
		return defaultDreamMaxTokens
	}
	if configured > capDreamMaxTokens {
		return capDreamMaxTokens
	}
	if configured < defaultDreamMaxTokens {
		return defaultDreamMaxTokens
	}
	return configured
}

// chatComplete prefers CreateChatStream so long JSON consolidation responses
// keep bytes flowing through proxies/gateways without idle read timeouts.
// Falls back to CreateChat when a test stub returns a nil stream channel.
func chatComplete(ctx context.Context, provider llm.Provider, messages []llm.Message, opts llm.ChatOptions) (string, error) {
	ch, err := provider.CreateChatStream(ctx, messages, nil, opts)
	if err != nil {
		return "", err
	}
	if ch == nil {
		resp, cerr := provider.CreateChat(ctx, messages, nil, opts)
		if cerr != nil {
			return "", cerr
		}
		return resp.Content, nil
	}
	var sb strings.Builder
	for ev := range ch {
		switch ev.Type {
		case llm.StreamEventTextDelta:
			sb.WriteString(ev.TextDelta)
		case llm.StreamEventError:
			if ev.Error != nil {
				return "", ev.Error
			}
		}
	}
	return sb.String(), nil
}

func resolveAndWrapProvider(cfg RunConfig) (llm.Provider, error) {
	provider, err := resolveProvider(cfg)
	if err != nil {
		return nil, err
	}
	if cfg.Recorder != nil {
		return llm.WrapRecordingProvider(provider, cfg.Recorder, nil, nil), nil
	}
	return agent.WrapProviderForUsage(provider, cfg.Config), nil
}

func resolveProvider(cfg RunConfig) (llm.Provider, error) {
	if cfg.DreamProvider != "" {
		if cfg.Config == nil {
			return nil, fmt.Errorf("dream: config required to resolve provider %q", cfg.DreamProvider)
		}
		resolved, err := llm.BuildProvider(cfg.Config, cfg.DreamProvider)
		if err != nil {
			return nil, fmt.Errorf("dream: resolve provider: %w", err)
		}
		return resolved.Provider, nil
	}
	if cfg.FallbackProvider == nil {
		return nil, fmt.Errorf("dream: no provider available")
	}
	return cfg.FallbackProvider, nil
}

const (
	contextPairsBefore       = 2
	defaultSummaryCharBudget = 100_000
)

func buildSessionSummaries(
	sessions []*session.Session,
	loadMessages func(string) ([]session.Message, error),
	lastState State,
	maxMessageChars, budget int,
	snapshotAt time.Time,
	l *logger.Logger,
) ([]SessionSummary, map[string]time.Time) {
	if maxMessageChars <= 0 {
		maxMessageChars = 2000
	}
	if budget <= 0 {
		budget = defaultSummaryCharBudget
	}

	var summaries []SessionSummary
	through := make(map[string]time.Time, len(sessions))
	remaining := budget

	for _, sess := range sessions {
		cutoff, ok := lastState.SessionWatermarks[sess.ID]
		if !ok {
			cutoff = lastState.LastDreamAt
		}
		msgs, err := loadMessages(sess.ID)
		if err != nil {
			if l != nil {
				l.Error(context.Background(), "failed to load messages", err, "id", sess.ID)
			}
			continue
		}
		pairs := FilterSessionMessages(msgs)
		if len(pairs) == 0 {
			through[sess.ID] = snapshotAt
			continue
		}

		firstNewIdx := 0
		if !cutoff.IsZero() {
			firstNewIdx = -1
			for i, p := range pairs {
				if p.Timestamp.After(cutoff) {
					firstNewIdx = i
					break
				}
			}
			if firstNewIdx == -1 {
				through[sess.ID] = snapshotAt
				continue
			}
		}

		var included []MessagePair
		lastIncluded := time.Time{}
		stopped := false
		for i := firstNewIdx; i < len(pairs); i++ {
			cost := pairCost(pairs[i], maxMessageChars)
			if cost > remaining {
				stopped = true
				break
			}
			remaining -= cost
			included = append(included, pairs[i])
			lastIncluded = pairs[i].Timestamp
		}
		if len(included) == 0 {
			break
		}

		contextStart := firstNewIdx
		for c := 0; c < contextPairsBefore && contextStart > 0; c++ {
			cand := pairs[contextStart-1]
			cost := pairCost(cand, maxMessageChars)
			if cost > remaining {
				break
			}
			remaining -= cost
			contextStart--
		}

		summary := SessionSummary{ID: sess.ID, Title: sess.Title}
		summary.Messages = append(summary.Messages, pairs[contextStart:firstNewIdx]...)
		summary.Messages = append(summary.Messages, included...)
		summaries = append(summaries, summary)

		if !stopped {
			through[sess.ID] = snapshotAt
		} else {
			through[sess.ID] = lastIncluded
		}
		if stopped {
			break
		}
	}
	return summaries, through
}

func pairCost(p MessagePair, maxMessageChars int) int {
	return min(len(p.User), maxMessageChars) + min(len(p.Assistant), maxMessageChars)
}

func mergeWatermarks(previous, updates map[string]time.Time) map[string]time.Time {
	if len(previous) == 0 && len(updates) == 0 {
		return nil
	}
	out := make(map[string]time.Time, len(previous)+len(updates))
	for id, at := range previous {
		out[id] = at
	}
	for id, at := range updates {
		out[id] = at
	}
	return out
}
