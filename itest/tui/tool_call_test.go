//go:build integration

package tui_test

// M1.2 工具调用循环 & 过程折叠:
//   - 单工具调用：运行中显示动画 + Bash(...)，完成后直接单行紧凑展示 ✓ Bash(ls) · README.md
//   - 多工具调用：完成后默认折叠为「▸ 2 步 · 跑 2 命令  Ctrl+E 展开」，按 Ctrl+E 展开树状明细

import (
	"time"

	"github.com/monsterxx03/tachi/itest/harness"
	"github.com/monsterxx03/tachi/itest/mockllm"
	"github.com/monsterxx03/tachi/itest/tui"
	"github.com/onsi/ginkgo/v2"
	"github.com/onsi/gomega"
)

var _ = ginkgo.Describe("TUI 工具调用循环", func() {
	ginkgo.DescribeTable("单工具调用: Bash 执行 → 折叠摘要/结果回传 + 最终回答",
		func(_ ginkgo.SpecContext, p mockllm.Protocol) {
			mock, home := startMock(p, []mockllm.Step{
				{Reply: mockllm.Stream(
					mockllm.Thinking("让我查一下目录"),
					mockllm.ToolCallStart("call_1", "Bash", `{"command":"ls"}`),
					mockllm.Pause(200*time.Millisecond),
					mockllm.Usage(120, 30),
					mockllm.Finish("tool_calls"),
					mockllm.Done(),
				)},
				{
					Require: mockllm.HasToolResult("call_1", gomega.ContainSubstring("README.md")),
					Reply: mockllm.Stream(
						mockllm.Text("目录里有 README.md。"),
						mockllm.Usage(200, 20),
						mockllm.Finish("stop"),
						mockllm.Done(),
					),
				},
			}, harness.WithBashAllow())
			s := launch(home, mock, tui.WithSeedFiles(map[string]string{"README.md": "# Fixture\n"}))

			s.Type("看一下当前目录")
			s.Enter()

			// 最终回答渲染且回到空闲
			s.Expect("目录里有 README.md。", specTimeout)
			s.WaitIdle(2, specTimeout)

			// thinking + Bash 构成多步过程，默认折叠为摘要条
			s.Expect("▸ 1 步 · 跑 1 命令", specTimeout)
			// 按 Ctrl+E 展开后可见具体工具行与结果摘要
			s.Key("ctrl+e")
			s.Expect("✓ Bash(ls)", specTimeout)
			s.Expect("README.md", specTimeout)

			// agent loop 确实把工具结果回传了第二次请求
			gomega.Expect(mock.Requests()).To(gomega.HaveLen(2))
			gomega.Expect(mock.Requests()[1].Messages).To(gomega.ContainElement(gomega.SatisfyAll(
				gomega.HaveField("Role", "tool"),
				gomega.HaveField("ToolCallID", "call_1"),
				gomega.HaveField("Content", gomega.ContainSubstring("README.md")),
			)))
			gomega.Expect(mock.Error()).NotTo(gomega.HaveOccurred())
		},
		ginkgo.Entry("OpenAI", mockllm.ProtocolOpenAI, ginkgo.SpecTimeout(90*time.Second)),
		ginkgo.Entry("Anthropic", mockllm.ProtocolAnthropic, ginkgo.SpecTimeout(90*time.Second)),
		ginkgo.Entry("OpenAI Responses", mockllm.ProtocolOpenAIResponses, ginkgo.SpecTimeout(90*time.Second)),
	)

	ginkgo.DescribeTable("多工具并行调用: 默认折叠为 2 步摘要，Ctrl+E 展开可见全部工具",
		func(_ ginkgo.SpecContext, p mockllm.Protocol) {
			mock, home := startMock(p, []mockllm.Step{
				{Reply: mockllm.Stream(
					mockllm.ToolCallStart("call_1", "Bash", `{"command":"echo one"}`),
					mockllm.ToolCallStart("call_2", "Bash", `{"command":"echo two"}`),
					mockllm.Pause(300*time.Millisecond),
					mockllm.Usage(120, 30),
					mockllm.Finish("tool_calls"),
					mockllm.Done(),
				)},
				{
					Require: mockllm.HasToolResult("call_1", gomega.ContainSubstring("one")),
					Reply: mockllm.Stream(
						mockllm.Text("两个命令都执行完了。"),
						mockllm.Usage(200, 20),
						mockllm.Finish("stop"),
						mockllm.Done(),
					),
				},
			}, harness.WithBashAllow())
			s := launch(home, mock)

			s.Type("并行执行")
			s.Enter()

			s.Expect("两个命令都执行完了。", specTimeout)
			s.WaitIdle(2, specTimeout)

			// 默认折叠态
			s.Expect("▸ 2 步 · 跑 2 命令", specTimeout)

			// 按 Ctrl+E 展开明细树
			s.Key("ctrl+e")
			s.Expect("▾ 2 步 · 跑 2 命令", specTimeout)
			s.Expect("✓ Bash(echo one)", specTimeout)
			s.Expect("✓ Bash(echo two)", specTimeout)

			// 再按 Ctrl+E 收起
			s.Key("ctrl+e")
			s.Expect("▸ 2 步 · 跑 2 命令", specTimeout)

			// 第二轮同时回传两个 tool result
			gomega.Expect(mock.Requests()).To(gomega.HaveLen(2))
			msgs := mock.Requests()[1].Messages
			gomega.Expect(msgs).To(gomega.ContainElement(gomega.SatisfyAll(
				gomega.HaveField("Role", "tool"), gomega.HaveField("ToolCallID", "call_1"))))
			gomega.Expect(msgs).To(gomega.ContainElement(gomega.SatisfyAll(
				gomega.HaveField("Role", "tool"), gomega.HaveField("ToolCallID", "call_2"))))
			gomega.Expect(mock.Error()).NotTo(gomega.HaveOccurred())
		},
		ginkgo.Entry("OpenAI", mockllm.ProtocolOpenAI, ginkgo.SpecTimeout(90*time.Second)),
		ginkgo.Entry("Anthropic", mockllm.ProtocolAnthropic, ginkgo.SpecTimeout(90*time.Second)),
		ginkgo.Entry("OpenAI Responses", mockllm.ProtocolOpenAIResponses, ginkgo.SpecTimeout(90*time.Second)),
	)

	ginkgo.It("权限确认卡片: Bash 确认提示带按钮胶囊，按 y 允许后继续执行", func(_ ginkgo.SpecContext) {
		mock, home := startMock(mockllm.ProtocolOpenAI, []mockllm.Step{
			{Reply: mockllm.Stream(
				mockllm.ToolCallStart("call_ask", "Bash", `{"command":"echo confirmed_ok"}`),
				mockllm.Usage(100, 20),
				mockllm.Finish("tool_calls"),
				mockllm.Done(),
			)},
			{
				Require: mockllm.HasToolResult("call_ask", gomega.ContainSubstring("confirmed_ok")),
				Reply: mockllm.Stream(
					mockllm.Text("命令已确认并完成。"),
					mockllm.Usage(150, 20),
					mockllm.Finish("stop"),
					mockllm.Done(),
				),
			},
		}, harness.WithBashAsk())
		s := launch(home, mock)

		s.Type("跑个命令")
		s.Enter()

		// 确认卡片与底部操作栏
		s.Expect("Bash Command Confirmation", specTimeout)
		s.Expect("执行此命令？", specTimeout)
		s.Expect("允许一次", specTimeout)

		s.Key("y")
		s.Expect("命令已确认并完成。", specTimeout)
		s.WaitIdle(2, specTimeout)
	})
})
