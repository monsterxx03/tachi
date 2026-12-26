package systemreminder

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/monsterxx03/tachi/agent/memory"
	"github.com/monsterxx03/tachi/agent/wdctx"
)

type stubMemoryBackend struct {
	pc      *memory.ProfileAndCatalog
	entries []memory.Entry
}

func (s stubMemoryBackend) ProfileAndCatalog(context.Context) (*memory.ProfileAndCatalog, error) {
	if s.pc != nil {
		return s.pc, nil
	}
	return &memory.ProfileAndCatalog{
		GlobalProfile: []string{"Keep answers short"},
		ProjectCatalog: []memory.CatalogItem{
			{ID: "#p1", Domain: memory.DomainProject, Title: "Keep desktop webview", UpdatedAt: time.Now()},
		},
		Fingerprint: "fp-1",
	}, nil
}

func (s stubMemoryBackend) AutoMatch(_ context.Context, _ string, exclude map[string]struct{}, _ int) ([]memory.Entry, error) {
	entries := s.entries
	if entries == nil {
		entries = []memory.Entry{{ID: "#p1", Domain: memory.DomainProject, Title: "Keep desktop webview", Content: "Stay on webview.", Timestamp: time.Now().Unix()}}
	}
	var out []memory.Entry
	for _, e := range entries {
		if _, skip := exclude[memory.NormalizeID(e.ID)]; !skip {
			out = append(out, e)
		}
	}
	return out, nil
}

func (stubMemoryBackend) GetByIDs(context.Context, []string) ([]memory.Entry, error) { return nil, nil }
func (stubMemoryBackend) SearchArchive(context.Context, string, int) ([]memory.Entry, error) {
	return nil, nil
}
func (stubMemoryBackend) SearchSessions(context.Context, string, int, int) ([]memory.SessionHit, error) {
	return nil, nil
}
func (stubMemoryBackend) Mutate(context.Context, memory.MutateRequest) (*memory.MutateResult, error) {
	return &memory.MutateResult{}, nil
}
func (stubMemoryBackend) RecordHits(context.Context, []string) error { return nil }

func TestMemoryRecallReminder_SwapBackendIsSafeUnderConcurrentGenerate(t *testing.T) {
	r := &MemoryRecallReminder{}
	r.SetPolicy(2, 0)
	r.SetBackend(stubMemoryBackend{})

	rctx := Context{CurrentPrompt: "what did we talk about?", SessionID: "s1"}
	const rounds = 300

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := range rounds {
			if i%2 == 0 {
				r.SetBackend(nil)
				continue
			}
			r.SetPolicy(i, time.Millisecond)
			r.SetBackend(stubMemoryBackend{})
		}
	}()

	for range rounds {
		_ = r.Generate(t.Context(), rctx)
	}
	wg.Wait()

	r.SetBackend(stubMemoryBackend{})
	r.MarkDirty("s1")
	if got := r.Generate(t.Context(), rctx); len(got) == 0 {
		t.Error("no output after concurrent swaps — reminder is unusable")
	}
}

func TestMemoryRecallReminder_ProfileOnceAndDedupAutoHits(t *testing.T) {
	r := &MemoryRecallReminder{}
	r.SetPolicy(2, 2*time.Second)
	r.SetBackend(stubMemoryBackend{})

	rctx := Context{CurrentPrompt: "check webview", SessionID: "sess-a"}

	// First turn: emits both Leg 1 (profile + catalog) and Leg 2 (#p1).
	first := strings.Join(r.Generate(t.Context(), rctx), "\n")
	if !strings.Contains(first, "Keep answers short") || !strings.Contains(first, "#p1 Keep desktop webview") {
		t.Fatalf("first turn missing Leg 1 profile/catalog:\n%s", first)
	}
	if !strings.Contains(first, "Matched memories for this message") {
		t.Fatalf("first turn missing Leg 2 auto-match:\n%s", first)
	}

	// Second turn with same fingerprint and #p1 already shown: emits NOTHING!
	if second := r.Generate(t.Context(), rctx); len(second) != 0 {
		t.Fatalf("second turn should emit nothing when fingerprint unchanged and #p1 already shown, got:\n%v", second)
	}

	// After MarkDirty (e.g. live RecordMemory edit), Leg 1 re-emits.
	r.MarkDirty("sess-a")
	third := strings.Join(r.Generate(t.Context(), rctx), "\n")
	if !strings.Contains(third, "Keep answers short") {
		t.Fatalf("expected Leg 1 re-emit after MarkDirty, got:\n%s", third)
	}
}

