"""Export the official AudioSet YAMNet cry class for Camera Hub OpenCV DNN.
Uses local yamnet.h5 (https://storage.googleapis.com/audioset/yamnet.h5)
and TensorFlow Models research/audioset/yamnet architecture, Apache-2.0.
Offline export only. Requires h5py, numpy and onnx; no TensorFlow on HAOS.
"""
import hashlib
import sys
from pathlib import Path

import h5py
import numpy as np
import onnx
from onnx import helper as h, numpy_helper as nh


def export(source, dest):
    if hashlib.sha256(source.read_bytes()).hexdigest() != "13c3308955bbfaef262f175ac9c40e47b134573a93984f009220dd7cc12a1744":
        raise ValueError("Unexpected YAMNet weights")
    nodes, tensors = [], []

    def const(data, dtype=np.float32):
        name = "c%d" % len(tensors)
        tensors.append(nh.from_array(np.asarray(data, dtype=dtype), name))
        return name

    def op(kind, *args, **opts):
        name = "v%d" % len(nodes)
        nodes.append(h.make_node(kind, list(args), [name], **opts))
        return name

    # 96 frames, 25 ms periodic Hann, 10 ms hop, 512 point real DFT.
    x = op("Reshape", "pcm", const([1, 1, 1, 15600], np.int64))
    phase = 2 * np.pi * np.outer(np.arange(257), np.arange(400)) / 512
    window = np.hanning(401)[:-1]

    def power(basis):
        part = op("Conv", x, const((basis * window)[:, None, None, :]),
                  kernel_shape=[1, 400], strides=[1, 160])
        return op("Mul", part, part)

    magnitude = op("Sqrt", op("Add", power(np.cos(phase)), power(np.sin(phase))))
    mel = np.log1p(np.linspace(0, 8000, 257) / 700)
    edges = np.linspace(*np.log1p(np.array([125, 7500]) / 700), 66)
    ramps = (mel[None, :] - edges[:, None]) / (edges[1] - edges[0])
    filters = np.maximum(0, np.minimum(ramps[:-2], -ramps[2:]))
    x = op("Conv", magnitude, const(filters[:, :, None, None]), const(np.full(64, .001)), kernel_shape=[1, 1])
    x = op("Transpose", op("Log", x), perm=[0, 2, 3, 1])

    with h5py.File(source) as f:
        for i in range(1, 15):
            for kind in (["conv"] if i == 1 else ["depthwise_conv", "pointwise_conv"]):
                path = "layer%d/%s" % (i, kind)
                depth = kind == "depthwise_conv"
                kernel = "depthwise_kernel" if depth else "kernel"
                w = f[f"{path}/{path}/{kernel}:0"][:].transpose(2, 3, 0, 1) if depth else f[f"{path}/{path}/{kernel}:0"][:].transpose(3, 2, 0, 1)
                bn = f[f"{path}/bn/{path}/bn"]
                scale = (bn["moving_variance:0"][:] + 1e-4) ** -.5
                bias = bn["beta:0"][:] - scale * bn["moving_mean:0"][:]
                stride = 2 if i in (1, 3, 5, 7, 13) and kind != "pointwise_conv" else 1
                size = w.shape[2]
                x = op("Conv", x, const(w * scale[:, None, None, None]), const(bias),
                       group=len(w) if depth else 1, kernel_shape=[size, size],
                       strides=[stride, stride], pads=[(size-stride)//2]*2 + [size//2]*2)
                x = op("Relu", x)
        # Class 20: /t/dd00002 Baby cry, infant cry. Independent sigmoid.
        weights = f["logits/logits/kernel:0"][:, 20]
        bias = f["logits/logits/bias:0"][20]
        x = op("Flatten", op("GlobalAveragePool", x), axis=1)
        x = op("Gemm", x, const([-weights, weights]), const([-bias, bias]), transB=1)
        x = op("Sigmoid", x)
    graph = h.make_graph(nodes, "YAMNet cry", [h.make_tensor_value_info("pcm", 1, [1, 15600])],
                         [h.make_tensor_value_info(x, 1, [1, 2])], tensors)
    model = h.make_model(graph, opset_imports=[h.make_opsetid("", 11)], ir_version=7)
    onnx.checker.check_model(model)
    with dest.open("xb") as out:
        out.write(model.SerializeToString())


if __name__ == "__main__":
    export(Path(sys.argv[1]), Path(sys.argv[2]))
