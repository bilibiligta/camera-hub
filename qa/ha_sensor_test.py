"""Run without a Home Assistant instance. Only the coordinator surface is simulated."""
import ast
import pathlib
from types import SimpleNamespace

root = pathlib.Path(__file__).resolve().parents[1] / "custom_components" / "camera_hub"
for path in root.glob("*.py"):
    ast.parse(path.read_text(encoding="utf-8"))

class Coordinator:
    available = True

    def __init__(self, coordinator):
        self.coordinator = coordinator

tree = ast.parse((root / "sensor.py").read_text(encoding="utf-8"))
tree.body = [item for item in tree.body if isinstance(item, (ast.FunctionDef, ast.ClassDef))
             and item.name in {"_summary", "_events", "_latest", "CameraHubDeviceEventSensor"}]
scope = dict(CoordinatorEntity=Coordinator, SensorEntity=object, DOMAIN="camera_hub", Any=object, DeviceInfo=dict)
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
data["devices"] = []
assert not sensor.available
print("Sensor isolation and availability checks passed")
