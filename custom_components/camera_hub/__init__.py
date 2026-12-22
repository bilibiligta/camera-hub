"""Camera Hub 自定义集成入口。

安全边界（SEC）：
- 嵌入令牌只在 config entry 中保存一次；本模块建立 API 客户端后注入 header，
  实体与服务只暴露设备/事件/流地址，绝不把令牌写入状态、属性或事件总线。
- 云台 / 对讲为按压式执行器：服务层强制方向白名单与时长上限，
  且仅允许人工触发（自动化/算法事件不得驱动，后端会再次校验）。
"""
from __future__ import annotations

import logging
import hashlib
from pathlib import Path
from homeassistant.components import websocket_api
from homeassistant.components.http import StaticPathConfig
from datetime import timedelta
from typing import Any

import voluptuous as vol

from homeassistant.config_entries import ConfigEntry
from homeassistant.core import HomeAssistant, ServiceCall
from homeassistant.exceptions import ConfigEntryNotReady, HomeAssistantError
from homeassistant.helpers.update_coordinator import DataUpdateCoordinator, UpdateFailed

from .api import (
    CameraHubApi,
    CameraHubApiError,
    CameraHubAuthError,
    CameraHubConnectionError,
    CameraHubPlaybackError,
)
from .const import (
    ATTR_DEVICE_ID,
    ATTR_DIRECTION,
    ATTR_DURATION_MS,
    ATTR_ON,
    ATTR_RECORDING_ID,
    CONF_BASE_URL,
    CONF_SCAN_INTERVAL,
    CONF_TOKEN,
    DEFAULT_PTZ_DURATION_MS,
    DEFAULT_SCAN_INTERVAL_MINUTES,
    DOMAIN,
    EVENT_RECORDINGS_UPDATED,
    MAX_PTZ_DURATION_MS,
    MIN_PTZ_DURATION_MS,
    PLATFORMS,
    PTZ_DIRECTIONS,
    SERVICE_PLAY_RECORDINGS,
    SERVICE_PTZ,
    SERVICE_TALK,
)

_LOGGER = logging.getLogger(__name__)


class CameraHubRuntime:
    """单个 config entry 的运行时数据：API 客户端 + 协调器。"""

    def __init__(self, api: CameraHubApi, coordinator: "CameraHubCoordinator") -> None:
        self.api = api
        self.coordinator = coordinator


class CameraHubCoordinator(DataUpdateCoordinator):
    """统一定时拉取设备与事件，供所有实体共享。"""

    def __init__(
        self,
        hass: HomeAssistant,
        config_entry: ConfigEntry,
        api: CameraHubApi,
        scan_interval_minutes: int,
    ) -> None:
        super().__init__(
            hass,
            _LOGGER,
            config_entry=config_entry,
            name=DOMAIN,
            update_interval=timedelta(minutes=max(1, scan_interval_minutes)),
        )
        self.api = api

    async def _async_update_data(self) -> dict[str, Any]:
        """拉取设备与事件；403 时优雅降级为空列表，不让整个集成不可用。"""
        devices: list[dict[str, Any]] = []
        events: list[dict[str, Any]] = []

        try:
            devices = await self.api.async_get_devices()
        except CameraHubAuthError:
            _LOGGER.warning("设备列表被权限屏蔽（403），已降级为空列表")
        except CameraHubApiError as err:
            raise UpdateFailed(str(err)) from err

        events_available = False
        try:
            events = await self.api.async_get_events()
            events_available = True
        except CameraHubAuthError:
            _LOGGER.warning("事件列表被权限屏蔽（403），已降级为空列表")
        except CameraHubApiError as err:
            # 事件不是核心数据，失败仅调试记录，不影响设备实体
            _LOGGER.debug("事件拉取失败: %s", err)

        return {"devices": devices, "events": events, "events_available": events_available}


async def async_setup(hass: HomeAssistant, config: dict[str, Any]) -> bool:
    card = Path(__file__).parent / "www" / "camera-hub-card.js"
    await hass.http.async_register_static_paths([
        StaticPathConfig("/camera_hub/camera-hub-card.js", str(card), False)
    ])
    websocket_api.async_register_command(hass, _media_command)
    return True


