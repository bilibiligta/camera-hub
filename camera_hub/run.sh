#!/command/with-contenv bash
# camera-hub HAOS 加载项启动脚本
# 约定：从 /data/options.json 读取配置，以非 root 用户 abc 运行二进制。
# 不修改 Home Assistant 现有配置，不触碰 Supervisor。

set -euo pipefail
umask 077

# ---------------- 读取加载项配置 ----------------
fatal() { echo "camera-hub: $*" >&2; exit 1; }
warn() { echo "camera-hub: $*" >&2; }

# 只读 Supervisor 写入的本地选项。保留显式 false，不把配置内容放进参数或日志。
read_option() {
  jq -r --arg key "$1" --arg fallback "${2:-}" \
    'if .[$key] == null then $fallback else .[$key] end' /data/options.json
}
jq -e 'type == "object"' /data/options.json >/dev/null || fatal "Invalid /data/options.json"
GO2RTC_ENABLED="$(read_option 'go2rtc_enabled' 'true')"
MQTT_HOST="$(read_option 'mqtt_host')"
MQTT_PORT="$(read_option 'mqtt_port')"
MQTT_USER="$(read_option 'mqtt_user')"
MQTT_PASS="$(read_option 'mqtt_password')"
TOPIC_PREFIX="$(read_option 'topic_prefix')"
HTTP_PORT="$(read_option 'http_port' '8020')"
RECORD_PATH="$(read_option 'record_path' '/data/record')"
RECORDING_PATH="$(read_option 'recording_path' '/data/recordings')"
LOG_LEVEL="$(read_option 'log_level')"
# GB28181 平台端（SIP UAS）：默认关闭，开启后国标设备可直接注册进本程序
GB28181_ENABLED="$(read_option 'gb28181_enabled')"
GB28181_SERVER_ID="$(read_option 'gb28181_server_id')"
GB28181_REALM="$(read_option 'gb28181_realm')"
GB28181_PASSWORD="$(read_option 'gb28181_password')"
GB28181_MEDIA_TRANSPORT="$(read_option 'gb28181_media_transport')"
GB28181_PORT_RANGE="$(read_option 'gb28181_port_range')"
GB28181_STRICT_AUTH="$(read_option 'gb28181_strict_auth')"

# ---------------- 导出给核心进程 ----------------
export CAMERA_HUB_HTTP_ADDR=":${HTTP_PORT}"
CAMERA_HUB_ICE_IPV6="$(read_option 'ice_ipv6' 'true')"
CAMERA_HUB_ICE_UDP_RANGE="$(read_option 'ice_udp_range' '8556-8595')"
export CAMERA_HUB_ICE_IPV6 CAMERA_HUB_ICE_UDP_RANGE
export CAMERA_HUB_MQTT_ENABLED=false
if [ -n "${MQTT_HOST}" ]; then export CAMERA_HUB_MQTT_ENABLED=true; fi
export CAMERA_HUB_MQTT_HOST="${MQTT_HOST}"
export CAMERA_HUB_MQTT_PORT="${MQTT_PORT}"
export CAMERA_HUB_MQTT_USER="${MQTT_USER}"
export CAMERA_HUB_MQTT_PASS="${MQTT_PASS}"
export CAMERA_HUB_TOPIC_PREFIX="${TOPIC_PREFIX}"
# 核心录像根路径只认一个本地路径：recording_path（部署层负责把 NAS 挂到该路径）
CAMERA_HUB_RECORD_AUDIO="$(read_option 'record_audio' 'false')"
export CAMERA_HUB_RECORD_AUDIO
export CAMERA_HUB_RECORD_PATH="${RECORDING_PATH}"
export CAMERA_HUB_GO2RTC_URL="http://127.0.0.1:1984"
export CAMERA_HUB_LOG_LEVEL="${LOG_LEVEL}"
export CAMERA_HUB_GB28181_ENABLED="${GB28181_ENABLED}"
export CAMERA_HUB_GB28181_SERVER_ID="${GB28181_SERVER_ID}"
export CAMERA_HUB_GB28181_REALM="${GB28181_REALM}"
export CAMERA_HUB_GB28181_PASSWORD="${GB28181_PASSWORD}"
export CAMERA_HUB_GB28181_MEDIA_TRANSPORT="${GB28181_MEDIA_TRANSPORT}"
export CAMERA_HUB_GB28181_PORT_RANGE="${GB28181_PORT_RANGE}"
export CAMERA_HUB_GB28181_STRICT_AUTH="${GB28181_STRICT_AUTH}"

# ---------------- 目录准备 ----------------
CONF_DIR="/data/camera-hub"
# RECORD_PATH 在 /data 内；RECORDING_PATH 可能是 /share 下由 Samba/NFS 加载项挂载的 NAS 目录
mkdir -p "${CONF_DIR}" "${RECORD_PATH}" "${RECORDING_PATH}"

