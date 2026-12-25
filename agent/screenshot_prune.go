package agent

import (
	"github.com/monsterxx03/tachi/agent/tools"
	"github.com/monsterxx03/tachi/llm"
)

const (
	// computerScreenshotsKept 是批量清理后保留的最近电脑操作截图数。
	computerScreenshotsKept = 2
	// computerScreenshotsBatch 是触发一次批量清理的溢出步长：
	// 攒到 kept + batch（即 6 张）时，才一次性裁掉最早的 batch（4 张）回到 kept（2 张）。
	// 相比「每多 1 张就裁掉最老的 1 张」，这样连续 4 张新图期间前面历史消息完全不变，
	// 前缀缓存命中率高得多，同时数学上严格保证：
	//   - 现场增量调用（每轮裁完只剩 2..5 张）与重启后全量重建（从盘上加载全部历史再一次裁）
	//     对任意长度的历史逐字节完全一致；
	//   - 幂等（同一份历史连调两次结果相同）。
	computerScreenshotsBatch = 4
)

// pruneOldComputerScreenshots drops the image parts of older computer screenshots in batches
// (keeping at least computerScreenshotsKept newest screenshots, up to kept+batch-1 between
// batch cleanups) so the prompt prefix stays cache-stable across most steps.
//
// 结果只由这份消息列表本身决定（同一份历史 → 同一份输出）：现场发出的那一份与重载后从
// session 记录重建的那一份必须逐字节相同，否则 prompt cache 会从第一个差异点起失效。
// 重建那一侧在 ConvertSessionToLLMMessages 的末尾调它，现场这一侧在循环里每次请求前调它。
// 覆盖 ComputerSnapshot 与 ComputerAct（末尾附带 snapshot="screenshot"）的图片，用户贴的图
// 和其他工具的图不动。
func pruneOldComputerScreenshots(msgs []llm.Message) []llm.Message {
	total := 0
	for i := range msgs {
		if isComputerScreenshotMessage(&msgs[i]) {
			total++
		}
	}
	if total < computerScreenshotsKept+computerScreenshotsBatch {
		return msgs
	}

	drop := ((total - computerScreenshotsKept) / computerScreenshotsBatch) * computerScreenshotsBatch
	if drop <= 0 {
		return msgs
	}

	out := make([]llm.Message, len(msgs))
	copy(out, msgs)
	for i := range out {
		if drop == 0 {
			break
		}
		if isComputerScreenshotMessage(&out[i]) {
			// 只摘掉图片 part；Content 里的那句文字记录原样留着。
			out[i].ContentParts = nil
			drop--
		}
	}
	return out
}

func isComputerScreenshotMessage(m *llm.Message) bool {
	if m.Role != "tool" || (m.Name != tools.ToolNameComputerSnapshot && m.Name != tools.ToolNameComputerAct) {
		return false
	}
	for _, p := range m.ContentParts {
		if p.Type == llm.ContentPartImage {
			return true
		}
	}
	return false
}
