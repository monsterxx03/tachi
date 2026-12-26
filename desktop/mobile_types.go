package main

// 线上类型的 Go 一侧。**字段名以 `mobile/src/api/types.ts` 为准**（那份是协议的唯一出处，
// 见 docs/agents/mobile-protocol.md）：这里改一个 json tag，手机那边就少一个字段，
// 而两边都不会报错 —— 表现只是"某个东西永远空着"。
//
// 两条跟着类型走的规矩：
//   - 数组字段空的时候是 `[]`，不是 `null`。nil 切片序列化成 null，手机把它当数组用。
//     所以每个产出这些结构的地方都显式 make(...)，而不是留 var x []T。
//   - 「等待」那两句文本只有两处来源：asks.go 的 waitingPermission / waitingQuestion。
//     手机不自己拼，这里也不抄第二份。

// mobileSessionSummary 是会话列表的一行 —— 一段对话一行（压缩链已折到叶子）。
type mobileSessionSummary struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	ProjectName string `json:"projectName,omitempty"`
	UpdatedAt   string `json:"updatedAt"`
	Running     bool   `json:"running"`
	Waiting     string `json:"waiting"`
	ReadOnly    bool   `json:"readOnly"`
	HeldByTask  bool   `json:"heldByTask"`
	Pinned      bool   `json:"pinned,omitempty"`

	// ChannelSession marks a conversation an IM channel owns (the person is talking to the bot on
	// discord / weixin / a plugin), and ChannelName says which one. The phone tags the row and the
	// conversation's header with it: the reader must be able to tell "this is my discord thread"
	// from "this is a conversation I started on the phone", because the two answer in different
	// places and only one of them can be edited from here.
	//
	// ChannelName is "" only when nothing can name it: the conversation's record carries the name once
	// a channel has run a turn in it (the durable half), and this process's thread→channel mapping
	// covers the window right after a restart. The flag stays true regardless — it comes from the
	// record (`ThreadID`), so the tag is drawn even when its name is missing.
	ChannelSession bool   `json:"channelSession,omitempty"`
	ChannelName    string `json:"channelName,omitempty"`

	// Cron is how many timed jobs write into this conversation (the same count the sidebar's
	// badge draws). The phone marks the row with it: a conversation a task keeps waking up is
	// not the same thing as one the reader left alone, and it cannot be judged from the title.
	Cron int `json:"cron,omitempty"`

	// CronNext is when those jobs next wake this conversation up, RFC3339 ("" = nothing
	// scheduled: it has no jobs, or every one of them is paused). The EARLIEST fire, because the
	// row answers "when does this conversation come alive again" — the same fact, and the same
	// derivation, as the window's sidebar badge.
	CronNext     string `json:"cronNext,omitempty"`
	ComputerMode bool   `json:"computerMode,omitempty"`
}

// mobileMessage 是历史里的一条记录。Index 是它在会话记录里的绝对位置 —— 翻页游标就是它
// （时间戳会撞，两条同一时刻的消息落在页边界上会整段跳过）。
type mobileMessage struct {
	Index          int    `json:"index"`
	Role           string `json:"role"` // user/assistant/tool_call/tool_result/reminder
	Content        string `json:"content"`
	DisplayContent string `json:"displayContent,omitempty"`
	Timestamp      string `json:"timestamp,omitempty"`
	Iteration      int    `json:"iteration,omitempty"`
	Seq            int    `json:"seq,omitempty"`
	Turn           int    `json:"turn,omitempty"`
	ToolName       string `json:"toolName,omitempty"`
	ToolCallID     string `json:"toolCallId,omitempty"`
	Args           string `json:"args,omitempty"`
	Title          string `json:"title,omitempty"`
	ToolResult     string `json:"toolResult,omitempty"`
	IsError        bool   `json:"isError,omitempty"`
	// Truncated：这条工具结果在线上只带了开头一段（与 tool_result 事件的 truncated 同一件事，
	// 同一份上限）。不标出来，读者看到的是一段看起来完整、其实停在半句话的输出。
	Truncated bool   `json:"truncated,omitempty"`
	Thinking  string `json:"thinking,omitempty"`
	// AutoExpand：这次调用是用户自己点名的（桌面的 /sh）。手机据此把卡片直接摊开——输出就是
	// 他要看的东西。它只影响显示（见 session.Message.AutoExpand）。
	AutoExpand bool `json:"autoExpand,omitempty"`
}

