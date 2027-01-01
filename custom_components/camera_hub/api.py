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
import re
from typing import Any

import aiohttp

from homeassistant.core import HomeAssistant
from homeassistant.helpers.aiohttp_client import async_get_clientsession

from .const import (
    ALGORITHM_LABELS,
    ALGORITHM_STATES,
    ENDPOINT_ALGORITHMS,
    ENDPOINT_STATUS,
    endpoint_algorithm,
    DEFAULT_TIMEOUT,
    ENDPOINT_DEVICES,
    ENDPOINT_EVENTS,
    MAX_PTZ_DURATION_MS,
    MAX_SDP_BYTES,
    MAX_SNAPSHOT_BYTES,
    MIN_PTZ_DURATION_MS,
    PTZ_DIRECTIONS,
    STREAM_PROFILES,
    endpoint_play,
    endpoint_ptz,
    endpoint_recordings,
    endpoint_snapshot,
    endpoint_stream,
    endpoint_talk,
    endpoint_webrtc,
)


class CameraHubApiError(Exception):
    """camera-hub API 通用错误。"""


class CameraHubAuthError(CameraHubApiError):
    """鉴权失败或功能被屏蔽（401/403），调用方应优雅降级。"""


class CameraHubConnectionError(CameraHubApiError):
    """连接失败或超时。"""


class CameraHubStatusUnsupported(CameraHubApiError):
    """An older server may not expose platform metrics."""


class CameraHubAlgorithmsUnsupported(CameraHubApiError):
    """The installed server predates the per-device algorithm endpoint."""


def _algorithm_state(value):
    if not isinstance(value, dict) or not isinstance(value.get("enabled"), bool):
        raise CameraHubApiError("算法开关状态无效")
    status = value.get("status")
    if not isinstance(status, str) or status not in ALGORITHM_STATES:
        raise CameraHubApiError("算法运行状态无效")
    return {"enabled": value["enabled"], "status": status}


class CameraHubPlaybackError(CameraHubApiError):
    """旧版回放接口暂不可用。"""


def _check_media_id(device_id: str) -> None:
    """保持与 WebSocket 长度限制一致，排除无法编码成普通路径段的点目录。"""
    if (
        not isinstance(device_id, str)
        or not device_id.strip()
        or not device_id.isprintable()
        or len(device_id) > 128
        or device_id in (".", "..")
    ):
        raise CameraHubApiError("设备标识无效")


