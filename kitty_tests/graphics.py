#!/usr/bin/env python
# License: GPL v3 Copyright: 2016, Kovid Goyal <kovid at kovidgoyal.net>

import os
import random
import sys
import tempfile
import time
import unittest
import zlib
from base64 import standard_b64encode
from contextlib import suppress
from dataclasses import dataclass
from functools import partial
from io import BytesIO
from types import SimpleNamespace
from typing import cast
from unittest.mock import Mock, patch

from kitty.fast_data_types import base64_decode, base64_encode, load_png_data, shm_unlink, shm_write

from .base import BaseTest, parse_bytes

try:
    from PIL import Image
except ImportError:
    Image = None
png_data = base64_decode('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+P+/HgAFhAJ/wlseKgAAAABJRU5ErkJggg==')


def num_open_fds():
    with suppress(OSError):
        return len(os.listdir('/proc/self/fd'))
    return len(os.listdir('/dev/fd'))


def send_command(screen, cmd, payload=b''):
    cmd = '\033_G' + cmd
    if payload:
        if isinstance(payload, str):
            payload = payload.encode('utf-8')
        payload = base64_encode(payload).decode('ascii')
        cmd += ';' + payload
    cmd += '\033\\'
    c = screen.callbacks
    c.clear()
    parse_bytes(screen, cmd.encode('ascii'))
    return c.wtcbuf


def parse_response(res):
    if not res:
        return
    return res.decode('ascii').partition(';')[2].partition('\033')[0]


def parse_response_with_ids(res):
    if not res:
        return
    a, b = res.decode('ascii').split(';', 1)
    code = b.partition('\033')[0].split(':', 1)[0]
    a = a.split('G', 1)[1]
    return code, a


@dataclass(frozen=True)
class Response:
    code: str = 'OK'
    msg: str = ''
    image_id: int = 0
    image_number: int = 0
    frame_number: int = 0


def parse_full_response(res):
    if not res:
        return
    a, b = res.decode('ascii').split(';', 1)
    code = b.partition('\033')[0].split(':', 1)
    if len(code) == 1:
        code = code[0]
        msg = ''
    else:
        code, msg = code
    a = a.split('G', 1)[1]
    ans = {'code': code, 'msg': msg}
    for x in a.split(','):
        k, _, v = x.partition('=')
        ans[{'i': 'image_id', 'I': 'image_number', 'r': 'frame_number'}[k]] = int(v)
    return Response(**ans)


all_bytes = bytes(bytearray(range(256)))


def byte_block(sz):
    d, m = divmod(sz, len(all_bytes))
    return (all_bytes * d) + all_bytes[:m]


def load_helpers(self):
    s = self.create_screen()
    g = s.grman

    def pl(payload, **kw):
        kw.setdefault('i', 1)
        cmd = ','.join(f'{k}={v}' for k, v in kw.items())
        # these are tests of loading, which fails too often for the unverified media
        s.allow_unverified_image_media()
        res = send_command(s, cmd, payload)
        return parse_response(res)

    def sl(payload, **kw):
        if isinstance(payload, str):
            payload = payload.encode('utf-8')
        data = kw.pop('expecting_data', payload)
        cid = kw.setdefault('i', 1)
        self.ae('OK', pl(payload, **kw))
        img = g.image_for_client_id(cid)
        self.assertIsNotNone(img, f'No image with id {cid} found')
        self.ae(img['client_id'], cid)
        self.ae(img['data'], data)
        if 's' in kw:
            self.ae((kw['s'], kw['v']), (img['width'], img['height']))
        self.ae(img['is_4byte_aligned'], kw.get('f') != 24)
        return img

    return s, g, pl, sl


def put_helpers(self, cw, ch, cols=10, lines=5, scrollback=5, options=None):
    iid = 0

    def create_screen():
        s = self.create_screen(cols, lines, scrollback=scrollback, cell_width=cw, cell_height=ch, options=options)
        return s, 2 / s.columns, 2 / s.lines

    def put_cmd(
        z=0,
        num_cols=0,
        num_lines=0,
        x_off=0,
        y_off=0,
        width=0,
        height=0,
        cell_x_off=0,
        cell_y_off=0,
        placement_id=0,
        cursor_movement=0,
        unicode_placeholder=0,
        parent_id=0,
        parent_placement_id=0,
        offset_from_parent_x=0,
        offset_from_parent_y=0,
    ):
        return (
            f'z={z},c={num_cols},r={num_lines},x={x_off},y={y_off},w={width},h={height},'
            f'X={cell_x_off},Y={cell_y_off},p={placement_id},C={cursor_movement},'
            f'U={unicode_placeholder},P={parent_id},Q={parent_placement_id},'
            f'H={offset_from_parent_x},V={offset_from_parent_y}'
        )

    def put_image(screen, w, h, **kw):
        nonlocal iid
        iid += 1
        imgid = kw.pop('id', None) or iid
        no_id = kw.pop('no_id', False)
        a = kw.pop('a', 'T')
        if no_id:
            cmd = f'a={a},f=24,s=%d,v=%d,%s' % (w, h, put_cmd(**kw))
        else:
            cmd = f'a={a},f=24,i=%d,s=%d,v=%d,%s' % (imgid, w, h, put_cmd(**kw))
        data = b'x' * w * h * 3
        res = send_command(screen, cmd, data)
        return imgid, parse_response(res)

    def put_ref(screen, **kw):
        imgid = kw.pop('id', None) or iid
        cmd = 'a=p,i=%d,%s' % (imgid, put_cmd(**kw))
        return imgid, parse_response_with_ids(send_command(screen, cmd))

    def layers(screen, scrolled_by=0, xstart=-1, ystart=-1):
        return screen.grman.update_layers(scrolled_by, xstart, ystart, dx, dy, screen.columns, screen.lines, cw, ch)

    def rect_eq(r, left, top, right, bottom):
        for side in 'left top right bottom'.split():
            a, b = r[side], locals()[side]
            if abs(a - b) > 0.0001:
                self.ae(a, b, 'the %s side is not equal' % side)

    s, dx, dy = create_screen()
    return s, dx, dy, put_image, put_ref, layers, rect_eq


def make_send_command(screen):
    def li(payload='abcdefghijkl' * 3, s=4, v=3, f=24, a='f', i=1, **kw):
        if s:
            kw['s'] = s
        if v:
            kw['v'] = v
        if f:
            kw['f'] = f
        if i:
            kw['i'] = i
        kw['a'] = a
        cmd = ','.join(f'{k}={v}' for k, v in kw.items())
        res = send_command(screen, cmd, payload)
        return parse_full_response(res)

    return li


