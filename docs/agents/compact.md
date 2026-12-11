# Tachi —— 压缩手册

压缩这条路都在这份文件里：`agent/agent_compact.go`（`doCompact`）、`agent/agent_loop.go`（`maybeAutoCompact`，自动压缩的那次触发）、`agent/compact.go`（`CompleteCompact` / `FinalizeCompact`）、`agent.CompactRunOptions`、任何前端的 `/compact`（tui、desktop、acp、channel），以及 `AgentEventAutoCompact*` 的处理器。

## 目录

| 章节 | 什么时候读 |
| --- | --- |
| **两个触发器，一套机制** | 你动任何前端的 `/compact`、自动压缩那次触发，或一次把工具全藏起来的运行 |
| **裁剪（/trim）——不换会话的那条路** | 你动 `agent/trim.go`、`session/trim.go`、任一前端的 `/trim`，或有人问「为什么工具输出不见了」 |
| **子会话的记录** | 你动 `FinalizeCompact`，或给会话 meta 加字段 |
| **前端欠这次交接什么** | 你动某个前端的压缩命令，或 `AgentEventAutoCompact*` 的处理器 |

## 两个触发器，一套机制

- **手打的 `/compact` 就是一轮普通对话**，它的用户消息本身就是压缩指令（`agent/commands.BuildCompactInstruction`）——模型必须**看见**整段历史才总结得出来，侧信道调用做不到这一点。循环的自动压缩（`maybeAutoCompact`，阈值在 `compact.threshold`）是另一个触发器。两者都止于 `FinalizeCompact`：对话搬进一个**子**会话，子会话的记录以摘要和「请基于以上摘要继续对话。」开头，父会话留着压缩前的历史，两者互链（`compacted_child_id` / `compacted_parent_id`）。
- **一次压缩运行带着 `agent.CompactRunOptions()`——两半都要，而第二半才是承重的那半。** 第一半（`WithForbidToolExec`）保留线上 `tools` 前缀不动（让压缩请求本身继续命中 `tools → system → messages` 前缀缓存，避免在窗口最满时全价重读整段历史），但在执行侧拦截任何误发的工具调用并要求模型直接输出摘要；自动压缩的 `llmCompactStrategy.CompactWithPrefix` 同样沿用当前活着的 `tools` 列表，仅当模型返回空正文且带工具调用时才回退一次无工具请求。**把本循环自己的自动压缩关掉（`noAutoCompact`）**才是让指令留在模型眼前的那一半——否则历史按定义已经越过阈值，循环会在自己顶上先自动压缩，把指令吞掉。桌面冒烟场景 `compact-race` 钉住它。
- **保留最近一轮与状态迁移**：`FinalizeCompact` 在切会话前提取旧会话最近一轮真实问答（跳过 `/compact` 指令本身，单侧上限 `compactKeepTurnMaxRunes` = 4000 字符）一并写入子会话；自动压缩若在回合中途触发，还会保留当前尚未答完的用户请求并确保历史以 `user` 结尾。`CompleteCompact` 会把旧会话的 MCP `DiscoveredSet` 迁入新会话、重置一次性提醒并收集新会话的首轮提醒块（写为 `MessageTypeReminder` 紧贴首条 `user` 消息，保证从磁盘重载逐字节一致）、清空 `ReadTool` 缓存与 `FileTracker`；自动压缩切会话前会先对旧会话当前回合执行 `endCheckpointTurn` 收口快照。活跃计划（`SavePlan` / `PlanTrackingReminder`）按 `LogicalConversation` 归属，天然跨压缩延续。

## 裁剪（/trim）——不换会话的那条路

