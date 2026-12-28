#!/usr/bin/env python
# License: GPLv3 Copyright: 2026, Kovid Goyal <kovid at kovidgoyal.net>

import json
from contextlib import suppress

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
