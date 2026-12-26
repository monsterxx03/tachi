# Tachi —— 移动端手册

`mobile/` 是手机 App（Expo / React Native + TypeScript）。**它只有界面**：会话、工具、审批都在宿主进程里跑（桌面 App 也能连同一台宿主，是这套接口的另一个客户端，能力同样收窄 —— 见 [desktop.md](desktop.md) 的「远端机器」） —— 桌面 App，或者一台无头的 `tachi`（`-tags headless`，见 [desktop.md](desktop.md) 的「无头宿主」）。**手机可以记住好几台**（自己的电脑、家里 NAS、一台 VPS），首页把它们上面的对话拼成一列；同一时刻只有一条连接，跟着「正在看的那一段」走 —— 点别的机器上的一段，背后会把连接换过去（见下面「界面」）。同一个无头宿主还能同时把配置里的 IM channel 跑起来，所以一台服务器上一个进程就够（[desktop.md](desktop.md) 的无头宿主）。**宿主跑着 channel 时，手机也能对那段对话说话**（行上和标题旁边带来源 tag，"你说的"交回那个渠道跑），细节见 [mobile-protocol.md](mobile-protocol.md) 不变量 13。桌面那半边（`desktop/mobile*.go`、那个移动接口）见本手册末尾。

`mobile/AGENTS.md` 是 Expo 模板带的、写给写代码的 agent 的通用建议（跟着 SDK 更新，值得读）。它与本文冲突时以本文为准——本文说的是这个项目怎么跑。

**它是提纲——每条 bullet 是一个不变量。** 机制属于它所讲的代码与配置（`mobile/app.json`、`mobile/scripts/`、`~/.gradle/init.gradle`），不在本文里复述。

## 目录

| 章节 | 什么时候读 |
| --- | --- |
| **协议** | 你要加一个端点、一类事件，或改一个字段——**读 [mobile-protocol.md](mobile-protocol.md)，那是这一层的唯一出处** |
| **新机器上的环境** | 在一台没有 Android 工具链的机器上第一次碰 `mobile/`——**照这一节做，不要照网上的教程** |
| **国内镜像** | 某个下载慢到以为卡住时；或者新机器上要重新配一遍 |
| **构建与运行** | 你要构建、安装、跑这个 App；或者 prebuild 之后构建失败 |
| **iOS（真机）** | 你要在 iPhone 上自己装一份（不分发）：工具链、`app.json` 的 iOS 三项、以及本地网络权限这类只在真机上出现的坑 |
| **推送** | 你要改通知的触发、消息内容、深链，或手机点开一条推送的那条路——**读 [push.md](push.md)** |
| **验证** | 你想知道一个改动该拿什么证明它是对的、agent 自己验得到哪一层 |
| **服务端** | 你碰桌面那半边（`desktop/mobile*.go`）或手机要用的那几个桌面方法 |

## 新机器上的环境

**最短路径**（照这个顺序，细节在下面）：

```sh
# 1. 工具链：JDK 17、Node ≥26、Android SDK（组件清单见下）、一个 AVD
# 2. 装依赖
cd mobile && pnpm install

# 3. 生成原生工程（生成物，不入库）
npx expo prebuild --platform android --no-install
bash scripts/prepare-android.sh        # 钉 Gradle 版本、镜像、AGP —— 每次 prebuild 后都要跑

# 4. 构建并装进模拟器
cd android && ./gradlew assembleDebug
adb install -r app/build/outputs/apk/debug/app-debug.apk
cd ..

# 5. 跑起来：一个终端起 Metro，一个终端起假服务端
npx expo start                         # 另开：adb reverse tcp:8081 tcp:8081
go run ./mockapi -token dev-token      # 它会把「局域网地址 + 令牌」打出来
```

打开 App，在配对页填/扫那个地址和令牌，就能看到会话列表。验证：`pnpm exec jest`（纯逻辑）、`bash e2e/run.sh`（端到端）。

**连一台无头宿主时，扫它启动时打出的那张终端二维码**（下面跟着这台机器的每条地址和一行令牌），见 [desktop.md](desktop.md) 的「无头宿主」：那台机器上没有设置页可以点。二维码只在它的 stdout 是终端时出现（systemd 下只有文字），内容与手机扫码解析的是同一个 payload。令牌存在那台机器的 `~/.tachi/mobile.json`（`0600`，首次启动生成）；把日志贴出去之前先删掉那行。配置里的 `mobile.listen` 必须是 `0.0.0.0:8787` 一类可被局域网访问的地址 —— 绑在 `127.0.0.1` 上时日志会警告，因为那种情况下手机永远连不上。

工具链：**JDK 17**（Temurin）、**Node 26**、**Android SDK**（`~/Library/Android/sdk`）。构建 `android/` 那一步还要 `ANDROID_HOME`，少了它 Gradle 以「SDK location not found」失败。

- **`babel.config.js` 必须在**（`presets: ['babel-preset-expo']`）。reanimated 4 的 worklet 全靠 babel 插件编译：`babel-preset-expo` 见到 `react-native-worklets` 会自动加上那个插件，而**没有这份配置就没人跑 babel**——App 起得来，却在加载阶段崩在 `Cannot read property 'bytecode' of undefined`（`installUnpackers` 读的就是 worklet 函数的 `__initData`）。`babel-preset-expo` 本身也必须在顶层 `node_modules`，光是嵌在 `expo/node_modules` 里不够（`presets: ['babel-preset-expo']` 从项目根解析）。**它写在 `package.json` 里不等于装上了**：拉了新提交却没跑 `pnpm install` 时，打包会在 babel 这一步失败，而 `xcodebuild` 只吐一句 `Cannot read properties of undefined (reading 'transformFile')`——真正的理由是它前一行的 `Failed to construct transformer: Cannot find module 'babel-preset-expo'`，直接跑 `npx expo export --platform ios` 才看得见。同理，`react-native-gesture-handler` / `react-native-reanimated` 从 `node_modules` 里消失时 `tsc` 会先报一串 `Cannot find module`，而**原生模块是编在 APK 里的**——补装完 JS 包之后必须重新编译一次 APK，否则 Metro 能加载 JS，运行时仍报 `RNGestureHandlerModule could not be found`。

- **JDK 必须是 17。** 这台机器上可能还装着更老的（`java -version` 报 1.8 是常见的），所以一律显式指定 `JAVA_HOME=$(/usr/libexec/java_home -v 17)`。macOS 只认 `~/Library/Java/JavaVirtualMachines/<名>.jdk/Contents/Home` 这个布局，tar.gz 解压出来要按它摆——而且**摆的是整棵 `Contents/`**（`Info.plist` 在内）：只拷 `Home/` 的话 `java -version` 照样能跑，但 `/usr/libexec/java_home -v 17` 看不见它，只会回落到 1.8。
- **Node 不能是 20。** React Native 0.88 的 engines 是 `^22.13 || ^24.3 || >=26`；用 20 会在装依赖时以 `EBADENGINE` 起步，出问题的位置和 Node 毫无关系。本机 homebrew 的 26 就够用。
- **`ANDROID_HOME=~/Library/Android/sdk`。**

SDK 里放什么，分两类：

| 手动装（Gradle 不会替你装） | 目录 |
| --- | --- |
| 命令行工具 | `cmdline-tools/latest/`（`sdkmanager` / `avdmanager`；新版提示 sdkmanager 已改名 `android`，老的还能用） |
| adb | `platform-tools/` |
| 模拟器与系统镜像 | `emulator/`、`system-images/android-36/google_apis/arm64-v8a/`（Apple Silicon 必须用 **arm64-v8a** 镜像） |

**其余（platform、build-tools、NDK）交给 Gradle 自己补**：它按项目实际要求装，实测会拉 `platforms/android-37.0`、`build-tools/37.0.0`、`ndk/27.1.12297006`——手动装一份 36 反而白装。耗时取决于那台机器的网络。若 `sdkmanager` 和 Gradle 的自补撞在一起，SDK 下会多出个 `platform-tools-2/`，`avdmanager` 每次都警告「inconsistent location」——那是重复的一份，删掉即可，`platform-tools/` 才是在用的。

两个手工步骤，都是"包装里没有、而工具要求"的东西：

- **`emulator/` 要补一个 `package.xml`**，否则 `avdmanager create avd` 直接报 `"emulator" package must be installed!`（它靠这个文件认已安装的包，Google 的 zip 里不带）。照着系统镜像目录里那份 `package.xml` 仿写即可。**用 `sdkmanager --install emulator` 装的不用这一条**——它自己写这个文件，只有手动解压 zip 才要补。
- **模型/镜像放好后，`avdmanager` 才认得**：`avdmanager create avd -n tachi-phone -k "system-images;android-36;google_apis;arm64-v8a" -d pixel_8`（平板用 `-d pixel_tablet`）。

启动模拟器：`"$ANDROID_HOME/emulator/emulator" -avd tachi-phone -gpu host &`，冷启动要一两分钟，等 `adb devices` 里出现 `device`、`adb shell getprop sys.boot_completed` 回 `1`。

- **新建的 AVD 默认配置会把 SystemUI 拖到反复 ANR。** 默认是 `hw.gpu.enabled=no` + `hw.ramSize=2G`，宿主一有负载，模拟器就隔一会儿弹一次「System UI isn't responding」——它挡住界面，看着像 App 崩了，其实 App 在底下正常渲染。把 `~/.android/avd/<名>.avd/config.ini` 里 `hw.gpu.mode` 改成 `host`、`hw.ramSize` 提到 `4G`，启动时带 `-gpu host`，就没有了。真遇到又不想改配置，点 Wait 也能继续用。
- **配对走 `adb reverse`，别用宿主的局域网 IP**：`adb reverse tcp:9797 tcp:9797`，配对页地址写 `http://127.0.0.1:9797`、令牌就是 `go run ./mockapi -token` 那个。模拟器绕去宿主 IP 是否通取决于 NAT，回环这条一定通。Metro 的 `8081` 同理。**mock 服务占 `9797`，真桌面占 `8787`**——两者可以同时开着，不必为了联调停掉另一个。

**Maestro**（跑端到端流程用）不是包管理器装的：把官方的 `maestro.zip` 解到 `~/.local/maestro` 就有可执行的 `bin/maestro`（它只是几个 jar 加一个脚本；跑的时候 `JAVA_HOME` 要指向 17）。

**Gradle 的镜像**（可选）：想要阿里云那套就 `cp mobile/scripts/gradle-init.gradle ~/.gradle/init.gradle`——它必须放在仓库外，因为 `android/` 是生成物。网络能直通海外的话不配也行。

### Linux（amd64）

上面那一套是 macOS 的路径和工具；在 Arch 系上照抄会撞在下面这几处，其余步骤（prebuild → `prepare-android.sh` → `assembleDebug` → `adb`）一样。