- **裁剪和压缩是两件事，别让它们互相冒充。** 压缩调用一次模型、把对话搬进子会话；裁剪不调模型、不动会话，只把**旧工具输出的正文**换成一行说明（`agent/trim.go` 的 `planToolResultTrim`，落盘在 `session/trim.go` 的 `TrimToolResults`）。它存在的原因是体积分布：一个 4MB 的会话里约 45% 是工具输出、约 48% 是思考块，真正的对话只有几个百分点。
- **触发只有手动一种**（`/trim`，桌面与 TUI；channel / ACP 不在注册表里）。不要把它挂进 `maybeAutoCompact`：一次裁剪会让 provider 的前缀缓存在**第一条被裁的记录**处断开（`docs/agents/prompt-cache.md`），这次重读是花钱买空间，该由用户决定何时买。压缩则本来就要花一次 API 调用，性质不同。
- **改写只碰它点名的行。** `FileStore.TrimToolResults` 逐行处理 messages.jsonl：只有命中的 `tool_result` 记录会被重新序列化，其余每一行都**逐字节**原样抄回。重排一个未改动的记录（`Args` 的 JSON 键序、一个浮点数）就足以让前缀从那里起漂移——这是整个操作赖以成立的那条不变量。
- **原文必须留着。** 改写前先把整份 messages.jsonl 抄进会话目录的 `trimmed/messages-<tag>.jsonl`（在改写**之前**写，和 `truncateJSONL` 同一顺序：崩在中间只会多一份，不会少）。`TrimReport.Sidecar` 会把它报出去；TUI 的提示和桌面的通知都把这句话说给用户听。
- **`AskUserQuestion` 的结果永远不裁**（`trimKeepTools`）。它的「输出」是用户做过的选择，模型没有别的办法再问一次；`SubAgent` / `DelegateTask` / `RemoteTask` 同样保留，那是别人已经蒸馏过的答案。其余规则：窗口是**位置**不是计数（最新 8 条结果一律不动，小结果也算在窗口里），小于 2000 字符不动，带图片的结果不论多长都算候选——裁掉图片 part 是目的之一，blob 留在 `images/` 下不删。
- **图片另有一条按字节的规则，而且能越过那 8 条窗口**（`trimImageBudgetBytes`，4MB）。最新的那张永远留着，更旧的从新往旧按预算留；一串截图后面没有更老的结果可裁、请求却还是发不出去，这就是 413 的形状，所以近窗口里超预算的图也裁。字节从 `SessionManager.LoadImage` 问（`imageSizeLookup`，每个 ref 只读一次）。报数时 `TrimReport.BytesSaved`（图片）与 `CharsSaved`（文字）分开：一张截图在字符上只有一行说明的长度，混在一起就会报出「释放 121 字符」这种把失败说成成功的数字。
- **记录才是真相，所以活着的 history 要跟着重来。** `agent.TrimToolResults` 读的是会话记录、改完再用 `LoadSessionHistory` 重建（和 rewind 同一个规矩），`TrimReport.History` 就是重建结果，前端直接采纳；估计值用 `reestimateAfterHistoryRewrite` 重算并丢掉锚点（它描述的是还带着那些输出的一次真实请求）。`compactEstimate` 也一起清掉。
- **桌面的 transcript 收到 `agent:trimmed` 后会从磁盘重载**（`App.tsx`）：屏幕上的卡片还显示着已经被改写的输出，只有记录知道现在的对话长什么样——和 rewind 同一个理由。TUI 不重绘，卡片保持原样直到会话被重新加载；这不是 bug，是没做。

## 子会话的记录

- **`FinalizeCompact` 不拷贝的会话 meta 字段，全都被悄悄置零**，而且不会报出来。每一个都有自己的坏法：`AdditionalDirs`/`ProjectID`（工具、提示词和检查点在一棵错的树里彼此自洽）、`ThinkingLevel`（用户 `/thinking` 的会话级覆写丢失）、`Pinned`（折叠掉的那一行上有个看不见的状态，外加对会话清理的永久豁免）、`Kind`/`SkipDream`/`SourceNodeID`（一个远端任务回来时变成用户自己的本地对话——就来源而言，是一份不再说明是谁干的活的记录）。给 meta 加字段，就是要决定它随不随对话走：`agent/compact_test.go` 钉住路径字段与 `ThinkingLevel`，`agent/managed_test.go` 钉住那三个把会话标记为远端执行的字段。 `SkipApproval` 是**故意**不跟着走的那一个（一次新的对话，没人被问过它要不要审批），而它的坏法是反过来的：agent 那一半不会自己知道记录变了，于是新会话顶着「需要审批」却被照旧放行——所以它由**桌面**在搬家那一刻重新指向（`followCompaction`），钉在 `desktop/compaction_test.go`。
- **`ThreadID` 和 `Pinned` 是「搬走」，不是拷贝**——父会话在同一步把它们放开。一个绑定，只由它仍然有意义的那个记录持有：一份留在父会话上的 thread 绑定，会让 `FindByThreadID` 解析到压缩前的历史，压缩之后每一轮过去都会再触发一次压缩，就是这么来的。

## 前端欠这次交接什么

- **前端的压缩命令，绝不能去完成一次会话已经搬走的压缩。** 它们共用一个形状——跑压缩那一轮、把回复当摘要、调 `CompleteCompact`——而当循环反正已经压缩过时，每一个都得拒绝后半段：
  - desktop 盯着该 run 自己的流，等一个成功的 `AgentEventAutoCompactDone`，然后不做交接就返回；事件处理器已经写下的那条记录，就是 `endTurn` 的 `followCompaction` 认的那条（处理器在 `desktop/commands.go`，`followCompaction` 在 `desktop/compaction.go`）；
  - TUI 留着 `Model.autoCompacted`——同一个事件置位，轮开始时清空——并在 `TurnComplete` 丢弃压缩前的 `savedHistory` 而不是恢复它（`tui/model_events.go`）。恢复就是把这**旧**历史摆到一个在磁盘上已是子会话的会话前面：下一个请求会把它发出去、再次越过阈值，读者的 `/compact` 看起来就像什么都没干。
  有 `CompactRunOptions` 在，这两条路都到不了；它们是它底下的兜底，而不是那个修复。
- **`compact`、`compact-race`、`auto-compact` 是这条路线的冒烟场景**——这里任何改动都要三个都跑（`make desktop-smoke ARGS="-run compact,compact-race,auto-compact"`）。
