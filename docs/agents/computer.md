# Tachi —— 电脑操作（macOS）手册

设计（带日期，允许过时，别从那里抄事实）：`docs/2026-12-22-macos-computer-use-design.md`。这份手册记的是**已经写下的东西**与改它之前必须知道的约束。

## 原生层的形状

- **只有根 module 的 `computer/` 包碰系统**：`native_darwin.go` 带 `darwin && cgo`（辅助功能树、窗口列表、两项权限查询），`screenshot_darwin.go` 走系统 `screencapture`，其余平台落 `native_stub.go` / `screenshot_other.go`，返回 `ErrUnsupported`、`Available() == false`。**无头宿主（`CGO_ENABLED=0`）因此自然落在 stub 里**——没有这组能力是构建决定的，不靠一个 `headless` 标签，也不要在调用点 `if err != nil` 凑合。
- cgo 块里有 ObjC 取 bundle id（`NSRunningApplication`），所以 `#cgo CFLAGS` 带 `-x objective-c`，链接 `ApplicationServices` / `CoreGraphics` / `AppKit`。根 module 里只有这一个包有 cgo。
- **cgo 的 preamble 必须紧贴 `import "C"`**（中间一个空行都不行）：有空行时 cgo 把 preamble 当空的，报的是一串 `could not determine what C.xxx refers to`，完全指不到空行上。
- **权限查询不弹询问**：`computer.Status()` 只调 `AXIsProcessTrusted` / `CGPreflightScreenCaptureAccess`。打开设置页不会触发授权。授权只能在系统设置里点。
- 两项权限的深链在 `Kind.SettingsURL()`（`x-apple.systempreferences:com.apple.preference.security?Privacy_Accessibility` / `Privacy_ScreenCapture`）；打开它走启动器的 `openPane`（`desktop/computer_darwin.go`，非 macOS / 无头是 `computer_other.go`）。

## 设置页的权限卡

- **它不是 config leaf**：开关是字段（`computer.enabled`），卡画的是使用开关前要的两项系统权限。`SettingsSchemaVO.ComputerCard` 是"画在哪个组"（`catTools`），由 `desktop/settings.go` 说；前端是 `computercard.tsx`，数据来自两个绑定：`AgentService.GetComputerStatus`（只 preflight）与 `OpenComputerPermission(kind)`（`accessibility` / `screenCapture`）。
- 卡在窗口重新获得焦点时重读一次（授权是在系统设置里做的，回来那一刻状态才会变）；不轮询。
- **只有一个总开关**：`computer.enabled`（默认关，`applyPush` → `ReloadTools`）。没有手机子开关——手机和桌面是同一套能力、同一份红线、同一张按软件审批卡（手机能答同一张卡，`/v1/asks`）。

## 读桌面

- **窗口列表与 AX 树用同一套坐标**：都是屏幕全局、左上角原点的**点**。`computer.Screenshot` 返回的 PNG 是**像素**（像素 = 点 × 屏幕缩放，副屏 Retina 上 2×）；`ComputerSnapshot` 的 screenshot 模式在附进上下文前把它**按窗口的点尺寸缩好**（Box 平均）：1 图像像素 = 1 屏幕点，返回文字里给出窗口的屏幕左上角，点击坐标 = 左上角 + 图像像素。2026-12-23 13:33 那条 Electron 轨迹里模型忘了加副屏窗口的原点（2560,137），把字打进了别的群——缩成 1:1 并把公式写进结果文本就是为此。
- `ReadTree(pid, opts)` 读的是一个 pid 的**全部 AXWindow**，不是按 window id（AX 没有公开的窗口号属性）；每个窗口自带 title / bounds / root。节点受 `MaxNodes`（默认 400）/ `MaxDepth`（默认 14）封顶，`Truncated` 是要说出来的那一位——别让一次截断看起来像"窗口里只有这么多东西"。
- AX 调用是跨进程 IPC：**消息超时按元素设**（`AXUIElementSetMessagingTimeout(..., 2.0)`）——SDK 头文件说明它不继承给子元素，所以 `ax_dump` 进每个节点都设一次（`tachi_ax_*` 的每个入口也设）。不设的话子元素的每次属性读取都是默认 6 秒超时，一个半卡死的应用能把整次读树拖死，cgo 不可中断、连「停止」都停不住。读在后台 goroutine 里跑。节点文本截到 200 字节。JSON 构建器 `tachi_sb` 有 failed 钉位：`realloc` 失败后所有写入空操作、`sb_finish` 返回 NULL（Go 看到的是失败，不是截断的 JSON），不会拿旧缓冲越界写。
- **Tachi 自己的 webview 内容读得到**（`AXWebArea` 里有「设置」按钮和对话文本）——所以"硬红线按应用禁"与"只禁设置页"是个可选项，不是读不到才退而求其次。
- `Screenshot(windowID)` 走 `screencapture -l <wid> -o -x`（只截那个窗口、无阴影、不出声）；空图或非零退出返回错误——屏幕录制没授权就是这种表现。
- 手工验算：`go test -run TestLiveDesktop -v ./computer`（`live_darwin_test.go`：没授权或没窗口时 skip；报什么权限状态、窗口数、树节点数、截图尺寸）。

