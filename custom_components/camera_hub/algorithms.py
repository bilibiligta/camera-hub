"""Share one read of device algorithm configuration and execution status per hub."""

from __future__ import annotations

import asyncio
from datetime import timedelta
import logging

from homeassistant.core import callback
from homeassistant.exceptions import HomeAssistantError
from homeassistant.helpers.device_registry import DeviceInfo
from homeassistant.helpers.update_coordinator import CoordinatorEntity, DataUpdateCoordinator, UpdateFailed

from .api import CameraHubAlgorithmsUnsupported, CameraHubApiError
from .const import ALGORITHM_LABELS, DOMAIN, granted_features

_LOGGER = logging.getLogger(__name__)


class AlgorithmCoordinator(DataUpdateCoordinator):
    """Only poll a server advertising analysis control, never once per entity."""

    def __init__(self, hass, entry, runtime):
        super().__init__(
            hass, _LOGGER, config_entry=entry, name=f"{DOMAIN}_algorithms",
            update_interval=timedelta(seconds=15), always_update=False,
        )
        self.runtime = runtime
        self._lock = asyncio.Lock()
        self._unsupported_snapshot = None

    def permitted(self):
        main = self.runtime.coordinator
        if not main.last_update_success:
            return set()
        return {
            d["id"] for d in (main.data or {}).get("devices", [])
            if d.get("id") and "analysis_control" in (granted_features(d) or [])
        }

    async def _async_update_data(self):
        async with self._lock:
            snapshot = self.runtime.coordinator.data
            if self._unsupported_snapshot is snapshot or not self.permitted():
                return {}
            try:
                states = await self.runtime.api.async_get_algorithms()
            except CameraHubAlgorithmsUnsupported:
                # Retry after normal device discovery, including upgrades in place.
                self._unsupported_snapshot = snapshot
                return {}
            except CameraHubApiError as err:
                raise UpdateFailed("无法读取算法状态") from err
            allowed = self.permitted()
            return {key: state for key, state in states.items() if key in allowed}

    async def async_set(self, key, kind, enabled):
        async with self._lock:
            if (not self.last_update_success or key not in self.permitted()
                    or kind not in (self.data or {}).get(key, {})):
                raise HomeAssistantError("该设备算法未授权或暂不可用")
            try:
                confirmed = await self.runtime.api.async_set_algorithm(key, kind, enabled)
            except CameraHubApiError as err:
                raise HomeAssistantError("无法更新该算法，请检查授权和平台设置") from err
            if key not in self.permitted():
                raise HomeAssistantError("设备已不可用")
            # Publish only the validated server response. Never rebuild the full target list.
            self.async_set_updated_data({
                **self.data, key: {**self.data[key], kind: confirmed},
            })


def setup_algorithm_entities(entry, coordinator, add_entities, entity_type):
    if coordinator is None:
        return
    added = set()

    @callback
    def sync():
        if not coordinator.last_update_success:
            return
        entities = []
        for key, items in (coordinator.data or {}).items():
            for kind in items:
                if (key, kind) not in added:
                    entities.append(entity_type(coordinator, entry.entry_id, key, kind))
                    added.add((key, kind))
        if entities:
            add_entities(entities)

    sync()
    entry.async_on_unload(coordinator.async_add_listener(sync))


class AlgorithmEntity(CoordinatorEntity):
    _attr_has_entity_name = True

    def __init__(self, coordinator, entry_id, key, kind):
        super().__init__(coordinator)
        self.key, self.kind = key, kind
        self._attr_name = ALGORITHM_LABELS[kind] + self.suffix
        self._attr_unique_id = f"{DOMAIN}_{entry_id}_{self.role}_{kind}_{key}"
        self._attr_device_info = DeviceInfo(identifiers={(DOMAIN, key)})

    @property
    def row(self):
        return (self.coordinator.data or {}).get(self.key, {}).get(self.kind, {})

    @property
    def available(self):
        return super().available and bool(self.row) and self.key in self.coordinator.permitted()

    @property
    def extra_state_attributes(self):
        return {"camera_hub_kind": self.role, "device_id": self.key, "algorithm": self.kind}