- **JDK 17 不在 mise 里**：`mise install java@…` 从 GitHub releases 拉 Temurin，直连超时（走代理才通）。这台机器上是清华 `mirrors.tuna.tsinghua.edu.cn/Adoptium/17/jdk/x64/linux/` 那份 tar.gz 解开，摆在 `~/.local/share/jdk/<版本>/`，再用 `~/.local/share/jdk/current` 这个软链指过去——`JAVA_HOME` 写的是**软链**，换版本只改链接。
- **`JAVA_HOME` / `ANDROID_HOME=~/Android/sdk` / `PATH` 写在 `~/.bashrc` 的非交互 `return` 之前**。注意 `bash -c` 根本不读 `.bashrc`：脚本式调用（agent、CI 那样）要么自己 `export`，要么走 `bash -lc`。
- **系统镜像用 `x86_64`**，不是 `arm64-v8a`——这台是 amd64：`avdmanager create avd -n tachi-phone -k "system-images;android-36;google_apis;x86_64" -d pixel_8`。模拟器靠 KVM：`emulator -accel-check` 得回 `KVM … is installed and usable`，`/dev/kvm` 不在就是内核没开。
- **AVD 目录跟着 XDG**：设了 XDG 的机器上 `avdmanager` 把配置建在 `~/.config/.android/avd/<名>.avd/config.ini`（不是 `~/.android/avd/`），上面那条 GPU / 内存的调整要去那里改。而 `emulator` 只按 `$ANDROID_AVD_HOME` → `$ANDROID_SDK_HOME/avd` → `~/.android/avd` 找，找不到就报 `Unknown AVD name [tachi-phone]`（`-list-avds` 也是空的）——所以要 `export ANDROID_AVD_HOME="$HOME/.config/.android/avd"` 让两边对齐。
- **给模拟器构建要钉 ABI**：`./gradlew assembleDebug -PreactNativeArchitectures=x86_64`；真机才是 `arm64-v8a`。
- **`sed -i ''` 是 BSD 语法，GNU sed 会把 `''` 当脚本**——`prepare-android.sh` 里已有 `sed_inplace`（按 `sed --version` 分辨），新的原地替换一律用它，否则脚本在 Linux 上静默改不动文件。
- **Maestro 的 zip 要从 GitHub releases 拿，直连不通**（`curl -x http://127.0.0.1:7890` 约 8 MB/s，包 349 MB），解开就是 `~/.local/maestro`，`e2e/run.sh` 按绝对路径调它。`run.sh` 里的 `JAVA_HOME` 原来是 `/usr/libexec/java_home`（macOS 的），现在按 JAVA_HOME → PATH 里的 java → `~/.local/share/jdk/current` 依次解析，找不到就报错退出。
- **两类下载的速度是分开看的**：SDK 组件从 `dl.google.com` 直连就有 ~25 MB/s，所以 `sdkmanager` 直接装（cmdline-tools、platform-tools、emulator、系统镜像），平台与 build-tools 仍交给 Gradle 自补。但 **Maven Central 直连只有 ~0.7 MB/s**，构建会长时间卡在解析依赖上、日志一动不动（Gradle 下载期不打印）——`~/.gradle/init.gradle` 那份阿里云镜像在这台机器上是**必须**的：`cp mobile/scripts/gradle-init.gradle ~/.gradle/init.gradle`。

## 国内镜像

| 什么 | 走哪 | 配在哪 |
| --- | --- | --- |
| npm 包 | `registry.npmmirror.com` | `mobile/.npmrc`（**项目级**，不动用户的全局配置；pnpm 也读它） |
| Gradle 构建的 maven 依赖 | 阿里云 `public` + `google` | `~/.gradle/init.gradle`——**必须在仓库外**：`android/` 是生成物，写进去会被 prebuild 冲掉 |
| Gradle 发行版（wrapper 拉的 zip） | 腾讯 `mirrors.cloud.tencent.com/gradle/` | `mobile/scripts/prepare-android.sh`（同上，每次 prebuild 后重跑） |
| Android SDK 各组件 | 腾讯 `mirrors.cloud.tencent.com/AndroidSDK/` | 手动下 + 解压 |
| JDK / Node 的 tar.gz | 清华（Adoptium / nodejs-release） | 手动下 |

**镜像不是必需品，是加速**：网络能直通海外就直连；国内镜像胜在稳和快（同一个文件，镜像 13 MB/s、直连 `dl.google.com` 0.4 MB/s），所以 SDK 组件宁可手动下——`sdkmanager` 走的还是 `dl.google.com`。

- **Gradle 用的镜像一定要验 sha256**。腾讯镜像是 `dl.google.com/android/repository` 的投影，目录层级一致（系统镜像在 `sys-img/google_apis/` 下），文件名要从 `repository2-3.xml` / `sys-img*/sys-img2-3.xml` 里取；**每个包在索引里有 Linux / macOS / Windows 好几份 zip，取第一个会拿到 Linux 的**（按 `host-os=macosx`、`host-arch=aarch64` 过滤）。下载完拿索引里的 sha1 核对一遍，包对不上会以完全无关的方式炸。
- **压缩包内的目录名 ≠ 安装目录名**：platform 包里是 `android-36/`、build-tools 包里是 `android-16/`（Android 16 = API 36），要分别落成 `platforms/android-36/`、`build-tools/36.0.0/`。
- Gradle 发行版的缓存目录名是 **distributionUrl 的 MD5 的 base36**。想跳过 wrapper 自己下载（速度差一个量级），算好这个名字把 zip 直接放进去即可。
- **`mobile/.npmrc` 把 npm 包源指到了淘宝镜像**。那台机器如果直通海外、走镜像反而慢，删掉这个文件就用官方源——它只影响这个项目，不碰全局配置。
- **这台机器上另有一份 `~/.gradle/init.gradle`**（仓库里的模板是 `mobile/scripts/gradle-init.gradle`）：它把官方仓库换成阿里云镜像。新机器上不是必需的，想要镜像就 `cp mobile/scripts/gradle-init.gradle ~/.gradle/init.gradle`。

## 构建与运行

```sh
cd mobile
pnpm install                       # 走 .npmrc 里的淘宝镜像（pnpm 11 的共享仓库：同机第二个检出只建链接）
npx expo prebuild --platform android --no-install
bash scripts/prepare-android.sh    # 必须：android/ 是生成物，见下
cd android && ./gradlew assembleDebug
adb install -r app/build/outputs/apk/debug/app-debug.apk
adb reverse tcp:8081 tcp:8081 && npx expo start   # Metro；dev 包要靠它加载 JS
```

- **`android/` 是生成目录，不入库**（Expo 的 CNG）。任何"改生成物"的动作都要么写进 `app.json` / config plugin，要么写进 `scripts/prepare-android.sh`——手改 `android/` 里的文件，下一次 prebuild 就没了。那个脚本现在钉两件事：**Gradle 版本 9.5.1** 和第三方库请求的老 AGP。
- **Gradle 版本别动。** 模板给的 9.4.1 会在编译**纯 Java** 的 Android 库时必挂，报的是那个库的名字：
  `:react-native-webview:compileDebugJavaWithJavac > ClassNotFoundException: org.gradle.internal.compiler.java.IncrementalCompileTask`。
  这不是库坏了——9.4.1 的 `JdkTools` 去加载一个它自己已经删掉的包，而 Expo 自己的模块是 Kotlin、不走这条路径，所以只有第三方 Java 库会炸。9.5.1 修好了它；9.8.1 又会让 Expo 的 gradle 插件 Kotlin 编译失败。**换库、统一 AGP、关 fork 都试过，全无效**——那一串实验值多少钱就看这一条。
- 两个配置**不要**回退成 app.json 里的裸字段（它们在 SDK 58 不生效）：允许明文 HTTP 要用 `expo-build-properties`，深浅色跟随系统要装 `expo-system-ui`。验证方式：生成出来的 `android/app/src/main/AndroidManifest.xml` 里应有 `android:usesCleartextTraffic="true"`。
- **改了 `assets/icon.png` 之后必须重跑 `npx expo prebuild --platform android --no-install`**：图标是 prebuild 从 `app.json` 的 `icon` / `android.adaptiveIcon` 生成到 `android/app/src/main/res/mipmap-*` 的，换源文件不重新生成，装进去的还是旧图标（`android/` 是生成物，见上）。重跑后记得再跑 `scripts/prepare-android.sh`。
- **release 包的 R8 会剪掉 ML Kit 的组件构造函数，表现是扫码永远不回调。** ML Kit 靠 `ComponentDiscovery` 反射 `new` 自己的 registrar，R8 看不到这次反射：
  `W ComponentDiscovery: Could not instantiate com.google.mlkit.vision.barcode.internal.BarcodeRegistrar` /
  `Caused by: java.lang.NoSuchMethodException: …BarcodeRegistrar.<init>`。
  debug 包不裁剪，所以只有 release 坏，相机预览完全正常，很容易误判成「二维码没对准」。keep 规则由 `scripts/prepare-android.sh` 写进生成的 `proguard-rules.pro`（和 Gradle 版本同一处理方式）。**同理 R8 也会动 gomobile 的 Java 桥（`go.Seq` 的 `getRef` 被改名/删掉 → `Abort message: 'failed to find method Seq.getRef'`，进程一启动就 abort），所以同一个脚本也写 `-keep class go.**` 与 `-keep class dev.tachi.tailnetgo.**`。排查同一类问题：`adb logcat | grep ComponentDiscovery`。