## 工具与门禁

- **工具**在 `agent/tools/`：`ComputerLaunchApp`（`computer_launch.go`）按**模糊名**打开已安装应用——`computer.InstalledApps()` 扫标准应用目录（与桌面启动器**同一套扫描与匹配**，都在 `computer/apps_scan_darwin.go` / `computer/apps_match.go`：`plutil -convert json` 读 Info.plist，中文名先读 `InfoPlist.strings` 再读 `InfoPlist.loctable` 的 `zh_CN` 表，回退 bundle 名；启动器的 `launcher_apps_darwin.go` / `launcher_match.go` 只剩旧名字的薄封装）、`RankApps` 打分（与启动器同一个 `Matcher`/`MatchTier`：等值 > 前缀 > 词/拼音/首字母前缀 > 包含 > 拼音包含 > 子序列，bundle id 也作为别名参与）；等分多候选不启动而是列出候选让你说更准；红线（`computer.Denied`）拒绝；启动走 `cleanOpen`（`open -a`，空环境，同启动器；`computer.background_only` 打开时改 `open -g -a`，不把新应用带到前台），轮询最多 3 秒等窗口出现并返回 window_id / 标题 / bounds；绑定在注册/卸载名单里。
- **两个只读工具**在 `agent/tools/computer.go`：`ComputerListWindows`（在屏、层 0 的窗口，红线软件整条不出现、只给个不具名的计数）与 `ComputerSnapshot`（`window_id` + `mode` = `tree`/`screenshot`——`text` 模式在精简里删了，两条轨迹里 0 次使用、tree 里本来就带 value/title）。截图走 `AddImageParts` 以 `llm.ContentPartImage` 附进上下文，像 browser 的 screenshot；`tree` 有字符预算（12k），树被节点上限截断时 `Truncated` 会说出来。**tree 快照默认只报变化**（`agent/tools/computer_tree.go`）：按 window_id 记上一次渲染出来的行（最近 8 个窗口，和 ref store 同粒度、跨会话共享），首快照或 `full=true` 发整棵树，之后只列相对上次增删的行（`+`/`-`，行里带 ref，同一行即同一个节点）；没变就说「No visible change」；变化超过 75% 或 diff 超出字符预算时退回整棵树。上下文被压缩、模型丢了上次树时靠 `full=true` 拿回整棵。AX 没有公开的窗口号，`window_id` 对应的 AXWindow 按位置/大小/标题最接近那个来配（`treeScore`）。
- **注册的两道门禁**：`FrontendConfig.ComputerToolsEnabled`（desktop 在 `agent_driver.go` 里给 `computer.Available()`——macOS + cgo；无头是 `CGO_ENABLED=0`，所以天然是 false）**且** `config.computer.enabled`（默认关）。`ReloadTools` 里显式卸载这五个工具（ListWindows / Snapshot / Act / Handoff / LaunchApp），照 browser 那几行的形状——`RegisterTools` 只会加不会减。
- **门禁在 `agent/agent_computer.go` 的 `checkComputerPermission`**，由 `agent/tool_executor.go` 的顺序与并行两条路径在 file gate 之后调用（和它们同一个位置：拒绝是喂回模型的 tool result，不取消这一轮）。判的次序：**红线**（`computer.Denied`）→ **暂停中**（`CurrentState().Paused` → 拒绝）→ **本会话已允许的 app**（`PermissionState.computerAllowed`，bundle id 为键）→ **问人**（`ComputerApprover`，`PermissionModeExternal` 且非 nil 才走；没有 approver / 非 External 一律拒绝）。**`allowAllAsksEnabled()`（「无需审批」）不参与**：那个开关连 `SkipApproval=true` 的新建定时会话也会打开（`desktop/cron.go`），走它放行就等于让无人值守的定时任务在用户 Mac 上点击输入——定时回合走 `no-ask` ctx 落到「没人可问」被拒，这才是安全的。`ComputerListWindows` 不过门禁。
- **它不走 `permissions.bash` / `permissions.files` 的 Policy**：授权单位是「软件」不是命令形状或路径。询问复用桌面已有的待答表与卡片：`pendingAsk{kind: askKindPermission}` + `ToolName` 是 computer 工具 → `permEventKind` 返回 `computer`（前端 `permCopy.computer`、手机 `PermissionKind` 都已加）。**「本会话都允许这个软件」只记这个 app**（gate 收到 `ComputerAllowSession` 时写 `AllowComputerAppForSession(bundle)`）——`askComputerApp` 不翻 `AllowAllAsksForSession`、不写 `SkipApproval`，与 Bash 的 `allow_session` 是两件事。`ClearSession` 清掉这张会话级表。
- **红线清单**：`computer.Denied(configured, app, bundle)`，`configured` = `config.computer.deny_apps` 原样，是**追加**不是替换。次序：固定红线 `fixedDenyApps`（Tachi 自己、`com.apple.SecurityAgent`——**任何清单都去不掉**；AXPress 不要求窗口在前台，放开 Tachi 就能对着自己的审批卡点「允许」）→ `DefaultDenyApps`（bundle id glob：密码管理器、**整个**系统设置）+ `DefaultDenyNames`（app 名关键词，银行/证券/支付没有稳定 bundle id）→ 用户清单。
- **给模型的字一律英文**（工具 Description、`ToolResult.Err`——staticcheck 的 ST1005 要求小写开头）；给用户看的卡片预览 `computerAskPreview` 是中文（`请求操作【App】` + 应用/窗口两行），和 Bash 的 `askPreview` 一样由 agent 写、桌面原样显示。

