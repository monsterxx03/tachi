---
name: tachi-config
description: 配置 Tachi 本身：添加/切换 LLM provider（provider.*.json 与 config.yaml）、接入 MCP 服务器（mcp.json）、写权限规则、加技能，以及每项改动何时生效
tags:
  - tachi
  - config
  - provider
  - mcp
  - permissions
---

# 配置 Tachi

用户的 Tachi 配置都在 `~/.tachi/` 下（用 `tachi --home <目录>` 启动时是那个目录）。
改文件之前先读一遍现有内容，只改目标那一块，不要把整份文件按自己的想象重写。

## 先看这几条规则

- **`config.yaml` 是偏好，provider 定义不是。** 模型端点只住在 `~/.tachi/provider.<任意名>.json` 里；
  把 `providers:` 写进 `config.yaml` 会被直接丢掉。`config.yaml` 里只用**名字**引用端点（`provider:` 等）。
- **文件里有 `api_key` / `token`。** 改这类文件时保留原来的权限（`0600`），不要把密钥打印到对话里，
  也不要写进 git 仓库。只回显「已写入，key 以 sk-… 开头」这类脱敏信息。
- **直接改文件后，重启 Tachi 才生效**（各入口都在启动时读一次）。例外的两处：
  TUI 里 `/skill reload` 会重扫技能目录，不用重启；在桌面设置页里改的键会按界面提示热生效。
- YAML 里不要留未替换的占位符；写完后自己核对一遍缩进。

## 改哪份文件

| 想做的事 | 文件 |
| --- | --- |
| 主模型 / 标题 / 提交用的模型 | `config.yaml` 的 `provider`、`title_provider`、`commit_provider`、`run_provider` |
| 新增或修改模型端点 | `~/.tachi/provider.<任意名>.json` |
| 接入 MCP 服务器 | `~/.tachi/mcp.json`（profile 版：`mcp.<名字>.json`） |
| 权限规则 | `config.yaml` 的 `permissions:`；单个仓库只能收紧：`<仓库>/.tachi/permissions.yaml` |
| 技能 | 全局 `~/.tachi/skills/<名字>/SKILL.md`，项目 `.tachi/skills/<名字>/SKILL.md` |
| 语言、附加提示词、搜索/抓网页、手机、推送…… | `config.yaml` 对应顶层键 |

## 一、LLM provider

### 1. 在 `provider.<文件名>.json` 里定义端点

一个文件可以放多个 provider；`providers` 数组里每个对象一个名字。
多个 `provider.*.json` 按文件名顺序合并，**同名跨文件会直接报错**。

```json
{
  "providers": [
    {
      "name": "deepseek-flash",
      "type": "anthropic",
      "model": "deepseek-v4-flash",
      "base_url": "https://api.deepseek.com/anthropic",
      "api_key": "sk-...",
      "spec": {
        "context_window": 128000,
        "vision": false,
        "proxy": "http://127.0.0.1:7890"
      }
    }
  ]
}
```

字段：

- `name`：本机内的唯一名字，`config.yaml` 用它引用。
- `type`：四选一
  - `anthropic` —— Anthropic 协议（Claude；DeepSeek 的 `/anthropic` 端点；多数兼容网关）
  - `openai` —— OpenAI chat completions 协议
  - `openai-res` —— OpenAI Responses 协议
  - `acp` —— 外部 agent 子进程：改填 `command`、`args`、`env`（`"KEY=VALUE"` 字符串数组），不用 `base_url`/`api_key`
- `model`、`base_url`、`api_key`：照服务商文档填。
- `spec`（都可选）：
  - `context_window`：上下文窗口（token 数）
  - `vision`：`true`/`false` 显式声明是否支持图片（不填按模型名自动判断）
  - `thinking_level`：`none` / `low` / `medium` / `high` / `xhigh` / `max`；`thinking_efforts`：该线路接受的档位列表
  - `max_retries`：失败后重试次数；`timeout`：单次请求超时，写 `"60s"` 这种字符串
  - `proxy`：只让这个端点走代理，如 `http://127.0.0.1:7890` 或 `socks5://127.0.0.1:1080`
  - `pricing`：覆盖内置价格表，`input_price` / `output_price` / `cache_read_input_price` /
    `cache_creation_input_price`，配 `"usd": true` 表示数字是美元

### 2. 在 `config.yaml` 里引用名字

```yaml
provider: deepseek-flash        # 默认主模型（新会话用；已开的会话用 /model 切换）
title_provider: deepseek-flash  # 可选：生成会话标题
commit_provider: deepseek-flash # 可选：/commit 用
run_provider: deepseek-flash    # 可选：tachi -p 用
provider_aliases: {}            # 可选：别名 → 实际名字（启动时展开，改了要重启）
```

