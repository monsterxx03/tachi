//go:build integration

package tui_test

// M1.1 基础消息流 (docs §十): thinking → text → stop 全链路 — 进程内 TUI
// 驱动真实 Model + 真实 AIAgent，同一脚本在三协议下行为一致。断言面：
//   1. Screen() 渲染思考与回答（虚拟终端重建，与真实终端一致）
//   2. WaitIdle —— 主锚点是 mock 脚本被完整消费（收到 1 个请求）+ 状态栏回空闲
//   3. 会话文件落盘（home/session/<id>/messages.jsonl 含用户消息）
//   4. 状态栏显示 provider 信息（openai (mock-model)）

import (
	"os"
	"time"

	"github.com/monsterxx03/tachi/itest/mockllm"
	"github.com/onsi/ginkgo/v2"
	"github.com/onsi/gomega"
)

var _ = ginkgo.Describe("TUI 基础消息流", func() {
	ginkgo.DescribeTable("thinking → text → stop: 渲染 + 会话落盘 + 状态栏回空闲",
		func(_ ginkgo.SpecContext, p mockllm.Protocol) {
			mock, home := startMock(p, []mockllm.Step{{
				Reply: mockllm.Stream(
					mockllm.Thinking("让我想想"),
					mockllm.Text("你好,世界!"),
					mockllm.Usage(100, 20),
					mockllm.Finish("stop"),
					mockllm.Done(),
				),
			}})
			s := launch(home, mock)

			s.Type("你好")
			s.Enter()

			// 思考与回答都渲染到了屏幕（单 chunk 流式，虚拟终端可稳定断言）
			s.Expect("让我想想", specTimeout)
			s.Expect("你好,世界!", specTimeout)
			s.WaitIdle(1, specTimeout)

			// 状态栏显示 provider 信息（name (model)），会话创建后标题回显
			gomega.Expect(s.Screen()).To(gomega.ContainSubstring(providerInfoFor(p)))

			// agent loop 只打了一次 mock，脚本完整消费
			gomega.Expect(mock.Requests()).To(gomega.HaveLen(1))
			gomega.Expect(mock.Error()).NotTo(gomega.HaveOccurred())

			// 会话文件落盘：home/session/<id>/messages.jsonl 含用户消息
			files := sessionMessageFiles(home)
			gomega.Expect(files).NotTo(gomega.BeEmpty())
			data, err := os.ReadFile(files[0])
			gomega.Expect(err).NotTo(gomega.HaveOccurred())
			gomega.Expect(string(data)).To(gomega.ContainSubstring("你好"))
		},
		ginkgo.Entry("OpenAI", mockllm.ProtocolOpenAI, ginkgo.SpecTimeout(90*time.Second)),
		ginkgo.Entry("Anthropic", mockllm.ProtocolAnthropic, ginkgo.SpecTimeout(90*time.Second)),
		ginkgo.Entry("OpenAI Responses", mockllm.ProtocolOpenAIResponses, ginkgo.SpecTimeout(90*time.Second)),
	)

	ginkgo.DescribeTable("thinking 多轮回传: 第二轮请求带回 assistant 思考块",
		func(_ ginkgo.SpecContext, p mockllm.Protocol) {
			mock, home := startMock(p, []mockllm.Step{
				{Reply: mockllm.Stream(
					mockllm.Thinking("我在思考第一轮"),
					mockllm.Text("第一步"),
					mockllm.Usage(100, 20),
					mockllm.Finish("stop"),
					mockllm.Done(),
				)},
				{
					// 第二轮：上一轮的 thinking 必须原样回传（Responses 协议
					// 设计上不回传 reasoning，见 mockllm.HasThinking 注释）
					Require: thinkingRoundTrip(p, "我在思考第一轮"),
					Reply: mockllm.Stream(
						mockllm.Text("第二轮回答"),
						mockllm.Usage(150, 10),
						mockllm.Finish("stop"),
						mockllm.Done(),
					),
				},
			})
			s := launch(home, mock)

			s.Type("第一问")
			s.Enter()
			s.WaitIdle(1, specTimeout)

			// 回合结束后自动进入第二轮
			s.Type("第二问")
			s.Enter()
			s.WaitIdle(2, specTimeout)
			s.Expect("第二轮回答", specTimeout)

			gomega.Expect(mock.Requests()).To(gomega.HaveLen(2))
			gomega.Expect(mock.Error()).NotTo(gomega.HaveOccurred())
		},
		ginkgo.Entry("OpenAI", mockllm.ProtocolOpenAI, ginkgo.SpecTimeout(90*time.Second)),
		ginkgo.Entry("Anthropic", mockllm.ProtocolAnthropic, ginkgo.SpecTimeout(90*time.Second)),
		ginkgo.Entry("OpenAI Responses", mockllm.ProtocolOpenAIResponses, ginkgo.SpecTimeout(90*time.Second)),
	)

	// 提交之后、第一个 token 到达之前，TUI 处于 stateWaiting —— 这一段和 streaming 一样
	// 是"回合在跑"，所以输入必须照常可用、提交必须排进队列（见 model.go 的 turnRunning）。
	//
	// 这一格曾经是空的：handleKeyMsg 没有 stateWaiting 分支（落到 `return m, nil`），
	// setState 又把输入框 disable —— 于是这一段里敲的字被**静默吞掉**，用户按下回车后
	// 紧接着打的字就没了。CI 上它表现为随机失败：driver 的 WaitIdle 轮询的是**屏幕**，
	// 而请求计数由 mock 的 goroutine 先涨，所以它可能在"屏幕还停在上一帧 idle"时返回，
	// 接着敲的第二个问题正好落进这一格，第二个请求永远不会来。
	//
	// 这里用 Pause 把那一格撑成确定性的：请求 1 到达后立刻输入，断言它既**看得见**
	// （pending 形式），又真的作为第二个请求发出去；第二轮的 Require 钉住发出去的就是原文。
	ginkgo.DescribeTable("首 token 之前的输入不丢: 排队到下一轮而不是被吞",
		func(_ ginkgo.SpecContext, p mockllm.Protocol) {
			mock, home := startMock(p, []mockllm.Step{
				{Reply: mockllm.Stream(
					mockllm.Pause(1500*time.Millisecond), // 撑开 stateWaiting
					mockllm.Thinking("想一下"),
					mockllm.Text("第一答"),
					mockllm.Usage(100, 20),
					mockllm.Finish("stop"),
					mockllm.Done(),
				)},
				{
					Require: mockllm.HasUserMessage(gomega.ContainSubstring("第二问")),
					Reply: mockllm.Stream(
						mockllm.Text("第二答"),
						mockllm.Usage(150, 10),
						mockllm.Finish("stop"),
						mockllm.Done(),
					),
				},
			})
			s := launch(home, mock)

			s.Type("第一问")
			s.Enter()
			// 请求已到 mock，首个 delta 未到 —— 就是 CI 里 driver 可能返回的那一格。
			gomega.Eventually(func() int { return mock.RequestCount() }, specTimeout, 10*time.Millisecond).Should(gomega.Equal(1))
			s.Type("第二问")
			s.Enter()

			// 没丢：它以 pending 的形式出现在屏幕上。
			s.Expect("第二问", specTimeout)

			// 而且第一轮结束后真的发出去（这条就是 CI 上超时的那一步）。
			s.WaitIdle(2, specTimeout)
			s.Expect("第二答", specTimeout)
			gomega.Expect(mock.Requests()).To(gomega.HaveLen(2))
			gomega.Expect(mock.Error()).NotTo(gomega.HaveOccurred())
		},
		ginkgo.Entry("OpenAI", mockllm.ProtocolOpenAI, ginkgo.SpecTimeout(90*time.Second)),
		ginkgo.Entry("Anthropic", mockllm.ProtocolAnthropic, ginkgo.SpecTimeout(90*time.Second)),
		ginkgo.Entry("OpenAI Responses", mockllm.ProtocolOpenAIResponses, ginkgo.SpecTimeout(90*time.Second)),
	)
})