## 动作与元素编号

- `SnapshotWindow(win, opts)` 读那个窗口的树并给**可操作元素**编号（有 `AXPress` 的，或输入类控件 `AXTextField`/`AXTextArea`/`AXSearchField`/`AXComboBox`），同时把 ref → 保留住的 `AXUIElementRef` 记在包内的 store 里（按窗口 id）——store 只到同一个窗口下一次快照。**ref 是内容派生的、跨快照稳定的**（`computer/refs.go`：角色+子角色+identifier+标题+描述+值+bounds 的 32 位 FNV base36，同一棵树里撞哈希加盐、同身份多次出现按出现次序区分）：没变的元素几次快照都是同一个 ref，变了（名字、值、位置变了）就是新 ref——顺序编号做不到，中间插进一个可操作节点会让后面所有 ref 平移、旧 ref 静默指到别的控件。理由：快照只报变化时，没变的节点不再重发，模型手里旧的 ref 必须还指得对。句柄在 `refMu` 保护下解析、C 调用也在锁内（锁外拿着 handle 会被下一次快照 `CFRelease` 掉）。快照选窗口用 `pickWindowTree`/`treeScore`（从 tools 搬进 `computer`）。
- `computer` 的动作 API：`PressRef`（AXPress）、`SetRefValue`、`RefHasAction`、`RefCenter`、`ClickAt`（合成鼠标，1 或 2 次 = 双击）、`Drag`、`Scroll`（dy 正=向上）、`TypeText`（Unicode 键盘事件，绕开输入法组字，中文实测可行）、`PressKey`（键名表 + 修饰键位在 `computer/keys.go`）、`Activate`（前台激活 + AXRaise 挑中的窗口）。**没有 `ClickRef`**：普通左键单击在工具层先看 `RefHasAction(..., "AXPress")`，有就不动指针直接按，否则 `RefCenter` 后合成点击。
- 工具 `ComputerAct`（`window_id` + `actions` 数组，`agent/tools/computer.go`）：`click`/`press`（=`click` + ref 的别名）/`drag`（坐标也收 `from_x`/`from_y`、`to_x`/`to_y` 别名）/`scroll`（`dx`/`dy` 行数，或自然语言 `direction`=up/down/left/right + `amount`——模型第一次写 scroll 就是 `{direction:"down", amount:400}`）/`type`/`paste`/`key`/`wait`，顺序执行、第一个失败就停并写明「后面 N 个没跑」。`activate` 不再进枚举（`requireFrontApp` 已经自动激活；代码里仍接旧历史里的 `activate`）。动作枚举、`text`/`activate` 的清理是「描述精简」那一轮做的：主描述只留规则与一句话动作表，字段细节在 property description 里，`ListWindows`/`Handoff` 用压缩版安全提示（`computerUntrustedBrief`）——工具描述预算从约 7.2KB 砍到约 4.5KB/次请求。注册/卸载与另外几个工具同一条门禁；gate 的 `window_id` 解析覆盖 `ComputerSnapshot` 与 `ComputerAct`。一整个进程同时只允许一个操作（`BeginOperation` 返回 false 即拒——见下）。**`paste`** 是 `type` 的退路：Electron/Chromium 的输入框不认 Unicode 键盘事件（轨迹里 Electron 搜索框就这样），`paste` 走剪贴板 + Cmd+V，见下。`window_id not found` 的报错里直接附上当前窗口列表（红线除外），省一次 `ComputerListWindows`。工具说明里还写了：多个动作打进同一调用、末尾截一次图（别每步一张）、不要用 osascript / System Events 代劳；**`ComputerAct` 有可选字段 `snapshot`**（`tree`/`screenshot`）：所有动作成功后，工具先 `settleAfterActions`（`WindowFingerprint` 只读树算指纹、不动 ref store；两段：先等它**开始变**最多 1s（网络慢时 UI 还没动，太早采会提前判定「没变」），变了再等连续两次采样一致≈静默 300ms；总上限 3s），再把 `snapshotWindow` 的结果附在同一个工具结果里——一次调用 = 动作 + 验证，省掉模型手动 `wait` / 再发一次 `ComputerSnapshot`（轨迹里 45 次 wait、25 次截图大部分就是这么来的）；`snapshot=tree` 的末尾快照也走 diff（只报变化）。**`wait` 的 `until_change: true`**：不等固定秒数，而是轮询 `WindowFingerprint`，窗口的树一变就返回（`seconds` 这时是超时：默认 10、上限 30，步长 150ms；读不到树就退化成睡满并说出来）——下棋那条轨迹里模型每步 sleep 4~6 秒、常常还嫌不够或白等，就是靠它省掉。`press` 现在是 `click` 带 ref 的别名并进了枚举（模型两次轨迹都写过它）；`unknown action type` 的错误列出 click/press/drag/scroll/type/paste/key/wait；模型 `type` 不出字改用 `paste` 的提示也写在描述里。
- 输入走 `CGEventPost(kCGHIDEventTap)`（要辅助功能权限）。`type` 一律是 Unicode 键盘事件（`TypeText`），**不走剪贴板**（剪贴板路径已移除：粘贴后没法确认接收方何时取走内容，还原太快会把用户剪贴板里的东西——可能是密码——贴进目标窗口）。`SetRefValue` 可给能设值的输入框直接写。元素编号的句柄数组按需增长：`refs_add` 扩容、不设整份应用共用的固定预算（多窗口应用前两个窗口就能用完预算、目标窗口拿不到编号）。

