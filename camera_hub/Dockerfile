# camera-hub HAOS 加载项镜像
# 核心与媒体服务使用预编译文件，录像依赖 Alpine FFmpeg。
ARG BUILD_FROM=ghcr.nju.edu.cn/home-assistant/base:3.24
FROM ${BUILD_FROM} AS package
ARG TARGETARCH
ARG BUILD_ARCH

# 仅保留当前架构的二进制，兼容 HA 的 aarch64 与 BuildKit 的 arm64。
WORKDIR /tmp/camera-hub-bin
COPY bin/ ./
COPY go2rtc.sha256 ./
RUN set -eu; \
    sed 's/\r$//' go2rtc.sha256 | sha256sum -c -; \
    case "${TARGETARCH:-${BUILD_ARCH:-$(uname -m)}}" in \
      amd64|x86_64) SRC=amd64; S=amd64 ;; \
      arm64|aarch64) SRC=arm64; S=aarch64 ;; \
      *) echo "unsupported architecture"; exit 1 ;; \
    esac; \
    mkdir -p /out; \
    for name in camera-hub go2rtc; do \
      cp "$name-$SRC" "/out/$name-$S"; \
      chmod 755 "/out/$name-$S"; \
    done

FROM ${BUILD_FROM}
COPY THIRD_PARTY_LICENSES.txt /usr/share/licenses/camera-hub/THIRD_PARTY_LICENSES.txt
COPY --from=package /out/ /opt/camera-hub/bin/
RUN set -eu; \
    install_deps() { apk add --no-cache ffmpeg ca-certificates tzdata espeak-ng bash jq openssl --timeout 60; }; \
    if ! install_deps; then \
      repos=/etc/apk/repositories; \
      grep -q '^https://dl-cdn[.]alpinelinux[.]org/alpine/' "$repos" || exit 1; \
      original="$(cat "$repos")"; \
      ok=false; \
      for mirror in mirrors.ustc.edu.cn mirrors.tuna.tsinghua.edu.cn; do \
        printf '%s\n' "$original" | sed "s|^https://dl-cdn[.]alpinelinux[.]org/alpine/|https://$mirror/alpine/|" > "$repos"; \
        if install_deps; then ok=true; break; fi; \
      done; \
      test "$ok" = true; \
    fi; \
    mkdir -p /data; \
    if ! id abc >/dev/null 2>&1; then \
      getent group abc >/dev/null || addgroup -S -g 1000 abc; \
      adduser -u 1000 -G abc -S -D -H abc; \
    fi

RUN set -eu; for voice in cmn en-us; do printf '你好 hello' | espeak-ng -v "$voice" -b 1 --stdin --stdout | ffmpeg -v error -i pipe:0 -f null -; done
COPY relay-local.yaml /opt/camera-hub/relay-local.yaml
COPY run.sh /opt/camera-hub/run.sh
COPY vision/worker.py /opt/camera-hub/vision/worker.py
COPY web/ /opt/camera-hub/web/
RUN sed -i 's/\r$//' /opt/camera-hub/run.sh && chmod +x /opt/camera-hub/run.sh
CMD ["/opt/camera-hub/run.sh"]