class TestGraphics(BaseTest):
    def test_unverified_image_media(self):
        # What is reported because of harden_graphics_protocol. Blocking is tested in graphics_tests.json
        with tempfile.NamedTemporaryFile() as f:
            f.write(b'abc')
            f.flush()
            path = standard_b64encode(f.name.encode()).decode()

            def run(option, *commands):
                s = self.create_screen(options={'harden_graphics_protocol': option})
                ans = []
                for cmd in commands:
                    private = cmd[0] in '|+'  # the first and next chunks
                    keys = cmd.lstrip('|+') + (',f=24,s=1,v=1' if 'p' not in cmd and cmd[0] != '+' else '')
                    payload = (
                        path if 't=f' in cmd and not private else standard_b64encode(b'ab' if 'm=1' in cmd else (b'c' if 'm=0' in cmd else b'abc')).decode()
                    )
                    start = f'\x1bP@kitty-image|tk|{"F" if cmd[0] == "+" else "f"}0123456789abcdef|' if private else '\x1b_G'
                    s.callbacks.clear()
                    parse_bytes(s, f'{start}{keys};{payload}\x1b\\'.encode())
                    ans.append(s.callbacks.unverified_media)
                return ans

            both = ('warn-and-allow', 'warn-and-block')
            for option in both + ('yes',):
                with self.subTest(option=option):

                    def t(*commands):
                        self.ae([x for _, x in commands], run(option, *(c for c, _ in commands)))

                    t(('a=T,i=1,t=f', 'f'), ('a=p,i=1', ''))
                    t(('a=T,t=f', 'f'))
                    # probing, with and without a=q
                    t(('a=q,i=1,t=f', ''), ('i=2,t=f', ''), ('a=T,i=1', ''), ('a=T,i=2', ''), ('a=p,i=2', ''))
                    # reported when displayed, once
                    t(('i=1,t=f', ''), ('a=t,I=7,t=f', ''), ('a=p,i=1', 'f'), ('a=p,i=1', ''), ('a=p,I=7', 'f'), ('a=p,I=7', ''))
                    t(('i=1,t=f', ''), ('a=p,i=1,U=1', 'f'))
                    t(('a=p,i=3', ''))
                    # frames
                    t(('a=T,i=1', ''), ('a=f,i=1,t=f', 'f'))
                    t(('i=1', ''), ('a=f,i=1,t=f', ''), ('a=p,i=1', 'f'))
                    # data sent by the daemon of a domain
                    t(('|a=T,i=1,t=f', 'f'), ('|a=T,i=1,t=F', ''), ('|a=q,i=1,t=f', ''))
                    # in chunks, only the first of which has the medium
                    first, last = '|a={},i=1,t=f,m=1', '+m=0'
                    blocked = option != 'warn-and-allow'
                    t((first.format('T'), 'f' if blocked else ''), (last, '' if blocked else 'f'))
                    t(('a=T,i=1', ''), (first.format('f'), 'f' if blocked else ''), (last, '' if blocked else 'f'))
                    t(('i=1', ''), (first.format('f'), ''), (last, ''), ('a=p,i=1', 'f'))
                    # only the last ones are remembered when blocked
                    n = 40
                    got = run(option, *(f'i={i},t=f' for i in range(1, n)), 'a=p,i=1', f'a=p,i={n - 1}')
                    self.ae(got[-2:], ['f' if option == 'warn-and-allow' else '', 'f'])
            self.ae(run('no', 'a=T,i=1,t=f'), [''])

    def test_unverified_image_medium_message(self):
        from kitty.window import UNVERIFIED_IMAGE_BANNER_DURATION, Window

        def report(option, *events, read_only=False, reload_with=''):
            self.set_options({'harden_graphics_protocol': option})
            now, banners, log = 0.0, [], []
            w = SimpleNamespace(id=1, tab_id=2, os_window_id=3, unverified_image_reports=set(), unverified_image_checks={})
            with (
                patch('kitty.window.monotonic', lambda: now),
                patch('kitty.window.show_window_banner', lambda *a: banners.append(a[3])),
                patch('kitty.window.log_error', log.append),
            ):
                for after, medium, cmdline in events:
                    now += after
                    w.child = SimpleNamespace(is_read_only=read_only, foreground_cmdline=cmdline, foreground_processes=[{'cmdline': cmdline}])
                    Window.on_unverified_image_medium(w, medium)
                    if reload_with:
                        self.set_options({'harden_graphics_protocol': reload_with})
            return banners, log

        later = UNVERIFIED_IMAGE_BANNER_DURATION + 1
        viewer = ['/usr/bin/view\x1ber', 'a b']
        banners, log = report('warn-and-block', (0, 't', viewer), (1, 't', ['other']), (1, 's', viewer), (later, 't', viewer), (later, 't', ['ssh', 'x']))
        self.ae([x.partition(' ')[0] for x in banners], ['viewer:', 'viewer:', 'ssh:'])
        self.assertIn('blocked', banners[0])
        self.assertIn('t=t', banners[0])
        self.assertIn("/usr/bin/viewer 'a b'", log[0])
        self.assertIn('t=T', log[0])
        # newlines cannot be used to forge log entries
        banners, log = report('warn-and-block', (0, 'f', ['/usr/bin/a\nb', 'x\n[1.0] fake\r\u2028y']))
        self.ae([len(x.splitlines()) for x in banners + log], [1, 1])
        # changing the option reports again, but only once
        banners, log = report('yes', *((later, 'f', viewer) for _ in range(3)), reload_with='warn-and-block')
        self.ae((len(banners), len(log)), (1, 2))
        banners, log = report('warn-and-allow', (0, 'f', []))
        self.assertNotIn('blocked', banners[0])
        banners, log = report('yes', (0, 'f', viewer))
        self.ae((len(banners), len(log)), (0, 1))
        self.ae(report('warn-and-block', (0, 'f', viewer), read_only=True), ([], []))
        banners, log = report('warn-and-block', *((later, 'f', [str(i)]) for i in range(100)))
        self.ae(len(log), 16)

    def test_unverified_image_media_limit(self):
        # The limit is tested in graphics_tests.json, this is telling the user and the user resetting the terminal
        from kitty.window import Window

        s = self.create_screen()
        query = '\x1b_Ga=q,i=1,t=f,f=24,s=1,v=1;{}\x1b\\'.format(standard_b64encode(b'/nonexistent/image').decode()).encode()
        parse_bytes(s, query * 9)
        self.ae((s.callbacks.unverified_media_blocks, s.unverified_image_media_blocked()), (0, False))
        parse_bytes(s, query * 9)
        self.ae((s.callbacks.unverified_media_blocks, s.unverified_image_media_blocked()), (1, True))

        banners, log, resets = [], [], []
        child = SimpleNamespace(is_read_only=False, foreground_cmdline=['/usr/bin/view\x1ber\n', 'x'], reset_termios_state=lambda: resets.append(1))
        w = SimpleNamespace(id=1, tab_id=2, os_window_id=3, screen=s, child=child, unverified_image_media_block_reported=False)
        with patch('kitty.window.show_window_banner', lambda *a: banners.append(a[3])), patch('kitty.window.log_error', log.append):
            Window.on_unverified_image_media_blocked(w)
            Window.on_unverified_image_media_blocked(w)
            self.ae(([len(x.splitlines()) for x in banners + log], banners[0].partition(':')[0]), ([1, 1], 'viewer'))
            Window.clear_screen(w, reset=True)
            self.ae((s.unverified_image_media_blocked(), resets), (False, [1]))
            # reported again the next time
            Window.on_unverified_image_media_blocked(w)
            self.ae(len(banners), 2)
            child.is_read_only = True
            w.unverified_image_media_block_reported = False
            Window.on_unverified_image_media_blocked(w)
            self.ae(len(banners), 2)
        # clearing without resetting does not unblock
        parse_bytes(s, query * 10)
        Window.clear_screen(w)
        self.assertTrue(s.unverified_image_media_blocked())

    def test_shared_data(self):
        self.run_shared_tests('graphics_tests.json')

    def test_disk_cache(self):
        s = self.create_screen()
        dc = s.grman.disk_cache
        dc.small_hole_threshold = 0
        data = {}

        def key_as_bytes(key):
            if isinstance(key, int):
                key = str(key)
            if isinstance(key, str):
                key = key.encode('utf-8')
            return bytes(key)

        def add(key, val):
            bkey = key_as_bytes(key)
            data[key] = key_as_bytes(val)
            dc.add(bkey, data[key])

        def remove(key):
            bkey = key_as_bytes(key)
            data.pop(key, None)
            return dc.remove(bkey)

        def check_data():
            for key, val in data.items():
                self.ae(dc.get(key_as_bytes(key)), val)

        def reset(small_hole_threshold=0, defrag_factor=2):
            nonlocal dc, data, s
            s = self.create_screen()
            dc = s.grman.disk_cache
            dc.small_hole_threshold = small_hole_threshold
            dc.defrag_factor = defrag_factor
            data = {}

        holes_to_create = 2, 4, 6, 8
        for i in range(25):
            self.assertIsNone(add(i, f'{i}' * i))
            if i <= max(holes_to_create):
                # We wait here to ensure data is written in order, otherwise the
                # holes test below can fail
                self.assertTrue(dc.wait_for_write())

        self.assertEqual(dc.total_size, sum(map(len, data.values())))
        self.assertTrue(dc.wait_for_write())
        check_data()
        sz = dc.end_of_data_offset()
        self.assertEqual(sz, sum(map(len, data.values())))
        self.assertFalse(dc.holes())
        holes = set()
        for x in holes_to_create:
            remove(x)
            holes.add(x)
            check_data()
            self.assertRaises(KeyError, dc.get, key_as_bytes(x))
            self.assertEqual(sz, dc.end_of_data_offset())
            self.assertEqual(holes, {x[1] for x in dc.holes()})
        self.assertEqual(sz, dc.end_of_data_offset())
        # fill holes largest first to ensure small one doesn't go into large accidentally causing fragmentation
        for i, x in enumerate(sorted(holes, reverse=True)):
            x = 'ABCDEFGH'[i] * x
            add(x, x)
            self.assertTrue(dc.wait_for_write())
            check_data()
            holes.discard(len(x))
            self.assertEqual(holes, {x[1] for x in dc.holes()})
            self.assertEqual(sz, dc.end_of_data_offset(), f'Disk cache has unexpectedly grown from {sz} to {dc.end_of_data_offset()} with data: {x!r}')
        check_data()
        dc.clear()
        self.assertEqual(dc.end_of_data_offset(), 0)

        data.clear()
        for i in range(25):
            self.assertIsNone(add(i, f'{i}' * i))
        dc.wait_for_write()
        check_data()

        before = dc.end_of_data_offset()
        while dc.total_size > before // 3:
            key = random.choice(tuple(data))
            self.assertTrue(remove(key))
        check_data()
        add('trigger defrag', 'XXX')
        dc.wait_for_write()
        self.assertLess(dc.end_of_data_offset(), before)
        check_data()
        dc.clear()

        st = time.monotonic()
        while dc.end_of_data_offset() and time.monotonic() - st < 20:
            time.sleep(0.01)
        self.assertEqual(dc.end_of_data_offset(), 0)
        for frame in range(32):
            add(f'1:{frame}', f'{frame:02d}' * 8)
        dc.wait_for_write()
        self.assertEqual(dc.end_of_data_offset(), 32 * 16)
        self.assertEqual(dc.num_cached_in_ram(), 0)
        num_in_ram = 0
        for frame in range(32):
            dc.get(key_as_bytes(f'1:{frame}'))
        self.assertEqual(dc.num_cached_in_ram(), num_in_ram)
        for frame in range(32):
            dc.get(key_as_bytes(f'1:{frame}'), True)
            num_in_ram += 1
        self.assertEqual(dc.num_cached_in_ram(), num_in_ram)

        def clear_predicate(key):
            return key.startswith(b'1:')

        dc.remove_from_ram(clear_predicate)
        self.assertEqual(dc.num_cached_in_ram(), 0)

        reset(small_hole_threshold=512, defrag_factor=20)
        self.assertIsNone(add(1, '1' * 1024))
        self.assertIsNone(add(2, '2' * 1024))
        dc.wait_for_write()
        sz = dc.end_of_data_offset()
        remove(1)
        self.ae(sz, dc.end_of_data_offset())
        self.ae({x[1] for x in dc.holes()}, {1024})
        self.assertIsNone(add(3, '3' * 800))
        dc.wait_for_write()
        self.assertFalse(dc.holes())
        self.ae(sz, dc.end_of_data_offset())
        self.assertIsNone(add(4, '4' * 100))
        sz += 100
        dc.wait_for_write()
        self.ae(sz, dc.end_of_data_offset())
        check_data()
        self.assertFalse(dc.holes())
        remove(4)
        self.assertFalse(dc.holes())
        self.assertIsNone(add(5, '5' * 10))
        sz += 10
        dc.wait_for_write()
        self.ae(sz, dc.end_of_data_offset())

        # test hole coalescing
        reset(defrag_factor=20)
        for i in range(1, 6):
            self.assertIsNone(add(i, str(i) * i))
            dc.wait_for_write()
        remove(2)
        remove(4)
        self.assertEqual(dc.holes(), {(1, 2), (6, 4)})
        remove(3)
        self.assertEqual(dc.holes(), {(1, 9)})

    def test_disk_cache_entry_changed_while_being_written(self):
        # The disk cache write thread releases the lock while writing an entry
        # to disk, so the entry can be replaced or removed in the meantime. The
        # data written for it is then stale and must neither be associated with
        # the entry nor be allowed to leak space in the cache file.
        s = self.create_screen()
        dc = s.grman.disk_cache
        dc.small_hole_threshold = 0

        # Replaced while being written
        dc.pause_writes()
        dc.add(b'k1', b'a' * 100)
        self.assertTrue(dc.wait_until_writes_paused())
        dc.add(b'k1', b'b' * 200)
        self.assertTrue(dc.resume_writes())
        self.assertTrue(dc.wait_for_write())
        # The new data must have been written to disk rather than the entry
        # being marked as written at the position of the old data
        self.assertEqual(dc.num_cached_in_ram(), 0)
        self.assertEqual(dc.get(b'k1'), b'b' * 200)
        self.assertEqual(dc.total_size, 200)
        # The space used by the stale data must have been reclaimed
        self.assertEqual(dc.holes(), {(0, 100)})
        self.assertEqual(dc.end_of_data_offset(), 300)

        # Removed while being written
        dc.pause_writes()
        dc.add(b'k2', b'c' * 50)
        self.assertTrue(dc.wait_until_writes_paused())
        self.assertTrue(dc.remove(b'k2'))
        self.assertTrue(dc.resume_writes())
        self.assertTrue(dc.wait_for_write())
        self.assertRaises(KeyError, dc.get, b'k2')
        self.assertEqual(dc.total_size, 200)
        # k2 was written into the existing 100 byte hole, both the 50 bytes it
        # used and the 50 byte remainder must be reclaimed and coalesced
        self.assertEqual(dc.holes(), {(0, 100)})
        self.assertEqual(dc.end_of_data_offset(), 300)
        # The untouched entry must be unaffected throughout
        self.assertEqual(dc.get(b'k1'), b'b' * 200)

    def test_disk_cache_entries_changed_during_defrag(self):
        # Stale copies become holes
        s = self.create_screen()
        dc = s.grman.disk_cache
        dc.small_hole_threshold = 0
        dc.defrag_factor = 1000
        data = {}
        for i in range(20):
            key = f'k{i}'.encode()
            data[key] = bytes([65 + i]) * 100
            dc.add(key, data[key])
        self.assertTrue(dc.wait_for_write())
        for i in range(12):
            dc.remove(f'k{i}'.encode())
            del data[f'k{i}'.encode()]
        self.assertEqual(dc.end_of_data_offset(), 2000)
        dc.pause_writes()
        dc.defrag_factor = 2
        data[b'trigger'] = b'T' * 10
        dc.add(b'trigger', data[b'trigger'])
        self.assertTrue(dc.wait_until_writes_paused())
        dc.defrag_factor = 1000
        for i in range(12, 16):
            dc.remove(f'k{i}'.encode())
            del data[f'k{i}'.encode()]
        data[b'k16'] = b'r' * 60
        dc.add(b'k16', data[b'k16'])
        data[b'k17'] = b'm' * 70
        dc.add(b'k17', data[b'k17'], True)
        self.assertTrue(dc.resume_writes())
        self.assertTrue(dc.wait_for_write())
        for k, v in data.items():
            self.assertEqual(dc.get(k), v)
        holes = sorted(dc.holes())
        for (p1, s1), (p2, s2) in zip(holes, holes[1:]):
            self.assertLessEqual(p1 + s1, p2)
        on_disk = sum(len(v) for k, v in data.items() if k != b'k17')
        self.assertEqual(sum(x[1] for x in holes) + on_disk, dc.end_of_data_offset())
        # Memory only entries own no disk space
        dc.remove(b'k17')
        del data[b'k17']
        self.assertEqual(sorted(dc.holes()), holes)
        for k, v in data.items():
            self.assertEqual(dc.get(k), v)

    def test_disk_cache_alias(self):
        # An entry can be stored under more than one key without copying its
        # data, see grman_copy_images_for_pager()
        dc = self.create_screen().grman.disk_cache
        dc.small_hole_threshold = 0
        # The write thread, woken by remove(), must not defrag the file and so
        # remove its holes before they are checked
        dc.defrag_factor = 1000
        self.assertRaises(KeyError, dc.alias, b'missing', b'a')

        dc.add(b'k1', b'a' * 100)
        dc.alias(b'k1', b'a1')
        dc.alias(b'k1', b'a1')
        self.assertTrue(dc.wait_for_write())
        self.ae(dc.get(b'a1'), b'a' * 100)
        self.ae((dc.total_size, dc.owned_size), (100, 100))
        self.ae(dc.end_of_data_offset(), 100)
        # another entry, as the write thread clears the cache when it has no entries
        dc.add(b'other', b'o' * 10)
        self.assertTrue(dc.wait_for_write())
        # The entry is kept until all its keys are removed
        self.assertTrue(dc.remove(b'k1'))
        self.assertRaises(KeyError, dc.get, b'k1')
        self.ae(dc.get(b'a1'), b'a' * 100)
        # an entry that has only aliases is not owned, see cache_size() in graphics.c
        self.ae((dc.total_size, dc.owned_size), (110, 10))
        self.ae(dc.holes(), frozenset())
        self.assertTrue(dc.remove(b'a1'))
        self.ae((dc.total_size, dc.owned_size), (10, 10))
        self.ae(dc.holes(), {(0, 100)})
        dc.remove(b'other')

        # Replacing the data of a key does not change that of its aliases
        dc.add(b'k2', b'b' * 100)
        dc.alias(b'k2', b'a2')
        dc.add(b'k2', b'c' * 50)
        self.assertTrue(dc.wait_for_write())
        self.ae(dc.get(b'k2'), b'c' * 50)
        self.ae(dc.get(b'a2'), b'b' * 100)
        self.ae((dc.total_size, dc.owned_size), (150, 50))
        # An alias over an existing key replaces its entry
        dc.alias(b'a2', b'k2')
        self.ae(dc.get(b'k2'), b'b' * 100)
        self.ae((dc.total_size, dc.owned_size), (100, 0))
        # Adding data under an alias makes it a key of its own
        dc.add(b'a2', b'e' * 20)
        self.ae((dc.get(b'k2'), dc.get(b'a2')), (b'b' * 100, b'e' * 20))
        self.ae((dc.total_size, dc.owned_size), (120, 20))
        dc.remove(b'k2'), dc.remove(b'a2')
        self.ae((dc.total_size, dc.owned_size), (0, 0))

        # The original key is removed while the entry is being written
        dc.pause_writes()
        dc.add(b'k3', b'd' * 100)
        self.assertTrue(dc.wait_until_writes_paused())
        dc.alias(b'k3', b'a3')
        self.assertTrue(dc.remove(b'k3'))
        self.assertTrue(dc.resume_writes())
        self.assertTrue(dc.wait_for_write())
        self.ae(dc.num_cached_in_ram(), 0)
        self.ae(dc.get(b'a3'), b'd' * 100)
        self.ae((dc.total_size, dc.owned_size), (100, 0))
        self.assertTrue(dc.remove(b'a3'))
        self.ae((dc.total_size, dc.owned_size), (0, 0))

        # Defrag copies an entry with more than one key only once
        dc.clear()
        dc.defrag_factor = 1000
        for i in range(10):
            dc.add(f'k{i}'.encode(), bytes([65 + i]) * 100)
        dc.alias(b'k9', b'a9')
        self.assertTrue(dc.wait_for_write())
        for i in range(9):
            dc.remove(f'k{i}'.encode())
        dc.defrag_factor = 2
        dc.add(b'trigger', b'T' * 10)
        self.assertTrue(dc.wait_for_write())
        self.ae(dc.end_of_data_offset(), 110)
        self.ae(dc.holes(), frozenset())
        self.ae(dc.get(b'k9'), b'J' * 100)
        self.ae(dc.get(b'a9'), b'J' * 100)
        self.ae((dc.total_size, dc.owned_size), (110, 110))
        dc.clear()
        self.ae((dc.total_size, dc.owned_size), (0, 0))

    def test_disk_cache_empty_entry_replaced(self):
        dc = self.create_screen().grman.disk_cache
        dc.small_hole_threshold = 0
        dc.defrag_factor = 1000
        dc.add(b'a', b'A' * 1000)
        self.assertTrue(dc.wait_for_write())
        dc.add(b'z', b'')
        self.assertTrue(dc.wait_for_write())
        dc.remove(b'a')
        dc.add(b'c', b'C' * 100)
        self.assertTrue(dc.wait_for_write())
        dc.pause_writes()
        dc.defrag_factor = 2
        dc.add(b'z', b'Z' * 50)
        self.assertTrue(dc.wait_until_writes_paused())
        dc.defrag_factor = 1000
        self.assertTrue(dc.resume_writes())
        self.assertTrue(dc.wait_for_write())
        self.assertEqual(dc.end_of_data_offset(), 150)
        self.assertEqual(dc.get(b'z'), b'Z' * 50)
        self.assertEqual(dc.get(b'c'), b'C' * 100)

    def test_disk_cache_encryption_while_being_written(self):
        s = self.create_screen()
        dc = s.grman.disk_cache
        dc.set_needs_encryption(True)
        data = bytes(range(256)) * 1000 + b'xyz'

        # Reads while writing return plaintext
        dc.pause_writes()
        dc.add(b'k1', data)
        self.assertTrue(dc.wait_until_writes_paused())
        self.assertEqual(dc.get(b'k1'), data)
        self.assertTrue(dc.resume_writes())
        self.assertTrue(dc.wait_for_write())
        self.assertEqual(dc.num_cached_in_ram(), 0)
        self.assertEqual(dc.get(b'k1'), data)

        dc.pause_writes()
        dc.add(b'k2', data)
        self.assertTrue(dc.wait_until_writes_paused())
        dc.add(b'k2', data[::-1])
        self.assertTrue(dc.resume_writes())
        self.assertTrue(dc.wait_for_write())
        self.assertEqual(dc.get(b'k2'), data[::-1])
        self.assertEqual(dc.get(b'k1'), data)

    def test_transient_graphics_image(self):
        s, g, pl, sl = load_helpers(self)
        self.assertEqual(g.disk_cache.end_of_data_offset(), 0)
        self.ae(pl('abc', s=1, v=1, f=24, N=1), 'OK')
        self.assertTrue(g.disk_cache.wait_for_write())
        self.assertEqual(g.disk_cache.end_of_data_offset(), 0)
        img = g.image_for_client_id(1)
        self.assertIsNotNone(img)
        self.ae(img['data'], b'abc')

        self.ae(pl('def', s=1, v=1, f=24, i=2), 'OK')
        self.assertTrue(g.disk_cache.wait_for_write())
        self.assertGreater(g.disk_cache.end_of_data_offset(), 0)

    def test_blank_images_are_not_written_to_disk(self):
        s = self.create_screen()
        dc = s.grman.disk_cache
        size = 100 * 100 * 4

        def private(verb, keys, payload=b''):
            data = f'\x1bP@kitty-image|tk|{verb}{1:016x}|{keys}'.encode()
            if payload:
                data += b';' + standard_b64encode(payload)
            parse_bytes(s, data + b'\x1b\\')
            self.assertTrue(dc.wait_for_write())

        private('b', 's=100,v=100,i=1,f=32')
        self.ae((dc.total_size, dc.end_of_data_offset()), (size, 0))
        private('n', 'i=1')
        private('s', 'a=f,r=1,s=1,v=1,f=32', b'abcd')  # too small to be the first frame
        self.ae(dc.end_of_data_offset(), 0)
        private('s', 'a=f,r=1,s=100,v=100,f=32', b'x' * size)
        self.ae((dc.total_size, dc.end_of_data_offset()), (size, size))
        self.ae(s.grman.image_for_client_id(1)['data'], b'x' * size)

        # a screen without a token accepts none
        s.set_image_command_token('')
        for token in ('', 'tk|'):
            parse_bytes(s, f'\x1bP@kitty-image|{token}b{0:016x}|s=1,v=1,i=2,f=24\x1b\\'.encode())
        self.assertIsNone(s.grman.image_for_client_id(2))

    def test_load_images_from_file_and_shm(self):
        s, g, pl, sl = load_helpers(self)
        random_data = byte_block(32 * 1024)
        compressed_random_data = zlib.compress(random_data)
        self.assertEqual(g.disk_cache.total_size, 0)

        # Test loading from file
        def load_temp(prefix='tty-graphics-protocol-'):
            f = tempfile.NamedTemporaryFile(prefix=prefix)
            f.write(random_data), f.flush()
            sl(f.name, s=1024, v=8, t='f', expecting_data=random_data)
            self.assertTrue(os.path.exists(f.name))
            f.seek(0), f.truncate(), f.write(compressed_random_data), f.flush()
            sl(f.name, s=1024, v=8, t='t', o='z', expecting_data=random_data)
            return f

        f = load_temp()
        self.assertFalse(os.path.exists(f.name), f'Temp file at {f.name} was not deleted')
        with suppress(FileNotFoundError):
            f.close()
        # Files that are not temporary files of the protocol are not read with t=t
        generic_error = 'EBADF:Failed to read image file'
        with tempfile.TemporaryDirectory() as tdir:
            other = os.path.join(tdir, 'other')
            with open(other, 'wb') as of:
                of.write(random_data)
            # a link in a temporary directory to a file that is not in one
            link = os.path.join(tdir, 'tty-graphics-protocol-link')
            os.symlink('/etc/hosts', link)
            for path in (other, link):
                self.ae(pl(path, s=1, v=1, t='t'), generic_error, path)
                self.assertTrue(os.path.lexists(path), f'{path} was deleted')

        # The payload that the Python kittens use for t=F
        from kittens.tui.images import verified_file_payload

        with tempfile.NamedTemporaryFile() as vf:
            vf.write(random_data), vf.flush()
            sl(verified_file_payload(vf.name).decode(), s=1024, v=8, t='F', expecting_data=random_data)

        # The system id, the same cases are used to test the Go version
        from kitty.machine_id import system_id, system_id_for

        mid, boot_id = '0123456789abcdef0123456789abcdef', '11111111-2222-3333-4444-555555555555'
        self.ae(system_id_for(mid, boot_id), '110bdfcc00c3d3f5d29fea619c6cacf7e75f4ae3a3d99dd1ef2474e205ebf029')
        self.ae(system_id_for(mid, None), '93b415e6bef2d88185abf43372a07e91d172e10d783b501ffba9a622513e3f19')
        for x in ((mid, ''), ('', boot_id), ('', None), ('uninitialized', boot_id)):
            self.ae(system_id_for(*x), '', x)
        self.ae(len(system_id()), 64)

        # The path of a temporary file can be changed after it is resolved, so
        # no symlinks are followed when opening or removing it
        from kitty.utils import delete_temp_image_file, open_temp_image_file

        with tempfile.TemporaryDirectory() as tdir:
            link = os.path.join(tdir, 'tty-graphics-protocol-link')
            os.symlink('/etc/hosts', link)
            real_dir = os.path.join(tdir, 'real')
            os.mkdir(real_dir)
            victim = os.path.join(real_dir, 'tty-graphics-protocol-victim')
            open(victim, 'wb').close()
            dir_link = os.path.join(tdir, 'dir-link')
            os.symlink(real_dir, dir_link)
            with patch('os.path.realpath', lambda path, **kw: os.fspath(path)):
                self.ae(open_temp_image_file(link), -1)
                delete_temp_image_file(os.path.join(dir_link, os.path.basename(victim)))
                self.assertTrue(os.path.exists(victim), 'A file was removed via a symlink')
            delete_temp_image_file(victim)
            self.assertFalse(os.path.exists(victim))

        # Test loading from POSIX SHM
        name = '/kitty-test-shm'
        shm_write(name, random_data)
        sl(name, s=1024, v=8, t='s', expecting_data=random_data)
        self.assertRaises(FileNotFoundError, shm_unlink, name)  # check that file was deleted
        s.reset()
        self.assertEqual(g.disk_cache.total_size, 0)

    def test_load_images_from_file_edge_cases(self):
        s, g, pl, sl = load_helpers(self)
        random_data = byte_block(32 * 1024)
        # Failures to read an image file must all be reported with the same
        # response, otherwise a client, which can be a program running on a
        # remote machine or in a sandbox, can use the response to probe the
        # filesystem for the existence, type and size of files.
        generic_error = 'EBADF:Failed to read image file'

        with tempfile.NamedTemporaryFile(prefix='tty-graphics-protocol-') as f:
            # A window of the file specified with a non page aligned offset
            f.write(b'x' * 3 + random_data + b'y' * 5), f.flush()
            sl(f.name, s=1024, v=8, t='f', S=len(random_data), O=3, expecting_data=random_data)

            # A file that is truncated after the size declared in the command
            # must be reported as a generic failure rather than crashing or
            # leaking the size of the file
            f.seek(0), f.truncate(), f.write(random_data[:128]), f.flush()
            self.ae(pl(f.name, s=1024, v=8, t='f', S=len(random_data)), generic_error)

            # Ditto when the size is not declared and is read from the file itself
            self.ae(pl(f.name, s=1024, v=8, t='f'), generic_error)

            # An offset past the end of the file
            self.ae(pl(f.name, s=1024, v=8, t='f', O=4096), generic_error)

        # Only regular files may be read
        with tempfile.TemporaryDirectory(prefix='tty-graphics-protocol-') as tdir:
            fifo = os.path.join(tdir, 'fifo')
            os.mkfifo(fifo)
            self.ae(pl(fifo, s=1024, v=8, t='f'), generic_error, 'Reading from a FIFO was not refused')

            # Neither the existence nor the type of a file may be leaked, so a
            # non-existent file, a directory and a file that is too small must
            # all give byte for byte identical responses
            small = os.path.join(tdir, 'small')
            with open(small, 'wb') as sf:
                sf.write(random_data[:7])
            for path in (os.path.join(tdir, 'does-not-exist'), tdir, small):
                self.ae(pl(path, s=1024, v=8, t='f'), generic_error, path)
            # Ditto for errors from decoding the data read from a file, which
            # would otherwise reveal that a file exists, even an empty one,
            # or something about its contents
            empty = os.path.join(tdir, 'empty')
            open(empty, 'wb').close()
            for path in (os.path.join(tdir, 'does-not-exist'), empty, small):
                self.ae(pl(path, f=100, t='f'), generic_error, path)
                self.ae(pl(path, s=1, v=1, t='f', o='z'), generic_error, path)
            # Data not from a file still gets the detailed error
            self.assertNotEqual(pl(random_data[:7], s=1, v=1, o='z'), generic_error)

            # Failing to read a file must not leak the file descriptor opened
            # for it, else a client can exhaust the process wide fd limit
            paths = (small, tdir, os.path.join(tdir, 'does-not-exist'), fifo)
            for path in paths:
                pl(path, s=1024, v=8, t='f')  # warm up any lazily opened fds
            before = num_open_fds()
            for i in range(64):
                for path in paths:
                    pl(path, s=1024, v=8, t='f')
            self.ae(before, num_open_fds(), 'File descriptors were leaked when failing to read image files')

        # A window of a shared memory object with a non page aligned offset
        name = '/kitty-test-shm-offset'
        shm_write(name, b'x' * 3 + random_data + b'y' * 5)
        sl(name, s=1024, v=8, t='s', S=len(random_data), O=3, expecting_data=random_data)
        self.assertRaises(FileNotFoundError, shm_unlink, name)  # check that the object was deleted

        # A shared memory object truncated to less than the declared size
        name = '/kitty-test-shm-truncated'
        shm_write(name, random_data[:64])
        self.ae(pl(name, s=1024, v=8, t='s', S=len(random_data)), generic_error)
        self.assertRaises(FileNotFoundError, shm_unlink, name)  # check that the object was deleted

        # A shared memory object that could not be opened must also be
        # removed, and reported with the same generic error
        self.ae(pl('/kitty-test-shm-missing', s=1024, v=8, t='s'), generic_error)
        self.ae(pl('kitty-test-shm-missing-no-leading-slash', s=1024, v=8, t='s'), generic_error)

        # A FIFO in the shared memory directory must neither block nor be read
        if sys.platform == 'linux' and os.path.isdir('/dev/shm'):
            name = f'kitty-test-shm-fifo-{os.getpid()}'
            os.mkfifo(os.path.join('/dev/shm', name))
            try:
                self.ae(pl(name, s=1024, v=8, t='s'), generic_error, 'Reading from a FIFO was not refused')
                self.assertFalse(os.path.exists(os.path.join('/dev/shm', name)), 'The FIFO was not removed')
            finally:
                with suppress(FileNotFoundError):
                    os.unlink(os.path.join('/dev/shm', name))

        # A name that refers to a file outside the shared memory directory
        # must neither be read nor removed
        with tempfile.TemporaryDirectory() as tdir:
            victim = os.path.join(tdir, 'victim')
            with open(victim, 'wb') as vf:
                vf.write(random_data)
            for shm_dir in ('/dev/shm', '/var/run/shm', '/var/shm', '/tmp'):
                name = os.path.relpath(victim, shm_dir)
                self.ae(pl(name, s=1024, v=8, t='s'), generic_error, name)
                self.assertTrue(os.path.exists(victim), f'{victim} was removed via {name}')

        # Names without a leading slash must be accepted, as, for example,
        # sandboxed applications on macOS cannot use a leading slash
        name = 'kitty-test-shm-no-leading-slash'
        shm_write(name, random_data)
        sl(name, s=1024, v=8, t='s', expecting_data=random_data)
        self.assertRaises(FileNotFoundError, shm_unlink, name)  # check that the object was deleted

        s.reset()
        self.assertEqual(g.disk_cache.total_size, 0)

    def test_graphics_file_reading_policy(self):
        from kitty.fast_data_types import set_boss
        from kitty.utils import is_ok_to_read_image_file, is_ok_to_read_image_path

        class Boss:
            def __init__(self):
                self.path_checks = []
                self.fd_checks = []

            def is_ok_to_read_image_path(self, path):
                self.path_checks.append(path)
                return is_ok_to_read_image_path(path)

            def is_ok_to_read_image_file(self, path, fd):
                self.fd_checks.append(path)
                return is_ok_to_read_image_file(path, fd)

            def safe_delete_temp_file(self, path):
                with suppress(FileNotFoundError):
                    os.remove(path)

        s, g, pl, sl = load_helpers(self)
        random_data = byte_block(32 * 1024)
        generic_error = 'EBADF:Failed to read image file'
        boss = Boss()
        set_boss(boss)
        try:
            # Files in protected locations must be refused based on their path
            # alone, without ever being opened, since both opening a file and
            # the error from a failed open leak its existence
            protected = ('/proc/self/cmdline', '/proc/does-not-exist', '/sys/kernel/does-not-exist', '/dev/null', '/dev/does-not-exist')
            for path in protected:
                self.ae(pl(path, s=1024, v=8, t='f'), generic_error, path)
            self.assertFalse(boss.fd_checks, 'A file in a protected location was opened before the policy was applied')
            self.ae(len(boss.path_checks), len(protected))

            # Refusing to read a file must not leak the fd opened for it
            before = num_open_fds()
            for i in range(64):
                for path in protected:
                    pl(path, s=1024, v=8, t='f')
            self.ae(before, num_open_fds(), 'File descriptors were leaked when refusing to read image files')

            # Allowed files are still readable
            with tempfile.NamedTemporaryFile() as f:
                f.write(random_data), f.flush()
                sl(f.name, s=1024, v=8, t='f', expecting_data=random_data)
                self.ae(boss.fd_checks[-1], f.name)
                # But not via symlinks in /proc that resolve to them, either
                # directly or through another symlink
                if os.path.isdir('/proc/self'):
                    num_fd_checks = len(boss.fd_checks)
                    via_proc = f'/proc/{os.getpid()}/root{f.name}'
                    self.ae(pl(via_proc, s=1024, v=8, t='f'), generic_error, via_proc)
                    with tempfile.TemporaryDirectory() as tdir:
                        link = os.path.join(tdir, 'link')
                        os.symlink(f'/proc/{os.getpid()}/root', link)
                        self.ae(pl(link + f.name, s=1024, v=8, t='f'), generic_error, link)
                    self.ae(num_fd_checks, len(boss.fd_checks), 'A file reached via /proc was opened')
        finally:
            set_boss(None)
        s.reset()
        self.assertEqual(g.disk_cache.total_size, 0)

    @unittest.skipIf(Image is None, 'PIL not available, skipping PNG tests')
    def test_load_png(self):
        s, g, pl, sl = load_helpers(self)
        w, h = 5, 3
        rgba_data = byte_block(w * h * 4)
        img = Image.frombytes('RGBA', (w, h), rgba_data)
        rgb_data = img.convert('RGB').convert('RGBA').tobytes()
        self.assertEqual(g.disk_cache.total_size, 0)

        def png(mode='RGBA'):
            buf = BytesIO()
            i = img
            if mode != i.mode:
                i = img.convert(mode)
            i.save(buf, 'PNG')
            return buf.getvalue()

        for mode in 'RGBA RGB'.split():
            data = png(mode)
            sl(data, f=100, expecting_data=rgb_data if mode == 'RGB' else rgba_data)

        for m in 'LP':
            img = img.convert(m)
            rgba_data = img.convert('RGBA').tobytes()
            data = png(m)
        sl(data, f=100, expecting_data=rgba_data)

        self.ae(pl(b'a' * 20, f=100, S=20).partition(':')[0], 'EBADPNG')
        s.reset()
        self.assertEqual(g.disk_cache.total_size, 0)

    def test_load_png_simple(self):
        # 1x1 transparent PNG
        expected = b'\x00\xff\xff\x7f'
        self.ae(load_png_data(png_data), (expected, 1, 1))
        s, g, pl, sl = load_helpers(self)
        sl(png_data, f=100, expecting_data=expected)
        # test error handling for loading bad png data
        self.assertRaisesRegex(ValueError, '[EBADPNG]', load_png_data, b'dsfsdfsfsfd')
        # Test that a large PNG chunk sent via direct transmission doesn't crash
        # when its size exceeds 2 * initial_buf_capacity. Without the fix in
        # commit 48ab623, the buffer reallocation used MIN(2*buf_capacity, MAX_DATA_SZ)
        # which could leave buf_capacity smaller than the payload size, causing a
        # heap buffer overflow when the data was copied in.
        # Initial buf_capacity for PNG without an explicit S= is 10, so 2*10=20;
        # a 25-byte chunk previously caused a crash.
        res = pl(b'x' * 25, f=100)
        self.ae(res.partition(':')[0], 'EBADPNG')
        if Image is None:
            return
        # Test that a truncated PNG (valid header + IHDR declaring more rows
        # than the IDAT data can produce, with no trailing chunks) is rejected
        # cleanly instead of causing libpng to parse uninitialized memory. The
        # read callback must abort via png_error() when it runs out of bytes.
        w, h = 3, 3
        buf = BytesIO()
        Image.frombytes('RGBA', (w, h), byte_block(w * h * 4)).save(buf, 'PNG')
        full = buf.getvalue()
        # Drop the trailing bytes (IDAT tail + IEND) so the stream runs out
        # while libpng still expects more compressed data.
        truncated = full[:-16]
        self.assertRaisesRegex(ValueError, '[EBADPNG]', load_png_data, truncated)
        # Same, but with an embedded ICC profile so that lcms2 handles are
        # allocated before libpng longjmps out, they must be freed in the
        # error path (detected by LeakSanitizer in ASAN builds).
        try:
            from PIL import ImageCms
        except ImportError:
            return
        icc = ImageCms.ImageCmsProfile(ImageCms.createProfile('sRGB')).tobytes()
        buf = BytesIO()
        Image.frombytes('RGBA', (w, h), byte_block(w * h * 4)).save(buf, 'PNG', icc_profile=icc)
        self.assertRaisesRegex(ValueError, '[EBADPNG]', load_png_data, buf.getvalue()[:-16])

    def test_unicode_placeholders_virtual_placement_before_pause(self):
        # Adding a virtual placement removes the cell images of all the
        # placeholders on the screen. A synchronized update starting before
        # they are rendered again must still show them, see #11003
        cw, ch = 10, 20
        s, dx, dy, put_image, put_ref, layers, rect_eq = put_helpers(self, cw, ch, lines=4, scrollback=10)

        def draw_placeholders(imgid):
            s.apply_sgr(f'38;5;{imgid}')
            s.draw('\U0010eeee̅̅\U0010eeee̅̍')
            s.apply_sgr('39')

        def rendered():
            # Recreated cell images get new ref ids
            return [{k: v for k, v in r.items() if k != 'ref_id'} for r in s.update_graphics_layers()]

        for imgid in (1, 2):
            put_image(s, 20, 20, num_cols=2, num_lines=1, unicode_placeholder=1, id=imgid)
        draw_placeholders(1)
        s.carriage_return(), s.linefeed()
        draw_placeholders(2)
        for scrolled_by in (0, 1):
            with self.subTest(scrolled_by=scrolled_by):
                if scrolled_by:
                    # Image 1 moves into the scrollback, which is shown
                    for i in range(3):
                        s.carriage_return(), s.linefeed()
                    s.scroll(scrolled_by, True)
                s.update_only_line_graphics_data()
                before = rendered()
                self.ae(len(before), 2)
                put_image(s, 20, 20, num_cols=2, num_lines=1, unicode_placeholder=1, id=1)
                parse_bytes(s, b'\x1b[?2026h')
                self.ae(rendered(), before)
                parse_bytes(s, b'\x1b[?2026l')
                s.update_only_line_graphics_data()
                self.ae(rendered(), before)

    def test_image_layers_with_paused_rendering(self):
        # While rendering is paused, images are drawn from a frozen copy of the
        # graphics manager, so they must be positioned using the scroll state
        # captured with the frozen text, not the live one, otherwise output
        # received during the pause shifts them relative to the text.
        cw, ch = 10, 20

        def screen(pixel_scroll=False, lines=5, before=10, after=20):
            s = self.create_screen(10, lines, scrollback=50, cell_width=cw, cell_height=ch, options={'pixel_scroll': pixel_scroll})
            for i in range(before):
                parse_bytes(s, f'row{i:03d}\r\n'.encode())
            # The image is placed in the cell just after the text IMG
            s.draw('IMG')
            send_command(s, 'a=T,f=24,i=1,s=10,v=20,c=1,r=1,C=1,q=2', b'x' * 10 * 20 * 3)
            s.carriage_return(), s.linefeed()
            for i in range(after):
                parse_bytes(s, f'row{i + before:03d}\r\n'.encode())
            return s

        def dy(s):
            return 2 / s.lines

        def live_layers(s):
            offset = s.pixel_scroll_offset_y / ch if s.pixel_scroll_offset_y else 0
            return s.grman.update_layers(s.scrolled_by, -1, -1, 2 / s.columns, dy(s), s.columns, s.lines, cw, ch, offset)

        def image_rows(s, layers):
            offset = s.rendered_scroll_state()[1] / ch
            return [round((r['dest_rect']['top'] + 1) / dy(s) - offset) for r in layers]

        def text_row(s):
            for y in range(s.lines):
                if str(s.visual_line(y)).startswith('IMG'):
                    return y

        def assert_layers_close(a, b):
            # Positions computed from different scroll states differ by float rounding
            self.ae(len(a), len(b))
            for x, y in zip(a, b):
                self.ae({k: v for k, v in x.items() if k != 'dest_rect'}, {k: v for k, v in y.items() if k != 'dest_rect'})
                for side in ('left', 'top', 'right', 'bottom'):
                    self.assertAlmostEqual(x['dest_rect'][side], y['dest_rect'][side], places=5)

        def assert_aligned(s, layers, msg=''):
            row = text_row(s)
            self.assertIsNotNone(row, msg)
            self.ae(image_rows(s, layers), [row], msg)

        # Not paused: matches positioning with the live scroll state
        for scrolled_by in (0, 5, 16, 17, 19, 21, 22):
            s = screen()
            s.scroll(scrolled_by, True)
            self.ae(s.scrolled_by, scrolled_by)
            layers = s.update_graphics_layers()
            self.ae(layers, live_layers(s))
            if 17 <= scrolled_by <= 21:
                assert_aligned(s, layers, f'not paused, scrolled by {scrolled_by}')
            else:
                self.ae(layers, ())  # image is not visible

        # Output arriving while paused and scrolled back
        for num_new in (1, 3, 4, 10):
            with self.subTest(num_new=num_new):
                s = screen()
                s.scroll(19, True)
                before = s.update_graphics_layers()
                self.ae(len(before), 1)
                assert_aligned(s, before, 'before pause')
                parse_bytes(s, b'\x1b[?2026h')
                for i in range(num_new):
                    parse_bytes(s, f'new{i}\r\n'.encode())
                self.ae(s.scrolled_by, 19 + num_new)
                during = s.update_graphics_layers()
                self.ae(during, before)
                assert_aligned(s, during, 'during pause')
                parse_bytes(s, b'\x1b[?2026l')
                after = s.update_graphics_layers()
                self.ae(after, live_layers(s))
                assert_aligned(s, after, 'after pause')
                assert_layers_close(after, before)  # the view is anchored on the same content

        # Several synchronized updates before the end of the pause
        s = screen()
        s.scroll(19, True)
        before = s.update_graphics_layers()
        parse_bytes(s, b'\x1b[?2026hnew\r\n\x1b[?2026l\x1b[?2026hmore\r\n')
        self.ae(s.scrolled_by, 21)
        assert_layers_close(s.update_graphics_layers(), before)  # the second pause re-snapshots from a different scroll state
        self.assertTrue(s.pause_rendering(False))
        assert_aligned(s, s.update_graphics_layers(), 'after consecutive updates')

        # Pixel scrolling: the fractional line offset is also frozen
        for position in (18.5, 19.25):
            with self.subTest(position=position):
                s = screen(pixel_scroll=True)
                s.scroll_to_absolute(position)
                self.assertNotEqual(s.pixel_scroll_offset_y, 0)
                before = s.update_graphics_layers()
                self.ae(before, live_layers(s))
                self.ae(len(before), 1)
                parse_bytes(s, b'\x1b[?2026h')
                for i in range(3):
                    parse_bytes(s, f'new{i}\r\n'.encode())
                self.ae(s.update_graphics_layers(), before)
                parse_bytes(s, b'\x1b[?2026l')
                after = s.update_graphics_layers()
                self.ae(after, live_layers(s))
                assert_layers_close(after, before)  # the view is anchored on the same content

        # Paused at the bottom: output scrolls the live image up, the frozen one stays
        s = screen(before=2, after=1)
        self.ae(s.scrolled_by, 0)
        before = s.update_graphics_layers()
        assert_aligned(s, before, 'at bottom')
        parse_bytes(s, b'\x1b[?2026h')
        for i in range(2):
            parse_bytes(s, f'new{i}\r\n'.encode())
        self.ae(s.scrolled_by, 0)
        self.ae(s.update_graphics_layers(), before)
        self.assertNotEqual(live_layers(s), before)
        parse_bytes(s, b'\x1b[?2026l')
        after = s.update_graphics_layers()
        self.ae(image_rows(s, after), [r - 2 for r in image_rows(s, before)])
        assert_aligned(s, after, 'at bottom after pause')

        # Filling from the scrollback during the pause moves the live view to the bottom
        s = screen(after=4)
        s.scroll(1, True)
        self.ae(s.scrolled_by, 1)
        before = s.update_graphics_layers()
        self.ae(len(before), 1)
        parse_bytes(s, b'\x1b[?2026h\x1b[+T')
        self.ae(s.scrolled_by, 0)
        self.ae(s.update_graphics_layers(), before)
        self.assertTrue(s.pause_rendering(False))
        self.ae(s.update_graphics_layers(), live_layers(s))

        # Images deleted during the pause remain in the frozen frame
        s = screen()
        s.scroll(19, True)
        before = s.update_graphics_layers()
        parse_bytes(s, b'\x1b[?2026hnew\r\n')
        send_command(s, 'a=d,d=I,i=1,q=2')
        self.ae(s.update_graphics_layers(), before)
        parse_bytes(s, b'\x1b[?2026l')
        self.ae(s.update_graphics_layers(), ())

    def test_animation_frame_delete_respects_cache_quota(self):
        s = self.create_screen()
        g = s.grman
        li = make_send_command(s)

        def t(**kw):
            self.assertEqual(li(**kw).code, 'OK')

        # Respect the cache quota
        g.storage_limit = 36 * 2
        t(a='t')
        for i in range(10):
            t(payload='4' * 12, c=1, s=2, v=2)
        before = g.image_for_client_id(1)
        size = g.disk_cache.total_size
        self.assertIsNone(li(a='d', d='f', i=1, r=1))
        after = g.image_for_client_id(1)
        self.assertEqual(g.disk_cache.total_size, size)
        self.assertEqual(after['data'], before['data'])
        self.assertEqual([f['data'] for f in after['extra_frames']], [f['data'] for f in before['extra_frames']])
        s.reset()
        self.assertEqual(g.disk_cache.total_size, 0)

    def test_graphics_compose_canvas_bounds(self):
        from kitty.fast_data_types import create_canvas

        # Sanity: a well formed overlay is copied correctly onto the canvas.
        overlay = bytes(range(1, 13))  # 2x2 RGB overlay
        canvas = create_canvas(overlay, 2, 0, 0, 2, 2, 3)
        self.assertEqual(canvas, overlay)
        # out of bounds overlay
        big_overlay = bytes((i % 251) + 1 for i in range(4 * 4 * 3))
        canvas = create_canvas(big_overlay, 4, 0, 0, 2, 2, 3)
        self.assertEqual(len(canvas), 2 * 2 * 3)
        expected = big_overlay[0:6] + big_overlay[12:18]  # first two rows, first two pixels
        self.assertEqual(canvas, expected)
        # out of bounds offset overlay
        canvas = create_canvas(overlay, 2, 1000, 1000, 2, 2, 3)
        self.assertEqual(canvas, b'\x00' * (2 * 2 * 3))
        # A huge offset (near UINT32_MAX) must not overflow the address math.
        canvas = create_canvas(overlay, 2, 0xFFFFFFFF, 0xFFFFFFFF, 2, 2, 3)
        self.assertEqual(canvas, b'\x00' * (2 * 2 * 3))
        # A partially overlapping overlay: place a 2x2 overlay at x=1,y=1 of a
        # 2x2 canvas so only its top-left pixel lands inside the canvas.
        canvas = create_canvas(overlay, 2, 1, 1, 2, 2, 3)
        expected = bytearray(2 * 2 * 3)
        expected[9:12] = overlay[0:3]  # bottom-right pixel of canvas
        self.assertEqual(canvas, bytes(expected))
        # Degenerate/invalid parameters must raise instead of crashing.
        self.assertRaises(ValueError, create_canvas, overlay, 0, 0, 0, 2, 2, 3)
        self.assertRaises(ValueError, create_canvas, overlay, 2, 0, 0, 2, 2, 0)
        self.assertRaises(ValueError, create_canvas, overlay, 2, 0, 0, 2, 2, 5)

    def test_animation_frame_long_reference_chain(self):
        # A new frame based on another frame with a long/large reference chain is
        # stored as a fully coalesced key frame rather than as a delta. The frames
        # are tested in graphics_tests.json, this is the size of the stored data.
        s = self.create_screen()
        g = s.grman
        li = make_send_command(s)
        self.assertEqual(li(a='t').code, 'OK')
        self.assertEqual(g.disk_cache.total_size, 36)

        # frame 2 is a delta on top of the root frame
        self.assertEqual(li(payload='2' * 36, c=1).code, 'OK')
        self.assertEqual(g.disk_cache.total_size, 72)

        # frame 3 is based on frame 2, whose reference chain is now large enough
        # that frame 3 must be coalesced into a full key frame
        self.assertEqual(li(payload='4' * 12, c=2, s=2, v=2).code, 'OK')
        # a full 36 byte key frame, not a 12 byte delta
        self.assertEqual(g.disk_cache.total_size, 108)

    @unittest.skipIf(Image is None, 'PIL not available, skipping PNG tests')
    def test_cached_rgba_conversion(self):
        from kitty.render_cache import ImageRenderCacheForTesting

        w, h = 5, 3
        rgba_data = byte_block(w * h * 4)
        img = Image.frombytes('RGBA', (w, h), rgba_data)
        buf = BytesIO()
        img.save(buf, 'PNG')
        png_data = buf.getvalue()
        with tempfile.TemporaryDirectory() as cache_path:
            irc = ImageRenderCacheForTesting(cache_path)
            srcs, outputs = [], []
            for i in range(2 * irc.max_entries):
                with open(os.path.join(cache_path, f'{i}.png'), 'wb') as f:
                    f.write(png_data)
                srcs.append(f.name)
                outputs.append(irc.render(f.name))
                entries = list(irc.entries())
                self.assertLessEqual(len(entries), irc.max_entries)
            self.ae(irc.num_of_renders, len(outputs))
            remaining_outputs = outputs[-irc.max_entries :]
            for x in remaining_outputs:
                self.assertTrue(os.path.exists(x))
            for x in outputs[: -irc.max_entries]:
                self.assertFalse(os.path.exists(x))
            self.assertLess(os.path.getmtime(remaining_outputs[0]), os.path.getmtime(remaining_outputs[1]))
            remaining_srcs = srcs[-irc.max_entries :]
            self.ae(irc.render(remaining_srcs[0]), remaining_outputs[0])
            self.ae(irc.num_of_renders, len(outputs))
            self.assertGreater(os.path.getmtime(remaining_outputs[0]), os.path.getmtime(remaining_outputs[1]))

            width, height, fd = irc(remaining_srcs[-1])
            with open(fd, 'rb') as f:
                self.ae((width, height), (w, h))
                f.seek(8)
                self.ae(rgba_data, f.read())

            # non-regular files must be rejected rather than streamed into the converter
            num = irc.num_of_renders
            fifo = os.path.join(cache_path, 'fifo')
            os.mkfifo(fifo)
            for bad in (os.devnull, fifo, cache_path):
                with self.assertRaises(ValueError, msg=bad):
                    irc.render(bad)
                with self.assertRaises(ValueError, msg=bad):
                    irc.render_image(bad, os.path.join(cache_path, 'out'))
                self.assertFalse(os.path.exists(os.path.join(cache_path, 'out')))
            self.ae(irc.num_of_renders, num)

    def test_images_for_scrollback_pager(self):
        # kitty copies the images to the window of the scrollback pager and
        # writes their placements in the text of the scrollback, which the
        # pager places in the copies, see kittens/pager/images.go. Placed
        # where the text puts them, they are drawn as in the window.
        from kitty.window import as_text

        cw, ch = 10, 20
        s, dx, dy, put_image, put_ref, layers, rect_eq = put_helpers(self, cw, ch, cols=10, lines=5, scrollback=10)

        def draw_placeholder(screen, image_id):
            parse_bytes(screen, f'\x1b[38;5;{image_id}m\U0010eeee\U0010eeee\x1b[39m'.encode())

        s.draw('ab')
        put_image(s, 30, 50, id=1, cursor_movement=1, placement_id=5)
        s.draw('cd')
        s.carriage_return(), s.linefeed()
        s.cursor_forward(5)
        put_image(s, 20, 40, no_id=True, cursor_movement=1, num_lines=2, cell_x_off=3, cell_y_off=5, z=-1)
        s.carriage_return(), s.linefeed()
        put_image(s, 20, 30, id=3, cursor_movement=1, num_cols=4, x_off=2, y_off=3, width=10, height=12)
        put_ref(s, id=3, parent_id=1, parent_placement_id=5, offset_from_parent_x=1, offset_from_parent_y=2)
        s.carriage_return(), s.linefeed()
        put_image(s, 10, 20, id=4, unicode_placeholder=1, num_cols=2, num_lines=1)
        draw_placeholder(s, 4)
        put_image(s, 4, 4, id=9, a='t')  # transmitted, never placed

        def drawn(screen):
            def rect(x):
                return tuple(round(x[side], 4) for side in ('left', 'top', 'right', 'bottom'))

            # with the view scrolled to the top of the history, which has the images that scrolled into it
            # the images of Unicode placeholders are made when the lines are rendered
            screen.update_only_line_graphics_data()
            return sorted((rect(r['src_rect']), rect(r['dest_rect']), r['z_index']) for r in layers(screen, screen.historybuf.count))

        def check(scroll_into_history):
            for i in range(scroll_into_history):
                s.carriage_return(), s.linefeed()
            text = as_text(s, as_ansi=True, add_history=True, add_placements=True)
            self.assertNotIn('\x1b_Ga=p', as_text(s, as_ansi=True, add_history=True))
            self.ae(text.count('\x1b_Ga=p'), 5, repr(text))
            d = self.create_screen(10, 5, scrollback=10, cell_width=cw, cell_height=ch)
            d.copy_images_for_pager(s)
            self.assertTrue(d.receive_images_for_pager())
            self.ae(d.grman.image_count, 4)
            self.assertIsNone(d.grman.image_for_client_id(9))
            parse_bytes(d, text.replace('\n', '\r\n').encode())
            self.ae(d.historybuf.count, s.historybuf.count)
            self.ae(drawn(d), drawn(s))
            self.ae(len(drawn(s)), 5)

        check(0)
        check(4)

    def test_launch_stdin_image_placements(self):
        from kitty.boss import Boss
        from kitty.launch import launch, parse_launch_args
        from kitty.window import Window

        cw, ch = 10, 20
        s, dx, dy, put_image, put_ref, layers, rect_eq = put_helpers(self, cw, ch, cols=10, lines=5, scrollback=10)

        def mark(which: str) -> None:
            parse_bytes(s, f'\x1b]133;{which}\x1b\\'.encode())

        mark('A'), s.draw('$ cmd'), s.carriage_return(), s.linefeed(), mark('C')
        put_image(s, 10, 20, id=1, cursor_movement=1)
        s.carriage_return(), s.linefeed(), mark('D'), mark('A')
        source = SimpleNamespace(id=1, screen=s, child=None)
        for name in ('as_text', 'cmd_output', 'pipe_data'):
            setattr(source, name, partial(getattr(Window, name), source))
        new_window = Mock(creation_spec=None)
        tab = Mock()
        boss = Mock(active_window=source, active_window_for_cwd=source, active_tab=tab)
        boss.process_stdin_source = partial(Boss.process_stdin_source, boss)
        change_source = b''

        def create_window(**kw: object) -> Mock:
            parse_bytes(s, change_source)  # as when creating the window resizes the source window
            new_window.screen = self.create_screen(10, 5, scrollback=10, cell_width=cw, cell_height=ch)
            return new_window

        tab.new_window.side_effect = create_window

        def run(*args: str) -> tuple[bytes, int]:
            spec = parse_launch_args(['--stdin-add-image-placements', *args, 'prog'])
            with patch('kitty.launch.tab_for_window', return_value=tab):
                launch(boss, spec.opts, spec.args)
            screen = new_window.screen
            screen.receive_images_for_pager()
            return tab.new_window.call_args.kwargs['stdin'] or b'', screen.grman.image_count

        def check(expected: bool, source_name: str) -> None:
            stdin, num_images = run(f'--stdin-source={source_name}', '--stdin-add-formatting')
            self.ae((b'\x1b_Ga=p' in stdin, num_images), (expected, int(expected)), source_name)

        for source_name in ('@screen_scrollback', '@last_cmd_output', '@first_cmd_output_on_screen'):
            check(True, source_name)
        # scroll the output into the history and visit it
        parse_bytes(s, b'\r\n' * 5)
        self.assertTrue(s.scroll_to_prompt(-2))
        check(True, '@last_visited_cmd_output')
        check(False, '@screen')
        check(False, '@alternate_scrollback')
        parse_bytes(s, b'\x1b[?1049h')
        check(False, '@screen_scrollback')
        check(False, '@last_cmd_output')
        # the other screen is then the main one
        check(True, '@alternate_scrollback')
        parse_bytes(s, b'\x1b[?1049l')
        for args in (('--stdin-source=@screen_scrollback',), ('--stdin-add-formatting', '--type=background')):
            with self.assertRaises(ValueError):
                run(*args)
        # the image is pushed out of the history while the window is created
        change_source = b'\r\n' * 30
        check(True, '@screen_scrollback')
        # the source window no longer places it
        self.ae(s.images_for_pager().image_count, 0)

    def test_scrollback_pager_cmdline(self):
        from kitty.scrollback_pager import KNOWN_FEATURES, parse_scrollback_pager, scrollback_pager_cmdline

        def features(cmd: str) -> set[str]:
            return set(parse_scrollback_pager(cmd.split()).features)

        for cmd, expected in {
            'less --RAW-CONTROL-CHARS': set(),
            'kitten pager': set(KNOWN_FEATURES),
            '/usr/bin/kitten pager --follow': set(KNOWN_FEATURES),
            'kitty +kitten pager': set(KNOWN_FEATURES),
            'kitten pager KITTY_PAGER_FEATURES=wrap-markers': {'wrap-markers'},
            'kitten pager KITTY_PAGER_FEATURES=': set(),
            'mypager KITTY_PAGER_FEATURES=images,unknown,wrap-markers -x': {'images', 'wrap-markers'},
        }.items():
            self.ae(features(cmd), expected, cmd)

        def cmdline(cmd: str, provided: tuple[str, ...] = (), kitten_args: tuple[str, ...] = (), title: str = '') -> str:
            p = parse_scrollback_pager(cmd.split())
            return ' '.join(scrollback_pager_cmdline(p, 10, 2, 3, frozenset(provided), kitten_args, title))

        self.ae(cmdline('mypager KITTY_PAGER_FEATURES=images +INPUT_LINE_NUMBER -c CURSOR_LINE:CURSOR_COLUMN'), 'mypager +10 -c 2:3')
        self.ae(cmdline('/usr/bin/less -R'), '/usr/bin/less -R -+F')
        self.ae(
            cmdline('kitten pager -S +G', ('wrap-markers',), ('--pattern=a b',)),
            'kitten pager --role=scrollback --wrap-markers --line=10 --cursor-line=2 --cursor-column=3 --pattern=a b -S +G',
        )
        # the options in the command line are not added
        self.ae(
            cmdline('kitty +kitten pager --role pager --line=INPUT_LINE_NUMBER -- --cursor-line=1', ('images',)),
            'kitty +kitten pager --cursor-line=2 --cursor-column=3 --role pager --line=10 -- --cursor-line=1',
        )
        self.ae(cmdline('kitten pager KITTY_PAGER_FEATURES=wrap-markers'), 'kitten pager --line=10 --cursor-line=2 --cursor-column=3')
        # the title is given to the pager kitten only, unless its command line has one
        self.ae(
            cmdline('kitten pager KITTY_PAGER_FEATURES=', title='-x (history)'),
            'kitten pager --title=-x (history) --line=10 --cursor-line=2 --cursor-column=3',
        )
        self.ae(cmdline('kitten pager KITTY_PAGER_FEATURES= --title=mine', title='t'), 'kitten pager --line=10 --cursor-line=2 --cursor-column=3 --title=mine')
        self.ae(cmdline('less', title='t'), 'less -+F')

    def test_images_for_scrollback_pager_are_those_of_the_text(self):
        # The images are copied when the text is written, so that what the
        # window does before the pager is ready does not change the images the
        # text places, such as the id given to an image without one, which
        # depends on the largest id of the images
        from kitty.window import as_text

        cw, ch = 10, 20
        s, dx, dy, put_image, put_ref, layers, rect_eq = put_helpers(self, cw, ch, cols=10, lines=5, scrollback=10)
        put_image(s, 10, 20, no_id=True, cursor_movement=1)
        put_image(s, 30, 40, id=1, cursor_movement=1)
        text = as_text(s, as_ansi=True, add_history=True, add_placements=True)
        self.assertIn('i=2,', text)
        d = self.create_screen(10, 5, scrollback=10, cell_width=cw, cell_height=ch)
        d.copy_images_for_pager(s)
        put_image(s, 50, 60, id=7, cursor_movement=1)
        put_image(s, 70, 80, id=1, cursor_movement=1)
        self.assertTrue(d.receive_images_for_pager())
        self.assertFalse(d.receive_images_for_pager())
        self.ae({i: d.grman.image_for_client_id(i)['width'] for i in (1, 2)}, {1: 30, 2: 10})
        self.assertIsNone(d.grman.image_for_client_id(7))
        parse_bytes(d, text.replace('\n', '\r\n').encode())
        self.ae(len(layers(d)), 2)

    def test_images_for_kittens(self):
        s = self.create_screen()
        a, b = bytes(range(24)), bytes(range(100, 116))
        s.add_image_for_kitten(1, 1, 1, b'1234')
        s.add_image_for_kitten(1, 3, 2, a)  # replaces the previous one
        s.add_image_for_kitten(2, 2, 2, b)
        for args in ((0, 1, 1, b'1234'), (3, 1, 1, b'123'), (3, 0, 1, b''), (3, 10001, 1, b'1234' * 10001)):
            self.assertRaises(ValueError, s.add_image_for_kitten, *args)
        self.ae(s.grman.image_count, 0)
        # entering the alternate screen clears it, the images are given to the kitten after that
        parse_bytes(s, b'\x1b[?1049h')
        self.assertTrue(s.receive_images_for_pager())
        self.assertFalse(s.receive_images_for_pager())
        self.ae(s.grman.image_count, 2)
        for image_id, width, height, data in ((1, 3, 2, a), (2, 2, 2, b)):
            img = s.grman.image_for_client_id(image_id)
            self.ae((img['width'], img['height'], img['data']), (width, height, data))
        parse_bytes(s, b'\x1b_Ga=p,i=2,q=2\x1b\\')
        self.ae(len(s.grman.update_layers(0, -1, 1, 0.1, 0.1, s.columns, s.lines, 10, 20)), 1)

    def test_failed_scrollback_pager_copy_does_not_change_the_used_storage(self):
        s, d = self.create_screen(), self.create_screen()

        def transmit(screen, image_id):
            parse_bytes(screen, f'\x1b_Ga=T,f=24,i={image_id},s=4,v=3,q=2;'.encode() + base64_encode(b'x' * 36) + b'\x1b\\')

        transmit(s, 1)
        transmit(d, 2)
        # there is room for two images in d
        d.grman.storage_limit = 72
        s.grman.disk_cache.clear()  # so that the data of the image cannot be copied
        d.copy_images_for_pager(s, True)
        self.ae(d.grman.image_count, 1)
        transmit(d, 3)
        transmit(d, 4)
        self.ae(d.grman.image_count, 2)

    def test_images_for_scrollback_pager_keep_clamped_sampling(self):
        from kitty.window import as_text

        s = self.create_screen(10, 5, scrollback=10, cell_width=10, cell_height=20)
        parse_bytes(s, b'\x1b_Ga=T,f=24,i=1,s=1,v=1,C=1,k=1;AAAA\x1b\\\r\n\x1b_Ga=T,f=24,i=2,s=1,v=1,C=1;AAAA\x1b\\')
        text = as_text(s, as_ansi=True, add_history=True, add_placements=True)
        placements = [x.partition('\x1b')[0] for x in text.split('\x1b_Ga=p,')[1:]]
        self.ae([x.rpartition(',')[2] for x in placements], ['k=1', 'z=0'], repr(text))

    def test_images_for_scrollback_pager_replace_those_with_their_ids(self):
        cw, ch = 10, 20
        s, dx, dy, put_image, put_ref, layers, rect_eq = put_helpers(self, cw, ch, cols=10, lines=5, scrollback=10)
        put_image(s, 30, 40, id=1, cursor_movement=1)
        d, _, _, put_in_pager, *_ = put_helpers(self, cw, ch, cols=10, lines=5, scrollback=10)
        put_in_pager(d, 50, 60, id=1, cursor_movement=1)
        put_in_pager(d, 70, 80, id=2, cursor_movement=1)
        d.copy_images_for_pager(s)
        self.assertTrue(d.receive_images_for_pager())
        self.assertTrue(d.grman.client_id_index_is_valid())
        self.ae(d.grman.image_count, 2)
        self.ae(d.grman.image_for_client_id(1)['width'], 30)
        parse_bytes(d, b'\x1b_Ga=d,d=I,i=1\x1b\\')
        self.assertIsNone(d.grman.image_for_client_id(1))
        self.ae(d.grman.image_count, 1)
        self.assertTrue(d.grman.client_id_index_is_valid())

    def test_images_for_live_scrollback_pager(self):
        # The lines added to the history while a live scrollback pager runs
        # place their images, which are added to those of the pager, see
        # LiveHistoryFeed
        cw, ch = 10, 20
        s, dx, dy, put_image, put_ref, layers, rect_eq = put_helpers(self, cw, ch, cols=10, lines=3, scrollback=10)
        put_image(s, 10, 20, no_id=True, cursor_movement=1)
        put_image(s, 30, 40, id=1, cursor_movement=1)
        r = s.live_history_subscribe()
        d = self.create_screen(10, 3, scrollback=10, cell_width=cw, cell_height=ch)
        d.copy_images_for_pager(s)
        self.assertTrue(d.receive_images_for_pager())
        self.ae(d.grman.image_count, 2)
        parse_bytes(s, b'\r\n')
        put_image(s, 50, 60, id=7, cursor_movement=1)
        parse_bytes(s, b'\r\n\r\n\r\n')
        data, _ = s.live_history_read(r, True)
        # the image without an id keeps the id after the largest client id
        # there was, as the text the pager has places it with it
        self.ae(data.count(b'\x1b_Ga=p'), 3)
        self.assertIn(b',i=2,', data)
        self.assertIn(b',i=7,', data)
        put_image(s, 70, 80, id=1)
        d.copy_images_for_pager(s, True)
        # the images that the pager has are not copied again, the one that
        # replaced one with the same id replaces its copy
        self.ae(d.grman.image_count, 3)
        self.ae({i: d.grman.image_for_client_id(i)['width'] for i in (1, 2, 7)}, {1: 70, 2: 10, 7: 50})
        parse_bytes(s, b'\r\n')
        put_image(s, 90, 100, id=8)
        data, _ = s.live_history_read(r)
        self.assertNotIn(b'\x1b_G', data)
        # the images are added to those to be given to a pager that is not ready yet
        d = self.create_screen(10, 3, scrollback=10, cell_width=cw, cell_height=ch)
        d.copy_images_for_pager(s)
        put_image(s, 110, 120, id=9)
        d.copy_images_for_pager(s, True)
        self.ae(d.grman.image_count, 0)
        self.assertTrue(d.receive_images_for_pager())
        self.ae(d.grman.image_count, 5)
        self.ae(d.grman.image_for_client_id(9)['width'], 110)
        # an image given the id of the copy of an image without an id replaces
        # that copy, the image without an id is copied with the id it then has
        put_image(s, 130, 140, no_id=True)
        d.copy_images_for_pager(s, True)
        self.ae(d.grman.image_for_client_id(10)['width'], 130)
        put_image(s, 150, 160, id=10)
        d.copy_images_for_pager(s, True)
        self.assertTrue(d.grman.client_id_index_is_valid())
        self.ae({i: d.grman.image_for_client_id(i)['width'] for i in (10, 11)}, {10: 150, 11: 130})
        before = d.grman.image_count
        d.copy_images_for_pager(s, True)
        self.ae(d.grman.image_count, before)

    def test_images_for_scrollback_pager_in_tabs(self):
        # An image that starts in the cells a tab moves the cursor over is
        # placed where it is, as the cells are then written as spaces
        from kitty.window import as_text

        cw, ch = 10, 20
        s, dx, dy, put_image, put_ref, layers, rect_eq = put_helpers(self, cw, ch, cols=20, lines=5, scrollback=10)
        parse_bytes(s, b'a\tb\x1b[4G')
        put_image(s, 10, 20, id=1, cursor_movement=1)
        parse_bytes(s, b'\r\nc\td')
        text = as_text(s, as_ansi=True, add_history=True, add_placements=True)
        self.assertIn('a  \x1b_Ga=p', text)
        self.assertIn('c\td', text)
        d = self.create_screen(20, 5, scrollback=10, cell_width=cw, cell_height=ch)
        d.copy_images_for_pager(s)
        self.assertTrue(d.receive_images_for_pager())
        parse_bytes(d, text.replace('\n', '\r\n').encode())

        def drawn(screen):
            return [tuple(round(r['dest_rect'][k], 4) for k in ('left', 'top')) for r in layers(screen)]

        self.ae(drawn(d), drawn(s))
        self.ae(drawn(s), [(round(-1 + 3 * dx, 4), -1.0)])

    def test_images_for_scrollback_pager_share_the_disk_cache(self):
        # The frames of the images copied for the pager are not copied, they
        # stay in the disk cache of the window, which keeps them while the
        # pager has them, even when the window deletes the images
        s = self.create_screen()
        li = make_send_command(s)
        self.ae(li(a='T', i=1, payload='1' * 36).code, 'OK')
        for i in range(2):
            self.ae(li(a='f', i=1, payload=str(i + 2) * 12, c=1, s=2, v=2).code, 'OK')
        self.ae(li(a='T', i=2, payload='4' * 36).code, 'OK')
        before = {i: s.grman.image_for_client_id(i) for i in (1, 2)}

        def frames(img):
            return [img['data']] + [f['data'] for f in img['extra_frames']]

        size = s.grman.disk_cache.total_size
        d = self.create_screen()
        d.copy_images_for_pager(s)
        self.assertTrue(d.receive_images_for_pager())
        self.assertTrue(d.grman.disk_cache.wait_for_write())
        self.ae(d.grman.disk_cache.total_size, 0)
        self.ae(s.grman.disk_cache.total_size, size)
        for i in (1, 2):
            self.ae(frames(d.grman.image_for_client_id(i)), frames(before[i]))

        # Changing a frame in the window does not change the copy
        self.ae(li(a='f', i=1, r=2, payload='9' * 12, c=1, s=2, v=2).code, 'OK')
        self.assertNotEqual(frames(s.grman.image_for_client_id(1)), frames(before[1]))
        self.ae(frames(d.grman.image_for_client_id(1)), frames(before[1]))

        # Deleting the images in the window, whose frames then no longer
        # count against its storage limit
        s.reset()
        self.ae(s.grman.image_count, 0)
        self.assertTrue(s.grman.disk_cache.wait_for_write())
        self.ae((s.grman.disk_cache.total_size, s.grman.disk_cache.owned_size), (size, 0))
        for i in (1, 2):
            self.ae(frames(d.grman.image_for_client_id(i)), frames(before[i]))

        # A copy of a copy, as when the pager is used in the window of a
        # pager, which has placed the images
        for i in (1, 2):
            self.ae(make_send_command(d)(a='p', i=i, s=0, v=0, f=0, payload='').code, 'OK')
        e = self.create_screen()
        e.copy_images_for_pager(d)
        self.assertTrue(e.receive_images_for_pager())
        d.reset()
        for i in (1, 2):
            self.ae(frames(e.grman.image_for_client_id(i)), frames(before[i]))

        # The frames are released when the last copy is deleted
        dc = s.grman.disk_cache
        e.reset()
        self.ae(dc.total_size, 0)
        del s, d, e
        self.ae(dc.total_size, 0)

    def test_images_for_scrollback_pager_do_not_count_against_the_window(self):
        # Frames kept only for the pager do not stop the window adding frames
        s = self.create_screen()
        s.grman.storage_limit = 36 * 2
        li = make_send_command(s)

        def add_frames(i):
            self.ae(li(a='T', i=i, payload='1' * 36).code, 'OK')
            for n in range(100):
                if li(a='f', i=i, payload=str(n % 10) * 12, c=1, s=2, v=2).code != 'OK':
                    return n
            return n

        frames = add_frames(1)
        self.assertLess(frames, 99)
        d = self.create_screen()
        d.copy_images_for_pager(s)
        self.assertTrue(d.receive_images_for_pager())
        li(a='d', d='I', i=1)
        self.assertIsNone(s.grman.image_for_client_id(1))
        self.ae(add_frames(2), frames)
        self.assertEqual(len(d.grman.image_for_client_id(1)['extra_frames']), frames)

    def test_scrollback_pager_is_given_a_read_token(self):
        # When the pager is ready, kitty copies the images to its window and
        # gives it a token with which it reads their data, see Window.handle_overlay_ready()
        from types import SimpleNamespace

        from kitty.window import Window

        s = self.create_screen()
        self.ae(make_send_command(s)(a='T', i=1, payload='1' * 36).code, 'OK')
        d = self.create_screen()
        for bad in (b'', b'x' * 65):
            self.assertRaises(ValueError, d.grant_image_read_token, bad)
        self.ae(d.callbacks.wtcbuf, b'')
        pager = SimpleNamespace(screen=d, tabref=lambda: None, keys_redirected_till_ready_from=0)
        # a window that is not a pager for the scrollback gets no token
        Window.handle_overlay_ready(cast(Window, pager), memoryview(b''))
        self.ae(d.callbacks.wtcbuf, b'')
        d.copy_images_for_pager(s)
        Window.handle_overlay_ready(cast(Window, pager), memoryview(b''))
        written = bytes(d.callbacks.wtcbuf)
        self.assertTrue(written.startswith(b'\x1b_Ga=r;') and written.endswith(b'\x1b\\'), written)
        token = base64_decode(written[len(b'\x1b_Ga=r;') : -2])
        self.ae(len(token), 32)
        d.callbacks.clear()
        send_command(d, 'a=r,i=1', token)
        self.assertTrue(bytes(d.callbacks.wtcbuf).startswith(b'\x1b_Gi=1,r=1,f=24,s=4,v=3,m=0;'), d.callbacks.wtcbuf)
        # A program in the window that says the pager is ready again gets nothing
        d.callbacks.clear()
        Window.handle_overlay_ready(cast(Window, pager), memoryview(b''))
        self.ae(d.callbacks.wtcbuf, b'')
        send_command(d, 'a=r,i=1', token)
        self.assertTrue(bytes(d.callbacks.wtcbuf).startswith(b'\x1b_Gi=1,r=1'), d.callbacks.wtcbuf)

    def test_images_in_command_output_for_scrollback_pager(self):
        # Only the images in the output of the command are written for the
        # pager, where they are in the output, see test_images_for_scrollback_pager
        from kitty.window import cmd_output

        cw, ch = 10, 20
        s, dx, dy, put_image, put_ref, layers, rect_eq = put_helpers(self, cw, ch, cols=10, lines=8, scrollback=10)
        put_image(s, 10, 20, id=1, cursor_movement=1)
        s.carriage_return(), s.linefeed()
        parse_bytes(s, b'\x1b]133;A\x07$ cmd\r\n\x1b]133;C\x07out')
        put_image(s, 20, 40, id=2, cursor_movement=1, num_lines=2)
        s.carriage_return(), s.linefeed()
        s.draw('more'), s.carriage_return(), s.linefeed()
        parse_bytes(s, b'\x1b]133;A\x07$ ')
        text = cmd_output(s, as_ansi=True, add_placements=True)
        self.assertNotIn('\x1b_Ga=p', cmd_output(s, as_ansi=True))
        self.ae(text.count('\x1b_Ga=p'), 1, repr(text))
        self.assertIn('out\x1b_Ga=p,q=2,C=1,i=2,', text)
        d = self.create_screen(10, 8, scrollback=10, cell_width=cw, cell_height=ch)
        d.copy_images_for_pager(s)
        self.assertTrue(d.receive_images_for_pager())
        parse_bytes(d, text.replace('\n', '\r\n').encode())
        # the image is in the first row of the output, after its text
        self.ae([(round(r['dest_rect']['left'], 4), round(r['dest_rect']['top'], 4)) for r in layers(d)], [(round(-1 + 3 * dx, 4), -1.0)])