## 合成输入前的护栏

- **合成点击/滚轮落在指针下最前面的窗口上，合成键盘落在最前面应用的焦点窗口上**——它们不看「模型以为在操作哪个窗口」。所以工具在发之前必须核对：`computer.FrontmostPID()` 等于目标 pid（`requireFrontApp`）、`computer.TopWindowAt(x,y)` 是最前窗口且 ID 等于目标（`requireClickTarget`：点击、拖拽**起点与终点**、滚动点都要过）、`computer.FocusedWindowMatches(win)` 为真（`requireKeyTarget`，键盘输入要过）。**目标不在前台时 `requireFrontApp` 先自动 `Activate` 并轮询 ~900ms**，还不行才拒绝——模型不必为每一步单独排一个 `activate`（轨迹里它老忘）；`requireKeyTarget` 的焦点窗口也轮询 ~600ms。`Activate` 自己也不只调一次 `NSRunningApplication`：轮询等 frontmost，不行再 `yieldActivationToApplication:` / `NSWorkspace openApplicationAtURL:activates` 兜底。**绝不猜着发**。这是「你好abc 打进另一个应用」那次事故的修复。
- **`TopWindowAt` 不只层 0**：浮条（NSFloatingWindowLevel，层 3）、启动器、别的应用的浮动面板都真的接点击，能挡住落点。排除的只有负层（桌面/通知中心）、层号很大的指针窗口（只画指针不接点击）以及 `computer.CueWindowTitle` 那个忽略鼠标事件的高亮圈（它恰好停在被检查的点上）。被挡时的错误带那个窗口的 id / app / title，并提示「如果是同应用的弹窗，去 ComputerSnapshot 那个 window_id」；**标题为空**的窗口换成另一条提示（可能是 Electron 的临时浮层/遮罩：快照它看看，或在原窗口上按 Escape 关掉）——Electron 的 universalSearch 弹窗和一个空标题浮层都这样挡过，模型靠它切 id / 按 Esc 脱身。
- `AXPress` 那条路不受这个限制（它直接作用于那个控件，不依赖最前窗口），所以非前台窗口的普通左键单击（有 AXPress 时）仍然能用。
- 临时验证用的测试窗口脚本不在仓库里；再写这类实测时，先 `Activate` 并核对 frontmost，再发合成输入。

