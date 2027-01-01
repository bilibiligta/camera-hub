"""Offline HA media regression tests. Run with python -I -B -S qa/ha_native_media_test.py."""
import asyncio
import base64
from datetime import datetime, timedelta, timezone
from enum import IntFlag
import importlib.util
from pathlib import Path
import sys
from types import ModuleType, SimpleNamespace
import unittest
from unittest.mock import AsyncMock, Mock, patch


ROOT = Path(__file__).resolve().parents[1] / "custom_components" / "camera_hub"
JPEG = b"\xff\xd8\xff\xe0frame\xff\xd9"
SDP = "v=0\r\ns=unit\r\nt=0 0\r\n"
SESSION = "a" * 32


class CoordinatorEntity:
    def __init__(self, coordinator):
        self.coordinator = coordinator

    @property
    def available(self):
        return self.coordinator.last_update_success

    def _handle_coordinator_update(self):
        self.coordinator.write_state()

    async def async_will_remove_from_hass(self):
        self.coordinator.remove()

    async def async_added_to_hass(self):
        self.coordinator.add()


class CameraEntityFeature(IntFlag):
    STREAM = 2


class Camera:
    def __init__(self):
        self.camera_initialized = True


def load_integration():
    """Import the actual package with only HA, validation decorators and HTTP mocked."""
    modules = {}

    def module(name, **attrs):
        obj = modules[name] = ModuleType(name)
        vars(obj).update(attrs)
        if "." in name:
            parent, _, child = name.rpartition(".")
            setattr(modules[parent], child, obj)
        return obj

    def identity(value):
        return value

    module("homeassistant")
    module("homeassistant.components")
    module("homeassistant.components.camera", Camera=Camera,
           CameraEntityFeature=CameraEntityFeature)
    module("homeassistant.components.button", ButtonEntity=type("ButtonEntity", (), {}))
    module("homeassistant.components.switch", SwitchEntity=type("SwitchEntity", (), {}))
    module("homeassistant.components.sensor", SensorEntity=type("SensorEntity", (), {}),
           SensorDeviceClass=SimpleNamespace(ENUM="enum", DATA_SIZE="data_size", DURATION="duration"),
           SensorStateClass=SimpleNamespace(MEASUREMENT="measurement"))
    module("homeassistant.components.binary_sensor", BinarySensorEntity=type("BinarySensorEntity", (), {}),
           BinarySensorDeviceClass=SimpleNamespace(PROBLEM="problem", RUNNING="running"))
    module("homeassistant.components.http", StaticPathConfig=object)
    module("homeassistant.components.websocket_api", async_response=identity,
           websocket_command=lambda schema: lambda fn: attach_schema(fn, schema))
    module("homeassistant.config_entries", ConfigEntry=object)
    module("homeassistant.core", HomeAssistant=object, ServiceCall=object, callback=identity)
    module("homeassistant.exceptions", ConfigEntryNotReady=Exception, HomeAssistantError=Exception)
    module("homeassistant.helpers")
    module("homeassistant.helpers.device_registry", DeviceInfo=dict)
    module("homeassistant.helpers.entity_platform", AddEntitiesCallback=object)
    module("homeassistant.helpers.aiohttp_client", async_get_clientsession=lambda hass: hass.http)
    module("homeassistant.helpers.update_coordinator", CoordinatorEntity=CoordinatorEntity,
           DataUpdateCoordinator=object, UpdateFailed=Exception)
    module("aiohttp", ClientTimeout=SimpleNamespace, ClientError=OSError, ContentTypeError=ValueError)
    module("voluptuous", Required=identity, Optional=lambda key, default=None: (key, default),
           Match=identity, Length=lambda **kw: kw, All=lambda *args: args, In=tuple,
           Schema=identity, Coerce=identity, Range=lambda **kw: kw)

    def attach_schema(fn, schema):
        fn.schema = schema
        return fn

    spec = importlib.util.spec_from_file_location("camera_hub", ROOT / "__init__.py")
    hub = importlib.util.module_from_spec(spec)
    with patch.dict(sys.modules, {**modules, "camera_hub": hub}):
        spec.loader.exec_module(hub)
        from camera_hub.camera import CameraHubCamera, async_setup_entry
        from camera_hub import button, switch, sensor, binary_sensor
    return hub, CameraHubCamera, async_setup_entry


hub, CameraHubCamera, setup_cameras = load_integration()


