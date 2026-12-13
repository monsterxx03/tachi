#!/usr/bin/env bash
#
# 把 Tachi 手机端编成 iOS 包，装到一台 iPhone 上并启动（自己装，不分发）。
#
# ios/ 是生成目录（Expo 的 CNG，不入库）：prebuild 会连同 Pods/ 和
# Tachi.xcworkspace 一起重做，所以这里自己判断该不该 prebuild，而不是让人分几
# 步手工跑 —— 顺序错了（先 xcodebuild 后 pod install）会白等一次完整编译。
#
# 用法：
#   bash scripts/install-ios.sh                 # 唯一连着的那台 iPhone，Release 包
#   bash scripts/install-ios.sh <UDID>          # 指定设备（xcrun devicectl list devices 里那串）
#   bash scripts/install-ios.sh --debug         # Debug 包：从电脑的 8081 拉 JS，需要 Metro
#   bash scripts/install-ios.sh --prebuild      # 强制重新生成 ios/（拉了新提交、加了原生模块之后）
#
# 默认打 Release：JS 打进包里，装上去不依赖电脑 —— 口袋里的手机该是这种。
set -euo pipefail

here="$(cd "$(dirname "$0")/.." && pwd)"
cd "$here"

config=Release
force_prebuild=false
udid=""

for arg in "$@"; do
  case "$arg" in
    --debug) config=Debug ;;
    --prebuild) force_prebuild=true ;;
    -h|--help) sed -n '2,20p' "$0" | sed 's/^# \{0,1\}//'; exit 0 ;;
    -*) echo "不认识的选项：$arg" >&2; exit 2 ;;
    *) udid="$arg" ;;
  esac
done

# 签名团队写在 app.json 里，不在 Xcode 里手选：ios/ 是生成物，任何一次 prebuild
# 都会把在 Xcode 里点的 team 冲掉（重编直接报 requires a development team）。
team="$(node -p "require('./app.json').expo.ios.appleTeamId || ''")"
if [[ -z "$team" ]]; then
  echo "app.json 里没有 expo.ios.appleTeamId —— 签名团队得写在那儿，见 docs/agents/mobile.md" >&2
  exit 1
fi

# ---------------------------------------------------------------- 选设备

devices_json="$(mktemp -t tachi-ios-devices)"
trap 'rm -f "$devices_json"' EXIT
xcrun devicectl list devices --json-output "$devices_json" >/dev/null 2>&1 || {
  echo "xcrun devicectl 列不出设备 —— Xcode 装了吗？" >&2
  exit 1
}

# 只认已配对的真机；UDID 才是 xcodebuild 要的那个号（devicectl 自己还有个）。
connected="$(python3 - "$devices_json" <<'PY'
import json, sys
for d in json.load(open(sys.argv[1]))["result"]["devices"]:
    conn = d.get("connectionProperties", {})
    hw = d.get("hardwareProperties", {})
    if conn.get("pairingState") == "paired" and hw.get("udid"):
        print(hw["udid"])
PY
)"
count=$(grep -c . <<<"$connected" || true)

if [[ -z "$udid" ]]; then
  case "$count" in
    1) udid="$connected" ;;
    0) echo "没有连着已配对的 iPhone。插上线，或先在 Xcode 的 Devices 窗口里认一次。" >&2; exit 1 ;;
    *) echo "连着 $count 台，指定一台：" >&2
       sed 's/^/  /' <<<"$connected" >&2
       exit 2 ;;
  esac
fi

echo "==> 设备 ${udid}，${config} 包，签名团队 ${team}"

# ---------------------------------------------------------------- 原生工程

# prebuild 的判据有两条：工程不在（新检出），或者 package.json 比 Podfile.lock
# 新（多了原生模块 —— 不重新 prebuild 的话，编出来的包里没有那个模块、也没有
# 它的权限说明，症状是某个入口点了没反应，而 JS 侧一切正常）。
stale=$([[ -f ios/Podfile.lock && ! package.json -nt ios/Podfile.lock ]] && echo no || echo yes)
if [[ ! -f ios/Tachi.xcworkspace ]] || [[ "$force_prebuild" == true ]] || [[ "$stale" == yes ]]; then
  echo "==> 重新生成 ios/（会清掉旧的编译产物，这一次是冷编译，几分钟）"
  npx expo prebuild -p ios --no-install
  (cd ios && pod install)
fi

# ---------------------------------------------------------------- 编译

# -derivedDataPath build 让产物落在 ios/build/ 里：不带它时 xcodebuild 写到
# ~/Library/Developer/Xcode/DerivedData/Tachi-<hash>/，而 ios/build/ 下可能躺着
# 几天前的旧包，装上去的症状是「改了没生效」。
echo "==> 编译（${config}）"
(cd ios && xcodebuild \
  -workspace Tachi.xcworkspace \
  -scheme Tachi \
  -configuration "$config" \
  -sdk iphoneos \
  -destination "platform=iOS,id=$udid" \
  -derivedDataPath build \
  DEVELOPMENT_TEAM="$team" \
  CODE_SIGN_STYLE=Automatic \
  -allowProvisioningUpdates \
  -quiet \
  build)

app="ios/build/Build/Products/$config-iphoneos/Tachi.app"
if [[ ! -d "$app" ]]; then
  echo "编完了却没有 $app —— 看一眼上面的日志" >&2
  exit 1
fi
[[ -f "$app/main.jsbundle" ]] && echo "==> JS 打包时间：$(stat -f '%Sm' "$app/main.jsbundle" 2>/dev/null || date -r "$app/main.jsbundle")"

# ---------------------------------------------------------------- 安装与启动

echo "==> 装到手机上"
xcrun devicectl device install app --device "$udid" "$app" >/dev/null

echo "==> 启动"
launch_out=""
if ! launch_out="$(xcrun devicectl device process launch --device "$udid" dev.tachi.mobile 2>&1)"; then
  echo "$launch_out" >&2
  case "$launch_out" in
    # 锁屏时系统直接拒，和签名、开发者模式都没关系；包已经坏不了，只差解锁。
    *Locked*|*"could not, be unlocked"*)
      echo >&2
      echo "包已经装上了，只差启动：手机屏锁着。解锁（停在桌面即可）再跑一次就行。" >&2 ;;
    *)
      cat >&2 <<'EOF'

启动被拒了。两种常见原因，都在手机上解决：
  · 开发者模式没开：设置 → 隐私与安全性 → 开发者模式（打开后手机会重启）
  · 免费签名的 App 第一次跑要信任：设置 → 通用 → VPN 与设备管理 → 开发者 App
EOF
      ;;
  esac
  exit 1
fi

if [[ "$config" == Release ]]; then
  echo; echo "装好了。JS 在包里，不连电脑也能用。"
else
  echo; echo "装好了。这是 Debug 包：JS 从电脑的 8081 拉，Metro 一停就是红屏。"
fi
echo "免费签名 7 天后过期，到时候重跑这个脚本即可；配对信息存在钥匙串里，重装不会丢。"