async def async_setup_entry(hass: HomeAssistant, entry: ConfigEntry) -> bool:
    """从 config entry 建立客户端、协调器、实体与服务。"""
    api = CameraHubApi(
        hass,
        entry.data[CONF_BASE_URL],
        entry.data[CONF_TOKEN],
    )
    scan = entry.options.get(CONF_SCAN_INTERVAL, DEFAULT_SCAN_INTERVAL_MINUTES)
    coordinator = CameraHubCoordinator(hass, entry, api, scan)

    try:
        await coordinator.async_config_entry_first_refresh()
    except CameraHubConnectionError as err:
        raise ConfigEntryNotReady(str(err)) from err

    runtime = CameraHubRuntime(api, coordinator)
    # 同时写入 runtime_data 与 hass.data，兼顾不同 HA 版本与各平台读取
    entry.runtime_data = runtime
    hass.data.setdefault(DOMAIN, {})[entry.entry_id] = runtime

    await hass.config_entries.async_forward_entry_setups(entry, PLATFORMS)

    # 服务只需注册一次（多 config entry 共享同一套服务）
    _async_register_services(hass)

    entry.async_on_unload(entry.add_update_listener(_async_update_listener))
    return True


async def async_unload_entry(hass: HomeAssistant, entry: ConfigEntry) -> bool:
    """卸载平台；最后一个实例卸载时移除服务。"""
    unload_ok = await hass.config_entries.async_unload_platforms(entry, PLATFORMS)
    if unload_ok:
        hass.data.get(DOMAIN, {}).pop(entry.entry_id, None)
    if not hass.data.get(DOMAIN):
        for service in (SERVICE_PTZ, SERVICE_TALK, SERVICE_PLAY_RECORDINGS):
            if hass.services.has_service(DOMAIN, service):
                hass.services.async_remove(DOMAIN, service)
    return unload_ok


async def _async_update_listener(hass: HomeAssistant, entry: ConfigEntry) -> None:
    """修改 options（扫描间隔）后重载集成。"""
    await hass.config_entries.async_reload(entry.entry_id)


def _get_runtime_for_device(hass: HomeAssistant, device_id: str) -> CameraHubRuntime | None:
    """按设备 ID 找到所属实例的运行时数据。"""
    runtimes = list(hass.data.get(DOMAIN, {}).values())
    for runtime in runtimes:
        data = runtime.coordinator.data or {}
        for device in data.get("devices", []):
            if str(device.get("id")) == str(device_id):
                return runtime
    # 兜底：只配置了一个实例时直接使用它
    return runtimes[0] if len(runtimes) == 1 else None


