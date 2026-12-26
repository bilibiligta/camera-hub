# syntax=docker/dockerfile:1
# 从仓库根目录构建。Compose 分别选择 relay 与 runtime 两个目标。
FROM --platform=$BUILDPLATFORM golang:1.26.6-alpine AS builder
ENV GOTOOLCHAIN=local
WORKDIR /src
COPY core/go.mod core/go.sum ./
COPY core/third_party/ ./third_party/
RUN go mod download
COPY core/cmd/ ./cmd/
COPY core/internal/ ./internal/
ARG MAIN_PKG=./cmd/camera-hub
ARG TARGETARCH
RUN case "${TARGETARCH}" in amd64|arm64) ;; *) echo "unsupported architecture"; exit 1 ;; esac && \
    CGO_ENABLED=0 GOOS=linux GOARCH="${TARGETARCH}" go build \
    -mod=readonly -trimpath -buildvcs=false -ldflags="-s -w -buildid=" \
    -o /out/camera-hub "${MAIN_PKG}"

FROM alpine:3.24 AS base
COPY camera_hub/THIRD_PARTY_LICENSES.txt /usr/share/licenses/camera-hub/THIRD_PARTY_LICENSES.txt
ENV TZ=Asia/Shanghai
RUN apk add --no-cache ca-certificates tzdata ffmpeg \
    && addgroup -S -g 10001 hub \
    && adduser -S -H -u 10001 -G hub -h /app hub \
    && mkdir -p /app/config /config /record /data/recordings \
    && chown hub:hub /app/config /config /record /data/recordings

# 与 HAOS 加载项共用 go2rtc 构建及网络配置。首个 -c 是用户配置的写入目标。
FROM base AS relay
ARG INTEL_VIDEO=0
RUN if [ "$INTEL_VIDEO" = 1 ]; then apk add --no-cache intel-media-driver libva-utils; fi
ARG TARGETARCH
COPY --chmod=0755 camera_hub/bin/go2rtc-${TARGETARCH} /usr/local/bin/go2rtc
COPY camera_hub/go2rtc.sha256 /etc/camera-hub/go2rtc.sha256
RUN set -eu; \
    hash="$(sed 's/\r$//' /etc/camera-hub/go2rtc.sha256 | awk -v name="go2rtc-${TARGETARCH}" '$2 == name { print $1 }')"; \
    test -n "$hash"; \
    printf '%s  /usr/local/bin/go2rtc\n' "$hash" | sha256sum -c -
COPY camera_hub/relay-local.yaml /etc/camera-hub/relay-local.yaml
WORKDIR /config
USER hub:hub
EXPOSE 8555/tcp 8555/udp
ENTRYPOINT ["/usr/local/bin/go2rtc", "-c", "/config/go2rtc.yaml", "-c", "/etc/camera-hub/relay-local.yaml"]

# 单独执行 docker build 时，默认产物仍为核心镜像。
FROM base AS runtime
RUN mkdir -p /data/broadcast-media && chown hub:hub /data/broadcast-media && chmod 0700 /data/broadcast-media
ARG INTEL_VIDEO=0
RUN if [ "$INTEL_VIDEO" = 1 ]; then apk add --no-cache intel-media-driver libva-utils; fi
RUN apk add --no-cache espeak-ng
RUN set -eu; for voice in cmn en-us; do printf '你好 hello' | espeak-ng -v "$voice" -b 1 --stdin --stdout | ffmpeg -v error -i pipe:0 -f null -; done
WORKDIR /app
COPY --from=builder /out/camera-hub /app/camera-hub
COPY web/ /app/web/
COPY deploy/docker/default.yaml /etc/camera-hub/default.yaml
COPY --chmod=0755 deploy/docker/start-core.sh /usr/local/bin/start-core
RUN sed -i 's/\r$//' /usr/local/bin/start-core
ENV CAMERA_HUB_HTTP_ADDR=:8080 \
    CAMERA_HUB_GO2RTC_URL=http://127.0.0.1:1984 \
    CAMERA_HUB_CONFIG_PATH=/app/config \
    CAMERA_HUB_RECORD_PATH=/data/recordings
USER hub:hub
EXPOSE 8080/tcp
ENTRYPOINT ["/usr/local/bin/start-core"]
