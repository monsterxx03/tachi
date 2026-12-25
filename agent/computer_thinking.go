package agent

import (
	"strings"

	cmds "github.com/monsterxx03/tachi/agent/commands"
	"github.com/monsterxx03/tachi/agent/tools"
	"github.com/monsterxx03/tachi/computer"
	"github.com/monsterxx03/tachi/config"
	"github.com/monsterxx03/tachi/llm"
)

// 电脑模式「快执行 / 慢思考」动态换挡（方案 A）：
//   - 每轮第 1 步、出错、触发循环/停滞警告、用户插话/纠正、接管返回、或每连续快跑
//     computerFastBurstMax 步后，使用用户原本的思考深度（正常规划/纠偏）；
//   - 连续顺利的常规电脑操作中间步，自动切到「快执行」档：
//       * 支持安全关闭思考的模型（OpenAI Responses 支持 none 的模型、DeepSeek）直接关思考；
//       * Anthropic（同轮中途 disabled 会因历史 thinking block 报 400 且断缓存）及不支持
//         关思考的推理模型，保持开启并降到 low；
//       * 只降不升：若用户本来已关思考或已低于目标快档，保持原样。

const computerFastBurstMax = 6

// computerModeActive reports whether desktop computer mode is currently on.
// Swapped in tests to keep them isolated from global computer.State.
var computerModeActive = func() bool {
	return computer.CurrentState().Mode
}

// isRoutineComputerTool reports whether name is a routine computer-use tool whose
// clean completion allows the next iteration to run in fast-action thinking mode.
// ComputerHandoff is deliberately excluded: returning from a user handoff needs full
// reasoning to re-assess what the user changed on screen.
func isRoutineComputerTool(name string) bool {
	switch name {
	case tools.ToolNameComputerAct,
		tools.ToolNameComputerSnapshot,
		tools.ToolNameComputerListWindows,
		tools.ToolNameComputerLaunchApp:
		return true
	default:
		return false
	}
}

// updateComputerFastState updates RunState's fast-action eligibility after one tool batch.
// Only a batch consisting solely of routine computer tools with no errors, no loop/stall
// WARNING, and no user interruption/correction keeps fast mode eligible.
func updateComputerFastState(rs *RunState, toolCalls []llm.ToolCall, toolMsgs []llm.Message) {
	if rs == nil || len(toolCalls) == 0 || !computerModeActive() {
		if rs != nil {
			rs.resetComputerFast()
		}
		return
	}
	for _, tc := range toolCalls {
		if !isRoutineComputerTool(tc.Function.Name) {
			rs.resetComputerFast()
			return
		}
	}
	for _, m := range toolMsgs {
		if m.IsError || toolOutputNeedsDeliberation(m.Content) {
			rs.resetComputerFast()
			return
		}
	}
	rs.computerFastReady = true
}

// toolOutputNeedsDeliberation checks whether a computer tool's output signals a loop/stall
// warning or a user mid-action interruption/correction that requires normal thinking.
func toolOutputNeedsDeliberation(content string) bool {
	return strings.Contains(content, "WARNING:") ||
		strings.Contains(content, "The user interrupted")
}

// computerChatOptionsForCall computes the per-iteration ChatOptions for runLoop.
// Returns the effective options and whether this call is using the fast-action override.
func (a *AIAgent) computerChatOptionsForCall(rs *RunState, provider llm.Provider, base llm.ChatOptions) (llm.ChatOptions, bool) {
	if rs == nil || provider == nil || !computerModeActive() {
		return base, false
	}
	// Never downgrade the first API call of a turn (initial planning / new user intent).
	if rs.APICalls <= 1 {
		return base, false
	}
	supported := a.Config.Resolved.ThinkingEfforts

	if !rs.computerFastReady {
		// Returning to normal thinking: guard DeepSeek against 400 if an earlier assistant
		// tool_call in the SAME user sub-turn ran with thinking disabled (lacks reasoning_content).
		if isDeepSeekOpenAI(provider) && hasDisabledToolCallInCurrentSubturn(rs.Messages) {
			return fastComputerChatOptions(base, provider, supported), true
		}
		return base, false
	}

	// Periodic check-in: after computerFastBurstMax consecutive fast calls, spend one normal
	// thinking iteration to verify progress before resuming fast execution.
	if rs.computerFastSteps >= computerFastBurstMax {
		rs.computerFastSteps = 0
		if isDeepSeekOpenAI(provider) && hasDisabledToolCallInCurrentSubturn(rs.Messages) {
			return fastComputerChatOptions(base, provider, supported), true
		}
		return base, false
	}

	fastOpts := fastComputerChatOptions(base, provider, supported)
	if chatThinkingEqual(fastOpts, base) {
		return base, false
	}
	rs.computerFastSteps++
	return fastOpts, true
}