class Response:
    """Expose a streamed body only. Reading the whole body as JSON or text must fail."""
    def __init__(self, *chunks, mime="image/jpeg", status=200, length=None, wait=None):
        self.status, self.content_type, self.content_length = status, mime, length
        self.chunks, self.wait = chunks, wait
        self.content = self
        self.read_count = 0
        self.started = asyncio.Event()
        self.closed = False

    async def __aenter__(self):
        self.started.set()
        return self

    async def __aexit__(self, *args):
        self.closed = True

    async def iter_chunked(self, size):
        if self.wait:
            await self.wait.wait()
        for chunk in self.chunks:
            for pos in range(0, len(chunk), size):
                self.read_count += 1
                yield chunk[pos:pos + size]


class MediaTests(unittest.IsolatedAsyncioTestCase):
    def setUp(self):
        self.http = Mock()
        self.hass = SimpleNamespace(http=self.http, async_create_task=asyncio.create_task,
                                    services=Mock(), bus=Mock())
        self.auth = str(id(self))
        self.api = hub.CameraHubApi(self.hass, "/unit", self.auth)
        self.device = {"id": "门 #?", "enabled": True, "protocol": "onvif",
                       "stream_url": self.auth, "stream_ready": False,
                       "capabilities": {"talk": True, "ptz": False}}
        self.device_id = self.device["id"]
        self.root = "/unit/api/v1/embed/devices/%E9%97%A8%20%23%3F"
        entry = SimpleNamespace(async_create_background_task=lambda hass, coro, name: asyncio.create_task(coro))
        self.coordinator = SimpleNamespace(data={"devices": [self.device]}, last_update_success=True,
                                           config_entry=entry)
        self.hass.data = {hub.DOMAIN: {"entry": hub.CameraHubRuntime(self.api, self.coordinator)}}
        self.camera = CameraHubCamera(self.coordinator, self.api, self.device)
        self.camera.hass = self.hass
        self.conn = Mock(subscriptions={})
        self.conn.user = SimpleNamespace(id="admin", is_admin=True)

    def response(self, *chunks, **kwargs):
        reply = Response(*chunks, **kwargs)
        self.http.request.return_value = reply
        return reply

    def check_request(self, method, suffix):
        args, kwargs = self.http.request.call_args
        self.assertEqual(args, (method, self.root + suffix))
        self.assertFalse(kwargs["allow_redirects"])
        self.assertTrue(kwargs["headers"]["Authorization"] == "Bearer " + self.auth)
        self.assertNotIn(self.auth, str(args))
        return kwargs

    async def command(self, **changes):
        msg = {"type": "camera_hub/media", "id": 7, "device_id": self.device_id,
               "action": "offer", "payload": SDP, "recording": "", "session": SESSION}
        self.conn.reset_mock()
        await hub._media_command(self.hass, self.conn, {**msg, **changes})

    async def test_device_grants_restrict_snapshots_offers_and_talk(self):
        self.assertNotIn("granted_features", self.camera.extra_state_attributes)
        for grants in (None, "live", {}, ["live", False], [self.auth, "talk"], []):
            self.device["granted_features"] = grants
            self.assertEqual(self.camera.extra_state_attributes["granted_features"], [])
            self.assertIsNone(await self.camera.async_camera_image())
            await self.command()
            self.conn.send_error.assert_called_once()
            await self.command(action="start", payload="")
            self.conn.send_error.assert_called_once()
        self.device["granted_features"] = ["live", "live"]
        self.assertEqual(self.camera.extra_state_attributes["granted_features"], ["live"])
        await self.command(recording="clip")
        self.conn.send_error.assert_called_once()
        self.http.request.assert_not_called()
        self.response(JPEG)
        self.assertEqual(await self.camera.async_camera_image(), JPEG)

    async def test_event_grants_skip_polling_and_filter_devices(self):
        api = SimpleNamespace(async_get_devices=AsyncMock(return_value=[self.device]),
                              async_get_events=AsyncMock(return_value=[{"device_id":self.device_id},{"device_id":"other"}]))
        poll = hub.CameraHubCoordinator._async_update_data
        coordinator = SimpleNamespace(api=api, data={}, update_interval=timedelta(minutes=1))
        self.device["granted_features"] = ["live"]
        self.assertFalse((await poll(coordinator))["events_available"])
        api.async_get_events.assert_not_called()
        api.async_get_devices.return_value.append({"id":"other","granted_features":["alarm"]})
        self.assertEqual((await poll(coordinator))["events"], [{"device_id":"other"}])
        api.async_get_devices.return_value = [{"id":"legacy"}]
        self.assertEqual(len((await poll(coordinator))["events"]), 2)

    async def test_alert_scan_keeps_history_but_does_not_retrigger(self):
        self.device["granted_features"] = ["alarm"]
        now = datetime.now(timezone.utc) - timedelta(seconds=1)
        events = [
            {"device_id":self.device_id, "type":"human", "timestamp":now.isoformat().replace("+00:00", "Z")},
            {"device_id":self.device_id, "type":"human", "timestamp":(now-timedelta(hours=1)).isoformat()},
        ]
        api = SimpleNamespace(async_get_devices=AsyncMock(return_value=[self.device]),
                              async_get_events=AsyncMock(return_value=events))
        main = SimpleNamespace(api=api, data={}, update_interval=timedelta(minutes=1), last_update_success=True)
        entity = hub.binary_sensor.CameraHubDeviceAlertBinarySensor(main, "entry", self.device_id, "human")
        main.data = await hub.CameraHubCoordinator._async_update_data(main)
        self.assertTrue(entity.is_on)
        main.data = await hub.CameraHubCoordinator._async_update_data(main)
        self.assertFalse(entity.is_on)
        self.assertEqual(entity.extra_state_attributes["event_count"], 2)

    def platform_runtime(self):
        runtime = self.hass.data[hub.DOMAIN]["entry"]
        self.device["granted_features"] = ["status"]
        coordinator = object.__new__(hub.PlatformStatusCoordinator)
        runtime.platform_status = coordinator
        coordinator.runtime = runtime
        coordinator._unsupported_snapshot = None
        coordinator.data, coordinator.last_update_success = None, True
        self.coordinator.async_add_listener = Mock()
        listeners = []
        coordinator.async_add_listener = listeners.append

        def update(data):
            coordinator.data = data
            for callback in listeners:
                callback()

        async def refresh():
            update(await coordinator._async_update_data())

        coordinator.async_set_updated_data, coordinator.async_refresh = update, refresh
        return runtime, coordinator

    async def test_platform_snapshot_has_fixed_private_read_only_metrics(self):
        runtime, coordinator = self.platform_runtime()
        entry = Mock(entry_id="entry", runtime_data=runtime)
        sensors, binary = [], []
        await hub.sensor.async_setup_entry(self.hass, entry, sensors.extend)
        await hub.binary_sensor.async_setup_entry(self.hass, entry, binary.extend)
        self.assertFalse(sensors or binary)
        private = "never expose this"
        self.api._request = AsyncMock(return_value={
            "cameras_enabled":2, "stream_ready":1, "transcode_limit":0, "transcode_active":1,
            "gb_running":True, "face_ready":False, "disk_free_gib":12.25, "host_load_1m":0.12,
            "ai_startup":"permission_failed", "uptime_seconds":100, "unknown":private,
            "media_inputs":True, "disk_used_percent":101, "human_ready":"true",
            "memory_mib":float("inf"), "gb_cameras":-1, "recording":0.5, "audio_enabled":private,
        })
        await coordinator.async_refresh()
        self.api._request.assert_awaited_once_with("GET", "/api/v1/embed/status")
        self.assertEqual((len(sensors), len(binary)), (36,15))
        items = {x.key:x for x in sensors+binary}
        self.assertEqual(len(items), 51)
        self.assertEqual(len({x._attr_unique_id for x in items.values()}), 51)
        for x in items.values():
            self.assertEqual(x._attr_device_info["identifiers"], {("camera_hub", "hub")})
            self.assertEqual(x.extra_state_attributes["camera_hub_kind"], "platform_status")
            self.assertEqual(x.extra_state_attributes["metric"], x.key)
            self.assertNotIn(private, str(x.extra_state_attributes))
            self.assertFalse(hasattr(x, "async_turn_on"))
        self.assertNotIn(private, str(coordinator.data))
        self.assertEqual(items["stream_ready"].native_value, 1)
        self.assertEqual(items["cameras_enabled"].native_value, 2)
        self.assertEqual(items["transcode_limit"].native_value, 0)
        self.assertEqual(items["transcode_active"].native_value, 1)
        self.assertEqual(items["host_load_1m"].native_value, 0.12)
        self.assertIsNone(items["host_load_1m"]._attr_native_unit_of_measurement)
        self.assertTrue(items["gb_running"].is_on)
        self.assertTrue(items["face_ready"].available)
        self.assertFalse(items["face_ready"].is_on)
        self.assertEqual(items["disk_free_gib"]._attr_native_unit_of_measurement, "GiB")
        self.assertEqual(items["disk_free_gib"]._attr_state_class, "measurement")
        self.assertEqual(items["uptime_seconds"]._attr_native_unit_of_measurement, "s")
        self.assertEqual(items["ai_startup"].native_value, "权限检查失败")
        self.assertEqual(items["ai_startup"].extra_state_attributes["status_code"],"permission_failed")
        for key in ("memory_mib","gb_cameras","recording","audio_enabled","human_ready",
                    "media_inputs","disk_used_percent","disk_total_gib"):
            self.assertFalse(items[key].available)
            self.assertIsNone(items[key].value)
        self.api._request.return_value = {"ai_startup":private, "disk_used_percent":34.2, "face_ready":True}
        await coordinator.async_refresh()
        self.assertEqual((len(sensors),len(binary)), (36,15))
        self.assertTrue(items["face_ready"].is_on)
        self.assertFalse(items["ai_startup"].available)
        self.assertNotIn("status_code",items["ai_startup"].extra_state_attributes)
        self.assertFalse(items["disk_free_gib"].available)
        self.assertFalse(items["gb_running"].available)
        self.assertEqual(items["disk_used_percent"].native_value, 34.2)
        self.device["granted_features"] = ["live"]
        coordinator.access_changed()
        self.assertIsNone(coordinator.data)
        self.assertTrue(all(not x.available and x.value is None for x in items.values()))

    async def test_existing_analysis_grant_summarizes_only_local_fields(self):
        runtime, coordinator = self.platform_runtime()
        self.device["granted_features"] = ["live", "analysis_control"]
        runtime.algorithms = SimpleNamespace(last_update_success=True, data={
            self.device["id"]: {"local-motion": {"enabled": True, "status": "running"}},
            "other": {"local-motion": {"enabled": True, "status": "running"}},
        })
        await coordinator.async_refresh()
        self.assertEqual(coordinator.data["onvif_cameras"], 1)
        self.assertEqual(coordinator.data["algorithms_running"], 1)
        self.assertNotIn("disk_free_gib", coordinator.data)
        self.assertNotIn("ptz_enabled", coordinator.data)
        self.http.request.assert_not_called()
        self.device["granted_features"] = ["live"]
        coordinator.access_changed()
        self.assertIsNone(coordinator.data)

    async def test_platform_status_requires_explicit_access_and_handles_old_server(self):
        runtime, coordinator = self.platform_runtime()
        self.device.pop("granted_features")
        await coordinator.async_refresh()
        for grants in ([], None, ["live","record"], ["status","invalid"]):
            self.device["granted_features"] = grants
            await coordinator.async_refresh()
        self.http.request.assert_not_called()
        self.device["granted_features"] = ["live","status"]
        self.response(status=404)
        await coordinator.async_refresh()
        await coordinator.async_refresh()
        self.http.request.assert_called_once()
        self.assertIsNone(coordinator.data)
        self.coordinator.data = dict(self.coordinator.data)

        async def revoke(*args):
            self.device["granted_features"] = ["live"]
            return {"cameras_enabled":2}

        self.api._request = AsyncMock(side_effect=revoke)
        await coordinator.async_refresh()
        self.assertIsNone(coordinator.data)
        self.api._request.assert_awaited_once()
        self.device["granted_features"] = ["status"]
        self.api._request.side_effect = None
        self.api._request.return_value = ["not an object"]
        with self.assertRaisesRegex(Exception, "无法读取平台状态"):
            await coordinator.async_refresh()

    def algorithm_runtime(self):
        runtime = self.hass.data[hub.DOMAIN]["entry"]
        self.device["granted_features"] = ["analysis_control"]
        coordinator = object.__new__(hub.AlgorithmCoordinator)
        coordinator.runtime, runtime.algorithms = runtime, coordinator
        coordinator._lock, coordinator._unsupported_snapshot = asyncio.Lock(), None
        coordinator.data, coordinator.last_update_success = {}, True
        listeners = []
        coordinator.async_add_listener = listeners.append
        self.coordinator.async_add_listener = Mock()

        def update(data):
            coordinator.data = data
            for callback in listeners:
                callback()

        async def refresh():
            update(await coordinator._async_update_data())

        coordinator.async_set_updated_data, coordinator.async_refresh = update, refresh
        return runtime, coordinator

    async def test_algorithm_batch_reads_selective_writes_and_shared_status(self):
        runtime, coordinator = self.algorithm_runtime()
        entry = Mock(entry_id="entry", runtime_data=runtime)
        switches, sensors = [], []
        await hub.switch.async_setup_entry(self.hass, entry, lambda entities, update=False: switches.extend(entities))
        await hub.sensor.async_setup_entry(self.hass, entry, sensors.extend)
        available = {"enabled":True,"status":"native"}
        pending = {"enabled":True,"status":"unavailable","internal":self.auth}
        unselected = {"enabled":False,"status":"disabled"}
        self.api._request = AsyncMock(return_value={"devices": {
            self.device_id: {"local-motion":available,"local-face":pending,
                             "local-human":{"enabled":"true","status":"running"},
                             "local-sound":{"enabled":True,"status":self.auth},
                             "unknown":available},
            "other":{"local-motion":available}}})
        await coordinator.async_refresh()
        self.api._request.assert_awaited_once_with("GET", "/api/v1/embed/algorithms")
        self.assertEqual(list(coordinator.data), [self.device_id])
        self.assertNotIn(self.auth, str(coordinator.data))
        motion, face = [s for s in switches if isinstance(s,hub.switch.AlgorithmSwitch)]
        self.assertEqual(len(sensors), 2)
        self.assertEqual([s.native_value for s in sensors], ["原生告警覆盖","模型未就绪"])
        self.assertTrue(face.available and motion.available and motion.is_on and face.is_on)
        self.assertNotEqual(face._attr_unique_id, sensors[1]._attr_unique_id)
        self.assertTrue(face._attr_name.endswith("算法开关"))
        self.assertTrue(sensors[1]._attr_name.endswith("运行状态"))
        self.api._request.return_value = unselected
        await motion.async_turn_off()
        self.api._request.assert_awaited_with("PUT", self.root.removeprefix("/unit")+"/algorithms/local-motion",
                                            json_body={"enabled":False})
        self.assertFalse(motion.is_on)
        self.assertTrue(face.is_on)
        self.assertEqual(sensors[0].extra_state_attributes["status_code"], "disabled")
        with self.assertRaises(hub.HomeAssistantError):
            await motion.async_turn_on()
        self.assertFalse(motion.is_on)
        self.api._request.return_value = {"enabled":True, "status":"paused"}
        await motion.async_turn_on()
        self.assertTrue(motion.is_on)
        self.assertEqual(sensors[0].native_value, "已暂停")
        self.api._request.return_value = {"devices": {self.device_id: {"local-face":unselected}}}
        await coordinator.async_refresh()
        self.assertFalse(face.is_on)
        self.assertFalse(motion.available or sensors[0].available)
        self.assertEqual(len(sensors), 2)
        # The old device-level switch is still the same entity.
        self.assertEqual(switches[0]._attr_unique_id, "camera_hub_analysis_control_"+self.device_id)

    async def test_algorithm_grants_legacy_server_and_revoke_during_write(self):
        runtime, coordinator = self.algorithm_runtime()
        reply = {"enabled":True,"status":"running"}
        self.device.pop("granted_features")
        await coordinator.async_refresh()
        self.device["granted_features"] = ["algo"]
        await coordinator.async_refresh()
        self.http.request.assert_not_called()
        self.device["granted_features"] = ["analysis_control"]
        self.response(status=404)
        await coordinator.async_refresh()
        await coordinator.async_refresh()
        self.http.request.assert_called_once()
        self.assertFalse(coordinator.data)
        self.coordinator.data = dict(self.coordinator.data)
        self.api._request = AsyncMock(return_value={"devices":{self.device_id:{"local-cry":reply}}})
        await coordinator.async_refresh()
        self.assertTrue(coordinator.data)

        async def revoke(*args, **kwargs):
            self.device["granted_features"] = []
            return {"enabled":False,"status":"disabled"}

        self.api._request.side_effect = revoke
        with self.assertRaises(hub.HomeAssistantError):
            await coordinator.async_set(self.device_id, "local-cry", False)
        with self.assertRaises(hub.HomeAssistantError):
            await coordinator.async_set(self.device_id, "local-cry", False)
        with self.assertRaises(hub.CameraHubApiError):
            await self.api.async_set_algorithm(self.device_id, "../talk", False)
        self.assertEqual(self.api._request.await_count, 2)
        self.assertTrue(coordinator.data[self.device_id]["local-cry"]["enabled"])
        await coordinator.async_refresh()
        self.assertFalse(coordinator.data)

    async def test_read_only_devices_do_not_create_or_poll_controls(self):
        runtime = self.hass.data[hub.DOMAIN]["entry"]
        runtime.api = AsyncMock()
        self.device.update(capabilities=["record","talk","ptz"], granted_features=["live"])
        callbacks, buttons, switches, sensors = [], [], [], []
        self.coordinator.async_add_listener = callbacks.append
        entry = Mock(entry_id="entry", runtime_data=runtime)
        await hub.button.async_setup_entry(self.hass, entry, buttons.extend)
        await hub.switch.async_setup_entry(self.hass, entry, lambda items, update: switches.extend(items))
        await hub.sensor.async_setup_entry(self.hass, entry, sensors.extend)
        await hub.binary_sensor.async_setup_entry(self.hass, entry, sensors.extend)
        self.assertFalse(buttons or switches)
        self.assertFalse(sensors)
        self.device["granted_features"] = ["alarm", "ptz", "record_control"]
        for sync in callbacks:
            sync()
            sync()
        self.assertEqual(len(buttons), 6)
        self.assertEqual([s.kind for s in switches], ["record_control"])
        self.assertTrue(any(hasattr(s,"_device_id") and s.available for s in sensors))
        await buttons[0].async_press()
        await switches[0].async_update()
        runtime.api.async_ptz.assert_awaited_once()
        runtime.api.async_control.assert_awaited_once()
        self.device["granted_features"] = []
        self.assertFalse(buttons[0].available)
        self.assertFalse(any(hasattr(s,"_device_id") and s.available for s in sensors))
        await buttons[0].async_press()
        await switches[0].async_update()
        self.assertFalse(switches[0]._attr_available)
        with self.assertRaises(hub.HomeAssistantError):
            await switches[0].async_turn_on()
        runtime.api.async_control.assert_awaited_once()
        runtime.api.async_ptz.assert_awaited_once()

    async def test_entity_setup_idle_and_profile_discovery(self):
        self.coordinator.async_add_listener = Mock()
        entry, add = Mock(entry_id="entry"), Mock()
        await setup_cameras(self.hass, entry, add)
        camera, = add.call_args.args[0]
        self.coordinator.async_add_listener.call_args.args[0]()
        add.assert_called_once()
        self.assertTrue(camera.camera_initialized and camera.available)
        self.assertFalse(camera.is_streaming)
        self.assertFalse(camera._attr_supported_features)
        self.assertIsNone(await camera.stream_source())
        self.assertEqual(camera.extra_state_attributes["stream_profiles"], ["main"])
        self.device["sub_stream_url"] = self.auth
        attrs = camera.extra_state_attributes
        self.assertEqual(attrs["stream_profiles"], ["main", "sub"])
        self.assertEqual(attrs["capabilities"], ["talk"])
        self.assertNotIn(self.auth, str(attrs))
        self.device.update(sub_stream_url=" ", capabilities=["audio", "ptz"])
        self.assertEqual(camera.extra_state_attributes["stream_profiles"], ["main"])
        self.assertEqual(camera.extra_state_attributes["capabilities"], ["audio", "ptz"])
        self.http.request.assert_not_called()

    async def test_unavailable_devices_do_not_request_images(self):
        for enabled, online, success in ((False, True, True), (True, False, True), (True, True, False)):
            self.device.update(enabled=enabled, online=online)
            self.coordinator.last_update_success = success
            self.assertFalse(self.camera.available)
            self.assertIsNone(await self.camera.async_camera_image())
        self.coordinator.last_update_success = True
        self.coordinator.data["devices"].clear()
        self.assertFalse(self.camera.available)
        self.assertIsNone(await self.camera.async_camera_image())
        self.http.request.assert_not_called()

    async def test_single_flight_jpeg_no_persistent_cache(self):
        gate = asyncio.Event()
        reply = self.response(JPEG[:1], JPEG[1:], wait=gate)
        tasks = [asyncio.create_task(self.camera.async_camera_image(160, 90)) for _ in range(8)]
        await asyncio.wait_for(reply.started.wait(), 1)
        tasks[0].cancel()
        gate.set()
        results = await asyncio.gather(*tasks, return_exceptions=True)
        self.assertIsInstance(results[0], asyncio.CancelledError)
        self.assertEqual(results[1:], [JPEG] * 7)
        self.http.request.assert_called_once()
        kwargs = self.check_request("GET", "/snapshot")
        self.assertEqual(kwargs["headers"]["Accept"], "image/jpeg")
        self.assertTrue(reply.closed)
        self.response(status=403)
        self.assertIsNone(await self.camera.async_camera_image())
        self.assertEqual(self.http.request.call_count, 2)

    async def test_last_waiter_cancels_and_removed_device_discards_late_frame(self):
        gate = asyncio.Event()
        reply = self.response(JPEG, wait=gate)
        task = asyncio.create_task(self.camera.async_camera_image())
        await asyncio.wait_for(reply.started.wait(), 1)
        task.cancel()
        with self.assertRaises(asyncio.CancelledError):
            await task
        await asyncio.sleep(0)
        self.assertTrue(reply.closed)
        reply = self.response(JPEG, wait=gate)
        task = asyncio.create_task(self.camera.async_camera_image())
        await asyncio.wait_for(reply.started.wait(), 1)
        self.coordinator.data["devices"].clear()
        gate.set()
        self.assertIsNone(await task)
        self.assertEqual(self.http.request.call_count, 2)

    async def test_unload_closes_snapshot_and_readd_fetches_fresh_image(self):
        self.coordinator.remove, self.coordinator.add = Mock(), Mock()
        reply = self.response(JPEG, wait=asyncio.Event())
        reader = asyncio.create_task(self.camera.async_camera_image())
        await asyncio.wait_for(reply.started.wait(), 1)
        await asyncio.wait_for(self.camera.async_will_remove_from_hass(), 1)
        self.coordinator.remove.assert_called_once()
        self.assertTrue(reply.closed)
        self.assertIsNone(await asyncio.wait_for(reader, 1))
        self.assertIsNone(await asyncio.wait_for(self.camera.async_camera_image(), 1))
        self.http.request.assert_called_once()
        await self.camera.async_added_to_hass()
        self.coordinator.add.assert_called_once()
        self.response(JPEG)
        self.assertEqual(await self.camera.async_camera_image(), JPEG)

    async def test_device_revoked_then_restored_does_not_reuse_pending_snapshot(self):
        self.coordinator.write_state = Mock()
        old = self.response(JPEG, wait=asyncio.Event())
        readers = [asyncio.create_task(self.camera.async_camera_image()) for _ in range(2)]
        await asyncio.wait_for(old.started.wait(), 1)
        self.coordinator.data["devices"].clear()
        self.camera._handle_coordinator_update()
        self.coordinator.data["devices"].append(self.device)
        self.camera._handle_coordinator_update()
        self.assertEqual(self.coordinator.write_state.call_count, 2)
        fresh = self.response(JPEG, wait=asyncio.Event())
        current = asyncio.create_task(self.camera.async_camera_image())
        await asyncio.wait_for(fresh.started.wait(), 1)
        self.assertEqual(await asyncio.wait_for(asyncio.gather(*readers), 1), [None, None])
        self.assertTrue(old.closed)
        self.assertFalse(fresh.closed)
        fresh.wait.set()
        self.assertEqual(await current, JPEG)
        self.assertEqual(self.http.request.call_count, 2)

    async def test_offline_and_reader_cancellation_in_same_cycle(self):
        self.coordinator.write_state = Mock()
        reply = self.response(JPEG, wait=asyncio.Event())
        reader = asyncio.create_task(self.camera.async_camera_image())
        await asyncio.wait_for(reply.started.wait(), 1)
        self.device["online"] = False
        self.camera._handle_coordinator_update()
        reader.cancel()
        with self.assertRaises(asyncio.CancelledError):
            await reader
        self.assertTrue(reply.closed)

    async def test_image_limit_and_rejections(self):
        limit = 1 << 20
        full = JPEG[:-2] + bytes(limit - len(JPEG)) + JPEG[-2:]
        self.response(full, length=limit)
        self.assertTrue(await self.camera.async_camera_image() == full)
        for params in ({"status": 401}, {"status": 403}, {"status": 302}, {"status": 204},
                       {"status": 502}, {"mime": "text/html"}, {"length": limit + 1}):
            reply = self.response(JPEG, **params)
            self.assertIsNone(await self.camera.async_camera_image())
            self.assertTrue(reply.closed and not reply.read_count)
        self.response(JPEG, length=len(JPEG) + 1)
        self.assertIsNone(await self.camera.async_camera_image())
        for invalid in (b"", b"non-image", JPEG[:-1], full + b"x"):
            self.response(invalid)
            self.assertIsNone(await self.camera.async_camera_image())
        self.http.request.side_effect = asyncio.TimeoutError(self.auth)
        self.assertIsNone(await self.camera.async_camera_image())

    async def test_live_and_recording_offers(self):
        schema = hub._media_command.schema
        self.assertEqual(schema[("profile", "main")], ("main", "sub"))
        self.assertEqual(schema[("payload", "")], (str, {"max": 524288}))
        self.assertEqual(schema[("recording", "")], (str, {"max": 255}))
        self.assertEqual(schema["device_id"], (str, {"min": 1, "max": 128}))
        self.assertEqual(schema["action"], ("offer", "start", "audio", "stop"))
        self.assertRegex(SESSION, schema["session"][1])
        for invalid in (SESSION + "\n", SESSION.upper(), SESSION[:-1], "z" * 32):
            self.assertNotRegex(invalid, schema["session"][1])
        for fields, suffix in (({}, "/webrtc"), ({"profile": "main"}, "/webrtc"),
                               ({"profile": "sub"}, "/webrtc?profile=sub"),
                               ({"profile": "sub", "recording": "clip #.mp4"},
                                "/recordings/clip%20%23.mp4/webrtc")):
            self.response(SDP.encode(), mime="application/sdp")
            await self.command(**fields)
            self.conn.send_result.assert_called_once_with(7, SDP)
            kwargs = self.check_request("POST", suffix)
            self.assertEqual(kwargs["data"], SDP)
        self.assertEqual(await self.api.async_media(self.device_id, "offer", SDP, SESSION), SDP)
        self.check_request("POST", "/webrtc")

    async def test_reloaded_entry_does_not_receive_old_offer_answer(self):
        gate = asyncio.Event()
        reply = self.response(SDP.encode(), mime="application/sdp", wait=gate)
        pending = asyncio.create_task(self.command())
        await asyncio.wait_for(reply.started.wait(), 1)
        self.hass.data[hub.DOMAIN]["entry"] = hub.CameraHubRuntime(self.api, self.coordinator)
        gate.set()
        await asyncio.wait_for(pending, 1)
        self.conn.send_result.assert_not_called()
        self.conn.send_error.assert_called_once()
        self.assertTrue(reply.closed)

    async def test_permissions_and_invalid_inputs(self):
        self.conn.user.is_admin = False
        await self.command(profile="sub")
        self.conn.send_error.assert_called_once()
        self.conn.user.is_admin = True
        await self.command(device_id="unknown")
        self.conn.send_error.assert_called_once()
        for profile in ("", "SUB", "sub&extra", None, False, []):
            await self.command(profile=profile)
            self.conn.send_error.assert_called_once()
            with self.assertRaises(hub.CameraHubApiError):
                await self.api.async_media(self.device_id, "offer", SDP, SESSION, profile=profile)
        for device in ("", " ", ".", "..", "\ud800", "x" * 129):
            with self.assertRaises(hub.CameraHubApiError):
                await self.api.async_get_snapshot(device)
            with self.assertRaises(hub.CameraHubApiError):
                await self.api.async_media(device, "offer", SDP, SESSION)
        for recording in ("..", ".", "\ud800", "x" * 256):
            with self.assertRaises(hub.CameraHubApiError):
                await self.api.async_media(self.device_id, "offer", SDP, SESSION, recording)
        for action, body, session in (("other", "", SESSION), ("start", "", SESSION + "\n"),
                                      ("audio", "", SESSION), ("audio", "x" * 2137, SESSION)):
            with self.assertRaises(hub.CameraHubApiError):
                await self.api.async_media(self.device_id, action, body, session)
        for body in ("", " ", "\ud800", "界" * 180000, "x" * 524289):
            with self.assertRaises(hub.CameraHubApiError):
                await self.api.async_media(self.device_id, "offer", body, SESSION)
        self.http.request.assert_not_called()

    async def test_no_error_details_or_non_sdp_responses(self):
        for params in ({"status": 403}, {"status": 500}, {"status": 302}, {"mime": "text/html"},
                       {"mime": "application/sdp"}, {"mime": "application/sdp", "length": 524289}):
            self.response(self.auth.encode(), **params)
            await self.command()
            self.conn.send_result.assert_not_called()
            self.conn.send_error.assert_called_once()
            self.assertNotIn(self.auth, str(self.conn.send_error.call_args))
        self.http.request.side_effect = OSError(self.auth)
        with self.assertRaises(hub.CameraHubConnectionError) as error:
            await self.api.async_get_snapshot(self.device_id)
        self.assertNotIn(self.auth, str(error.exception))

    async def test_talk_unaffected_and_session_per_connection(self):
        self.response(status=204)
        sessions = []
        audio = base64.b64encode(bytes(320)).decode()
        for action in ("start", "audio", "stop"):
            await self.command(action=action, payload=audio if action == "audio" else "", profile="sub")
            self.conn.send_result.assert_called_once_with(7, None)
            body = self.check_request("POST", "/talk")["json"]
            self.assertNotIn("profile", body)
            self.assertEqual(body.get("audio"), audio if action == "audio" else None)
            sessions.append(body["session"])
        self.assertEqual(len(set(sessions)), 1)
        self.assertNotEqual(sessions[0], SESSION)
        other = Mock(user=self.conn.user, subscriptions={})
        await hub._media_command(self.hass, other, dict(id=8, device_id=self.device_id,
                                 action="start", session=SESSION, recording="", payload=""))
        self.assertNotEqual(self.check_request("POST", "/talk")["json"]["session"], sessions[0])

    async def test_recording_event_only_contains_public_metadata(self):
        self.hass.services.has_service.return_value = False
        hub._async_register_services(self.hass)
        handler = next(c.args[2] for c in self.hass.services.async_register.call_args_list
                       if c.args[1] == hub.SERVICE_PLAY_RECORDINGS)
        public = {"device_id": self.device_id, "name": "clip.mp4", "size": 10}
        self.api.async_get_recordings = AsyncMock(return_value=[
            {**public, "url": self.auth, "play_url": self.auth, "private": self.auth},
            {"device_id": "other", "name": "unrelated.mp4"}])
        await handler(SimpleNamespace(data={"device_id": self.device_id}))
        self.http.request.assert_not_called()
        event = self.hass.bus.async_fire.call_args.args[1]
        self.assertEqual(event["recordings"], [public])
        self.assertEqual(event["playing"], public)


if __name__ == "__main__":
    unittest.main()
