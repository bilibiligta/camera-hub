"""Optional integration checks for camera_hub/vision. Test graphs are not trained models."""
import io
import os
from pathlib import Path
import shutil
import struct
import sys
import tempfile
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "camera_hub" / "vision"))
import worker
import cv2
import numpy as np
import onnx
from onnx import TensorProto, helper


def save_graph(path, shape, classes, nodes, initializers=()):
    source = helper.make_tensor_value_info("input", TensorProto.FLOAT, shape)
    target = helper.make_tensor_value_info("output", TensorProto.FLOAT, [1, classes])
    graph = helper.make_graph(nodes, "synthetic_io_check", [source], [target], list(initializers))
    model = helper.make_model(graph, opset_imports=[helper.make_opsetid("", 11)])
    model.ir_version = 7
    onnx.checker.check_model(model)
    onnx.save(model, path)


class ModelIntegration(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)

    def test_cover_preprocessing_class_order_and_unknown(self):
        # A graph measuring RGB channel intensity tests preprocessing and result handling only.
        save_graph(self.root/"baby_face_cover.onnx", [1, 3, 224, 224], 3, [
            helper.make_node("GlobalAveragePool", ["input"], ["mean"]),
            helper.make_node("Flatten", ["mean"], ["flat"], axis=1),
            helper.make_node("Mul", ["flat", "gain"], ["scaled"]),
            helper.make_node("Softmax", ["scaled"], ["output"], axis=1),
        ], [helper.make_tensor("gain", TensorProto.FLOAT, [1], [5.0])])
        engine = worker.Vision(self.root)
        for bgr, expected in [((0,255,0),True), ((0,0,255),False), ((255,0,0),False), ((0,0,0),False)]:
            frame = np.full((360,640,3), bgr, dtype=np.uint8)
            stream = io.BytesIO()
            worker.handle_request(engine, io.BytesIO(b"CHV1\x04"+frame.tobytes()), stream)
            _, active, human, face, cover = struct.unpack("<4sB3f", stream.getvalue())
            self.assertEqual((active, human, face), (5,-1,-1))
            self.assertEqual(cover > .9, expected)
            if not expected:
                self.assertEqual(cover, -1)

    def test_audio_window_order_and_scaling(self):
        save_graph(self.root/"baby_cry.onnx", [1, 15600], 2, [
            helper.make_node("ReduceMean", ["input"], ["mean"], axes=[1], keepdims=1),
            helper.make_node("Neg", ["mean"], ["negative"]),
            helper.make_node("Concat", ["negative","mean"], ["pair"], axis=1),
            helper.make_node("Softmax", ["pair"], ["output"], axis=1),
        ])
        engine = worker.Cry(self.root)
        self.assertGreater(engine(np.full(15600, 32000, dtype="<i2").tobytes()), .85)
        self.assertLess(engine(np.full(15600, -32000, dtype="<i2").tobytes()), .15)

    @unittest.skipUnless(os.environ.get("CAMERA_HUB_TEST_FACE_MODELS"), "optional YuNet/SFace test weights missing")
    def test_face_enrollment_with_drawn_reference(self):
        for name in ("face_detection_yunet_2023mar.onnx", "face_recognition_sface_2021dec_int8.onnx"):
            shutil.copyfile(Path(os.environ["CAMERA_HUB_TEST_FACE_MODELS"])/name, self.root/name)
        # Draw a synthetic portrait instead of storing a real person's photo.
        image = np.full((360,640,3), 180, dtype=np.uint8)
        cv2.ellipse(image,(320,183),(87,110),0,0,360,(145,185,221),-1)
        cv2.ellipse(image,(320,115),(87,56),0,170,352,(50,50,65),-1)
        for x in (287,353):
            cv2.ellipse(image,(x,145),(22,6),0,200,340,(60,60,78),4,cv2.LINE_AA)
            cv2.ellipse(image,(x,162),(17,8),0,0,360,(216,224,225),-1)
            cv2.circle(image,(x,162),7,(64,60,55),-1)
            cv2.circle(image,(x,162),3,(30,20,20),-1)
            cv2.circle(image,(x-3,160),2,(240,240,240),-1)
        cv2.ellipse(image,(320,191),(9,12),0,10,170,(105,135,175),3,cv2.LINE_AA)
        cv2.ellipse(image,(320,214),(30,17),0,15,165,(75,85,145),5,cv2.LINE_AA)
        image = cv2.GaussianBlur(image,(9,9),.6)
        engine = worker.Vision(self.root)
        self.assertTrue(engine.gallery_request("GET", "", b"")["ready"])
        self.assertEqual(engine.gallery_request("POST", "test", b"bad")["failure"], "photo")
        photo = cv2.imencode(".png", image)[1].tobytes()
        saved = engine.gallery_request("POST", "test", photo)
        self.assertTrue(saved["ready"])
        self.assertNotIn("feature", saved["entries"][0])
        self.assertNotIn(photo, engine.file.read_bytes())
        self.assertGreater(engine.evaluate(2, image.tobytes())[1][1], .8)
        engine = worker.Vision(self.root)
        self.assertGreater(engine.evaluate(2, image.tobytes())[1][1], .8)
        removed = engine.gallery_request("DELETE", saved["entries"][0]["id"], b"")
        self.assertTrue(removed["ready"])
        self.assertEqual(removed["entries"], [])
        self.assertEqual(engine.evaluate(2, image.tobytes())[1][1], -1)
        self.assertNotIn(2, worker.Vision(self.root).detectors)
        (self.root/"faces").mkdir()
        self.assertTrue(cv2.imwrite(str(self.root/"faces"/"drawing.png"),image))
        engine = worker.Vision(self.root)
        changed = cv2.convertScaleAbs(image,alpha=.95,beta=10)
        self.assertGreater(engine.evaluate(2, changed.tobytes())[1][1], .8)
        self.assertEqual(engine.evaluate(2, bytes(640*360*3))[1][1], -1)


if __name__ == "__main__":
    unittest.main()
