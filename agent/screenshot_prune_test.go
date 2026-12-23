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
		ContentParts: []llm.ContentPart{{Type: llm.ContentPartImage, MediaType: "image/png", Data: "aW1n"}},
	}
}

func TestPruneOldComputerScreenshots(t *testing.T) {
	userImg := llm.Message{Role: "user", Content: "pic",
		ContentParts: []llm.ContentPart{{Type: llm.ContentPartImage, MediaType: "image/png", Data: "dXNlcg=="}}}
	otherToolImg := llm.Message{Role: "tool", Name: "SomeOtherTool", ToolCallID: "o1",
		Content:      "out",
		ContentParts: []llm.ContentPart{{Type: llm.ContentPartImage, MediaType: "image/png", Data: "b3RoZXI="}}}
	msgs := []llm.Message{
		{Role: "user", Content: "go"},
		userImg,
		shotMsg("c1", "Screenshot captured: first"),
		{Role: "assistant", Content: "next"},
		otherToolImg,
		shotMsg("c2", "Screenshot captured: second"),
		shotMsg("c3", "Screenshot captured: third"),
	}
	got := pruneOldComputerScreenshots(msgs)
	if len(got) != len(msgs) {
		t.Fatalf("len changed: %d → %d", len(msgs), len(got))
	}
	if len(got[2].ContentParts) != 0 {
		t.Error("the oldest computer screenshot image should be dropped")
	}
	if got[2].Content != "Screenshot captured: first" {
		t.Errorf("the text record must stay verbatim: %q", got[2].Content)
	}
	if len(got[5].ContentParts) != 1 || len(got[6].ContentParts) != 1 {
		t.Error("the two newest screenshots must keep their images")
	}
	if len(got[1].ContentParts) != 1 || len(got[4].ContentParts) != 1 {
		t.Error("user images and other tools' images must be untouched")
	}
	if len(msgs[2].ContentParts) != 1 {
		t.Error("the input must not be mutated")
	}

	// 幂等：再跑一次结果一样（现场每一步都会跑）。
	again := pruneOldComputerScreenshots(got)
	if len(again[2].ContentParts) != 0 || len(again[5].ContentParts) != 1 || len(again[6].ContentParts) != 1 {
		t.Error("pruning must be idempotent")
	}
}

func TestPruneLeavesShortHistoriesAlone(t *testing.T) {
	msgs := []llm.Message{shotMsg("c1", "a"), shotMsg("c2", "b")}
	got := pruneOldComputerScreenshots(msgs)
	for i := range got {
		if len(got[i].ContentParts) != 1 {
			t.Errorf("msg %d lost its image with only 2 screenshots", i)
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
