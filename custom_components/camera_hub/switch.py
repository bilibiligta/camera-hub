"""Device-scoped switches, enabled only with explicit control grants."""
from datetime import timedelta

from homeassistant.components.switch import SwitchEntity
from homeassistant.exceptions import HomeAssistantError
from homeassistant.helpers.device_registry import DeviceInfo

from .algorithms import AlgorithmEntity, setup_algorithm_entities
from .api import CameraHubApiError
from .const import DOMAIN, device_permits, permits

SCAN_INTERVAL = timedelta(seconds=30)


async def async_setup_entry(hass, entry, async_add_entities):
    runtime = entry.runtime_data
    setup_algorithm_entities(entry, runtime.algorithms, async_add_entities, AlgorithmSwitch)
    known = set()

    def sync():
        entities = []
        for device in (runtime.coordinator.data or {}).get("devices", []):
            key = device.get("id")
            if not key:
                continue
            for kind, label in (("analysis_control", "平台分析"), ("record_control", "手动录像")):
                if (key, kind) in known or not permits(device, kind):
                    continue
                caps = device.get("capabilities") or {}
                if kind == "record_control" and not (caps.get("record") if isinstance(caps, dict)
                                                      else isinstance(caps, list) and "record" in caps):
                    continue
                known.add((key, kind))
                entities.append(HubSwitch(runtime, device, kind, label))
        if entities:
            async_add_entities(entities, True)

    sync()
    entry.async_on_unload(runtime.coordinator.async_add_listener(sync))


class AlgorithmSwitch(AlgorithmEntity, SwitchEntity):
    """Show the configured selection even when paused, offline or delegated to the camera."""

    suffix = "算法开关"
    role = "algorithm_switch"

    @property
    def is_on(self):
        return self.row.get("enabled")

    async def async_turn_on(self, **kwargs):
        await self.coordinator.async_set(self.key, self.kind, True)

    async def async_turn_off(self, **kwargs):
        await self.coordinator.async_set(self.key, self.kind, False)


class HubSwitch(SwitchEntity):
    _attr_has_entity_name = True

    def __init__(self, runtime, device, kind, label):
        self.api = runtime.api
        self.algorithms = runtime.algorithms
        self.coordinator = runtime.coordinator
        self.key = device["id"]
        self.kind = kind
        self._attr_name = label
        self._attr_unique_id = f"{DOMAIN}_{kind}_{self.key}"
        self._attr_device_info = DeviceInfo(identifiers={(DOMAIN, self.key)})
        self._attr_extra_state_attributes = {"device_id": self.key, "camera_hub_kind": kind}

    async def _sync(self, enabled=None):
        if not device_permits(self.coordinator, self.key, self.kind):
            self._attr_available = False
            if enabled is not None:
                raise HomeAssistantError("当前设备未授权此操作")
            return
        try:
            self._attr_is_on = await self.api.async_control(self.key, self.kind, enabled)
            self._attr_available = device_permits(self.coordinator, self.key, self.kind)
            if enabled is not None and self.kind == "analysis_control" and self.algorithms:
                await self.algorithms.async_refresh()
        except CameraHubApiError as exc:
            self._attr_available = False
            if enabled is not None:
                raise HomeAssistantError("请检查授权、设备能力与平台总开关") from exc

    async def async_update(self):
        await self._sync()

    async def async_turn_on(self, **kwargs):
        await self._sync(True)

    async def async_turn_off(self, **kwargs):
        await self._sync(False)
