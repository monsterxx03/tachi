package memory

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/monsterxx03/tachi/agent/wdctx"
	"github.com/monsterxx03/tachi/config"
	"github.com/monsterxx03/tachi/pkg/jev"
	"github.com/monsterxx03/tachi/pkg/logger"
)

func TestStore_ConcurrentApplyOpsNoOverwrite(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()

	const workers = 12
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			_, err := ApplyOps(ctx, dir, IDPrefixProject, []Op{
				{
					Action:   ActionAdd,
					Target:   TargetArchive,
					Title:    fmt.Sprintf("Decision %d", n),
					Content:  fmt.Sprintf("Chose option %d because it is simpler.", n),
					Triggers: []string{fmt.Sprintf("opt%d", n), "决定"},
				},
			}, time.Time{})
			if err != nil {
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent ApplyOps failed: %v", err)
	}

	arch, err := ReadArchive(dir)
	if err != nil {
		t.Fatalf("ReadArchive: %v", err)
	}
	if len(arch.Records) != workers {
		t.Fatalf("got %d records, want %d (concurrent writes lost)", len(arch.Records), workers)
	}
	seenIDs := map[string]bool{}
	for _, r := range arch.Records {
		if seenIDs[r.ID] {
			t.Fatalf("duplicate ID %q", r.ID)
		}
		seenIDs[r.ID] = true
	}
}

func TestStore_ConflictGuardProtectsLiveEdits(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()

	// Initial record.
	s, err := ApplyOps(ctx, dir, IDPrefixProject, []Op{
		{Action: ActionAdd, Target: TargetArchive, Title: "Rule A", Content: "old content", Triggers: []string{"tailnet"}},
		{Action: ActionAdd, Target: TargetProfile, Content: "Always reply concisely"},
	}, time.Time{})
	if err != nil {
		t.Fatalf("initial add: %v", err)
	}

	// Dream takes snapshot BEFORE live edit.
	dreamSnapshot := time.Now()
	time.Sleep(15 * time.Millisecond)

	// User edits live during Dream.
	_, err = ApplyOps(ctx, dir, IDPrefixProject, []Op{
		{Action: ActionUpdate, Target: TargetArchive, ID: s.LastID, Content: "user live update"},
		{Action: ActionUpdate, Target: TargetProfile, Match: "concisely", Content: "Always reply super concisely"},
	}, time.Time{})
	if err != nil {
		t.Fatalf("live update: %v", err)
	}

	// Dream finishes and tries to overwrite both with stale snapshot guard.
	dreamSummary, err := ApplyOps(ctx, dir, IDPrefixProject, []Op{
		{Action: ActionUpdate, Target: TargetArchive, ID: s.LastID, Content: "stale dream overwrite"},
		{Action: ActionDelete, Target: TargetProfile, Match: "concisely"},
		{Action: ActionAdd, Target: TargetProfile, Content: "Never auto-commit"},
	}, dreamSnapshot)
	if err != nil {
		t.Fatalf("dream apply: %v", err)
	}
	if dreamSummary.SkippedConflict != 2 {
		t.Fatalf("expected 2 skipped conflicts, got %+v", dreamSummary)
	}

	arch, _ := ReadArchive(dir)
	if arch.Records[0].Content != "user live update" {
		t.Fatalf("live archive edit was overwritten: %q", arch.Records[0].Content)
	}
	prof, _ := ReadProfile(dir)
	if len(prof) != 2 || prof[0] != "Always reply super concisely" || prof[1] != "Never auto-commit" {
		t.Fatalf("unexpected profile after guarded dream merge: %v", prof)
	}
}

