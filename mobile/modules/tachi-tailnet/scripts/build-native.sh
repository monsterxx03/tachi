#!/usr/bin/env bash
#
# 把 mobile/tailnetgo（Go 的 tsnet 内嵌节点 + 回环网关）编成安卓和苹果的原生库，
# 放进这个 Expo 本地模块。产物不入库（见同目录 .gitignore）：
#
#   android/libs/tailnetgo.jar                      （Java 类）
#   android/src/main/jniLibs/arm64-v8a/libgojni.so （arm64-v8a 原生库）
#   ios/Tailnetgo.xcframework/                     （真机 arm64 + 模拟器 universal）
#
# 安卓这边不是直接依赖 gomobile 产出的 .aar：AGP 不允许库模块直接依赖本地 .aar
# （bundleDebugAar 会报 hasLocalAarDeps），所以把它拆成 jar + jniLibs 放进模块自己的
# 源码集，随模块的 AAR 一起打包。
#
# 用法：bash mobile/modules/tachi-tailnet/scripts/build-native.sh [android|ios]
# 不传参数时两个都编。
set -euo pipefail

here="$(cd "$(dirname "$0")/.." && pwd)"
root="$(cd "$here/../../../.." && pwd)"
cd "$root"

target="${1:-all}"

export PATH="$HOME/go/bin:$PATH"
if ! command -v gomobile >/dev/null 2>&1; then
  echo "找不到 gomobile。装一次：go install golang.org/x/mobile/cmd/gomobile@latest && go install golang.org/x/mobile/cmd/gobind@latest" >&2
  exit 1
fi
if ! command -v gobind >/dev/null 2>&1; then
  echo "找不到 gobind。装一次：go install golang.org/x/mobile/cmd/gobind@latest" >&2
  exit 1
fi

build_android() {
  export ANDROID_HOME="${ANDROID_HOME:-$HOME/Library/Android/sdk}"
  if [[ -z "${ANDROID_NDK_HOME:-}" ]]; then
    local latest
    latest="$(ls -1 "$ANDROID_HOME/ndk" 2>/dev/null | sort -V | tail -1 || true)"
    if [[ -z "$latest" ]]; then
      echo "找不到 Android NDK：设置 ANDROID_NDK_HOME，或让 $ANDROID_HOME/ndk 里有一份" >&2
      return 1
    fi
    export ANDROID_NDK_HOME="$ANDROID_HOME/ndk/$latest"
  fi
  echo "==> 编 Android（$ANDROID_NDK_HOME）"
  gomobile init -ndk "$ANDROID_NDK_HOME" >/dev/null
  local tmp
  tmp="$(mktemp -d)"
  trap 'rm -rf "$tmp"' RETURN
  gomobile bind -target=android/arm64 -androidapi 24 -javapkg dev.tachi \
    -o "$tmp/tailnetgo.aar" ./mobile/tailnetgo
  mkdir -p "$here/android/libs" "$here/android/src/main/jniLibs/arm64-v8a"
  unzip -p "$tmp/tailnetgo.aar" classes.jar > "$here/android/libs/tailnetgo.jar"
  unzip -p "$tmp/tailnetgo.aar" jni/arm64-v8a/libgojni.so \
    > "$here/android/src/main/jniLibs/arm64-v8a/libgojni.so"
  echo "    -> android/libs/tailnetgo.jar + android/src/main/jniLibs/arm64-v8a/libgojni.so"
}

build_ios() {
  echo "==> 编 iOS"
  local out="$here/ios/Tailnetgo.xcframework.new"
  rm -rf "$out"
  gomobile bind -target=ios -o "$out" ./mobile/tailnetgo
  rm -rf "$here/ios/Tailnetgo.xcframework"
  mv "$out" "$here/ios/Tailnetgo.xcframework"
  echo "    -> ios/Tailnetgo.xcframework"
}

case "$target" in
  android) build_android ;;
  ios) build_ios ;;
  all) build_android; build_ios ;;
  *) echo "用法：$0 [android|ios]" >&2; exit 2 ;;
esac