// fastComputerChatOptions returns the downgraded ChatOptions for a fast computer-use step.
// It strictly only downgrades (never raises above base) and respects each provider's protocol.
func fastComputerChatOptions(base llm.ChatOptions, provider llm.Provider, supportedEfforts []string) llm.ChatOptions {
	// Already disabled: nothing faster to switch to.
	if base.Thinking != nil && !*base.Thinking {
		return base
	}
	if provider == nil {
		return base
	}

	out := base
	pType := provider.Name()
	model := provider.Model()

	switch {
	case pType == config.ProviderTypeAnthropic:
		// Anthropic forbids switching thinking to disabled mid-turn when prior assistant
		// messages carry thinking blocks (and toggling breaks cache). Lower effort to "low".
		return downgradeToLowEffort(out, supportedEfforts)

	case pType == config.ProviderTypeOpenAIResponses:
		// Responses API does not resend prior reasoning blocks, so toggling effort="none"
		// is safe mid-turn whenever the model/endpoint accepts "none".
		if canDisableResponsesThinking(model, supportedEfforts) {
			off := false
			out.Thinking = &off
			out.ThinkingEffort = ""
			return out
		}
		return downgradeToLowEffort(out, supportedEfforts)

	case isDeepSeekOpenAI(provider):
		if cmds.IsThinkingLevelSupported("none", supportedEfforts) {
			off := false
			out.Thinking = &off
			out.ThinkingEffort = ""
			return out
		}
		return downgradeToLowEffort(out, supportedEfforts)

	default:
		// Generic OpenAI-compatible chat-completions endpoints: passing Thinking=false omits
		// reasoning_effort (which falls back to server default), so explicitly set "low".
		return downgradeToLowEffort(out, supportedEfforts)
	}
}

func canDisableResponsesThinking(model string, supportedEfforts []string) bool {
	if !cmds.IsThinkingLevelSupported("none", supportedEfforts) {
		return false
	}
	return llm.ModelSupportsReasoningEffortNone(model)
}

func isDeepSeekOpenAI(provider llm.Provider) bool {
	return provider != nil &&
		provider.Name() == config.ProviderTypeOpenAI &&
		strings.Contains(strings.ToLower(provider.Model()), "deepseek")
}

func downgradeToLowEffort(base llm.ChatOptions, supportedEfforts []string) llm.ChatOptions {
	if !cmds.IsThinkingLevelSupported("low", supportedEfforts) {
		return base
	}
	if thinkingRank(base.Thinking, base.ThinkingEffort) <= thinkingRank(nil, "low") {
		return base
	}
	out := base
	out.ThinkingEffort = "low"
	return out
}

func thinkingRank(thinking *bool, effort string) int {
	if thinking != nil && !*thinking {
		return 0
	}
	switch strings.ToLower(strings.TrimSpace(effort)) {
	case "none":
		return 0
	case "low":
		return 1
	case "medium":
		return 2
	case "high":
		return 3
	case "xhigh":
		return 4
	case "max":
		return 5
	default:
		// Empty = provider/model default (typically medium or high).
		return 3
	}
}

func chatThinkingEqual(a, b llm.ChatOptions) bool {
	aOff := a.Thinking != nil && !*a.Thinking
	bOff := b.Thinking != nil && !*b.Thinking
	if aOff != bOff {
		return false
	}
	aOn := a.Thinking != nil && *a.Thinking
	bOn := b.Thinking != nil && *b.Thinking
	return aOn == bOn && a.ThinkingEffort == b.ThinkingEffort
}

// hasDisabledToolCallInCurrentSubturn reports whether, since the last user-role boundary
// in messages (including tool messages with images, which OpenAIProvider flushes as a user
// message), there is an assistant tool-call message without ThinkingBlocks.
// DeepSeek's thinking mode requires reasoning_content on every assistant tool-call message
// within the same user sub-turn, so we avoid flipping back to enabled mid-subturn when one
// is missing (the next screenshot, steer, or user turn starts a fresh sub-turn).
func hasDisabledToolCallInCurrentSubturn(messages []llm.Message) bool {
	for i := len(messages) - 1; i >= 0; i-- {
		m := messages[i]
		if m.Role == "user" || m.Role == llm.RoleSteer {
			return false
		}
		if m.Role == "tool" && hasImagePart(m.ContentParts) {
			return false
		}
		if m.Role == "assistant" && len(m.ToolCalls) > 0 && len(m.ThinkingBlocks) == 0 {
			return true
		}
	}
	return false
}

func hasImagePart(parts []llm.ContentPart) bool {
	for _, p := range parts {
		if p.Type == llm.ContentPartImage {
			return true
		}
	}
	return false
}