- **给设备装 release 包**（不依赖 Metro，装上去就能用）：`./gradlew assembleRelease -PreactNativeArchitectures=arm64-v8a` → `adb install -r app/build/outputs/apk/release/app-release.apk`。release 用的是模板里的 **debug 签名**（`signingConfigs.debug`，见生成出来的 `build.gradle`），所以能直接覆盖 debug 包；**R8 会剪掉 ML Kit**，所以 `scripts/prepare-android.sh` 那步在 release 上是必须的（它的 keep 规则不写进去，release 装得上、扫码永远不回调）。
- 构建产物：`android/app/build/outputs/apk/debug/app-debug.apk`。
- **只给一台真机装的时候，别打四合一包**：默认 `assembleDebug` 会把 arm64-v8a / armeabi-v7a / x86 / x86_64 四份原生库都塞进去（约 152 MB，APK 178 MB，其中三分之二是这台机器用不上的）。真机是 arm64，用 `./gradlew assembleDebug -PreactNativeArchitectures=arm64-v8a`，包降到 70 MB 上下；模拟器要 x86_64，分开构建。**别改 `android/gradle.properties` 钉这个**——它属于生成目录，下一次 prebuild 就没了。
- **真机优先走无线调试，USB 不一定通**（常见于线只供电、或平板插在集线器上）：设置 → 开发者选项 → 无线调试 → 「使用配对码配对设备」，然后 `adb pair <ip>:<配对端口>` 填码。**配对端口不是连接端口**——配对成功后用 `adb mdns services` 找到 `_adb-tls-connect._tcp` 那条的端口再 `adb connect <ip>:<端口>`；直接试 5555 会 Connection refused。之后照旧 `adb reverse tcp:8081 tcp:8081`（无线 adb 上也有效），`adb -s <ip:端口>` 指定设备。
- **dev 包启动后白屏、随即退回桌面不是崩了**：debug APK 里没有 JS bundle，全靠 Metro。先确认 8081 上已经有 Metro（可能用户自己开着，别重复起），`adb reverse tcp:8081 tcp:8081`，然后 `am force-stop` + `am start -n dev.tachi.mobile/.MainActivity`。
- **停 mock 服务别用 `lsof -ti:9797`**：那个命令列出的是**所有碰过这个端口**的进程，包括**连着它的模拟器** —— 它会把模拟器一起杀掉（表现是模拟器莫名其妙退出，系统崩溃报告里是 `qemu-system-aarch64` 的 SIGABRT）。用 `lsof -ti:9797 -sTCP:LISTEN` 只挑监听的那一个，或者干脆按名字 `pkill -f mockapi`。
- **写界面要用 `react-native-safe-area-context` 的 `SafeAreaView`**，RN 自带的那个已弃用（运行时会弹警告条）。
- **mermaid 随包发**（`assets/mermaid.min.txt`，5 MB 全量构建）。它停在 `assets/` 而不是模块里：`metro.config.js` 把 `txt` 加进 `assetExts`，否则 Metro 会把它当 JS 模块去执行。运行时用 `expo-asset` + `expo-file-system` 读成字符串注进 WebView——这样第一次画图也不依赖网络。
- **点图放大那一份是整屏 Modal，而且必须让出安全区**（`Mermaid.tsx` 的 `insets`）：Modal 从 y=0 开始，刘海机和状态栏会把图头吃掉一块，关闭键也会压到状态栏上。竖直方向上「居中」只在**图比屏幕短**时成立——页面里画完量出 svg 高度，`padding-top = max(16, (innerHeight - h) / 2)`；比屏幕长时停在 16，因为靠居中排的话上半截会跑到滚不到的地方（负方向没有滚动）。别改成纯 CSS 的 `align-items: center`。
- **内嵌 tailnet（手机自己跑节点，不占系统 VPN）**：`mobile/tailnetgo` 用和桌面同一份 `tsnet`，经 `mobile/modules/tachi-tailnet`（Expo 本地模块，在 `modules/` 下自动被 autolinking 发现）编进 App；`modules/tachi-tailnet/scripts/build-native.sh` 用 gomobile 产出原生库，产物不入库（见模块 `.gitignore`）。**安卓不能直接依赖 gomobile 的 `.aar`**（AGP 的 `bundleDebugAar` 会以 `hasLocalAarDeps` 拒绝），脚本把 AAR 拆成 `android/libs/tailnetgo.jar` 与 `android/src/main/jniLibs/arm64-v8a/libgojni.so`；iOS 是 `ios/Tailnetgo.xcframework`（podspec 里 `vendored_frameworks`）。加了原生模块后旧的 `ios/` 要重新 `pod install`（或 prebuild），旧的安卓包要重编才带上它。**Android 上必须让 `mobile/tailnetgo/android_fallback.go` blank import `tailscale.com/feature/androidbin`**：Android 16 的 SELinux 拒绝普通 App 绑 netlink_route 套接字（`avc: denied { bind } … tclass=netlink_route_socket`），而 Go 在安卓上的 `net.Interfaces` 走 netlink，tsnet 启动会报 `route ip+net: netlinkrib: permission denied`。androidbin 是 tailscale 的兜底（合成一块网卡、地址靠出站路由探测），默认不进 tsnet，不 import 就只有 iOS 能跑。iOS 没问题是因为 darwin 走 sysctl 路由表，App 允许调。过了这关还有第二个：Android 上 gomobile 进程里 `os.UserCacheDir` / `os.TempDir` 都不可用，`logpolicy.LogsDir` 会 `panic: no safe place found to store log state` —— `tailnetgo.Start` 在启动前把 `TS_LOGS_DIR` 设成 stateDir 下的 `logs/`（iOS 有 HOME 所以没这事）。节点起来后在 127.0.0.1 开一个小网关（随机路径令牌，`gateway.go`），**只有发往 tailnet 地址（`100.64.0.0/10`、`fd7a:115c:a1e0::/48`、`*.ts.net`）的 `http://` 和 `ws://` 请求**会被 `src/api/tailnet.ts` 的 `mapTailnetUrl` 改写成走网关（`client.ts` / `ws.ts` / 上传与文件 URL 全部先过 `routeUrl`）；局域网、回环、公网和 `https://`/`wss://` 一律原样（网关不做 TLS）。地址簿与配对存的仍是裸地址，网关只在 JS 内存里。
- **tailnet 卡片在「电脑」那一页最下面**（`Devices.tsx`）：授权 key 与设备名存 `tachi.tailnet`（SecureStore），开关开着时 App 启动会自动起节点（身份留在应用私有目录，key 留空也能连）；不支持的平台（web / 没有这个原生模块的旧包）显示一句解释。**节点起来之后必须重新比地址**（`state/tailnet.ts` 的 `onUp` → `state/mobile.ts` 的 `healAfterTailnetUp`）：100.x 的那些候选在节点起来前连不上，不重比的话界面会停在「连不上」；同时 `forceReconnect` 一下 socket，别等它自己十秒后重试。**锁屏回来后节点不会恢复得那么快**：iOS 挂起期间进程通常还在，但 socket 被冻结、tsnet 要自己重连，而回前台那一刻的地址比对立刻就跑，于是全判成连不上。所以 `useTailnet` 回到前台重新读一次节点状态（没在跑、而开关还开着 → 用存着的 key 重新起）；`mobile.ts` 的 `healOnResume` **直接探这台机器的 tailnet 地址**（`tailnetAddresses`，`fastestPairing` + `RESUME_TAILNET_PROBE_MS`＝2 秒超时）：不通就调 `tailnet.restart()` 重启节点（`onUp` 会重新比地址并重连）。判断依据是「tailnet 地址通不通」而不是「节点状态是不是 running」—— 锁屏挂起后 tsnet 常常还报 running、dial 却已经坏了（手动断开再开就好）。进程被系统杀掉的那种由启动时那条自动 start 兜住。节点在重连（`view.phase === 'starting'`：启动 / 重启中）时，列表页的机器标签（顶部筛选 chip 和每一行的机器名）与聊天页顶栏的机器名旁边亮一个 `PulseDot`，列表副标题写「tailnet 重连中」。卡片上还列着**能配对的 Tachi 实例**（只列探到的 `tachi-*`，不列其它 tailscale 设备）：名字 / 延迟 / 路径 / 地址，和 `tachi tailnet` 的表同源（`tailnetgo.Peers()` + 本地对每台在线设备探 8787），节点开着且 App 在前台时每 10 秒重探一次，也有一个「刷新」。**这份列表也是自动配对的数据源**（`useTailnet.instances`），`state/mobile.ts` 不再重复探一遍。
- **开着节点时自动配对同一个 tailnet 里的 Tachi（全自动，不弹确认）**：`api/discover.ts` 探在线设备的默认端口 8787，ping 认 `tachi-*` 产品名，再 `POST /v1/pair` 领令牌（信任边界见 [mobile-protocol.md](mobile-protocol.md) 不变量 15）；已有设备按 `deviceId` / 地址跳过，一台都没有时直接连上第一台跳过配对页，已有设备时只追加、不切走正在看的那台。触发点：实例列表变化（刚探到新机器）/ 节点刚起来 / 回前台 / 下拉刷新 / 每 60 秒重试（前台）。发现是尽力而为，失败不弹错。改过 `mobile.listen` 端口的不在自动范围内。

## iOS（真机自己装，不分发）

`ios/` 与 `android/` 一样是 **CNG 生成物**，不入库：`npx expo prebuild -p ios` 生成，跟着 `app.json` 走，不手改。

**工具链比 Android 那套更挑：**

- **必须是完整 Xcode，不是 Command Line Tools**：只有 CLT 时 `xcodebuild` 直接报 "requires Xcode"。装完 `sudo xcode-select -s /Applications/Xcode.app` 并跑一次 `sudo xcodebuild -license accept`。
- **CocoaPods 用 Homebrew 装**（`brew install cocoapods`）。系统自带的 Ruby 2.6 太老，`gem install` 会在解析阶段就失败。
- **一个 Apple ID 就够自装**：Xcode 里登进 Personal Team，免费签名 7 天过期，重装即可；iOS 16+ 要在手机上打开「开发者模式」。
- 跑起来：`npx expo run:ios --device`（它会自己 prebuild + pod install）。**`scripts/prepare-android.sh` 是 Android 专用**（Gradle/AGP/R8），别对 iOS 跑；iOS 没有需要钉的等价物。

**自己装到手机上就是一条命令**：`bash scripts/install-ios.sh`——默认编 Release（JS 打进包里，装上去不依赖 Metro），签名团队从 `app.json` 读，`ios/` 不在或 `package.json` 比 `Podfile.lock` 新时自己 prebuild + pod install，最后 `devicectl` 安装并启动。要 Debug 包（从电脑的 8081 拉 JS）加 `--debug`，拉了新提交想强制重生成加 `--prebuild`，连着多台时把 UDID 当第一个参数。
- **签名 team 写在 `app.json` 的 `ios.appleTeamId`**，不在 Xcode 里手选：`ios/` 是生成物，任何一次 `expo prebuild` 都会把手选的 team 冲掉（重编直接报 `Signing for "Tachi" requires a development team`）。环境里唯一那份签名身份是 `Apple Development: monsterxx03@icloud.com (2YPXTHDWK4)` —— 那是**证书**名里的后缀，**不是 team id**，别拿它当 `DEVELOPMENT_TEAM` 传。

**`app.json` 里 iOS 那三项各有各的理由：**

- `bundleIdentifier` —— 没有它 `prebuild` 卡在交互式提问，非交互直接失败。
- `NSLocalNetworkUsageDescription` —— iOS 14+ 连局域网要单独授权，缺这条那句询问没有说明。
- `NSAppTransportSecurity` —— 明文 http 到**任意 IP**。ATS 的例外按域名写，而那台机器是个 IP，列不进去，所以只留 `NSAllowsArbitraryLoads`；Expo 模板默认就是它，这里**显式钉住**，免得哪天模板变了、配对静默失败。图标是全不透明的 1024 PNG（只是带 alpha 通道），不用换。
  - **绝不能再加 `NSAllowsLocalNetworking`**（曾经有过，已删）：Apple 的规则是**它一旦存在，`NSAllowsArbitraryLoads` 就被忽略**，于是这个 App 只被允许连「本地」地址。而 iOS 认定的「本地」是私有网段（`192.168.*` 等），**不包括 Tailscale 用的 `100.64.0.0/10`**。症状极具误导性：局域网地址一切正常，换到 tailnet 地址后**只有 `fetch` 全灭**（报 `The resource could not be loaded because the App Transport Security policy requires the use of a secure connection`），而 WebSocket 照连不误 —— RN 的 WebSocket 走裸 socket、不过 ATS；Safari 和别的 App 也不受这份 plist 约束。**排查的钥匙是客户端那一行诊断**（电脑清单底部的「最近的请求」）：服务端日志里看不到请求，而客户端写着 `发不出去: fetch failed: … requires the use of a secure connection`。

- **重新 `expo prebuild` 会连 `Pods/` 和 `Tachi.xcworkspace` 一起冲掉**（它们在 `ios/` 里面，而 `ios/` 是生成物），于是 `xcodebuild` 直接报 `'Tachi.xcworkspace' does not exist`。这不是工程坏了：`cd ios && pod install` 会重新生成两者。**顺序**是 prebuild → pod install → xcodebuild；反过来做，白等一次编译。

**模拟器路线（已验证）：** `xcodebuild -workspace ios/Tachi.xcworkspace -scheme Tachi -sdk iphonesimulator -destination 'platform=iOS Simulator,id=<UDID>' build`，然后 `xcrun simctl install/launch`。模拟器直接能连宿主的 `127.0.0.1`（不需要任何转发），所以配对填 `http://127.0.0.1:9797` 就能跟 mockapi 联调。两个坑：

- **别用 `CODE_SIGNING_ALLOWED=NO` 编。** 那样出来的包能在模拟器里启动、界面也正常，但**没有 Keychain 权限**：配对那一步 SecureStore 会抛 `A required entitlement isn't present`，配对存不下来，App 永远停在配对页。用 Xcode 自己的（模拟器 ad-hoc）签名就好。
- **第一次 `xcodebuild` 可能卡死在 `CompileStoryboard`（`ibtool` 0% CPU 挂几分钟）。** 不是工程的问题：先单独跑一次 `xcrun ibtool ... SplashScreen.storyboard` 把 IB 服务唤醒，或直接重跑 build，第二次就过。

**真机路线（已验证）：** 签名只要一次团队：

```sh
# 先让 Xcode 认一次设备（Window → Devices and Simulators），手机才会出现「开发者模式」
cd mobile/ios
xcodebuild -workspace Tachi.xcworkspace -scheme Tachi -configuration Debug -sdk iphoneos \
  -destination 'platform=iOS,id=<UDID>' DEVELOPMENT_TEAM=<TEAM> CODE_SIGN_STYLE=Automatic \
  -allowProvisioningUpdates build
xcrun devicectl device install app --device <devicectl-id> build/Build/Products/Debug-iphoneos/Tachi.app
xcrun devicectl device process launch --device <devicectl-id> dev.tachi.mobile
```

