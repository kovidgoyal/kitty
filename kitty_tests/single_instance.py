#!/usr/bin/env python
# License: GPL v3 Copyright: 2026, Kovid Goyal <kovid at kovidgoyal.net>

import fcntl
import json
import os
import select
import socket
import subprocess
import sys
from contextlib import ExitStack, closing, contextmanager
from pathlib import Path
from tempfile import TemporaryDirectory

from kitty.constants import kitty_exe

from .base import BaseTest


class TestSingleInstance(BaseTest):
    @contextmanager
    def listen(self, group):
        name = f'kitty-ipc-{os.geteuid()}-{group}'
        with ExitStack() as stack:
            server = stack.enter_context(socket.socket(socket.AF_UNIX, socket.SOCK_STREAM))
            if sys.platform.startswith('linux'):
                server.bind('\0' + name)
            elif sys.platform == 'darwin':
                socket_dir = subprocess.check_output(['getconf', 'DARWIN_USER_CACHE_DIR'], text=True).strip()
                path = Path(socket_dir) / name
                lock_path = path.with_suffix('.lock')
                lock = stack.enter_context(lock_path.open('xb'))
                stack.callback(lock_path.unlink, missing_ok=True)
                fcntl.lockf(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
                server.bind(str(path))
                stack.callback(path.unlink, missing_ok=True)
            else:
                self.skipTest('No single instance socket fixture for this platform')
            server.listen()
            server.settimeout(10)
            yield server

    def test_single_instance_client(self):
        group = f'test-{os.getpid()}'
        with self.listen(group) as server:
            p = subprocess.Popen(
                [kitty_exe(), '--single-instance', f'--instance-group={group}', '--title', 'si-test-title'],
                env=dict(os.environ, KITTY_SINGLE_INSTANCE_TEST='xyz'),
                stdout=subprocess.PIPE,
                stderr=subprocess.STDOUT,
            )
            try:
                with closing(server.accept()[0]) as peer:
                    data = b''
                    while True:
                        d = peer.recv(8192)
                        if not d:
                            break
                        data += d
                output = p.communicate(timeout=30)[0].decode()
            finally:
                if p.poll() is None:
                    p.kill()
                    p.wait()
            self.assertEqual(p.returncode, 0, f'kitty --single-instance failed with output: {output}')
            msg = json.loads(data.decode('utf-8'))
            self.assertEqual(msg['cmd'], 'new_instance')
            self.assertIn('si-test-title', msg['args'])
            self.assertEqual(msg['cwd'], os.getcwd())
            self.assertEqual(msg['environ'].get('KITTY_SINGLE_INSTANCE_TEST'), 'xyz')

    def test_logout_restore_launch_in_occupied_group(self):
        from kitty.logout_session import SNAPSHOT_ENV_VAR

        group = f'test-restore-{os.getpid()}'
        with self.listen(group) as server, TemporaryDirectory() as tdir:
            dump = Path(tdir) / 'dump'
            dump.write_text('draw replayed locally\n', encoding='utf-8')
            env = {k: os.environ[k] for k in ('ASAN_OPTIONS', 'DYLD_LIBRARY_PATH', 'LD_LIBRARY_PATH', 'PYTHONHOME') if k in os.environ}
            env.update({'HOME': tdir, 'KITTY_CONFIG_DIRECTORY': tdir, SNAPSHOT_ENV_VAR: tdir})
            # Replay has output of its own when the launcher continues into Python.
            p = subprocess.run(
                [kitty_exe(), '--single-instance', f'--instance-group={group}', '--config=NONE', '--replay-commands', str(dump)],
                env=env,
                stdin=subprocess.DEVNULL,
                capture_output=True,
                text=True,
                timeout=30,
            )
            self.assertEqual(p.returncode, 0, p.stderr)
            self.assertEqual(p.stdout, 'replayed locally')
            self.assertFalse(select.select([server], [], [], 0)[0], 'restore was forwarded to the existing instance')
            if sys.platform == 'darwin':
                path = Path(server.getsockname())
                self.assertTrue(path.is_socket())
                self.assertTrue(path.with_suffix('.lock').is_file())
