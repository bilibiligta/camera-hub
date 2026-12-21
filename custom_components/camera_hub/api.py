"""Camera Hub 嵌入 API 客户端（纯 aiohttp，无额外依赖）。

安全边界（SEC）：
- 嵌入令牌只保存在本客户端实例（最终来自 config entry），每次请求注入
  Authorization: Bearer <token> header；绝不写入日志、实体属性或事件总线。
- 401/403 视为权限降级：抛出 CameraHubAuthError，由上层优雅降级为空数据，
  不重试、不崩溃，也不把后端的拒绝信息回显给前端卡片。
- 云台方向白名单、时长上限在客户端再做一层校验，防止服务层被绕过。
"""
from __future__ import annotations

import asyncio
import logging
from typing import Any

import aiohttp

from homeassistant.core import HomeAssistant
from homeassistant.helpers.aiohttp_client import async_get_clientsession

from .const import (
    API_PREFIX,
    DEFAULT_TIMEOUT,
    ENDPOINT_DEVICES,
    ENDPOINT_EVENTS,
    MAX_PTZ_DURATION_MS,
    MIN_PTZ_DURATION_MS,
    PTZ_DIRECTIONS,
    endpoint_play,
    endpoint_ptz,
    endpoint_recordings,
    endpoint_stream,
    endpoint_talk,
)

_LOGGER = logging.getLogger(__name__)


class CameraHubApiError(Exception):
    """camera-hub API 通用错误。"""


class CameraHubAuthError(CameraHubApiError):
    """鉴权失败或功能被屏蔽（401/403），调用方应优雅降级。"""


class CameraHubConnectionError(CameraHubApiError):
    """连接失败或超时。"""


class CameraHubPlaybackError(CameraHubApiError):
    """回放暂不可用（后端 502/503/400：go2rtc 未配置/注册失败/文件名非法）。"""