- **「开发者模式」不是一直存在的菜单项**：它要等 Xcode 真的认过这台手机（Devices 窗口里准备完 DDI）之后，才会出现在 设置 → 隐私与安全性；打开后手机重启、解锁时再确认一次。没开之前 `xcodebuild` 会直接报 `Developer Mode disabled`。
- **免费个人团队装完第一次启动会被拦**：`FBSOpenApplicationErrorDomain error 3 / profile has not been explicitly trusted`。去 设置 → 通用 → VPN 与设备管理 → 开发者 App → 信任那个 Apple ID，之后 `devicectl ... launch` 才通。免费签名 7 天过期，重装即可。
- **Debug 包依赖 Metro**：JS 是从电脑的 8081 拉的，手机和电脑要在同一个 Wi-Fi（这时本地网络权限的弹窗就来了），Metro 一停 App 就是红屏。想要「装上去就能用」，打 `-configuration Release`（JS 打进包里）——同一条命令，只把 `Debug` 换成 `Release`、`Debug-iphoneos` 换成 `Release-iphoneos`。
  - **产物在 DerivedData 里，不在 `ios/build/`**：不带 `-derivedDataPath` 时 `xcodebuild` 把 `.app` 写到 `~/Library/Developer/Xcode/DerivedData/Tachi-<hash>/Build/Products/Release-iphoneos/Tachi.app`，而 `mobile/ios/build/` 下可能躺着一份**几天前的**旧包（装上去的是旧 JS，症状是「改了没生效」）。装之前看一眼那个 `.app` 和里面 `main.jsbundle` 的时间戳；`-derivedDataPath build` 可以让它落回 `ios/build/`。
  - Release 不连 Metro，所以**没配对过就直接进配对页**；配对存在 Keychain 里，重装同一个 bundle id 不会丢。
- **推送点开的那条深链（`tachi://session/<id>?device=<机器 id>`）靠 `app.json` 的 `scheme` 才存在——它是 prebuild 生成的东西**：`expo prebuild` 把它写进 `Info.plist` 的 `CFBundleURLSchemes`（Android 那边是 AndroidManifest 的 intent filter），所以**只在 `app.json` 加了 `scheme` 之后重新 prebuild 并重编的包里才有**，光重编旧工程不会长出来。真的验一遍不用手机上手点通知：`xcrun devicectl device process launch --payload-url "tachi://session/<会话 id>" --device <id> dev.tachi.mobile`（冷启动那条，走 `Linking.getInitialURL`；去掉 `--terminate-existing` 且 App 已在跑，验的是 `url` 事件那条），再 `xcrun devicectl device capture screenshot --device <id> --destination /tmp/x.png` 看它有没有真跳到那段对话。`device` 参数省略 = 只在当前配对的这台电脑上找；给了一台没配对过的机器 id 会在界面上报「这条通知来自一台还没在这部手机上配对的电脑」。Android 侧对应的验法是 `adb shell pm query-activities -a android.intent.action.VIEW -d 'tachi://session/x'`，回 `dev.tachi.mobile.MainActivity` 就说明注册上了。

**三个只在真机上才会撞的坑：**

1. **本地网络权限**。第一次连局域网就弹（往往早于配对 —— 连 Metro 的 8081 也算）。点了「不允许」之后连接会被**静默**拦掉，和「电脑没开机」一模一样，很容易误判成服务端坏了。改回来在 设置 → 隐私与安全性 → 本地网络。`messageOfError` 在 iOS 上把那句话多带一条「或没给本地网络权限」，就是这个原因。
2. **没有 `adb reverse`**。模拟器那一整套在真机上不存在：配对地址必须是**电脑的局域网地址**，或者电脑在 tailnet 里的 100.x（手机自己在 App 里开的 tailnet 节点也能走这条路，见上文「内嵌 tailnet」）—— 桌面配对卡片列出的候选就是这些，扫码会把它们全部带过去；手机和电脑同一个 Wi-Fi，访客网络 / AP 隔离会直接断掉。
3. **Metro 可达性**。调试包从电脑的 8081 拉 JS：macOS 防火墙要允许 node 接受入站连接，点错了就是白屏（不是崩溃）。

**一条更快的路：Expo Go。** 现在用的原生模块 Expo Go 都内置，`npx expo start` 扫码即可先看界面；代价是它用不了我们自己的 Info.plist（本地网络与明文由 Expo Go 自己决定），所以它验不了配对那条路。

## 界面

