"""Run without a Home Assistant instance. Only the coordinator surface is simulated."""
import ast
from datetime import datetime
import pathlib
import runpy
from types import SimpleNamespace

root = pathlib.Path(__file__).resolve().parents[1] / "custom_components" / "camera_hub"
permits = runpy.run_path(str(root / "const.py"))["permits"]
for path in root.glob("*.py"):
    ast.parse(path.read_text(encoding="utf-8"))

class Coordinator:
    available = True

    def __init__(self, coordinator):
        self.coordinator = coordinator

tree = ast.parse((root / "sensor.py").read_text(encoding="utf-8"))
tree.body = [item for item in tree.body if isinstance(item, (ast.FunctionDef, ast.ClassDef))
             and item.name in {"_summary", "_events", "_latest", "CameraHubDeviceEventSensor", "_BaseEventSensor", "CameraHubBabyCrySensor"}]
scope = dict(CoordinatorEntity=Coordinator, SensorEntity=object, DOMAIN="camera_hub", Any=object, DeviceInfo=dict, permits=permits)
exec(compile(tree, "sensor.py", "exec"), scope)
data = {"devices": [{"id":"front"}], "events": [
    {"device_id":"front","type":"motion","timestamp":"2026-01-01"},
    {"device_id":"front","type":"human","timestamp":"2026-01-02"},
    {"device_id":"yard","type":"sound","timestamp":"2026-01-03"},
]}
sensor = scope["CameraHubDeviceEventSensor"](SimpleNamespace(data=data), "entry", "front")
assert sensor.available and sensor.native_value == "human"
assert sensor.extra_state_attributes["event_count"] == 2
assert sensor.extra_state_attributes["last_event"]["device_id"] == "front"
data["events_available"] = False
assert not sensor.available
data["events_available"] = True
data["devices"][0]["granted_features"] = ["live"]
assert not sensor.available
data["devices"][0]["granted_features"] = ["algo"]
assert sensor.available
data["devices"] = []
assert not sensor.available
tree = ast.parse((root / "binary_sensor.py").read_text(encoding="utf-8"))
tree.body = [item for item in tree.body if isinstance(item, (ast.Assign, ast.FunctionDef, ast.ClassDef))
             and (not isinstance(item, ast.ClassDef) or item.name in {"CameraHubBabyCryBinarySensor", "CameraHubDeviceAlertBinarySensor"})]
scope = dict(datetime=datetime, CoordinatorEntity=Coordinator, BinarySensorEntity=object, DOMAIN="camera_hub", Any=object, DeviceInfo=dict, permits=permits,
             _events=lambda coordinator: coordinator.data.get("events", []),
             _latest=lambda events: max(events, key=lambda e: str(e.get("timestamp", ""))) if events else None,
             _summary=lambda event: {"type": event.get("type"), "device_id": event.get("device_id"), "timestamp": event.get("timestamp")})
exec(compile(tree, "binary_sensor.py", "exec"), scope)
window = {"event_window_start": datetime(2026, 1, 1), "event_window_end": datetime(2026, 1, 4)}
cry_data = {**window, "events": [
    {"device_id": "front", "type": "motion", "timestamp": "2026-01-01"},
    {"device_id": "front", "type": "baby_cry", "timestamp": "2026-01-02", "data": {
        "source": "local-model", "detector": "local-cry", "score": 0.875,
        "private": "must not be exposed",
    }},
    {"device_id": "yard", "type": "baby_cry", "timestamp": "2026-01-03", "data": {
        "source": "external", "detector": "external", "score": 0.99,
        "private": "must not be exposed",
    }},
]}
cry = scope["CameraHubBabyCryBinarySensor"](SimpleNamespace(data=cry_data))
local_cry = cry_data["events"][1]
assert cry.available and cry.is_on and cry.extra_state_attributes["event_count"] == 2
assert cry.extra_state_attributes["last_event"]["device_id"] == "yard"
assert "人工查看确认" in cry.extra_state_attributes["disclaimer"]
assert "confidence" not in cry.extra_state_attributes
assert "data" not in cry.extra_state_attributes["last_event"]
cry_data["events"].pop()
assert cry.extra_state_attributes["confidence"] == 0.875
assert "private" not in cry.extra_state_attributes
for source, detector in (("external", "local-cry"), ("local-model", "external")):
    local_cry["data"].update(source=source, detector=detector, score=0.99)
    assert "confidence" not in cry.extra_state_attributes
local_cry["data"].update(source="local-model", detector="local-cry")
for invalid in (True, -0.1, 1.1, float("nan"), float("inf")):
    local_cry["data"]["score"] = invalid
    assert "confidence" not in cry.extra_state_attributes
cry_data["events"] = [{"type":"motion"}]
assert not cry.is_on and cry.extra_state_attributes["event_count"] == 0
cry_data["events_available"] = False
assert not cry.available
alert = scope["CameraHubDeviceAlertBinarySensor"](SimpleNamespace(data={**window, "devices":[{"id":"front"}], "events_available":True, "events":[{"device_id":"front","type":"motion","timestamp":"2026-01-04"}]}), "entry", "front", "motion")
assert alert.available and alert.is_on and alert.extra_state_attributes["alert_type"] == "motion"
alert.coordinator.data["devices"][0]["granted_features"] = None
assert not alert.available
alert.coordinator.data["devices"][0]["granted_features"] = ["alarm"]
assert alert.available
for kind in ("video_tamper", "face_recognized", "baby_face_covered", "baby_cry"):
    state = {**window, "devices":[{"id":"front"}], "events_available":True,
             "events":[{"device_id":"front","type":kind,"timestamp":"2026-01-04",
                        "data":{"source":"local-model","private":"not for export"}}]}
    entity = scope["CameraHubDeviceAlertBinarySensor"](SimpleNamespace(data=state), "entry", "front", kind)
    assert entity.is_on and entity.extra_state_attributes["alert_type"] == kind
    assert "private" not in str(entity.extra_state_attributes)
    assert entity._attr_name.endswith("告警触发")
    state["event_window_start"] = state["event_window_end"]
    state["event_window_end"] = datetime(2026, 1, 5)
    assert not entity.is_on and entity.extra_state_attributes["event_count"] == 1
    state.update(window)
    state["events"][0]["device_id"] = "other"
    assert not entity.is_on
print("Sensor isolation and availability checks passed")


