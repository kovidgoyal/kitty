#!/usr/bin/env python
# License: GPLv3 Copyright: 2022, Kovid Goyal <kovid at kovidgoyal.net>

import subprocess
from base64 import standard_b64decode, standard_b64encode

from kitty.clipboard import WriteRequest
from kitty.constants import kitty_exe
from kitty.fast_data_types import StreamingBase64Decoder

from .base import BaseTest

# Replies larger than the limit on data queued for a program are queued whole
LARGE_REPLY = """
import os
from kitty.fast_data_types import ESC_OSC, ChildMonitor, Screen
cm = ChildMonitor(lambda *a: None, None)
r, w = os.pipe()
s = Screen(None, 24, 80, 0, 10, 20, 1)
# never started, so nothing is read
cm.add_child(1, os.getpid(), w, s)
chunk = b'x' * (1024 * 1024)
assert s.send_large_reply_to_child(ESC_OSC, [chunk] * 101)
size = s.write_buf_used
assert size == 101 * (len(chunk) + 4), size
# later replies are queued after it rather than being dropped
assert s.send_escape_code_to_child(ESC_OSC, 'after')
assert s.write_buf_used == size + len('after') + 4
# another large reply is refused while the first is unread
assert not s.send_large_reply_to_child(ESC_OSC, [chunk])
assert s.write_buf_used == size + len('after') + 4
print('ok', flush=True)
os._exit(0)
"""