async def _read_media(response: aiohttp.ClientResponse, mime: str, limit: int) -> bytes:
    """按实际字节数限制响应，兼容无 Content-Length 的分块传输。"""
    if response.status != 200 or response.content_type != mime:
        raise CameraHubApiError("媒体响应格式不正确")
    if response.content_length is not None and response.content_length > limit:
        raise CameraHubApiError("媒体响应超出上限")
    data = bytearray()
    async for chunk in response.content.iter_chunked(64 * 1024):
        if len(data) + len(chunk) > limit:
            raise CameraHubApiError("媒体响应超出上限")
        data.extend(chunk)
    if response.content_length is not None and len(data) != response.content_length:
        raise CameraHubApiError("媒体响应不完整")
    return bytes(data)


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
        snapshot: bool = False,
    ) -> Any:
        """发起一次带令牌的请求，统一处理鉴权/超时/非 2xx。

        playback=True 时把 400/502/503 映射为 CameraHubPlaybackError（回放暂不可用）。
        """
        session = async_get_clientsession(self._hass)
        headers = {"Accept": "application/json"}
        timeout = self._timeout
        if snapshot:
            headers["Accept"] = "image/jpeg"
            # 后端允许冷启动和排队合计 12 秒。
            timeout = aiohttp.ClientTimeout(total=15)
        elif offer is not None:
            headers["Accept"] = headers["Content-Type"] = "application/sdp"
            timeout = aiohttp.ClientTimeout(total=25)
        if snapshot or offer is not None:
            headers["Accept-Encoding"] = "identity"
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
                auto_decompress=not snapshot and offer is None,
                timeout=timeout,
            ) as resp:
                if resp.status in (401, 403):
                    # 不打印响应正文，避免泄露后端内部信息；不重试。
                    raise CameraHubAuthError(
                        f"camera-hub 拒绝访问（HTTP {resp.status}），功能可能被屏蔽"
                    )
                if path == ENDPOINT_STATUS and resp.status == 404:
                    raise CameraHubStatusUnsupported("平台版本不支持状态查询")
                if path == ENDPOINT_ALGORITHMS and resp.status == 404:
                    raise CameraHubAlgorithmsUnsupported("平台版本不支持逐项算法查询")
                if playback and resp.status in (400, 502, 503):
                    raise CameraHubPlaybackError(f"录像回放暂不可用（HTTP {resp.status}）")
                if not 200 <= resp.status < 300:
                    # 错误正文和连接异常可能包含后端地址，不能转发给 HA。
                    raise CameraHubApiError(f"camera-hub 返回 HTTP {resp.status}")
                if snapshot:
                    image = await _read_media(resp, "image/jpeg", MAX_SNAPSHOT_BYTES)
                    if not image.startswith(b"\xff\xd8\xff") or not image.endswith(b"\xff\xd9"):
                        raise CameraHubApiError("静态图格式不正确")
                    return image
                if offer is not None:
                    answer = await _read_media(resp, "application/sdp", MAX_SDP_BYTES)
                    if not answer.startswith((b"v=0\r\n", b"v=0\n")):
                        raise CameraHubApiError("媒体协商响应无效")
                    return answer.decode("utf-8")
                if resp.status == 204:
                    return None
                try:
                    return await resp.json(content_type=None)
                except (ValueError, aiohttp.ContentTypeError):
                    # 容错：后端偶尔返回纯文本/空体，按文本兜底
                    return (await resp.text()) or None
        except (aiohttp.ClientError, asyncio.TimeoutError, UnicodeError):
            raise CameraHubConnectionError("无法获取 camera-hub 响应") from None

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

    async def async_get_platform_status(self) -> dict[str, Any]:
        payload = await self._request("GET", ENDPOINT_STATUS)
        if not isinstance(payload, dict):
            raise CameraHubApiError("平台状态响应无效")
        return payload

    async def async_get_algorithms(self) -> dict[str, dict[str, dict[str, Any]]]:
        payload = await self._request("GET", ENDPOINT_ALGORITHMS)
        if not isinstance(payload, dict) or not isinstance(payload.get("devices"), dict):
            raise CameraHubApiError("算法列表无效")
        result = {}
        for key, algorithms in payload["devices"].items():
            if not isinstance(algorithms, dict):
                continue
            states = {}
            for kind, value in algorithms.items():
                if kind in ALGORITHM_LABELS:
                    try:
                        states[kind] = _algorithm_state(value)
                    except CameraHubApiError:
                        # Do not project invalid responses as a disabled algorithm.
                        continue
            if states:
                result[key] = states
        return result

    async def async_set_algorithm(self, device_id: str, kind: str, enabled: bool) -> dict[str, Any]:
        _check_media_id(device_id)
        if kind not in ALGORITHM_LABELS or not isinstance(enabled, bool):
            raise CameraHubApiError("算法设置无效")
        state = _algorithm_state(await self._request(
            "PUT", endpoint_algorithm(device_id, kind), json_body={"enabled": enabled}
        ))
        if state["enabled"] != enabled:
            raise CameraHubApiError("平台未确认算法开关")
        return state

    async def async_get_events(self) -> list[dict[str, Any]]:
        """获取事件列表。"""
        data = await self._request("GET", ENDPOINT_EVENTS)
        return [e for e in self._as_list(data, "events", "items", "data") if isinstance(e, dict)]

    async def async_get_snapshot(self, device_id: str) -> bytes:
        """仅通过已鉴权的后端请求取得 JPEG，不解析流地址。"""
        _check_media_id(device_id)
        return await self._request("GET", endpoint_snapshot(device_id), snapshot=True)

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

    async def async_media(
        self, device_id: str, action: str, payload: str, session: str,
        recording: str = "", profile: str = "main",
    ) -> Any:
        """只有实时预览的子码流请求需要附加 profile。"""
        _check_media_id(device_id)
        if profile not in STREAM_PROFILES or action not in ("offer", "start", "audio", "stop"):
            raise CameraHubApiError("媒体操作或码流无效")
        if not isinstance(payload, str) or len(payload) > MAX_SDP_BYTES:
            raise CameraHubApiError("媒体请求无效")
        if action == "offer":
            try:
                size = len(payload) if payload.isascii() else len(payload.encode("utf-8"))
            except UnicodeEncodeError:
                raise CameraHubApiError("媒体协商请求无效") from None
            if size > MAX_SDP_BYTES or not payload.strip():
                raise CameraHubApiError("媒体协商请求无效")
            if (
                not isinstance(recording, str)
                or len(recording) > 255
                or not recording.isprintable()
                or recording in (".", "..")
            ):
                raise CameraHubApiError("录像名称无效")
            path = endpoint_webrtc(device_id, recording)
            if not recording and profile == "sub":
                path += "?profile=sub"
            return await self._request("POST", path, offer=payload)
        if not isinstance(session, str) or not re.fullmatch(r"[0-9a-f]{32}", session):
            raise CameraHubApiError("对讲会话无效")
        body = {"action": action, "session": session}
        if action == "audio":
            if not payload or len(payload) > 2136:
                raise CameraHubApiError("对讲音频长度无效")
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
        """兼容旧版后端查询。返回值不能直接传递至 HA 事件或卡片。

        返回 {url, profile, stream_name, container, device_id, name}。
        403 → CameraHubAuthError；400/502/503 → CameraHubPlaybackError（优雅降级）。
        """
        if not name:
            return {}
        data = await self._request("GET", endpoint_play(device_id, name), playback=True)
        return data if isinstance(data, dict) else {}
