#!/usr/bin/env python3
"""Riceve campioni T4CG v2 via D-Bus (PyGObject)."""
import socket
import struct
from gi.repository import Gio, GLib

NAME = "org.tobii4c.Tracker"
PATH = "/org/tobii4c/Tracker"


def open_stream():
    bus = Gio.bus_get_sync(Gio.BusType.SESSION)
    reply, fds = bus.call_with_unix_fd_list_sync(
        NAME, PATH, NAME, "OpenStream", None, GLib.VariantType.new("(h)"),
        Gio.DBusCallFlags.NONE, 2000, None, None)
    index, = reply.unpack()
    return socket.socket(fileno=fds.get(index))


if __name__ == "__main__":
    with open_stream() as stream:
        while packet := stream.recv(256):
            if len(packet) != 192 or packet[:5] != b"T4CG\x02":
                continue
            flags, seq = struct.unpack_from("<HQ", packet, 6)
            if flags & 1:
                x, y = struct.unpack_from("<ff", packet, 32)
                print(f"{seq}  x={x:.4f}  y={y:.4f}")
