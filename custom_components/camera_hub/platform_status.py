"""Read-only Camera Hub metrics. One scoped, redacted snapshot per config entry."""
from __future__ import annotations

from datetime import timedelta
import logging
import math

from homeassistant.components.binary_sensor import BinarySensorDeviceClass, BinarySensorEntity
from homeassistant.components.sensor import SensorDeviceClass, SensorEntity, SensorStateClass
from homeassistant.core import callback
from homeassistant.helpers.device_registry import DeviceInfo
from homeassistant.helpers.update_coordinator import CoordinatorEntity, DataUpdateCoordinator, UpdateFailed

from .api import CameraHubApiError, CameraHubStatusUnsupported
from .const import DOMAIN, granted_features

_LOGGER = logging.getLogger(__name__)

_FLAGS = {
    "safety_stopped": "安全停用中",
    "ptz_enabled": "云台控制已启用",
    "talk_enabled": "对讲已启用",
    "audio_enabled": "音频已启用",
    "record_enabled": "录像已启用",
    "automation_enabled": "自动化已启用",
    "analysis_enabled": "平台分析已启用",
    "transcode_enabled": "转码已启用",
    "gb_enabled": "国标服务已启用",
    "gb_running": "国标服务运行中",
    "vision_configured": "本地视觉服务已配置",
    "human_ready": "人形检测就绪",
    "face_ready": "人脸身份匹配就绪",
    "cry_ready": "婴儿啼哭检测就绪",
    "cover_ready": "婴儿面部遮挡检测就绪",
}

# Labels and units are defined locally. Never forward arbitrary fields, labels or errors.
_METRICS = {
    "cameras_enabled": ("已启用摄像头", "台"),
    "stream_ready": ("媒体流已就绪摄像头", "台"),
    "media_inputs": ("媒体输入", "路"),
    "media_readers": ("媒体读取连接", "个"),
    "gb_cameras": ("国标摄像头", "台"),
    "onvif_cameras": ("ONVIF 摄像头", "台"),
    "rtsp_cameras": ("RTSP 摄像头", "台"),
    "xm_cameras": ("雄迈摄像头", "台"),
    "xiaomi_cameras": ("小米摄像头", "台"),
    "recording": ("正在录像", "路"),
    "record_starting": ("录像启动中", "路"),
    "recording_errors": ("录像异常", "路"),
    "buffering": ("录像预缓存", "路"),
    "event_pending": ("事件录像等待中", "路"),
    "record_audio_warnings": ("录像音频警告", "路"),
    "record_days": ("录像保留天数", "d"),
    "record_quota_gib": ("录像容量配额", "GiB"),
    "transcode_active": ("当前转码占用", "路"),
    "transcode_limit": ("转码并发上限（0 为不限）", "路"),
    "algorithms_selected": ("已选择算法", "项"),
    "algorithms_running": ("本地检测中算法", "项"),
    "algorithms_native": ("原生告警覆盖算法", "项"),
    "algorithms_unavailable": ("模型未就绪算法", "项"),
    "algorithms_scheduled": ("待取样算法", "项"),
    "algorithms_paused": ("已暂停算法", "项"),
    "subscriptions_ok": ("成功订阅", "项"),
    "subscription_errors": ("异常订阅", "项"),
    "recent_events": ("最近事件缓存", "条"),
    "uptime_seconds": ("核心运行时长", "s"),
    "memory_mib": ("核心 Go 堆对象占用", "MiB"),
    "goroutines": ("核心协程数", "个"),
    "disk_total_gib": ("录像盘总容量", "GiB"),
    "disk_free_gib": ("录像盘可用容量", "GiB"),
    "disk_used_percent": ("录像盘已用比例", "%"),
    "host_load_1m": ("主机 1 分钟平均负载", None),
}
_DECIMALS = {"memory_mib", "disk_total_gib", "disk_free_gib", "disk_used_percent", "host_load_1m"}
_AI_STATES = {
    "checking": "检查环境中",
    "installing": "安装依赖中",
    "retrying": "等待重试",
    "starting": "正在启动",
    "ready": "服务已就绪",
    "dependency_failed": "依赖安装失败",
    "permission_failed": "权限检查失败",
    "worker_failed": "工作进程启动失败",
    "cry_failed": "啼哭检测进程启动失败",
    "disabled": "未启用",
    "unknown": "状态不明",
}


def _clean(payload):
    """Missing, malformed or unexpected fields must not turn into false/zero values."""
    result = {}
    for key in _FLAGS:
        value = payload.get(key)
        if isinstance(value, bool):
            result[key] = value
    for key in _METRICS:
        value = payload.get(key)
        if type(value) is int or (key in _DECIMALS and type(value) is float and math.isfinite(value)):
            if 0 <= value <= (100 if key == "disk_used_percent" else 2**63 - 1):
                result[key] = value
    state = payload.get("ai_startup")
    if isinstance(state, str) and state in _AI_STATES:
        result["ai_startup"] = state
    return result


