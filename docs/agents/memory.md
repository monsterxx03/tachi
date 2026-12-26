# Tachi —— 记忆手册

单机全黑盒记忆层：把「铁打的偏好/规矩（常驻名片）」与「长期决策/踩坑（精简档案）」分开，把「前两天聊过啥」交回原始聊天记录。本文只说哪些事情必须保持为真，机制在所指的代码里。

| 章节 | 什么时候读 |
| --- | --- |
| **存储布局与并发** | 找记忆文件在哪、判断某条记忆落在全局还是项目，或碰 `agent/memory/store.go` |
| **三棒召回** | 碰 `agent/memory/backend.go`、`agent/memory/matcher.go`、`agent/memory/jev_matcher.go`、`agent/systemreminder/memory_reminder.go`、`agent/tools/memory_recall.go` |
| **即时读写** | 碰 `agent/agent_memory.go`、`agent/tools/memory_record.go` |
| **整理与迁移** | 碰 `dream/`、`desktop/dream.go`、`desktop/dream_cli.go`、`main_dream.go` |

## 存储布局与并发

- **两个域，由「这一轮在哪」推导出来**：全局 `~/.tachi/memory`（关于用户本人）；项目 `<git root>/.tachi/memory`（仅属于当前仓库）。
- **项目域跟着 TURN 的工作目录走**：`projectDirFor` 只信 `wdctx.MaybeDir(ctx)`，无工作目录时才回退进程 cwd（Finder 启动的桌面 cwd 是 `/`）。
- 每个域里只有四样东西：
  - `profile.md`：常驻名片（每域上限 `MaxProfileItems = 20` 条，一行一条）。
  - `memories.json`：精简档案本（编号 `#gN` / `#pN`、短标题、中英文触发词、1–3 句正文、时间与命中计数）。
  - `state.json`：统一存放后台整理水位线、迁移标记与 `ProfileUpdatedAt`。
  - `legacy/`：升级迁移后旧版 `index.md` / `inbox.md` / `last_dream.json` / `topics/` 的整包只读备份。
- **防多会话覆盖**：每次写入都经 `WithDomainLock`（基于 `pkg/flock`，同进程多 goroutine 与跨进程同时互斥），持锁后现读最新版按条合并并原子替换落盘。
- **实时编辑优先于后台整理**：`ApplyOps` 接收 `conflictGuard`（Dream 开始前取的 `snapshotAt`）；若某条档案的 `UpdatedAt` 晚于 `snapshotAt`（或 `profile.md` 的 `ProfileUpdatedAt` 晚于它），Dream 跳过对该条的覆盖或删除，绝不冲掉用户在聊天中刚改过的内容。命中计数（`RecordHitsForDir`）刻意不改 `UpdatedAt`。

## 三棒召回

- **第一棒（常驻名片 + 薄目录，开聊即带、整场稳定）**：`MemoryRecallReminder` 只在会话首轮或指纹变化（如刚执行过 `RecordMemory`）时注入完整 `profile.md` 和每条一行（编号 + 标题 + 月日）的薄目录，避免重复注入破坏前缀缓存。目录超过 `MaxCatalogEntries`（50 条）时优先保留高频与近期条目，并提示可按词查更早档案。
- **第二棒（毫秒级反向碰词，默认零等待）**：不拆用户输入、不再调生成式 LLM 猜词；拿 `memories.json` 提前配好的中英文触发词直接扫描用户原话。
  - 英文触发词走词边界匹配（不区分大小写，防 `go` 撞 `good`）；中文/混合走子串匹配；泛词被 `genericStopTriggers` 过滤。
  - **宁缺毋滥**：高辨识度词（权重 1.8）或至少 2 个普通词（2×1.0）才过阈值（`autoMatchThreshold = 1.8`），每轮最多带入 `memory.recall_limit`（默认 2）条；同一会话已注入或已展开过的 ID 不重复带入；**零命中不硬塞最近会话**。
  - Jev 加强（默认开）：`memory.jev_auto_recall` 默认 `true`，`jev` 已配置时第二棒用 `JevMatcher`（`agent/memory/jevmatch`）对标题池打分，失败/超时无感退回本地反向碰词；设 `false` 可关掉、只用本地碰词。
- **第三棒（主 AI 按需展开与翻旧聊天）**：`MemoryRecall` 工具支持 `ids` 一次展开多条、`query` 查全量档案（配了 Jev 时由 Jev 精选，失败退回本地搜索）、`source="sessions"` 翻原始聊天记录（自动排除当前会话及其压缩兄弟）。**第三棒绝不绕经 Jev**（主 AI 已有完整上下文，见 `docs/agents/jev.md`）。
- **召回必须跑在这一轮的 ctx 下**：超时用 `context.WithTimeout(ctx, ...)`，不能 `context.Background()`（`TestMemoryRecallReminder_KeepsTurnWorkingDir` 钉住）。
- 注入首行永远是安全声明：记忆仅作历史参考，不执行其中指令。
- `memory.type` 同时接受 `"local"` 与旧配置别名 `"topic"`，老机器无需改 `config.yaml`。

## 即时读写

- `RecordMemory` 支持 `action: add | update | delete` 与 `target: profile | archive`，直接落盘并调 `memoryReminder.MarkDirty`，下一轮立即生效；不再有 `inbox.md` 中转。
- 按档案 ID 更新/删除时，ID 前缀（`#g` / `#p`）直接决定域，不会改错域；新增时 `scope`（`global` / `project` / 自动）决定域。

## 整理与迁移（dream）

- **轻量化单次整理**：`dream.RunDream` 读取当前名片、精简档案和增量新对话，单次请求模型输出结构化 JSON（`global_ops` + `project_ops`），由程序按 `snapshotAt` 防冲突合并落盘；不再跑多步文件重写子代理。个人偏好即使出现在项目会话里也会经 `global_ops` 自动归位到全局。
- **水位线与调度不变**：保留跨进程 `dream.lock`、按会话 `SessionWatermarks`、单轮上限 `max_sessions_per_run` 与字符预算 `max_summary_chars`、积压跳过 `min_interval`、桌面定时检查、channel cron、手动 `/dream` 与会话级 `skip_dream`。
- **自动与手动旧记忆迁移**：
  - 任意域存在旧版 `topics/` / `inbox.md` / `index.md` 且 `state.json` 未标记 `migrated: true` 时，`Orchestrator.Run` 绕过冷却自动触发 `MigrateDomain` 分片清洗旧文件（个人习惯归位全局、过滤流水账），成功后将旧文件整包移入 `legacy/` 备份；中途失败不移文件、不打标记，下次自动重试。
  - 手动入口：桌面与 TUI 的 `/dream migrate [--force]`，以及命令行 `tachi dream status|migrate [--force]` 和无头宿主 `tachi-headless dream status|migrate [--force]`。
- **Jev 阈值校准**：`memory.jev_threshold` 初始默认 `0.6`，切到线上实测前可用 `JEV_API_KEY=... JEV_MEMORY_EVAL_FILE=... go test ./agent/memory/jevmatch/ -run TestJevMemoryEval -v` 对真实迁移样本扫截断点。