class TestClipboard(BaseTest):
    def test_paste_url_prefixes(self):
        from types import SimpleNamespace

        from kitty.window import Window

        s = self.create_screen(options={'url_prefixes': ('git+ssh', 'web.demo')})
        w = SimpleNamespace(destroyed=False, at_prompt=True, screen=s, paste_text=s.paste)
        for scheme, quoted in (('git+ssh', True), ('gitssh', False), ('web.demo', True), ('webxdemo', False)):
            with self.subTest(scheme=scheme):
                url = f'{scheme}://example.org/repo?ref=main'
                s.callbacks.clear()
                Window.paste_with_actions(w, url)
                self.ae(s.callbacks.wtcbuf, (f"'{url}'" if quoted else url).encode())

    def test_paste_quoting_at_prompt(self):
        from types import SimpleNamespace

        from kitty.window import Window

        s = self.create_screen(options={'paste_actions': frozenset({'quote-urls-at-prompt'})})
        w = SimpleNamespace(destroyed=False, at_prompt=True, screen=s, paste_text=s.paste)
        # in fish a backslash escapes in single quotes
        for text, is_uri_list, expected in (
            ("/a b\n/x\\'(id)", True, """'/a b' '/x'"\\\\"''"'"'(id)'"""),
            ("https://x/\\'(id)", False, """'https://x/'"\\\\"''"'"'(id)'"""),
        ):
            with self.subTest(text=text):
                s.callbacks.clear()
                Window.paste_with_actions(w, text, is_uri_list=is_uri_list)
                self.ae(s.callbacks.wtcbuf.decode(), expected)

    def test_clipboard_write_request(self):
        def t(data, expected):
            wr = WriteRequest(max_size=64)
            wr.add_base64_data(data)
            self.ae(wr.data_for(), expected)

        t('dGl0bGU=', b'title')
        t('dGl0bGU', b'title')
        t('dGl0bG', b'titl')
        t('dGl0bG==', b'titl')
        t('dGl0b', b'tit')
        t('bGlnaHQgd29yaw', b'light work')
        t('bGlnaHQgd29yaw==', b'light work')
        wr = WriteRequest(max_size=64)
        wr.add_base64_data('bGlnaHQgd29')
        for x in b'y', b'a', b'y', b'4', b'=':
            wr.add_base64_data(x)
        self.ae(wr.data_for(), b'light work.')
        wr = WriteRequest(max_size=64)
        for x in 'bGlnaHQgd29y':
            wr.add_base64_data(x)
        self.ae(wr.data_for(), b'light wor')

    def test_clipboard_write_permission(self):
        from types import MethodType, SimpleNamespace
        from unittest.mock import Mock, patch

        from kitty.clipboard import Clipboard, ClipboardRequestManager, encode_mime
        from kitty.fast_data_types import set_boss
        from kitty.window import Window

        from .base import parse_bytes

        mime = f'type=wdata:mime={encode_mime("text/plain")}'
        packets = ((mime, b'first chunk;'), (mime, b'second chunk'), ('type=wdata', b''))
        for answer in ('a', 'w', 'd', 'b'):
            for reply_after in (0, 1, len(packets)):
                with self.subTest(answer=answer, reply_after=reply_after):
                    s = self.create_screen(options={'clipboard_control': ('read-clipboard-ask',)})
                    c = s.callbacks
                    crm = ClipboardRequestManager(1)
                    w = SimpleNamespace(id=1, screen=s, clipboard_request_manager=crm, child=SimpleNamespace(is_read_only=False))
                    c.clipboard_control = MethodType(Window.clipboard_control, w)
                    boss = SimpleNamespace(clipboard=Clipboard(), window_id_map={w.id: w}, choose=Mock())
                    set_boss(boss)

                    def send(metadata, payload=b''):
                        data = metadata.encode('ascii')
                        if payload:
                            data += b';' + standard_b64encode(payload)
                        parse_bytes(s, b'\x1b]5522;' + data + b'\x1b\\')

                    try:
                        with patch('kitty.clipboard.set_clipboard_data_types'):
                            boss.clipboard.set_text(b'original clipboard')
                            send(f'type=write:id=w1:pw={encode_mime("test")}:name={encode_mime("Clipboard test")}')
                            boss.choose.assert_called_once()
                            reply = boss.choose.call_args.args[1]
                            for i in range(len(packets) + 1):
                                if i == reply_after:
                                    reply(answer)
                                if i < len(packets):
                                    send(*packets[i])
                            allowed = answer in ('a', 'w')
                            status = b'DONE' if allowed else b'EPERM'
                            self.ae(c.wtcbuf, b'\x1b]5522;type=write:status=' + status + b':id=w1\x1b\\')
                            self.assertIsNone(crm.in_flight_write_request)
                            data = b''.join(iter(boss.clipboard('text/plain'), b''))
                            self.ae(data, b'first chunk;second chunk' if allowed else b'original clipboard')
                    finally:
                        set_boss(None)

    def test_clipboard_write_permission_dialog_closed(self):
        from types import MethodType, SimpleNamespace
        from unittest.mock import Mock, patch

        from kitty.clipboard import Clipboard, ClipboardRequestManager, encode_mime
        from kitty.fast_data_types import set_boss
        from kitty.window import Window

        from .base import parse_bytes

        s = self.create_screen(options={'clipboard_control': ('read-clipboard',)})
        c = s.callbacks
        crm = ClipboardRequestManager(1)
        w = SimpleNamespace(id=1, screen=s, clipboard_request_manager=crm, child=SimpleNamespace(is_read_only=False))
        c.clipboard_control = MethodType(Window.clipboard_control, w)
        dialogs = iter(SimpleNamespace(id=i) for i in range(101, 106))
        boss = SimpleNamespace(
            clipboard=Clipboard(), window_id_map={w.id: w}, choose=Mock(side_effect=lambda *a, **k: next(dialogs)), mark_window_for_close=Mock()
        )
        set_boss(boss)
        auth = f'pw={encode_mime("test")}:name={encode_mime("Clipboard test")}'

        def send(metadata, payload=b''):
            data = metadata.encode('ascii')
            if payload:
                data += b';' + standard_b64encode(payload)
            parse_bytes(s, b'\x1b]5522;' + data + b'\x1b\\')

        try:
            with patch('kitty.clipboard.set_clipboard_data_types'):
                send(f'type=write:id=w1:{auth}')
                first_reply = boss.choose.call_args.args[1]
                send(f'type=write:id=w2:{auth}')
                # Starting a new write closes the dialog for the abandoned one
                boss.mark_window_for_close.assert_called_once_with(101)
                self.ae(boss.choose.call_count, 2)
                second_reply = boss.choose.call_args.args[1]
                # Closing the stale dialog aborts it, which must be a no-op
                first_reply('')
                self.ae(c.wtcbuf, b'')
                second_reply('a')
                send(f'type=wdata:mime={encode_mime("text/plain")}', b'new data')
                send('type=wdata')
                self.ae(c.wtcbuf, b'\x1b]5522;type=write:status=DONE:id=w2\x1b\\')
                self.ae(b''.join(iter(boss.clipboard('text/plain'), b'')), b'new data')
                boss.mark_window_for_close.assert_called_once()
                # Aborting a write closes its dialog
                c.clear()
                send(f'type=write:id=w3:{auth}')
                send('type=wdata:mime=!!!')
                boss.mark_window_for_close.assert_called_with(103)
                self.ae(c.wtcbuf, b'\x1b]5522;type=write:status=EINVAL:id=w3\x1b\\')
                # Closing the window closes the dialog
                send(f'type=write:id=w4:{auth}')
                crm.close()
                boss.mark_window_for_close.assert_called_with(104)
                self.ae(boss.mark_window_for_close.call_count, 3)
                # The program name must not inject escape codes into the dialog
                evil = encode_mime('x\x1b[2J\x1b]52;c;aGVsbG8=\x07y')
                send(f'type=write:id=w5:pw={encode_mime("test")}:name={evil}')
                msg = boss.choose.call_args.args[0]
                self.assertIn('x[2J]52;c;aGVsbG8=y', msg)
                self.assertNotIn('\x07', msg)
                self.assertNotIn('\x1b[2J', msg)
        finally:
            set_boss(None)

    def test_base64_streaming_decoder(self):
        d = StreamingBase64Decoder()
        c = standard_b64encode(b'abcdef')
        self.ae(b'abcdef', d.decode(c))
        self.assertFalse(d.needs_more_data())
        a = d.decode(c[:4])
        self.assertFalse(d.needs_more_data())
        self.ae(b'abcdef', a + d.decode(c[4:]))
        self.assertFalse(d.needs_more_data())
        a = d.decode(c[:1])
        self.assertTrue(d.needs_more_data())
        self.ae(b'abcdef', a + d.decode(c[1:4]) + d.decode(c[4:]))
        self.assertFalse(d.needs_more_data())
        c = standard_b64encode(b'abcd')
        self.ae(b'abcd', d.decode(c[:2]) + d.decode(c[2:]))
        c1 = standard_b64encode(b'1' * 4096)
        c2 = standard_b64encode(b'2' * 4096)
        self.ae(standard_b64decode(c1) + standard_b64decode(c2), d.decode(c1) + d.decode(c2))
        self.assertFalse(d.needs_more_data())

    def test_clipboard_write_too_much_data(self):
        from kitty.clipboard import Clipboard, ClipboardRequestManager, ClipboardType, encode_mime
        from kitty.fast_data_types import set_boss

        class Window:
            id = 1

            def __init__(self, screen):
                self.screen = screen

        class Boss:
            def __init__(self, window):
                self.clipboard = Clipboard()
                self.primary_selection = Clipboard(ClipboardType.primary_selection)
                self.window_id_map = {window.id: window}

        s = self.create_screen(options={'clipboard_max_size': 16 / (1024 * 1024)})
        c = s.callbacks
        w = Window(s)
        set_boss(Boss(w))
        try:
            crm = ClipboardRequestManager(w.id)

            def send(metadata, payload=b''):
                data = metadata.encode('ascii')
                if payload:
                    data += b';' + standard_b64encode(payload)
                crm.parse_osc_5522(memoryview(data))

            mime = f'mime={encode_mime("text/plain")}'
            send('type=write')
            send(f'type=wdata:{mime}', b'a' * 16)
            self.ae(c.wtcbuf, b'')
            self.assertIsNotNone(crm.in_flight_write_request)
            send(f'type=wdata:{mime}', b'a' * 4)
            self.assertIn(b'type=write:status=EFBIG', c.wtcbuf)
            self.assertIsNone(crm.in_flight_write_request)
            # further packets for the aborted request must be ignored
            c.clear()
            send(f'type=wdata:{mime}', b'a' * 4)
            send('type=wdata')
            self.ae(c.wtcbuf, b'')
        finally:
            set_boss(None)

    def test_clipboard_read_large_data(self):
        from types import SimpleNamespace
        from unittest.mock import patch

        from kitty.clipboard import ClipboardRequestManager, ProtocolType, ReadRequest

        sent = []
        busy = False

        def send_large(code, payloads):
            if not busy:
                sent.extend(payloads)
            return not busy

        screen = SimpleNamespace(send_large_reply_to_child=send_large, send_escape_code_to_child=lambda code, data: sent.append(data))
        data = bytes(range(256)) * 4096
        clipboard = SimpleNamespace(enabled=True, get_mime=lambda mime, output: output(data))
        boss = SimpleNamespace(clipboard=clipboard, window_id_map={1: SimpleNamespace(screen=screen)})
        rr = ReadRequest(id='a', mime_types=('x/y',), protocol_type=ProtocolType.osc_5522)
        crm = ClipboardRequestManager(1)
        with patch('kitty.clipboard.get_boss', lambda: boss), patch('kitty.clipboard.log_error'):
            crm.fulfill_read_request(rr)
            # the whole reply is queued before returning
            self.ae(sent[0], b'5522;type=read:status=OK:id=a')
            self.ae(sent[-1], b'5522;type=read:status=DONE:id=a')
            self.assertTrue(b''.join(standard_b64decode(x.rpartition(b';')[2]) for x in sent[1:-1]) == data)
            del sent[:]
            busy = True
            crm.fulfill_read_request(rr)
            self.ae(sent, [b'5522;type=read:status=EBUSY:id=a'])

    def test_large_reply_to_child(self):
        # a ChildMonitor cannot be created in the test process
        cp = subprocess.run([kitty_exe(), '+runpy', LARGE_REPLY], capture_output=True, text=True, timeout=60)
        self.ae(cp.stdout.strip(), 'ok', cp.stderr)

    def test_clipboard_invalid_base64(self):
        from kitty.clipboard import Clipboard, ClipboardRequestManager, ClipboardType, encode_mime
        from kitty.fast_data_types import set_boss

        class Window:
            id = 1

            def __init__(self, screen):
                self.screen = screen

        class Boss:
            def __init__(self, window):
                self.clipboard = Clipboard()
                self.primary_selection = Clipboard(ClipboardType.primary_selection)
                self.window_id_map = {window.id: window}

        s = self.create_screen()
        c = s.callbacks
        w = Window(s)
        set_boss(Boss(w))
        try:
            crm = ClipboardRequestManager(w.id)
            mime = f'mime={encode_mime("text/plain")}'

            def send(metadata, epayload=b''):
                data = metadata.encode('ascii')
                if epayload:
                    data += b';' + epayload
                crm.parse_osc_5522(memoryview(data))

            def t(*payloads, expected_status=b'EINVAL'):
                c.clear()
                send('type=write:id=w1')
                for payload in payloads:
                    send(f'type=wdata:{mime}', payload)
                send('type=wdata')
                self.ae(c.wtcbuf, b'\x1b]5522;type=write:status=' + expected_status + b':id=w1\x1b\\')
                self.assertIsNone(crm.in_flight_write_request)

            # characters outside the base64 alphabet must be rejected not ignored
            t(b'!!!')
            t(b'SGVs!!!bG8=')
            t(standard_b64encode(b'good'), b'SGVs!!!bG8=')
            t(b'\n' + standard_b64encode(b'data with a newline in the payload'))
            # data that is not correctly padded must be rejected
            t(b'SGVsbG8')
            t(standard_b64encode(b'good'), b'SGVsbG8')
            # data split into chunks at non multiple of four boundaries is valid
            ec = standard_b64encode(b'some data')
            t(ec[:3], ec[3:7], ec[7:], expected_status=b'DONE')
            t(*(ec[i : i + 1] for i in range(len(ec))), expected_status=b'DONE')

            # invalid base64 in a metadata value must be rejected
            c.clear()
            send('type=write:id=w2')
            send(f'type=wdata:mime={encode_mime("text/plain")[:-1]}!', standard_b64encode(b'xxx'))
            self.ae(c.wtcbuf, b'\x1b]5522;type=write:status=EINVAL:id=w2\x1b\\')
            self.assertIsNone(crm.in_flight_write_request)

            # OSC 52 write requests with invalid base64 must be ignored entirely
            # as OSC 52 has no way to report errors to the client
            written = []

            class RecordingRequestManager(ClipboardRequestManager):
                def handle_write_request(self, wr):
                    written.append(wr)

            rrm = RecordingRequestManager(w.id)
            rrm.parse_osc_52(memoryview(b'c;' + standard_b64encode(b'new value')))
            self.ae([x.data_for() for x in written], [b'new value'])
            written.clear()
            rrm.parse_osc_52(memoryview(b'c;SGVs!!!bG8='))
            self.ae(written, [])
            # including when the invalid data is spread over multiple chunks
            # (continuation chunks have an empty where field, see continue_osc_52() in vt-parser.c)
            rrm.parse_osc_52(memoryview(b'c;SGVs'), is_partial=True)
            rrm.parse_osc_52(memoryview(b';!!!!'), is_partial=True)
            rrm.parse_osc_52(memoryview(b';bG8='))
            self.ae(written, [])
            # unpadded data is however tolerated for OSC 52
            rrm.parse_osc_52(memoryview(b'c;' + standard_b64encode(b'unpadded').rstrip(b'=')))
            self.ae([x.data_for() for x in written], [b'unpadded'])
        finally:
            set_boss(None)

    def test_clipboard_osc52_in_parts(self):
        # An OSC 52 too long to be dispatched in one piece is sent in parts,
        # see continue_osc_52() in vt-parser.c
        from unittest.mock import patch

        from kitty.clipboard import ClipboardRequestManager

        from .base import parse_bytes

        big = bytes(range(256)) * 2048  # sent in three parts
        ebig = standard_b64encode(big)
        requests = []

        class RecordingRequestManager(ClipboardRequestManager):
            def handle_write_request(self, wr):
                data = wr.data_for()
                if len(data) > 64:  # keep failure messages readable
                    data = 'big' if data == big else f'{len(data)} other bytes'
                requests.append(('write', 'p' if wr.is_primary_selection else 'c', data))

            def handle_read_request(self, rr):
                requests.append(('read', 'p' if rr.is_primary_selection else 'c'))

        s = self.create_screen()
        crm = RecordingRequestManager(1)
        parts = []

        def clipboard_control(data, is_partial=False):
            parts.append(is_partial)
            crm.parse_osc_52(data, is_partial)

        def on_reset(is_hard_reset=True):
            crm.abandon_incomplete_osc52_write()

        s.callbacks.clipboard_control = clipboard_control
        s.callbacks.on_reset = on_reset

        def t(where, epayload, *expected, read_size=4096):
            requests.clear()
            parts.clear()
            s.callbacks.clear()
            data = b'\x1b]52;' + where + b';' + epayload + b'\x1b\\'
            for i in range(0, len(data), read_size):
                parse_bytes(s, data[i : i + read_size])
            self.ae(sorted(requests, key=repr), sorted(expected, key=repr))
            self.assertFalse(crm.osc52_in_flight_write_requests)
            self.ae(s.callbacks.wtcbuf, b'')
            return len(parts)

        for read_size in (4096, 65536):
            for where, dests in ((b'c', 'c'), (b'p', 'p'), (b'pc', 'pc'), (b'cp', 'pc'), (b's', 'c'), (b'', 'c')):
                self.ae(t(where, ebig, *(('write', d, 'big') for d in dests), read_size=read_size), 3)
                # the request after it must not be mixed up with it
                t(b'p', standard_b64encode(b'next'), ('write', 'p', b'next'))
                t(b'', standard_b64encode(b'next'), ('write', 'c', b'next'))
        # unsupported destinations are ignored for all parts, not just the first
        t(b'0', ebig)
        t(b'0c', ebig, ('write', 'c', 'big'))
        # invalid base64 in any part discards the request for all destinations
        errors = []
        with patch('kitty.clipboard.log_error', errors.append):
            t(b'pc', ebig[:400000] + b'!!!!' + ebig[400000:])
        self.ae(len(errors), 1)
        t(b'pc', standard_b64encode(b'after invalid'), ('write', 'p', b'after invalid'), ('write', 'c', b'after invalid'))
        # read requests
        t(b'pc', b'?', ('read', 'p'), ('read', 'c'))
        t(b'', b'?', ('read', 'c'))

        # an incomplete write, such as one whose end never arrived because the
        # parser was reset, is abandoned when a new request comes
        def abandoned(where, epayload, *expected):
            crm.parse_osc_52(memoryview(b'p;' + ebig[:4000]), True)
            self.assertTrue(crm.osc52_in_flight_write_requests)
            t(where, epayload, *expected)

        abandoned(b'p', standard_b64encode(b'new'), ('write', 'p', b'new'))
        abandoned(b'c', standard_b64encode(b'new'), ('write', 'c', b'new'))
        abandoned(b'pc', ebig, ('write', 'p', 'big'), ('write', 'c', 'big'))
        abandoned(b'p', b'?', ('read', 'p'))
        crm.parse_osc_52(memoryview(b'p;' + ebig[:4000]), True)
        crm.close()
        self.assertFalse(crm.osc52_in_flight_write_requests)

        # a reset in the middle of a write discards the rest of it, so a later
        # write with an empty where field is not taken as its continuation
        for i in range(0, 300000, 4096):
            parse_bytes(s, (b'\x1b]52;p;' + ebig)[i : i + 4096])
        self.assertTrue(crm.osc52_in_flight_write_requests)
        s.reset()
        self.assertIsNone(crm.osc52_in_flight_write_requests)
        t(b'', standard_b64encode(b'after reset'), ('write', 'c', b'after reset'))

    def test_clipboard_malformed_write_packets(self):
        from kitty.clipboard import Clipboard, ClipboardRequestManager, ClipboardType, encode_mime
        from kitty.fast_data_types import set_boss

        class Window:
            id = 1

            def __init__(self, screen):
                self.screen = screen

        class Boss:
            def __init__(self, window):
                self.clipboard = Clipboard()
                self.primary_selection = Clipboard(ClipboardType.primary_selection)
                self.window_id_map = {window.id: window}

        s = self.create_screen()
        c = s.callbacks
        w = Window(s)
        set_boss(Boss(w))
        try:
            crm = ClipboardRequestManager(w.id)

            def send(metadata, epayload=b''):
                data = metadata.encode('ascii')
                if epayload:
                    data += b';' + epayload
                crm.parse_osc_5522(memoryview(data))

            mime = f'mime={encode_mime("text/plain")}'

            def t(*packets):
                c.clear()
                send('type=write:id=w1')
                send(f'type=wdata:{mime}', standard_b64encode(b'xxx'))
                c.clear()
                for packet in packets:
                    send(*packet)
                self.ae(c.wtcbuf, b'\x1b]5522;type=write:status=EINVAL:id=w1\x1b\\')
                self.assertIsNone(crm.in_flight_write_request)
                # further packets for the aborted request must be ignored
                c.clear()
                send(f'type=wdata:{mime}', standard_b64encode(b'xxx'))
                send('type=wdata')
                self.ae(c.wtcbuf, b'')

            # alias payload that is not valid base64
            t((f'type=walias:{mime}', b'AAA'))
            # alias payload that is not valid UTF-8
            t((f'type=walias:{mime}', b'/w=='))
            # alias packet without a MIME type
            t(('type=walias', standard_b64encode(b'text/rtf')))
            # metadata value that is not valid base64
            t(('type=walias:mime=AAA', standard_b64encode(b'text/rtf')))
            t(('type=wdata:mime=AAA', standard_b64encode(b'xxx')))
            # a malformed read packet must not abort the write request
            c.clear()
            send('type=write:id=w2')
            send('type=read:id=r1', b'AAA')
            self.ae(c.wtcbuf, b'')
            self.assertIsNotNone(crm.in_flight_write_request)
        finally:
            set_boss(None)