class CameraHubApi:
    """封装 /api/v1/embed/ 受限接口。"""

    def __init__(
        self,
        hass: HomeAssistant,
        base_url: str,
        token: str,
        timeout: int = DEFAULT_TIMEOUT,
    ) -> None:
        """初始化客户端。base_url 形如 http://10.0.0.5:8020。"""
        self._hass = hass
        self._base_url = str(base_url).strip().rstrip("/")
        self._token = str(token).strip()
        self._timeout = aiohttp.ClientTimeout(total=timeout)

    def _url(self, path: str) -> str:
        return f"{self._base_url}{path}"

    async def _request(
        self,
        method: str,
        path: str,
        *,
        json_body: dict[str, Any] | None = None,
        playback: bool = False,
        offer: str | None = None,
    ) -> Any:
        """发起一次带令牌的请求，统一处理鉴权/超时/非 2xx。

        playback=True 时把 400/502/503 映射为 CameraHubPlaybackError（回放暂不可用）。
        """
        session = async_get_clientsession(self._hass)
        headers = {"Accept": "application/json"}
        # SEC：令牌只在此处注入 header，不参与任何日志/状态拼接
        if self._token:
            headers["Authorization"] = f"Bearer {self._token}"

        try:
            async with session.request(
                method,
                self._url(path),
                headers=headers,
                json=json_body,
                data=offer,
                allow_redirects=False,
                timeout=self._timeout if offer is None else aiohttp.ClientTimeout(total=25),
            ) as resp:
                if resp.status in (401, 403):
                    # 不打印响应正文，避免泄露后端内部信息；不重试。
                    raise CameraHubAuthError(
                        f"camera-hub 拒绝访问（HTTP {resp.status}），功能可能被屏蔽"
                    )
                if playback and resp.status in (400, 502, 503):
                    # 回放依赖 go2rtc：400 文件名非法、502 注册流失败、503 未配置
                    raise CameraHubPlaybackError(f"录像回放暂不可用（HTTP {resp.status}）")
                if resp.status == 204:
                    return None
                if not 200 <= resp.status < 300:
                    text = await resp.text()
                    raise CameraHubApiError(
                        f"camera-hub 返回 HTTP {resp.status}: {text[:200]}"
                    )
                if offer is not None:
                    return await resp.text()
                try:
                    return await resp.json(content_type=None)
                except (ValueError, aiohttp.ContentTypeError):
                    # 容错：后端偶尔返回纯文本/空体，按文本兜底
                    return (await resp.text()) or None
        except (aiohttp.ClientError, asyncio.TimeoutError) as err:
            raise CameraHubConnectionError(f"无法连接 camera-hub: {err}") from err

    @staticmethod
    def _as_list(data: Any, *keys: str) -> list[Any]:
        """宽松解析列表：兼容 [..] 与 {devices/events/items/data: [..]}。"""
        if isinstance(data, list):
            return data
        if isinstance(data, dict):
            for key in keys:
                value = data.get(key)
                if isinstance(value, list):
                    return value
        return []

    async def async_validate(self) -> Any:
        """配置流程用：验证地址与令牌（只发一次只读请求）。"""
        return await self._request("GET", ENDPOINT_DEVICES)

    async def async_get_devices(self) -> list[dict[str, Any]]:
        """获取设备列表。"""
        data = await self._request("GET", ENDPOINT_DEVICES)
        return [d for d in self._as_list(data, "devices", "items", "data") if isinstance(d, dict)]

    async def async_get_events(self) -> list[dict[str, Any]]:
        """获取事件列表。"""
        data = await self._request("GET", ENDPOINT_EVENTS)
        return [e for e in self._as_list(data, "events", "items", "data") if isinstance(e, dict)]

    async def async_get_stream(self, device_id: str) -> dict[str, Any]:
        """获取设备流地址。返回 {url, profile} 的规范化字典。"""
        data = await self._request("GET", endpoint_stream(device_id))
        if isinstance(data, dict):
            return data
        if isinstance(data, str) and data:
            return {"url": data}
        return {}

    async def async_ptz(self, device_id: str, direction: str, duration_ms: int) -> Any:
        """云台按压：白名单方向 + 时长钳制（50~2000ms）。"""
        if direction not in PTZ_DIRECTIONS:
            raise CameraHubApiError(f"不支持的云台方向: {direction}")
        try:
            duration = int(duration_ms)
        except (TypeError, ValueError):
            duration = MIN_PTZ_DURATION_MS
        duration = max(MIN_PTZ_DURATION_MS, min(duration, MAX_PTZ_DURATION_MS))
        return await self._request(
            "POST",
            endpoint_ptz(device_id),
            json_body={"direction": direction, "duration_ms": duration},
        )

    async def async_control(self, device_id: str, kind: str, enabled: bool | None = None) -> bool:
        if kind not in ("record_control", "analysis_control"):
            raise ValueError("Unknown switch")
        path = endpoint_stream(device_id).removesuffix("/stream") + "/" + kind
        data = await self._request("GET", path) if enabled is None else await self._request(
            "PUT", path, json_body={"enabled": enabled}
        )
        return data["enabled"]

    async def async_media(self, device_id: str, action: str, payload: str, session: str, recording: str = "") -> Any:
        if action == "offer":
            path = endpoint_stream(device_id).removesuffix("/stream") + "/webrtc"
            if recording:
                from urllib.parse import quote
                path = endpoint_stream(device_id).removesuffix("/stream") + "/recordings/" + quote(recording, safe="") + "/webrtc"
            return await self._request("POST", path, offer=payload)
        body = {"action": action, "session": session}
        if action == "audio":
            body["audio"] = payload
        return await self._request("POST", endpoint_talk(device_id), json_body=body)

    async def async_talk(self, device_id: str, on: bool) -> Any:
        """对讲开/关（按压式，调用方负责按住/松开的配对）。"""
        return await self._request(
            "POST",
            endpoint_talk(device_id),
            json_body={"on": bool(on)},
        )

    async def async_get_recordings(self, device_id: str) -> list[dict[str, Any]]:
        """获取设备录像列表。"""
        data = await self._request("GET", endpoint_recordings(device_id))
        return [r for r in self._as_list(data, "recordings", "items", "data") if isinstance(r, dict)]

    async def async_play_recording(self, device_id: str, name: str) -> dict[str, Any]:
        """换取录像的可播放地址（令牌只在后端使用，url 返回给前端）。

        返回 {url, profile, stream_name, container, device_id, name}。
        403 → CameraHubAuthError；400/502/503 → CameraHubPlaybackError（优雅降级）。
        """
        if not name:
            return {}
        data = await self._request("GET", endpoint_play(device_id, name), playback=True)
        return data if isinstance(data, dict) else {}
