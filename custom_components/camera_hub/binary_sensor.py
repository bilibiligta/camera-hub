"""Camera Hub binary reminders exposed to Home Assistant."""
from __future__ import annotations

from datetime import datetime
from typing import Any

from homeassistant.components.binary_sensor import BinarySensorEntity
from homeassistant.config_entries import ConfigEntry
from homeassistant.core import HomeAssistant
from homeassistant.helpers.device_registry import DeviceInfo
from homeassistant.helpers.entity_platform import AddEntitiesCallback
from homeassistant.helpers.update_coordinator import CoordinatorEntity

from .const import DOMAIN, permits
from .platform_status import PlatformBinarySensor, setup_platform_entities
from .sensor import _events, _latest, _summary

_NATIVE_ALERTS = {
    "motion": ("移动侦测", "mdi:motion-sensor"),
    "human": ("人形侦测", "mdi:account-alert"),
    "sound": ("声音侦测", "mdi:volume-high"),
    "area_intrusion": ("区域入侵", "mdi:shield-alert"),
    "video_tamper": ("视频遮挡", "mdi:camera-off"),
    "face_recognized": ("人脸识别", "mdi:face-recognition"),
    "baby_face_covered": ("疑似婴儿面部遮挡", "mdi:alert-circle-outline"),
    "baby_cry": ("疑似婴儿啼哭", "mdi:baby-face-outline"),
    "line_cross": ("越线侦测", "mdi:vector-line"),
}


def _triggered(coordinator, events):
    """Only signal a trigger from the latest scan, never from retained history."""
    data = coordinator.data or {}
    start, end = data.get("event_window_start"), data.get("event_window_end")
    if not start or not end:
        return False
    for event in events:
        stamp = event.get("timestamp") or event.get("time") or event.get("created_at")
        if isinstance(stamp, str):
            try:
                if start < datetime.fromisoformat(stamp.replace("Z", "+00:00")) <= end:
                    return True
            except (ValueError, TypeError):
                continue
    return False


async def async_setup_entry(
    hass: HomeAssistant,
    entry: ConfigEntry,
    async_add_entities: AddEntitiesCallback,
) -> None:
    runtime = hass.data[DOMAIN][entry.entry_id]
    coordinator = runtime.coordinator
    setup_platform_entities(entry, runtime.platform_status, async_add_entities, PlatformBinarySensor)
    hub_added = False
    added: set[tuple[str, str]] = set()

    def sync_entities() -> None:
        nonlocal hub_added
        entities = []
        devices = (coordinator.data or {}).get("devices", [])
        if not hub_added and (not devices or any(permits(d, "alarm", "algo") for d in devices)):
            entities.append(CameraHubBabyCryBinarySensor(coordinator))
            hub_added = True
        for device in devices:
            device_id = str(device.get("id") or "")
            if not permits(device, "alarm", "algo"):
                continue
            for kind in _NATIVE_ALERTS:
                key = (device_id, kind)
                if device_id and key not in added:
                    added.add(key)
                    entities.append(CameraHubDeviceAlertBinarySensor(coordinator, entry.entry_id, device_id, kind))
        if entities:
            async_add_entities(entities)

    sync_entities()
    entry.async_on_unload(coordinator.async_add_listener(sync_entities))


class CameraHubDeviceAlertBinarySensor(CoordinatorEntity, BinarySensorEntity):
    """Expose normalized native/device alerts as per-camera binary sensors."""

    _attr_has_entity_name = True

    def __init__(self, coordinator, entry_id: str, device_id: str, kind: str) -> None:
        super().__init__(coordinator)
        self._device_id, self._kind = device_id, kind
        label, icon = _NATIVE_ALERTS[kind]
        self._attr_name, self._attr_icon = label + "告警触发", icon
        self._attr_unique_id = f"{DOMAIN}_{entry_id}_{kind}_{device_id}"
        self._attr_device_info = DeviceInfo(identifiers={(DOMAIN, device_id)})

    @property
    def available(self) -> bool:
        data = self.coordinator.data or {}
        return super().available and data.get("events_available", True) and any(
            str(d.get("id")) == self._device_id and permits(d, "alarm", "algo")
            for d in data.get("devices", [])
        )

    def _matching(self) -> list[dict[str, Any]]:
        return [e for e in _events(self.coordinator)
                if str(e.get("device_id")) == self._device_id
                and str(e.get("type") or e.get("event_type")) == self._kind]

    @property
    def is_on(self) -> bool:
        return _triggered(self.coordinator, self._matching())

    @property
    def extra_state_attributes(self) -> dict[str, Any]:
        events = self._matching()
        latest = _latest(events)
        return {"camera_hub_kind": "native_alert", "alert_type": self._kind,
                "device_id": self._device_id, "event_count": len(events),
                "last_event": _summary(latest) if latest else {}}


class CameraHubBabyCryBinarySensor(CoordinatorEntity, BinarySensorEntity):
    """疑似哭声只作为需要人工复核的提醒，不表示孩子安全状态。"""

    _attr_has_entity_name = True
    _attr_name = "疑似婴儿哭声告警触发"
    _attr_icon = "mdi:baby-face-outline"

    def __init__(self, coordinator) -> None:
        super().__init__(coordinator)
        self._attr_unique_id = f"{DOMAIN}_baby_cry"
        self._attr_device_info = DeviceInfo(
            identifiers={(DOMAIN, "hub")}, name="Camera Hub", manufacturer="Camera Hub"
        )

    def _matching(self) -> list[dict[str, Any]]:
        return [event for event in _events(self.coordinator)
                if str(event.get("type") or event.get("event_type")) == "baby_cry"]

    @property
    def available(self) -> bool:
        data = self.coordinator.data or {}
        return super().available and data.get("events_available", True)

    @property
    def is_on(self) -> bool:
        return _triggered(self.coordinator, self._matching())

    @property
    def extra_state_attributes(self) -> dict[str, Any]:
        events = self._matching()
        latest = _latest(events)
        attrs: dict[str, Any] = {
            "camera_hub_kind": "baby_cry",
            "device_id": "hub",
            "event_count": len(events),
            "disclaimer": "仅为辅助提醒，请人工查看确认，不可作为安全保证",
        }
        if latest:
            attrs["last_event"] = _summary(latest)
            data = latest.get("data")
            if isinstance(data, dict) and data.get("source"):
                attrs["source"] = data["source"]
            if isinstance(data, dict) and data.get("source") == "local-model" and data.get("detector") == "local-cry":
                score = data.get("score")
                if isinstance(score, (int, float)) and not isinstance(score, bool) and 0.0 <= score <= 1.0:
                    attrs["confidence"] = float(score)
        return attrs
