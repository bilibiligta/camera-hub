"""Offline YAMNet worker. One fixed PCM window in, one score out."""
import os
from pathlib import Path
import socketserver
import struct
import zipfile

import numpy as np
from tflite_runtime.interpreter import Interpreter

model = "/model.tflite"
with zipfile.ZipFile(model) as archive:
    labels = archive.read("yamnet_label_list.txt").decode().splitlines()
cry = labels.index("Baby cry, infant cry")
engine = Interpreter(model_path=model, num_threads=1)
engine.allocate_tensors()
source = engine.get_input_details()[0]
target = engine.get_output_details()[0]
if list(source["shape"]) != [15600] or list(target["shape"]) != [1, len(labels)]:
    raise RuntimeError("Unexpected YAMNet model")


class Window(socketserver.StreamRequestHandler):
    timeout = 2

    def handle(self):
        pcm = self.rfile.read(31200)
        if len(pcm) != 31200:
            return
        samples = np.frombuffer(pcm, dtype="<i2").astype(np.float32) / 32768
        engine.set_tensor(source["index"], samples)
        engine.invoke()
        self.wfile.write(struct.pack("<f", engine.get_tensor(target["index"])[0, cry]))


os.umask(0o077)
path = Path("/ipc/cry.sock")
if path.is_socket():
    path.unlink()
with socketserver.UnixStreamServer(str(path), Window) as server:
    server.serve_forever()
