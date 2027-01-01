"""Camera Hub 自定义集成入口。

安全边界（SEC）：
- 嵌入令牌只在 config entry 中保存一次；本模块建立 API 客户端后注入 header，
  实体与服务只暴露设备和事件元数据，媒体地址和嵌入令牌均留在后端。
- 云台 / 对讲为按压式执行器：服务层强制方向白名单与时长上限，
  且仅允许人工触发（自动化/算法事件不得驱动，后端会再次校验）。
"""
from __future__ import annotations

import asyncio
import logging
import hashlib
from pathlib import Path
from homeassistant.components import websocket_api
from homeassistant.components.http import StaticPathConfig
from datetime import datetime, timedelta, timezone
from typing import Any

import voluptuous as vol

from homeassistant.config_entries import ConfigEntry
from homeassistant.core import HomeAssistant, ServiceCall
from homeassistant.exceptions import ConfigEntryNotReady, HomeAssistantError
from homeassistant.helpers.update_coordinator import DataUpdateCoordinator, UpdateFailed

from .algorithms import AlgorithmCoordinator
from .platform_status import PlatformStatusCoordinator
from .api import (
    CameraHubApi,
    CameraHubApiError,
    CameraHubAuthError,
    CameraHubConnectionError,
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
    MAX_SDP_BYTES,
    MIN_PTZ_DURATION_MS,
    PLATFORMS,
    PTZ_DIRECTIONS,
    SERVICE_PLAY_RECORDINGS,
    SERVICE_PTZ,
    SERVICE_TALK,
    STREAM_PROFILES,
    permits,
)

_LOGGER = logging.getLogger(__name__)


class CameraHubRuntime:
    """单个 config entry 的运行时数据：API 客户端 + 协调器。"""

    def __init__(self, api: CameraHubApi, coordinator: "CameraHubCoordinator") -> None:
        self.api = api
        self.coordinator = coordinator
        self.algorithms: AlgorithmCoordinator | None = None
        self.platform_status: PlatformStatusCoordinator | None = None
        self.talks: dict[tuple[str, str], _CardTalk] = {}


class _CardTalk:
    """卡片对讲随 WebSocket 断开或配置条目卸载释放。"""

    def __init__(self, hass: HomeAssistant, runtime: CameraHubRuntime,
                 connection: Any, device: str, session: str) -> None:
        self.hass = hass
        self.runtime = runtime
        self.connection = connection
        self.key = (device, session)
        self.closing: asyncio.Task[bool] | None = None
        self.disconnected = False
        runtime.talks[self.key] = self
        connection.subscriptions[self] = self.disconnect
        self.opening = hass.async_create_task(runtime.api.async_media(device, "start", "", session))

    def detach(self) -> None:
        if not self.disconnected:
            self.connection.subscriptions.pop(self, None)
        if self.runtime.talks.get(self.key) is self:
            self.runtime.talks.pop(self.key)

    def disconnect(self) -> None:
        # HA 自行删除正在遍历的订阅，避免在此处重复删除。
        self.disconnected = True
        self.close()

    def close(self) -> asyncio.Task[bool]:
        if self.closing is None:
            self.closing = self.hass.async_create_task(self._stop())
        return self.closing

    async def _stop(self) -> bool:
        device, session = self.key
        if not self.opening.done():
            self.opening.cancel()
            await asyncio.gather(self.opening, return_exceptions=True)
        try:
            await self.runtime.api.async_media(device, "stop", "", session)
            return True
        except CameraHubApiError:
            _LOGGER.warning("卡片对讲停止请求失败，请检查设备状态")
            return False
        finally:
            self.detach()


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
        visible = {str(d.get("id")) for d in devices if permits(d, "alarm", "algo")}
        scoped = any("granted_features" in d for d in devices)
        if scoped and not visible:
            return {"devices": devices, "events": [], "events_available": False}
        try:
            window_end = datetime.now(timezone.utc)
            events = await self.api.async_get_events()
            if scoped:
                events = [e for e in events if str(e.get("device_id")) in visible]
            events_available = True
        except CameraHubAuthError:
            _LOGGER.warning("事件列表被权限屏蔽（403），已降级为空列表")
        except CameraHubApiError as err:
            # 事件不是核心数据，失败仅调试记录，不影响设备实体
            _LOGGER.debug("事件拉取失败: %s", err)

        data = {"devices": devices, "events": events, "events_available": events_available}
        if events_available:
            # Historical events remain useful as attributes, but cannot hold alarms on forever.
            previous = (self.data or {}).get("event_window_end")
            data["event_window_start"] = previous or (window_end - self.update_interval)
            data["event_window_end"] = window_end
        return data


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
    runtime.algorithms = AlgorithmCoordinator(hass, entry, runtime)
    # Optional endpoint problems should not prevent cameras or event entities from loading.
    runtime.platform_status = PlatformStatusCoordinator(hass, entry, runtime)
    await asyncio.gather(runtime.algorithms.async_refresh(), runtime.platform_status.async_refresh())
    entry.async_on_unload(coordinator.async_add_listener(runtime.platform_status.access_changed))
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
        runtime = hass.data.get(DOMAIN, {}).pop(entry.entry_id, None)
        if runtime and runtime.talks:
            await asyncio.gather(*(talk.close() for talk in list(runtime.talks.values())))
    if not hass.data.get(DOMAIN):
        for service in (SERVICE_PTZ, SERVICE_TALK, SERVICE_PLAY_RECORDINGS):
            if hass.services.has_service(DOMAIN, service):
                hass.services.async_remove(DOMAIN, service)
    return unload_ok


