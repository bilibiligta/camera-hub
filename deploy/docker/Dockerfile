# syntax=docker/dockerfile:1
# camera-hub Go 核心镜像：多阶段构建 + 静态编译 + 运行时非 root。
# 构建上下文必须是项目根目录 camera-hub/（因为要 COPY core/），详见 DEPLOY.md。

# ---------------- 阶段 1：编译 ----------------
FROM golang:1.22-alpine AS builder

WORKDIR /src

# 复制 Go 核心源码（含 go.mod；go.sum 若已生成会一并复制）。
# 未强制依赖 go.sum，便于在 core/ 尚未最终定稿时也能构建。
COPY core/ ./

# 可覆盖：主包路径。默认对应快照约定的 core/cmd/camera-hub。
# 若 connectivity 成员调整了 cmd 目录名，用 --build-arg MAIN_PKG=./cmd/<name> 覆盖。
ARG MAIN_PKG=./cmd/camera-hub

# CGO_ENABLED=0 生成纯静态二进制，运行时无需 Go 工具链。
# -trimpath / -ldflags="-s -w" 减小体积并去掉本地路径与符号表。
RUN CGO_ENABLED=0 GOOS=linux go build \
    -trimpath \
    -ldflags="-s -w -buildid=" \
    -o /out/camera-hub \
    "${MAIN_PKG}"

# ---------------- 阶段 2：运行 ----------------
FROM alpine:3.20 AS runtime

# ca-certificates：小米/HTTPS 出站所需；tzdata：时区数据库。
# 创建非 root 用户 hub（UID/GID 10001），遵循最小权限原则。
RUN apk add --no-cache ca-certificates tzdata \
    && addgroup -S -g 10001 hub \
    && adduser -S -u 10001 -G hub -h /app hub

WORKDIR /app

COPY --from=builder /out/camera-hub /app/camera-hub

# 预建配置（只读挂载）与录像（可写挂载）目录并授权给非 root 用户。
RUN mkdir -p /app/config /record \
    && chown -R hub:hub /app /record

# 显式切换到非 root 用户，容器内进程不得以 root 运行。
USER hub:hub

ENV TZ=Asia/Shanghai

# camera-hub REST API + Web UI 默认监听端口（可通过 CAMERA_HUB_HTTP_ADDR 覆盖）。
EXPOSE 8080

ENTRYPOINT ["/app/camera-hub"]
