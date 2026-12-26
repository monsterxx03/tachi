#!/usr/bin/env bash
# 安全重启 Tachi 桌面端：先构建并验签，再交给 launchd 延迟重启。
#
# 为什么不能直接重启：手机连着桌面时，杀掉桌面进程会立刻断开手机连接（会话也跟着断）。
# 所以重启要延迟几秒、由 launchd 来执行（不挂在当前会话下面，旧桌面退掉也不会把重启任务带走），
# 让最后一句回复先发出去。
#
# 为什么必须先构建完再排重启：构建是异步的（wails3 package 先把二进制拷进 .app，
# sign-local 之后才重签）。如果重启先跑、构建还在后面，拉起的是重签前那份（ad-hoc 签名）——
# TCC 权限会把它当成另一个 app。所以这个脚本把「构建 → 验签 → 排重启」串成一条，中间不会插队。
#
# 用法：desktop/scripts/safe-restart.sh [--no-build]
#   --no-build  跳过构建，直接用磁盘上现有的 .app（仍会验签）
#   --run       内部用：由 launchd 调起的那一半（延迟 → 停旧 → 拉新 → 验收/回滚）
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
DESKTOP_DIR="$(dirname "$SCRIPT_DIR")"
APP="$DESKTOP_DIR/bin/tachi-desktop.app"
LOG="${TACHI_SAFE_RESTART_LOG:-/tmp/tachi-safe-restart.log}"
BAK="/tmp/tachi-desktop-backup.app"
PLIST="/tmp/com.tachi.safe-restart.plist"
LABEL="com.tachi.safe-restart"
UID_NUM="$(id -u)"

# 正在跑的桌面进程。comm 是完整路径，按结尾匹配；不用 pgrep——它在这台机器上认不出这个进程。
app_pids() {
  ps -ax -o pid=,comm= | awk '$2 ~ /\/tachi-desktop$/ {print $1}'
}

# ---- 由 launchd 调起的那一半 ----
if [ "${1:-}" = "--run" ]; then
  exec >>"$LOG" 2>&1

  # 重启期间自己握着一条「别睡」断言：旧进程的 caffeinate 会随它一起消失，而机器闲置久了的话，
  # 断言一消失系统立刻就开始睡——新进程要 2 秒后才重新申请，来不及（手机于是连不上，得去解锁）。
  # -w $$：脚本退出时它自己跟着退出，断言不会留在外面。
  caffeinate -i -w $$ &

  echo "[$(date '+%H:%M:%S')] waiting 5s for reply delivery..."
  sleep 5

  had_mobile=0
  if lsof -nP -iTCP:8787 -sTCP:LISTEN >/dev/null 2>&1; then
    had_mobile=1
  fi

  echo "[$(date '+%H:%M:%S')] stopping old tachi-desktop..."
  for pid in $(app_pids); do kill -TERM "$pid" 2>/dev/null || true; done
  for _ in $(seq 1 24); do
    [ -z "$(app_pids)" ] && break
    sleep 0.5
  done
  if [ -n "$(app_pids)" ]; then
    echo "[$(date '+%H:%M:%S')] force killing stubborn tachi-desktop..."
    for pid in $(app_pids); do kill -KILL "$pid" 2>/dev/null || true; done
    sleep 1
  fi

  echo "[$(date '+%H:%M:%S')] launching new tachi-desktop..."
  open -n "$APP"

  ok=0
  sleep 2
  for _ in $(seq 1 30); do
    if [ -n "$(app_pids)" ]; then
      if [ "$had_mobile" = 0 ] || lsof -nP -iTCP:8787 -sTCP:LISTEN >/dev/null 2>&1; then
        ok=1
        break
      fi
    fi
    sleep 0.5
  done

  if [ "$ok" = 1 ]; then
    echo "[$(date '+%H:%M:%S')] SUCCESS: new tachi-desktop is up (pid=$(app_pids | tr '\n' ' '))"
    rm -rf "$BAK"
  else
    echo "[$(date '+%H:%M:%S')] FAILED: rolling back to backup..."
    for pid in $(app_pids); do kill -KILL "$pid" 2>/dev/null || true; done
    sleep 1
    if [ -d "$BAK" ]; then
      rm -rf "$APP"
      mv "$BAK" "$APP"
      open -n "$APP"
      echo "[$(date '+%H:%M:%S')] rollback launched"
    else
      echo "[$(date '+%H:%M:%S')] no backup to roll back to"
    fi
  fi

  # 先删 plist 再 bootout：bootout 会把本任务自己的进程一起收掉，顺序反了 rm 就轮不到执行。
  (sleep 2; rm -f "$PLIST"; launchctl bootout "gui/$UID_NUM/$LABEL" 2>/dev/null || true) &
  exit 0
