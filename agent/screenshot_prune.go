package agent

import (
	"github.com/monsterxx03/tachi/agent/tools"
	"github.com/monsterxx03/tachi/llm"
)

// computerScreenshotsKept 是留在请求里的最近几张电脑操作截图。再往前的 ComputerSnapshot
// 结果只保留它自己的文字（「Screenshot captured: window_id=… app=… title=…」），图片 part 拿掉
// —— 十几步操作下来，每一步一张高清图会把对话撑爆、越往后越慢越贵（design「怎么控费用」）。
// 完整的记录（含图片）仍在本机会话里，回看不受影响。
const computerScreenshotsKept = 2

// pruneOldComputerScreenshots drops the image parts of all but the newest
// computerScreenshotsKept ComputerSnapshot results from the history sent to the model.
//
// 结果只由这份消息列表本身决定（同一份历史 → 同一份输出）：现场发出的那一份与重载后从
// session 记录重建的那一份必须逐字节相同，否则 prompt cache 会从第一个差异点起失效。
// 重建那一侧在 ConvertSessionToLLMMessages 的末尾调它，现场这一侧在循环里每次请求前调它。
// 只动 ComputerSnapshot（别的工具返回的图和用户贴的图不动）。
func pruneOldComputerScreenshots(msgs []llm.Message) []llm.Message {
	total := 0
	for i := range msgs {
		if isComputerScreenshotMessage(&msgs[i]) {
			total++
		}
	}
	if total <= computerScreenshotsKept {
		return msgs
	}

	out := make([]llm.Message, len(msgs))
	copy(out, msgs)
	drop := total - computerScreenshotsKept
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
	if m.Role != "tool" || m.Name != tools.ToolNameComputerSnapshot {
		return false
	}
	for _, p := range m.ContentParts {
		if p.Type == llm.ContentPartImage {
			return true
		}
	}
	return false
}