// thinkingRoundTrip selects the protocol-appropriate thinking round-trip
// assertion: positive (HasThinking) on OpenAI/Anthropic wires, negative
// (HasNoThinking) on the Responses wire which drops reasoning by design.
func thinkingRoundTrip(p mockllm.Protocol, text string) mockllm.RequireFunc {
	if p == mockllm.ProtocolOpenAIResponses {
		return mockllm.HasNoThinking()
	}
	return mockllm.HasThinking(gomega.ContainSubstring(text))
}

var _ = ginkgo.Describe("TUI 启动态", func() {
	ginkgo.It("启动即显示欢迎卡片、状态栏 provider 与输入占位提示", func() {
		mock, home := startMock(mockllm.ProtocolOpenAI, nil)
		s := launch(home, mock)

		// 初始帧: 欢迎卡片 (◆ tachi) + 状态栏 (● tachi │ provider) + 输入框占位
		gomega.Eventually(s.Screen, 10*time.Second).Should(gomega.ContainSubstring("◆ tachi"))
		gomega.Eventually(s.Screen, 10*time.Second).Should(gomega.ContainSubstring("openai (mock-model)"))
		gomega.Eventually(s.Screen, 10*time.Second).Should(gomega.ContainSubstring("Send a message"))
		gomega.Eventually(s.Screen, 10*time.Second).Should(gomega.ContainSubstring("● tachi │"))

		// 未发消息 → mock 零请求
		gomega.Expect(mock.RequestCount()).To(gomega.Equal(0))
	})
})
