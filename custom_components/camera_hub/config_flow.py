"""Camera Hub 配置流程。

安全边界（SEC）：
- 嵌入令牌在配置流程里填写一次，随后存入 HA 的 config entry（由 HA 后端保管）；
  表单不回显令牌、不写日志、不放进 title，后续实体/卡片都从 config entry 间接使用。
- 连接验证只发一次只读 GET /embed/devices，不执行任何执行器动作。
"""
from __future__ import annotations

import logging
from typing import Any

import voluptuous as vol

from homeassistant.config_entries import ConfigFlow, OptionsFlow
from homeassistant.core import callback
from homeassistant.helpers.selector import TextSelector, TextSelectorConfig, TextSelectorType

from .api import (
    CameraHubApi,
    CameraHubApiError,
    CameraHubAuthError,
    CameraHubConnectionError,
)
from .const import (
    CONF_BASE_URL,
    CONF_SCAN_INTERVAL,
    CONF_TOKEN,
    DEFAULT_SCAN_INTERVAL_MINUTES,
    DOMAIN,
)

_LOGGER = logging.getLogger(__name__)


class CameraHubConfigFlow(ConfigFlow, domain=DOMAIN):
    """添加集成：填地址 + 嵌入令牌 + 可选扫描间隔。"""

    VERSION = 1

    async def async_step_reconfigure(self, user_input: dict[str, Any] | None = None):
        """Validate a replacement token against the existing hub before reloading."""
        entry = self._get_reconfigure_entry()
        errors = {}
        if user_input is not None:
            token = user_input[CONF_TOKEN].strip()
            try:
                if not token:
                    raise CameraHubAuthError("empty")
                await CameraHubApi(self.hass, entry.data[CONF_BASE_URL], token).async_validate()
            except CameraHubAuthError:
                errors["base"] = "invalid_auth"
            except CameraHubConnectionError:
                errors["base"] = "cannot_connect"
            except CameraHubApiError:
                errors["base"] = "unknown"
            else:
                return self.async_update_reload_and_abort(
                    entry, data_updates={CONF_TOKEN: token}
                )
        return self.async_show_form(
            step_id="reconfigure",
            data_schema=vol.Schema({
                vol.Required(CONF_TOKEN): TextSelector(TextSelectorConfig(type=TextSelectorType.PASSWORD))
            }),
            errors=errors,
        )

    async def async_step_user(self, user_input: dict[str, Any] | None = None):
        """用户手动添加集成。"""
        errors: dict[str, str] = {}

        if user_input is not None:
            base_url = str(user_input[CONF_BASE_URL]).strip().rstrip("/")
            token = str(user_input[CONF_TOKEN]).strip()

            # SEC：令牌仅用于本次验证与后续 config entry 存储，不参与任何日志
            api = CameraHubApi(self.hass, base_url, token)
            try:
                await api.async_validate()
            except CameraHubAuthError:
                errors["base"] = "invalid_auth"
            except CameraHubConnectionError:
                errors["base"] = "cannot_connect"
            except CameraHubApiError:
                errors["base"] = "unknown"
            else:
                # 同一地址只允许配置一次，避免重复拉取/重复实体
                await self.async_set_unique_id(base_url)
                self._abort_if_unique_id_configured()

                return self.async_create_entry(
                    title="Camera Hub",
                    data={CONF_BASE_URL: base_url, CONF_TOKEN: token},
                    options={
                        CONF_SCAN_INTERVAL: int(
                            user_input.get(CONF_SCAN_INTERVAL, DEFAULT_SCAN_INTERVAL_MINUTES)
                        )
                    },
                )

        return self.async_show_form(
            step_id="user",
            data_schema=vol.Schema(
                {
                    vol.Required(
                        CONF_BASE_URL,
                        description={"suggested_value": "http://10.0.0.5:8020"},
                    ): str,
                    vol.Required(CONF_TOKEN): str,
                    vol.Optional(
                        CONF_SCAN_INTERVAL, default=DEFAULT_SCAN_INTERVAL_MINUTES
                    ): vol.All(vol.Coerce(int), vol.Range(min=1, max=1440)),
                }
            ),
            errors=errors,
        )

    @staticmethod
    @callback
    def async_get_options_flow(config_entry):
        """返回 options flow（仅调整扫描间隔，不触碰令牌）。"""
        return CameraHubOptionsFlowHandler(config_entry)


class CameraHubOptionsFlowHandler(OptionsFlow):
    """集成选项：扫描间隔（分钟）。令牌不可在此查看或修改。"""

    def __init__(self, config_entry=None) -> None:
        self._config_entry = config_entry

    @property
    def _entry(self):
        # 兼容不同 HA 版本：新版 OptionsFlow 自带 config_entry 属性
        return getattr(self, "config_entry", None) or self._config_entry

    async def async_step_init(self, user_input: dict[str, Any] | None = None):
        """编辑扫描间隔。"""
        entry = self._entry
        current = (
            entry.options.get(CONF_SCAN_INTERVAL, DEFAULT_SCAN_INTERVAL_MINUTES)
            if entry is not None
            else DEFAULT_SCAN_INTERVAL_MINUTES
        )
        if user_input is not None:
            return self.async_create_entry(
                title="",
                data={CONF_SCAN_INTERVAL: int(user_input[CONF_SCAN_INTERVAL])},
            )
        return self.async_show_form(
            step_id="init",
            data_schema=vol.Schema(
                {
                    vol.Optional(CONF_SCAN_INTERVAL, default=current): vol.All(
                        vol.Coerce(int), vol.Range(min=1, max=1440)
                    )
                }
            ),
        )
