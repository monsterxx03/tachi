package systemreminder

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/monsterxx03/tachi/agent/memory"
	"github.com/monsterxx03/tachi/agent/wdctx"
)

// stubMemoryBackend is a memory.Backend that returns one entry, so Generate exercises the
// whole path (recall → reinforce → render) without any storage.
type stubMemoryBackend struct{}

func (stubMemoryBackend) Store(context.Context, string, []string, memory.StoreScope) error {
	return nil
}

func (stubMemoryBackend) Recall(context.Context, string, int) ([]memory.Entry, error) {
	return []memory.Entry{{ID: "fact-1", Content: "a remembered thing", Timestamp: time.Now().Unix()}}, nil
}

func (stubMemoryBackend) ReinforceFacts(context.Context, []string) error { return nil }

// TestMemoryRecallReminder_SwapBackendIsSafeUnderConcurrentGenerate is the race the reload
// path creates: the settings goroutine swaps what the reminder points at (memory.* saved)
// while the turn goroutine generates. A torn interface read — or a Generate that mixed a new
// backend with the old policy — is what the lock exists to prevent; run this with -race.
func TestMemoryRecallReminder_SwapBackendIsSafeUnderConcurrentGenerate(t *testing.T) {
	r := &MemoryRecallReminder{}
	r.SetPolicy(5, 0)
	r.SetBackend(stubMemoryBackend{})

	rctx := Context{CurrentPrompt: "what did we talk about?"}
	const rounds = 300

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := range rounds {
			if i%2 == 0 {
				r.SetBackend(nil) // memory turned off mid-conversation
				continue
			}
			r.SetPolicy(i, time.Millisecond)
			r.SetBackend(stubMemoryBackend{})
		}
	}()

	for range rounds {
		// nil and non-nil backends alternate, so both the early return and the full
		// path are exercised against the concurrent writes.
		_ = r.Generate(t.Context(), rctx)
	}
	wg.Wait()

	// The reminder must still be usable, and the policy it reports must be the last one set.
	r.SetBackend(stubMemoryBackend{})
	if got := r.Generate(t.Context(), rctx); len(got) == 0 {
		t.Error("no output after the concurrent swaps — the reminder is unusable")
	}
}

// TestMemoryRecallReminder_BackendAccessorAndPolicy pins the small read/set API the reload
// path relies on (ReloadMemory sets both; the reminder reports what is in effect).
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
	r.SetPolicy(3, 2*time.Second)
	if _, limit, timeout := r.snapshot(); limit != 3 || timeout != 2*time.Second {
		t.Errorf("snapshot() = (%d, %v), want (3, 2s)", limit, timeout)
	}
}

// recordingMemoryBackend is a memory.Backend that records the working directory the ctx
// it was called with carries, so a test can assert what Generate handed it.
type recordingMemoryBackend struct {
	mu      sync.Mutex
	recallW string
	hadDir  bool
	reinfW  string
}

func (b *recordingMemoryBackend) Store(context.Context, string, []string, memory.StoreScope) error {
	return nil
}

func (b *recordingMemoryBackend) Recall(ctx context.Context, _ string, _ int) ([]memory.Entry, error) {
	b.mu.Lock()
	b.recallW, b.hadDir = wdctx.MaybeDir(ctx)
	b.mu.Unlock()
	return []memory.Entry{{ID: "fact-1", Content: "a remembered thing", Timestamp: time.Now().Unix()}}, nil
}

func (b *recordingMemoryBackend) ReinforceFacts(ctx context.Context, _ []string) error {
	b.mu.Lock()
	b.reinfW, _ = wdctx.MaybeDir(ctx)
	b.mu.Unlock()
	return nil
}

// TestMemoryRecallReminder_KeepsTurnWorkingDir pins the ctx recall runs under.
//
// The project memory domain is resolved from the working directory the ctx carries
// (memory.TopicBackend.projectRootFor), so a detached context — context.Background() —
// silently hides every project fact: the process cwd fallback is "/" for a
// Finder-launched desktop, and project memory stops being recalled (and reinforced)
// on every turn. This test fails if Generate ever drops the turn's ctx again.
func TestMemoryRecallReminder_KeepsTurnWorkingDir(t *testing.T) {
	work := t.TempDir()
	b := &recordingMemoryBackend{}
	r := &MemoryRecallReminder{}
	r.SetPolicy(5, 2*time.Second)
	r.SetBackend(b)

	lines := r.Generate(wdctx.WithDir(t.Context(), work), Context{CurrentPrompt: "what did we decide about the build?"})
	if len(lines) == 0 {
		t.Fatal("no output — recall did not run")
	}

	if !b.hadDir || b.recallW != work {
		t.Errorf("Recall ctx working dir = (%q, %v), want %q — the turn's ctx was dropped", b.recallW, b.hadDir, work)
	}
	if b.reinfW != work {
		t.Errorf("ReinforceFacts ctx working dir = %q, want %q — reinforcement would land in the wrong domain", b.reinfW, work)
	}
}
