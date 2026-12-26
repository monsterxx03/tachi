---
name: tachi-safe-restart
description: 改完桌面端代码后安全重启 Tachi 桌面 App：先构建并验签，再延迟重启（手机连着时也不会被锁在门外），以及为什么不能直接重启
tags:
  - tachi
  - desktop
  - restart
  - build
---

# 安全重启桌面端

改了 `desktop/` 或根模块的 Go 代码后，要重新构建并重启桌面 App 才生效。用户常常是**用手机连着桌面**的：
直接杀掉桌面进程会立刻断开手机连接，所以重启必须延迟几秒、交给系统（launchd）来执行。

## 一条命令

在 tachi 仓库根目录跑：

    desktop/scripts/safe-restart.sh

它做三件事，顺序不能变：

1. **先构建完**：`make -C desktop build`（wails3 package + sign-local 重签），等它真正退出。
2. **验签**：`codesign -dvv` 必须显示 `Authority=Tachi Local Code Signing`；是 ad-hoc 就中止，旧进程不动。
3. **再排重启**：写一个 launchd 一次性任务，5 秒后停旧进程 → 拉起新包 → 等 8787 监听 → 成功删备份，失败回滚旧版。

然后告诉用户：等 10 秒左右在手机上重连。

## 为什么顺序不能反

构建是异步的（`wails3 package` 先把二进制拷进 `.app`，`sign-local` 之后才重签）。
如果重启先跑、构建还在后面，拉起的是**重签前那份**（ad-hoc 签名）——TCC 权限会把它当成另一个 app，
蓝牙/语音/通知可能被重新询问。所以必须等构建真正结束、验签通过，再排重启。

## 机器闲置久了的话，重启期间别让它睡着

「保持唤醒」的断言是 `caffeinate -i -w <pid>`，跟着进程走：旧进程一被杀，断言立刻消失。
如果机器已经闲置很久（用户在用手机、没碰电脑），闲置休眠的计时早就到了，断言一消失系统立刻开始睡——
新进程 2 秒后才重新申请断言，来不及，于是手机连不上，得去电脑上解锁。
所以脚本在 `--run` 一开始就自己起一条 `caffeinate -i -w $$`，一直握到新进程起来。

## 选项

- `--no-build`：跳过构建，直接用磁盘上现有的 `.app`（仍会验签）。
- 日志：`/tmp/tachi-safe-restart.log`。
- 备份：`/tmp/tachi-desktop-backup.app`（成功后删除，失败时用来回滚）。

## 什么时候不要用它

- 用户就在电脑前、不介意断一下：直接 `make -C desktop build` 然后退出重开 App 也行。
- 只改了前端（`desktop/frontend`）：`make -C desktop frontend` 之后重启 App 即可；要走这个脚本就**别加** `--no-build`（前端产物要重新 build）。