改名或删掉一个 provider **不会**顺带改这些引用，下次启动会报找不到 provider；
报错里会列出所有现有名字和它们来自哪个文件，照它改就行。

## 二、MCP 服务器

`~/.tachi/mcp.json`（没有项目级文件）：

```json
{
  "servers": [
    {
      "name": "chrome-devtools",
      "type": "stdio",
      "command": "npx",
      "args": ["-y", "chrome-devtools-mcp@latest"],
      "enabled": true
    },
    {
      "name": "remote-docs",
      "type": "http",
      "url": "https://example.com/mcp",
      "headers": {"Authorization": "Bearer ..."},
      "enabled": true
    }
  ]
}
```

- `type`：`stdio`（`command` / `args` / `env`）或 `http`（`url` / `headers`，可选 `proxy`、`oauth`）。
- `enabled` 不填 = 启用；`false` 停用但保留定义。
- 可选：`timeout`（连接超时，默认 `"10s"`）、`tool_timeout`（单次工具调用，默认 5 分钟）、
  `always_load_tools`、`whitelist`、`blacklist`、`search_hints`。
- profile：把额外的服务器写进 `~/.tachi/mcp.<profile>.json`，再在 `config.yaml` 设
  `active_mcp_profile: <profile>`（同名 server 以 profile 文件为准）。
- 写完**重启 Tachi** 生效。TUI 里 `/mcp` 面板查看，`/mcp toggle <name>` 开关，
  `/mcp auth <name>` 做 OAuth 授权；桌面端在设置页的 MCP 那一页里操作。
- 工具多时默认延迟加载，模型用工具搜索找到后才会加载；`mcp_tool_search.enabled: false` 可改成全部直接加载。

## 三、权限规则

`config.yaml` 或项目 `<仓库>/.tachi/permissions.yaml`（顶层都是 `permissions:`）：

```yaml
permissions:
  bash:
    deny:  ["rm -rf /*"]        # 直接拒绝，先判
    ask:   ["git push*"]        # 运行前询问（无人值守的入口会直接放行）
    allow: ["go test*", "ls*"]  # 豁免 ask，也跳过自动判断 —— 只能在全局写
  files:
    read:  { deny: ["~/.ssh/*"], ask: ["**/.env"] }
    write: { ask: ["**/prod/**"] }
    edit:  { ask: ["**/prod/**"] }
```

- 判定次序：`deny` > 内置危险命令保护 > `allow`（豁免）> `ask` > 默认允许。
- 命令规则按命令的每一段（管道、`&&`、`;` 拆开）匹配，`*` 通配。
- 项目文件只能收紧，项目里的 `allow` 和 `disable_builtin_deny` 会被忽略。

## 四、常用偏好（config.yaml）

```yaml
language: 中文                 # 回复语言
extra_system_prompt: "..."     # 附加在系统提示词末尾
max_tokens: 128000             # 主循环单轮输出上限
max_iterations: 50             # 一轮最多工具调用轮数（0 = 不限）
title_generation: true         # false 则用截断代替生成标题

web_search:
  providers:
    - {type: exa, key: "..."}   # 可选 brave 作为第二个
  proxy: http://127.0.0.1:7890
web_fetch:
  providers:
    - {type: firecrawl, key: "..."}  # native 是内置兜底，不用配
  proxy: http://127.0.0.1:7890
```

还有 `mobile:`（手机连接）、`push:`（Bark / ntfy 推送）、`channel:`（discord / weixin）、
`memory:`、`cron:`、`dream:`、`node:` / `peers:`（多机协作）等，按需查阅对应小节；
不确定的键不要凭空加。

## 五、技能

- 一个技能是一个目录，里面有 `SKILL.md`（YAML frontmatter：`name`、`description`、`tags`）。
- 放在 `~/.tachi/skills/<名字>/` 全局可用；`<仓库>/.tachi/skills/<名字>/` 只在该仓库里生效，
  并且会盖过同名全局技能。
- 也可以用 Skill 工具创建/修改（`source: "global"` 写到 `~/.tachi/skills/`）。
- TUI 里 `/skill list` 查看，`/skill reload` 重新扫描（不用重启）。
- Tachi 自带内置技能（来源标 `builtin`），用户放一个同名技能即可覆盖它。

## 改完怎么检查

1. 肉眼核对 JSON / YAML 的语法和缩进（JSON 不能有尾逗号，YAML 用空格不用 tab）。
2. 确认 `config.yaml` 里引用的每个 provider 名字，在某个 `provider.*.json` 里都有 `name` 完全一致的定义。
3. 确认文件权限：含密钥的文件保持 `0600`。
4. 告诉用户：重启 Tachi 后生效；重启后可以分别用 `/model`（桌面/TUI）、`/mcp`、`/skill list` 看到新配置，
   或用 `tachi usage` 看用量是否记到了新模型上。
