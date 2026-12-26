#!/command/with-contenv bashio
# camera-hub HAOS 加载项启动脚本
# 约定：从 /data/options.json 读取配置（bashio），以非 root 用户 abc 运行二进制。
# 不修改 Home Assistant 现有配置，不触碰 Supervisor。

set -euo pipefail
umask 077

# ---------------- 读取加载项配置 ----------------
MQTT_HOST="$(bashio::config 'mqtt_host')"
MQTT_PORT="$(bashio::config 'mqtt_port')"
MQTT_USER="$(bashio::config 'mqtt_user')"
MQTT_PASS="$(bashio::config 'mqtt_password')"
TOPIC_PREFIX="$(bashio::config 'topic_prefix')"
HTTP_PORT="$(bashio::config 'http_port')"
RECORD_PATH="$(bashio::config 'record_path')"           # go2rtc 本地临时/快照目录
RECORDING_PATH="$(bashio::config 'recording_path')"     # 核心录像根路径（可指向 /share 下的 NAS 挂载）
LOG_LEVEL="$(bashio::config 'log_level')"
# GB28181 平台端（SIP UAS）：默认关闭，开启后国标设备可直接注册进本程序
GB28181_ENABLED="$(bashio::config 'gb28181_enabled')"
GB28181_SERVER_ID="$(bashio::config 'gb28181_server_id')"
GB28181_REALM="$(bashio::config 'gb28181_realm')"
GB28181_PASSWORD="$(bashio::config 'gb28181_password')"
GB28181_MEDIA_TRANSPORT="$(bashio::config 'gb28181_media_transport')"
GB28181_PORT_RANGE="$(bashio::config 'gb28181_port_range')"
GB28181_STRICT_AUTH="$(bashio::config 'gb28181_strict_auth')"

# ---------------- 导出给核心进程 ----------------
export CAMERA_HUB_HTTP_ADDR=":${HTTP_PORT}"
export CAMERA_HUB_MQTT_ENABLED=false
if [ -n "${MQTT_HOST}" ]; then export CAMERA_HUB_MQTT_ENABLED=true; fi
export CAMERA_HUB_MQTT_HOST="${MQTT_HOST}"
export CAMERA_HUB_MQTT_PORT="${MQTT_PORT}"
export CAMERA_HUB_MQTT_USER="${MQTT_USER}"
export CAMERA_HUB_MQTT_PASS="${MQTT_PASS}"
export CAMERA_HUB_TOPIC_PREFIX="${TOPIC_PREFIX}"
# 核心录像根路径只认一个本地路径：recording_path（部署层负责把 NAS 挂到该路径）
export CAMERA_HUB_RECORD_AUDIO="$(bashio::config 'record_audio' 'false')"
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
  bashio::exit.nok "Missing privilege-drop utility"
fi

# 按架构选择二进制
case "$(uname -m)" in
  x86_64|amd64)  SUFFIX=amd64 ;;
  aarch64|arm64) SUFFIX=aarch64 ;;
  *) bashio::exit.nok "Unsupported architecture: $(uname -m)" ;;
esac

# Dockerfile 已在构建时按架构把二进制放到带后缀路径（amd64 / aarch64）
CORE_BIN="/opt/camera-hub/bin/camera-hub-${SUFFIX}"
GO2RTC_BIN="/opt/camera-hub/bin/go2rtc-${SUFFIX}"

[ -x "${CORE_BIN}" ] || bashio::exit.nok "Missing binary: ${CORE_BIN}"

# 中继仅用于小米。关闭、缺少或端口冲突时不要向其他进程提供小米凭据，原生设备继续启动。
export CAMERA_HUB_GO2RTC_ENABLED=false
if bashio::config.true 'go2rtc_enabled'; then
  if [ ! -x "${GO2RTC_BIN}" ]; then
    bashio::log.warning "Xiaomi relay is unavailable. Native media remains enabled."
  elif wget -q -T 1 -O /dev/null http://127.0.0.1:1984/api/streams; then
    bashio::log.warning "Xiaomi relay port in use. Keeping the integration disabled."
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
      bashio::log.warning "Xiaomi relay did not start. Native media remains enabled."
    fi
  fi
fi

# 仅用户选择后启动。隔离环境变量，模型目录只读，不下载模型或外发样本。
unset CAMERA_HUB_VISION_SOCKET CAMERA_HUB_CRY_SOCKET
if [ "$(bashio::config 'local_ai' 'false')" = true ]; then
  ai_dir="$(mktemp -d /run/camera-hub-ai.XXXXXX)"
  chown abc:abc "$ai_dir"
  models=/share/camera-hub/models
  worker=/opt/camera-hub/vision/worker.py
  export CAMERA_HUB_VISION_SOCKET="$ai_dir/vision.sock"
  "${RUNAS[@]}" env -i PATH="$PATH" CAMERA_HUB_VISION_MODELS="$models" \
    CAMERA_HUB_VISION_SOCKET="$CAMERA_HUB_VISION_SOCKET" python3 -B "$worker" &
  if [ -f "$models/baby_cry.onnx" ]; then
    export CAMERA_HUB_CRY_SOCKET="$ai_dir/cry.sock"
    "${RUNAS[@]}" env -i PATH="$PATH" CAMERA_HUB_VISION_MODELS="$models" \
      CAMERA_HUB_CRY_SOCKET="$CAMERA_HUB_CRY_SOCKET" python3 -B "$worker" cry &
  fi
fi

bashio::log.info "Starting camera-hub core (${SUFFIX}) on port ${HTTP_PORT}"
HTTPS_ENABLED="$(bashio::config 'https_enabled')"
if bashio::config.true 'https_enabled'; then
  tls_dir="$(mktemp -d /run/camera-hub-tls.XXXXXX)"
  cp /ssl/fullchain.pem "$tls_dir/cert.pem"
  cp /ssl/privkey.pem "$tls_dir/key.pem"
  chmod 600 "$tls_dir/"*.pem
  chown abc "$tls_dir" "$tls_dir/"*.pem
  export CAMERA_HUB_TLS_CERT="$tls_dir/cert.pem"
  export CAMERA_HUB_TLS_KEY="$tls_dir/key.pem"
fi
unset SUPERVISOR_TOKEN HASSIO_TOKEN FFREPORT
exec "${RUNAS[@]}" "${CORE_BIN}" -config "${CONF_DIR}/config.yaml" -web /opt/camera-hub/web "${PERSIST_ARGS[@]}"
