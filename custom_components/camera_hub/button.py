"""Camera Hub 按压式按钮：对讲（开始/结束）+ 云台方向。

安全边界（SEC）：
- 全部是瞬时按压动作（button.press），没有可保持的开关状态；
- 对讲拆成"开始/结束"两个按钮，避免被误当常开开关；
- 云台单次固定短时长（DEFAULT_PTZ_DURATION_MS），API 层与服务端双重上限；
- 只处理人工点击：失败仅记录日志、不自动重试、不驱动其他设备。
"""
from __future__ import annotations

import logging
from typing import Any

from homeassistant.components.button import ButtonEntity
from homeassistant.config_entries import ConfigEntry
from homeassistant.core import HomeAssistant, callback
from homeassistant.helpers.device_registry import DeviceInfo
from homeassistant.helpers.entity_platform import AddEntitiesCallback
from homeassistant.helpers.update_coordinator import CoordinatorEntity

from .api import CameraHubApi, CameraHubApiError, CameraHubAuthError
from .const import DEFAULT_PTZ_DURATION_MS, DOMAIN, device_permits, permits

_LOGGER = logging.getLogger(__name__)
PARALLEL_UPDATES = 0

# 云台按钮：实体名后缀 -> 方向（白名单）
_PTZ_BUTTONS: tuple[tuple[str, str], ...] = (
    ("云台上", "up"),
    ("云台下", "down"),
    ("云台左", "left"),
    ("云台右", "right"),
    ("放大", "zoom_in"),
    ("缩小", "zoom_out"),
)


def _capabilities(device: dict[str, Any]) -> set[str]:
    caps = device.get("capabilities") or []
    if isinstance(caps, dict):
        return {str(k) for k, v in caps.items() if v}
    if isinstance(caps, list):
        return {str(c) for c in caps}
    return set()


async def async_setup_entry(
    hass: HomeAssistant,
    entry: ConfigEntry,
    async_add_entities: AddEntitiesCallback,
) -> None:
    """按协调器数据动态创建按钮（设备列表可能变化）。"""
    runtime = hass.data[DOMAIN][entry.entry_id]
    coordinator = runtime.coordinator
    added: set[tuple[str, str]] = set()

    @callback
    def _async_sync_entities() -> None:
        data = coordinator.data or {}
        new_entities: list[ButtonEntity] = []
        for device in data.get("devices", []):
            device_id = str(device.get("id") or "")
            if not device_id:
                continue
            caps = _capabilities(device)
            # 未声明能力时保守创建，由后端 403 决定可用性
            if (device_id, "talk") not in added and permits(device, "talk") and (not caps or "talk" in caps):
                added.add((device_id, "talk"))
                new_entities.append(CameraHubTalkButton(coordinator, runtime.api, device, True))
                new_entities.append(CameraHubTalkButton(coordinator, runtime.api, device, False))
            if (device_id, "ptz") not in added and permits(device, "ptz") and (not caps or "ptz" in caps):
                added.add((device_id, "ptz"))
                for label, direction in _PTZ_BUTTONS:
                    new_entities.append(
                        CameraHubPtzButton(coordinator, runtime.api, device, label, direction)
                    )
        if new_entities:
            async_add_entities(new_entities)

    _async_sync_entities()
    entry.async_on_unload(coordinator.async_add_listener(_async_sync_entities))


class _BaseButton(CoordinatorEntity, ButtonEntity):
    _attr_has_entity_name = True
    _feature: str

    @property
    def available(self) -> bool:
        return super().available and device_permits(self.coordinator, self._device_id, self._feature)

    def __init__(self, coordinator, api: CameraHubApi, device: dict[str, Any]) -> None:
        super().__init__(coordinator)
        self._api = api
        self._device_id = str(device.get("id") or "")
        self._attr_device_info = DeviceInfo(
            identifiers={(DOMAIN, self._device_id)},
            name=str(device.get("name") or self._device_id),
            manufacturer="Camera Hub",
            model=device.get("protocol"),
        )


class CameraHubTalkButton(_BaseButton):
    """对讲按压按钮：按下=true 开始，松开=false 结束。"""

    _feature = "talk"

    def __init__(self, coordinator, api: CameraHubApi, device: dict[str, Any], on: bool) -> None:
        super().__init__(coordinator, api, device)
        self._on = on
        suffix = "开" if on else "关"
        self._attr_name = f"对讲{suffix}"
        self._attr_unique_id = f"{DOMAIN}_talk_{'on' if on else 'off'}_{self._device_id}"
        self._attr_icon = "mdi:microphone" if on else "mdi:microphone-off"

    async def async_press(self) -> None:
        if not self.available:
            return
        try:
            await self._api.async_talk(self._device_id, self._on)
        except CameraHubAuthError:
            _LOGGER.warning("设备 %s 的对讲功能被后端屏蔽（403）", self._device_id)
        except CameraHubApiError as err:
            _LOGGER.warning("设备 %s 对讲指令失败: %s", self._device_id, err)


class CameraHubPtzButton(_BaseButton):
    """云台方向按压按钮：单次固定短时长，上限由 API 层保证。"""

    _feature = "ptz"

    def __init__(
        self,
        coordinator,
        api: CameraHubApi,
        device: dict[str, Any],
        label: str,
        direction: str,
    ) -> None:
        super().__init__(coordinator, api, device)
        self._direction = direction
        self._attr_name = label
        self._attr_unique_id = f"{DOMAIN}_ptz_{direction}_{self._device_id}"
        self._attr_icon = (
            "mdi:magnify-plus" if direction == "zoom_in"
            else "mdi:magnify-minus" if direction == "zoom_out"
            else "mdi:arrow-all"
        )

    async def async_press(self) -> None:
        if not self.available:
            return
        try:
            await self._api.async_ptz(
                self._device_id, self._direction, DEFAULT_PTZ_DURATION_MS
            )
        except CameraHubAuthError:
            _LOGGER.warning("设备 %s 的云台功能被后端屏蔽（403）", self._device_id)
        except CameraHubApiError as err:
            _LOGGER.warning("设备 %s 云台指令失败: %s", self._device_id, err)