- **样式表是「库默认 + 我们的」合并出来的，不是替换**：`MarkdownView` 开着 `mergeStyle`（`createRenderer.ts` 的 `getStyle` 做 `{...base, ...ours}`）。所以想关掉库自带的底色、边框，必须显式写值（`backgroundColor: 'transparent'`）；**把那个键删掉不是「不上色」，而是落回库的默认色**——一个 `#f5f5f5` 会凭空出现在皮肤里，比原来还显眼。同理，`color`/`borderWidth` 这类也都被库兜着底。
- **一个背景只画一层**：围栏代码块外层 `fence` 已经涂了 `codeBg`，里面横向 `ScrollView` 里的 `fence_code` 必须显式写 `backgroundColor: 'transparent'`——`fence_code` 只跟内容一样宽，不写的话 `mergeStyle` 会落回库默认的 `#f5f5f5`，右半边于是出现一道竖着的色缝；半透明色叠两次也会变深。底色只留最外层。
- **正文的 markdown 交给 `@ronradtke/react-native-markdown-display`**（RN 原生的 markdown-it 渲染，表格 / 列表都是它自己的规则）；我们自己补三件事：围栏里的 `mermaid` 换成 WebView 那张图、其余围栏用 `prism-react-renderer` 走与桌面一致的暖色语法高亮（`--syn-*`，覆盖掉库自带的冷色 oneLight/oneDark）、以及所有文字可长按选中。别引 `react-markdown`——那是渲染 DOM 的，手机上用不了。
- **`<system-reminder>` 不进消息流**：桌面把它折成正文旁边一个小标记，手机上没人会点开，所以 `stripReminders` 直接抽掉，`role: 'reminder'` 整条不画。
- **命令输出的便签只属于斜杠命令**：`state/chat.ts` 的 `ephemeralLiveText` 把「实时流里出现过、快照里没有」的纯文本转成便签。**一轮还在跑（`snapshot.session.running`）时那段文字是正在写的回复，不是命令输出** —— 用户解锁、重连、`lagged` 都会在流到一半时重读一次快照，而记录里还没有这句没写完的话；这时不清 `live`、不挂便签，接着往下写。落盘后的比对走 `sameReply`（空白归一化、一方是另一方的片段也算同一段），只差换行的流式文字不算另一段。
- **实时那一轮和历史记录必须用同一套组件**（`Message.tsx` 的 `ToolCard` / `Thinking`）。两边各画一套的后果是「正在跑的时候工具卡点不开、也没有参数，停下来切个会话又正常了」。**长工具结果两边都截到 2 KiB 并带 `truncated`**（服务端事件与快照同一上限，见 [mobile-protocol.md](mobile-protocol.md)），卡片展开时写明「只显示了开头一段（完整内容在电脑上看）」——不写的话，那半句话读起来就是全部。
- **键盘高度自己补**：SDK 58 是 edge-to-edge，manifest 里的 `adjustResize` 不再把窗口缩下来。`App.tsx` 监听 `keyboardDidShow` 给容器垫 `paddingBottom`，否则输入框整条躺在键盘底下。
- **终端页（`ui/TerminalView.tsx` + `ui/terminalHtml.ts`）的滚动在 `#scroller` 这个 `position: fixed; inset: 0` 的容器里，不让文档本身滚**：iOS 上键盘弹出时 WebView 的窗口变矮，文档级的 `window.scrollTo` / `window.innerHeight` 算出来的滚动位置会落到内容之外 —— 表现是打字时终端画面只剩底色、收起键盘或点一下屏幕又恢复（`#screen` 上的 `min-height: 100vh` 也是同一个毛病的入口，别加回来）。容器跟着 WebView 的实际大小走，`scrollTop` 永远被钳在内容里。**行是增量画的**（`renderRows` 按行片段比对，只换从第一条不同起往后的节点）：整屏 `innerHTML` 每次回显都重建，回滚越长节点越多，iOS WebKit 铺不完也会只剩底色。键盘弹起后的「滚回底部」要听 `keyboardDidShow`（iOS 的 `keyboardWillShow` 在布局变化之前就触发）。**顶栏只留停止、新建命令行和「更多」**：复制、发给 AI、隐私保护、字号 A-/A+ 都收在更多那张底片里，把位置让给标签 —— 一排七八个 44pt 的按钮在手机上标签名会被压得只剩几个字。
- **宽屏（宽 ≥768 且高 ≥600）才是左右两栏**：手机横屏宽度也够 768，但高度只有 400 上下，分两栏两边都挤 —— 高不够就仍按单栏用。侧栏可以拖右缘调宽（240~480，默认 320），宽度与「有没有收起」存在 `tachi.sidebar` 里，下次打开照旧；收起的入口是对话顶栏左上角的菜单键。
- **对话顶栏只有一行**（原来的第二行「跳过审批 / 模型 / ⋯」整行收掉了）：跳过审批在开启时是标题旁的一个琥珀色小标签；副标题写「哪台电脑 · 模型 · 上下文%」；花费、速度、切模型都在「会话信息」（顶栏右端的 ⋯）里。标题**单击 = 换模型**（等双击窗口过后才弹，怕双击的第一下把选择器叫出来）、**双击 = 回到底部**、**长按 = 改名**。
- **回到底部**那颗胶囊在右下角（拇指够得着），不是屏幕中央。
- **消息列表是 inverted 的**（数据倒过来喂）：打开会话就停在最新一条，往上翻出来的更早一页接在数组末尾（视觉顶部），画面不用补偿滚动位置。往上翻到头会走 `page` 端点续读，`hasMore` 跟着最旧的那条走；快照重读时 `mergeSnapshot` 把已经翻出来的更早消息留在原处（一轮结束、重连、lagged 都会触发重读）。进对话先翻到底部这一条也要它：非 inverted 的列表默认停在顶部，等于让人从一百条前的一页往下翻。**流式输出长在倒序坐标的起点（视觉底部）那一侧**（实时那一轮挨在 `ListHeaderComponent`、新历史插在数据开头），不锚住的话 `contentOffset` 数值不变、画面里却换成了更靠新的那一截，往上翻着读的历史就被一路往下拉 —— 靠 `maintainVisibleContentPosition`（`Chat.tsx` 的 `KEEP_VISIBLE_POSITION`）：原生侧把最靠底的可见单元钉在原处，只有离 0 在 `FOLLOW_NEAR_BOTTOM` 以内（本来就贴着底）才继续跟到 0；阈值别往 `STAY_AWAY` 那个量级调，那样往上翻几百像素还照样被拽回去。
- **列表数据里只放历史**（`buildItems` 只依赖消息数组 `snapshot.messages`，`buildAskItems` 只依赖 `asks`——别按整份 `snapshot` 做依赖，状态事件每次都会换一份新的 snapshot 对象，按整份算的话「思考 → 执行 → 工具完成」每变一次状态历史就整份重建、整列重画）：实时那一轮（`buildLiveTail`）和待答项（`buildAskItems`）挂在 `ListHeaderComponent` 上——inverted 列表的头部就是视觉最底部，待答项因此仍在最靠底的位置（实时那一轮在它上面）。理由：RN 的列表单元是 `PureComponent`，`renderItem` 和 `item` 的引用一变，所有已挂载的单元全部重画；流式文字每个字都在变，混进同一个数组就等于每来一段文字都把可见消息的 markdown 重新解析一遍。同样地，`Chat` 的 `renderItem` 走 `useCallback` 加一个 `env` ref（回调、主题、附件都从那里取），它的引用必须保持稳定。状态层还有一道：`mobile.ts` 把 `text`/`thinking`/`tps` 事件一起攒到下一帧再提交（`flushStream`），任何别的事件到来前先把它吐出去，否则快照会看见一段「还没发生」的历史；`tps` 不并进这个批次的话，服务端每个 token 一次速度事件就是一次整屏重绘。
- **输入框里打 `@session:` 会列出其它对话，点一条就把 `@session:<id>` 插进去**（`ui/refs.ts` + `Chat.tsx` 的 `Composer`）：补全跟着**光标**算，不是跟着输入框末尾；候选来自手机已经握着的那份会话列表（当前这一段不列——引用自己展开不出东西），所以不为补全多问服务端；`@agent:` 的候选向那台电脑问一次面板，`@` 还没敲完前缀时按前缀收窄（`@` 两组都列、`@a` 只列节点、`@s` 只列会话）；手机没有文件搜索，`@` 后面不是这两个命名空间的文本不开候选。插进引用后面一定要补那个空格，并让光标落过去：不然读者接着敲的字会被算进引用里，候选面板也会立刻又弹回来。规则本身与桌面、`agent/atfile` 同一条，见 [refs.md](refs.md)。**消息里的引用是可点的**（`Markdown.tsx` 的 inline 规则用 `refs.ts` 的 `refTokenAt`，判定与展开同一条）：`@session:` 点开那段对话；`@agent:` 弹出节点身份（能对上面板时连带名字与可达性）并可复制身份。只有真的会被展开的 token 才变成链接，`#include`、`#session:x` 照旧是纯文本。
- **发文件是「先传上去，再把名字挂到消息上」（输入框左边那个回形针）**：照片 / 拍照 / 文件三个入口（`src/api/pick.ts`），选完立刻出现一条 chip 并开始传（`POST /v1/sessions/{id}/files`，multipart —— 字节由系统从磁盘读，手机不在 JS 内存里造一份 base64），传完 chip 才能发；失败的那条留在原地说原因，删掉重选即可。协议与「为什么只认名字」见 [mobile-protocol.md](mobile-protocol.md) 附件那条。**还有文件在路上时按发送什么也不做**：那一刻发出去等于把它弄丢，而屏幕上那句话已经发出去了。手机自己只拦一种情况 —— 选择器报了大小、而那台电脑 ping 回来的上限更小（`uploadCapMb`）；其余判断都是服务端的，它的话原样显示在 chip 上。
- **气泡里显示文件名，不显示路径**：`src/state/attach.ts` 的 `displayOf` 是服务端 `mobileMessageWithFiles` 那一句的镜像（`📎 名字` 一行一个），所以自己发的那条在发出的一瞬间就长得和重读记录之后一样。**图片那几行在气泡里直接画成缩略图**（按名字从 `GET .../uploads/{name}` 取，令牌走请求头），点一下用 `FileViewer` 看大图；取不到源时退回那一行 `📎 名字`。待发送队列（运行中发的消息）**连着文件一起排**（`PendingMessage`）：`flushPending` 把几段话合成一条、文件按顺序连起来，附件不会因为排队而掉。**待发送那一条上滑 = 现在就发它，下滑 = 删掉**（`PendingRow`；右边那个 × 留着，手势要解释、它不用）。「现在就发」不能直发 —— 那一轮还开着会撞 `turn_running`：先停，停下来的 idle 先发这一条（state 的 `immediate`），队列里剩下的照旧等下一轮；**发不出去就放回队尾**，读者打的字不能因为一次失败被吞掉。
- **交付物不是过程**：一次成功的 `SendFile` 不折进「N 步」那一行，而是钉在本轮结尾（`buildItems` 里那个 `files`）—— 它是「把 X 发给我」的答案，折起来等于把答案藏在一个要展开的行后面（桌面 `turnView` 的 attachments 那一栏是同一个分法）。卡片优先用快照的 `attachments`（有大小、可下载），没有那一条时从调用参数里的 `path` 兜一个出来（`fileFromSendFileArgs`），否则一个快照还没带上附件的调用会退回成普通工具卡。
- **一轮的过程折成一行（`ProcessFold`）**：思考、成功的工具调用、**以及模型中途写的话**都收进去，**按记录里的先后**排（点开照这个顺序展开，不按种类分组）；只有工具时标 `N 步`，只有思考时标 `思考 N 段`，只有中间正文时标 `N 段过程说明`。**只有这一轮最后写的那段话留在外面**（桌面的 conclusion）—— 留着每一段正文，一个跑了二十步的回合会在过程行下面堆出十几段话，而它们都是过程。失败的那一步也留在外面。判据是两条用户消息之间，不是「相邻」。真实记录里两个 `tool_call` 之间一定夹着 `tool_result`，还常常夹着 `thinking` 和**内容为空的 assistant**（模型每调一次就写一条）——按相邻判断的话每段只剩一个工具，永远折不起来，手机上看到的就是「每个 tool call 都露在外面」。失败的那一步留在原地，出错要看得见。分组的纯函数在 `src/state/items.ts`，拆成三份：`buildItems`（历史）、`buildLiveTail`（实时那一轮）、`buildAskItems`（待答项）；`items.test.ts` 用真实记录的形状钉住。**实时那一轮用同一套判据**（`buildLiveTail`）：跑着的时候中间写过的话也已经折进去了，露在最后一行的就只有正在写的那段；为此 `Live` 是一个有序的 `parts`（思考/正文/工具），不能退回成「一个字符串 + 一组工具」—— 那样一来先后就丢了，画面上又是所有文字挤在过程行下面。
- **从左边往右划 = 返回上一屏**：凡是「推上去的一页」都挂 `src/ui/edgeBack.tsx` 的 `useEdgeBack` —— 对话（窄屏回列表 / 宽屏侧栏收起时把列表拉回来）、会话信息、设置、新建会话、添加电脑（配对页只在有上一屏时才有返回）。**文件阅读器故意不挂**：那里的图片是可以双指缩放、拖着看的，横向手势归它。iOS 没有系统返回手势，由这条手势认（判据见下一条）。**Android 上这条手势归系统**（手势导航的左缘返回），App 收不到 —— 所以同一件事必须由 `BackHandler` 完成：它先判断「宽屏且侧栏收起」，再决定是展开侧栏还是关闭会话；只做手势的话，Android 上这一划会直接退到桌面。
- **左滑露出两个动作：置顶 / 删除**（`SwipeRow` 的 actions）。收起的动作层从可达性树里摘掉，否则读屏和自动化会点到一个看不见的按钮。**右滑（整页）将列表向右推开露出左侧项目列表**（`SessionList.tsx` + `projectFilter.ts`，宽度 ~74% 上限 280dp，右侧保留一截会话列表露出可点按或左滑收起，点选项目后直接按项目筛选并收回抽屉；电脑清单仍由右上角设置齿轮进入）。Android 上左缘那一划归系统的返回手势，所以右滑抽屉同样铺满整个列表区，并在 `BackHandler` 里优先收起抽屉。
- **这两个阈值必须给单值，给数组就会互相吃掉。** gesture-handler 的 `activeOffsetX` 两端是**窗口**语义：数组 `[a, b]` 的意思是 `dx < a` **或** `dx > b` 都算激活。写成 `[12, SCREEN]` 等于把起点设成 12 —— `dx < 12` 恒成立，真机上手一动就激活，**点击、长按、行左滑全被整页手势抢走**（那一版只剩右滑好用，是踩过的）；行写成 `[-8, 8]` 则 `dx > 8` 也认，往右那一划先被行接住、钳到 0，整页手势永远轮不到。所以行给 `activeOffsetX(-8)`（只认往左）、整页给 `activeOffsetX(32)`（只认往右，32 远超点击与长按的抖动）。
- **有定时任务写进这段对话，标题后面挂一个闹钟**（`SessionSummary.cron` + `cronNext`，桌面侧栏那颗徽章的同一份事实、同一次扫描，按逻辑 id 算所以压缩链上数的是整条对话）。闹钟上写的是**下次自己醒来的时刻**（最近的那一次），多于一个任务时条数跟在时间**后面**写成 `08:30 ×2`（不是写在前面：时间的第一档是裸的日子，`2 · 08:30` 会被读成 2 月）；只有一个任务时那个「1」省掉 —— 它什么也没多说，而行本来就窄。全都暂停时没有时刻，条数（如果有）留下：徽章仍要说「有任务绑在这段对话上」。`channelSession` 那个 tag 是另一回事（那里说话的是别的东西）。
- **行尾那行时间是手机自己折的**（`src/ui/time.ts`）：服务端发 RFC3339，手机画「刚刚 / N 分钟前 / HH:mm / 昨天 / M月D日」（跨年才带年份）。**认不出来的字符串原样画** —— mockapi 给的就是「昨天 / 2 小时前」这种现成的话，e2e 断言的也是它们。
- **长按一行 = 重命名**：弹一个输入框（草稿在本地，没按「保存」之前那台电脑上的标题一个字都不动），回车即保存。写的是桌面同一条 `RenameSession`，所以桌面上那一行立刻改名；空的、没变的都不发请求。第三个动作没塞进左滑 —— 那一截加宽就要挤掉「删除」的可点区域。**对话框只有一份**（`src/ui/RenameDialog.tsx`），对话顶栏长按标题用的也是它。
- **对话顶栏的标题是两个手势**：**双击 = 回到底部**，**长按 = 改名这一段**（就是上面那个对话框）。挂在一个 `Pressable` 上不会互相误伤 —— RN 里长按触发之后 `onPress` 不再来。改名先回列表再找那一行是三步，这里一步。
- **滚离最新超过一屏，输入框上方浮出「回到底部」**（`Chat.tsx` 的 `STAY_AWAY`）：inverted 列表的 `contentOffset.y` 就是「离最新那条多远」，所以判据和归位（`scrollToOffset({ offset: 0 })`）都是它。只在跨过阈值的那一帧 `setState`，滚动本身不过 JS —— 滚动事件一秒几十条，每条都设状态正是这一屏一直在躲的「整列重画」。在跑的时候那颗点提醒你下面还在长。发出去的也跳回底部（`send` 里包了一层）。
- **消息列表挂着 `keyboardDismissMode`（iOS `interactive` / Android `on-drag`）**：往上滑读历史，键盘就收。没有它键盘一直占着下半屏，只能点别处或按返回键。同处的 `keyboardShouldPersistTaps="handled"` 让键盘弹着时点工具卡还能点开，不被「先收键盘」吃掉。
- **正文的长按归系统选区，这一层不挂自己的长按手势**：markdown 的每个文字节点都是 `selectable` 的，长按弹出的是原生选区（Android 上能拖选择柄圈一段、只复制半句）。**别在它外面包一层 `Pressable onLongPress`**（比如"长按复制整段"那种）：包上之后 Android 上原生选区就弹不出来了，读者连选区域都做不到 —— 长回复想整段复制，让人多拖两下选择柄是可以接受的代价。
- **图片阅读器往下拖 = 关掉**（`FileViewer` 的 `ImagePane`），相册那张图的手感；横划与捏合仍归缩放。两套手势不抢靠的是**同一个 `scale`**：库自己的平移在按下那一刻发现只有 1 倍就主动 fail（`useGestures` 的 `onTouchesDown`），所以 1 倍时纵向只剩这一条；放大之后反过来由我们让位—— 放大过的图要能拖到边角，不能一拖就关屏。这个 `scale` 是我们在 `Zoomable` 里生成、再交给 `ImageZoom` 的那个，不是它内部的。
- **附件右上角有「分享」**（`FileViewer`，`expo-sharing`）：先带鉴权头把文件下到缓存（`File.downloadFileAsync`），再交给系统分享面板 —— 存相册、发给别人、存到「文件」都在那一张面板里；web 目标与不能下载的附件不显示这颗按钮。
- **附件那一屏分四种：图片、markdown、文本、「手机打不开」**（`src/ui/fileKind.ts` 判，`FileViewer` 按它渲染）。markdown **必须先于 text 判**：`text/markdown` 也以 `text/` 开头，先判 text 就等于永远走不到渲染那一步——一份 md 会被当源码摊在屏幕上。mime 是权威（桌面按扩展名给），但旧记录里可能是 `text/plain`，所以扩展名再兜一次底。渲染用的是正文那一个 `Markdown`（表格 / 列表 / 代码块 / 围栏里的 mermaid 都在），不是另写一套。
- **文件树（`ui/FileTree.tsx`）在聊天页顶栏的文件夹按钮进**（终端按钮旁边）：从会话的工作目录开始一层一层点进去，点文件用同一个 `FileViewer`（预览地址是已有的 `api.previewFile`，`previewMimeType` 按文件名猜类型；**不认识的后缀给 `application/octet-stream`**，否则 pdf、压缩包会被当文本摊成一屏乱码；无后缀 / 点开头的名字当文本）；关闭预览回到原来那个目录。数据是 `GET .../roots` + `GET .../tree?path=`（见 [mobile-protocol.md](mobile-protocol.md)），**不是把整棵树一次拉下来**；只有一个工作目录时直接进去，有多个才先列根目录。mockapi 有一棵内存里的小树（`mockapi/tree.go`）给网页预览和模拟器走这条路。
- **文本预览带语法高亮**（`ui/CodeHighlight.tsx` 的 `HighlightedCode` + `prismTheme`）：Markdown 的围栏代码块和 `FileViewer` 的文本屏共用这一份，颜色是桌面同一套 `--syn-*`。语言名由 `ui/codeLang.ts` 按文件名映到 prism 的语言名，认不出就当纯文本；文本超过 `TEXT_HIGHLIGHT_MAX`（256 KB，和桌面 `codeview.tsx` 同值）也退回纯文本，否则一次画几千个带颜色的片段会卡。**prism-react-renderer 自带的语言表缺 bash / toml / java / ruby / php / diff / ini / docker / makefile**：`ui/prismExtra.ts` 引 prismjs 的对应组件补上——那些组件是往全局 `Prism` 上挂的，所以 `ui/prismGlobal.ts` 得先跑（import 顺序就是执行顺序）。桌面端用的是 highlight.js，不是同一个库，只是颜色对齐。
- **这一行的手势在 UI 线程上（`react-native-gesture-handler` 的 `Gesture.Pan` + `reanimated` 的共享值）**，不是 `PanResponder`。`PanResponder` 每一帧都要过一次 JS 线程，而这块屏的 JS 线程随时被会话事件占着 —— 表现就是「跟不上手指、一划就弹回去」，调动画参数救不回来。判据也交给 GH：`activeOffsetX([-8, 8])` 让横向归这一行、`failOffsetY([-14, 14])` 让纵向归列表，两者不再互相抢；松手用 `withTiming` 按「还剩多远」定快慢。**这条路线要求根节点是 `GestureHandlerRootView`**（`App.tsx` 最外层），缺了它手势静默不触发。
- **页面返回（`edgeBack`）同在 UI 线程**，判据与本行不同：起手点必须在**左缘 16pt** 以内（正文的左右内边距正好是 16，所以代码块、表格这些从 16 开始 —— 手势区与它们不重叠，在代码块上横划只滚代码块），往右 10px 才认领、竖着动 16px 就放弃；整屏跟手右移，松手过三成屏宽（或甩得够快）才补完动画返回。**手势层只盖住左缘那一条（`EdgeBackZone`），绝不铺满整屏**：铺满时它是列表的父级，手指一落下就先被它接住，`failOffsetY` 那句「竖着划就让给列表」不成立 —— 真机上的表现是**点按有效、整个列表滑不动**（连侧栏一起）。横向滚动抢不过它是同一件事的另一面。还有一条不在手势里、但读者一定感觉得到：**离开对话要退订**（`open` 的 `sessionId` 传空串）—— 否则那段在跑的对话每秒几十条增量还在往手机上灌。**`useEdgeBack` 默认在 `onBack` 之后把画面归位（页面还在）；只有 `onBack` 会卸载这一页时才传 `{ unmounts: true }`**（不归位免得卸载前闪回）。反过来忘写 `unmounts` 最坏只是闪一下；而一个「页面不卸载」的调用方要是没归位，画面会停在屏幕外 —— 手机上会话列表一直垫在聊天页下面，露出来的就是列表，盖在上面的容器还挡着触摸，表现成「退回列表并卡死」。
- **会话的增删改是广播，不是某一段会话的流**：桌面新建 / 删除 / **重命名 / 置顶**、手机建 / 删 / 置顶都发 `sessions_changed`，客户端重读 `/v1/sessions`，并把**打开着的那段**的标题等一并修掉（不修的话，桌面上改了名的对话在这里一直显示旧名）。手机上是「列表左滑 → 置顶 / 删除」，删除走原生确认框与 `DELETE /v1/sessions/{id}`，正在跑的那一轮会被拒绝（和桌面同一条 `DeleteSession`）。
- **新建会话在列表 header 的 `+`**：项目可选，无项目时手输工作目录（空 = `~/workspace`，`~` 由电脑展开）。**上次选的那一套（机器、项目、目录）会记住**（`tachi.newSession`，机器按 `deviceKey` 不是下标）：项目还在那台机器上且可运行才带回来，否则落在「无项目」。手动换机器时目录与项目仍重置，不把上一台的带到下一台。桌面那份 `NewSession` 会把窗口切到新会话上，手机不走它 —— 协议不变量 7 要求手机不改变桌面正在显示的那一段。
- **配对不以「当场连得上」为前提**：探测（`src/api/addresses.ts` 的 `probePairing`，并发试全部地址、上限 8 秒）只用来**挑地址和取名字**，不是门禁——一条都不应答时也拿完整的地址表把设备存下来（那台电脑可能只是没开，或此刻这个网络进不去），之后 `heal` / 换下一条会自己接着找路。所以「配对成功」不等于「已连接」：电脑清单里那台会标「连不上」，顶上横幅再补一句，电脑一开就自动连上。**别把探测改回只试排第一的那条地址**：那条多半是局域网，人在外面时必然不通，而探一次没有自己的上限——页面会一直转圈，直到手机系统判 TCP 超时才说「连不上」。
- **首页是所有电脑的会话拼在一起**（`src/state/overview.ts` 的 `buildOverview`）：每行带机器名，三段排序（「等待」>「正在跑」>「其余」），**等你的不看时间**——三天前的一段在等你回答，也要浮到最上面。**同一段里陈旧的行排在新鲜的行后面**：连不上的机器上那个「等你授权」可能是几小时前的，不能盖住真正新鲜的等待（它仍留在「等待」组里，chip 上的数字也没丢）。顶上那排 chip 只看一台，再点回全部；**「全部」固定在左边**（机器一多，横滚会把它推出屏幕），机器按「有等待 > 在跑 > 其余 > 连不上」排——**连不上的永远最后**，它上面的一切都是旧的。
- **每台机器有一个身份色**（`src/ui/machineColor.ts`）：`deviceKey` 走 32 位 FNV-1a，散成 24 档色相（15 度一档），深浅主题各一套亮度。颜色由**机器身份**决定，不由列表位置决定 —— 所以同一台机器在你所有的手机上颜色一致，机器再多也不会撞色（手挑十来个颜色，五台里撞色的概率过半）。它用在行里的机器名、chip 文字、电脑清单与单台详情页。
- **每台电脑最后一次读到的列表存在手机本地**（`src/api/cache.ts`）：某台连不上时那些行还在——整行淡化、时间后写「连不上」，而不是整台消失。它只用于显示，任何写入都不从这里读。设备簿的键是 `deviceKey`（`deviceId` 优先，老配对用令牌），不是下标：删掉一台，下面的都会挪位。
- **列表的读与写按设备寻址**：刷新是并发问每台 `/v1/sessions`（前台每 15 秒、回前台、下拉各一次；后台不问），各带 6 秒超时——一台睡着的电脑不该把整列拖住。删 / 置顶 / 改名直接用那一台的地址发请求，**不切连接**：切过去会断掉正在跑的那一段的订阅。广播（`sessions_changed`）只来订阅着的那一台，所以本地先改那一行。
- **打开一段 = 可能是另一台机器**：一条 socket 只连一台。`openOn` 在目标不是当前设备时先记进 `pendingOpen`、切过去，再由 effect 打开；切换会清空当前会话画面，但不影响首页的聚合列表。深链（推送点开）走的是同一条路。
- **新建对话每次先选机器**（`ui/NewSession.tsx`），项目列表按那一台取（`projectsFor`）——项目 id 只在那台机器上存在，拿当前这台的列表去建另一台会落空。
- **电脑清单与单台详情分两层**（`ui/Devices.tsx` / `ui/DeviceDetail.tsx`）：清单回答「配过哪些、现在通不通」，右上 + 就是原来的配对页；点一台进它自己的页面：地址（自动 / 手动锁一条 / **改、加、删**）、出示配对码、保持唤醒、改名、删除。外观跟机器无关，留在清单底部。**「保持唤醒」按机器存**（`state/mobile.ts` 的 `awakeByKey`）：详情页可能在看一台没在连的电脑，不能拿当前配对的值去画。
- **地址簿是两份来源合起来的**（`api/deviceUrls.ts`）：配对时那台电脑报的（`urls`）+ 读者自己加 / 改过的（`custom`），再减掉被删的（`hidden`）。`urls` 始终是**合并后的全量**，连接那一路（`fastestPairing` / `rotate`）只读它 —— 所以三个动词收尾一定要把它重算一遍，否则刚加的地址永远不会被试着连。服务端每次 ping 都重报一份地址表，`rememberAddress` 必须走 `mergeServerUrls` 再落盘：直接覆盖会把读者手改的地址十几秒后冲掉。改 / 加一条之后**当场 ping 一次**（读到的结论同时写进「这台电脑通不通」），但**先落盘再探测** —— 探测失败不该把改动吞掉。
- **每台电脑存的是一串地址（`baseUrl` + `urls`）而不是一条**：连的时候并发 ping 全部地址、谁先应答用谁（`src/api/addresses.ts`），赢的那条写回 `baseUrl`。启动、切设备、回前台各校正一次 —— 换了网络（离家 / 回家）之后该走哪条只有比一次才知道，而这个校正**先按记住的地址连上再加一次赛**，不挡着界面出来。名字默认取 `/v1/ping` 的 `hostname`（去掉 macOS 的 `.local`，规则在 `src/api/label.ts`），在详情页里改（行内编辑）—— **只写这台手机的存储，不回传**：那台机器不知道自己被叫什么，清空输入恢复默认名。**加完一台自动回电脑清单**（留在配对页会让人以为没成功）。
- **定时任务那一行里「没有标题」有两种意思，别合并**（`src/ui/cronTarget.ts`）：`pending` 是专属会话**还没创建**（第一次运行才建），`missing` 才是它被删了；`targetTitle` 为空对两者都成立，所以按标题有无去猜一定会猜错 —— 一个刚建好、还没跑过的任务会看起来像坏了、被人删掉。四种 kind 的文案都在这一个函数里，`cronTarget.test.ts` 钉住；mockapi 的种子里留了一条 `pending` 的任务当活样本。
- **会话信息页有四个页签**：概览（上下文 / 工作区 / 审批 / **推送** / 用量 / **模型**）、MCP、Agent、定时任务。模型列表放最末：provider 可以很多，它一长就会把底下别的卡推得看不见；后三个面板里 MCP 与 Agent 是只读的，定时任务有三个动作（运行一次 / 暂停·恢复 / 删除）；**每个会话只自动问一次**（`asked`），带一个刷新键；能连 server、能授权、能建任务、能改计划的只有桌面。定时任务的三个动作与电脑同一个写入路径，改动由 `cron_changed` 广播到每一块屏（窗口收到 `agent:cron_changed` 重读，手机收到就重读面板）——**双端谁改的都立刻在另一边可见**，没有第二条同步路径。**别把「panels 为空」当成再拉一次的条件** —— 请求失败时那就是一个没有出口的重试循环：屏幕上 loading 翻个不停、电脑被轮番请求。失败的原因显示在面板里（`panelError`），重试只由刷新键发起。MCP 面板说「这段对话载入 x/y 个工具」—— 工具搜索下 y 可以是全部而 x 是零。
- **上传不走 `fetch` + `FormData` 的文件 part**：RN 的 FormData 只认字符串和 `{uri, name, type}`，而带 uri 的那种在新架构的 iOS 上会以 `Network request failed` 收场 —— 请求**根本没发出去**（服务端访问日志里什么都没有，同一台手机 POST /messages 却是通的）。这是 RN 那条已知的 multipart 缺陷的形状（`facebook/react-native#56404`）。所以文件走 `expo-file-system` 的 `UploadTask`（`UploadType.MULTIPART`，原生侧拼包，字节不经过 JS）；web 仍然用 FormData，因为那边选择器直接给 `File`。
- **上传失败的话要把底层原因带上**：`messageOfError` 对非 `ApiError` 只会说「连不上电脑」，而网络层真正的那句话（`Network request failed`、`AbortError`……）才是线索 —— 少了它，一次上传失败在界面上和「电脑没开」长得一模一样。
- **回形针的三个入口要等菜单收完再开系统选择器**：那层浮出的菜单是 RN 的 `Modal`，而相册、文件都是 UIKit 的 modal controller —— 上一个还在 dismiss 时去 present 下一个，iOS 会**静默失败**（没有报错、没有日志，就是「点了没反应」）。拍照那条路因为前面先 `await` 了一次相机权限，恰好躲过了那一帧，于是症状长得像「只有照片和文件不工作」。做法是 `onDismiss` 里再开（Android 的选择器是另一个 Activity，直接开）。**选择器的失败也别 `.catch(() => null)`**：取消是读者的选择，打不开是真的错了，后者要在 chip 上说一句。
- **拉了新提交先 `pnpm install` 再 `expo prebuild`**：`ios/` 是生成物，Pods 与 `Info.plist` 都跟着 `package.json` 走。给 `app.json` 加了插件配置（比如相册权限文案）、或者 `package.json` 多了原生模块之后没重新 prebuild，编出来的包就**没有那个模块、也没有那条权限说明**——表现为某个入口点了没反应，而在模拟器/JS 侧一切正常。
- **切后台回来要重建 WebSocket**（`MobileSocket.forceReconnect`）：锁屏期间定时器被挂起、连接可能半开，而 `readyState` 仍报 OPEN——只调 `ensureConnected` 的表现为「回来一直显示连不上，杀掉重进才好」。
- **进后台要退订当前会话**（`state/mobile.ts` 的 `background`，`App.tsx` 的 AppState 监听里调）：宿主用「有没有手机订阅着这段对话」来判断人是不是正在看，据此决定推不推。留着订阅等于说「我还在看」，于是回合结束时手机不响——而那正是手机揣进口袋的时刻。回前台的 `reloadCurrent` 会重新订阅，所以 openId 不清。
- **点开一条推送 = 打开 `tachi://session/<会话 id>?device=<机器 id>`**（`api/link.ts` 解析，`state/mobile.ts` 的 `handleLink` 执行；冷启动走 `Linking.getInitialURL`，热启动走事件）。**先切电脑、再开会话**：会话 id 只在一台机器上有意义，而切设备会重建 socket，立刻打开会订阅到旧那一条上。所以目标先记进 `pendingOpen`，等配对真的换过去之后由 effect 打开。那台机器不在这台手机的记忆里时说一句「这条通知来自一台还没配对的电脑」，别静默。**scheme 在 `app.json` 的 `scheme` 里**，改完要重新 `expo prebuild` + 重编，否则系统不认识这个链接。
- **运行中压缩会换会话 id，画面要跟着搬**：压缩成功时 agent 把历史写进**子会话**，这一轮剩下的部分接着在子会话里跑，而 `idle` 也发往子会话。桌面在同一刻换轨（`agent:session_switched`），手机收到 `session_moved`（`from` / `to` / `end`）后把打开的那个 id、WS 订阅、还没发出去的队列一起搬过去，并重读子会话的快照。不搬的表现是：画面停在压缩点、状态永远「在跑」、排队的话发不出去，只能退回列表再点进来。换轨发生在**一轮结束之后**——压缩那一刻就搬，会把正在写的消息从画面底下抽走。**队列靠通知里的 `end` 补发**：换订阅一定比 `idle` 晚一步，等那条事件是等不到的；规则与 `idle` 那条相同（自然结束就发，被打断/出错就留）。

