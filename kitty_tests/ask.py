#!/usr/bin/env python
# License: GPLv3 Copyright: 2026, Kovid Goyal <kovid at kovidgoyal.net>

import json
import os
import shlex
import signal
import tempfile
from contextlib import suppress
from unittest.mock import Mock, patch

from kitty.constants import kitten_exe

from .base import PTY, BaseTest


class TestAsk(BaseTest):
    def test_password_backspace(self):
        for text, expected in (('abc', 'ab'), ('aé', 'a'), ('a日', 'a'), ('a😀', 'a')):
            with self.subTest(text=text), PTY([kitten_exe(), 'ask', '--type=password', '--message=msg', '--prompt=prompt']) as pty:
                pty.wait_till(lambda: 'prompt' in pty.screen_contents())
                pty.write_to_child(f'{text}\x1b[127uZ\x1b[13u')
                pty.wait_till(lambda: b'@kitty-kitten-result' in pty.received_bytes or b'"response"' in pty.received_bytes)
                pty.wait_till_child_exits(require_exit_code=0)
                self.assertIn(json.dumps(expected + 'Z')[1:-1].encode(), pty.received_bytes)

    def test_pasting_into_kittens(self):
        # the screen must not be drawn for every pasted character
        text = 'some text ' * 100
        for cmd, shown in (
            (['ask', '--type=line', '--message=msg'], text.strip()),
            (['unicode-input'], text.strip()),
            (['ask', '--type=password', '--message=msg'], '*' * len(text)),
        ):
            with self.subTest(cmd=cmd), PTY([kitten_exe(), *cmd], columns=200) as pty:
                pty.wait_till(lambda: any(x in pty.screen_contents() for x in ('msg', 'Hex', 'hex')))
                pty.received_bytes = b''
                pty.write_to_child(f'\x1b[200~{text}\x1b[201~')
                pty.wait_till(lambda: shown in pty.screen_contents().replace('\n', ''))
                self.assertLess(len(pty.received_bytes), 20 * len(text))

    def test_paste_at_remote_file_prompt(self):
        # the end of a paste must not be treated as a response
        with PTY([kitten_exe(), 'remote-file', '--mode=ask', '--path=/xxx', '--hostname=yyy']) as pty:
            pty.wait_till(lambda: 'Cancel' in pty.screen_contents())
            while pty.received_bytes:  # until all of the prompt is drawn
                pty.received_bytes = b''
                with suppress(TimeoutError):
                    pty.wait_till(lambda: bool(pty.received_bytes), timeout=0.2)
            pty.write_to_child('\x1b[200~zz\x1b[201~', flush=True)
            with self.assertRaises(TimeoutError):
                pty.wait_till(lambda: bool(pty.received_bytes), timeout=0.5)
            pty.write_to_child('c')
            pty.wait_till_child_exits(require_exit_code=0)

    def temp_dir(self):
        ans = os.path.realpath(tempfile.mkdtemp())
        self.addCleanup(self.rmtree_ignoring_errors, ans)
        return ans

    def test_running_on_remote_machine(self):
        base = self.temp_dir()

        def write(name, data):
            path = os.path.join(base, name)
            with open(path, 'w') as f:
                f.write(data)
            os.chmod(path, 0o700)
            return path

        # like sshd, runs the arguments after the hostname in a shell
        closed = os.path.join(base, 'closed')
        ssh = write(
            'ssh',
            f"""#!/bin/sh
for x in "$@"; do case "$x" in
    -fN|check) exit 0;;
    exit) touch {shlex.quote(closed)}; exit 0;;
    hostname) case "$*" in *RemoteCommand=none*) echo yyy; exit 0;; esac; exit 255;;
esac; done
while [ "$1" != "--" ]; do shift; done; shift 2; exec sh -c "$*"
""",
        )
        editor = write('my-editor', '#!/bin/sh\nprintf "%s:" editing "$@"; read x; exit $x\n')
        write('ssh.conf', f'remote_file_command wrong\nhostname me@xyz\nremote_file_command {shlex.quote(editor)} --flag\n')
        env = {**os.environ, 'KITTY_CONFIG_DIRECTORY': base, 'TMPDIR': os.path.join(base, 'missing')}

        def run(*args, data=(ssh, 'me@xyz', None, ''), hostname='yyy', rows=25, columns=80):
            cmd = [kitten_exe(), 'remote-file', '--path=/a b', f'--hostname={hostname}', '--ssh-connection-data', json.dumps(data), *args]
            return PTY(cmd, rows=rows, columns=columns, env=env)

        def wait_for(pty, text):
            pty.wait_till(lambda: text in pty.screen_contents())

        with run(rows=16) as pty:
            wait_for(pty, 'Cancel')
            self.assertIn('/a b', pty.screen_contents())
            pty.write_to_child('r')
            wait_for(pty, 'editing:--flag:/a b:')
            pty.write_to_child('0\r')
            pty.wait_till_child_exits(require_exit_code=0)
        self.assertTrue(os.path.exists(closed))
        with run(data=('!#*&$#($domain)(##$', 'docker:x')) as pty:
            wait_for(pty, 'Cancel')
            self.assertNotIn('Run on', pty.screen_contents())
            pty.write_to_child('c')
            pty.wait_till_child_exits(require_exit_code=0)
        with run('--mode=run', hostname='other') as pty:
            wait_for(pty, 'continue anyway')
            pty.write_to_child('n')
            pty.wait_till_child_exits(require_exit_code=0)
            self.assertNotIn(b'editing', pty.received_bytes)
        # overrides from the command line of the ssh kitten and ignored settings
        with run('--mode=run', f'--kitten=remote_file_command={shlex.quote(editor)} --override') as pty:
            wait_for(pty, 'editing:--override:/a b:')
            pty.write_to_child('0\r')
            pty.wait_till_child_exits(require_exit_code=0)
        with open(os.path.join(base, 'ssh.conf')) as f:
            valid_conf = f.read()
        write('ssh.conf', valid_conf + 'remote_file_comand typo\n')
        with run('--mode=run') as pty:
            wait_for(pty, 'Press any key to continue')
            self.assertIn('remote_file_comand', pty.screen_contents().replace('\n', ''))
            pty.write_to_child('q')
            wait_for(pty, 'editing:--flag:/a b:')
            pty.write_to_child('0\r')
            pty.wait_till_child_exits(require_exit_code=0)
        write('ssh.conf', valid_conf)
        with run(rows=21, columns=40) as pty:
            wait_for(pty, 'Cancel')
            self.assertIn('/a b', pty.screen_contents())
            pty.write_to_child('c')
            pty.wait_till_child_exits(require_exit_code=0)
        for code, expected in (('7', 'exit code: 7'), ('127', 'remote_file_command'), ('255', 'was lost')):
            with self.subTest(code=code), run('--mode=run') as pty:
                wait_for(pty, 'editing:--flag:/a b:')
                pty.write_to_child(f'{code}\r')
                wait_for(pty, 'Press any key')
                self.assertIn(expected, pty.screen_contents().replace('\n', ''))
                self.assertIn('editing:', pty.screen_contents(), 'output of the program was removed')
                pty.write_to_child('q')
                pty.wait_till_child_exits(require_exit_code=0)
        # the connection must be closed when the window is
        os.remove(closed)
        with run('--mode=run') as pty:
            wait_for(pty, 'editing:--flag:/a b:')
            os.kill(pty.child_pid, signal.SIGHUP)
            pty.wait_till_child_exits()
        self.assertTrue(os.path.exists(closed))

    def test_remote_file_ssh_kitten_overrides(self):
        from kittens.remote_file.main import ssh_kitten_overrides

        cmd = ['kitten', 'ssh', '--kitten', 'remote_file_command=a b', '--kitten=login_shell=sh', '-p', '2', 'host']
        self.ae(ssh_kitten_overrides(cmd), ['--kitten=remote_file_command=a b'])

    def test_remote_file_result(self):
        # programs on the remote machine must not be able to have things opened on this one
        from kittens.remote_file.main import handle_result

        self.set_options()
        base = self.temp_dir()
        tdir = os.path.join(base, 'kitty-remote-file-open-1')
        os.mkdir(tdir)
        path = os.path.join(tdir, 'file')
        with open(path, 'w'), open(os.path.join(base, 'other'), 'w'):
            pass
        boss = Mock()
        with patch('kittens.remote_file.main.open_cmd') as open_cmd:
            for q in ({'a': 1}, ['x'], 'https://example.com', 'https://example.com/kitty-remote-file-open-1/x', os.path.join(base, 'other'), path + 'x'):
                handle_result([], q, 0, boss)
                open_cmd.assert_not_called()
            handle_result([], path, 0, boss)
            self.ae(open_cmd.call_args.args[1], path)
            boss.atexit.rmtree.assert_called_once_with(tdir)
