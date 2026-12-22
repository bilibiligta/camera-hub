"""Camera Hub binary reminders exposed to Home Assistant."""
from __future__ import annotations

from typing import Any

from homeassistant.components.binary_sensor import BinarySensorEntity
from homeassistant.config_entries import ConfigEntry
from homeassistant.core import HomeAssistant
from homeassistant.helpers.device_registry import DeviceInfo
from homeassistant.helpers.entity_platform import AddEntitiesCallback
from homeassistant.helpers.update_coordinator import CoordinatorEntity

from .const import DOMAIN
from .sensor import _events, _latest, _summary


async def async_setup_entry(
    hass: HomeAssistant,
    entry: ConfigEntry,
    async_add_entities: AddEntitiesCallback,
) -> None:
    runtime = hass.data[DOMAIN][entry.entry_id]
    async_add_entities([CameraHubBabyCryBinarySensor(runtime.coordinator)])


class CameraHubBabyCryBinarySensor(CoordinatorEntity, BinarySensorEntity):
    """疑似哭声只作为需要人工复核的提醒，不表示孩子安全状态。"""

    _attr_has_entity_name = True
    _attr_name = "疑似婴儿哭声"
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
        return _latest(self._matching()) is not None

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
        return attrs