- **打开一段对话先画它自己的骨架（`src/ui/Opening.tsx`），而不是让列表停在原地。** 快照要走一个来回（服务端读记录 + 算用量 + 传一百多条消息），而这段时间里原来的画面**一点没变**——点下去没反应、然后整段对话突然出现，读起来就是「卡了一下」。所以骨架照着真内容的几块搭（header 58、用量条、几组气泡、输入框占位），尺寸对齐是为了接上来时不跳；呼吸用 `withRepeat`，并**淡入 160ms**：一次快速打开里它只存在一瞬，硬切反而闪。它还有两条出路——6 秒后说一句「那台电脑可能没在应答」并给「重新打开」，因为一个只会转圈的骨架，是把这个观感问题换成一个真的卡死。**判据是 `openId && !chat.snapshot`**（`ChatPane` 里），所以窄屏、宽屏右栏、以及切到另一段会话时走的都是同一条。

- **「保持唤醒」在那一台电脑自己的页面里，而且是那台机器的开关**（`GET/POST /v1/awake`）：它不属于任何一段会话，所以不放在会话信息页。卡片读的是服务端给的那个值（没读到就画关着，并说明可能是旧版本，绝不在这里猜）；时长既能点那几个和托盘一致的快捷项（30 分 / 1 小时 / 3 小时 / 6 小时 / 8 小时 / 不自动关），也能填任意分钟 —— **框里空着就是「不自动关」**，不是错误。`awake_changed` 一到就照它重画，所以桌面上勾掉的开关、以及到点自己关掉的那一刻，这一页不用重进也跟着变。开关**不能**画成「我想开」的样子：系统拒绝时服务端回的是「关着」，卡片就停在关着。