func TestMatcher_ReverseBilingualAndWordBoundaries(t *testing.T) {
	now := time.Now()
	records := []MemoryRecord{
		{
			ID:        "#p1",
			Title:     "桌面弹窗关闭与焦点归还规则",
			Content:   "关闭预览浮层时自动归还输入焦点。",
			Triggers:  []string{"弹窗", "浮层", "关不掉", "overlay", "modal"},
			UpdatedAt: now,
		},
		{
			ID:        "#p2",
			Title:     "Go 语言版本与工具链",
			Content:   "使用 Go 1.27。",
			Triggers:  []string{"go", "ui", "代码"}, // "代码" is generic and ignored; "go"/"ui" need word boundaries
			UpdatedAt: now,
		},
		{
			ID:        "#p3",
			Title:     "内网直连配置",
			Content:   "通过 tailnet 直接访问远端机器。",
			Triggers:  []string{"tailnet", "内网直连"},
			UpdatedAt: now,
		},
	}

	// Single vague 2-char trigger ("弹窗") alone is below autoMatchThreshold (1.0 < 1.8) -> nil.
	if got := MatchReverse("看下这个弹窗", records, DomainProject, nil, 2); len(got) != 0 {
		t.Fatalf("expected no auto-hit for single normal trigger, got %+v", got)
	}

	// Two normal triggers ("浮层" + "关不掉") -> 2.0 >= 1.8 -> hit #p1.
	got := MatchReverse("昨天那个浮层关不掉了", records, DomainProject, nil, 2)
	if len(got) != 1 || got[0].ID != "#p1" {
		t.Fatalf("expected #p1 hit, got %+v", got)
	}

	// English specific trigger ("modal") -> 1.8 -> hit #p1.
	got = MatchReverse("the modal won't close", records, DomainProject, nil, 2)
	if len(got) != 1 || got[0].ID != "#p1" {
		t.Fatalf("expected #p1 hit on English trigger, got %+v", got)
	}

	// Word boundary guard: "good build" must NOT hit "go" + "ui".
	if got := MatchReverse("good build today", records, DomainProject, nil, 2); len(got) != 0 {
		t.Fatalf("word boundary violated: got %+v", got)
	}

	// Mixed Chinese+English specific trigger ("tailnet") -> hits #p3.
	got = MatchReverse("帮我看看tailnet连不上", records, DomainProject, nil, 2)
	if len(got) != 1 || got[0].ID != "#p3" {
		t.Fatalf("expected #p3 hit on mixed CJK+ASCII query, got %+v", got)
	}

	// Exclude already-shown IDs.
	exclude := map[string]struct{}{"#p3": {}}
	if got := MatchReverse("帮我看看tailnet连不上", records, DomainProject, exclude, 2); len(got) != 0 {
		t.Fatalf("expected excluded #p3 to be skipped, got %+v", got)
	}
}

