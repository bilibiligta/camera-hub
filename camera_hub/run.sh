#!/command/with-contenv bashio
# camera-hub HAOS 加载项启动脚本
# 约定：从 /data/options.json 读取配置（bashio），以非 root 用户 abc 运行二进制。
# 不修改 Home Assistant 现有配置，不触碰 Supervisor。

set -euo pipefail

# ---------------- 读取加载项配置 ----------------
MQTT_HOST="$(bashio::config 'mqtt_host')"
MQTT_PORT="$(bashio::config 'mqtt_port')"
MQTT_USER="$(bashio::config 'mqtt_user')"
MQTT_PASS="$(bashio::config 'mqtt_password')"
TOPIC_PREFIX="$(bashio::config 'topic_prefix')"
XIAOMI_ACCOUNT="$(bashio::config 'xiaomi_account')"
XIAOMI_PASSWORD="$(bashio::config 'xiaomi_password')"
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
export CAMERA_HUB_MQTT_HOST="${MQTT_HOST}"
export CAMERA_HUB_MQTT_PORT="${MQTT_PORT}"
export CAMERA_HUB_MQTT_USER="${MQTT_USER}"
export CAMERA_HUB_MQTT_PASS="${MQTT_PASS}"
export CAMERA_HUB_TOPIC_PREFIX="${TOPIC_PREFIX}"
export CAMERA_HUB_XIAOMI_ACCOUNT="${XIAOMI_ACCOUNT}"
export CAMERA_HUB_XIAOMI_PASSWORD="${XIAOMI_PASSWORD}"
# 核心录像根路径只认一个本地路径：recording_path（部署层负责把 NAS 挂到该路径）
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
PERSIST_ARGS="-user-file ${CONF_DIR}/auth_users.json -devices-file ${CONF_DIR}/devices.json -settings-file ${CONF_DIR}/settings.json"

# ---------------- 非 root 执行 ----------------
# 新版 base 镜像（3.24）：无 su-exec、无 gosu；setpriv 是 BusyBox 版不支持 --reuid。
# 可行方案：s6-setuidgid + 用户名 abc（Dockerfile 构建时已创建，UID/GID 1000）。
# 对 /share 上的 NAS 挂载点执行 chown 可能被拒绝，失败时忽略，由 NAS 端保证 UID 1000 可写。
chown -R abc:abc "${CONF_DIR}" "${RECORD_PATH}" "${RECORDING_PATH}" 2>/dev/null || true
if command -v s6-setuidgid >/dev/null 2>&1 && id abc >/dev/null 2>&1; then
  RUNAS="s6-setuidgid abc"
elif command -v gosu >/dev/null 2>&1 && id abc >/dev/null 2>&1; then
  RUNAS="gosu abc"
else
  bashio::log.warning "No working privilege-drop tool/user; running as root (fallback)"
  RUNAS=""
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

# go2rtc 按需后台启动
if bashio::config.true 'go2rtc_enabled'; then
  if [ -x "${GO2RTC_BIN}" ]; then
    bashio::log.info "Starting go2rtc (${SUFFIX})"
    ${RUNAS} "${GO2RTC_BIN}" -c "${CONF_DIR}/go2rtc.yaml" &
  else
    bashio::log.warning "go2rtc binary not found; streaming relay disabled"
  fi
fi

bashio::log.info "Starting camera-hub core (${SUFFIX}) on port ${HTTP_PORT}"
# shellcheck disable=SC2086
exec ${RUNAS} "${CORE_BIN}" -config "${CONF_DIR}/config.yaml" -web /opt/camera-hub/web ${PERSIST_ARGS}