def _async_register_services(hass: HomeAssistant) -> None:
    """注册云台、对讲、录像三个服务（仅一次）。"""
    if hass.services.has_service(DOMAIN, SERVICE_PTZ):
        return

    ptz_schema = vol.Schema(
        {
            vol.Required(ATTR_DEVICE_ID): str,
            vol.Required(ATTR_DIRECTION): vol.In(PTZ_DIRECTIONS),
            vol.Optional(ATTR_DURATION_MS, default=DEFAULT_PTZ_DURATION_MS): vol.All(
                vol.Coerce(int), vol.Range(min=MIN_PTZ_DURATION_MS, max=MAX_PTZ_DURATION_MS)
            ),
        }
    )
    talk_schema = vol.Schema(
        {
            vol.Required(ATTR_DEVICE_ID): str,
            vol.Required(ATTR_ON): bool,
        }
    )
    recordings_schema = vol.Schema(
        {
            vol.Required(ATTR_DEVICE_ID): str,
            vol.Optional(ATTR_RECORDING_ID): str,
        }
    )

    async def _handle_ptz(call: ServiceCall) -> None:
        device_id = call.data[ATTR_DEVICE_ID]
        runtime = _get_runtime_for_device(hass, device_id)
        if runtime is None:
            raise HomeAssistantError("未找到包含该设备的 Camera Hub 集成实例")
        try:
            await runtime.api.async_ptz(
                device_id,
                call.data[ATTR_DIRECTION],
                call.data[ATTR_DURATION_MS],
            )
        except CameraHubAuthError as err:
            raise HomeAssistantError("云台功能被后端屏蔽（403），本次操作未执行") from err
        except CameraHubApiError as err:
            raise HomeAssistantError(f"云台指令失败: {err}") from err
        await runtime.coordinator.async_request_refresh()

    async def _handle_talk(call: ServiceCall) -> None:
        device_id = call.data[ATTR_DEVICE_ID]
        runtime = _get_runtime_for_device(hass, device_id)
        if runtime is None:
            raise HomeAssistantError("未找到包含该设备的 Camera Hub 集成实例")
        try:
            await runtime.api.async_talk(device_id, call.data[ATTR_ON])
        except CameraHubAuthError as err:
            raise HomeAssistantError("对讲功能被后端屏蔽（403），本次操作未执行") from err
        except CameraHubApiError as err:
            raise HomeAssistantError(f"对讲指令失败: {err}") from err

    async def _handle_play_recordings(call: ServiceCall) -> None:
        device_id = call.data[ATTR_DEVICE_ID]
        recording_id = call.data.get(ATTR_RECORDING_ID)
        runtime = _get_runtime_for_device(hass, device_id)
        if runtime is None:
            raise HomeAssistantError("未找到包含该设备的 Camera Hub 集成实例")
        try:
            recordings = await runtime.api.async_get_recordings(device_id)
        except CameraHubAuthError as err:
            raise HomeAssistantError("录像功能被后端屏蔽（403），本次操作未执行") from err
        except CameraHubApiError as err:
            raise HomeAssistantError(f"读取录像列表失败: {err}") from err

        # 选择待播放项：优先匹配 recording_id，否则取第一条
        chosen: dict[str, Any] | None = None
        if recording_id:
            for item in recordings:
                # 后端录像字段为 {device_id, name, size, modified_at}，没有 id；
                # 用 name 或 device_id/name 组合拼稳定 id 做宽松匹配。
                item_id = str(
                    item.get("id") or item.get("recording_id") or item.get("name") or ""
                )
                composed = f"{item.get('device_id') or ''}/{item.get('name') or ''}"
                if str(recording_id) in (item_id, composed):
                    chosen = item
                    break
        if chosen is None and recordings:
            chosen = recordings[0]

        # 用令牌在 HA 后端换取可播放 url（令牌绝不下发到浏览器/事件总线）。
        # 拿不到时保持原行为：只广播选中的录像元数据，卡片显示占位。
        playing_payload: dict[str, Any] = dict(chosen) if chosen else {}
        if chosen:
            name = str(chosen.get("name") or chosen.get("id") or "")
            try:
                play_info = await runtime.api.async_play_recording(device_id, name)
                if play_info.get("url"):
                    playing_payload["url"] = play_info["url"]
            except CameraHubPlaybackError as err:
                _LOGGER.debug("录像 %s 回放暂不可用: %s", name, err)
            except CameraHubAuthError as err:
                _LOGGER.debug("录像 %s 回放被屏蔽/越权: %s", name, err)
            except CameraHubApiError as err:
                _LOGGER.debug("换取录像 %s 播放地址失败: %s", name, err)

        # SEC：广播的是后端换取的可播放 url，绝不含嵌入令牌
        hass.bus.async_fire(
            EVENT_RECORDINGS_UPDATED,
            {"device_id": device_id, "recordings": recordings, "playing": playing_payload},
        )

    hass.services.async_register(DOMAIN, SERVICE_PTZ, _handle_ptz, schema=ptz_schema)
    hass.services.async_register(DOMAIN, SERVICE_TALK, _handle_talk, schema=talk_schema)
    hass.services.async_register(
        DOMAIN, SERVICE_PLAY_RECORDINGS, _handle_play_recordings, schema=recordings_schema
    )


@websocket_api.websocket_command({
    vol.Required("type"): "camera_hub/media",
    vol.Required("device_id"): vol.All(str, vol.Length(min=1, max=128)),
    vol.Required("session"): vol.Match(r"^[0-9a-f]{32}$"),
    vol.Required("action"): vol.In(["offer", "start", "audio", "stop"]),
    vol.Optional("recording", default=""): vol.All(str, vol.Length(max=255)),
    vol.Optional("payload", default=""): vol.All(str, vol.Length(max=524288)),
})
@websocket_api.async_response
async def _media_command(hass, connection, msg):
    """仅允许管理员在当前连接内操作，音频不经过服务事件总线。"""
    device = msg["device_id"]
    runtime = _get_runtime_for_device(hass, device)
    if not connection.user.is_admin or runtime is None:
        connection.send_error(msg["id"], "unauthorized", "需要管理员权限和已配置的设备")
        return
    session = hashlib.sha256(
        f"{connection.user.id}:{id(connection)}:{msg['session']}".encode()
    ).hexdigest()[:32]
    try:
        result = await runtime.api.async_media(device, msg["action"], msg["payload"], session, msg["recording"])
    except CameraHubApiError:
        connection.send_error(msg["id"], "media_failed", "请检查设备、媒体服务和授权范围")
        return
    connection.send_result(msg["id"], result if msg["action"] == "offer" else None)