## 人的控制权（浮条 / 急停 / 暂停 / 避让）

- **状态在一处**：`computer/control.go` —— `BeginOperation(win) bool` / `SetAction(text)` / `EndOperation()` 由 `ComputerActTool` 在序列首尾与每一步调用；**`EndOperation` 只把 Active/Paused/Action 清掉，保留 App/Window 并把 `Lingering` 置真，续上 8 秒余辉（`activityLinger`）**；`Touch(win)`（`ComputerSnapshot` 带窗口、`ComputerListWindows` 传 nil）也续余辉——`Lingering` 期间浮条和主窗口避让都保持，不随单次工具调用开关（否则模型一步一个 ComputerAct 时每 1~2 秒闪一次、主窗口反复最小化/还原）。余辉计时器用代次号（`lingerGen`）防旧定时器把新的余辉清掉。浮条在 `!Active && Lingering` 时画一条安静的胶囊（无按钮；前端 `is-lingering`）。`Pause(reason)` / `Resume()` / `Stop()` / `WaitWhilePaused(ctx)` 是暂停/继续/停止。`BeginOperation` / `BeginHandoff` 是**进程级 lease**：已经有一个操作在跑时返回 false，工具报错退出（两个会话交错会让先结束的那个清掉状态、浮条消失、监听关掉、急停变 no-op）。`WaitWhilePaused` 停在暂停上：继续返回 nil、停止返回 `ErrStopped`、ctx 取消返回 `ctx.Err()`。停止只结束这一次序列（`EndOperation` 清掉锁存），不永久禁能力。
- **动键鼠即暂停**：`BeginOperation` 起一个 listenOnly 的 CGEventTap（`nativeWatchStart/Run/Stop/Take`，单独 goroutine + `runtime.LockOSThread`——tap 挂在该线程的 run loop 上）+ 50ms 轮询。按键盘、点鼠标、滚轮、或指针离锚点超过 40 点 → `Pause("检测到你在动鼠标或键盘")`。**我们自己的合成事件带 `kCGEventSourceUserData = 0x54414348` 魔数**（`tachi_mark`），监听凭它忽略自己——少了它每个动作都会把自己暂停；而且**锚点要跟着合成移动走**（回调看到带魔数的鼠标移动就更新 `g_watch_ax/ay`），否则合成点击把指针挪走之后，用户轻轻一动就会被按「旧锚点 → 新指针」判成大幅移动。`Resume` 时 `nativeWatchReanchor` 重置锚点（点「继续」的那下鼠标不算）。`watchEnabled` 是测试关监听的开关（真机上跑状态机单测时，用户动鼠标会把测试的暂停打乱）。
- gate（`agent/agent_computer.go`）在红线之后查 `CurrentState().Paused`：暂停时新调用直接拒绝（不弹审批卡）。
- 桌面：`desktop/computer_bar.go` 是第三个隐藏窗口（同启动器的不抢焦点置顶面板；宽 720，主屏工作区顶部居中；**暂停/接管的提示整句显示**：`barSizeFor` 按文字长度（中文按 1、ASCII 按 0.55 计，每行约 26 字）加高窗口最多 4 行，CSS 在 `.is-paused` 下允许换行、不再省略号），主屏工作区顶部居中出现；画「正在操作：App · 正在点击…」或「已暂停：…」+ 暂停/继续/纠正/停止、急停键提示；`apply` 的显示/避让条件是 `st.Active || st.Lingering`（活跃期），关闭时切回隐藏并还原主窗口。`desktop/computer_service.go` 的 `ComputerService`（`State` / `Pause` / `Resume` / `Stop`）是浮条页的绑定；前端是 `computerbar.tsx` + `public/computerbar.css`。观察者（`computer.SetObserver`）把状态塞进单槽 channel，由 pump goroutine 串行碰 Wails 窗口与发 `computer:bar` 事件（注册在 main.go 的 init）。
- **主窗口避让**在同一个观察者里（另有 `computer.SetBeginHook`：桌面把 `avoidNow` 挂上，`BeginOperation`/`BeginHandoff` 会在第一条动作**之前同步**最小化主窗口并等 60ms 让窗口服务器更新——观察者是异步 pump，Numbers 那条轨迹里余辉刚把主窗口还原、下一条动作抢在最小化前面，被报成「被 Tachi 挡住」），与浮条同一条活跃期：`Active || Lingering` 且 Tachi 主窗口可见并与目标窗口矩形重叠 → `Minimise()`；活跃期结束（余辉也过了）`UnMinimise()`——只还原我们自己最小化的那一次。
- 全局急停键 `Cmd+Alt+.`（`computer_stop_hotkey.go`，env `TACHI_COMPUTER_STOP_HOTKEY` 覆盖；`computer_stop_hotkey_ui.go` 在 ApplicationStarted 注册）。注册失败只是一条警告，浮条上的「停止」仍在。`hotkeySymbols` / `hotkeyLabel` 搬到了 `desktop/hotkey_label.go`（无构建标签），浮条在无头构建下也能拼 VO。
- **插一句话纠正**：`computer.Correct(text)`（`ComputerService.Correct`；浮条在暂停时给出「纠正」→ 一行输入框 → 回车/发送）。它把这句话存在控制状态里、清掉 paused/`handoff`，`WaitWhilePaused` **优先**返回 `*Correction{Text}`；`ComputerAct` 收到后把序列停在这一步，把这句话当**正常工具结果**交回模型（「The user interrupted and said: … Actions from N onward were NOT run」），`ComputerHandoff` 同理。`BeginOperation` / `EndOperation` / `Stop` 都会清空 correction；空文本或没在跑时 no-op。**不走 steer 通道**：一轮正卡在工具调用里，`steerPoint` 只在工具返回后的 `applySteer` 才打开，插话送不进去——所以纠正走的是暂停状态这条已经打开的路。
- 临时验证：`watch` 的 C 逻辑用 `/tmp` 里的 Swift 小探针确认过（带魔数的事件 tap 看得到 `userData` 魔数，能过滤）；仓库里那套监听测试会把真指针挪动，不要在用户使用中跑。

