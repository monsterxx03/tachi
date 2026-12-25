# Tachi —— 徽章手册（AI Passport 设备链路）

徽章是同一批会话的第二个前端：一条 BLE（或串口）链路、一块用来看询问的小屏，以及一条把语音变成消息的语音路径。它的主机半边在 `desktop/`（`link/`、`badge.go`，以及 `stt/` 里的 Swift 垫片——桌面自己的麦克风按钮也从它这里录；那个消费方的规则在 `docs/agents/desktop.md`）；它的设备半边是另一个仓库——`ai-passport`（本机：`~/repos/ai-passport`，ESP-IDF 在 `~/esp/esp-idf-v5.5.3`）——那个仓库自带自己的 `AGENTS.md`、自己的 skills 和自己的门禁。

## 目录

| 章节 | 什么时候读 |
| --- | --- |
| **BLE 徽章链路** | 你要动 `desktop/link/`、徽章的传输设置，或蓝牙那个 Info.plist 键——**或者链路断了、徽章屏幕不再更新** |
| **徽章语音（语音 → 文本）** | 你要动 `desktop/stt` 或 `desktop/badge.go` 里的语音路径——**或者一次转写失败、你要知道为什么** |
| **麦克风采集（垫片的另一半）** | 你要动 `desktop/stt` 的**录制**那半（`tachi_stt_record_start/stop`、`record_level`、就绪提示音，也就是桌面自己的麦克风按钮 `desktop/voice.go`）——**尤其是那个按钮说「没有听到内容」时**：采集的陷阱在下面的「构建 `desktop/stt`」一节。它自己的规则（事件、状态机、冒烟替身）在 `docs/agents/desktop.md` |
| **徽章 → 桌面窗口（它的按键）** | 你要动 `key` 这条协议消息、设备状态屏的按键，或主机侧的 `Key` 映射 |
| **构建 `desktop/stt`（Swift 垫片）** | 你要动 `shim.swift`、垫片链接失败，或改了它却什么都没发生——**那个静态库是被一个构建步骤重编的，不是被编译器** |
| **设备侧** | 你正要改、构建或刷写固件——**或者主机和设备对协议的说法不一致** |

## BLE 徽章链路

