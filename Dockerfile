# syntax=docker/dockerfile:1

# tachi —— channel 模式容器镜像
#
# 这个镜像只跑 `tachi channel`：配置启用的 IM channel 起在容器里，没有 TUI、没有桌面、
# 没有手机接口。外部 IM channel 插件住在另一个仓库（本机是通过 go.work + 空白导入接上的），
# 所以构建时把它作为一个具名构建上下文传进来：
#
#   docker build \
#     --build-context plugin=../channel-plugin \
#     --build-arg VERSION=$(git describe --tags --always --dirty) \
#     -t tachi .
#
# 插件必须是「根包 init() 里调用 channel.Register」的形状（与本机 third_party_channels.go
# 的空白导入等价）；模块路径在构建阶段从插件的 go.mod 读出来，不写死在这个文件里。
# 镜像里的 go.work 会同时 use 本仓库和插件，插件的相对 replace 因此照常生效。
#
# 运行：配置目录从宿主机挂进来，回调端口对宿主机暴露。
#
#   docker run -d --name tachi \
#     -v "$HOME/.tachi:/root/.tachi" \
#     -p 8080:8080 \
#     tachi
#
# 容器内的默认工作目录是 /workspace；agent 的 bash 工具在这里执行。要让它操作某个项目，
# 再挂一个卷进去：`-v /path/to/project:/workspace`。
#
# 容器以 root 运行：挂进来的 ~/.tachi 通常属于宿主用户，root 写它不需要对齐 uid；容器
# 本身是隔离边界，agent 的 bash 也按拥有整台机器的预期工作。需要非 root 时用 `--user`，
# 并保证挂载目录对该 uid 可写。

ARG GO_IMAGE=golang:1.26-alpine
ARG NODE_IMAGE=node:20-alpine
ARG RUNTIME_IMAGE=debian:bookworm-slim

# ── 前端：web 控制台的静态资源被 //go:embed 进二进制，所以必须先构建 ──────────
FROM ${NODE_IMAGE} AS frontend
WORKDIR /src/web/frontend
COPY web/frontend/package.json web/frontend/package-lock.json ./
RUN npm ci --no-audit --no-fund
COPY web/frontend/ ./
RUN npm run build

# ── 构建：本仓库 + 外部插件在同一个 workspace 里 ───────────────────────────
FROM ${GO_IMAGE} AS build

ARG VERSION=dev
ENV CGO_ENABLED=0
# 模块走 HTTPS 代理下载；git 只作为少数模块的兜底。
RUN apk add --no-cache git ca-certificates

WORKDIR /src

# 先只放模块清单，让依赖下载单独成层：改源码不会重新下载依赖。
# 目录名保持 ../tachi 这个相对关系，插件 go.mod 里的 replace 才能在镜像里生效。
COPY go.mod go.sum ./tachi/
COPY --from=plugin go.mod go.sum ./tachi-plugin/
RUN go work init ./tachi ./tachi-plugin
RUN cd tachi && go mod download
RUN cd tachi-plugin && go mod download

# 源码。go.work / go.work.sum / third_party_channels.go 由 .dockerignore 排除，
# 镜像里的这三样在下面重新生成。
COPY . ./tachi/
COPY --from=plugin . ./tachi-plugin/
RUN rm -rf /src/tachi-plugin/.git

# 插件的注册入口：与本机那份 gitignore 的 third_party_channels.go 等价。
# 模块路径从插件 go.mod 读，不在这里写死。
RUN set -eu; \
    mod=$(awk '/^module[[:space:]]/{print $2; exit}' /src/tachi-plugin/go.mod); \
    test -n "$mod"; \
    printf 'package main\n\n// 外部 IM channel 插件：init() 里调用 channel.Register 注册自己。\nimport _ "%s"\n' "$mod" \
      > /src/tachi/third_party_channels.go

COPY --from=frontend /src/web/frontend/dist ./tachi/web/frontend/dist

RUN cd tachi && go build -trimpath -buildvcs=false \
      -ldflags="-s -w -X main.Version=${VERSION} -X github.com/monsterxx03/tachi/llm.Version=${VERSION}" \
      -o /out/tachi .

# ── 运行时 ────────────────────────────────────────────────────────────────
FROM ${RUNTIME_IMAGE}

# ripgrep 不是可选项：agent 的 Grep 工具启动时会检查 `rg`，没有它这个工具直接不可用。
# bash 是 BashTool 的执行壳（`bash -c`），git / curl / openssh-client 是 agent 干活时
# 最常伸手去拿的东西。
RUN apt-get update && apt-get install -y --no-install-recommends \
      bash \
      ca-certificates \
      curl \
      git \
      less \
      openssh-client \
      procps \
      ripgrep \
      tzdata \
    && rm -rf /var/lib/apt/lists/*

ENV TZ=Asia/Shanghai \
    HOME=/root

COPY --from=build /out/tachi /usr/local/bin/tachi

WORKDIR /workspace

# IM channel 插件的回调端口（本仓库常见的插件默认监听 :8080）。宿主机用 -p 映射出来，
# 开放平台侧的 callback URL 要指向这个端口。
EXPOSE 8080

# 只跑 channel 入口；额外参数会原样追加，例如 `--home /data` 或 `--quiet`。
ENTRYPOINT ["tachi", "channel"]