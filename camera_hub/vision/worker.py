"""One local inference thread. The enrollment worker keeps feature vectors only."""
from concurrent.futures import ThreadPoolExecutor
import json
import secrets
import tempfile
import math
import os
from pathlib import Path
import socket
import socketserver
import struct
import sys
import threading
import time

os.environ["OPENCV_IO_MAX_IMAGE_PIXELS"] = "8388608"
os.environ["OPENCV_LOG_LEVEL"] = "SILENT"
os.environ["OPENCV_OPENCL_RUNTIME"] = "disabled"
os.environ["OPENBLAS_NUM_THREADS"] = "1"
import cv2
import numpy as np

cv2.setNumThreads(1)
cv2.ocl.setUseOpenCL(False)
FRAME_SIZE = 640 * 360 * 3
MODEL_ERRORS = (cv2.error, OSError, ValueError, AttributeError, TypeError, IndexError)


class People:
    """CPU-only pedestrian detector provided by OpenCV."""
    def __init__(self):
        self.hog = cv2.HOGDescriptor()
        self.hog.setSVMDetector(cv2.HOGDescriptor_getDefaultPeopleDetector())

    def __call__(self, image):
        _, margins = self.hog.detectMultiScale(
            image, winStride=(8, 8), padding=(8, 8), scale=1.10
        )
        if not len(margins):
            return 0.0
        # A bounded classification score, not a calibrated probability.
        return 1.0 / (1.0 + math.exp(-float(np.max(margins))))


def local_file(path, limit):
    if path.is_symlink() or not path.is_file() or not 0 < path.stat().st_size <= limit:
        raise ValueError("Model or reference unavailable")
    return str(path)


def match_face(gallery, feature):
    # Reject weak matches even when the user lowers the shared alert threshold.
    value = float(np.max(gallery @ feature))
    if not math.isfinite(value) or value < .45:
        return 0.0
    return min(1.0, (1.0 + value) / 2.0)


class Faces:
    """Match against locally enrolled references. No names or embeddings leave this process."""
    def __init__(self, root):
        detector = local_file(root / "face_detection_yunet_2023mar.onnx", 4 << 20)
        recognizer = root / "face_recognition_sface_2021dec_int8.onnx"
        if not recognizer.exists():
            recognizer = root / "face_recognition_sface_2021dec.onnx"
        self.detector = cv2.FaceDetectorYN.create(detector, "", (640, 360), .85, .3, 100)
        self.recognizer = cv2.FaceRecognizerSF.create(local_file(recognizer, 64 << 20), "")
        folder = root / "faces"
        self.base = []
        if folder.is_symlink() or not folder.is_dir():
            return
        gallery = []
        for path in sorted(folder.iterdir()):
            if len(gallery) >= 32:
                break
            if path.suffix.lower() not in {".jpg", ".jpeg", ".png"}:
                continue
            try:
                image = cv2.imread(local_file(path, 8 << 20))
                if image is None:
                    continue
                h, w = image.shape[:2]
                if max(w, h) > 960:
                    scale = 960 / max(w, h)
                    image = cv2.resize(image, None, fx=scale, fy=scale, interpolation=cv2.INTER_AREA)
                faces = self.detect(image)
                if len(faces) == 1:
                    gallery.append(self.feature(image, faces[0]))
            except MODEL_ERRORS:
                continue
        self.base = gallery

    def detect(self, image):
        h, w = image.shape[:2]
        self.detector.setInputSize((w, h))
        faces = self.detector.detect(image)[1]
        return [] if faces is None else faces

    def feature(self, image, face):
        aligned = self.recognizer.alignCrop(image, face)
        vec = self.recognizer.feature(aligned).flatten()
        norm = float(np.linalg.norm(vec))
        if not math.isfinite(norm) or norm < 1e-8:
            raise ValueError("Invalid feature")
        return vec / norm

    def __call__(self, image):
        return max((match_face(self.gallery, self.feature(image, f))
                    for f in self.detect(image)[:4]), default=-1.0)


def cover_score(output):
    """Require three probabilities in order: clear, covered, insufficient evidence."""
    if (output.shape != (1, 3) or not np.isfinite(output).all()
            or np.any(output < 0) or np.any(output > 1)
            or abs(float(output.sum()) - 1.0) > .001):
        raise ValueError("Unexpected cover model output")
    clear, covered, uncertain = output[0]
    if covered <= max(clear, uncertain) or covered < .5:
        return -1.0
    return float(covered)


class BabyCover:
    """Dedicated local classifier. An absent face is never interpreted as an obstruction."""
    def __init__(self, root):
        path = local_file(root / "baby_face_cover.onnx", 128 << 20)
        self.net = cv2.dnn.readNetFromONNX(path)
        self(np.zeros((360, 640, 3), dtype=np.uint8))

    def __call__(self, image):
        blob = cv2.dnn.blobFromImage(image, 1.0 / 255, (224, 224), swapRB=True, crop=False)
        self.net.setInput(blob)
        return cover_score(self.net.forward())