- **一个连上了却一声不响的徽章是徽章自己干的，而它的串口日志会说清是哪一种。** 有两个设备侧的陷阱会产生一模一样的症状「链路是通的，什么都收不到」，两个都只有抓徽章的 Console 才能找到：(1) 徽章必须给它发出去的东西**成帧**——`@@` + 正文 + `\n`——否则主机会把每一行当控制台噪音丢掉，因为 GATT 给发方的是消息边界、给主机的却是字节流；(2) 徽章不能在 CONNECT 事件里清掉自己的 `s_subscribed` 标志，因为 bonded 重连时 NimBLE 会在那个事件*之前*宣告从 NVS 恢复的订阅（`reason=RESTORE`），这一清就让徽章整条连接都哑掉——它自己的守卫日志这时写着 `secured=1 subscribed=0`，每一次发送都被静默拒绝，而徽章的「主机没声音了」规则会在 30 秒后把链路断掉。在推理是哪一方的错之前，先抓一次徽章的日志（机制在 ai-passport仓库的 `main/badge_ble.c` 里）。
- **没有任何东西会告诉主机对端没了，所以传输层必须自己问。** tinygo 的 darwin 适配器把 `DidDisconnectPeripheral` 自己留下了（它只喂给 `Connect` 自己那个等待通道），而 `bleTransport.Read` 除了 `Close()` 没有别的出口——于是对端发起的一次断开（徽章自己的「主机没声音了」规则触发、板子复位、无线电出范围）会让 `link.Server.Run` 永远阻塞在那里：`badgeLoop` 再也不 Accept，之后每一次状态推送都送不出去，徽章屏幕停在最后一帧，而两侧都没打一行日志。所以 `Read` 会轮询 `device.Connected()`（`bleLivenessEvery`）并返回 `errLinkGone`——那个错误唯一的职责就是沿着 `Server.Run` 传回 `badgeLoop`，重连正是靠它发生的——而 `Write` 会**先**问同一个问题，因为对一条已经没了的对端做 `without-response` 写会**每一片**轮询 10 秒，而不是直接失败。**不要**把它重新实现成一个「N 秒没有数据」的超时：让沉默变得可读的正是徽章那 10 秒一次的 `sync`，而那个数字属于固件。
- **零值的 `bluetooth.Device` 在每一个方法上都会 panic —— `Disconnect` 也在内。** 失败的 `Connect` 返回的是零值 Device *加上一个 nil error*，所以「连上了没有」靠的是 `Address == bluetooth.Address{}` 这个判断，不是 `err`；断开之所以走 `disconnect()` 这个 helper 也是同一个道理（否则对一个从没拿到过 device 的传输调 `Close()` 会把整个 app 带下去）。盯这条存活性的单元测试就是抓住它的人——一个假的 `alive` 就够跑它，因为那个判断是这一层里唯一不需要硬件的那部分。
- **桌面 app 走 `pkg/logger` 打日志，绝不用标准库那个 `log` 包。** 标准库的 `log` 写到 stderr，而一个以 bundle 方式起来的 app 在那里没有看客：那些行只存在于一个你未必打开的终端里。正是这一点把第一次真的「屏幕停在最后一帧」的失败变成了一次猜测——`badge link: device connected` / `device disconnected` /`waiting for device` 是链路何时来去的唯一记录（它们落在 `~/.tachi/logs/debug.log`），而在事情发生的那会儿它们正往 stderr 走。`desktop/badge.go` 已经迁过来了；`desktop/` 其余地方还有十几处标准库 `log` 调用点。
- **凡是链接这个包的东西都需要 `NSBluetoothAlwaysUsageDescription`，而 tccd 判的是 RESPONSIBLE进程——这个门槛远比「你真的用蓝牙的时候」低。** `tinygo.org/x/bluetooth` 的 darwin 适配器在一个**包级变量**里就建了 `CBCentralManager`（`adapter_darwin.go` 的 `DefaultAdapter`），所以只要 import 它就已经碰了 CoreBluetooth——不需要任何调用。缺少那个键的 responsible bundle 会拿到 `Refusing authorization request for service kTCCServiceBluetoothAlways … without NSBluetoothAlwaysUsageDescription key` 和 `This app has crashed because it attempted to access privacy-sensitive data without a usage description`，即没有 Go 栈的 SIGABRT，而且是**异步**到达的（在 CentralManager 的回调线程上），所以看起来像「第一个测试通过了，第二个 abort 了」。`build/darwin/Info.plist` 和 `Info.dev.plist` 都带着这个键。在那行之前构建出来的 `bin/tachi-desktop.app` 会让从它里面启动的 `go test ./desktop/...` abort，因为那个测试二进制把 tachi-desktop.app 继承成了自己的 responsible process——在相信一次桌面测试失败之前，重建那个 app 并重启它。在测试二进制里嵌一个 `__TEXT,__info_plist` section **没有用**：这里的 tccd 从不看请求进程（用 `log show --last 5m --predicate 'eventMessage CONTAINS "kTCCServiceBluetoothAlways"'` 找原因）。同一个机制也正是冒烟 bundle 用本地证书签名而不是 ad-hoc 签名的原因：一个全新的身份对 macOS 就是一个全新的 app，它每次运行都会被再问一遍（见 `docs/agents/desktop.md` 的冒烟那节）。
- **CoreBluetooth 把一次 `without-response` 写卡在约 182 字节，超过就静默失败。** 那个上限是 `maximumWriteValueLength(for:.withoutResponse)`，库没有把它暴露出来；`bleChunks` 按 `bleWriteChunk`（180）切片，徽章则在换行处重新拼起来。短消息永远暴露不出这件事——一条 854 字节的 state 整条消失，而 131 字节的那些看起来完全健康。
- **对一个已认证特征做 `WriteWithoutResponse` 会被丢掉，既不报错也不弹配对框**——所以它说明不了链路安不安全。`waitSecure` 因此用一次**with-response** 的裸 `\n` 写来把这个问题逼出来（徽章会丢掉空行，所以不会凭空造出一行协议）：那次写会在 macOS 跑配对时一直阻塞——6 位码在徽章屏幕上，必须在电脑上敲进去——而链路还是明文时它会以 `Encryption is insufficient` 失败。
- **macOS 不会因为设备忘了就重新配对。** 徽章在 NVS 里只存一个 bond（`BLE_MAX_BONDS=1`）；当它的密钥没了而 Mac 那边那行还在时，Mac 会用陈旧的密钥去加密并直接断开连接，而不是弹框——设备侧会记录 `断开 reason=531`。只有系统设置 → 蓝牙 → Forget that device（或者换一个全新的名字/地址）才能过去；设备侧是状态屏上长按上两次（`badge_ble_forget`），它也会告诉用户那台电脑得单独处理。（长按确定不是忘记手势——它发的是语音：**按住说话**，按下开始录、松开发送，所以空闲屏的底栏在这两条提示之间轮转。）

