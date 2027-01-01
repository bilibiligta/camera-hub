"""Camera Hub 事件传感器：最近事件内容 / 事件总数。

安全边界（SEC）：
- 只读 /embed/events 返回的事件元数据，不接触嵌入令牌；
- 事件只用于提醒，绝不驱动云台/对讲等执行器（算法动作恒为 notify）。
"""
from __future__ import annotations

import logging
from typing import Any

from homeassistant.components.sensor import SensorEntity
from homeassistant.config_entries import ConfigEntry
from homeassistant.core import HomeAssistant, callback
from homeassistant.helpers.device_registry import DeviceInfo
from homeassistant.helpers.entity_platform import AddEntitiesCallback
from homeassistant.helpers.update_coordinator import CoordinatorEntity

from .algorithms import AlgorithmEntity, setup_algorithm_entities
from .platform_status import PlatformSensor, setup_platform_entities
from .const import ALGORITHM_STATES, DOMAIN, permits

_LOGGER = logging.getLogger(__name__)
PARALLEL_UPDATES = 0


def _events(coordinator) -> list[dict[str, Any]]:
    data = coordinator.data or {}
    events = data.get("events", [])
    return events if isinstance(events, list) else []


def _summary(event: dict[str, Any]) -> dict[str, Any]:
    """兼容多种事件字段名，输出统一摘要。

    后端 embed 事件实际字段：{device_id, type, timestamp, data}。
    没有 title/name/message，尝试从 data（dict 或字符串）里提取可读描述。
    """
    data = event.get("data")
    data_text = ""
    if isinstance(data, dict):
        data_text = str(
            data.get("message") or data.get("description") or data.get("text")
            or data.get("detail") or ""
        )
    elif isinstance(data, str):
        data_text = data
    return {
        "type": event.get("type") or event.get("event_type") or event.get("alarm_type") or "事件",
        "title": event.get("title") or event.get("name") or event.get("message") or data_text,
        "device_id": event.get("device_id") or event.get("device") or "",
        "timestamp": event.get("timestamp") or event.get("time") or event.get("created_at") or "",
    }


def _latest(events: list[dict[str, Any]]) -> dict[str, Any] | None:
    """取最新事件：优先按时间戳，缺失时取列表首项。"""
    if not events:
        return None
    try:
        return max(events, key=lambda e: str(e.get("timestamp") or e.get("time") or e.get("created_at") or ""))
    except (TypeError, ValueError):
        return events[0]


async def async_setup_entry(
    hass: HomeAssistant,
    entry: ConfigEntry,
    async_add_entities: AddEntitiesCallback,
) -> None:
    """创建事件相关传感器。"""
    runtime = hass.data[DOMAIN][entry.entry_id]
    coordinator = runtime.coordinator
    setup_platform_entities(entry, runtime.platform_status, async_add_entities, PlatformSensor)
    setup_algorithm_entities(entry, runtime.algorithms, async_add_entities, AlgorithmStatusSensor)
    added: set[str] = set()
    hub_added = False

    @callback
    def sync_sensors() -> None:
        nonlocal hub_added
        new = []
        devices = (coordinator.data or {}).get("devices", [])
        if not hub_added and (not devices or any(permits(d, "alarm", "algo") for d in devices)):
            new.extend((CameraHubLastEventSensor(coordinator), CameraHubEventCountSensor(coordinator)))
            hub_added = True
        for device in devices:
            identifier = str(device.get("id") or "")
            if identifier and identifier not in added and permits(device, "alarm", "algo"):
                new.append(CameraHubDeviceEventSensor(coordinator, entry.entry_id, identifier))
                added.add(identifier)
        if new:
            async_add_entities(new)

    sync_sensors()
    entry.async_on_unload(coordinator.async_add_listener(sync_sensors))