async def _async_update_listener(hass: HomeAssistant, entry: ConfigEntry) -> None:
    """修改 options（扫描间隔）后重载集成。"""
    await hass.config_entries.async_reload(entry.entry_id)


def _get_runtime_for_device(
    hass: HomeAssistant, device_id: str, *, require_known: bool = False, feature: str = ""
) -> CameraHubRuntime | None:
    """按设备 ID 找到所属实例的运行时数据。"""
    runtimes = list(hass.data.get(DOMAIN, {}).values())
    for runtime in runtimes:
        data = runtime.coordinator.data or {}
        for device in data.get("devices", []):
            if "granted_features" in device:
                require_known = True
            if str(device.get("id")) == str(device_id):
                return runtime if not feature or permits(device, feature) else None
    # 保留旧服务的单实例兜底。媒体命令只接受授权列表中的设备。
    return runtimes[0] if not require_known and len(runtimes) == 1 else None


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
        runtime = _get_runtime_for_device(hass, device_id, feature="ptz")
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
        runtime = _get_runtime_for_device(hass, device_id, feature="talk")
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
        runtime = _get_runtime_for_device(hass, device_id, feature="record")
        if runtime is None:
            raise HomeAssistantError("未找到包含该设备的 Camera Hub 集成实例")
        try:
            recordings = await runtime.api.async_get_recordings(device_id)
        except CameraHubAuthError as err:
            raise HomeAssistantError("录像功能被后端屏蔽（403），本次操作未执行") from err
        except CameraHubApiError as err:
            raise HomeAssistantError(f"读取录像列表失败: {err}") from err

        if _get_runtime_for_device(hass, device_id, feature="record") is not runtime:
            raise HomeAssistantError("设备或录像权限已变更")
        # 列表可能带有回放入口。卡片点播时用文件名另行发起带权限校验的协商。
        fields = ("device_id", "name", "id", "recording_id", "size", "modified_at")
        recordings = [
            {key: item[key] for key in fields if key in item}
            for item in recordings
            if item.get("device_id", device_id) == device_id
        ]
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

        # 仅广播选中的元数据，刷新列表不额外打开录像。
        hass.bus.async_fire(
            EVENT_RECORDINGS_UPDATED,
            {"device_id": device_id, "recordings": recordings, "playing": chosen or {}},
        )

    hass.services.async_register(DOMAIN, SERVICE_PTZ, _handle_ptz, schema=ptz_schema)
    hass.services.async_register(DOMAIN, SERVICE_TALK, _handle_talk, schema=talk_schema)
    hass.services.async_register(
        DOMAIN, SERVICE_PLAY_RECORDINGS, _handle_play_recordings, schema=recordings_schema
    )