# 1.7.37 的默认父目录 /data 不允许 abc 自行创建广播库。
# 保持现有目录与文件，单独处理加载项自有目录，绝不递归更改挂载点。
if [ ! -L /data/broadcast-media ]; then
  mkdir -p /data/broadcast-media
  chown abc:abc /data/broadcast-media
  chmod 700 /data/broadcast-media
fi

# go2rtc 最小可用配置：流由核心通过 API 动态管理。
# 仅当文件不存在时生成，用户可在 /data 中自行覆盖。
if [ ! -f "${CONF_DIR}/go2rtc.yaml" ]; then
  cat > "${CONF_DIR}/go2rtc.yaml" <<'YAML'
streams: {}
YAML
fi

# 核心配置：若用户未提供 /data/camera-hub/config.yaml，生成最小可用配置。
# 凭据/地址由 run.sh 导出的 CAMERA_HUB_* 环境变量注入（getString 会 ExpandEnv）。
# 用户可在 /data/camera-hub/config.yaml 里补充 devices 等完整配置（不会被覆盖）。
if [ ! -f "${CONF_DIR}/config.yaml" ]; then
  cat > "${CONF_DIR}/config.yaml" <<'YAML'
server:
  listen: "${CAMERA_HUB_HTTP_ADDR}"
  read_timeout_ms: 10000
  write_timeout_ms: 10000
go2rtc:
  enabled: true
  api_url: "${CAMERA_HUB_GO2RTC_URL}"
mqtt:
  enabled: "${CAMERA_HUB_MQTT_ENABLED}"
  broker_url: "${CAMERA_HUB_MQTT_HOST}:${CAMERA_HUB_MQTT_PORT}"
  username: "${CAMERA_HUB_MQTT_USER}"
  password: "${CAMERA_HUB_MQTT_PASS}"
record:
  dir: "${CAMERA_HUB_RECORD_PATH}"
gb28181:
  enabled: "${CAMERA_HUB_GB28181_ENABLED}"
  sip_listen: ":5060"
  server_id: "${CAMERA_HUB_GB28181_SERVER_ID}"
  realm: "${CAMERA_HUB_GB28181_REALM}"
  password: "${CAMERA_HUB_GB28181_PASSWORD}"
  media_transport: "${CAMERA_HUB_GB28181_MEDIA_TRANSPORT}"
  port_range: "${CAMERA_HUB_GB28181_PORT_RANGE}"
  strict_auth: "${CAMERA_HUB_GB28181_STRICT_AUTH}"
YAML
fi

# 持久化文件绝对路径：通过命令行参数强制覆盖，优先级高于 config.yaml。
# 这样即使 /data/camera-hub/config.yaml 是旧版本（无持久化路径）也能正确写盘，
# 避免相对路径在非 root 用户的工作目录下不可写导致首启设置失败。
PERSIST_ARGS=(-user-file "${CONF_DIR}/auth_users.json" -devices-file "${CONF_DIR}/devices.json"
  -settings-file "${CONF_DIR}/settings.json" -embed-token-file "${CONF_DIR}/embed_tokens.json")

