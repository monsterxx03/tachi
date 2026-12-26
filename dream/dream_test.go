package dream

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/monsterxx03/tachi/agent/memory"
	"github.com/monsterxx03/tachi/config"
	"github.com/monsterxx03/tachi/llm"
	"github.com/monsterxx03/tachi/pkg/logger"
	"github.com/monsterxx03/tachi/session"
)

type stubLLMProvider struct {
	reply    string
	onCall   func()
	callCnt  int
	err      error
}

func (s *stubLLMProvider) Name() string         { return "stub" }
func (s *stubLLMProvider) ProviderName() string { return "stub" }
func (s *stubLLMProvider) Model() string        { return "stub-model" }

func (s *stubLLMProvider) CreateChat(_ context.Context, _ []llm.Message, _ []llm.Tool, _ llm.ChatOptions) (*llm.Response, error) {
	s.callCnt++
	if s.onCall != nil {
		s.onCall()
	}
	if s.err != nil {
		return nil, s.err
	}
	return &llm.Response{Content: s.reply}, nil
}

func (s *stubLLMProvider) CreateChatStream(_ context.Context, _ []llm.Message, _ []llm.Tool, _ llm.ChatOptions) (<-chan llm.StreamEvent, error) {
	s.callCnt++
	if s.onCall != nil {
		s.onCall()
	}
	if s.err != nil {
		return nil, s.err
	}
	ch := make(chan llm.StreamEvent, 2)
	ch <- llm.StreamEvent{Type: llm.StreamEventTextDelta, TextDelta: s.reply}
	ch <- llm.StreamEvent{Type: llm.StreamEventDone}
	close(ch)
	return ch, nil
}

