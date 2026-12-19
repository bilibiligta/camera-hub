# camera-hub HAOS 加载项镜像（源码随加载项目录自带，构建时无需联网拉源码）
# 构建上下文是 camera_hub/ 目录，其中 core/ 为 Go 核心源码副本。

ARG BUILD_FROM=ghcr.io/home-assistant/base:3.24
ARG GO2RTC_VERSION=1.11.0

# ---- 阶段1：编译 Go 核心（源码来自构建上下文 camera_hub/core/）----
FROM golang:1.23-alpine AS builder
ARG TARGETARCH
COPY core/ /src/core/
WORKDIR /src/core
RUN CGO_ENABLED=0 GOOS=linux GOARCH=${TARGETARCH} \
    go build -trimpath -ldflags="-s -w" -o /out/camera-hub ./cmd/camera-hub

# ---- 阶段2：下载 go2rtc 二进制 ----
FROM alpine:3.20 AS go2rtc-fetch
ARG TARGETARCH
ARG GO2RTC_VERSION=1.11.0
RUN apk add --no-cache curl
RUN case "${TARGETARCH}" in \
      amd64) ART=go2rtc_linux_amd64 ;; \
      aarch64|arm64) ART=go2rtc_linux_arm64 ;; \
      *) echo "unsupported arch ${TARGETARCH}" && exit 1 ;; \
    esac && \
    curl -fsSL "https://github.com/AlexxIT/go2rtc/releases/download/v${GO2RTC_VERSION}/${ART}" -o /out/go2rtc && \
    chmod +x /out/go2rtc

# ---- 最终镜像 ----
# 多阶段构建中，顶部 ARG 在 FROM 之后需重新声明才能用于后续 FROM
ARG BUILD_FROM
FROM ${BUILD_FROM}
ARG GO2RTC_VERSION=1.11.0
RUN apk add --no-cache bash ffmpeg ca-certificates tzdata 2>/dev/null || \
    (apt-get update && apt-get install -y --no-install-recommends bash ffmpeg ca-certificates tzdata && rm -rf /var/lib/apt/lists/*)
COPY --from=builder /out/camera-hub /opt/camera-hub/bin/camera-hub
COPY --from=go2rtc-fetch /out/go2rtc /opt/camera-hub/bin/go2rtc
COPY run.sh /opt/camera-hub/run.sh
RUN chmod +x /opt/camera-hub/bin/camera-hub /opt/camera-hub/bin/go2rtc /opt/camera-hub/run.sh && \
    mkdir -p /data
CMD ["/opt/camera-hub/run.sh"]
