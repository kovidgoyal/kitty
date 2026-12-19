import ctypes as c
import os
import socket
import struct
import threading
import time

u, i, b, d, p = c.c_uint32, c.c_int, c.c_bool, c.c_double, c.c_void_p


class Button(c.Structure):
    _fields_ = [('button', i), ('action', i)]


class Event(c.Structure):
    _fields_ = [
        ('tool', u),
        ('kind', i),
        ('mods', i),
        ('when', c.c_int64),
        *((key, b) for key in 'entered left canceled positioned moved'.split()),
        ('x', d),
        ('y', d),
        ('has_pressure', b),
        ('has_tilt', b),
        ('pressure', d),
        ('tx', d),
        ('ty', d),
        ('count', c.c_size_t),
        ('buttons', c.POINTER(Button)),
    ]


def msg(obj, opcode, *args):
    data = b''
    for a in args:
        if isinstance(a, str):
            s = a.encode() + b'\0'
            data += struct.pack('I', len(s)) + s + bytes(-len(s) % 4)
        else:
            data += struct.pack('I', a & 0xFFFFFFFF)
    return struct.pack('IHH', obj, opcode, len(data) + 8) + data


def run():
    from unittest import TestCase

    from kitty.constants import glfw_path

    check = TestCase().assertTrue

    client, server = socket.socketpair()
    os.environ['WAYLAND_SOCKET'] = str(client.detach())
    os.environ['DBUS_SESSION_BUS_ADDRESS'] = 'disabled:'
    manager = seat = 0

    # respond to get_registry, sync, registry.bind and get_tablet_seat on a private connection
    def serve():
        nonlocal manager, seat
        registry = 0
        f = server.makefile('rb')
        while header := f.read(8):
            obj, op, size = struct.unpack('IHH', header)
            payload = f.read(size - 8)
            if obj == 1 and op == 1:
                (registry,) = struct.unpack('I', payload)
                for n, interface in enumerate(('wl_compositor', 'wl_shm', 'xdg_wm_base', 'zwp_tablet_manager_v2', 'wl_seat'), 1):
                    server.sendall(msg(registry, 0, n, interface, 1))
            elif obj == 1 and op == 0:
                (sync,) = struct.unpack('I', payload)
                server.sendall(msg(sync, 0, 1) + msg(1, 1, sync))
            elif obj == registry and b'zwp_tablet_manager_v2' in payload:
                (manager,) = struct.unpack('I', payload[-4:])
            elif obj == manager and op == 0:
                (seat,) = struct.unpack('I', payload[:4])

    thread = threading.Thread(target=serve, daemon=True)
    thread.start()
    lib = c.CDLL(glfw_path('wayland'))
    wl = c.CDLL('libwayland-client.so.0')
    lib.glfwCreateWindow.restype = lib.glfwGetWaylandDisplay.restype = lib.glfwGetWaylandWindow.restype = p
    wl.wl_proxy_get_id.restype = u
    check(lib.glfwInit(c.c_int64(time.monotonic_ns()), c.byref(b())))
    check(seat)
    lib.glfwWindowHint(0x20004, 0)  # invisible
    lib.glfwWindowHint(0x20005, 0)  # undecorated
    w = p(lib.glfwCreateWindow(300, 100, b'test', None, None))
    check(w)
    display = p(lib.glfwGetWaylandDisplay())
    surface = wl.wl_proxy_get_id(p(lib.glfwGetWaylandWindow(w)))
    received = []

    @c.CFUNCTYPE(None, p, c.POINTER(Event))
    def callback(window, data):
        e = Event.from_buffer_copy(data.contents)
        received.append((window, e, [(v.button, v.action) for v in e.buttons[: e.count]]))

    lib.glfwSetTabletCallback(w, callback)
    tablet, tool = 0xFF000000, 0xFF000001

    def send(*events):
        server.sendall(b''.join(events))
        check(wl.wl_display_roundtrip(display) >= 0)

    # event opcodes in zwp_tablet_tool_v2
    names = 'type serial id capability done removed in out down up motion pressure distance tilt rotation slider wheel button frame'.split()

    def emit(name, *args):
        return msg(tool, names.index(name), *args)

    def frame():
        return emit('frame', time.monotonic_ns() // 1000000)

    # proximity, a complete tap and axes can arrive before the first frame
    send(
        msg(seat, 0, tablet),
        msg(tablet, 3),
        msg(seat, 1, tool),
        emit('type', 0x140),
        emit('capability', 1),
        emit('capability', 2),
        emit('done'),
        emit('in', 1, tablet, surface),
        emit('down', 2),
        emit('up'),
        emit('motion', 3200, 4800),
        emit('pressure', 32768),
        emit('tilt', -128, 1024),
    )
    check(not received)
    send(frame())
    window, e, buttons = received.pop()
    check(window == w.value and e.tool == tool and e.kind == 1 and e.entered and e.positioned and e.moved)
    check((e.x, e.y) == (12.5, 18.75) and e.has_pressure and e.has_tilt and e.pressure == 32768 / 65535 and (e.tx, e.ty) == (-0.5, 4))
    check(buttons == [(0, 1), (0, 0)])
    send(emit('button', 3, 0x14B, 1), emit('button', 4, 0x14C, 1), emit('button', 5, 0x149, 1), frame())
    _, e, buttons = received.pop()
    check(buttons == [(1, 1), (2, 1), (3, 1)] and not e.entered and not e.moved and e.x == 12.5)
    send(emit('out'), frame())
    check(received.pop()[1].left)
    send(emit('in', 6, tablet, surface), frame())
    _, e, buttons = received.pop()
    check(not e.positioned and not e.pressure and not e.tx and not buttons)
    send(emit('motion', 0, 0), emit('down', 7), frame(), emit('removed'))
    check(len(received) == 2 and received.pop()[1].canceled and received.pop()[2] == [(0, 1)])
    tool += 1
    send(msg(seat, 1, tool), emit('type', 0x141), emit('done'), emit('in', 8, tablet, surface), emit('motion', 1, 2), frame())
    check(received.pop()[1].kind == 2)
    lib.glfwDestroyWindow(w)
    send(emit('up'), frame(), msg(tablet, 4), emit('removed'))
    check(not received)
    lib.glfwTerminate()
    thread.join(1)
    server.close()