## 徽章语音（语音 → 文本）

- **语音识别统一走本机 sherpa-onnx（Silero VAD + SenseVoice-Small int8），不再依赖 macOS 26 的 `SpeechTranscriber`。** 音频先经 Silero VAD 切出人声段、过滤静音与背景噪声，再交给 SenseVoice-Small 自动识别中/英/日/韩/粤语，全程 CPU 离线运行。模型文件按需下载到 `~/.tachi/models/stt/`（首次使用自动后台下载，单测里通过 `stt.SetModelDir(t.TempDir())` 隔离）。
- **缺模型时返回 `stt.ErrModelsDownloading` 并自动触发后台下载。** 桌面端在 `startVoiceWithTarget` 开麦前先检查 `stt.EnsureModelsAsync`，未就绪时不占麦克风、通过 `voice:notice` 持续推送下载百分比；徽章侧则在 `stt.Transcribe` 返回 `ErrModelsDownloading` 时通过 `voiceFailureText` 在小屏提示「正在后台下载本地语音模型，请稍后再试」。
- **徽章屏幕两条路都会拿到一个结果。** `link.Server.VoiceText` 带的是一段转写文本，`VoiceError` 带的是一次失败——同一条 `emit` 路径（自己算 seq），因为转写跑在它自己的 goroutine 上，不在链路那条上。固件把 `error` 的 `message` 渲染成一条 5 秒的提示，并忽略它的 `id`（一次只录一段），所以主机只需要塞得进 `BADGE_DETAIL_MAX`（96 字节）——这就是 `voiceFailureText` 拼整句中文、而不是把底层错误原文透传的原因。
- **主机日志里的 `voice: chunk count mismatch` 意味着一次上传开始了而后散了架，不是链路坏了。** 固件在 `voice_begin` 发出去*之前*就已经丢掉了短于 `BADGE_VOICE_MIN_MS`（400 ms）的按住，所以双击确定的那两下永远到不了线上；因此主机日志里出现这一行意味着那次上传真的开始了（一次真的按住），然后丢了片——`link/voice.go` 的片数核对把它作废并记下这次丢弃。主机侧没什么要修的；如果它变得频繁，去看链路（BLE重试、串口争用）。

## 徽章 → 桌面窗口（它的按键）

徽章驱动的是桌面**窗口**：上/下短按把会话翻半页（与窗口里的 Ctrl+U/Ctrl+D 是同一个动作），在确定上双击则把窗口在前台与后台之间翻一下——第一下回答的是「它刚才说了什么」（那些字只在窗口里），第二下把 app 收起来，让之前屏幕上的东西（通常是视频）回来。设备对窗口**一无所知**——它报的是手势，由主机决定那意味着什么（`desktop/remote.go`；设备侧是 `main.c` 里的按键路由，它的底栏提示仍然写着「双击确定：切到电脑」）。