// mobileAsk 是一条等待。权限与提问是两种外壳，靠 kind 分：
//   - permission: ToolID/ToolName/PermissionKind/Preview
//   - question:   ToolID/Questions
//
// Preview 是 agent 的原文（命令 + 命中的规则），手机原样显示、不重新拼。
type mobileAsk struct {
	Kind           string           `json:"kind"` // permission / question
	ToolID         string           `json:"toolId"`
	ToolName       string           `json:"toolName,omitempty"`
	PermissionKind string           `json:"permissionKind,omitempty"` // bash / files / mcp_search
	Preview        string           `json:"preview,omitempty"`
	Questions      []mobileQuestion `json:"questions,omitempty"`
}

// mobileQuestion mirrors tools.Question for the wire. It is a copy rather than a reuse so the
// json tags are this layer's own: tools.Question is the agent's type, and a rename there must
// not silently reshape the phone's protocol.
type mobileQuestion struct {
	Question    string   `json:"question"`
	Options     []string `json:"options,omitempty"`
	MultiSelect bool     `json:"multiSelect,omitempty"`
}

// mobileAttachment 是这段对话里 SendFile 交付过的一个文件。ID 就是那次工具调用的 id，
// 所以对话重开、进程重启，链接都不变。
type mobileAttachment struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	MimeType     string `json:"mimeType"`
	Size         int64  `json:"size"`
	Downloadable bool   `json:"downloadable"`
}

// mobileUploadVO is what one upload answers: the name the server STORED the file under (which is
// what the send request then cites — never a path), its size, and what @-expansion will make of
// it. kind is the same vocabulary the composer's dropped-file rows use (image / text / binary), so
// a phone can pick an icon without deciding anything for itself.
type mobileUploadVO struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
	Kind string `json:"kind"`
}

type mobileWorkspace struct {
	Primary    string   `json:"primary"`
	Additional []string `json:"additional"`
}

type mobileUsage struct {
	Cost         float64 `json:"cost"`
	Credit       float64 `json:"credit,omitempty"`
	CacheHitRate float64 `json:"cacheHitRate,omitempty"`
}

type mobileContextPart struct {
	Label  string `json:"label"`
	Tokens int64  `json:"tokens"`
}

type mobileContext struct {
	Estimate int64               `json:"estimate"`
	Window   int64               `json:"window"`
	Parts    []mobileContextPart `json:"parts"`
}

// mobileState 是一个会话的状态。与 AgentState 同样的三个字段加那句等待 —— 手机只渲染。
type mobileState struct {
	Status  string `json:"status"`
	Label   string `json:"label"`
	Detail  string `json:"detail"`
	Waiting string `json:"waiting"`
}

// mobileComputerState 是这台电脑当前的电脑模式与操作状态（同步到手机顶部控制条）。
type mobileComputerState struct {
	Available bool   `json:"available"`
	Mode      bool   `json:"mode"`
	SessionID string `json:"sessionId,omitempty"`
	Active    bool   `json:"active"`
	Lingering bool   `json:"lingering"`
	App       string `json:"app,omitempty"`
	Action    string `json:"action,omitempty"`
	Paused    bool   `json:"paused"`
	Handoff   bool   `json:"handoff"`
	Reason    string `json:"reason,omitempty"`
}

// mobileSnapshot 是打开一段对话时先给的那一份完整快照，之后才是增量。
type mobileSnapshot struct {
	Session      mobileSessionSummary `json:"session"`
	Messages     []mobileMessage      `json:"messages"`
	HasMore      bool                 `json:"hasMore"`
	State        mobileState          `json:"state"`
	Asks         []mobileAsk          `json:"asks"`
	Model        string               `json:"model"`
	SkipApproval bool                 `json:"skipApproval"`
	// NotifyOff 是「这一段对话不推到我手机上」。它和 SkipApproval 一起走 session_prefs，
	// 因为两块屏要看到的是同一组开关。
	NotifyOff   bool                 `json:"notifyOff"`
	Workspace   mobileWorkspace      `json:"workspace"`
	Usage       mobileUsage          `json:"usage"`
	Context     mobileContext        `json:"context"`
	Attachments []mobileAttachment   `json:"attachments"`
	Computer    mobileComputerState  `json:"computer"`
}

