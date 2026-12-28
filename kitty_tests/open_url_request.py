#!/usr/bin/env python
# License: GPLv3 Copyright: 2026, Kovid Goyal <kovid at kovidgoyal.net>

import json
import re
from base64 import standard_b64encode
from functools import partial
from types import SimpleNamespace
from urllib.parse import urlparse

import kitty.fast_data_types as defines
from kitty.constants import read_kitty_resource
from kitty.machine_id import machine_id
from kitty.open_url_request import MACHINE_ID_KEY, InvalidRequest, Request, error_reply, is_remote_machine, is_remote_url, ok_reply, parse_request, query_reply
from kitty.utils import host_of_netloc, is_local_netloc, is_loopback_name, is_same_host
from kitty.window import Window

from .base import BaseTest, parse_bytes


def b64(x: str, pad: bool = True) -> str:
    ans = standard_b64encode(x.encode()).decode()
    return ans if pad else ans.rstrip('=')


class TestOpenUrlRequest(BaseTest):
    def test_open_url_request_parsing(self):
        url = 'https://kovidgoyal.net/kitty/'
        for raw, expected in {
            'i=q:p=?': Request('q', True),
            'p=?:i=q:s=12': Request('q', True),
            f'i=a:s=12;{b64(url)}': Request('a', serial=12, url=url),
            f's=2147483647:i=a;{b64(url, False)}': Request('a', serial=2147483647, url=url),
            f'i=a:s=1:t={b64("the docs")}:m={b64("1:abc")}:x=unknown;{b64(url)}': Request('a', serial=1, url=url, text='the docs', machine_id='1:abc'),
            f'i=a:s=1;{b64("file:///etc/hosts")}': Request('a', serial=1, url='file:///etc/hosts'),
            # the last value of a repeated key is used
            f'i=x:s=5:i=a:s=1;{b64(url)}': Request('a', serial=1, url=url),
            # unknown values of p are operations that are not supported, the
            # rest of the request is not looked at
            'i=a:p=x': Request('a', error='ENOTSUP'),
            'i=a:p=:s=junk;!': Request('a', error='ENOTSUP'),
        }.items():
            self.ae(parse_request(raw), expected, raw)
        # Requests without a valid identifier or with malformed metadata are ignored
        for raw in ('', 'i=', 's=1', 'i=a b:s=1', 'i=a:s', 'i=a:p=x:', 'i=a:p', f'i={"a" * 65}:s=1'):
            with self.assertRaises(InvalidRequest, msg=raw):
                parse_request(raw)
        # Other invalid requests get an error
        for raw in (
            f'i=a;{b64(url)}',
            f'i=a:s=0;{b64(url)}',
            f'i=a:s=2147483648;{b64(url)}',
            f'i=a:s=-1;{b64(url)}',
            f'i=a:s=²;{b64(url)}',
            'i=a:s=1',
            'i=a:s=1;',
            'i=a:s=1;not base64!',
            f'i=a:s=1;{b64("kovidgoyal.net")}',
            f'i=a:s=1;{b64("https://x/" + "a" * 8192)}',
            f'i=a:s=1;{b64("https://x/a" + chr(10))}',
            f'i=a:s=1;{b64("https://x/a" + chr(0x9B))}',
            f'i=a:s=1;{standard_b64encode(b"https://x/\xff").decode()}',
            f'i=a:s=1:t={b64("a" + chr(27))};{b64(url)}',
            f'i=a:s=1:t={b64("a" * 1025)};{b64(url)}',
            f'i=a:s={"1" * 5000};{b64(url)}',
            f'i=a:s=01234567890;{b64(url)}',
            f'i=a:s=1;{b64(url)}!',
            f'i=a:s=1;{b64(url)[:4]}\n{b64(url)[4:]}',
        ):
            self.ae(parse_request(raw), Request('a', error='EINVAL'), raw)
        req = Request('a1')
        self.ae(query_reply(req), '5525;i=a1:p=?;k=m,s,t')
        self.ae(ok_reply(req), '5525;i=a1;ok')
        self.ae(error_reply(req, 'ENOINPUT'), '5525;i=a1:e=ENOINPUT')

    def test_open_url_request_machine_id(self):
        local = '1:' + machine_id(MACHINE_ID_KEY)
        self.assertFalse(is_remote_machine(local))
        for mid in ('1:' + 'a' * 64, '2:' + local[2:], local[2:], '', '1:'):
            self.assertTrue(is_remote_machine(mid), mid)
        # Without a machine id, only file URLs with the hostname of this
        # machine are local, with it, those with no hostname, localhost or
        # the hostname of this machine, if the machine id is the same
        for u, mid, remote in (
            ('file:///x', '', True),
            ('file://localhost/x', '', True),
            ('file://myhost/x', '', False),
            ('file://myhost:22/x', '', False),
            ('file://other/x', '', True),
            ('file:///x', local, False),
            ('file://localhost/x', local, False),
            ('file://myhost/x', local, False),
            ('file://other/x', local, True),
            ('file:///x', '1:abc', True),
            ('file://myhost/x', '1:abc', True),
        ):
            self.ae(is_remote_url(Request('a', serial=1, url=u, machine_id=mid), 'myhost'), remote, (u, mid))

    def test_local_host_names(self):
        # The same cases are used to test the Go version
        groups = json.loads(read_kitty_resource('local_host_tests.json', __name__.rpartition('.')[0]))
        for g in groups:
            local_hostname = g['local_hostname']
            for url, kind in g['tests']:
                netloc = urlparse(url).netloc
                host = host_of_netloc(netloc)
                q = (url, local_hostname)
                self.ae(is_loopback_name(host), kind == 'loopback', q)
                self.ae(is_same_host(host, local_hostname), kind == 'this', q)
                if local_hostname:  # an empty one means the actual hostname
                    self.ae(is_local_netloc(netloc, local_hostname), kind != 'other', q)

    def test_open_url_request_handling(self):
        s = self.create_screen(cols=10, lines=5)
        w = defines.create_mock_window(s)
        parse_bytes(s, b'\x1b[=33u')
        opened = []
        win = SimpleNamespace(
            screen=s,
            child=SimpleNamespace(is_read_only=False),
            # so that invalid requests are not logged during the test
            open_url_invalid_request_logged=True,
            focused=True,
            open_url=lambda *a, **kw: opened.append((a, kw)),
        )
        win.is_active_in_focused_os_window = lambda: win.focused
        url = 'https://kovidgoyal.net/kitty/'

        def key():
            s.callbacks.wtcbuf = b''
            defines.send_mock_key_to_window(w, defines.GLFW_FKEY_ENTER, defines.GLFW_MOD_CONTROL)
            m = re.match(r'\x1b\[13;5;;(\d+)u$', s.callbacks.wtcbuf.decode())
            assert m is not None, s.callbacks.wtcbuf
            return int(m.group(1))

        def request(raw):
            s.callbacks.wtcbuf = b''
            opened.clear()
            Window.open_url_request(win, memoryview(raw.encode()))  # type: ignore
            return s.callbacks.wtcbuf.decode()

        def reply(x):
            return f'\x1b]5525;{x}\x1b\\'

        # Requests are left to the kitty that controls the window
        win.child.is_read_only = True
        self.ae(request('i=q:p=?'), '')
        win.child.is_read_only = False
        self.ae(request('i=q:p=?'), reply('i=q:p=?;k=m,s,t'))
        # Opened as if the user clicked on a hyperlink, unsupported operations
        # do not use up the serial
        serial = key()
        self.ae(request(f'i=x:p=other:s={serial};{b64(url)}'), reply('i=x:e=ENOTSUP'))
        self.ae(request(f'i=a:s={serial}:t={b64("docs")};{b64(url)}'), reply('i=a;ok'))
        self.ae(opened, [((url,), {'hyperlink_id': 1, 'text': 'docs', 'is_remote': True})])
        # Only once
        self.ae(request(f'i=b:s={serial};{b64(url)}'), reply('i=b:e=ENOINPUT'))
        self.ae(opened, [])
        # The machine id tells whether the URL is from another machine
        serial = key()
        self.ae(request(f'i=c:s={serial}:m={b64("2:x")};{b64("file:///etc/hosts")}'), reply('i=c;ok'))
        self.ae(opened, [(('file:///etc/hosts',), {'hyperlink_id': 1, 'text': '', 'is_remote': True})])
        serial = key()
        self.ae(request(f'i=c:s={serial}:m={b64("1:" + machine_id(MACHINE_ID_KEY))};{b64("file:///etc/hosts")}'), reply('i=c;ok'))
        self.ae(opened[0][1]['is_remote'], False)
        # Only in the window the user is interacting with
        serial = key()
        win.focused = False
        self.ae(request(f'i=d:s={serial};{b64(url)}'), reply('i=d:e=ENOTFOCUSED'))
        win.focused = True
        self.ae(request(f'i=d:s={serial};{b64(url)}'), reply('i=d;ok'))
        # Invalid requests
        self.ae(request(f'i=e:s=1;{b64("no scheme")}'), reply('i=e:e=EINVAL'))
        self.ae(request('i=:s=1'), '')
        # Not if the user does not want hyperlinks opened
        serial = key()
        self.set_options({'allow_hyperlinks': False})
        self.ae(request(f'i=f:s={serial};{b64(url)}'), reply('i=f:e=EDISABLED'))
        self.assertEqual(opened, [])

    def test_open_url_remote_files(self):
        self.set_options()
        remote = []
        win = SimpleNamespace(open_url_handler=None, child=SimpleNamespace(remote_domain=''), handle_remote_file=lambda *a: remote.append(a))
        win.handle_remote_file_url = partial(Window.handle_remote_file_url, win)
        win.window_for_files = lambda: win
        # The hostname of remote files is not known when they have none or localhost
        for u, expected in (('file:///x/y', ('', '/x/y')), ('file://localhost/x', ('', '/x')), ('file://h:22/x%20y', ('h:22', '/x y'))):
            remote.clear()
            Window.open_url(win, u, 1, is_remote=True)  # type: ignore
            self.ae(remote, [expected])