- **整个特性由一条协议消息承载，这也是 `Proto` 是 3 的原因**（删掉的 `hud` 状态把它变成了一次破坏性变更）：设备 → 主机 `{"t":"key","key":"up|down|activate"}`（`link.Source.Key`），在 `desktop/remote.go` 的 `Key` 里映射。up/down 在主窗口上发 `chat:scroll`，滚动是**前端**做的——`App.tsx` 的 `scrollByHalfPage`，Ctrl+U/Ctrl+D 调的也是它，所以「翻页」不会因为手指按在哪儿而有两个意思（一页有多远、读者现在在哪，都是 DOM 里的事实）。`activate` 是前台与后台之间的一个 **toggle**。判断「现在在前台吗」用的是 `window.IsFocused()`（这个窗口是不是 key window），选它是因为它错的方向是安全的：一个 key window 意味着应用是活动的，所以一次错的「否」只多花一次 `Show()`/`Focus()`，而一次错的「是」会把用户正在看的东西藏起来。往前是 `App.Show()` + `Show()` + `Focus()`（第一个是 `[NSApp unhide:]`：把藏起来的窗口放回来，并激活）；往后是 `App.Hide()`（`[NSApp hide:]`，即 ⌘H：它把前台交给上一个 app，通常正是用户在看的那个视频）。**隐藏这个状态不关别人的事**：托盘的「打开主窗口」与二次启动都走 `revealWindow`，被点开的通知走它自己那条路，两边用的都是上面那句 `App.Show()`——藏起来的窗口总被原样找回来。**`App.Hide`/`App.Show` 是 Wails 自己不往主线程派发的两个调用，而这条路径跑在链路自己的 goroutine 上**——所以它们在 `remote.go` 里被 `application.InvokeSync` 包了起来。
- **版本号在两个地方各自校，而没有任何东西拿它们互相对过**：`link.Proto`（主机）和 `BADGE_PROTO_VERSION`（`main/badge_proto.h`，写进 `hello`）必须一起动。只动一个在主机侧是静默的（不匹配会以一条 `error` 消息回给**设备**，这边从不记日志），在徽章上表现为一条 5 秒的提示——所以症状是「badge 连上了但什么都不动」。`info` 还在协议里的时候两个都是 1；只改主机却去刷一台设备，正是两端在升级过程中走岔的方式，而两边的修法是一样的。
- **设备只在状态屏上上报这些手势**（没有等着回答的询问）：在询问屏上，同样的按键就是**回答**（上/下移光标，确定提交——`badge_state_key`），而电脑上开着一个窗口，不是「有人正等着答案时改变一个键的含义」的理由。
- **一次轻按不是一次录音，一个按键能有两个意思正是靠这条**——而这条规则是固件自己的、更早的那条（`badge_voice.h` 的 `BADGE_VOICE_MIN_MS`，400 ms：更短的按住连 `voice_begin` 都不发）。所以按住仍然在说话，而双击那两下轻按可以自由地当一个键（窗口 toggle）；两者都不会有多余的东西上到线上。

## 构建 `desktop/stt`（Swift 麦克风垫片 + sherpa-onnx）

- **权限只需要麦克风（`NSMicrophoneUsageDescription`），不再需要苹果系统的 `NSSpeechRecognitionUsageDescription`。** 识别已完全改由本地 `sherpa-onnx`（Silero VAD + SenseVoice-Small）在 CPU 上完成，不再链接 `Speech.framework`，也不再要求 macOS 26；`build/darwin/Info.plist` 和 `Info.dev.plist` 保留 `NSMicrophoneUsageDescription`（缺了第一次开麦直接崩）。`Transcribe` 统一吃 16 kHz 单声道 Int16——设备侧解码 BLE ADPCM，桌面侧由 Swift 垫片重采样。
- **麦克风采集用 `AVCaptureSession`，那是一个蓝牙事实而不是偏好——换回 `AVAudioEngine` 会静默失败，而且只间歇性发生。** `AVAudioEngine` 的 IO 周期采样率取自**输出**设备，而一副耳机可能输出 44.1 kHz、输入 16 kHz——于是 `inputNode.outputFormat` 报的是一个输入硬件上并不存在的采样率。读那个格式并拿它装 tap，就把这个采样率在耳机离开 A2DP（空闲时：完全没有可用的输入）切到 HFP *之前*定死了，而那次切换只在 `start()` 期间发生：它不带错误地返回，`isRunning` 翻成 false，tap **一次都不会被调用**——零个采样，用户看到的就是「没有听到内容」。`AVCaptureSession.startRunning` 反过来会**等**这次 profile 切换（实测约 57 ms），而且每一块 buffer 都自带自己的格式，所以垫片是**逐块**重采样（`RecordSink`），而不是提前定死。另外，`setSampleBufferDelegate` 是**弱**持有 delegate 的——丢掉那个强引用 `recordSink`，回调就会静默停下，症状一模一样。
- **`tachi_stt_record_start` 要等第一帧真实音频回调落地才返回 1**（`firstFrameSem`，`firstFrameTimeoutSeconds` 2.5s；超时就停会话、清样本、返回 0）：`startRunning()` 返回不等于已经有声音进来，蓝牙切到 HFP 后往往还要晚几百毫秒——不等这一下，界面亮红点时头几个字就没了。等待期间 `RecordSink` 照常把样本写进 `recordSamples`，所以首帧那段不会丢。同一条回调还更新 `recordLevel`（dBFS 映射到 0..1，`levelFloorDB`/`levelCeilDB`，读的时候按 `levelDecayFactor` 衰减——`tachi_stt_record_level` 只在录音期间返回非 0）；`tachi_stt_play_ready_chime` 用 `NSSound` 播系统 `Tink`（`readyChimeVolume` 0.35，需链接 `AppKit`），Silero VAD / SenseVoice 会忽略它。**`tachi_stt_record_drain`**（Go：`stt.DrainRecording() ([]int16, bool)`）取走自上次调用以来的新样本但不停止采集，给常驻监听每 80ms 轮询用；返回的 bool 是「采集还在」——`false` 表示会话已经不在了（设备没了/被停），监听据此收尾。它和 `record_stop` 都从同一个 `recordSamples` 取，所以同一刻只有一方拿得到。
- **`desktop/stt` 的麦克风采集是 Swift 静态库（`stt/build_shim.sh` → `stt/libtachi_stt.a`，不入库），识别层链接 `sherpa-onnx-go` 动态库。**
  - **`.app` 打包必须把 `libsherpa-onnx-c-api.dylib` 和 `libonnxruntime.dylib` 放进 `Contents/Frameworks/`**（`build/darwin/Taskfile.yml` 的 `bundle:stt:libs` 在签名之前完成，并用 `install_name_tool` 将 rpath 切到 `@executable_path/../Frameworks`）；拷贝时用 `install -m 755`（Go 模块缓存里的文件是只读 0444，直接 `cp` 会让 `codesign` 无法写签名）。
  - **headless / 无 cgo 构建绝不引入 `sherpa-onnx`**：`engine_sherpa.go` 守在 `(darwin || linux) && cgo && !headless`，`stt_other.go` 兜底其余组合，保证 `CGO_ENABLED=0 go build -tags headless` 仍是纯静态二进制。
  - **Go 构建缓存看不见 `libtachi_stt.a` 的变化**：改了 `shim.swift` 重编 `.a` 后若怀疑缓存复用，跑 `cd desktop && GOWORK=off go clean -cache` 再 `make build`。
  - **动过 `desktop/stt/` 后跑 `cd desktop && make test`**：先编垫片再跑全包 `-race` 测试，能同时验 `libtachi_stt.a` 与 `sherpa-onnx` 动态库链接。