## 接管 / 高亮 / 剪贴板 / 旧截图瘦身（阶段二，手机远程除外）

- **交给你接管**：`ComputerHandoff` 工具（`window_id` + `prompt`）+ `computer.BeginHandoff(win, prompt)`（State：Active + Paused + `Handoff`，**不**起活动监听——用户接下来要动鼠标）→ `WaitWhilePaused` 等用户点「继续」或「停止」（ErrStopped → 工具报 stopped）。返回后告诉模型重新 ComputerSnapshot。它什么都不操作，所以不过 gate 的按软件询问（gate 的 window_id 集合只有 Snapshot/Act）；浮条页按 `handoff` 把文案画成「需要你处理：…」。工具描述与 ComputerAct 的描述都点明：登录、密码框、刷脸/指纹、扫码、验证码、支付确认、意外系统弹窗 → 用 Handoff，别自己点。
- **点击前高亮圈**：`computer.CueClick(x,y)`（`computer/cue.go`，`SetCueObserver` 由桌面接上）在合成点击/拖拽起点之前**同步**调；桌面 `computerUI` 多开一个 56×56 透明小窗 `computer-cue`（标题 `computer.CueWindowTitle`，`IgnoreMouseEvents: true` + NonActivating 面板，`/?window=computercue`），Show 后发 `computer:cue` 重播 CSS 动画，240ms 后 Hide（`cueGen` 防旧定时器把新的一次藏掉）。AXPress 路径不发 cue（不落鼠标）。
- **`type` 一律 Unicode 键盘事件**（`TypeText`，中文实测可行）。**`paste` 动作**是给不认它的应用的退路（Electron/Chromium 的搜索框、输入框——2026-12-23 那条「秋夜备忘」轨迹里 Electron 的搜索框就是这样，模型最后自己 `pbcopy` + cmd+V 才成）：`computer.PasteText` 保存剪贴板**所有 item 的所有类型** → 写文本 → Cmd+V → **等可验证的条件**：轮询 `kAXFocusedUIElementAttribute` 的 `AXValue` 是否包含那段文字（读不到焦点元素的值才 conservative 等 450ms），最多 1.5s，再 80ms 缓冲 → 原样还原剪贴板。**输入法不切**：TIS 的选择按进程算，从 Tachi 里切不了目标应用的输入源；Unicode 事件绕开组字，不需要切。
- **旧截图瘦身**：`agent/screenshot_prune.go` 的 `pruneOldComputerScreenshots` —— 只保留最近 `computerScreenshotsKept`=2 张 `ComputerSnapshot` 结果的图片 part，更早的 `ContentParts=nil`（它自己的那句文字记录留着）。`ConvertSessionToLLMMessages` 末尾（重载）与 `agent_loop.go` 每次请求前（现场）各调一次；**同一份历史 → 同一份结果**（现场与重建逐字节相同、幂等），否则重载一次就把 prompt cache 打断两次。只认 `Role=="tool" && Name==ComputerSnapshot`，用户贴的图和其他工具的图不动；**`tool_executor` 两条执行路径都写 `Name: tc.Function.Name`**（少了它现场消息的 Name 为空、现场瘦身恒为 no-op、而重建会裁）。会话记录里的图片仍在 `images/` blob，回看不受影响（见 prompt-cache.md）。
- `arg_summary` 给 `ComputerHandoff` 加了 prompt 摘要；注册/卸载名单都加了它。