class Vision:
    def __init__(self, root):
        self.detectors = {1: People()}
        self.root = root
        self.file = Path(os.getenv("CAMERA_HUB_FACE_DB", str(root / ".face-gallery.json")))
        self.faces = None
        try:
            self.faces = Faces(root)
            self.update_faces(self.load_gallery())
        except (KeyError, *MODEL_ERRORS):
            pass
        try:
            self.detectors[4] = BabyCover(root)
        except MODEL_ERRORS:
            pass

    def load_gallery(self):
        if not self.file.exists():
            return []
        items = json.loads(Path(local_file(self.file, 1 << 20)).read_text(encoding="utf8"))
        if not isinstance(items, list) or len(items) > 32:
            raise ValueError("Invalid gallery")
        for row in items:
            vec = np.asarray(row["feature"], dtype=np.float32)
            if vec.shape != (128,) or not np.isfinite(vec).all():
                raise ValueError("Invalid feature")
        return items

    def update_faces(self, rows):
        if self.faces is None:
            return
        vectors = self.faces.base + [np.asarray(r["feature"], np.float32) for r in rows]
        active = self.detectors.copy()
        if vectors:
            self.faces.gallery = np.stack(vectors)
            active[2] = self.faces
        else:
            self.faces.gallery = None
            active.pop(2, None)
        self.detectors = active

    def gallery_request(self, method, value, data):
        try:
            rows = self.load_gallery()
        except (KeyError, *MODEL_ERRORS):
            return {"failure": "storage"}
        if method == "POST":
            if self.faces is None:
                return {"failure": "model"}
            if len(rows) + len(self.faces.base) >= 32:
                return {"failure": "full"}
            try:
                image = cv2.imdecode(np.frombuffer(data, dtype=np.uint8), cv2.IMREAD_COLOR)
                h, w = image.shape[:2]
                if max(h, w) > 960:
                    scale = 960 / max(h, w)
                    image = cv2.resize(image, None, fx=scale, fy=scale, interpolation=cv2.INTER_AREA)
                faces = self.faces.detect(image)
                if len(faces) != 1:
                    return {"failure": "photo"}
                feature = self.faces.feature(image, faces[0])
            except MODEL_ERRORS:
                return {"failure": "photo"}
            rows.append({"id": secrets.token_hex(16), "name": value, "feature": feature.tolist()})
        elif method == "DELETE":
            keep = [r for r in rows if r["id"] != value]
            if len(keep) == len(rows):
                return {"failure": "missing"}
            rows = keep
        if method in ("POST", "DELETE"):
            try:
                with tempfile.NamedTemporaryFile(dir=self.file.parent, delete=False) as tmp:
                    try:
                        tmp.write(json.dumps(rows, allow_nan=False).encode())
                        tmp.flush()
                        os.fsync(tmp.fileno())
                        tmp.close()
                        os.replace(tmp.name, self.file)
                    finally:
                        tmp.close()
                        Path(tmp.name).unlink(missing_ok=True)
            except MODEL_ERRORS:
                return {"failure": "storage"}
            self.update_faces(rows)
        def installed(name):
            path = self.root / name
            return path.is_file() and not path.is_symlink()
        return {"ready": self.faces is not None,
                "models": {"yunet": installed("face_detection_yunet_2023mar.onnx"),
                           "sface": installed("face_recognition_sface_2021dec_int8.onnx") or installed("face_recognition_sface_2021dec.onnx"),
                           "cover": 4 in self.detectors, "cry": installed("baby_cry.onnx")},
                "entries": [{"id": r["id"], "name": r["name"]} for r in rows]}

    def evaluate(self, mask, raw):
        scores = [-1.0] * 3
        active = sum(self.detectors)
        if mask:
            frame = np.frombuffer(raw, dtype=np.uint8).reshape(360, 640, 3)
            for bit, detector in self.detectors.items():
                if not mask & bit:
                    continue
                try:
                    score = detector(frame)
                    if score == -1 or 0 <= score <= 1:
                        scores[bit.bit_length() - 1] = score
                    else:
                        active &= ~bit
                except MODEL_ERRORS:
                    active &= ~bit
        return active, scores


def handle_request(engine, reader, writer):
    header = reader.read(5)
    if header == b"CHG1!":
        try:
            size = int.from_bytes(reader.read(4), "big")
            if not 0 < size <= 1024:
                return
            method, value, count = json.loads(reader.read(size))
            if method not in ("GET", "POST", "DELETE") or not 0 <= count <= 8 << 20:
                return
            data = reader.read(count)
            if len(data) == count:
                writer.write(json.dumps(engine.gallery_request(method, value, data)).encode())
        except (TypeError, ValueError, KeyError):
            return
        return
    if len(header) != 5 or header[:4] != b"CHV1" or header[4] > 7:
        return
    mask = header[4]
    frame = reader.read(FRAME_SIZE) if mask else b""
    if mask and len(frame) != FRAME_SIZE:
        return
    active, scores = engine.evaluate(mask, frame)
    writer.write(struct.pack("<4sB3f", b"CHV1", active, *scores))


