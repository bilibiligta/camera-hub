# camera-hub HAOS 加载项镜像（在线编译，无需预置二进制）
# 构建上下文是 camera_hub/ 目录，拿不到仓库根的 core/，
# 因此在构建阶段从本仓库的源码 tarball 拉取 core/ 后编译。

ARG BUILD_FROM

# ---- 阶段1：编译 Go 核心 ----
FROM golang:1.23-alpine AS builder
ARG TARGETARCH
ARG SOURCE_REF=main
RUN apk add --no-cache curl tar
WORKDIR /src
RUN curl -fsSL "https://github.com/bilibiligta/camera-hub/archive/refs/heads/${SOURCE_REF}.tar.gz" \
      -o /tmp/src.tar.gz && \
    tar xzf /tmp/src.tar.gz -C /src --strip-components=1 && \
    CGO_ENABLED=0 GOOS=linux GOARCH=${TARGETARCH} \
      go build -trimpath -ldflags="-s -w" -o /out/camera-hub ./core/cmd/camera-hub

# ---- 阶段2：下载 go2rtc 二进制 ----
FROM alpine:3.20 AS go2rtc-fetch
ARG TARGETARCH
ARG GO2RTC_VERSION=1.15.0
RUN apk add --no-cache curl
RUN case "${TARGETARCH}" in \
      amd64) ART=go2rtc_linux_amd64 ;; \
      aarch64|arm64) ART=go2rtc_linux_arm64 ;; \
      *) echo "unsupported arch ${TARGETARCH}" && exit 1 ;; \
    esac && \
    curl -fsSL "https://github.com/AlexxIT/go2rtc/releases/download/v${GO2RTC_VERSION}/${ART}" -o /out/go2rtc && \
    chmod +x /out/go2rtc

# ---- 最终镜像 ----
FROM ${BUILD_FROM}
RUN apk add --no-cache bash ffmpeg ca-certificates tzdata 2>/dev/null || \
    (apt-get update && apt-get install -y --no-install-recommends bash ffmpeg ca-certificates tzdata && rm -rf /var/lib/apt/lists/*)
COPY --from=builder /out/camera-hub /opt/camera-hub/bin/camera-hub
COPY --from=go2rtc-fetch /out/go2rtc /opt/camera-hub/bin/go2rtc
COPY run.sh /opt/camera-hub/run.sh
RUN chmod +x /opt/camera-hub/bin/camera-hub /opt/camera-hub/bin/go2rtc /opt/camera-hub/run.sh && \
    mkdir -p /data
CMD ["/opt/camera-hub/run.sh"]
