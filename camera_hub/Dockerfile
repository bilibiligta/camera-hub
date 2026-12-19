# camera-hub HAOS 加载项镜像
# 大陆网络优化：预编译二进制随仓库分发，构建期不编译、不下载、不装包，
# 唯一外部依赖是基础镜像（build.yaml 指向 ghcr.nju.edu.cn 加速源）。

ARG BUILD_FROM
FROM ${BUILD_FROM}
ARG TARGETARCH

# 预编译二进制（amd64/aarch64 各两个）随仓库分发
COPY bin/ /bin/

# buildx 的 arm64 与 run.sh 期望的 aarch64 做映射
RUN set -eux; \
    case "${TARGETARCH}" in \
      amd64) S=amd64 ;; \
      arm64|aarch64) S=aarch64 ;; \
      *) echo "unsupported arch ${TARGETARCH}"; exit 1 ;; \
    esac; \
    mkdir -p /opt/camera-hub/bin /data; \
    cp "/bin/camera-hub-${TARGETARCH}" "/opt/camera-hub/bin/camera-hub-${S}"; \
    cp "/bin/go2rtc-${TARGETARCH}" "/opt/camera-hub/bin/go2rtc-${S}"; \
    chmod +x /opt/camera-hub/bin/camera-hub-${S} /opt/camera-hub/bin/go2rtc-${S}; \
    if ! id abc >/dev/null 2>&1; then \
      addgroup -g 1000 -S abc 2>/dev/null || true; \
      adduser -u 1000 -G abc -S -D -H abc 2>/dev/null || true; \
    fi

COPY run.sh /opt/camera-hub/run.sh
COPY web/ /opt/camera-hub/web/
RUN chmod +x /opt/camera-hub/run.sh
CMD ["/opt/camera-hub/run.sh"]