// 服务端 → 手机的事件名。它们是协议的一部分，两边照抄。
const (
	mobileEvSnapshot     = "snapshot"
	mobileEvText         = "text"
	mobileEvThinking     = "thinking"
	mobileEvToolStart    = "tool_start"
	mobileEvToolArgs     = "tool_args"
	mobileEvToolResult   = "tool_result"
	mobileEvTurn         = "turn"
	mobileEvError        = "error"
	mobileEvIdle         = "idle"
	mobileEvCompactStart = "compact_start"
	mobileEvCompactDone  = "compact_done"
	// mobileEvBtw is a /btw side question: one event stream of its own, carrying kind =
	// start | text | tool | done | error and a btwId that ties them together. It is NOT part of
	// the conversation — the phone draws it as a note and never sends it back.
	mobileEvBtw = "btw"
	// mobileEvOneOff reports a side-channel one-off run's lifecycle (today /commit) so the
	// phone can display its final outcome without rendering the desktop's side panel.
	mobileEvOneOff = "oneoff"
	// mobileEvTerminalsChanged tells subscribed phones that the session's live
	// terminal list or tab-bar metadata (waitingInput, echoOff, privacy, title,
	// foreground, start/exit) changed. Normal typing echo never emits it.
	mobileEvTerminalsChanged = "terminals_changed"
	// mobileEvTermFrame pushes a full or row-diff screen frame to a connection
	// actively watching that terminal (via term_watch).
	mobileEvTermFrame = "term_frame"
	// mobileEvTermClosed tells a connection watching a terminal that it exited
	// or was dismissed.
	mobileEvTermClosed = "term_closed"
	// mobileEvPlanUpdated carries an external ACP plan update (update_steps / session plan
	// notification) as SavePlan JSON args, mirroring desktop's agent:plan event.
	mobileEvPlanUpdated  = "plan_updated"
	mobileEvState        = "state"
	mobileEvTps          = "tps"
	mobileEvUsage        = "usage"
	mobileEvCost         = "cost"
	mobileEvAsk          = "ask"
	mobileEvAskAnswered  = "ask_answered"
	mobileEvUserMessage  = "user_message"
	mobileEvSessionPrefs = "session_prefs"
	// mobileEvSessionMoved 这段对话搬到了另一个会话 id（压缩成功把它写进子会话）。
	// 订阅是跟着 id 走的：不换轨的手机就停在旧那一半上，看着一个再也不会动的画面。
	mobileEvSessionMoved = "session_moved"
	// mobileEvSessionState 一条会话的「在跑 / 在等」变了。和 state 不同，它是**广播**：
	// 停在列表页的手机没订阅任何会话，却正是需要更新那一行的人。
	mobileEvSessionState = "session_state"
	// mobileEvSessionsChanged 会话列表变了（新建 / 删除），广播给每一条连接 —— 列表不是
	// 某个会话的流，凡是连着这台电脑的手机都该重读一次。
	mobileEvSessionsChanged = "sessions_changed"
	// mobileEvProjectsChanged 项目列表变了（新建 / 改名 / 改目录 / 删除），广播给每一条连接。
	mobileEvProjectsChanged = "projects_changed"
	// mobileEvCronChanged 定时任务表变了（新建 / 改 / 暂停 / 删除 / 跑完一次）。和会话列表
	// 一样是**广播**：这张表不属于任何一段对话，谁改的都要让另一块屏重读。
	mobileEvCronChanged = "cron_changed"
	// mobileEvAwakeChanged 这台电脑的「保持唤醒」变了（谁改的都算：托盘、手机、到点自动关）。
	// 它同样**广播**给每一条连接，而且带着完整的新状态 —— 开关只有一个值，收到就照它画，
	// 不需要重读什么。
	mobileEvAwakeChanged = "awake_changed"
	// mobileEvComputerState 这台电脑的电脑模式或操作状态变了（进入/退出、当前步骤、暂停/接管/继续）。
	// 广播给所有连着的手机，聊天页顶部的电脑控制条据此实时更新。
	mobileEvComputerState = "computer_state"
	mobileEvLagged        = "lagged"
)

// 待答项的 kind：**线上的词**，不是内部那张表的 kind。两者只差一个（`ask_user` 在线上叫
// `question`），而差的那一个正好让手机的卡片永远不认 —— 内部的名字一旦漏到线上，客户端的
// 类型是对的、代码是对的，只是那条分支永远不成立。
const (
	mobileAskKindPermission = "permission"
	mobileAskKindQuestion   = "question"
)

// 手机 → 服务端：订阅一个会话、心跳、终端画面订阅以及低延迟终端按键输入。
const (
	mobileCmdOpen        = "open"
	mobileCmdPing        = "ping"
	mobileCmdTermInput   = "term_input"
	mobileCmdTermWatch   = "term_watch"
	mobileCmdTermUnwatch = "term_unwatch"
)

// mobileToolResultLimit bounds a forwarded tool result. A ReadFile can carry tens of KB and the
// phone folds it anyway; the full output stays a desktop concern (protocol 不变量 3).
const mobileToolResultLimit = 2 << 10

// messageOrigin says which screen produced a user message. The echo rule is symmetric: a screen
// ignores the echo of its own message (it already drew the bubble) and appends everyone else's.
// Without it the window would show only the assistant's reply to a message sent from the phone.
type messageOrigin string

const (
	originDesktop     messageOrigin = "desktop"
	originMobile      messageOrigin = "mobile"
	originBadge       messageOrigin = "badge"
	originCron        messageOrigin = "cron"
	originComputerBar messageOrigin = "computer_bar"
)