## 验证

按能不能自己跑完分层，**越往下越需要人**：

| 层 | 怎么验 | 谁验 |
| --- | --- | --- |
| 协议与桌面那半边 | Go 测试（`httptest` 打接口）+ 冒烟场景 `mobile-api`（真进程上打 HTTP/WebSocket，`make desktop-smoke ARGS="-run mobile-api -v"`） | 全自动 |
| 手机上传 / 发送带附件 | `desktop/mobile_upload_test.go`（端点是真 HTTP，multipart）、`mobile/src/state/attach.test.ts`（气泡那一行）；手验：`pnpm run web` + `go run ./mockapi -token dev-token` | 全自动 |
| 无头宿主（没有窗口的那条路） | `make itest-headless`：编 `-tags headless` 的真二进制、起进程、HTTP 建会话、WS 收一轮、重订阅核对记录，外加锁与鉴权 | 全自动（不需要 GUI，CI 能跑） |
| 手机端纯逻辑 | `pnpm exec tsc --noEmit` + `pnpm exec jest`（jest-expo；`src/state/chat.test.ts` 钉的是事件归并和错误文案那层纯函数，`src/api/addresses.test.ts` 钉的是「并发试地址、谁先应答用谁」） | 全自动：CI 的 `mobile` job 跑这两条（**Node 22**，三个前端 job 都是） |
| 手机端界面 | **web 目标**：`pnpm run web`，浏览器里自己点、截图、看 console 与网络 | 全自动（agent 用浏览器工具） |
| 模拟器上的真界面 | `adb exec-out screencap -p > x.png` 看一眼；改代码后 Metro 会热重载，不用重装 | 全自动 |
| 触摸交互、扫码、手感、锁屏重连 | Maestro 驱动点击（`~/.local/maestro/bin/maestro`，装在仓库外） | 半自动 |
| 内嵌 tailnet | 原生库与 JS 映射只验到 `go test ./mobile/tailnetgo/...`、`tsc`、`jest` 和两端编译；真连一次 tailnet 电脑需要真机 + 一个 Tailscale 授权 key，在「电脑」页最下面的卡片里粘进去看地址与连接 | 人 |
| 真机验收 | 只能人看 | 人 |

- **模拟器上的 App 认的是一个固定地址，不是「谁的 Metro 刚刚起来」**：debug 包从 `debug_http_host` 拉 JS，出厂值是 `10.0.2.2:8081`，而一台机器上通常只有一个 Metro——**它服务的是它被启动的那个目录**。所以在 worktree 里改界面时，模拟器看到的仍是主工作树的旧 JS：能打字、有反应、只是没有你的改动，没有任何报错。要看自己的改动：在 worktree 里 `npx expo start --port 8082`（**别关用户那份**），摇一摇 → Change Bundle Location 填 `10.0.2.2:8082`，验完改回 `10.0.2.2:8081` 并关掉自己那个。`mobile/e2e/run.sh` 同样只验证「当前连着的那个 Metro」，不是「这个分支的代码」。
- **写界面时保持它能跑在 web 上**——那是 agent 能自己看见界面的另一条路。代价是原生模块要有一层平台适配（安全存储在 web 上退化成 localStorage），这层本来也该有。
- **web 预览要连 mockapi 时，CORS 由 mockapi 自己补**（`mobile/mockapi/server.go` 的 `allowWebPreview`）：页面在 8082、接口在 9797，浏览器会拦掉 fetch。**真服务端绝不能开这个**——那等于让任意网页读到手机接口。WebSocket 不受 CORS 约束（mockapi 的 upgrader 本来就放开 Origin），所以只补 HTTP 那一半。
- **「手机 + 真桌面」的联调不碰你自己的应用**：造一个隔离的 HOME——`config.yaml` 里 `mobile.enabled: true`，一个 `mobile.json` 写着想要的 token（`0600`），再在 `~/.tachi/session/<id>/` 手写一份 `meta.json` + `messages.jsonl`——然后 `open -n --env HOME=<sandbox> desktop/bin/tachi-desktop.app` 起第二个实例。手机端照旧 `adb reverse tcp:8787 tcp:8787` 连 `127.0.0.1:8787`。收工只杀那一个：从 `ps eww` 按 `HOME=` 认 pid，**别对整个 bundle `pkill`**（会命中用户自己那份）。没有配 provider 时发送会被 409 `agent_unavailable` 挡下，那正是错误透传那条路的现成用例（手机应显示「这台电脑还没配好模型，先在电脑上配置」，输入框里的字要留着）。
- **多台电脑要用多个假服务端实例验**：默认的 mockapi 身份写死（`mock-machine` / `mock-device`），两个实例会被手机当成同一台。`-name` / `-id` 各给一个，配对时用各自的端口：
  ```sh
  go run ./mobile/mockapi -token dev-token -listen 127.0.0.1:9797 -name MacBook -id mock-mac &
  go run ./mobile/mockapi -token nas-token -listen 127.0.0.1:9798 -name NAS -id mock-nas &
  ```
  两个实例的种子会话是同一份（标题会重复，真实场景不会）；停掉其中一个就是「那台连不上」的现成用例：等一轮刷新（15 秒），它的行会淡化并写「连不上」，缓存里的会话仍在。