func TestBackend_ProjectFollowsTurnWorkingDir(t *testing.T) {
	base := t.TempDir()
	proj := t.TempDir()
	if err := os.MkdirAll(filepath.Join(proj, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}

	b, err := NewLocalBackend(config.MemoryConfig{Type: "local", BaseDir: base}, logger.Default())
	if err != nil {
		t.Fatal(err)
	}

	ctx := wdctx.WithDir(context.Background(), proj)
	// Write a global profile rule and a project archive entry.
	if _, err := b.Mutate(ctx, MutateRequest{
		Action:  ActionAdd,
		Target:  TargetProfile,
		Scope:   ScopeGlobal,
		Content: "Keep replies concise",
	}); err != nil {
		t.Fatal(err)
	}
	res, err := b.Mutate(ctx, MutateRequest{
		Action:   ActionAdd,
		Target:   TargetArchive,
		Scope:    ScopeProject,
		Title:    "Keep existing desktop framework",
		Content:  "Evaluated native GUI rewrite and decided to stay on current webview stack.",
		Triggers: []string{"webview", "原生重写"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.ID != "#p1" || res.Domain != DomainProject {
		t.Fatalf("unexpected mutate result: %+v", res)
	}

	pc, err := b.ProfileAndCatalog(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(pc.GlobalProfile) != 1 || len(pc.ProjectCatalog) != 1 || pc.ProjectCatalog[0].ID != "#p1" {
		t.Fatalf("unexpected ProfileAndCatalog: %+v", pc)
	}

	// Calling with a different working dir outside git sees global profile only.
	other := t.TempDir()
	pc2, err := b.ProfileAndCatalog(wdctx.WithDir(context.Background(), other))
	if err != nil {
		t.Fatal(err)
	}
	if len(pc2.GlobalProfile) != 1 || len(pc2.ProjectCatalog) != 0 {
		t.Fatalf("project memory leaked outside repo: %+v", pc2)
	}

	// Deleting a global profile item WITHOUT specifying scope while inside a git repo
	// must locate and delete it from global profile.md.
	delRes, err := b.Mutate(ctx, MutateRequest{
		Action: ActionDelete,
		Target: TargetProfile,
		Scope:  ScopeAuto,
		Match:  "concise",
	})
	if err != nil || delRes.Domain != DomainGlobal {
		t.Fatalf("expected auto-scope delete to hit global profile, got res=%+v err=%v", delRes, err)
	}
	gp, _ := ReadProfile(b.GlobalDir())
	if len(gp) != 0 {
		t.Fatalf("global profile bullet was not deleted: %v", gp)
	}
}

type fakeJudge struct {
	answers map[string]float64
	err     error
}

func (f *fakeJudge) Evaluate(_ context.Context, _ any, qs map[string]jev.Question) (*jev.Response, error) {
	if f.err != nil {
		return nil, f.err
	}
	ans := make(map[string]jev.Answer, len(qs))
	for k := range qs {
		if p, ok := f.answers[k]; ok {
			v := p
			ans[k] = jev.Answer{Noul: &v}
		}
	}
	return &jev.Response{Model: "jev-test", Answers: ans}, nil
}

func (f *fakeJudge) Model() string { return "jev-test" }

func TestBackend_JevAutoRecallAndFallback(t *testing.T) {
	base := t.TempDir()
	b, err := NewLocalBackend(config.MemoryConfig{
		Type:          "local",
		BaseDir:       base,
		JevAutoRecall: true,
		JevThreshold:  0.5,
	}, logger.Default())
	if err != nil {
		t.Fatal(err)
	}

	ctx := wdctx.WithDir(context.Background(), t.TempDir())
	_, _ = b.Mutate(ctx, MutateRequest{
		Action:   ActionAdd,
		Target:   TargetArchive,
		Scope:    ScopeGlobal,
		Title:    "Server deployment workflow",
		Content:  "Always backup binary before replacing.",
		Triggers: []string{"headless", "换版"},
	})

	// 1) Paraphrased query without matching trigger -> Jev hits #g1.
	b.SetJevMatcher(NewJevMatcher(&fakeJudge{answers: map[string]float64{"#g1": 0.88}}, nil, nil, nil, 0, logger.Default()))
	hits, err := b.AutoMatch(ctx, "how do I ship a new build to my remote box", nil, 2)
	if err != nil || len(hits) != 1 || hits[0].ID != "#g1" || hits[0].MatchedBy != "jev" {
		t.Fatalf("expected jev hit on #g1, got %+v err=%v", hits, err)
	}

	// 2) Jev errors -> falls back seamlessly to local reverse matcher.
	b.SetJevMatcher(NewJevMatcher(&fakeJudge{err: fmt.Errorf("timeout")}, nil, nil, nil, 0, logger.Default()))
	hits, err = b.AutoMatch(ctx, "帮我看看 headless 怎么搞", nil, 2)
	if err != nil || len(hits) != 1 || hits[0].ID != "#g1" || hits[0].MatchedBy != "trigger" {
		t.Fatalf("expected fallback trigger hit on #g1, got %+v err=%v", hits, err)
	}
}

func TestLegacyDetectionAndBackup(t *testing.T) {
	dir := t.TempDir()
	if HasLegacyFiles(dir) || NeedsMigration(dir) {
		t.Fatal("empty dir should not need migration")
	}
	if err := os.MkdirAll(filepath.Join(dir, LegacyTopicsDir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, LegacyTopicsDir, "demo.md"), []byte("# Demo\n\n## Fact\nhello\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, LegacyIndexFile), []byte("# Index\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !NeedsMigration(dir) {
		t.Fatal("expected NeedsMigration=true")
	}
	docs, err := ReadLegacyDocs(dir, false)
	if err != nil || len(docs) != 1 || docs[0].Name != "topics/demo.md" {
		t.Fatalf("unexpected legacy docs: %+v err=%v", docs, err)
	}
	backupDir, err := MoveLegacyToBackup(dir)
	if err != nil {
		t.Fatalf("MoveLegacyToBackup: %v", err)
	}
	if HasLegacyFiles(dir) {
		t.Fatal("legacy files should have moved out of root")
	}
	if _, err := os.Stat(filepath.Join(backupDir, LegacyTopicsDir, "demo.md")); err != nil {
		t.Fatalf("backup missing demo.md: %v", err)
	}
}