## 虚拟显示器与窗口搬运（阶段三 M1）

- **虚拟显示器**在 `computer/display.go` + `native_darwin.go` 的「虚拟显示器（CGVirtualDisplay）」段：`VirtualDisplayAvailable()` / `StartVirtualDisplay()` / `(*VirtualDisplay).ID()/Bounds()/Close()`；其它平台与无头构建（`native_stub.go`）是 `ErrUnsupported` / `Available()==false`。**一个进程同时只有一块**（Go 侧单例，第二块被拒）；`Close` 幂等，并等窗口服务器把它从显示器表里收走（最多 1s，实测释放后立刻消失）；进程退出也会没。
- `(*VirtualDisplay).Alive()` 查 displayID 还在不在窗口服务器的活跃显示器表里。系统把屏收走（睡眠唤醒 / 显示器重排）之后，`StartVirtualDisplay` 会把陈旧的单例清掉重建，而不是报「已有一块」；宿主开采集前也先看 `Alive()`，不在了就丢。手工验算里用 `nativeVirtualDisplayStop()` 模拟了这一条。
- 参数是固定的：逻辑 1920×1080、HiDPI 2 倍 —— `maxPixels` 给逻辑尺寸 ×2（3840×2160）、mode 填逻辑尺寸、`hiDPI=1`，`NSScreen.backingScaleFactor` 才是 2（`maxPixels` 不够或 `hiDPI=0` 都是 1 倍）。用 `NSClassFromString` 找 `CGVirtualDisplay*` 四个类（私有 API、不在公开头文件里），缺任何一个 → `Available()==false`，调用方回退到用户自己的屏幕；那几个 `@interface` 声明只在原生层那一段，别让别的代码知道它。队列是自有串行队列，不依赖主线程 runloop（`go test` 里能跑）。
- **画面不由这个包抓**：ScreenCaptureKit 按 `displayID` 取（M2 接面板时做）。注意 `CGDisplayCopyDisplayMode` / `CGDisplayCopyAllDisplayModes` 对虚拟屏返回空；查屏幕列表/缩放到 `NSScreen` 那边（它缓存屏幕列表，新屏要 runloop 转一下，或监听 `NSApplicationDidChangeScreenParametersNotification`）。
- **窗口搬运**：`MoveWindow(win, x, y)`、`ResizeWindow(win, w, h)`（`computer/computer.go`，原生 `tachi_window_frame_set`）。走 AX 的 `AXPosition` / `AXSize`：**不激活应用、不动指针**；按标题 + 矩形找 AXWindow 用 `ax_best_window`（`tachi_input_activate` 也改用它）。先改大小再改位置——**比虚拟屏还大的窗口要先 `ResizeWindow` 再 `MoveWindow`**，否则系统会把标题栏夹在菜单栏下（实测请求 y=40/160 都被夹到 30）。`MoveWindow` 回读确认落位（±2pt），否则报错并给出实际位置（应用可能 clamp / 忽略）。返回后 CG 窗口列表还要 ~20ms 才跟上（测 `Windows()` 要轮询）。
- 手工验算：`TACHI_LIVE_VIRTUAL_DISPLAY=1 go test -run TestLiveVirtualDisplay -v ./computer`（建虚拟屏 → 选一个真实窗口缩/搬 → 还原 → 销毁）；默认跳过，因为它会短暂改显示器布局并挪动一个窗口。
- 虚拟屏在系统里是可见的（系统设置 → 显示器、控制中心都会多一块），位置由系统安置（实测主屏左侧 `-1920,0`）。

## 屏幕采集（虚拟桌面围观用，阶段三 M2）