- **端到端用 `mobile/e2e/`**：`bash mobile/e2e/run.sh`（每条 flow 之前都把 mockapi 重启成种子状态：`main.yaml` 是主链路，`compact.yaml` 是运行中压缩换轨 + 队列补发）。四个踩过的点：**Maestro 的文本匹配默认是整串相等**（要包含就写成 `".*命令跑完了.*"`）；**iOS 上一行在无障碍树里是合并后的一整串**（`移动端接入方案, tachi · 昨天`），所以点会话要用 `.*标题.*`，Android 上是分开的元素；flow 会消耗种子数据（点掉那张待答卡、造出子会话），所以每条之前都得重置 mock 服务 —— 脚本做这件事；**`tapOn` 默认等界面静止，而流式输出永远静止不下来** —— 在这一轮跑着的时候发那句话（`compact.yaml` 要验的正是这个），点击会一直阻塞到这一轮结束，等它返回时压缩已经演完、画面都换轨了，后面那句 `正在跑` 必然落空（15 秒超时，现场截图里已经是「压缩摘要 + 空闲」）。那一次点击要带 `waitToSettleTimeoutMs: 0`。同理，`已连接 · X` 里的 X 是配对时记下的 hostname（mock 的 ping 自带 `mock-machine`），「这台电脑」只是名字为空时的兜底，别拿它当断言。
- **模拟器扫不了码**：它的相机没有真实画面，所以扫码这条路只能验到"界面能打开、权限流程正常"，二维码的解析由 `src/api/qr.test.ts` 钉住（码里装的是 `{"v":1,"url":"…","token":"…"}`）。
- 桌面的会话记录是权威，实时流只延长尾巴；验界面时以"重读快照后画面正确"为准，不要只信流。
- **拿 `adb shell input swipe` 判断「倒序（inverted）列表能不能滚」会得到假答案**：注入的滑动在这类列表上不产生滚动，截图前后完全一样，看着像坏了；同一时刻真人手指滑得好好的，而把 `inverted` 关掉注入滑动又「恢复」了 —— 于是很容易得出「倒序列表在 Android 上滚不动」这种错误结论，再照着它重写整个列表。滚动、手感这一类只能用真手验（或者问用户），自动化那一层只覆盖点按与文案。
- **`input tap` 是零位移的，永远测不出手势阈值给错**：真手指按下会抖一两像素，零阈值的 pan 于是立刻激活、把点击和长按全吃掉 —— 这一类 bug 用 `input tap` 复现不出来，`input swipe` 又太粗。验手势层要用 `input motionevent DOWN … MOVE（带 2–4px 抖动）… sleep … UP`；`input motionevent` 也是唯一能把「长按」与「滑动」分开注入的方式。

## 服务端

`desktop/mobile*.go`，package `main`，配置块 `mobile.{enabled,listen,max_attachment_mb}`，监听地址默认 `0.0.0.0:8787`。**端点、事件、字段的出处是 [mobile-protocol.md](mobile-protocol.md)**，这一节只说那些不做就会静默坏掉的地方。

- **服务端有两个宿主，实现只有一套**：桌面进程（`main.go` 的 `startMobile`）与无头进程（`main_headless.go`，构建标签 `headless`）。同一个 `desktopApp`、同一个 `~/.tachi`、同一份协议；无头宿主只是没有窗口、托盘、通知、BLE 与麦克风。**同一份 `~/.tachi` 同时只有一个宿主**：两个入口都在启动时拿 `host.lock`，后起的那个退出（无头见 stderr，桌面是系统弹窗）—— 两个 agent 会往同一个会话文件里写。手机连哪台机器，看到的就是那台机器的会话。

- **用量与上下文不能挂在一个 live run 上**（`mobile_session.go` 的 `mobileUsage` / `estimateContextFromRecords`）：手机点开一段电脑上没打开过的对话时没有 run，报告「0 元、0 token」看着就是坏了。金额与积分从**用量账本**（`agent.GlobalUsageRecorder().Rows(id, createdAt)`）算，上下文估算从记录里最近一次调用的 `usage` 算，上下文窗口从配置里那个 provider 的 `spec.context_window`（没有就用模型表）算。分项（`ContextInfo.Parts`）只有活着的 agent 才有，所以空着的时候界面说「只有总量」。
- **用量在手机上被记 TTL 5 秒**（`mobileUsage`，`desktop/mobile_session.go`）：它是从账本按天分文件、从会话建立那天开始 SUM 出来的，**一次打开里最贵的那步**（2500 条记录的会话实测 40–55ms，快照整体 53ms → 16ms）。手机连点三段对话时那个数字根本没变，而一轮的开销是经 `usage` 事件送达的、不走这条读，所以几秒的陈旧不会和正在跑的一轮对不上。**读失败不缓存**——否则接下来五秒都在报 0。
- **手机建会话、置顶都走桌面同一条路**：置顶复用 `SetSessionPinned`；建会话只写记录（不建 agent、不碰 `activeID`），第一条消息才由 `loadSessionForRemote` 建起来。
- **`emitSessionsChanged` 同时发给窗口和手机**：一个事实一个出口 —— 重命名、置顶、新建、删除都从它出去，谁少发一次，另一块屏就停在旧列表上。
- **面板是只读的，而且按会话寻址**（`mobileSessionPanels`，`GET /v1/sessions/{id}/panels`）：MCP 那半用的是**那一段会话**的载入集合（`listMCPServersFor`，窗口用的是 `activeID` 那条路），否则手机看到的会是桌面正开着的那一段能调什么。agent 那半直接读 `PeerBoard()`（带缓存，不强制探测），定时任务那半读 `ListCronJobs()`。

- **令牌是凭据，不是配置**：`~/.tachi/mobile.json`（`0600`，首次配对时生成），不进 `config.yaml`；比较用 `crypto/subtle`。`RegenerateMobileToken` 换值**并且断开每一条活连接**——留着旧 socket，等于没作废。
- **手机发消息前必须走 `loadSessionForRemote`**（`prepareSession` + `LoadSessionHistory`，**不写 `activeID`、不发状态事件**）。`startTurn` 读的是 `r.history`，而 `prepareSession` 不恢复它：一段桌面没打开过的会话，手机发的第一句会让模型忘掉之前的一切，而界面看起来完全正常。
- **按会话寻址的三件事各有一份实现**（`switchProviderFor` / `skipApprovalFor` / `setSkipApprovalFor`）：桌面原有的那三个只认 `currentID`，手机直接调会改到窗口正看着的那一段。`setSkipApprovalFor` 先写记录再翻 live agent，且**没有 live run 时只写记录**——一个开关不值得建一个 agent。
- **三种发送的拒绝各是自己的码**：`turn_running` / `not_running` / `steer_unsupported`。定时任务轮没有 steer 通道，它不是「没在跑」。
- **线上只走投影**（`mobile_events.go`）：`Messages` 与完整工具输出不上线，工具结果截到 2 KiB，旁路运行（`/review`、`/commit`）与对话一样被 lane 挡住。
- **背压是丢连接，不是等**：每条连接 256 条事件的队列，满了发 `lagged` 再关；最多 16 条连接。`ask_answered` 是唯一的广播（它可能属于任何会话），其余只发给订阅了那个会话的连接。
- **附件只认 `SendFile` 的记录**：`attachmentId` 就是那次工具调用的 id，下载端点从不接受路径；相对路径按**那次调用所属会话**的根目录解析。
- **手机传上来的文件住在会话自己的 `uploads/` 里**（`session.SaveUploadedFile`，与 `pasted/` 并排；删会话一起删，绝不落进工作区）。名字保留发送方给的那个（重名加 `-1`、`-2`），因为那是读者认得出的东西。发送时 `mobileUploadRefs` 只在这个目录里按名字解析成 `@<绝对路径>` —— 客户端永远递不了任意路径，随后展开、图片多模态、记录都走既有的那条路。**图片 5 MB 与 HEIC 在上传那一刻就拒**（存下来没人看得见不是一种结果），非图片走 `mobile.max_attachment_mb`。
- **两个会话开关也是共享状态**（模型 `provider`、`skipApproval`）：写入方是 `switchProviderFor` / `setSkipApprovalFor`，它们在写完之后发一条 `agent:session_prefs` + 手机的 `session_prefs`，两个值一起走。所以桌面改的手机立刻看见、手机改的桌面立刻看见；事件没有 origin——它是幂等状态，谁改的都要落到每一块屏。窗口的控件与手机的模型表/审批开关都走这两个写入方，不存在第二条广播路径。冒烟：`mobile-prefs`。
- **一块屏发的消息要回声**：`echoUserMessage` 同时发 `agent:user_message`（桌面）和 `user_message`（手机），带 `origin`；收到自己那条的不再画。窗口自己画的用户气泡不来自事件，少了这一条，手机发的消息会显示成「对一句话的回复，但那句话不在」。桌面那一半的监听在 `agentEvents.ts`（`useAgentStream`）：非 `desktop` 的 origin 追加气泡，`steer` 的走 `injectSteerVisual`（切开正在流的那一段）。**这个回声没有冒烟场景**——驱动没法扮演另一块屏；改它只能靠单测与手验。
- **「保持唤醒」的写入方只有一个**（`desktopApp.setAwake`，`desktop/awake.go`）：手机这条 `POST /v1/awake` 和桌面托盘的勾选、以及到点自动关，走的是同一个函数，改完都广播 `awake_changed`。所以它没有「按会话寻址」的那份孪生实现 —— 它不是会话的事。资源的那一半跟着进程：断言在进程里，进程没了断言就没了，所以状态不落盘、重启后永远是关（时长偏好落在那台电脑的 `desktop_ui.json` 里）。**无头宿主同样有它**：`awake` 在 `newDesktopApp` 里建，托盘只是它在有窗口时的另一半界面。
- **配对卡不是配置叶子**：`SettingsSchemaVO.MobilePairing` 只回答「画在哪个分组」（`catExtend`），卡片自己的数据来自 `GetMobilePairing` 这个绑定，二维码渲染的是后端给的 `payload`（手机端 `qr.ts` 解析同一个形状，两边不得各拼一份）。令牌默认掩码，`RegenerateMobileToken` 返回 `ok` 或原因，卡片换新后重新读一次。
- **配对地址是「一串地址 + 一个优先项」**：`mobileLANCandidates` 列出这台机器上手机够得着的 IPv4——物理网卡（`en*`/`eth*`/`wl*`）优先，再加**点对点网卡上 `100.64.0.0/10` 的地址**（那是 Tailscale 的号段：手机只要在同一个 tailnet 里，家里 NAS 和路上都能连；macOS 独立版 App 的这个地址就挂在一个普通 `utun10` 上，靠接口名分辨不出来，所以认号段）。`utun*` 上别的地址（公司 VPN 的 10.x）、`bridge*`/`vmenet*`/`docker*` 的虚拟网络、链路本地地址都不算。**一个接口只决定「谁排第一」**：选择存进 `mobile.json` 的 `interface`（按接口名而不是地址存，DHCP 换了地址也不会指到一个没人持有的 IP；空 = 自动），其余地址一起进 `urls`，跟着二维码和 `/v1/ping` 下发。`SetMobilePairingHost` 只接受当前候选里的接口名。手机端并发试全部地址、谁先应答用谁，见 [mobile-protocol.md](mobile-protocol.md) 不变量 11。