func TestMemoryRecallReminder_BackendAccessorAndPolicy(t *testing.T) {
	r := &MemoryRecallReminder{}
	if r.Backend() != nil {
		t.Error("a fresh reminder must report no backend")
	}
	b := stubMemoryBackend{}
	r.SetBackend(b)
	if r.Backend() == nil {
		t.Error("SetBackend did not take")
	}
	r.SetPolicy(2, 2*time.Second)
	if _, limit, timeout := r.snapshot(); limit != 2 || timeout != 2*time.Second {
		t.Errorf("snapshot() = (%d, %v), want (2, 2s)", limit, timeout)
	}
}

type recordingMemoryBackend struct {
	mu       sync.Mutex
	profileW string
	autoW    string
	hadDir   bool
	hitW     string
}

func (b *recordingMemoryBackend) ProfileAndCatalog(ctx context.Context) (*memory.ProfileAndCatalog, error) {
	b.mu.Lock()
	b.profileW, b.hadDir = wdctx.MaybeDir(ctx)
	b.mu.Unlock()
	return &memory.ProfileAndCatalog{GlobalProfile: []string{"Rule"}, Fingerprint: "fp"}, nil
}

func (b *recordingMemoryBackend) AutoMatch(ctx context.Context, _ string, _ map[string]struct{}, _ int) ([]memory.Entry, error) {
	b.mu.Lock()
	b.autoW, _ = wdctx.MaybeDir(ctx)
	b.mu.Unlock()
	return []memory.Entry{{ID: "#p1", Domain: memory.DomainProject, Title: "Build", Content: "Use make build", Timestamp: time.Now().Unix()}}, nil
}

func (b *recordingMemoryBackend) GetByIDs(context.Context, []string) ([]memory.Entry, error) {
	return nil, nil
}
func (b *recordingMemoryBackend) SearchArchive(context.Context, string, int) ([]memory.Entry, error) {
	return nil, nil
}
func (b *recordingMemoryBackend) SearchSessions(context.Context, string, int, int) ([]memory.SessionHit, error) {
	return nil, nil
}
func (b *recordingMemoryBackend) Mutate(context.Context, memory.MutateRequest) (*memory.MutateResult, error) {
	return &memory.MutateResult{}, nil
}
func (b *recordingMemoryBackend) RecordHits(ctx context.Context, _ []string) error {
	b.mu.Lock()
	b.hitW, _ = wdctx.MaybeDir(ctx)
	b.mu.Unlock()
	return nil
}

func TestMemoryRecallReminder_KeepsTurnWorkingDir(t *testing.T) {
	work := t.TempDir()
	b := &recordingMemoryBackend{}
	r := &MemoryRecallReminder{}
	r.SetPolicy(2, 2*time.Second)
	r.SetBackend(b)

	lines := r.Generate(wdctx.WithDir(t.Context(), work), Context{CurrentPrompt: "what did we decide about the build?"})
	if len(lines) == 0 {
		t.Fatal("no output — recall did not run")
	}

	if !b.hadDir || b.profileW != work || b.autoW != work {
		t.Errorf("ctx working dir = (profile=%q, auto=%q, had=%v), want %q", b.profileW, b.autoW, b.hadDir, work)
	}
	if b.hitW != work {
		t.Errorf("RecordHits ctx working dir = %q, want %q", b.hitW, work)
	}
}
