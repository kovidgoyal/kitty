#!/usr/bin/env python
# License: GPLv3 Copyright: 2026, Kovid Goyal <kovid at kovidgoyal.net>

import gc
import os
import re
import tempfile
from base64 import standard_b64decode, standard_b64encode
from unittest.mock import patch

from kitty.launch import EditCmd, EditHandshake, edits_in_flight, parse_edit_message, remote_edit
from kitty.window import Window as KittyWindow

from .base import BaseTest


def encode_msg(*fields: tuple[str, str], simple: frozenset[str] = frozenset({'file_inode', 'file_data', 'version'})) -> str:
    parts = []
    for k, v in fields:
        if k not in simple:
            v = standard_b64encode(v.encode('utf-8')).decode('ascii')
        parts.append(f'{k}={v}')
    return ','.join(parts)


class TestEditInKitty(BaseTest):
    def setUp(self):
        super().setUp()
        self.set_options()
        self.tdir = tempfile.mkdtemp()

    def tearDown(self):
        self.rmtree_ignoring_errors(self.tdir)
        super().tearDown()

    def test_edit_message_parsing(self):
        path = os.path.join(self.tdir, 'file.txt')
        with open(path, 'w') as f:
            f.write('local')
        st = os.stat(path)
        msg = encode_msg(
            ('cwd', self.tdir),
            ('a', '--type=tab'),
            ('a', '+17'),
            ('a', 'file.txt'),
            ('file_inode', f'{st.st_dev}:{st.st_ino}:{st.st_mtime_ns}'),
            ('file_data', standard_b64encode(b'local').decode('ascii')),
        )
        req = parse_edit_message(msg)
        self.ae(req.args, ['--type=tab', '+17', 'file.txt'])
        self.ae(req.cwd, self.tdir)
        self.ae(req.file_inode, (st.st_dev, st.st_ino))
        self.ae(req.file_data, b'local')

        c = EditCmd(msg, False)
        self.ae(c.line_number, 17)
        self.ae(c.file_name, 'file.txt')
        self.ae(c.file_localpath, path)
        self.assertTrue(c.is_local_file)
        # no temporary directory is needed for a local file
        self.ae(c.tdir, '')

    def test_edit_of_non_local_file_uses_own_tdir(self):
        msg = encode_msg(
            ('cwd', self.tdir),
            ('a', 'no-such-file.txt'),
            ('file_inode', '1:2:3'),
            ('file_data', standard_b64encode(b'remote data').decode('ascii')),
        )
        c = EditCmd(msg, True)
        self.assertFalse(c.is_local_file)
        self.assertTrue(c.tdir)
        self.assertNotEqual(os.path.realpath(c.tdir), os.path.realpath(self.tdir))
        self.ae(c.file_localpath, os.path.join(c.tdir, 'no-such-file.txt'))
        with open(c.file_localpath) as f:
            self.ae(f.read(), 'remote data')
        tdir = c.tdir
        del c
        gc.collect()
        self.assertFalse(os.path.exists(tdir), 'The temporary directory created for the edit was not deleted')

    def test_edit_message_cannot_overwrite_internal_state(self):
        # A program writing to the terminal must not be able to point tdir at a
        # directory of its choosing, which would then be deleted recursively
        # when the EditCmd object is destroyed.
        victim = os.path.join(self.tdir, 'victim')
        os.mkdir(victim)
        with open(os.path.join(victim, 'data'), 'w') as f:
            f.write('precious')
        msg = encode_msg(('a', 'x.txt'), ('tdir', victim), ('abort_signaled', 'closed'), ('child_is_remote', 'yes'), ('is_local_file', 'yes'), ('token', '1'))
        c = EditCmd(msg, False)
        self.assertNotEqual(c.tdir, victim)
        self.ae(c.abort_signaled, '')
        self.ae(c.child_is_remote, False)
        self.ae(c.token, -1)
        del c
        gc.collect()
        self.assertTrue(os.path.exists(os.path.join(victim, 'data')), 'The edit protocol message deleted a directory of its choosing')

    def test_unknown_edit_message_keys_are_ignored(self):
        msg = encode_msg(('cwd', self.tdir), ('a', 'x.txt'), ('some_unknown_key', 'value'), ('file_inode', '1:2:3'))
        c = EditCmd(msg, False)
        self.assertFalse(hasattr(c, 'some_unknown_key'))
        # __slots__ prevents even a deliberate attempt at adding state
        with self.assertRaises(AttributeError):
            c.some_unknown_key = 'value'

    def test_malformed_edit_messages(self):
        for inode in ('', 'a:b:c', '1:2', '1:2:x'):
            req = parse_edit_message(encode_msg(('file_inode', inode)))
            self.ae(req.file_inode, (-1, -1))
            self.ae(req.file_size, -1)
        self.assertRaises(ValueError, EditCmd, encode_msg(('version', '1'), ('a', 'x.txt')), False)

    def test_failure_to_start_editor_is_reported(self):
        written = []

        class Window:
            id = 1
            child_is_remote = False
            child = None

            def write_to_child(self, data):
                written.append(data if isinstance(data, str) else data.decode('ascii'))

        msg = encode_msg(('cwd', self.tdir), ('a', '--no-such-option'), ('a', 'x.txt'), ('file_inode', '1:2:3'))
        with patch('kitty.launch.get_boss') as get_boss, patch('kitty.launch.log_error'):
            remote_edit(msg, Window(), 1)
        # an exit code of 1
        self.ae(''.join(written), '\x1bP@kitty-edit2|DONE;MQ==\x1b\\')
        self.assertIn('--no-such-option', get_boss().show_error.call_args.args[1])

        # types that create no window are replaced, as the editor needs one
        for launch_type in ('background', 'clipboard', 'primary'):
            msg = encode_msg(('cwd', self.tdir), ('a', f'--type={launch_type}'), ('a', 'x.txt'), ('file_inode', '1:2:3'))
            with patch('kitty.launch.get_boss'), patch('kitty.launch.get_editor'), patch('kitty.launch.launch', return_value=None) as launch:
                remote_edit(msg, Window(), 1)
            self.ae(launch.call_args.args[1].type, 'overlay')

    def test_edit2_protocol_requires_token(self):
        written: list[str] = []

        class Window:
            id = 1
            child_is_remote = False
            child = None

            def write_to_child(self, data: str) -> None:
                written.append(data)

        window, handshake = Window(), EditHandshake()

        def send(msg: str) -> str:
            written.clear()
            handshake.handle(msg, window)
            return ''.join(written)

        # fails to start an editor, so replies at once
        request = encode_msg(('cwd', self.tdir), ('a', '--no-such-option'), ('a', 'x.txt'), ('file_inode', '1:2:3'))
        with patch('kitty.launch.get_boss') as get_boss, patch('kitty.launch.log_error'):
            for msg in ('', 'junk', f'data:1:0:{request}', 'end:1', 'end:x', 'abort:1'):
                self.ae(send(msg), '', msg)
            challenge = send('hello')
            m = re.fullmatch(r'\x1bP@kitty-edit2\|TOKEN;([A-Za-z0-9+/=]+)\x1b\\', challenge)
            assert m is not None, repr(challenge)
            token = int(standard_b64decode(m.group(1)))
            for msg in (f'data:{token + 1}:0:{request}', f'end:{token + 1}'):
                self.ae(send(msg), '', msg)
            get_boss.return_value.show_error.assert_not_called()
            self.ae(send(f'data:{token}:0:abandoned'), '')
            self.ae(send(f'data:{token}:0:{request[:10]}'), '')
            # a stray hello does not disturb the request being sent
            self.ae(send('hello'), challenge)
            self.ae(send(f'data:{token}:1:{request[10:]}'), '')
            self.ae(send(f'end:{token}'), '\x1bP@kitty-edit2|DONE;MQ==\x1b\\')
            get_boss.return_value.show_error.assert_called_once()
            # the token can be used only once
            self.ae(send(f'end:{token}'), '')

        with patch('kitty.launch.monotonic') as now, patch('kitty.launch.log_error'):
            now.return_value = 1000.0

            def new_token() -> int:
                m = re.fullmatch(r'.*TOKEN;(.+?)\x1b\\', send('hello'))
                assert m is not None
                return int(standard_b64decode(m.group(1)))

            # missing or repeated data fails the request
            for bad_num in (1, 3):
                token = new_token()
                send(f'data:{token}:0:x')
                send(f'data:{token}:1:x')
                self.assertIn('|DONE;', send(f'data:{token}:{bad_num}:x'))
            # an unused token is replaced
            token = new_token()
            now.return_value += 61
            self.ae(send(f'data:{token}:1:x'), '')
            self.assertNotEqual(new_token(), token)

        # an update that cannot be queued is sent again later
        path = os.path.join(self.tdir, 'remote.txt')
        edit = EditCmd(encode_msg(('cwd', self.tdir), ('a', path), ('file_inode', '1:2:3')), False)
        edit.last_mod_time, edit.editor_window_id = -1, 2
        sent: list[bool] = []
        window.write_reply_to_child = lambda data: sent.append(True) or len(sent) > 1
        with patch('kitty.launch.get_boss') as get_boss, patch('kitty.launch.add_timer'):
            get_boss.return_value.window_id_map = {edit.source_window_id: window, 2: window}
            for _ in range(2):
                edit.check_status()
        self.ae(len(sent), 2)

        # only the program that started an edit can abort it
        edit = EditCmd(encode_msg(('cwd', self.tdir), ('a', 'x.txt'), ('file_inode', '1:2:3')), False)
        edit.token = 7
        with patch.dict(edits_in_flight, {window.id: edit}):
            send('abort:8')
            self.assertIn(window.id, edits_in_flight)
            send('abort:7')
            self.assertNotIn(window.id, edits_in_flight)
        self.ae(edit.abort_signaled, 'interrupt')

    def test_old_edit_protocol_is_not_answered(self):
        class Window:
            child = type('Child', (), {'is_read_only': False})()
            old_edit_protocol_reported = False

            def write_to_child(self, data: str) -> None:
                raise AssertionError(f'Data written to the child: {data!r}')

        window = Window()

        def send(*parts: str) -> None:
            for part in parts:
                KittyWindow.handle_remote_edit(window, memoryview(part.encode()))

        with patch('kitty.window.get_boss') as get_boss:
            boss = get_boss.return_value
            send('', '1:x', '0:abort_signaled=interrupt', '')
            boss.show_error.assert_not_called()
            # shown only once per window
            send('0:cwd=eA==', '1:x', '', '0:cwd=eA==', '')
            boss.show_error.assert_called_once()