class AlgorithmStatusSensor(AlgorithmEntity, SensorEntity):
    """Execution status is independent of the selected configuration and alarm activity."""

    suffix = "运行状态"
    role = "algorithm_status"
    _attr_icon = "mdi:chart-timeline-variant"

    @property
    def native_value(self):
        return ALGORITHM_STATES.get(self.row.get("status"))

    @property
    def extra_state_attributes(self):
        return {**super().extra_state_attributes, "status_code": self.row.get("status")}


class CameraHubDeviceEventSensor(CoordinatorEntity, SensorEntity):
    """按设备提供最近的告警，不把其他摄像头的事件放入属性。"""

    _attr_has_entity_name = True
    _attr_name = "最近告警"
    _attr_icon = "mdi:bell-alert"

    def __init__(self, coordinator, entry_id: str, identifier: str) -> None:
        super().__init__(coordinator)
        self._identifier = identifier
        self._attr_unique_id = f"{DOMAIN}_{entry_id}_last_event_{identifier}"
        self._attr_device_info = DeviceInfo(identifiers={(DOMAIN, identifier)})

    @property
    def available(self) -> bool:
        data = self.coordinator.data or {}
        return super().available and data.get("events_available", True) and any(
            str(device.get("id")) == self._identifier and permits(device, "alarm", "algo")
            for device in data.get("devices", [])
        )

    def _matching(self) -> list[dict[str, Any]]:
        return [e for e in _events(self.coordinator) if e.get("device_id") == self._identifier]

    @property
    def native_value(self) -> str | None:
        event = _latest(self._matching())
        return _summary(event)["type"] if event else None

    @property
    def extra_state_attributes(self) -> dict[str, Any]:
        events = self._matching()
        latest = _latest(events)
        return {
            "camera_hub_kind": "device_last_event",
            "device_id": self._identifier,
            "event_count": len(events),
            "last_event": _summary(latest) if latest else {},
        }


class _BaseEventSensor(CoordinatorEntity, SensorEntity):
    _attr_has_entity_name = True
    _kind = ""  # 供 Lovelace 卡片稳定识别，不依赖中文 entity_id 的 slug

    @property
    def available(self) -> bool:
        return super().available and (self.coordinator.data or {}).get("events_available", True)

    def __init__(self, coordinator) -> None:
        super().__init__(coordinator)
        self._attr_device_info = DeviceInfo(
            identifiers={(DOMAIN, "hub")},
            name="Camera Hub",
            manufacturer="Camera Hub",
        )

    @property
    def extra_state_attributes(self) -> dict[str, Any]:
        """稳定标识：camera_hub_kind + device_id=hub。"""
        return {"camera_hub_kind": self._kind, "device_id": "hub"}


class CameraHubLastEventSensor(_BaseEventSensor):
    """最近一次事件的类型（state）与详情（attributes）。"""

    _attr_name = "最近事件"
    _attr_icon = "mdi:bell-alert"
    _kind = "last_event"

    def __init__(self, coordinator) -> None:
        super().__init__(coordinator)
        self._attr_unique_id = f"{DOMAIN}_last_event"

    @property
    def native_value(self) -> str | None:
        latest = _latest(_events(self.coordinator))
        return _summary(latest)["type"] if latest else None

    @property
    def extra_state_attributes(self) -> dict[str, Any]:
        attrs = super().extra_state_attributes
        events = _events(self.coordinator)
        latest = _latest(events)
        attrs["event_count"] = len(events)
        if latest:
            attrs["last_event"] = _summary(latest)
            attrs["recent_events"] = [_summary(e) for e in reversed(events[-10:])]
        return attrs


class CameraHubEventCountSensor(_BaseEventSensor):
    """当前事件总数（轮询窗口内的条数）。"""

    _attr_name = "事件总数"
    _attr_icon = "mdi:counter"
    _attr_native_unit_of_measurement = "条"
    _kind = "event_count"

    def __init__(self, coordinator) -> None:
        super().__init__(coordinator)
        self._attr_unique_id = f"{DOMAIN}_event_count"

    @property
    def native_value(self) -> int:
        return len(_events(self.coordinator))
