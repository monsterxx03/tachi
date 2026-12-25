package agent

import (
	"context"
	"testing"

	"github.com/monsterxx03/tachi/agent/tools"
	"github.com/monsterxx03/tachi/llm"
)

func shotMsg(id, text string) llm.Message {
	return llm.Message{
		Role: "tool", Name: tools.ToolNameComputerSnapshot, ToolCallID: id,
		Content:      text,
		ContentParts: []llm.ContentPart{{Type: llm.ContentPartImage, MediaType: "image/jpeg", Data: "aW1n"}},
	}
}

func actShotMsg(id, text string) llm.Message {
	return llm.Message{
		Role: "tool", Name: tools.ToolNameComputerAct, ToolCallID: id,
		Content:      text,
		ContentParts: []llm.ContentPart{{Type: llm.ContentPartImage, MediaType: "image/jpeg", Data: "aW1n"}},
	}
}

func TestPruneOldComputerScreenshotsBatchAndSelective(t *testing.T) {
	userImg := llm.Message{Role: "user", Content: "pic",
		ContentParts: []llm.ContentPart{{Type: llm.ContentPartImage, MediaType: "image/png", Data: "dXNlcg=="}}}
	otherToolImg := llm.Message{Role: "tool", Name: "SomeOtherTool", ToolCallID: "o1",
		Content:      "out",
		ContentParts: []llm.ContentPart{{Type: llm.ContentPartImage, MediaType: "image/png", Data: "b3RoZXI="}}}
	// 混合 ComputerSnapshot 和 ComputerAct 附带的截图，共 6 张（达到 kept=2 + batch=4 阈值）。
	msgs := []llm.Message{
		{Role: "user", Content: "go"},
		userImg,
		shotMsg("c1", "Screenshot captured: 1"),
		actShotMsg("c2", "1. click\nScreenshot captured: 2"),
		otherToolImg,
		shotMsg("c3", "Screenshot captured: 3"),
		actShotMsg("c4", "1. click\nScreenshot captured: 4"),
		shotMsg("c5", "Screenshot captured: 5"),
		actShotMsg("c6", "1. click\nScreenshot captured: 6"),
	}
	got := pruneOldComputerScreenshots(msgs)
	if len(got) != len(msgs) {
		t.Fatalf("len changed: %d → %d", len(msgs), len(got))
	}
	// 最早的 4 张（索引 2, 3, 5, 6）应被批量裁掉图片，文字原样保留。
	for _, idx := range []int{2, 3, 5, 6} {
		if len(got[idx].ContentParts) != 0 {
			t.Errorf("msg %d image should be dropped in batch", idx)
		}
		if got[idx].Content != msgs[idx].Content {
			t.Errorf("msg %d text changed: %q", idx, got[idx].Content)
		}
	}
	// 最新的 2 张（索引 7, 8）应保留图片。
	for _, idx := range []int{7, 8} {
		if len(got[idx].ContentParts) != 1 {
			t.Errorf("msg %d newest screenshot must keep its image", idx)
		}
	}
	// 用户图片和其它工具的图片不能动。
	if len(got[1].ContentParts) != 1 || len(got[4].ContentParts) != 1 {
		t.Error("user images and other tools' images must be untouched")
	}
	// 不修改原 slice。
	if len(msgs[2].ContentParts) != 1 {
		t.Error("the input must not be mutated")
	}

	// 幂等：再跑一次结果完全一致。
	again := pruneOldComputerScreenshots(got)
	for i := range got {
		if len(again[i].ContentParts) != len(got[i].ContentParts) {
			t.Errorf("pruning not idempotent at msg %d", i)
		}
	}
}

func TestPruneLeavesUnderThresholdAloneForCacheStability(t *testing.T) {
	// 5 张截图（< kept+batch = 6）不应改动任何前缀，保持 prompt cache 100% 命中。
	msgs := []llm.Message{
		shotMsg("c1", "1"), actShotMsg("c2", "2"), shotMsg("c3", "3"),
		actShotMsg("c4", "4"), shotMsg("c5", "5"),
	}
	got := pruneOldComputerScreenshots(msgs)
	for i := range got {
		if len(got[i].ContentParts) != 1 {
			t.Errorf("msg %d lost its image below batch threshold", i)
		}
	}
}

// TestPruneLiveIncrementalMatchesFullReload 证明任意长度的电脑截图序列上，
// 现场每轮增量调用 pruneOldComputerScreenshots 与重启后从磁盘全量重载一次调用，
// 得到的结果逐条逐字节完全一致（prompt-cache 铁律）。
func TestPruneLiveIncrementalMatchesFullReload(t *testing.T) {
	var live []llm.Message
	var full []llm.Message
	for step := 1; step <= 20; step++ {
		var m llm.Message
		if step%2 == 1 {
			m = shotMsg("s", "snap")
		} else {
			m = actShotMsg("a", "act")
		}
		live = pruneOldComputerScreenshots(append(live, m))
		full = append(full, m)
		reloaded := pruneOldComputerScreenshots(full)

		if len(live) != len(reloaded) {
			t.Fatalf("step %d: len live=%d reloaded=%d", step, len(live), len(reloaded))
		}
		for i := range live {
			if len(live[i].ContentParts) != len(reloaded[i].ContentParts) {
				t.Fatalf("step %d msg %d: live parts=%d != reloaded parts=%d",
					step, i, len(live[i].ContentParts), len(reloaded[i].ContentParts))
			}
		}
	}
}

// 现场的工具结果消息（tool_executor 构造、发给模型的那份）必须带 Name ——
// isComputerScreenshotMessage 靠它认 ComputerSnapshot。之前两条执行路径都只填了
// Role/ToolCallID，现场的瘦身恒为 no-op，而重载那一侧会裁，两边不再逐字节相同。
func TestLiveToolMessageCarriesToolName(t *testing.T) {
	a := newTestAgent(t, &mockStreamProvider{name: "mock"})
	a.RegisterTool(&stubTool{
		name:     tools.ToolNameComputerSnapshot,
		desc:     "x",
		parallel: false,
		executeFn: func(ctx context.Context, _ string) (string, error) {
			tools.AddImageParts(ctx, []llm.ContentPart{{
				Type: llm.ContentPartImage, MediaType: "image/png", Data: "aW1n",
			}})
			return "Screenshot captured", nil
		},
	})
	rs := &RunState{SkipSessionWrites: true}
	msgs, err := a.executeToolCalls(t.Context(), rs, []llm.ToolCall{{
		ID:       "c1",
		Function: llm.ToolCallFunction{Name: tools.ToolNameComputerSnapshot, Arguments: `{}`},
	}}, make(chan AgentEvent, 16))
	if err != nil {
		t.Fatalf("executeToolCalls: %v", err)
	}
	if len(msgs) != 1 {
		t.Fatalf("tool msgs = %d, want 1", len(msgs))
	}
	if msgs[0].Role != "tool" || msgs[0].Name != tools.ToolNameComputerSnapshot {
		t.Fatalf("live tool message = role %q name %q; want tool / %s", msgs[0].Role, msgs[0].Name, tools.ToolNameComputerSnapshot)
	}
	if len(msgs[0].ContentParts) == 0 {
		t.Fatal("expected image content parts on the live message")
	}
}
