"""Camera Hub 摄像头实体：每台设备一个 CameraEntity。

安全边界（SEC）：
- stream_source 通过集成 API 客户端（带令牌）向后端 /embed/.../stream 取流地址；
  返回给 HA 的只是流 URL，不含嵌入令牌。
- 若后端返回的是 go2rtc WebRTC/MSE 地址，需安装 go2rtc 集成以获得 WebRTC；
  若为 RTSP/HTTP-FLV，HA 的 stream 集成会自动转 HLS；两者都失败时提供快照兜底。
"""
from __future__ import annotations

import logging
from typing import Any

from homeassistant.components.camera import Camera, CameraEntityFeature
from homeassistant.config_entries import ConfigEntry
from homeassistant.core import HomeAssistant, callback
from homeassistant.helpers.device_registry import DeviceInfo
from homeassistant.helpers.entity_platform import AddEntitiesCallback
from homeassistant.helpers.update_coordinator import CoordinatorEntity

from .api import CameraHubApiError, CameraHubAuthError
from .const import DOMAIN

_LOGGER = logging.getLogger(__name__)
PARALLEL_UPDATES = 0


def _capabilities(device: dict[str, Any]) -> set[str]:
    """宽松解析设备能力：兼容 list 与 dict。"""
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
    """按协调器数据动态创建/追加摄像头实体（设备列表可能变化）。"""
    runtime = hass.data[DOMAIN][entry.entry_id]
    coordinator = runtime.coordinator
    added: set[str] = set()

    @callback
    def _async_sync_entities() -> None:
        data = coordinator.data or {}
        new_entities: list[CameraHubCamera] = []
        for device in data.get("devices", []):
            device_id = str(device.get("id") or "")
            if not device_id or device_id in added:
                continue
            added.add(device_id)
            new_entities.append(CameraHubCamera(coordinator, runtime.api, device))
        if new_entities:
            async_add_entities(new_entities)

    _async_sync_entities()
    entry.async_on_unload(coordinator.async_add_listener(_async_sync_entities))


class CameraHubCamera(CoordinatorEntity, Camera):
    """由 camera-hub 驱动的摄像头实体。"""

    _attr_has_entity_name = True
    _attr_name = None
    _attr_brand = "Camera Hub"
    _attr_supported_features = CameraEntityFeature.STREAM

    def __init__(self, coordinator, api, device: dict[str, Any]) -> None:
        """显式初始化两个父类，避免多重继承漏掉 Camera 的令牌/流初始化。"""
        Camera.__init__(self)
        CoordinatorEntity.__init__(self, coordinator)
        self._api = api
        self._device_id = str(device.get("id") or "")
        self._attr_unique_id = f"{DOMAIN}_camera_{self._device_id}"
        self._attr_name = str(device.get("name") or self._device_id)
        self._attr_model = device.get("protocol")
        self._attr_device_info = DeviceInfo(
            identifiers={(DOMAIN, self._device_id)},
            name=self._attr_name,
            manufacturer="Camera Hub",
            model=device.get("protocol"),
        )

    @property
    def _device(self) -> dict[str, Any]:
        """从协调器数据取当前设备快照。"""
        data = self.coordinator.data or {}
        for device in data.get("devices", []):
            if str(device.get("id")) == self._device_id:
                return device
        return {}

    @property
    def _available_for_stream(self) -> bool:
        """后端 embed 设备模型只有 enabled、没有 online。

        兼容说明：优先取 online（若后端将来提供），其次用 enabled，
        两者都缺失时乐观视为可用。若沿用 online 默认 False，会导致所有
        摄像头永久不可用——这是与后端对齐后修正的关键点。
        """
        device = self._device
        if "online" in device:
            return bool(device["online"])
        return bool(device.get("enabled", True))

    @property
    def is_streaming(self) -> bool:
        """可用设备视为可推流。"""
        return self._available_for_stream

    @property
    def extra_state_attributes(self) -> dict[str, Any]:
        """暴露设备元数据（不含令牌）。"""
        device = self._device
        return {
            "device_id": self._device_id,
            "protocol": device.get("protocol"),
            "online": device.get("online", self._available_for_stream),
            "enabled": device.get("enabled"),
            "capabilities": sorted(_capabilities(device)),
        }

    async def stream_source(self) -> str | None:
        """_async：向后端取流地址（令牌由 API 客户端注入），只返回 URL 字符串。"""
        if not self._available_for_stream:
            return None
        try:
            stream = await self._api.async_get_stream(self._device_id)
        except CameraHubAuthError:
            _LOGGER.warning("设备 %s 的流地址被权限屏蔽（403）", self._device_id)
            return None
        except CameraHubApiError as err:
            _LOGGER.debug("获取设备 %s 流地址失败: %s", self._device_id, err)
            return None
        url = stream.get("url") if isinstance(stream, dict) else stream
        return str(url) if url else None

    async def async_camera_image(
        self, width: int | None = None, height: int | None = None
    ) -> bytes | None:
        """快照兜底：优先从流中取一帧（依赖 ffmpeg/stream 集成），失败返回 None。"""
        source = await self.stream_source()
        if not source:
            return None
        try:
            # ffmpeg 为 HA 内置集成；未加载或格式不支持时静默降级
            from homeassistant.components.ffmpeg import async_get_image

            return await async_get_image(self.hass, source, width=width, height=height)
        except Exception as err:  # noqa: BLE001 - 快照为尽力而为，不能影响实体可用性
            _LOGGER.debug("设备 %s 快照抓取失败: %s", self._device_id, err)
            return None