def _local_summary(runtime):
    """Count fields already returned to this entry. Never query host metrics here."""
    main = runtime.coordinator
    if not main.last_update_success:
        return None
    devices = [d for d in (main.data or {}).get("devices", [])
               if {"live", "analysis_control"}.issubset(granted_features(d) or [])]
    if not devices or not all(type(d.get("enabled")) is bool for d in devices):
        return None
    active = [d for d in devices if d["enabled"]]
    values = {"cameras_enabled": len(active)}
    if all(isinstance(d.get("protocol"), str) for d in active):
        for protocol in ("gb28181", "onvif", "xm", "rtsp", "xiaomi"):
            key = "gb" if protocol == "gb28181" else protocol
            values[key + "_cameras"] = sum(d["protocol"] == protocol for d in active)
    if all(type(d.get("stream_ready")) is bool for d in active):
        values["stream_ready"] = sum(d["stream_ready"] for d in active)
    for key in ("media_inputs", "media_readers"):
        if all(type(d.get(key)) is int and d[key] >= 0 for d in active):
            values[key] = sum(d[key] for d in active)
    alg = getattr(runtime, "algorithms", None)
    allowed = [d["id"] for d in active if "analysis_control" in d["granted_features"]]
    if (allowed and alg and alg.last_update_success and alg.data
            and all(alg.data.get(key) for key in allowed)):
        rows = [row for key in allowed for row in alg.data[key].values()]
        values["algorithms_selected"] = sum(row["enabled"] for row in rows)
        for state in ("running", "native", "unavailable", "scheduled", "paused"):
            values["algorithms_" + state] = sum(row["status"] == state for row in rows)
    return _clean(values)


class PlatformStatusCoordinator(DataUpdateCoordinator):
    def __init__(self, hass, entry, runtime):
        super().__init__(
            hass, _LOGGER, config_entry=entry, name=f"{DOMAIN}_platform_status",
            update_interval=timedelta(seconds=30), always_update=False,
        )
        self.runtime = runtime
        self._unsupported_snapshot = None

    def permitted(self):
        main = self.runtime.coordinator
        return main.last_update_success and any(
            "status" in (granted_features(device) or [])
            for device in (main.data or {}).get("devices", [])
        )

    local_keys = frozenset()

    def _summary(self):
        result = _local_summary(self.runtime)
        self.local_keys = frozenset(result or {})
        return result

    @callback
    def access_changed(self):
        # Invalidate immediately on device refresh, including a failed scope check.
        if not self.permitted():
            self.async_set_updated_data(self._summary())

    async def _async_update_data(self):
        snapshot = self.runtime.coordinator.data
        if not self.permitted():
            return self._summary()
        self.local_keys = frozenset()
        if self._unsupported_snapshot is snapshot:
            return None
        try:
            payload = await self.runtime.api.async_get_platform_status()
        except CameraHubStatusUnsupported:
            self._unsupported_snapshot = snapshot
            return None
        except CameraHubApiError as err:
            raise UpdateFailed("无法读取平台状态") from err
        self._unsupported_snapshot = None
        return _clean(payload) if self.permitted() else None


def setup_platform_entities(entry, coordinator, add_entities, entity_type):
    if coordinator is None:
        return
    added = set()

    @callback
    def sync():
        if not coordinator.last_update_success or coordinator.data is None:
            return
        full = coordinator.permitted()
        keys = [k for k in entity_type.keys if k not in added and (full or k in coordinator.data)]
        if keys:
            added.update(keys)
            add_entities([entity_type(coordinator, entry.entry_id, key) for key in keys])

    sync()
    entry.async_on_unload(coordinator.async_add_listener(sync))
    # Use the same snapshot as the individual algorithm entities.
    algorithms = getattr(coordinator.runtime, "algorithms", None)
    if entity_type is PlatformSensor and algorithms is not None:
        entry.async_on_unload(algorithms.async_add_listener(coordinator.access_changed))


class _PlatformEntity(CoordinatorEntity):
    _attr_has_entity_name = True

    def __init__(self, coordinator, entry_id, key):
        super().__init__(coordinator)
        self.key = key
        self._attr_unique_id = f"{DOMAIN}_{entry_id}_platform_{key}"
        self._attr_device_info = DeviceInfo(
            identifiers={(DOMAIN, "hub")}, name="Camera Hub", manufacturer="Camera Hub",
        )

    @property
    def available(self):
        if not super().available or self.key not in (self.coordinator.data or {}):
            return False
        return self.coordinator.permitted() or (
            self.coordinator.runtime.coordinator.last_update_success
            and self.key in self.coordinator.local_keys
        )

    @property
    def value(self):
        return self.coordinator.data[self.key] if self.available else None

    @property
    def extra_state_attributes(self):
        attrs = {"camera_hub_kind": "platform_status", "metric": self.key}
        if self.key == "ai_startup" and self.available:
            attrs["status_code"] = self.value
        return attrs


class PlatformBinarySensor(_PlatformEntity, BinarySensorEntity):
    keys = tuple(_FLAGS)

    def __init__(self, coordinator, entry_id, key):
        super().__init__(coordinator, entry_id, key)
        self._attr_name = _FLAGS[key]
        if key == "safety_stopped":
            self._attr_device_class = BinarySensorDeviceClass.PROBLEM
        elif key == "gb_running":
            self._attr_device_class = BinarySensorDeviceClass.RUNNING

    @property
    def is_on(self):
        return self.value


class PlatformSensor(_PlatformEntity, SensorEntity):
    keys = (*_METRICS, "ai_startup")

    def __init__(self, coordinator, entry_id, key):
        super().__init__(coordinator, entry_id, key)
        if key == "ai_startup":
            self._attr_name = "本地 AI 启动状态"
            self._attr_device_class = SensorDeviceClass.ENUM
            self._attr_options = list(_AI_STATES.values())
            return
        self._attr_name, unit = _METRICS[key]
        self._attr_native_unit_of_measurement = unit
        self._attr_state_class = SensorStateClass.MEASUREMENT
        if unit in ("GiB", "MiB"):
            self._attr_device_class = SensorDeviceClass.DATA_SIZE
        elif unit in ("d", "s"):
            self._attr_device_class = SensorDeviceClass.DURATION

    @property
    def native_value(self):
        if self.key == "ai_startup":
            return _AI_STATES.get(self.value)
        return self.value
