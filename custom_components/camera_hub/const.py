"""Camera Hub 集成常量定义。

安全边界（SEC）：
- 嵌入令牌（embed token）只在本集成 Python 侧持有，最终存入 HA 的 config entry，
  绝不写入实体属性、状态、日志或事件总线。
- 前端 Lovelace 卡片通过 HA 的服务、实体和 WebSocket 交互，不接触嵌入令牌。
- 云台 / 对讲为按压式执行器，方向走白名单、时长有硬上限，禁止自动化与算法事件驱动。
"""
from __future__ import annotations

from urllib.parse import quote

# 集成域名（与目录名、manifest.json 的 domain 一致）
DOMAIN = "camera_hub"

_FEATURES = frozenset(("live", "talk", "ptz", "record", "alarm", "algo",
                       "analysis_control", "record_control", "status"))


def granted_features(device):
    """None is a legacy response. An explicit malformed grant never enables access."""
    if "granted_features" not in device:
        return None
    values = device["granted_features"]
    if not isinstance(values, list) or not all(isinstance(v, str) and v in _FEATURES for v in values):
        return []
    return list(dict.fromkeys(values))


def permits(device, *features):
    grants = granted_features(device)
    return grants is None or any(feature in grants for feature in features)


def device_permits(coordinator, device_id, feature):
    return any(str(d.get("id")) == str(device_id) and permits(d, feature)
               for d in (coordinator.data or {}).get("devices", []))

# 需要转发的平台
PLATFORMS: list[str] = ["camera", "sensor", "binary_sensor", "button", "switch"]

# ---------- config entry 键 ----------
CONF_BASE_URL = "base_url"            # camera-hub 根地址，如 http://10.0.0.5:8020
CONF_TOKEN = "token"                  # 嵌入令牌：仅存 config entry，不回显、不广播
CONF_SCAN_INTERVAL = "scan_interval"  # 轮询间隔（分钟），存 options

# ---------- 默认值与限制 ----------
DEFAULT_SCAN_INTERVAL_MINUTES = 10
DEFAULT_TIMEOUT = 10                  # 单次 HTTP 超时（秒）
STREAM_PROFILES = ("main", "sub")
MAX_SDP_BYTES = 512 * 1024
MAX_SNAPSHOT_BYTES = 1 << 20
DEFAULT_PTZ_DURATION_MS = 300         # 云台按压默认时长
MIN_PTZ_DURATION_MS = 50
MAX_PTZ_DURATION_MS = 2000            # 云台按压硬上限（服务端亦会二次校验）

# ---------- 受限嵌入接口（backend: /api/v1/embed/）----------
API_PREFIX = "/api/v1/embed"
ENDPOINT_DEVICES = f"{API_PREFIX}/devices"   # GET 设备列表
ENDPOINT_STATUS = f"{API_PREFIX}/status"
ENDPOINT_ALGORITHMS = f"{API_PREFIX}/algorithms"
ALGORITHM_LABELS = {
    "local-motion": "移动侦测",
    "local-sound": "声音侦测",
    "local-human": "人形侦测",
    "local-face": "人脸识别",
    "local-baby-cover": "疑似婴儿面部遮挡",
    "local-cry": "疑似婴儿啼哭",
}
ALGORITHM_STATES = {
    "disabled": "未选择",
    "paused": "已暂停",
    "stopped": "全局停止",
    "native": "原生告警覆盖",
    "unavailable": "模型未就绪",
    "scheduled": "已调度待取样",
    "running": "本地检测中",
    "idle": "未调度",
}
ENDPOINT_EVENTS = f"{API_PREFIX}/events"     # GET 事件列表


def _dev(device_id: str) -> str:
    """把设备 ID 逐段编码，避免路径注入。"""
    return quote(str(device_id), safe="")


def endpoint_snapshot(device_id: str) -> str:
    """GET 设备静态图。"""
    return f"{ENDPOINT_DEVICES}/{_dev(device_id)}/snapshot"


def endpoint_webrtc(device_id: str, recording: str = "") -> str:
    """POST 实时或录像的 SDP offer。"""
    base = f"{ENDPOINT_DEVICES}/{_dev(device_id)}"
    if recording:
        base += "/recordings/" + quote(recording, safe="")
    return base + "/webrtc"


def endpoint_stream(device_id: str) -> str:
    """GET 设备流地址：返回 {url, profile}。"""
    return f"{API_PREFIX}/devices/{_dev(device_id)}/stream"


def endpoint_algorithm(device_id: str, kind: str) -> str:
    return f"{ENDPOINT_DEVICES}/{_dev(device_id)}/algorithms/{kind}"


def endpoint_ptz(device_id: str) -> str:
    """POST 云台按压：{direction, duration_ms}。"""
    return f"{API_PREFIX}/devices/{_dev(device_id)}/ptz"


def endpoint_talk(device_id: str) -> str:
    """POST 对讲：{on}。"""
    return f"{API_PREFIX}/devices/{_dev(device_id)}/talk"


def endpoint_recordings(device_id: str) -> str:
    """GET 设备录像列表。"""
    return f"{API_PREFIX}/devices/{_dev(device_id)}/recordings"


def endpoint_play(device_id: str, name: str) -> str:
    """GET 录像回放地址：后端用 embed token 换取可播放 url 返回。

    name 可能含子目录（如 2026/01/a.mp4），按 '/' 分段编码以保留路径分隔符，
    与前端做法一致；否则整段编码会让后端判定文件名非法（400）。
    """
    segments = "/".join(quote(seg, safe="") for seg in str(name).split("/"))
    return f"{API_PREFIX}/devices/{_dev(device_id)}/recordings/{segments}/play"


# ---------- 服务与属性 ----------
SERVICE_PTZ = "ptz"
SERVICE_TALK = "talk"
SERVICE_PLAY_RECORDINGS = "play_recordings"

ATTR_DEVICE_ID = "device_id"
ATTR_DIRECTION = "direction"
ATTR_DURATION_MS = "duration_ms"
ATTR_ON = "on"
ATTR_RECORDING_ID = "recording_id"

# 云台方向白名单：杜绝任意指令透传
PTZ_DIRECTIONS = ("up", "down", "left", "right", "zoom_in", "zoom_out", "stop")

# 录像通知只含设备和录像元数据。
EVENT_RECORDINGS_UPDATED = f"{DOMAIN}_recordings_updated"