func TestRunDream_RoutesGlobalAndProjectAndRespectsLiveConflictGuard(t *testing.T) {
	oldBase := config.BaseDir()
	t.Cleanup(func() { config.SetBaseDir(oldBase) })
	base := t.TempDir()
	config.SetBaseDir(base)

	proj := t.TempDir()
	if err := os.MkdirAll(filepath.Join(proj, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	projMem := filepath.Join(proj, ".tachi", "memory")

	// Pre-seed one project archive entry that user will edit live while Dream runs.
	ctx := context.Background()
	seeded, err := memory.ApplyOps(ctx, projMem, memory.IDPrefixProject, []memory.Op{
		{Action: memory.ActionAdd, Target: memory.TargetArchive, Title: "Build rule", Content: "old build rule", Triggers: []string{"makefile"}},
	}, time.Time{})
	if err != nil {
		t.Fatal(err)
	}

	prov := &stubLLMProvider{
		reply: `{
			"global_ops": [
				{"action": "add", "target": "profile", "content": "Always keep replies concise"}
			],
			"project_ops": [
				{"action": "update", "target": "archive", "id": "` + seeded.LastID + `", "content": "stale dream overwrite"},
				{"action": "add", "target": "profile", "content": "Run make lint before finishing"},
				{"action": "add", "target": "archive", "title": "Stay on webview", "content": "Evaluated native GUI and decided to stay on webview.", "triggers": ["webview", "原生重写"]}
			],
			"summary": "routed user habit to global and kept durable project decision"
		}`,
		onCall: func() {
			// Simulate user live edit during Dream LLM call.
			time.Sleep(15 * time.Millisecond)
			_, _ = memory.ApplyOps(ctx, projMem, memory.IDPrefixProject, []memory.Op{
				{Action: memory.ActionUpdate, Target: memory.TargetArchive, ID: seeded.LastID, Content: "user live build rule"},
			}, time.Time{})
		},
	}

	sess := &session.Session{ID: "sess-1", Title: "Architecture chat", WorkingDir: proj, UpdatedAt: time.Now()}
	plan := Plan{
		Group:          SessionGroup{Domain: memory.DomainProject, Root: proj, MemoryRoot: projMem, Sessions: []*session.Session{sess}},
		ActiveSessions: []*session.Session{sess},
	}

	st, err := RunDream(ctx, plan, RunConfig{FallbackProvider: prov, Logger: logger.Default()}, func(string) ([]session.Message, error) {
		return []session.Message{
			{Type: session.MessageTypeUser, Content: "Keep replies concise and stay on webview", Timestamp: time.Now()},
			{Type: session.MessageTypeAssistant, Content: "Understood, noted.", Timestamp: time.Now()},
		}, nil
	})
	if err != nil {
		t.Fatalf("RunDream failed: %v", err)
	}
	if st.SessionsDreamed != 1 {
		t.Fatalf("expected SessionsDreamed=1, got %d", st.SessionsDreamed)
	}

	// Verify personal habit landed in global profile.
	gp, _ := memory.ReadProfile(filepath.Join(base, "memory"))
	if len(gp) != 1 || gp[0] != "Always keep replies concise" {
		t.Fatalf("unexpected global profile: %v", gp)
	}

	// Verify project profile & archive, and that live user edit won over Dream!
	pp, _ := memory.ReadProfile(projMem)
	if len(pp) != 1 || pp[0] != "Run make lint before finishing" {
		t.Fatalf("unexpected project profile: %v", pp)
	}
	pa, _ := memory.ReadArchive(projMem)
	if len(pa.Records) != 2 {
		t.Fatalf("expected 2 project archive records, got %d", len(pa.Records))
	}
	if pa.Records[0].Content != "user live build rule" {
		t.Fatalf("live user edit was clobbered by dream: %q", pa.Records[0].Content)
	}
	if pa.Records[1].Title != "Stay on webview" {
		t.Fatalf("expected new durable decision, got %+v", pa.Records[1])
	}
}

func TestMigrateDomain_CleansLegacyAndMovesBackup(t *testing.T) {
	oldBase := config.BaseDir()
	t.Cleanup(func() { config.SetBaseDir(oldBase) })
	base := t.TempDir()
	config.SetBaseDir(base)

	proj := t.TempDir()
	if err := os.MkdirAll(filepath.Join(proj, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	projMem := filepath.Join(proj, ".tachi", "memory")
	if err := os.MkdirAll(filepath.Join(projMem, memory.LegacyTopicsDir), 0o700); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(projMem, memory.LegacyIndexFile), []byte("# Legacy Index\n"), 0o600)
	legacyDreamTime := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	_ = os.WriteFile(filepath.Join(projMem, memory.LegacyDreamStateFile),
		[]byte(`{"last_dream_at":"2026-12-20T10:00:00Z","session_watermarks":{"old-sess":"2026-12-19T08:00:00Z"}}`), 0o600)
	_ = os.WriteFile(filepath.Join(projMem, memory.LegacyTopicsDir, "user-preferences.md"),
		[]byte("# Prefs\n\n## Reply short\nKeep answers brief.\n"), 0o600)
	_ = os.WriteFile(filepath.Join(projMem, memory.LegacyTopicsDir, "project-status.md"),
		[]byte("# Status\n\n## Dec 26\nUncommitted changes in desktop.\n"), 0o600)

	prov := &stubLLMProvider{
		reply: "```json\n" + `{
			"global_ops": [
				{"action": "add", "target": "profile", "content": "Keep answers brief"}
			],
			"project_ops": [
				{"action": "add", "target": "archive", "title": "Single-machine black-box memory", "content": "Memory runs locally per machine with zero manual UI.", "triggers": ["黑盒记忆", "memory"]}
			],
			"summary": "migrated preference to global and discarded daily status log"
		}` + "\n```",
	}

	res, err := MigrateDomain(context.Background(), MigrateOptions{
		Domain:     memory.DomainProject,
		Root:       proj,
		MemoryRoot: projMem,
		RunConfig:  RunConfig{FallbackProvider: prov, Logger: logger.Default()},
	})
	if err != nil {
		t.Fatalf("MigrateDomain failed: %v", err)
	}
	if res.Skipped || res.LegacyFiles != 2 || res.ProjectArchive != 1 || res.GlobalProfile != 1 {
		t.Fatalf("unexpected migrate result: %+v", res)
	}
	if memory.HasLegacyFiles(projMem) {
		t.Fatal("legacy files should have been moved to legacy/ backup")
	}
	if memory.NeedsMigration(projMem) {
		t.Fatal("NeedsMigration should be false after migration")
	}
	// Verify legacy watermarks were carried over into state.json so old sessions aren't re-dreamed!
	migratedSt := LoadState(projMem)
	if !migratedSt.LastDreamAt.Equal(legacyDreamTime) {
		t.Fatalf("LastDreamAt = %v, want carried-over %v", migratedSt.LastDreamAt, legacyDreamTime)
	}
	if _, ok := migratedSt.SessionWatermarks["old-sess"]; !ok {
		t.Fatalf("legacy session watermark was not carried over: %+v", migratedSt.SessionWatermarks)
	}

	// Second call is idempotent (skipped without calling LLM).
	prov.callCnt = 0
	res2, err := MigrateDomain(context.Background(), MigrateOptions{
		Domain:     memory.DomainProject,
		Root:       proj,
		MemoryRoot: projMem,
		RunConfig:  RunConfig{FallbackProvider: prov, Logger: logger.Default()},
	})
	if err != nil || !res2.Skipped || prov.callCnt != 0 {
		t.Fatalf("second migration should skip without LLM call: res=%+v calls=%d err=%v", res2, prov.callCnt, err)
	}
}

func TestOrchestrator_MigratesGlobalEvenWhenAllSessionsInGitRepos(t *testing.T) {
	oldBase := config.BaseDir()
	t.Cleanup(func() { config.SetBaseDir(oldBase) })
	base := t.TempDir()
	config.SetBaseDir(base)

	globalMem := filepath.Join(base, "memory")
	if err := os.MkdirAll(filepath.Join(globalMem, memory.LegacyTopicsDir), 0o700); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(globalMem, memory.LegacyTopicsDir, "prefs.md"), []byte("# Prefs\n"), 0o600)

	proj := t.TempDir()
	_ = os.MkdirAll(filepath.Join(proj, ".git"), 0o700)

	o := NewOrchestrator(Config{Logger: logger.Default()})
	var sawGlobal bool
	count, err := o.Run(context.Background(), []*session.Session{
		{ID: "s1", WorkingDir: proj, UpdatedAt: time.Now().Add(-time.Hour)},
	}, func(_ context.Context, p Plan) (State, error) {
		if p.Group.Domain == memory.DomainGlobal {
			sawGlobal = true
		}
		return State{LastDreamAt: time.Now()}, nil
	})
	if err != nil {
		t.Fatalf("Orchestrator.Run: %v", err)
	}
	if !sawGlobal || count == 0 {
		t.Fatalf("expected global domain to be scheduled for legacy migration, count=%d sawGlobal=%v", count, sawGlobal)
	}
}