class VisionDispatch:
    """Keep readiness off the serial inference queue. Never retain frame copies."""
    timeout_seconds = 3

    def __init__(self, *args, **kwargs):
        super().__init__(*args, **kwargs)
        self._pool = ThreadPoolExecutor(max_workers=1)
        self._slots = threading.BoundedSemaphore(6)
        self._lock = threading.Lock()
        self._started = None

    def process_request(self, request, client_address):
        try:
            # The Go client writes the five-byte header separately from its frame.
            request.settimeout(.01)
            header = request.recv(5, socket.MSG_PEEK)
        except TimeoutError:
            header = None
        except OSError:
            self.shutdown_request(request)
            return
        if header == b"CHV1\x00":
            with self._lock:
                stalled = self._started is not None and time.monotonic() - self._started >= self.timeout_seconds
            try:
                request.recv(5)
                # The detector table is immutable after startup. Never run a detector here.
                active = 0 if stalled else sum(self.engine.detectors)
                request.sendall(struct.pack("<4sB3f", b"CHV1", active, -1, -1, -1))
            except OSError:
                pass
            finally:
                self.shutdown_request(request)
            return
        if header == b"" or not self._slots.acquire(blocking=False):
            self.shutdown_request(request)
            return
        self._pool.submit(self._infer, request, client_address, time.monotonic())

    def _infer(self, request, client_address, queued):
        try:
            remaining = self.timeout_seconds - (time.monotonic() - queued)
            if remaining <= 0:
                return
            request.settimeout(remaining)
            with self._lock:
                self._started = time.monotonic()
            self.finish_request(request, client_address)
        except OSError:
            pass
        finally:
            with self._lock:
                self._started = None
            self._slots.release()
            self.shutdown_request(request)

    def server_close(self):
        super().server_close()
        self._pool.shutdown()


class Handler(socketserver.StreamRequestHandler):

    def handle(self):
        try:
            handle_request(self.server.engine, self.rfile, self.wfile)
        except OSError:
            pass


def cry_samples(raw):
    if len(raw) != 31200:
        raise ValueError("Incomplete PCM")
    return np.frombuffer(raw, dtype="<i2").astype(np.float32).reshape(1, 15600) / 32768


def cry_score(output):
    if (output.shape != (1, 2) or not np.isfinite(output).all()
            or np.any(output < 0) or np.any(output > 1)
            or abs(float(output.sum()) - 1.0) > .001):
        raise ValueError("Unexpected cry model output")
    return float(output[0, 1])


class Cry:
    def __init__(self, root):
        path = local_file(root / "baby_cry.onnx", 128 << 20)
        self.net = cv2.dnn.readNetFromONNX(path)
        self(bytes(31200))

    def __call__(self, raw):
        self.net.setInput(cry_samples(raw))
        return cry_score(self.net.forward())


class CryHandler(socketserver.StreamRequestHandler):
    timeout = 3

    def handle(self):
        try:
            raw = self.rfile.read(31200)
            if len(raw) == 31200:
                self.wfile.write(struct.pack("<f", self.server.engine(raw)))
        except MODEL_ERRORS:
            pass


def health(path):
    with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as client:
        client.settimeout(3)
        client.connect(str(path))
        client.sendall(b"CHV1\x01" + bytes(FRAME_SIZE))
        with client.makefile("rb") as stream:
            magic, mask, person, face, cover = struct.unpack("<4sB3f", stream.read(17))
        if magic != b"CHV1" or not mask & 1 or person != 0 or face != -1 or cover != -1:
            raise ValueError("Vision health check failed")


def main():
    os.umask(0o077)
    path = Path(os.environ.get("CAMERA_HUB_VISION_SOCKET", "/vision/vision.sock"))
    root = Path(os.environ.get("CAMERA_HUB_VISION_MODELS", "/models"))
    if sys.argv[1:] == ["health"]:
        return health(path)
    if sys.argv[1:] == ["cry"]:
        path = Path(os.environ["CAMERA_HUB_CRY_SOCKET"])
        handler = CryHandler
        server_type = socketserver.UnixStreamServer
        try:
            engine = Cry(root)
        except MODEL_ERRORS:
            raise SystemExit("Offline cry model not ready")
    else:
        class VisionServer(VisionDispatch, socketserver.UnixStreamServer):
            pass

        server_type, handler = VisionServer, Handler
        engine = Vision(root)
    if path.is_socket():
        path.unlink()
    with server_type(str(path), handler) as server:
        server.engine = engine
        server.serve_forever()


if __name__ == "__main__":
    main()