fi

# ---- 默认：构建 → 验签 → 排重启 ----
if [ "$(uname -s)" != "Darwin" ]; then
  echo "safe-restart: 只在 macOS 上有意义（Linux 没有桌面版）" >&2
  exit 1
fi

BUILD=1
for arg in "$@"; do
  case "$arg" in
    --no-build) BUILD=0 ;;
    *) echo "safe-restart: 未知参数 $arg" >&2; exit 2 ;;
  esac
done

if [ ! -d "$APP" ]; then
  echo "safe-restart: 找不到 ${APP}（先 make -C desktop build）" >&2
  exit 1
fi

# 备份当前 .app：重启失败时回滚用
rm -rf "$BAK"
cp -a "$APP" "$BAK"

restore_backup() {
  echo "safe-restart: $1" >&2
  rm -rf "$APP"
  mv "$BAK" "$APP"
  echo "safe-restart: 已恢复备份，正在跑的桌面端没动" >&2
  exit 1
}

if [ "$BUILD" = 1 ]; then
  export PATH="/opt/homebrew/bin:$HOME/go/bin:$PATH"
  echo "safe-restart: 构建中（make -C desktop build）..."
  if ! make -C "$DESKTOP_DIR" build; then
    restore_backup "构建失败"
  fi
fi

# 验签：必须是本地证书（Tachi Local Code Signing），ad-hoc 不行
# 注意别写成 `codesign -dvv | grep -q`：pipefail 下 grep 提前退出会让 codesign 吃 SIGPIPE，整条管道算失败。
if ! codesign --verify --deep --strict "$APP" >/dev/null 2>&1; then
  restore_backup "签名校验失败（codesign --verify）"
fi
sig_info="$(codesign -dvv "$APP" 2>&1 || true)"
if [[ "$sig_info" != *"Authority=Tachi Local Code Signing"* ]]; then
  restore_backup "签名不是本地证书（ad-hoc？）——先跑 desktop/scripts/dev-cert.sh 建证书"
fi

# 没在跑就直接启动，不用排延迟
if [ -z "$(app_pids)" ]; then
  echo "safe-restart: 桌面端没在跑，直接启动"
  open -n "$APP"
  exit 0
fi

# 排一个 launchd 一次性任务：它不挂在当前会话下面，旧桌面退掉也不会把它带走
: >"$LOG"
echo "[$(date '+%H:%M:%S')] scheduled by $(basename "${BASH_SOURCE[0]}")" >>"$LOG"
cat >"$PLIST" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>$LABEL</string>
  <key>ProgramArguments</key>
  <array>
    <string>/bin/bash</string>
    <string>$SCRIPT_DIR/$(basename "${BASH_SOURCE[0]}")</string>
    <string>--run</string>
  </array>
  <key>RunAtLoad</key><true/>
</dict>
</plist>
EOF

launchctl bootout "gui/$UID_NUM/$LABEL" 2>/dev/null || true
launchctl bootstrap "gui/$UID_NUM" "$PLIST"

echo "safe-restart: 已排好，5 秒后重启桌面端（日志 ${LOG}）"
echo "safe-restart: 手机端等 10 秒左右重连"
