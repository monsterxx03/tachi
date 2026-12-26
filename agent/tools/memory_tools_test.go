package tools

import (
	"context"
	"strings"
	"testing"

	"github.com/monsterxx03/tachi/agent/memory"
	"github.com/monsterxx03/tachi/agent/wdctx"
	"github.com/monsterxx03/tachi/config"
	"github.com/monsterxx03/tachi/pkg/logger"
)

type backendRecorderAdapter struct {
	b *memory.LocalBackend
}

func (a backendRecorderAdapter) MutateMemory(ctx context.Context, req memory.MutateRequest) (*memory.MutateResult, error) {
	return a.b.Mutate(ctx, req)
}

func TestMemoryTools_RecordUpdateDeleteAndRecall(t *testing.T) {
	base := t.TempDir()
	b, err := memory.NewLocalBackend(config.MemoryConfig{Type: "local", BaseDir: base}, logger.Default())
	if err != nil {
		t.Fatal(err)
	}
	ctx := wdctx.WithDir(context.Background(), t.TempDir())

	recTool := NewRecordMemoryTool(backendRecorderAdapter{b: b})
	var shown []string
	recallTool := NewMemoryRecallTool(b, func(_ context.Context, ids []string) {
		shown = append(shown, ids...)
	})

	// 1) Add global profile bullet.
	out, err := recTool.ExecuteContext(ctx, `{"action":"add","target":"profile","scope":"global","content":"Always reply concisely"}`)
	if err != nil || !strings.Contains(out, `"success":true`) {
		t.Fatalf("add profile failed: out=%s err=%v", out, err)
	}

	// 2) Add archive record with bilingual triggers.
	out, err = recTool.ExecuteContext(ctx, `{"action":"add","target":"archive","scope":"global","title":"Deployment rule","content":"Always backup before replacing binary.","triggers":["换版","deploy"]}`)
	if err != nil || !strings.Contains(out, `"id":"#g1"`) {
		t.Fatalf("add archive failed: out=%s err=%v", out, err)
	}

	// 3) Expand by ID via MemoryRecall.
	recalled, err := recallTool.ExecuteContext(ctx, `{"ids":["#g1"]}`)
	if err != nil || !strings.Contains(recalled, "Always backup before replacing binary.") {
		t.Fatalf("recall by id failed: out=%s err=%v", recalled, err)
	}
	if len(shown) != 1 || shown[0] != "#g1" {
		t.Fatalf("expected onShown=[#g1], got %v", shown)
	}

	// 4) Update archive record in place.
	_, err = recTool.ExecuteContext(ctx, `{"action":"update","target":"archive","id":"#g1","content":"Backup binary and verify health."}`)
	if err != nil {
		t.Fatalf("update archive failed: %v", err)
	}
	recalled, err = recallTool.ExecuteContext(ctx, `{"query":"verify health"}`)
	if err != nil || !strings.Contains(recalled, "Backup binary and verify health.") {
		t.Fatalf("search updated archive failed: out=%s err=%v", recalled, err)
	}

	// 5) Delete archive record.
	_, err = recTool.ExecuteContext(ctx, `{"action":"delete","target":"archive","id":"#g1"}`)
	if err != nil {
		t.Fatalf("delete archive failed: %v", err)
	}
	recalled, err = recallTool.ExecuteContext(ctx, `{"ids":["#g1"]}`)
	if err != nil || !strings.Contains(recalled, "No matching memories") {
		t.Fatalf("expected empty after delete, got: %s (err=%v)", recalled, err)
	}
}
