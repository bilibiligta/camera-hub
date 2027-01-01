"""HA media over loopback HTTP. Run with python -I -B qa/ha_http_test.py (aiohttp)."""
import asyncio
import base64
import json
from pathlib import Path
import runpy
from types import SimpleNamespace
import unittest
from unittest.mock import AsyncMock, Mock, patch

import aiohttp
from aiohttp import web
from aiohttp.test_utils import TestServer


fixtures = runpy.run_path(str(Path(__file__).with_name("ha_native_media_test.py")))
hub = fixtures["hub"]
SDP = fixtures["SDP"]
JPEG = fixtures["JPEG"]


class HttpTests(unittest.IsolatedAsyncioTestCase):
    async def asyncSetUp(self):
        self.started = asyncio.Event()
        self.release = asyncio.Event()
        self.requests = []
        app = web.Application()
        app.router.add_route("*", "/{path:.*}", self.serve)
        server = TestServer(app)
        await server.start_server()
        self.addAsyncCleanup(server.close)
        self.addCleanup(self.release.set)
        # A leaked response blocks the next request on this single connection pool.
        client = aiohttp.ClientSession(connector=aiohttp.TCPConnector(limit=1))
        self.addAsyncCleanup(client.close)
        replace = patch.object(hub.api, "aiohttp", aiohttp)
        replace.start()
        self.addCleanup(replace.stop)
        self.entry = SimpleNamespace(entry_id="entry", async_create_background_task=self.create_task)
        self.tasks = set()
        self.hass = SimpleNamespace(http=client, services=Mock(), async_create_task=asyncio.create_task,
                                    config_entries=SimpleNamespace(async_unload_platforms=AsyncMock(return_value=True)))
        self.api = hub.CameraHubApi(self.hass, str(server.make_url("/")), str(id(self)))
        self.devices = [{"id": "门 #1"}]
        coordinator = SimpleNamespace(data={"devices": self.devices}, config_entry=self.entry)
        self.hass.data = {hub.DOMAIN: {"entry": hub.CameraHubRuntime(self.api, coordinator)}}
        self.conn = Mock(user=SimpleNamespace(id="admin", is_admin=True), subscriptions={})
        self.stopped = asyncio.Event()
        self.talk_requests = []
        self.reject_audio = False

    def create_task(self, hass, target, name):
        task = asyncio.create_task(target, name=name)
        self.tasks.add(task)
        task.add_done_callback(self.tasks.discard)
        return task

    async def serve(self, request):
        if request.headers.get("Authorization") != "Bearer " + str(id(self)):
            raise web.HTTPForbidden()
        self.requests.append((request.method, request.path_qs, await request.read()))
        if request.path == "/api/v1/embed/status":
            return web.json_response({"cameras_enabled":3, "stream_ready":2, "recording":0})
        if request.path == "/api/v1/embed/algorithms":
            return web.json_response({"devices":{"门 #1":self.algorithms}})
        if request.path == "/api/v1/embed/devices/门 #1/algorithms/local-face":
            enabled = json.loads(self.requests[-1][2])["enabled"]
            self.algorithms["local-face"] = {
                "enabled":enabled, "status":"scheduled" if enabled else "disabled",
            }
            return web.json_response(self.algorithms["local-face"])
        if request.path.endswith("/snapshot"):
            return web.Response(body=JPEG, content_type="image/jpeg")
        if request.path.endswith("/talk"):
            message = json.loads(self.requests[-1][2])
            self.talk_requests.append(message)
            if message["action"] == "start":
                self.started.set()
                await self.release.wait()
            if message["action"] == "stop":
                self.stopped.set()
            if message["action"] == "audio":
                if self.reject_audio:
                    raise web.HTTPBadGateway()
                return web.Response(status=204)
            return web.json_response({"ok": True})
        response = web.StreamResponse(headers={"Content-Type": "application/sdp"})
        await response.prepare(request)
        await response.write(SDP[:5].encode())
        self.started.set()
        await self.release.wait()
        try:
            await response.write_eof(SDP[5:].encode())
        except ConnectionError:
            pass
        return response

    async def test_platform_status_uses_one_authenticated_read(self):
        snapshot = await self.api.async_get_platform_status()
        self.assertEqual(snapshot, {"cameras_enabled":3, "stream_ready":2, "recording":0})
        self.assertEqual(self.requests, [("GET","/api/v1/embed/status",b"")])

    async def test_algorithm_controls_read_and_write_only_selected_kind(self):
        self.algorithms = {
            "local-face":{"enabled":True, "status":"running"},
            "local-motion":{"enabled":True, "status":"native"},
        }
        before = await self.api.async_get_algorithms()
        self.assertEqual(before, {"门 #1":self.algorithms})
        result = await self.api.async_set_algorithm("门 #1", "local-face", False)
        self.assertEqual(result, {"enabled":False, "status":"disabled"})
        self.assertEqual((await self.api.async_get_algorithms())["门 #1"]["local-motion"],
                         {"enabled":True, "status":"native"})
        self.assertEqual(self.requests[0][:2], ("GET", "/api/v1/embed/algorithms"))
        self.assertEqual(self.requests[1][:2], (
            "PUT", "/api/v1/embed/devices/%E9%97%A8%20%231/algorithms/local-face"
        ))
        self.assertEqual(json.loads(self.requests[1][2]), {"enabled":False})
        self.assertEqual(len(self.requests), 3)

    async def offer(self, recording=""):
        await hub._media_command(self.hass, self.conn, dict(
            id=1, device_id="门 #1", action="offer", payload=SDP, profile="sub",
            session=fixtures["SESSION"], recording=recording,
        ))

    async def talk(self, action, payload=""):
        await hub._media_command(self.hass, self.conn, dict(
            id=len(self.requests)+1, device_id="门 #1", action=action, payload=payload,
            session=fixtures["SESSION"],
        ))

    def disconnect(self):
        for key, callback in list(self.conn.subscriptions.items()):
            callback()
            del self.conn.subscriptions[key]

    async def test_talk_audio_and_stop(self):
        self.release.set()
        await self.talk("start")
        packet = base64.b64encode(bytes(160)).decode()
        await self.talk("audio", packet)
        await self.talk("stop")
        self.assertFalse(self.conn.subscriptions)
        self.disconnect()
        self.assertEqual([m["action"] for m in self.talk_requests], ["start", "audio", "stop"])
        self.assertEqual(self.talk_requests[1]["audio"], packet)
        self.assertEqual(len({m["session"] for m in self.talk_requests}), 1)
        self.assertEqual(self.conn.send_result.call_count, 3)

    async def test_disconnect_releases_talk(self):
        self.release.set()
        await self.talk("start")
        self.disconnect()
        await asyncio.wait_for(self.stopped.wait(), 2)
        await hub.async_unload_entry(self.hass, self.entry)
        self.assertEqual([m["action"] for m in self.talk_requests], ["start", "stop"])
        self.assertEqual(len({m["session"] for m in self.talk_requests}), 1)

    async def test_disconnect_during_start(self):
        pending = asyncio.create_task(self.talk("start"))
        await asyncio.wait_for(self.started.wait(), 2)
        self.disconnect()
        self.release.set()
        await asyncio.wait_for(pending, 2)
        await asyncio.wait_for(self.stopped.wait(), 2)
        self.conn.send_result.assert_not_called()
        self.assertEqual([m["action"] for m in self.talk_requests], ["start", "stop"])

    async def test_unload_releases_talk(self):
        self.release.set()
        await self.talk("start")
        self.assertTrue(await hub.async_unload_entry(self.hass, self.entry))
        self.assertFalse(self.conn.subscriptions)
        self.assertEqual([m["action"] for m in self.talk_requests], ["start", "stop"])
        self.assertEqual(len({m["session"] for m in self.talk_requests}), 1)

    async def test_failed_unload_keeps_live_talk(self):
        self.release.set()
        await self.talk("start")
        self.hass.config_entries.async_unload_platforms.return_value = False
        self.assertFalse(await hub.async_unload_entry(self.hass, self.entry))
        self.assertEqual([m["action"] for m in self.talk_requests], ["start"])
        self.assertEqual(len(self.conn.subscriptions), 1)
        await self.talk("stop")
        self.assertFalse(self.conn.subscriptions)

    async def test_failed_audio_closes_talk(self):
        self.release.set()
        await self.talk("start")
        self.reject_audio = True
        await self.talk("audio", base64.b64encode(bytes(160)).decode())
        self.conn.send_error.assert_called_once()
        self.assertEqual([m["action"] for m in self.talk_requests], ["start", "audio", "stop"])
        self.assertFalse(self.conn.subscriptions)

    async def test_permission_lost_during_talk_setup(self):
        pending = asyncio.create_task(self.talk("start"))
        await asyncio.wait_for(self.started.wait(), 2)
        self.conn.user.is_admin = False
        self.release.set()
        await asyncio.wait_for(pending, 2)
        self.conn.send_result.assert_not_called()
        self.conn.send_error.assert_called_once()
        self.assertEqual([m["action"] for m in self.talk_requests], ["start", "stop"])
        self.assertFalse(self.conn.subscriptions)

    async def test_live_and_replay(self):
        self.release.set()
        await self.offer()
        await self.offer("录像 #1.mp4")
        self.assertEqual(self.conn.send_result.call_count, 2)
        self.conn.send_result.assert_called_with(1, SDP)
        base = "/api/v1/embed/devices/%E9%97%A8%20%231"
        self.assertEqual(self.requests, [
            ("POST", base + "/webrtc?profile=sub", SDP.encode()),
            ("POST", base + "/recordings/%E5%BD%95%E5%83%8F%20%231.mp4/webrtc", SDP.encode()),
        ])

    async def test_removed_device_drops_delayed_answer(self):
        pending = asyncio.create_task(self.offer())
        await asyncio.wait_for(self.started.wait(), 2)
        self.devices.clear()
        self.release.set()
        await asyncio.wait_for(pending, 2)
        self.conn.send_result.assert_not_called()
        self.conn.send_error.assert_called_once()

    async def test_revoked_admin_cannot_receive_pending_replay(self):
        pending = asyncio.create_task(self.offer("clip.mp4"))
        await asyncio.wait_for(self.started.wait(), 2)
        self.conn.user.is_admin = False
        self.release.set()
        await asyncio.wait_for(pending, 2)
        self.conn.send_result.assert_not_called()
        self.conn.send_error.assert_called_once()

    async def test_caller_cancellation_closes_response_without_websocket_reply(self):
        pending = asyncio.create_task(self.offer())
        await asyncio.wait_for(self.started.wait(), 2)
        pending.cancel()
        with self.assertRaises(asyncio.CancelledError):
            await asyncio.wait_for(pending, 2)
        self.conn.send_result.assert_not_called()
        self.conn.send_error.assert_not_called()
        self.assertEqual(await asyncio.wait_for(self.api.async_get_snapshot("门 #1"), 2), JPEG)

    async def test_entry_unload_releases_replay_connection(self):
        pending = asyncio.create_task(self.offer("clip.mp4"))
        await asyncio.wait_for(self.started.wait(), 2)
        self.assertTrue(await hub.async_unload_entry(self.hass, self.entry))
        # HA Core cancels config entry background tasks after a successful unload.
        for task in self.tasks:
            task.cancel()
        await asyncio.wait_for(pending, 2)
        self.conn.send_error.assert_called_once()
        self.conn.send_result.assert_not_called()
        self.assertEqual(await asyncio.wait_for(self.api.async_get_snapshot("门 #1"), 2), JPEG)


if __name__ == "__main__":
    unittest.main()
