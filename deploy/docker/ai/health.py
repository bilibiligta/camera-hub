"""Validate a real inference round trip without reading any camera data."""
import socket
import struct

with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as client:
    client.settimeout(3)
    client.connect("/ipc/cry.sock")
    client.sendall(bytes(31200))
    with client.makefile("rb") as stream:
        score, = struct.unpack("<f", stream.read(4))
    if not 0 <= score <= 1:
        raise ValueError("Invalid YAMNet score")
