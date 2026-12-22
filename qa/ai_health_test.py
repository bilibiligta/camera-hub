"""Exercise the worker probe with synthetic audio and a mocked socket."""
import runpy
import struct
import unittest
from pathlib import Path
from unittest.mock import patch
from io import BytesIO

PROBE = Path(__file__).resolve().parents[1] / "deploy/docker/ai/health.py"


class HealthTest(unittest.TestCase):
    def probe(self, data):
        with patch("socket.AF_UNIX", 1, create=True), patch("socket.socket") as sock:
            peer = sock.return_value.__enter__.return_value
            peer.makefile.return_value = BytesIO(data)
            runpy.run_path(str(PROBE))
            peer.connect.assert_called_once_with("/ipc/cry.sock")
            peer.sendall.assert_called_once_with(bytes(31200))

    def test_silence(self):
        self.probe(struct.pack("<f", 0.01))

    def test_invalid_output(self):
        for score in (float("nan"), -0.1, 1.01):
            with self.assertRaises(ValueError):
                self.probe(struct.pack("<f", score))
        with self.assertRaises(struct.error):
            self.probe(b"")


if __name__ == "__main__":
    unittest.main()
