# camera-hub HAOS 加载项镜像构建（在线编译，无需预置二进制）
# 基础镜像由 build.yaml 的 build_from 指定（ghcr.io/hassio-addons/base:15.0.0，内置 bashio / su-exec）。
ARG BUILD_FROM
FROM ${BUILD_FROM}

# 运行期依赖：ffmpeg 用于录像分片；ca-certificates / tzdata 通用
RUN apk add --no-cache bash ffmpeg ca-certificates tzdata 2>/dev/null || \
    (apt-get update && apt-get install -y --no-install-recommends bash ffmpeg ca-certificates tzdata && rm -rf /var/lib/apt/lists/*)

# ---- 在构建阶段编译 Go 核心（源码随仓库提供，零第三方依赖）----
FROM golang:1.26-alpine AS builder
WORKDIR /src
COPY core/ ./core/
ARG TARGETARCH
RUN CGO_ENABLED=0 GOOS=linux GOARCH=${TARGETARCH} \
    go build -trimpath -ldflags="-s -w" -o /tmp/camera-hub ./core/cmd/camera-hub && \
    case "${TARGETARCH}" in \
      amd64) SUFFIX=amd64 ;; \
      arm64) SUFFIX=aarch64 ;; \
      *) echo "unsupported arch ${TARGETARCH}" && exit 1 ;; \
    esac && mkdir -p /out && mv /tmp/camera-hub "/out/camera-hub-${SUFFIX}"

# ---- go2rtc：从官方 release 下载对应架构二进制 ----
FROM alpine:3.20 AS go2rtc-fetch
ARG TARGETARCH
ARG GO2RTC_VERSION=1.15.0
RUN apk add --no-cache curl tar && \
    case "${TARGETARCH}" in \
      amd64) ART=go2rtc_linux_amd64; SUFFIX=amd64 ;; \
      aarch64|arm64) ART=go2rtc_linux_arm64; SUFFIX=aarch64 ;; \
      *) echo "unsupported arch ${TARGETARCH}" && exit 1 ;; \
    esac && \
    mkdir -p /out && \
    curl -fsSL "https://github.com/AlexxIT/go2rtc/releases/download/v${GO2RTC_VERSION}/${ART}" -o "/out/go2rtc-${SUFFIX}" && \
    chmod +x "/out/go2rtc-${SUFFIX}"

# ---- 最终镜像 ----
FROM ${BUILD_FROM}
ARG TARGETARCH
RUN apk add --no-cache bash ffmpeg ca-certificates tzdata 2>/dev/null || \
    (apt-get update && apt-get install -y --no-install-recommends bash ffmpeg ca-certificates tzdata && rm -rf /var/lib/apt/lists/*)
COPY --from=go2rtc-fetch /out/ /opt/camera-hub/bin/
COPY --from=builder /out/ /opt/camera-hub/bin/
COPY run.sh /opt/camera-hub/run.sh
RUN chmod +x /opt/camera-hub/bin/camera-hub-* /opt/camera-hub/bin/go2rtc-* /opt/camera-hub/run.sh && \
    mkdir -p /data
CMD ["/opt/camera-hub/run.sh"]
