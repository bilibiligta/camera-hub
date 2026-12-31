"""相机实体仅按需提供 JPEG。实时画面由卡片通过 HA WebSocket 协商。"""
from __future__ import annotations

import asyncio
from typing import Any

from homeassistant.components.camera import Camera, CameraEntityFeature
from homeassistant.config_entries import ConfigEntry
from homeassistant.core import HomeAssistant, callback
from homeassistant.helpers.device_registry import DeviceInfo
from homeassistant.helpers.entity_platform import AddEntitiesCallback
from homeassistant.helpers.update_coordinator import CoordinatorEntity

from .api import CameraHubApi, CameraHubApiError
from .const import DOMAIN, granted_features, permits

PARALLEL_UPDATES = 0


def _capabilities(device: dict[str, Any]) -> set[str]:
    """宽松解析设备能力：兼容 list 与 dict。"""
    caps = device.get("capabilities") or []
    if isinstance(caps, dict):
        caps = [key for key, enabled in caps.items() if enabled]
    if not isinstance(caps, list):
        return set()
    return {key for key in caps if isinstance(key, str) and key.isidentifier()}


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
    _attr_supported_features = CameraEntityFeature(0)

    def __init__(self, coordinator, api: CameraHubApi, device: dict[str, Any]) -> None:
        """显式初始化两个父类，避免多重继承漏掉 Camera 的令牌/流初始化。"""
        Camera.__init__(self)
        CoordinatorEntity.__init__(self, coordinator)
        self._api = api
        self._snapshot_task: asyncio.Task[bytes] | None = None
        self._snapshot_waiters = 0
        self._snapshot_suspended = False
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
    def available(self) -> bool:
        """未取流时 stream_ready 可能为假，不能据此禁止第一次请求。"""
        device = self._device
        return (
            not self._snapshot_suspended
            and super().available
            and bool(device)
            and bool(device.get("enabled", True))
            and bool(device.get("online", True))
        )

    @property
    def is_streaming(self) -> bool:
        """卡片独立管理 WebRTC 会话，实体自身不持续拉流。"""
        return False

    @property
    def extra_state_attributes(self) -> dict[str, Any]:
        """只公开码流名称，媒体入口留在后端。"""
        device = self._device
        sub = device.get("sub_stream_url")
        profiles = ["main"]
        if isinstance(sub, str) and sub.strip():
            profiles.append("sub")
        grants = granted_features(device)
        return {
            **({"granted_features": grants} if grants is not None else {}),
            "device_id": self._device_id,
            "protocol": device.get("protocol"),
            "online": device.get("online", self.available),
            "enabled": device.get("enabled"),
            "capabilities": sorted(_capabilities(device)),
            "stream_profiles": profiles,
        }

    async def stream_source(self) -> None:
        """WebRTC 信令入口不能作为 HA 流媒体源。"""
        return None

    @callback
    def _cancel_snapshot(self) -> asyncio.Task[bytes] | None:
        """先分离旧请求，避免设备恢复时新读者加入已取消的任务。"""
        task = self._snapshot_task
        self._snapshot_task = None
        self._snapshot_waiters = 0
        if task is not None and not task.done():
            task.cancel()
        return task

    @callback
    def _handle_coordinator_update(self) -> None:
        if self._snapshot_task is not None and not self._can_snapshot():
            self._cancel_snapshot()
        super()._handle_coordinator_update()

    async def async_will_remove_from_hass(self) -> None:
        self._snapshot_suspended = True
        task = self._cancel_snapshot()
        try:
            if task is not None:
                await asyncio.gather(task, return_exceptions=True)
        finally:
            await super().async_will_remove_from_hass()

    async def async_added_to_hass(self) -> None:
        self._snapshot_suspended = False
        await super().async_added_to_hass()

    def _can_snapshot(self) -> bool:
        return self.available and permits(self._device, "live")

    async def async_camera_image(
        self, width: int | None = None, height: int | None = None
    ) -> bytes | None:
        """复用同一设备正在进行的取图请求。缩放和短时缓存由后端负责。"""
        if not self._can_snapshot():
            return None
        if self._snapshot_task is None:
            self._snapshot_task = self.hass.async_create_task(
                self._api.async_get_snapshot(self._device_id)
            )
        task = self._snapshot_task
        self._snapshot_waiters += 1
        try:
            image = await asyncio.shield(task)
            return image if task is self._snapshot_task and self._can_snapshot() else None
        except asyncio.CancelledError:
            # 失效的共享请求返回空图，但调用方主动取消必须继续传播。
            reader = asyncio.current_task()
            if task is self._snapshot_task or (reader and reader.cancelling()):
                raise
            return None
        except CameraHubApiError:
            return None
        finally:
            if task is self._snapshot_task:
                self._snapshot_waiters -= 1
                if not self._snapshot_waiters:
                    self._cancel_snapshot()