# 只更新配置目录与录像根本身，不递归改动用户挂载的 NAS 内容。
chown abc:abc "${CONF_DIR}" "${CONF_DIR}/config.yaml" "${CONF_DIR}/go2rtc.yaml"
chmod 700 "${CONF_DIR}"
chmod 600 "${CONF_DIR}/config.yaml" "${CONF_DIR}/go2rtc.yaml"
for folder in "${RECORD_PATH}" "${RECORDING_PATH}"; do
  case "$folder" in
    /data/*) chown abc:abc "$folder" || true ;;
  esac
done
if command -v s6-setuidgid >/dev/null 2>&1; then
  RUNAS=(s6-setuidgid abc)
elif command -v su-exec >/dev/null 2>&1; then
  RUNAS=(su-exec abc)
elif command -v gosu >/dev/null 2>&1; then
  RUNAS=(gosu abc)
else
  fatal "Missing privilege-drop utility"
fi

# 按架构选择二进制
case "$(uname -m)" in
  x86_64|amd64)  SUFFIX=amd64 ;;
  aarch64|arm64) SUFFIX=aarch64 ;;
  *) fatal "Unsupported architecture: $(uname -m)" ;;
esac

# Dockerfile 已在构建时按架构把二进制放到带后缀路径（amd64 / aarch64）
CORE_BIN="/opt/camera-hub/bin/camera-hub-${SUFFIX}"
GO2RTC_BIN="/opt/camera-hub/bin/go2rtc-${SUFFIX}"

[ -x "${CORE_BIN}" ] || fatal "Missing binary: ${CORE_BIN}"

# 中继仅用于小米。关闭、缺少或端口冲突时不要向其他进程提供小米凭据，原生设备继续启动。
export CAMERA_HUB_GO2RTC_ENABLED=false
if [ "$GO2RTC_ENABLED" = true ]; then
  if [ ! -x "${GO2RTC_BIN}" ]; then
    warn "Xiaomi relay is unavailable. Native media remains enabled."
  elif wget -q -T 1 -O /dev/null http://127.0.0.1:1984/api/streams; then
    warn "Xiaomi relay port in use. Keeping the integration disabled."
  else
    "${RUNAS[@]}" env -i PATH="$PATH" HOME="${CONF_DIR}" TZ="${TZ:-UTC}" \
      "${GO2RTC_BIN}" -c "${CONF_DIR}/go2rtc.yaml" -c /opt/camera-hub/relay-local.yaml &
    relay_pid=$!
    for attempt in {1..30}; do
      kill -0 "$relay_pid" 2>/dev/null || break
      if wget -q -T 1 -O /dev/null http://127.0.0.1:1984/api/streams && kill -0 "$relay_pid" 2>/dev/null; then
        export CAMERA_HUB_GO2RTC_ENABLED=true
        break
      fi
      sleep 0.3
    done
    if [ "$CAMERA_HUB_GO2RTC_ENABLED" != true ]; then
      warn "Xiaomi relay did not start. Native media remains enabled."
    fi
  fi
fi

# 仅用户选择后启动。隔离环境变量，模型目录只读，不下载模型或外发样本。
unset CAMERA_HUB_VISION_SOCKET CAMERA_HUB_CRY_SOCKET CAMERA_HUB_VISION_MODELS
prepare_ai_dir() {
  if ! ai_dir="$(mktemp -d /run/camera-hub-ai.XXXXXX 2>/dev/null)" ||
     ! chown abc:abc "$ai_dir" 2>/dev/null; then
    warn "Local AI socket folder unavailable. Check runtime storage and permissions."
    return 1
  fi
}
if [ "$(read_option 'local_ai' 'false')" = true ] && prepare_ai_dir; then
  models=/share/camera-hub/models
  if [ ! -e "$models" ]; then
    if { [ -d /share ] || mkdir -m 755 /share; } &&
       { [ -d /share/camera-hub ] || mkdir -m 755 /share/camera-hub; } && mkdir "$models"; then
      chown abc:abc "$models" 2>/dev/null || warn "Cannot set local model folder owner."
    else
      warn "Cannot create local model folder. Check share permissions."
    fi
  fi
  export CAMERA_HUB_VISION_MODELS="$models"
  worker=/opt/camera-hub/vision/worker.py
  export CAMERA_HUB_VISION_SOCKET="$ai_dir/vision.sock"
  if [ -f "$models/baby_cry.onnx" ]; then
    export CAMERA_HUB_CRY_SOCKET="$ai_dir/cry.sock"
  fi
  (
    # AI 初始化独立于核心。状态文件只含固定枚举，由目录所有者原子替换。
    ai_user=("${RUNAS[@]}" env -i PATH="$PATH" OPENBLAS_NUM_THREADS=1)
    ai_status() {
      "${ai_user[@]}" sh -c '
        cd "$1" || exit 1
        tmp=$(mktemp .startup.XXXXXX) || exit 1
        printf "%s\n" "$2" > "$tmp" && mv -f "$tmp" startup
      ' sh "$ai_dir" "$1" >/dev/null 2>&1 || warn "Cannot publish local AI startup status."
    }
    ai_status checking
    if ! "${ai_user[@]}" sh -c 'test -r "$1" && test -w "$2" && test -x "$2"' sh "$worker" "$ai_dir" 2>/dev/null; then
      ai_status permission_failed
      warn "AI worker or socket folder inaccessible to the service user."
      exit 0
    fi
    # 软件包按系统默认权限安装。配置、套接字和人脸特征仍沿用 077。
    ai_imports() {
      "${ai_user[@]}" python3 -I -B -c 'import cv2, numpy' >/dev/null 2>&1
    }
    if ! ai_imports; then
      installed=false
      for delay in 0 15 60; do
        if [ "$delay" != 0 ]; then
          ai_status retrying
          sleep "$delay"
        fi
        ai_status installing
        if (umask 022; env -i PATH="$PATH" apk add --no-cache python3 py3-opencv py3-numpy --timeout 60) >/dev/null 2>&1; then
          if ai_imports; then
            installed=true
          else
            warn "AI packages installed but OpenCV or NumPy import failed for the service user."
          fi
          break
        fi
        warn "Local AI package install failed. Check Alpine connectivity and free space."
      done
      if [ "$installed" != true ]; then
        ai_status dependency_failed
        exit 0
      fi
    fi
    ai_status starting
    if ! "${ai_user[@]}" sh -c 'test -x "$1" && test -r "$1/face_detection_yunet_2023mar.onnx" &&
        { test -r "$1/face_recognition_sface_2021dec_int8.onnx" || test -r "$1/face_recognition_sface_2021dec.onnx"; }' sh "$models"; then
      warn "Face models missing or unreadable. Other local detection can still run."
    fi
    "${ai_user[@]}" CAMERA_HUB_VISION_MODELS="$models" CAMERA_HUB_FACE_DB="$CONF_DIR/face-gallery.json" \
      CAMERA_HUB_VISION_SOCKET="$CAMERA_HUB_VISION_SOCKET" python3 -I -B "$worker" >/dev/null 2>&1 &
    vision_pid=$!
    cry_pid=
    if [ -n "${CAMERA_HUB_CRY_SOCKET:-}" ]; then
      "${ai_user[@]}" CAMERA_HUB_VISION_MODELS="$models" CAMERA_HUB_CRY_SOCKET="$CAMERA_HUB_CRY_SOCKET" \
        python3 -I -B "$worker" cry >/dev/null 2>&1 &
      cry_pid=$!
    fi
    # 进程存活不代表已绑定套接字。模型能力由核心与工作进程实际握手确认。
    for ((i=0; i<60; i++)); do
      if { [ -S "$CAMERA_HUB_VISION_SOCKET" ] || ! kill -0 "$vision_pid" 2>/dev/null; } &&
         { [ -z "${cry_pid:-}" ] || [ -S "$CAMERA_HUB_CRY_SOCKET" ] || ! kill -0 "$cry_pid" 2>/dev/null; }; then
        break
      fi
      sleep 1
    done
    if [ ! -S "$CAMERA_HUB_VISION_SOCKET" ] || ! kill -0 "$vision_pid" 2>/dev/null; then
      ai_status worker_failed
      warn "Local vision worker did not open its socket."
    elif [ -n "${cry_pid:-}" ] && { [ ! -S "$CAMERA_HUB_CRY_SOCKET" ] || ! kill -0 "$cry_pid" 2>/dev/null; }; then
      ai_status cry_failed
      warn "Local cry worker did not open its socket. Check the cry model and permissions."
    else
      ai_status ready
    fi
    wait
  ) &
fi

echo "Starting camera-hub core (${SUFFIX}) on port ${HTTP_PORT}"
HTTPS_ENABLED="$(read_option 'https_enabled')"
if [ "$HTTPS_ENABLED" = true ]; then
  tls_dir="$(mktemp -d /run/camera-hub-tls.XXXXXX)"
  cert_dir=/ssl
  if [ ! -e /ssl/fullchain.pem ] && [ ! -e /ssl/privkey.pem ] && [ ! -L /ssl/fullchain.pem ] && [ ! -L /ssl/privkey.pem ]; then
    # 独立证书只属于此加载项，不向共享的 /ssl 目录写入任何文件。
    cert_dir=/data/camera-hub-https
    if [ ! -e "$cert_dir" ]; then
      temp_cert="$(mktemp -d /data/.camera-hub-https.XXXXXX)"
      openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -noenc -days 365 \
        -subj '/CN=Camera Hub' -addext 'subjectAltName=DNS:homeassistant.local,DNS:localhost,IP:127.0.0.1' \
        -addext 'basicConstraints=critical,CA:FALSE' -addext 'extendedKeyUsage=serverAuth' \
        -keyout "$temp_cert/privkey.pem" -out "$temp_cert/fullchain.pem" || fatal "Local HTTPS certificate generation failed"
      mv "$temp_cert" "$cert_dir"
    fi
    warn "Using Camera Hub's private self-signed HTTPS certificate. Use a trusted certificate for remote access."
  fi
  [ -s "$cert_dir/fullchain.pem" ] && [ -s "$cert_dir/privkey.pem" ] || fatal "HTTPS requires both a certificate and a private key. Check the certificate directory."
  cp "$cert_dir/fullchain.pem" "$tls_dir/cert.pem"
  cp "$cert_dir/privkey.pem" "$tls_dir/key.pem"
  chmod 600 "$tls_dir/"*.pem
  chown abc "$tls_dir" "$tls_dir/"*.pem
  export CAMERA_HUB_TLS_CERT="$tls_dir/cert.pem"
  export CAMERA_HUB_TLS_KEY="$tls_dir/key.pem"
fi
unset SUPERVISOR_TOKEN HASSIO_TOKEN FFREPORT
exec "${RUNAS[@]}" "${CORE_BIN}" -config "${CONF_DIR}/config.yaml" -web /opt/camera-hub/web "${PERSIST_ARGS[@]}"
