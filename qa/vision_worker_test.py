"""Local CPU smoke tests with synthetic frames. No camera data or remote calls."""
import io
from pathlib import Path
import socket
import socketserver
import struct
import sys
import tempfile
import threading
import time
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "camera_hub" / "vision"))
import worker
import numpy as np


class VisionWorkerTest(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.models = Path(temp.name)

    def request(self, engine, data):
        result = io.BytesIO()
        worker.handle_request(engine, io.BytesIO(data), result)
        return result.getvalue()

    def test_busy_inference_health_and_stall(self):
        class LocalServer(worker.VisionDispatch, socketserver.BaseServer):
            def shutdown_request(self, request):
                request.close()

        entered, release = threading.Event(), threading.Event()

        def blocked(frame):
            entered.set()
            release.wait(8)
            return 0

        server = LocalServer(None, worker.Handler)
        self.addCleanup(server.server_close)
        self.addCleanup(release.set)
        server.engine = worker.Vision(self.models)
        server.engine.detectors = {1: blocked}

        def connect(mask):
            client, peer = socket.socketpair()
            self.addCleanup(client.close)
            client.settimeout(.7)
            client.sendall(b"CHV1" + bytes([mask]))
            server.process_request(peer, None)
            return client

        def response(client):
            with client.makefile("rb") as stream:
                return struct.unpack("<4sB3f", stream.read(17))

        def rejected(client):
            try:
                self.assertEqual(client.recv(1), b"")
            except ConnectionResetError:
                pass  # Windows resets a socket closed with unread bytes.

        inference = connect(1)
        inference.sendall(bytes(worker.FRAME_SIZE))
        self.assertTrue(entered.wait(1))
        queued = [connect(1) for _ in range(5)]
        rejected(connect(1))
        self.assertEqual(response(connect(0)), (b"CHV1", 1, -1, -1, -1))
        time.sleep(3.05)
        self.assertEqual(response(connect(0)), (b"CHV1", 0, -1, -1, -1))
        release.set()
        self.assertEqual(response(inference), (b"CHV1", 1, 0, -1, -1))
        for client in queued:
            rejected(client)
        self.assertEqual(response(connect(0)), (b"CHV1", 1, -1, -1, -1))

    def test_no_gallery_or_cover_model_only_enables_human(self):
        engine = worker.Vision(self.models)
        availability = self.request(engine, b"CHV1\x00")
        self.assertEqual(struct.unpack("<4sB3f", availability), (b"CHV1", 1, -1, -1, -1))
        data = b"CHV1\x07" + bytes(640 * 360 * 3)
        reply = self.request(engine, data)
        magic, active, person, face, cover = struct.unpack("<4sB3f", reply)
        self.assertEqual((magic, active), (b"CHV1", 1))
        self.assertEqual((person, face, cover), (0, -1, -1))
        self.assertEqual(list(self.models.iterdir()), [])

    def test_invalid_model_cannot_disable_basic_detector_or_create_cover_events(self):
        (self.models / "baby_face_cover.onnx").write_bytes(b"incompatible")
        engine = worker.Vision(self.models)
        data = b"CHV1\x04" + bytes(640 * 360 * 3)
        self.assertEqual(struct.unpack("<4sB3f", self.request(engine, data)), (b"CHV1", 1, -1, -1, -1))

    def test_bad_header_or_short_frame_returns_no_result(self):
        engine = worker.Vision(self.models)
        for data in (b"", b"CHV1", b"CHV0\x00", b"CHV1\x08", b"CHV1\x01short"):
            self.assertEqual(self.request(engine, data), b"")

    def test_cover_requires_a_positive_class_with_clear_evidence(self):
        self.assertAlmostEqual(worker.cover_score(np.array([[.01, .97, .02]])), .97)
        for row in ([.9,.05,.05], [.05,.25,.7], [.4,.4,.2], [.1,.45,.45]):
            self.assertEqual(worker.cover_score(np.array([row])), -1)
        for row in ([.1,.9], [.3,.5,.8], [0,float("nan"),1], [-1,2,0]):
            with self.assertRaises(ValueError):
                worker.cover_score(np.array([row]))

    def test_face_matching_rejects_unknowns_and_does_not_expose_identity(self):
        gallery = np.array([[1., 0., 0.], [0., 0., 1.]], dtype=np.float32)
        self.assertEqual(worker.match_face(gallery, np.array([0.,1.,0.])), 0)
        self.assertEqual(worker.match_face(gallery, np.array([0.,0.,1.])), 1)
        self.assertEqual(worker.match_face(gallery, np.array([.1,.98,.1])), 0)

    def test_cry_worker_requires_complete_pcm_and_normalized_class_scores(self):
        loud = np.full(15600, -32768, dtype="<i2").tobytes()
        samples = worker.cry_samples(loud)
        self.assertEqual(samples.shape, (1, 15600))
        self.assertEqual(float(samples[0, 0]), -1.0)
        self.assertAlmostEqual(worker.cry_score(np.array([[.11, .89]])), .89)
        with self.assertRaises(ValueError):
            worker.cry_samples(loud[:-1])
        for row in ([.9], [1,1], [-.1,1.1], [float("inf"),1]):
            with self.assertRaises(ValueError):
                worker.cry_score(np.array([row]))


if __name__ == "__main__":
    unittest.main()