@websocket_api.websocket_command({
    vol.Required("type"): "camera_hub/media",
    vol.Required("device_id"): vol.All(str, vol.Length(min=1, max=128)),
    vol.Required("session"): vol.All(str, vol.Match(r"^[0-9a-f]{32}\Z")),
    vol.Required("action"): vol.In(["offer", "start", "audio", "stop"]),
    vol.Optional("profile", default="main"): vol.In(STREAM_PROFILES),
    vol.Optional("recording", default=""): vol.All(str, vol.Length(max=255)),
    vol.Optional("payload", default=""): vol.All(str, vol.Length(max=MAX_SDP_BYTES)),
})
@websocket_api.async_response
async def _media_command(hass, connection, msg):
    """仅允许管理员在当前连接内操作，音频不经过服务事件总线。"""
    device = msg["device_id"]
    action = msg["action"]
    feature = ("record" if msg.get("recording") else "live") if action == "offer" else "talk"
    runtime = (
        _get_runtime_for_device(hass, device, require_known=True, feature=feature)
        if connection.user.is_admin else None
    )
    session = hashlib.sha256(
        f"{connection.user.id}:{id(connection)}:{msg['session']}".encode()
    ).hexdigest()[:32]
    if runtime is None:
        # 只释放本连接已登记的会话，不为失权请求新建任何控制操作。
        if action in ("audio", "stop"):
            for entry in list(hass.data.get(DOMAIN, {}).values()):
                if active := entry.talks.get((device, session)):
                    await asyncio.shield(active.close())
        connection.send_error(msg["id"], "unauthorized", "需要管理员权限和已配置的设备")
        return
    talk = runtime.talks.get((device, session))
    try:
        if action == "start":
            if talk is not None:
                raise CameraHubApiError("当前对讲尚未结束")
            talk = _CardTalk(hass, runtime, connection, device, session)
            try:
                await talk.opening
            except CameraHubConnectionError:
                # 未收到启动应答也可能已经成功占用设备。
                await asyncio.shield(talk.close())
                raise
            except CameraHubApiError:
                talk.detach()
                raise
            if talk.disconnected:
                return
            if talk.closing or not connection.user.is_admin or (
                _get_runtime_for_device(hass, device, require_known=True, feature=feature) is not runtime
            ):
                await asyncio.shield(talk.close())
                raise CameraHubApiError("对讲已结束")
        elif action == "stop" and talk is not None:
            if not await asyncio.shield(talk.close()):
                raise CameraHubApiError("停止对讲失败")
        elif action == "offer":
            request = runtime.api.async_media(
                device, action, msg.get("payload", ""), session, msg.get("recording", ""),
                profile=msg.get("profile", "main"),
            )
            # 让 HA 在配置条目卸载时中断实时和回放协商，释放 HTTP 连接。
            result = await runtime.coordinator.config_entry.async_create_background_task(
                hass, request, "camera_hub media offer"
            )
            if not connection.user.is_admin or (
                _get_runtime_for_device(hass, device, require_known=True, feature=feature) is not runtime
            ):
                connection.send_error(msg["id"], "unauthorized", "设备或访问权限已变更")
                return
        else:
            if action == "audio" and (talk is None or talk.closing or not talk.opening.done()):
                raise CameraHubApiError("对讲未就绪")
            await runtime.api.async_media(device, action, msg.get("payload", ""), session)
    except asyncio.CancelledError:
        current = asyncio.current_task()
        if action == "start" and talk is not None:
            talk.close()
            if talk.disconnected and current and not current.cancelling():
                return
        if current is None or current.cancelling() or action not in ("offer", "start"):
            raise
        connection.send_error(msg["id"], "media_failed", "媒体协商已取消")
        return
    except CameraHubApiError:
        if action == "audio" and talk is not None:
            await asyncio.shield(talk.close())
        connection.send_error(msg["id"], "media_failed", "请检查设备、媒体服务和授权范围")
        return
    connection.send_result(msg["id"], result if msg["action"] == "offer" else None)