- `computer/capture.go` + `capture_darwin.go`（独立 cgo 文件，`#cgo LDFLAGS` 多一个 `-framework ScreenCaptureKit`）：`DisplayCaptureAvailable()`（`SCScreenshotManager` / `SCShareableContent` / `SCContentFilter` 三个类在才 true，macOS 14+）、`StartDisplayCapture(displayID, CaptureOptions)` → `Frames() <-chan []byte`（JPEG）与 `Close()`。默认 960×540、10fps、质量 60（实测一帧约 105KB；质量 70 是 138KB，1920×1080@60 约 360KB），`FPS` 封顶 30。其它平台/无头（`native_stub.go`）`Available()==false`、调用 `ErrUnsupported`。
- **不是 SCStream，是每帧一次 `SCScreenshotManager.captureImageWithFilter:` 同步抓取**：completion 用信号量等成同步（SCK 在自己的队列上投递，不依赖主线程 runloop，`go test` 里能用）；实测一帧约 19ms 采集 + 3ms JPEG 编码，10fps 很宽裕。C 侧用 `captureMu` 串行化、filter 按 displayID 缓存（`SCShareableContent` 的抓取很重，不能每帧做），抓失败就清缓存下次重建。
- 帧通道 1 缓冲，最新一帧替换旧帧：慢的消费者丢帧、不积压。`StartDisplayCapture` 先同步抓一帧——显示器不存在/没屏幕录制权限在启动时就报错，不会等到循环里。连续失败 `captureMaxFailures`(10) 次后循环自己退出、关掉 `Frames()`。

## 后台直控（阶段三 M3）

- **两个后台原语**（`computer/computer.go` + `native_darwin.go`）：
  - `PressElementAtPoint(win, x, y) (label, error)` —— `AXUIElementCopyElementAtPosition(应用元素, x, y)` 在那个应用里做命中测试（**被别的应用的窗口盖住也能命中**：AX 按应用自身算，实测系统级命中返回盖在上面的窗口、应用级命中仍返回目标控件的按钮），有 `AXPress` 就按；不激活、不动指针。**但同一应用的窗口层级归它自己算**：命中后拿控件所属的 AXWindow 和 win 的矩形/标题比（`ax_window_of_element`/`ax_window_is`，与 `FocusedWindowMatches` 同一套 ±8pt + 标题兼容口径），目标是弹窗/面板盖在它上面时命中的是那个窗口的控件 → 不按、返回错误并写出那个窗口的标题（让模型改快照那个 window_id）。返回 `角色 "标题"`（`tachi_ax_press_at_point`）。没有 `AXPress` 的控件（画布、自绘界面）返回错误。
  - `PostTextToWindow(win, text)` —— `CGEventPostToPid` 投 Unicode 键盘事件到目标进程（`tachi_input_post_type`，带 `tachi_mark` 魔数，活动监听不把它当用户活动）：不激活应用、不动指针，事件落在**应用自己的焦点窗口 / 第一响应者**上，所以先 `FocusedWindowMatches(win)` 确认它的焦点窗口就是目标窗口（实测后台的 TextEdit `kAXFocusedWindow` 仍是文档窗口、字打了进去）。没确认就拒，绝不猜着发。
  - **没有「后台鼠标」**：`CGEventPostToPid` 的鼠标事件 AppKit 收不到（macOS 26.3.1 实测，带 window 号/clickState 也不行），所以后台点击只有 AXPress 这一条路。
- **工具层路由**（`agent/tools/computer.go`，`runComputerAction(ctx, win, a, backgroundOnly)`）：
  - `click`/`press` 的普通左键单击：ref 有 AXPress 就 `PressRef`；否则按 ref 中心或给定坐标走 `clickAtPoint`——先 `PressElementAtPoint`（后台、不动指针），失败才回退到原来的 `requireClickTarget` + `CueClick` + `ClickAt` 合成点击。右键/双击只能合成（没有对应 AX 动作）。
  - `type`：目标不在前台时先 `PostTextToWindow`，成功就返回（结果里写 "in the background"）；失败且 background-only 就报错，否则落回原来的 `requireKeyTarget` + `TypeText`。目标本就在前台时仍走 `TypeText`（不抢任何东西）。
  - `drag`/`scroll`/`key`/`paste`/`activate` 仍要前台（`requireForegroundAllowed` / `requireKeyInputTarget`：键盘类在目标已经前台时照常放行——不抢什么，不在前台时 background-only 直接拒）。
- **开关**：`config.computer.background_only`（默认 false）→ `ComputerActTool.BackgroundOnly` 与 `ComputerLaunchAppTool.BackgroundOnly`（`agent.RegisterTools` 读）；`settingsTable` 里是 `applyPush` → `ReloadTools`。打开后要切前台/动指针的步骤直接报错，错误文本带 `background-only (computer.background_only)` 字样（模型看不到配置，靠这条错误知道原因）；`ComputerLaunchApp` 在这种模式下用 `open -g -a` 启动（不抢焦点）。
- 手工验算：`TACHI_LIVE_BACKGROUND_INPUT=1 go test -run TestLiveBackgroundInput -v ./computer`——后台开 TextEdit 临时文件：先用 `PostTextToWindow` 打字并在树里核到那段字，再按坐标命中一个 AXPress 控件。TextEdit 已经开着就跳过（不动用户的窗口）。