## 设备侧

- **固件有它自己的仓库、自己的规则和自己的门禁——主机侧没有任何东西覆盖它。** `~/repos/ai-passport` 是一个 ESP-IDF 5.5.3 工程（`~/esp/esp-idf-v5.5.3`）：在那里改任何东西之前先读它的 `AGENTS.md`（它把人引向它自己的指南、要求它自己的 skills，并强制跑 `./tools/validate.sh`——`--firmware` 那一半需要先激活那个 IDF）。主机的 `make lint` / `go test` 对它**什么**都说明不了。
- **一次开发刷写必须保住 NVS，而合并镜像做不到这一点。** 固件和存下来的数据是两回事：把 `FoloToy-AI-Passport-full.bin` 从 `0x0` 写下去（也就是 `idf.py flash` 对合并镜像会做的事）会把 NVS 和 PHY区重置掉——那就是徽章的 BLE bond，也就是 Mac 那边那行必须对得上的配对（见上面那个重新配对的陷阱）。正常迭代就按配置的偏移写这三个段（`0x0` bootloader / `0x8000` 分区表 / `0x10000` app），这样就把 `0x9000` 的 NVS 留着不动；启动日志随后会显示 `订阅: notify=1（从 NVS 恢复）` 和 `加密后：安全状态变为 已认证加密`，这就是 bond 活下来的证据。`idf.py erase-flash` 是另一个、破坏性的选择——永远不是一个默认的修复手段。
- **徽章的串口控制台是唯一的设备日志，而主机也占着那个口。** `idf.py monitor` 和主机的串口传输争同一个设备（见 `docs/agents/desktop.md` 里那条 `TACHI_BADGE` 说明），而一次抓取是把设备侧陷阱和主机侧陷阱分开的最快办法。主机自己的 `@@` 协议行也出现在同一份抓取里。
- **徽章其余部分住在哪。** 设备还是桌面那张待答表（pending-ask）的第二个**读者**（绝不是第二条回答路径）——这条性质，以及它带来的 `badge` 配置块 / `TACHI_BADGE` 覆盖 / 会话排序规则，都在 `docs/agents/desktop.md`（桌面后端）里。
