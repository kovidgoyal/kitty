#!/usr/bin/env python
# License: GPLv3 Copyright: 2026 Kovid Goyal <kovid at kovidgoyal.net>

import json
import os
import subprocess
import sys
import tempfile
import time
from types import MethodType
from typing import Any, cast
from unittest.mock import Mock, patch

from kitty.constants import kitty_exe
from kitty.rc.base import PayloadGetter, all_command_names, command_for_name

from .base import BaseTest


class Window:
    def __init__(self, id: int, os_window_id: int):
        self.id = id
        self.os_window_id = os_window_id


class Boss:
    def __init__(self, windows: list[Window]):
        self.active_window = windows[0]
        self.all_windows = windows

    def match_windows(self, expr: str, self_window: Window | None = None):
        if expr == 'all':
            yield from self.all_windows
            return
        for window in self.all_windows:
            if str(window.id) == expr:
                yield window

    def match_tabs(self, expr: str):
        if expr == 'all':
            yield list(self.all_windows)


class TestRemoteControl(BaseTest):
    def test_listen_on_stale_socket(self):
        import socket
        from collections.abc import Callable

        from kitty.boss import listen_on

        unlinked: list[str] = []
        closers: list[Callable[[], None]] = []
        fake_atexit = cast(Any, Mock(unlink=unlinked.append))

        def listen(spec: str) -> str:
            return listen_on(spec, fake_atexit)[1]

        with patch('atexit.register', closers.append), tempfile.TemporaryDirectory() as tdir:
            try:
                path = os.path.join(tdir, 'sock')
                # A socket left behind by a process that was killed
                stale = socket.socket(socket.AF_UNIX)
                stale.bind(path)
                stale.close()
                self.assertTrue(os.path.exists(path))
                self.ae(listen(f'unix:{path}'), f'unix:{path}')
                self.ae(unlinked, [path])
                # The socket is now live, so a second listener must fail and not remove it
                with self.assertRaisesRegex(OSError, 'Another process is already listening'):
                    listen(f'unix:{path}')
                with socket.socket(socket.AF_UNIX) as c:
                    c.connect(path)
                # A file that is not a socket must never be removed
                fpath = os.path.join(tdir, 'file')
                with open(fpath, 'w') as f:
                    f.write('x')
                with self.assertRaisesRegex(OSError, 'not a socket'):
                    listen(f'unix:{fpath}')
                self.assertTrue(os.path.exists(fpath))
                if sys.platform.startswith('linux'):
                    # Abstract sockets have no file and are unaffected. They
                    # are only supported on Linux.
                    name = f'@kitty-test-listen-{os.getpid()}'
                    listen(f'unix:{name}')
                    with self.assertRaises(OSError):
                        listen(f'unix:{name}')
            finally:
                for close in closers:
                    close()

    def test_listen_on_random_port_from_config(self):
        from kitty.main import expand_listen_on
        from kitty.utils import parse_address_spec

        for spec, host in (
            ('tcp:localhost:1234', 'localhost'),
            ('tcp:localhost', 'localhost'),
            ('tcp:127.0.0.1:0', '127.0.0.1'),
            ('tcp6:[::1]:0', '::1'),
            ('tcp6:[::1]', '::1'),
            ('tcp:[::1]:1234', '::1'),
            ('tcp6:::1:0', '::1'),
        ):
            self.ae(parse_address_spec(expand_listen_on(spec, True, {}))[1], (host, 0), spec)

    def test_set_font_size_mapping(self):
        from kitty.boss import Boss as KittyBoss
        from kitty.rc.base import RemoteControlErrorWithoutTraceback

        for all_windows in (False, True):
            for value, operation, size in (
                ('12.5', None, 12.5),
                ('0', None, 0.0),
                ('+2', '+', 2.0),
                ('-2', '-', 2.0),
                ('*1.5', '*', 1.5),
                ('/2', '/', 2.0),
            ):
                with self.subTest(all_windows=all_windows, value=value):
                    boss = Mock(spec=KittyBoss)
                    args = ('set-font-size',) + (('--all',) if all_windows else ()) + ('--', value)
                    KittyBoss.call_remote_control(boss, None, args)
                    boss.change_font_size.assert_called_once_with(all_windows, operation, size)
        for value in ('*-2', '+-2', '/0', '*0', '+0', '-0', '*nan', '/inf', 'inf', '-nan', '*', '', 'abc'):
            with self.subTest(value=value):
                boss = Mock(spec=KittyBoss)
                with self.assertRaises(Exception):
                    KittyBoss.call_remote_control(boss, None, ('set-font-size', '--', value))
                boss.change_font_size.assert_not_called()
        # payloads sent directly by kitten @ bypass message_to_kitty
        command = command_for_name('set-font-size')
        for payload in ({'size': -2, 'increment_op': '+'}, {'size': 0, 'increment_op': '/'}, {'size': -1}):
            with self.subTest(payload=payload):
                boss = Mock(spec=KittyBoss)
                with self.assertRaises(RemoteControlErrorWithoutTraceback):
                    command.response_from_kitty(boss, None, PayloadGetter(command, payload))
                boss.change_font_size.assert_not_called()

    def test_signal_child_names(self):
        import signal

        from kitty.boss import Boss as KittyBoss
        from kitty.rc.base import RemoteControlErrorWithoutTraceback

        command = command_for_name('signal-child')
        # kitten @ sends the signal names as typed
        window = Mock()
        command.response_from_kitty(Mock(spec=KittyBoss), window, PayloadGetter(command, {'signals': ['sigterm', 'SIGUSR1', 'SigHup']}))
        window.signal_child.assert_called_once_with(signal.SIGTERM, signal.SIGUSR1, signal.SIGHUP)
        for bad in ('SIGNOPE', 'SIG_IGN', 'signal'):
            with self.subTest(bad=bad):
                window = Mock()
                with self.assertRaises(RemoteControlErrorWithoutTraceback):
                    command.response_from_kitty(Mock(spec=KittyBoss), window, PayloadGetter(command, {'signals': ['SIGTERM', bad]}))
                window.signal_child.assert_not_called()
        # the signal_child action in kitty.conf
        from kitty.options.utils import signal_child_parse

        self.assertEqual(signal_child_parse('signal_child', 'sigterm SIG_IGN SIGNOPE SigUsr1'), ('signal_child', (signal.SIGTERM, signal.SIGUSR1)))

    def test_launch_wait_for_child_to_exit(self):
        from types import SimpleNamespace

        from kitty.boss import Boss as KittyBoss
        from kitty.launch import process_exit_token_pipe, watch_for_held_program_exit
        from kitty.program_status import ProgramStatus
        from kitty.rc.base import RemoteControlErrorWithoutTraceback
        from kitty.window import Window as KittyWindow

        # the token is in the pipe, the write end of which is closed
        fd = process_exit_token_pipe('tok3n')
        try:
            self.assertTrue(os.get_inheritable(fd))
            self.ae((os.read(fd, 64), os.read(fd, 64)), (b'tok3n', b''))
        finally:
            os.close(fd)

        command = command_for_name('launch')

        def launch(**payload: Any) -> tuple[Mock, Any, Any]:
            "Returns the responder, the window and the callback for the death of the process of the window"
            responder = Mock()
            boss = Mock(spec=KittyBoss)
            w = SimpleNamespace(
                id=1,
                child=SimpleNamespace(notify_on_exit=lambda callback: boss.monitor_pid(123, callback)),
                actions_on_close=[],
                reporting_actions_on_close=[],
                on_held_program_exit=None,
                program_status=ProgramStatus(),
                as_text=lambda as_ansi, add_history: f'output {as_ansi=} {add_history=}',
            )

            def do_launch(boss: Any, opts: Any, args: Any, child_death_callback: Any = None, **kw: Any) -> Any:
                # as _launch() does
                if child_death_callback is not None:
                    if opts.hold:
                        watch_for_held_program_exit(cast(KittyWindow, w), 'tok3n', child_death_callback)
                    else:
                        w.child.notify_on_exit(child_death_callback)
                return w

            with (
                patch('kitty.rc.launch.do_launch', do_launch),
                patch.object(command, 'create_async_responder', return_value=responder),
                patch.object(command, 'tabs_for_match_payload', return_value=[]),
            ):
                command.response_from_kitty(boss, None, PayloadGetter(command, payload))
            boss.monitor_pid.assert_called_once()
            self.ae(boss.monitor_pid.call_args.args[0], 123)
            return responder, w, boss.monitor_pid.call_args.args[1]

        def close(w: Any) -> None:
            # the exit status is not known when the window is closed by the user
            for action in (*w.reporting_actions_on_close, *w.actions_on_close):
                action(w)

        def held_program_exited(w: Any, exit_status: int, token: str = 'tok3n') -> None:
            KittyWindow.program_status_report(cast(KittyWindow, w), memoryview(f'process-exited:status={exit_status}:token={token}'.encode()))

        responder, w, died = launch(wait_for_child_to_exit=True)
        died(3 << 8, None)
        responder.send_data.assert_called_once_with('3')
        close(w)
        responder.send_data.assert_called_once()
        responder, w, died = launch(wait_for_child_to_exit=True)
        died(9, None)
        responder.send_data.assert_called_once_with('SIGKILL')

        # the output is captured when the window is closed, whether before or after the child exits
        responder, w, died = launch(wait_for_child_to_exit=True, capture_output='plain')
        died(0, None)
        responder.send_data.assert_not_called()
        close(w)
        responder.send_data.assert_called_once_with('0\noutput as_ansi=False add_history=True')
        responder, w, died = launch(wait_for_child_to_exit=True, capture_output='ansi')
        close(w)
        responder.send_data.assert_not_called()
        died(1 << 8, None)
        responder.send_data.assert_called_once_with('1\noutput as_ansi=True add_history=True')

        # with --hold the exit of the program is reported by the run-shell kitten, not that of the shell
        for capture, expected in (('none', '2'), ('plain', '2\noutput as_ansi=False add_history=True')):
            responder, w, died = launch(wait_for_child_to_exit=True, hold=True, capture_output=capture)
            # the reporting does not prevent the window from being saved in a session
            self.ae(w.actions_on_close, [])
            # without the token the report can come from the output of the program
            KittyWindow.program_status_report(cast(KittyWindow, w), memoryview(b'process-exited:status=0'))
            held_program_exited(w, 0, 'wrong')
            responder.send_data.assert_not_called()
            held_program_exited(w, 2 << 8)
            responder.send_data.assert_called_once_with(expected)
            # neither a second report nor the exit of the shell are reported
            held_program_exited(w, 5 << 8)
            close(w)
            died(7 << 8, None)
            responder.send_data.assert_called_once()
        # the window is closed before the program exits, the exit of the
        # process of the window is reported, as without --hold
        responder, w, died = launch(wait_for_child_to_exit=True, hold=True, capture_output='plain')
        close(w)
        responder.send_data.assert_not_called()
        died(1, None)
        responder.send_data.assert_called_once_with('SIGHUP\noutput as_ansi=False add_history=True')
        held_program_exited(w, 0)
        responder.send_data.assert_called_once()
        # the program never reports its exit, such as when a launch wrapper holds the window
        responder, w, died = launch(wait_for_child_to_exit=True, hold=True)
        died(4 << 8, None)
        responder.send_data.assert_called_once_with('4')
        self.assertIsNone(w.on_held_program_exit)

        for payload in (
            {'capture_output': 'plain'},
            {'wait_for_child_to_exit': True, 'capture_output': 'plain', 'type': 'background'},
            {'wait_for_child_to_exit': True, 'capture_output': 'plain', 'focus_existing': 'id:1'},
        ):
            with self.subTest(payload=payload), self.assertRaises(RemoteControlErrorWithoutTraceback):
                launch(**payload)

    def test_action_parse_errors(self):
        from kitty.boss import Boss as KittyBoss
        from kitty.rc.base import RemoteControlErrorWithoutTraceback
        from kitty.remote_control import handle_cmd

        self.set_options()
        for action in ('goto_tab not-a-number', 'set_font_size invalid', 'unknown_action argument', 'goto_tab 1'):
            with self.subTest(action=action):
                boss = Mock(spec=KittyBoss, active_window=None, window_for_dispatch=None, dispatch_action=Mock(return_value=True))
                boss.combine = MethodType(KittyBoss.combine, boss)
                request = {'cmd': 'action', 'version': [0, 26, 0], 'payload': {'action': action}}
                if action == 'goto_tab 1':
                    self.ae(handle_cmd(boss, None, request, 0, None), {'ok': True})
                    boss.dispatch_action.assert_called_once()
                else:
                    with self.assertRaises(RemoteControlErrorWithoutTraceback) as cm:
                        handle_cmd(boss, None, request, 0, None)
                    msg = str(cm.exception)
                    self.assertTrue(msg.startswith(f'Failed to parse action: {action}: '), msg)
                    if action == 'unknown_action argument':
                        self.ae(msg, f'Failed to parse action: {action}: Unknown action: unknown_action')
                    boss.dispatch_action.assert_not_called()
                boss.show_error.assert_not_called()

    def test_cancel_async_auth_bypass(self):
        from kitty.boss import Boss as KittyBoss
        from kitty.remote_control import handle_cmd, is_cmd_allowed

        self.set_options({'remote_control_password': {'secret': frozenset(('ls',))}})
        base = {'cmd': 'send_text', 'version': [0, 26, 0], 'payload': {'data': 'text:x'}, 'cancel_async': True}
        for extra in ({'async_id': 'x'}, {'async_id': 'x', 'password': 'wrong'}, {'async_id': 'x', 'password': 'secret'}, {'async': ''}):
            with self.subTest(extra=extra):
                self.assertIsNot(is_cmd_allowed({**base, **extra}, None, False, {}), True)
        # a genuine cancellation is allowed without a password and must only cancel
        pcmd = {**base, 'async': 'x'}
        self.assertIs(is_cmd_allowed(pcmd, None, False, {}), True)
        command = command_for_name('send_text')
        with patch.object(command, 'response_from_kitty') as rfk, patch.object(command, 'cancel_async_request') as car:
            self.assertIsNone(handle_cmd(Mock(spec=KittyBoss), None, pcmd, 0, None))
        rfk.assert_not_called()
        car.assert_called_once()
        # a cancellation must not register its stream, otherwise later requests
        # on that stream would be allowed without authentication
        from kitty.remote_control import active_streams, close_active_stream

        sid = 'cancel-async-stream'
        self.addCleanup(close_active_stream, sid)
        pcmd = {'cmd': 'run', 'version': [0, 26, 0], 'stream_id': sid, 'async': 'y', 'cancel_async': True}
        self.assertIs(is_cmd_allowed(pcmd, None, False, {}), True)
        command = command_for_name('run')
        with patch.object(command, 'response_from_kitty') as rfk, patch.object(command, 'cancel_async_request') as car:
            self.assertIsNone(handle_cmd(Mock(spec=KittyBoss), None, pcmd, 0, None))
        rfk.assert_not_called()
        car.assert_called_once()
        self.assertNotIn(sid, active_streams)
        pcmd = {'cmd': 'run', 'version': [0, 26, 0], 'stream_id': sid, 'payload': {'cmdline': ['true'], 'data': ''}}
        self.assertIsNot(is_cmd_allowed(pcmd, None, False, {}), True)

    def test_stream_continuation_auth(self):
        from base64 import standard_b64encode

        from kitty.boss import Boss as KittyBoss
        from kitty.remote_control import abort_active_stream, abort_active_streams_from, active_streams, handle_cmd, is_cmd_allowed

        self.set_options({'remote_control_password': {'secret': frozenset(('ls',))}})
        command = command_for_name('run')

        def cleanup() -> None:
            for sid in tuple(active_streams):
                abort_active_stream(sid)

        self.addCleanup(cleanup)

        def chunk(sid: str, data: bytes = b'x', payload: dict[str, Any] | None = None, **kw: Any) -> dict[str, Any]:
            p: dict[str, Any] = {'cmdline': ['true'], 'data': standard_b64encode(data).decode('ascii'), **(payload or {})}
            return {'cmd': 'run', 'version': [0, 26, 0], 'stream_id': sid, 'async': 'a-' + sid, 'payload': p, **kw}

        def open_stream(sid: str, peer_id: int = 0, window: Window | None = None) -> None:
            # handle_cmd() is only called for authorized requests
            r = handle_cmd(Mock(spec=KittyBoss), window, chunk(sid, stream=True), peer_id, None)
            self.ae(r, {'ok': True, 'stream': True})
            self.assertIn(sid, active_streams)

        def allowed(pcmd: dict[str, Any], peer_id: int = 0, window: Window | None = None) -> bool:
            return is_cmd_allowed(pcmd, cast(Any, window), peer_id > 0, {}, peer_id) is True

        # continuations from the same origin with only the data changed are allowed
        open_stream('s1', peer_id=7)
        self.assertTrue(allowed(chunk('s1', b'y'), 7))
        self.assertTrue(allowed(chunk('s1', b''), 7))
        # continuations must not change anything other than the data
        self.assertFalse(allowed(chunk('s1', payload={'cmdline': ['evil']}), 7))
        self.assertFalse(allowed(chunk('s1', payload={'env': ['A=b']}), 7))
        self.assertFalse(allowed({**chunk('s1'), 'async': 'other'}, 7))
        self.assertFalse(allowed({**chunk('s1'), 'cmd': 'set-window-logo'}, 7))
        # continuations must come from the origin that opened the stream
        self.assertFalse(allowed(chunk('s1'), 8))
        self.assertFalse(allowed(chunk('s1'), 0, Window(7, 1)))
        self.assertFalse(allowed(chunk('unknown'), 7))

        # cancellations only abort streams opened from the same origin
        cancel = {'cmd': 'run', 'version': [0, 26, 0], 'stream_id': 's1', 'async': 'a-s1', 'cancel_async': True}
        self.assertIsNone(handle_cmd(Mock(spec=KittyBoss), None, dict(cancel), 8, None))
        self.assertIn('s1', active_streams)
        buffers = command.stream_in_flight.buffers
        s1 = buffers['s1']
        self.assertIsNone(handle_cmd(Mock(spec=KittyBoss), None, dict(cancel), 7, None))
        self.assertNotIn('s1', active_streams)
        self.assertNotIn('s1', buffers)
        self.assertTrue(s1.closed)
        self.assertFalse(allowed(chunk('s1'), 7))

        # streams are aborted when the peer or window that opened them goes away
        w = Window(5, 1)
        open_stream('s2', peer_id=7)
        open_stream('s3', window=w)
        self.assertTrue(allowed(chunk('s3'), 0, w))
        abort_active_streams_from(peer_id=7)
        self.assertNotIn('s2', active_streams)
        self.assertIn('s3', active_streams)
        self.assertNotIn('s2', buffers)
        self.assertIn('s3', buffers)
        abort_active_streams_from(window_id=w.id)
        self.assertNotIn('s3', active_streams)
        self.assertNotIn('s3', buffers)

        # streams of the same command can be in flight together and are aborted independently
        open_stream('s4', peer_id=7)
        open_stream('s5', peer_id=8)
        self.assertIn('s4', active_streams)
        abort_active_stream('s4')
        self.assertNotIn('s4', active_streams)
        self.assertNotIn('s4', buffers)
        self.ae(buffers['s5'].getvalue(), b'x')
        self.assertFalse(allowed(chunk('s4'), 7))
        self.assertTrue(allowed(chunk('s5'), 8))

        # the number of registered streams and hence of their buffers is bounded
        for i in range(40):
            open_stream(f'many-{i}', peer_id=9)
        self.ae(set(buffers), set(active_streams))
        self.ae(len(active_streams), 32)
        self.assertNotIn('many-0', active_streams)
        self.assertIn('many-39', active_streams)

    def test_async_requests(self):
        from kitty.boss import Boss as KittyBoss
        from kitty.remote_control import active_async_requests, handle_cmd, send_response_to_client
        from kitty.types import AsyncResponse, DataAccepted

        responses: list[tuple[int, Any]] = []
        command = command_for_name('run')

        def run(async_id: str, peer_id: int, result: Any = None, **kw: Any) -> Any:
            pcmd = {'cmd': 'run', 'version': [0, 26, 0], 'async': async_id, **kw}
            with patch.object(command, 'response_from_kitty', side_effect=[result]):
                return handle_cmd(Mock(spec=KittyBoss), None, pcmd, peer_id, None)

        self.addCleanup(active_async_requests.clear)
        active_async_requests.clear()
        with patch('kitty.remote_control.send_response_to_peer', side_effect=lambda *a: responses.append(a)):
            # nothing is remembered about requests that are finished
            self.ae(run('a', -1, 'data'), {'ok': True, 'data': 'data'})
            self.assertRaises(ValueError, run, 'a', -1, ValueError('x'))
            self.assertFalse(active_async_requests)
            # programs in domains are told that there will be no response
            for peer_id, result, expected in ((-1, AsyncResponse(), [(-1, None)]), (1, AsyncResponse(), []), (-1, DataAccepted(), [])):
                responses.clear()
                self.assertIs(run('a', peer_id, result), result)
                self.assertIsNone(run('a', -2, cancel_async=True))
                self.ae(responses, expected)
                send_response_to_client(data='x', peer_id=peer_id, async_id='a')
                self.ae(responses, expected)
            # there is a limit on the number of requests
            responses.clear()
            run('part', 1, DataAccepted())
            for i in range(33):
                run(str(i), i + 1, AsyncResponse())
            self.ae(len(active_async_requests), 32)
            self.ae([(peer_id, r['ok']) for peer_id, r in responses], [(1, False)])

    def test_stream_buffers(self):
        from base64 import standard_b64encode

        from kitty.boss import Boss as KittyBoss
        from kitty.rc.base import StreamError
        from kitty.remote_control import abort_active_stream, active_streams, handle_cmd

        self.set_options()
        command = command_for_name('run')
        buffers = command.stream_in_flight.buffers
        boss = Mock(spec=KittyBoss)

        def cleanup() -> None:
            for sid in tuple(active_streams):
                abort_active_stream(sid)
            for sid in tuple(buffers):
                command.stream_in_flight.discard(sid)

        self.addCleanup(cleanup)

        def send(sid: str, data: bytes, peer_id: int = 7, in_payload: bool = False) -> None:
            payload: dict[str, Any] = {'cmdline': ['cat'], 'data': standard_b64encode(data).decode('ascii')}
            request: dict[str, Any] = {'cmd': 'run', 'version': [0, 26, 0], 'async': 'a-' + sid, 'payload': payload}
            if in_payload:
                payload['stream_id'] = sid
            else:
                request['stream_id'] = sid
            handle_cmd(boss, None, request, peer_id, None)

        # interleaved streams each deliver all their data
        chunks = {'a': (b'a1\x00', b'a2\xff'), 'b': (b'b1\xff', b'b2\x00')}
        with patch.object(command, 'create_async_responder'):
            for i in range(3):
                for peer_id, (sid, parts) in enumerate(chunks.items(), start=7):
                    send(sid, parts[i] if i < len(parts) else b'', peer_id)
        stdins = [c.kwargs['stdin'] for c in boss.run_background_process.call_args_list]
        self.ae(stdins, [b'a1\x00a2\xff', b'b1\xffb2\x00'])
        self.ae(buffers, {})
        self.assertNotIn('a', active_streams)
        self.assertNotIn('b', active_streams)

        # buffers of streams that are not registered and do not complete are dropped
        send('u1', b'x', in_payload=True)
        self.assertNotIn('u1', active_streams)
        self.assertIn('u1', buffers)
        send('r1', b'x')
        self.assertNotIn('u1', buffers)
        send('u2', b'x', in_payload=True)
        send('u3', b'x', in_payload=True)
        self.ae(set(buffers), {'r1', 'u3'})
        # a stream registered for a different command does not keep the buffer alive
        other = command_for_name('set-window-logo')
        with patch.object(other, 'response_from_kitty'):
            handle_cmd(boss, None, {'cmd': 'set-window-logo', 'version': [0, 26, 0], 'stream_id': 'u3', 'payload': {}}, 7, None)
        self.assertIn('u3', active_streams)
        send('r2', b'x')
        self.ae(set(buffers), {'r1', 'r2'})
        abort_active_stream('u3')

        # the data buffered for a stream and for all streams of a command is limited
        sif = type(command.stream_in_flight)
        with patch.object(sif, 'max_stream_data', 6), patch.object(sif, 'max_buffered_data', 10):
            send('r1', b'12345')
            with self.assertRaises(StreamError):
                send('r1', b'6')
            self.assertNotIn('r1', active_streams)
            self.assertNotIn('r1', buffers)
            send('r2', b'12345')
            send('r3', b'1234')
            with self.assertRaises(StreamError):
                send('r3', b'5')
            self.assertNotIn('r3', active_streams)
            self.assertNotIn('r3', buffers)
            self.assertIn('r2', active_streams)
            send('r2', b'')
            self.ae(boss.run_background_process.call_args.kwargs['stdin'], b'x12345')
            self.ae(buffers, {})

    def test_stream_buffers_of_failed_mapping(self):
        from kitty.boss import Boss as KittyBoss

        command = command_for_name('set-background-image')
        buffers = command.stream_in_flight.buffers
        with tempfile.NamedTemporaryFile(suffix='.png') as f:
            f.write(b'\x89PNG\r\n\x1a\n' + b'x' * 2048)
            f.flush()
            calls = 0
            orig = KittyBoss.call_remote_control

            def response_from_kitty(boss: Any, window: Any, payload_get: PayloadGetter) -> Any:
                nonlocal calls
                calls += 1
                if calls > 2:
                    raise ValueError('failed')
                return command.handle_streamed_data(b'x', payload_get)

            with patch.object(command, 'response_from_kitty', response_from_kitty), self.assertRaises(ValueError):
                orig(Mock(), None, ('set-background-image', f.name))
        self.ae(calls, 3)
        self.ae(buffers, {})

    def test_kitten_password_restrictions(self):
        from kitty.remote_control import kitten_password_restrictions, remote_control_allowed

        def allowed_cmds(rcp: str | bool) -> list[str]:
            passwords = {'pw': kitten_password_restrictions(rcp)}
            ans = []
            for cmd in ('ls', 'set-colors', 'set-font-size', 'launch', 'send-text'):
                try:
                    if remote_control_allowed({'cmd': cmd, 'password': 'pw'}, passwords, None, {}):
                        ans.append(cmd)
                except PermissionError:
                    pass
            return ans

        self.ae(allowed_cmds('ls set-colors'), ['ls', 'set-colors'])
        # a glob must match whole command names not be split into characters
        self.ae(allowed_cmds('set-*'), ['set-colors', 'set-font-size'])
        self.ae(allowed_cmds(''), ['ls', 'set-colors', 'set-font-size', 'launch', 'send-text'])
        self.ae(allowed_cmds(True), ['ls', 'set-colors', 'set-font-size', 'launch', 'send-text'])

    def test_encrypted_command_replay(self):
        from kitty.constants import RC_ENCRYPTION_PROTOCOL_VERSION
        from kitty.fast_data_types import EllipticCurveKey
        from kitty.remote_control import CommandEncrypter, parse_cmd, seen_encrypted_commands

        seen_encrypted_commands.clear()
        self.addCleanup(seen_encrypted_commands.clear)
        key = EllipticCurveKey()
        encrypter = CommandEncrypter(key.public, RC_ENCRYPTION_PROTOCOL_VERSION, 'pw')

        def serialize(cmd: dict[str, Any]) -> memoryview:
            return memoryview(json.dumps(encrypter(cmd)).encode())

        def cmd() -> dict[str, Any]:
            return {'cmd': 'ls', 'version': [0, 26, 0]}

        with patch('kitty.remote_control.log_error') as log_error:
            c1, c2 = serialize(cmd()), serialize(cmd())
            self.ae(parse_cmd(c1, key)['password'], 'pw')
            self.ae(parse_cmd(c2, key)['password'], 'pw')
            log_error.assert_not_called()
            # replaying an accepted command is rejected
            self.ae(parse_cmd(c1, key), {})
            self.assertIn('already been received', log_error.call_args.args[0])
            # as is what was encrypted for another kitty using the same key
            self.ae(parse_cmd(serialize(cmd()), key, time.time_ns() + 10**9), {})
            self.assertIn('before this kitty', log_error.call_args.args[0])
            self.ae(parse_cmd(serialize(cmd()), key, time.time_ns() - 10**9)['password'], 'pw')
            # passwords that are not strings are rejected
            log_error.reset_mock()
            for bad in (1, None, ['pw'], {'a': 1}):
                encrypter.password = cast(str, bad)
                self.ae(parse_cmd(serialize(cmd()), key), {})
                self.assertIn('not a string', log_error.call_args.args[0])
        # expired commands are forgotten
        self.assertTrue(seen_encrypted_commands.seen)
        self.ae(seen_encrypted_commands.check_and_add(b'x', 0, 10), '')
        self.ae(seen_encrypted_commands.check_and_add(b'y', 0, 1 << 62), '')
        self.ae(seen_encrypted_commands.seen, {b'y'})
        # the number of remembered commands is bounded and unexpired commands
        # are never forgotten to make room
        seen_encrypted_commands.clear()
        with patch('kitty.remote_control.MAX_SEEN_ENCRYPTED_CMDS', 4):
            for i in range(4):
                self.ae(seen_encrypted_commands.check_and_add(bytes([i]), 100, 0), '')
            self.assertIn('too many', seen_encrypted_commands.check_and_add(b'z', 100, 0))
            self.assertIn('already', seen_encrypted_commands.check_and_add(bytes([0]), 100, 0))

    def test_password_lookup_non_ascii(self):
        from kitty.remote_control import constant_time_lookup, is_cmd_allowed

        passwords = {'pässword': 1, 'secret': 2, '\ud800': 3}
        self.ae(constant_time_lookup(passwords, 'pässword'), 1)
        self.ae(constant_time_lookup(passwords, 'secret'), 2)
        self.ae(constant_time_lookup(passwords, '\ud800'), 3)
        self.assertIsNone(constant_time_lookup(passwords, 'pässwort'))
        self.assertIsNone(constant_time_lookup(passwords, '€'))
        self.set_options({'remote_control_password': {'pässword': frozenset(('ls',))}})
        self.assertIs(is_cmd_allowed({'cmd': 'ls', 'password': 'pässword'}, None, True, {}), True)
        self.assertIs(is_cmd_allowed({'cmd': 'launch', 'password': 'pässword'}, None, True, {}), False)
        self.assertIsNone(is_cmd_allowed({'cmd': 'ls', 'password': 'ü'}, None, True, {}))

    def test_select_window_cancel_only_own_request(self):
        from kitty.boss import Boss as KittyBoss
        from kitty.boss import VisualSelect

        command = command_for_name('select-window')
        boss = Mock(spec=KittyBoss)
        boss.current_visual_select = None

        def start_select(*a: Any, **kw: Any) -> None:
            boss.current_visual_select = VisualSelect(1, 1, None, None, 'x', a[1], False)

        boss.visual_window_select_action.side_effect = start_select
        boss.match_tabs.return_value = iter(())
        tab = Mock()
        boss.active_tab = tab
        payload = {'async_id': 'mine', 'peer_id': 3, 'match': None, 'self': False}
        with patch.object(command, 'create_async_responder'):
            command.response_from_kitty(boss, None, PayloadGetter(command, payload))
        vs = boss.current_visual_select
        self.assertIsNotNone(vs)
        # cancelling some other async request does not cancel the visual select
        for async_id in ('other', ''):
            command.cancel_async_request(boss, None, PayloadGetter(command, {'async_id': async_id}))
            boss.cancel_current_visual_select.assert_not_called()
        # a visual select started by someone else is not cancelled either
        boss.current_visual_select = Mock()
        command.cancel_async_request(boss, None, PayloadGetter(command, {'async_id': 'mine'}))
        boss.cancel_current_visual_select.assert_not_called()
        # the request that started the visual select can cancel it
        with patch.object(command, 'create_async_responder'):
            command.response_from_kitty(boss, None, PayloadGetter(command, payload))
        command.cancel_async_request(boss, None, PayloadGetter(command, {'async_id': 'mine'}))
        boss.cancel_current_visual_select.assert_called_once()

    def test_custom_auth_function_gets_self_window(self):
        from kitty.boss import Boss as KittyBoss

        target = Mock(id=5)
        boss = Mock(spec=KittyBoss)
        boss.allow_remote_control = 'password'
        boss.peer_data_map = {}
        boss.window_id_map = {5: target}
        boss.domains = Mock(decryption_key_for=lambda w: (None, 0), allow_remote_control=lambda w: False)
        pcmd = {'cmd': 'ls', 'version': [0, 26, 0], 'kitty_window_id': 5, 'password': 'pw'}
        with patch('kitty.remote_control.parse_cmd', return_value=pcmd), patch('kitty.remote_control.is_cmd_allowed', return_value=False) as ica:
            KittyBoss._handle_remote_command(boss, memoryview(b''), None, 3)
        self.assertIs(ica.call_args.args[3]['self_window'], target)

    def test_combine_parse_error_reporting(self):
        from kitty.boss import Boss as KittyBoss

        self.set_options()
        boss = Mock(spec=KittyBoss)
        self.assertTrue(KittyBoss.combine(boss, 'goto_tab not-a-number'))
        boss.show_error.assert_called_once()
        boss.dispatch_action.assert_not_called()

    def test_select_window_exclude_active(self):
        from kitty.boss import Boss as KittyBoss

        command = command_for_name('select-window')
        for exclude_active in (False, True):
            with self.subTest(exclude_active=exclude_active):
                tab = Mock(all_window_ids_except_active_window=set())
                boss = Mock(active_tab=tab)
                args = ('select-window',) + (('--exclude-active',) if exclude_active else ())
                with patch.object(command, 'create_async_responder'):
                    KittyBoss.call_remote_control(boss, None, args)
                self.ae(boss.visual_window_select_action.call_args.kwargs['only_window_ids'], set() if exclude_active else None)

    def test_visual_window_select_empty_allowed_set(self):
        from kitty.boss import Boss as KittyBoss

        self.set_options()
        for only_active_window_visible in (False, True):
            for only_window_ids, expected in ((set(), 0), (None, 1)):
                with self.subTest(only_active_window_visible=only_active_window_visible, only_window_ids=only_window_ids):
                    window = Mock(id=1)
                    tab = Mock(tab_manager_ref=Mock(return_value=None), os_window_id=1)
                    tab.current_layout.only_active_window_visible = only_active_window_visible
                    tab.visual_select_chars_covered.return_value = False
                    tab.windows.iter_windows_with_number.return_value = [(0, window)]
                    boss = Mock()
                    boss.select_window_in_tab_using_overlay = lambda *a: KittyBoss.select_window_in_tab_using_overlay(boss, *a)
                    with patch('kitty.boss.current_os_window', return_value=1):
                        KittyBoss.visual_window_select_action(boss, tab, Mock(), 'Choose', only_window_ids=only_window_ids)
                    boss.visual_window_select_action_trigger.assert_called_once_with(expected)
                    boss.choose_entry.assert_not_called()

    def test_visual_window_select_falls_back_to_list(self):
        from kitty.boss import Boss as KittyBoss

        self.set_options({'visual_window_select_characters': '12'})
        for num_windows, covered, use_list in ((2, False, False), (2, True, True), (3, False, True)):
            with self.subTest(num_windows=num_windows, covered=covered):
                windows = [Mock(id=i + 1, title=f'w{i}') for i in range(num_windows)]
                tab = Mock(tab_manager_ref=Mock(return_value=None), os_window_id=1)
                tab.current_layout.only_active_window_visible = False
                tab.visual_select_chars_covered.return_value = covered
                tab.windows.iter_windows_with_number.return_value = list(enumerate(windows))
                tab.windows.float_for_window_id.side_effect = lambda wid: object() if wid == 2 else None
                boss = Mock(active_window=None)
                boss.select_window_in_tab_using_overlay = lambda *a: KittyBoss.select_window_in_tab_using_overlay(boss, *a)
                with patch('kitty.boss.current_os_window', return_value=1), patch('kitty.boss.redirect_mouse_handling'):
                    KittyBoss.visual_window_select_action(boss, tab, Mock(), 'Choose')
                if use_list:
                    entries = boss.choose_entry.call_args.args[1]
                    self.ae(entries[:2], [(1, 'w0'), (2, 'w1 (floating)')])
                    for w in windows:
                        w.screen.set_window_char.assert_not_called()
                else:
                    boss.choose_entry.assert_not_called()
                    self.ae([w.screen.set_window_char.call_args.args[0] for w in windows], ['1', '2'])
        # Only the windows that can be selected are checked, and nothing is checked for a single window
        for characters, only_window_ids, checked in (('123', {2, 3}, [2, 3]), ('123', {2}, None), ('1', {2}, None), ('12', {3}, None)):
            with self.subTest(characters=characters, only_window_ids=only_window_ids):
                self.set_options({'visual_window_select_characters': characters})
                windows = [Mock(id=i + 1, title=f'w{i}') for i in range(3)]
                tab = Mock(tab_manager_ref=Mock(return_value=None), os_window_id=1)
                tab.current_layout.only_active_window_visible = False
                tab.visual_select_chars_covered.return_value = False
                tab.windows.iter_windows_with_number.return_value = list(enumerate(windows))
                boss = Mock(active_window=None)
                with patch('kitty.boss.current_os_window', return_value=1), patch('kitty.boss.redirect_mouse_handling'):
                    KittyBoss.visual_window_select_action(boss, tab, Mock(), 'Choose', only_window_ids=only_window_ids)
                if checked is None:
                    tab.visual_select_chars_covered.assert_not_called()
                    boss.visual_window_select_action_trigger.assert_called_once_with(next(iter(only_window_ids)))
                    boss.mappings._push_keyboard_mode.assert_not_called()
                    for w in windows:
                        w.screen.set_window_char.assert_not_called()
                else:
                    self.ae([w.id for w in tab.visual_select_chars_covered.call_args.args[0]], checked)

    def test_run_mapping_ignores_stdin(self):
        from kitty.boss import Boss as KittyBoss

        command = command_for_name('run')
        for is_tty in (False, True):
            with self.subTest(is_tty=is_tty):
                stdin = Mock()
                stdin.isatty.return_value = is_tty
                boss = Mock()
                with patch('sys.stdin', stdin), patch.object(command, 'create_async_responder'):
                    KittyBoss.call_remote_control(boss, None, ('run', 'cat'))
                    boss.run_background_process.call_args.kwargs['notify_on_death'](0, None)
                stdin.buffer.read.assert_not_called()
                boss.run_background_process.assert_called_once()
                call = boss.run_background_process.call_args
                self.ae(call.args[0], ['cat'])
                self.ae(call.kwargs['stdin'], b'')

    def test_env_removes_variables(self):
        from types import SimpleNamespace

        from kitty import child as child_module

        command = command_for_name('env')
        boss = SimpleNamespace(encryption_public_key='key', listening_on='')
        self.set_options({'shell_integration': frozenset({'disabled'})})

        def kitten_env(*args: str) -> None:
            command.response_from_kitty(cast(Any, None), None, PayloadGetter(command, command.message_to_kitty(cast(Any, None), None, list(args))))

        def window_env() -> dict[str, str]:
            with patch.object(child_module.fast_data_types, 'get_boss', return_value=boss):
                return child_module.Child(['/bin/sh'], '/').get_final_env()[0]

        names = 'FROM_KITTY_ENV', 'FROM_CONF', 'NEW'
        with (
            patch.dict(os.environ, {'FROM_KITTY_ENV': 'inherited'}),
            patch.object(child_module.default_env, 'env', None, create=True),
            patch.object(child_module.default_env, 'lc_ctype_set_by_user', False, create=True),
        ):
            child_module.set_default_env({'FROM_CONF': 'conf'})  # env FROM_CONF=conf in kitty.conf
            kitten_env('NEW=1')
            self.ae(tuple(window_env().get(k) for k in names), ('inherited', 'conf', '1'))
            for k in names:
                kitten_env(k)
                self.assertIsNone(window_env().get(k), k)
            # a removed variable is not set, so references to it are left as is
            kitten_env('NEW=$FROM_KITTY_ENV')
            self.ae(window_env().get('NEW'), '$FROM_KITTY_ENV')
            kitten_env('FROM_KITTY_ENV=again')
            self.ae(window_env().get('FROM_KITTY_ENV'), 'again')

    def test_set_enabled_layouts_configured(self):
        from kitty.boss import Boss as KittyBoss

        for configured in (False, True):
            with self.subTest(configured=configured):
                options = self.set_options({'enabled_layouts': ['tall']})
                boss = Mock(active_tab=Mock())
                args = ('set-enabled-layouts',) + (('--configured',) if configured else ()) + ('stack',)

                KittyBoss.call_remote_control(boss, None, args)

                boss.active_tab.set_enabled_layouts.assert_called_once_with(['stack'])
                self.ae(options.enabled_layouts, ['stack'] if configured else ['tall'])

    def test_set_enabled_layouts_parsing(self):
        from kitty.boss import Boss as KittyBoss
        from kitty.layout.interface import all_layouts
        from kitty.rc.base import UnknownLayout

        cmd = command_for_name('set-enabled-layouts')
        all_names = sorted(all_layouts)

        def from_kitten(*layouts: str) -> list[str]:
            # kitten @ sends the layouts as they were typed
            boss = Mock(active_tab=Mock())
            cmd.response_from_kitty(boss, None, PayloadGetter(cmd, {'layouts': list(layouts)}))
            return boss.active_tab.set_enabled_layouts.call_args.args[0]

        def from_mapping(*layouts: str) -> list[str]:
            boss = Mock(active_tab=Mock())
            KittyBoss.call_remote_control(boss, None, ('set-enabled-layouts',) + layouts)
            return boss.active_tab.set_enabled_layouts.call_args.args[0]

        for layouts, expected in {
            ('tall:bias=70', 'stack'): ['tall:bias=70', 'stack'],
            ('splits:split_axis=horizontal',): ['splits:split_axis=horizontal'],
            ('tall,stack', 'grid'): ['tall', 'stack', 'grid'],
            ('Tall', 'STACK'): ['tall', 'stack'],
            ('tall', 'tall'): ['tall'],
            ('*',): all_names,
            ('all',): all_names,
        }.items():
            with self.subTest(layouts=layouts):
                self.ae(from_kitten(*layouts), expected)
                self.ae(from_mapping(*layouts), expected)

        boss = Mock(active_tab=Mock())
        for layouts in (['tall', 'nope'], ['tall,nope'], ['nope:bias=70']):
            with self.subTest(layouts=layouts), self.assertRaisesRegex(UnknownLayout, 'The window layout nope'):
                cmd.response_from_kitty(boss, None, PayloadGetter(cmd, {'layouts': layouts}))
        boss.active_tab.set_enabled_layouts.assert_not_called()

    def test_ls_self_and_output_format(self):
        from kitty.boss import Boss as KittyBoss

        self_window = Mock()
        boss = Mock(list_os_windows=Mock(return_value=[]), serialize_state_as_session=Mock(return_value=['a', 'b']))
        self.ae(KittyBoss.call_remote_control(boss, None, ('ls', '--output-format', 'session')), 'a\nb')
        boss.list_os_windows.assert_not_called()

        KittyBoss.call_remote_control(boss, self_window, ('ls', '--self'))
        window_filter = boss.list_os_windows.call_args.args[2]
        self.assertIsNotNone(window_filter)
        self.assertTrue(window_filter(self_window))
        self.assertFalse(window_filter(Mock()))

    def test_ls_session_output_format_with_match(self):
        from kitty.boss import Boss as KittyBoss

        w1, w2, w3 = Mock(id=1), Mock(id=2), Mock(id=3)
        tab = Mock(__iter__=Mock(return_value=iter([w2, w3])))
        boss = Mock(
            list_os_windows=Mock(return_value=[]),
            serialize_state_as_session=Mock(return_value=['a', 'b']),
            all_windows=[w1, w2, w3],
            match_windows=Mock(return_value=[w2]),
            match_tabs=Mock(return_value=[tab]),
        )

        def matched(*args: str, window=None):
            boss.serialize_state_as_session.reset_mock()
            self.ae(KittyBoss.call_remote_control(boss, window, ('ls', '--output-format', 'session') + args), 'a\nb')
            boss.list_os_windows.assert_not_called()
            return boss.serialize_state_as_session.call_args.kwargs.get('matched_windows')

        self.assertIsNone(matched())
        self.ae(matched('--self', window=w3), frozenset({w3}))
        self.ae(matched('--match', 'id:2'), frozenset({w2}))
        self.ae(matched('--match-tab', 'id:1'), frozenset({w2, w3}))

        # An empty session is an error only when the windows are filtered
        boss.serialize_state_as_session.return_value = []
        self.ae(KittyBoss.call_remote_control(boss, None, ('ls', '--output-format', 'session')), '')
        for args in (('--self',), ('--match', 'id:2'), ('--match-tab', 'id:1')):
            with self.subTest(args=args), self.assertRaisesRegex(Exception, 'None of the matching windows'):
                KittyBoss.call_remote_control(boss, w2, ('ls', '--output-format', 'session') + args)

    def test_set_os_window_title_command_is_registered(self):
        self.assertIn('set_os_window_title', all_command_names())
        self.ae(command_for_name('set-os-window-title').name, 'set-os-window-title')

    def test_set_os_window_title_dedupes_os_windows(self):
        windows = [Window(1, 11), Window(2, 11), Window(3, 22)]
        boss = Boss(windows)
        cmd = command_for_name('set-os-window-title')

        with patch('kitty.rc.set_os_window_title.set_os_window_title_impl') as setter:
            cmd.response_from_kitty(boss, windows[0], PayloadGetter(cmd, {'match': 'all', 'self': True, 'title': 'repo'}))

        self.ae({call.args for call in setter.call_args_list}, {(11, 'repo'), (22, 'repo')})

    def test_set_os_window_title_without_title_resets_override(self):
        windows = [Window(1, 11)]
        boss = Boss(windows)
        cmd = command_for_name('set-os-window-title')

        with patch('kitty.rc.set_os_window_title.set_os_window_title_impl') as setter:
            cmd.response_from_kitty(boss, windows[0], PayloadGetter(cmd, {'self': True}))

        setter.assert_called_once_with(11, '')

    def test_match_tabs_by_window_fields(self):
        from types import SimpleNamespace

        from kitty.boss import Boss as KittyBoss
        from kitty.search_query_parser import ParseException
        from kitty.tabs import Tab
        from kitty.window import Window as KittyWindow

        # Stand-ins that run the real matching code without a running kitty
        class W:
            matches = KittyWindow.matches
            matches_query = KittyWindow.matches_query

            def __init__(self, tab: 'T', id: int, cwd: str, cmdline: list[str]) -> None:
                self.id = id
                self.child = SimpleNamespace(current_cwd=cwd, cwd=cwd, root_pid=100 + id, cmdline=cmdline, environ={})
                self.child_title, self.override_title = cmdline[0], None
                self.user_vars: dict[str, str] = {}
                self.tabref = lambda: tab

        class T:
            matches_query = Tab.matches_query

            def __init__(self, id: int, title: str) -> None:
                self.id, self.effective_title = id, title
                self.windows: list[W] = []

            def __iter__(self):
                return iter(self.windows)

        class B:
            match_tabs = KittyBoss.match_tabs
            match_windows = KittyBoss.match_windows
            active_session = ''

        tabs: list[T] = []
        windows: list[W] = []
        for title, specs in (
            ('split', (('/tmp', ['bash']), ('/home/u', ['vim', 'notes']))),
            ('code', (('/src', ['vim', 'a.py']),)),
            ('logs', (('/var/log', ['htop']),)),
        ):
            tab = T(len(tabs) + 1, title)
            for cwd, cmdline in specs:
                tab.windows.append(W(tab, len(windows) + 1, cwd, cmdline))
                windows.append(tab.windows[-1])
            tabs.append(tab)

        boss = B()
        boss.all_tabs, boss.all_windows = tabs, windows
        boss.window_id_map = {w.id: w for w in windows}
        boss.active_tab = tabs[0]
        boss.active_tab_manager = SimpleNamespace(tabs=tabs, active_tab=tabs[0], nth_active_tab=lambda n: tabs[n])
        boss.os_window_map = {1: boss.active_tab_manager}

        def matched(query: str) -> list[str]:
            return sorted(t.effective_title for t in boss.match_tabs(query))

        with patch('kitty.boss.current_focused_os_window_id', return_value=1), patch('kitty.boss.most_recent_session', return_value=''):
            for query, expected in (
                # any window of a tab can match, not only the first one
                ('cwd:/tmp', ['split']),
                ('pid:102', ['split']),
                ('cmdline:notes', ['split']),
                ('cmdline:vim', ['code', 'split']),
                # inside boolean expressions
                ('title:code or cwd:/tmp', ['code', 'split']),
                ('cwd:/tmp or title:code', ['code', 'split']),
                ('pid:101 or pid:104', ['logs', 'split']),
                ('not cwd:/tmp', ['code', 'logs']),
                ('index:1 and cmdline:vim', ['code']),
                ('recent:2 or cwd:/tmp', ['logs', 'split']),
                # each term can be matched by a different window of the tab
                ('cwd:/tmp and cmdline:vim', ['split']),
                ('(cwd:/home or cwd:/src) and not cmdline:bash', ['code']),
                # non-numeric index and recent match nothing
                ('index:x or title:logs', ['logs']),
                ('recent:x or title:logs', ['logs']),
                ('recent:x', []),
                # when no tab matches, fall back to matching windows
                ('title:htop', ['logs']),
                ('cwd:/home and not cmdline:bash', ['split']),
            ):
                with self.subTest(query=query):
                    self.ae(matched(query), expected)
            # index is not a window field, so the fallback rejects it
            with self.assertRaises(ParseException):
                matched('index:x')

    def test_send_key_excludes_active_window(self):
        windows = [Window(1, 11), Window(2, 11)]
        boss = Boss(windows)
        cmd = command_for_name('send-key')
        keys = ['ctrl+a', 'ctrl+b']
        # selector -> (expected recipients without --exclude-active, with --exclude-active)
        cases = {
            'all': ({'all': True}, windows, windows[1:]),
            'match': ({'match': 'all'}, windows, windows[1:]),
            'match_tab': ({'match_tab': 'all'}, windows, windows[1:]),
            'default': ({}, windows[:1], []),
        }

        for name, (selector, expected, expected_excluding_active) in cases.items():
            for exclude_active in (False, True):
                with (
                    self.subTest(selector=name, exclude_active=exclude_active),
                    patch.object(windows[0], 'send_key', create=True) as active,
                    patch.object(windows[1], 'send_key', create=True) as other,
                ):
                    cmd.response_from_kitty(boss, None, PayloadGetter(cmd, {**selector, 'exclude_active': exclude_active, 'keys': keys}))

                    recipients = expected_excluding_active if exclude_active else expected
                    for w, mock in ((windows[0], active), (windows[1], other)):
                        if w in recipients:
                            mock.assert_called_once_with(*keys)
                        else:
                            mock.assert_not_called()

    def test_send_text_bracketed_paste(self):
        import base64

        cmd = command_for_name('send-text')

        class PasteWindow(Window):
            def __init__(self, id: int, in_bracketed_paste_mode: bool):
                super().__init__(id, 11)
                self.screen = Mock(in_bracketed_paste_mode=in_bracketed_paste_mode)
                self.encoded_key = Mock(return_value=b'key')
                self.written: list[bytes] = []

            def write_to_child(self, data: bytes) -> None:
                self.written.append(data)

        def send(bracketed_paste: str, *modes: bool, data: str = 'text:hi') -> list[list[bytes]]:
            windows = [PasteWindow(i + 1, mode) for i, mode in enumerate(modes)]
            payload = {'match': 'all', 'data': data, 'bracketed_paste': bracketed_paste}
            cmd.response_from_kitty(Boss(cast(list[Window], windows)), None, PayloadGetter(cmd, payload))
            return [w.written for w in windows]

        pasted = b'\x1b[200~hi\x1b[201~'
        # every window gets the text wrapped exactly once
        self.ae(send('enable', True, True, True), [[pasted]] * 3)
        self.ae(send('enable', False, False), [[pasted]] * 2)
        # auto only wraps for windows that have turned on bracketed paste mode
        self.ae(send('auto', True, False, True), [[pasted], [b'hi'], [pasted]])
        self.ae(send('auto', False, True, False), [[b'hi'], [pasted], [b'hi']])
        self.ae(send('disable', True, False), [[b'hi'], [b'hi']])
        # empty data is not turned into an empty paste
        self.ae(send('enable', True, False, data='base64:'), [[b'']] * 2)
        # the bracketed paste end sequence is removed from the pasted text
        self.ae(send('enable', True, True, data='text:a\x1b[201~b'), [[b'\x1b[200~ab\x1b[201~']] * 2)
        # key events are never wrapped
        key = 'kitty-key:' + base64.standard_b64encode(b'\x1b[97u').decode()
        self.ae(send('enable', True, True, data=key), [[b'key']] * 2)

    def test_send_text_single_paste(self):
        from base64 import standard_b64decode, standard_b64encode

        from kitty.boss import Boss as KittyBoss
        from kitty.rc.base import StreamError, parse_subcommand_cli
        from kitty.remote_control import abort_active_streams_from, active_streams, handle_cmd, parse_rc_args

        self.set_options()
        cmd = command_for_name('send-text')
        buffers = cmd.stream_in_flight.buffers
        written: list[bytes] = []
        window = Mock(id=1, screen=Mock(in_bracketed_paste_mode=True), write_to_child=written.append)
        boss = cast(KittyBoss, Boss([window]))

        def cleanup() -> None:
            for peer_id in (7, 8):
                abort_active_streams_from(peer_id=peer_id)
            cmd.failed_pastes.clear()

        self.addCleanup(cleanup)

        def send(data: bytes, stream_id: str = '', peer_id: int = 7) -> None:
            payload = {'match': 'all', 'data': 'base64:' + standard_b64encode(data).decode(), 'bracketed_paste': 'auto'}
            if stream_id:
                payload['stream_id'] = stream_id
            handle_cmd(boss, None, {'cmd': 'send-text', 'version': [0, 26, 0], 'payload': payload, 'no_response': True}, peer_id, None)

        # interleaved pastes are each written once, sanitized as a whole, with
        # neither characters nor end sequences split between chunks mattering
        send(b'a\x1b[20', 'a')
        send(b'b\xc3', 'b', 8)
        send(b'1~c', 'a')
        send(b'\xa9', 'b', 8)
        self.ae(written, [])
        send(b'', 'a')
        send(b'', 'b', 8)
        self.ae(written, [b'\x1b[200~ac\x1b[201~', b'\x1b[200~b\xc3\xa9\x1b[201~'])
        self.ae(buffers, {})
        self.assertNotIn('a', active_streams)

        # data from a sender that goes away is discarded
        written.clear()
        send(b'x', 'gone')
        abort_active_streams_from(peer_id=7)
        self.ae(buffers, {})

        # a paste that is too large is not partially delivered
        with patch.object(type(cmd.stream_in_flight), 'max_stream_data', 4):
            send(b'1234', 'big')
            with self.assertRaises(StreamError):
                handle_cmd(boss, None, {'cmd': 'send-text', 'version': [0, 26, 0], 'payload': {'data': 'text:5', 'stream_id': 'big'}}, 7, None)
            send(b'tail', 'big')
            send(b'', 'big')
        self.ae(written, [])
        self.ae(buffers, {})
        self.assertNotIn('big', active_streams)

        # the client only uses a stream when the data needs more than one command
        def payloads(*args: str) -> list[tuple[str, bytes]]:
            opts, items = parse_subcommand_cli(cmd, ['send-text', *args])
            return [(x.get('stream_id', ''), standard_b64decode(x['data'].partition(':')[2])) for x in cmd.message_to_kitty(global_opts, opts, items)]

        global_opts = parse_rc_args(['@'])[0]
        self.ae(payloads('--bracketed-paste=enable', 'hi'), [('', b'hi')])
        chunked = payloads('--bracketed-paste=enable', 'x' * 1500)
        sid = chunked[0][0]
        self.assertTrue(sid)
        self.ae(chunked, [(sid, b'x' * 1024), (sid, b'x' * 476), (sid, b'')])
        self.ae(payloads('x' * 1500), [('', b'x' * 1024), ('', b'x' * 476)])

    def test_new_window_options(self):
        from kitty.rc.base import parse_subcommand_cli
        from kitty.remote_control import parse_rc_args

        cmd = command_for_name('new-window')

        def launched(payload: dict[str, Any]) -> tuple[Any, ...]:
            calls = []
            with patch('kitty.rc.launch.do_launch', lambda boss, opts, args, **kw: calls.append((opts, args))):
                cmd.response_from_kitty(Mock(active_tab=None), None, PayloadGetter(cmd, payload))
            opts, args = calls[0]
            return opts.type, opts.window_title, opts.tab_title, opts.cwd, args

        def from_mapping(*args: str) -> dict[str, Any]:
            opts, items = parse_subcommand_cli(cmd, ['new-window'] + list(args))
            return cast(dict[str, Any], cmd.message_to_kitty(parse_rc_args([])[0], opts, items))

        # what kitten @ new-window sends
        self.ae(launched({'args': ['mutt'], 'title': 'Email', 'window_type': 'kitty'}), ('window', 'Email', None, None, ['mutt']))
        self.ae(
            launched({'args': [], 'title': 'W', 'cwd': '/tmp', 'window_type': 'kitty', 'new_tab': True, 'tab_title': 'T'}),
            ('tab', 'W', 'T', '/tmp', []),
        )
        self.ae(launched({'window_type': 'os'}), ('os-window', None, None, None, []))
        self.ae(launched({'window_type': 'os', 'new_tab': True}), ('tab', None, None, None, []))
        # remote_control mappings
        self.ae(launched(from_mapping('--title', 'Email', 'mutt')), ('window', 'Email', None, None, ['mutt']))
        self.ae(launched(from_mapping('--new-tab', '--tab-title', 'T', '--title', 'W')), ('tab', 'W', 'T', None, []))
        self.ae(launched(from_mapping('--window-type', 'os')), ('os-window', None, None, None, []))

    def test_set_colors_transparent_background_colors(self):
        from kitty.fast_data_types import Color
        from kitty.rc.base import RemoteControlErrorWithoutTraceback, parse_subcommand_cli
        from kitty.remote_control import parse_rc_args

        cmd = command_for_name('set-colors')

        def payload(*args: str):
            opts, items = parse_subcommand_cli(cmd, ['set-colors'] + list(args))
            return cmd.message_to_kitty(parse_rc_args([])[0], opts, items)

        # omitted means leave unchanged, explicitly empty means clear
        self.assertNotIn('transparent_background_colors', payload('foreground=red')['colors'])
        self.ae(payload('transparent_background_colors=')['colors']['transparent_background_colors'], '')
        self.ae(payload('transparent_background_colors=red@0.5')['colors']['transparent_background_colors'], '#ff0000@0.5')

        windows = [Window(1, 11)]
        boss = Boss(windows)
        boss.color_settings_at_startup = {'foreground': Color(1, 2, 3)}
        boss.transparent_background_colors_at_startup = ((Color(0, 0, 0), 0.25),)

        def response(p):
            with patch('kitty.colors.patch_colors') as patcher:
                cmd.response_from_kitty(boss, windows[0], PayloadGetter(cmd, p))
            patcher.assert_called_once()
            return patcher.call_args.args

        self.ae(response({'colors': {'foreground': 0xFF0000}}), ({'foreground': 0xFF0000}, None, False))
        colors = {'foreground': 0xFF0000, 'transparent_background_colors': 'red@0.5'}
        self.ae(response({'colors': colors, 'configured': True}), ({'foreground': 0xFF0000}, ((Color(255, 0, 0), 0.5),), True))
        self.ae(colors['transparent_background_colors'], 'red@0.5')  # payload must not be mutated
        self.ae(response({'colors': {'transparent_background_colors': ''}}), ({}, (), False))
        # reset implies configured even when the client does not set it
        self.ae(
            response({'colors': {'transparent_background_colors': 'red@0.5'}, 'reset': True}),
            ({'foreground': int(Color(1, 2, 3))}, ((Color(0, 0, 0), 0.25),), True),
        )
        for bad in (0, 'not-a-color@0.5'):
            with self.subTest(bad=bad), self.assertRaises(RemoteControlErrorWithoutTraceback):
                response({'colors': {'transparent_background_colors': bad}})


TALK_THREAD_SURVIVES_ACCEPT_ERROR = """
import os, socket, sys, time
from kitty.fast_data_types import ChildMonitor
ls = socket.socket(socket.AF_UNIX)
ls.bind(sys.argv[1])
ls.listen(8)
cm = ChildMonitor(lambda *a: None, None, -1, ls.fileno())
a, b = socket.socketpair()
cm.inject_peer(os.dup(a.fileno()))
cm.fail_next_accepts(2)
c = socket.socket(socket.AF_UNIX)
c.connect(sys.argv[1])
deadline = time.monotonic() + 10
while cm.fail_next_accepts(-1) and time.monotonic() < deadline:
    time.sleep(0.01)
assert cm.fail_next_accepts(-1) == 0, 'injected accept errors not consumed'
cm.inject_peer(os.dup(b.fileno()))
print('ok', flush=True)
os._exit(0)
"""


TALK_THREAD_STALLED_PEER = """
import os, socket
from kitty.fast_data_types import ChildMonitor, send_data_to_peer
cm = ChildMonitor(lambda *a: None, None)
a, a_remote = socket.socketpair()
b, b_remote = socket.socketpair()
big = os.urandom(8 * 1024 * 1024)
pa = cm.inject_peer(os.dup(a.fileno()))
send_data_to_peer(pa, big)
pb = cm.inject_peer(os.dup(b.fileno()))
send_data_to_peer(pb, b'hello')
b_remote.settimeout(10)
assert b_remote.recv(16) == b'hello'
a_remote.settimeout(10)
got = bytearray()
while len(got) < len(big):
    got += a_remote.recv(1024 * 1024)
assert got == big, 'stalled peer response corrupted'
print('ok', flush=True)
os._exit(0)
"""


# Common to the tests below, which run in their own process as they need a ChildMonitor
DOMAIN_CONNECTION_PRELUDE = """
import array, os, select, signal, socket, sys, time
from kitty.fast_data_types import ChildMonitor, Screen, close_connection_to_domain, send_message_to_domain, set_boss

events = []
class Boss:
    def domain_message_received(self, peer_id, data): events.append((peer_id, data))
    def domain_connection_closed(self, peer_id): events.append((peer_id, None))
    def peer_message_received(self, *a): raise AssertionError('domain message sent to the wrong handler')
set_boss(Boss())
deaths = []
cm = ChildMonitor(lambda *a: deaths.append(a), None)
r, w = os.pipe()
cm.set_wakeup_fd(w)

def frame(data):
    return len(data).to_bytes(4, 'big') + data

def wait_for(cond, what):
    deadline = time.monotonic() + 10
    while not cond():
        cm.parse_input_once()
        assert time.monotonic() < deadline, f'timed out waiting for {what}: {len(events)=} {deaths=}'
        time.sleep(0.001)

def recv_exactly(s, n):
    data, fds = b'', []
    while len(data) < n:
        chunk, anc, _, _ = s.recvmsg(min(n - len(data), 1024 * 1024), socket.CMSG_SPACE(64))
        assert chunk, 'unexpected end of stream'
        for level, kind, cdata in anc:
            assert (level, kind) == (socket.SOL_SOCKET, socket.SCM_RIGHTS)
            fds.extend(array.array('i', cdata))
        data += chunk
    return data, fds

def recv_frame(s):
    header, fds = recv_exactly(s, 4)
    data, more = recv_exactly(s, int.from_bytes(header, 'big'))
    assert not more, 'fds must arrive with the first byte of a message'
    return data, fds

def domain(buffer_size=0):
    a, b = socket.socketpair()
    b.settimeout(10)
    if buffer_size:
        a.setsockopt(socket.SOL_SOCKET, socket.SO_SNDBUF, buffer_size)
        b.setsockopt(socket.SOL_SOCKET, socket.SO_RCVBUF, buffer_size)
    return cm.inject_peer(a.detach(), True), b

def stop_io_thread_at_next_output():
    # it blocks when waking the main thread with the pipe full
    cm.parse_input_once()
    os.set_blocking(w, False)
    os.write(w, bytes(1024 * 1024))
    os.set_blocking(w, True)
"""

DOMAIN_CONNECTION_MESSAGES = """
pid, s = domain()
# several messages at once, one in pieces and one larger than allowed for remote control
s.sendall(frame(b'one') + frame(b'two') + frame(b'three')[:5])
wait_for(lambda: len(events) == 2, 'first messages')
big = os.urandom(512 * 1024)
s.sendall(frame(b'three')[5:] + frame(big))
wait_for(lambda: len(events) == 4, 'remaining messages')
assert events == [(pid, b'one'), (pid, b'two'), (pid, b'three'), (pid, big)]

# fds are sent along with the right message, even when a lot of data is queued
del events[:]
pipes = [os.pipe() for i in range(3)]
assert send_message_to_domain(pid, big)
assert send_message_to_domain(pid, b'with-0', pipes[0][1])
assert send_message_to_domain(pid, b'with-1', pipes[1][1])
assert send_message_to_domain(pid, b'none')
assert send_message_to_domain(pid, b'with-2', pipes[2][1])
assert recv_frame(s) == (big, [])
for i, msg in enumerate((b'with-0', b'with-1', b'none', b'with-2')):
    data, received = recv_frame(s)
    assert data == msg, data
    assert len(received) == (0 if msg == b'none' else 1), (msg, received)
    if received:
        os.write(received[0], msg)
        os.close(received[0])
        pr = pipes[int(msg[-1:])][0]
        assert os.read(pr, 100) == msg
        # there is an end of file only if the fd that was sent has been closed on our side
        signal.alarm(10)
        assert os.read(pr, 100) == b''
        signal.alarm(0)

# everything sent before the connection is closed must be received
assert send_message_to_domain(pid, big)
assert close_connection_to_domain(pid)
assert not send_message_to_domain(pid, b'too late', os.dup(r))
assert recv_frame(s) == (big, [])
assert s.recv(1) == b''
wait_for(lambda: events, 'close notification')
assert events == [(pid, None)]
assert not close_connection_to_domain(pid)

# failing to send a message closes the connection, as the daemon will never get it
del events[:]
pid, s = domain()
assert send_message_to_domain(pid, b'bad', 9999)
wait_for(lambda: events, 'close notification after a write failure')
assert events == [(pid, None)]
assert s.recv(1) == b''

# the daemon is gone while messages are being sent to it, which is not logged as an error
del events[:]
pid, s = domain()
assert send_message_to_domain(pid, big)
s.close()
wait_for(lambda: events, 'close notification after losing the connection')
assert events == [(pid, None)]

# messages from a daemon that goes away are received, before the notification
del events[:]
pid, s = domain()
s.sendall(frame(b'bye'))
s.close()
wait_for(lambda: len(events) == 2, 'closed connection')
assert events == [(pid, b'bye'), (pid, None)]

# nonsense closes the connection
del events[:]
pid, s = domain()
s.sendall(b'\\xff' * 16)
wait_for(lambda: events, 'invalid message')
assert events == [(pid, None)]
print('ok', flush=True)
os._exit(0)
"""

WRITING_KEYS = """
# the I/O thread is not running yet, so only small writes to programs reach them
def window(wid, pid):
    a, b = socket.socketpair()
    a.setblocking(False)
    b.settimeout(10)
    cm.add_child(wid, pid, a.detach(), Screen(None, 5, 20, 0, 10, 20, wid))
    return b

def received(s): return s.recv(4096) if select.select([s], [], [], 0)[0] else b''

s, big, domain = window(1, os.getpid()), window(2, os.getpid()), window(3, 0)
assert cm.needs_write(1, b'a')
assert received(s) == b'a'
assert cm.needs_write(1, b'b')
assert received(s) == b'b'
large = b'x' * 8192
assert cm.needs_write(2, large)
assert cm.needs_write(2, b'y')
assert cm.needs_write(3, b'd')
assert received(big) == received(domain) == b''
cm.start()
assert recv_exactly(big, len(large) + 1)[0] == large + b'y'
assert recv_exactly(domain, 1)[0] == b'd'
print('ok', flush=True)
os._exit(0)
"""

RESPONSES_TO_QUERIES = """
a, b = socket.socketpair()
a.setblocking(False)
b.settimeout(10)
# the child only waits to be killed, so it is safe to fork even though the system can have started threads
import warnings
with warnings.catch_warnings():
    warnings.simplefilter('ignore', DeprecationWarning)
    pid = os.fork()
if not pid:
    # do not keep the output pipes open if a test fails
    os.closerange(0, 3)
    signal.alarm(20), signal.pause()
screen = Screen(None, 5, 20, 0, 10, 20, 1)
cm.add_child(1, pid, a.detach(), screen)
cm.start()
for before in (0, 100, 50000):
    for num in (1, 3, 200):
        b.sendall(b'\\x1b[H' + b'x' * before + b'\\x1b[5n' * num + b'done')
        wait_for(lambda: 'done' in str(screen.linebuf), f'{num} queries after {before} bytes to be parsed')
        # few responses do not wait for the I/O thread
        if num < 4: assert select.select([b], [], [], 0)[0]
        assert recv_exactly(b, 4 * num)[0] == b'\\x1b[0n' * num
        screen.reset()
assert not select.select([b], [], [], 0.05)[0]
stop_io_thread_at_next_output()
b.sendall(b'\\x1b[5n' * 3 + b'done')
wait_for(lambda: 'done' in str(screen.linebuf), 'queries to be parsed with the I/O thread stopped')
assert select.select([b], [], [], 0)[0], 'the responses wait for the I/O thread'
assert recv_exactly(b, 12)[0] == b'\\x1b[0n' * 3
os.kill(pid, signal.SIGKILL)
print('ok', flush=True)
os._exit(0)
"""

DOMAIN_WINDOWS = """
# our process group must not be sent a signal when a window without a process is closed
signal.signal(signal.SIGHUP, lambda *a: os._exit(11))

def window(wid, screen=None):
    a, b = socket.socketpair()
    a.setblocking(False)
    b.settimeout(10)
    screen = screen or Screen(None, 5, 20)
    cm.add_child(wid, 0, a.detach(), screen)
    return screen, b

screen, s = window(1)
# the I/O thread does not know about the window yet
assert cm.needs_write(1, b'early')
cm.start()
assert recv_exactly(s, 5)[0] == b'early'
s.sendall(b'hello')
wait_for(lambda: str(screen.line(0)) == 'hello', 'output')
assert cm.needs_write(1, b'typed')
assert recv_exactly(s, 5)[0] == b'typed'
cm.resize_pty(1, 10, 10, 100, 100)
# output sent before the daemon goes away is not lost
s.sendall(b' world')
s.close()
wait_for(lambda: deaths, 'disconnect')
assert deaths == [(1, False, 0, False)], deaths
assert str(screen.line(0)) == 'hello world'

# every query is answered no matter how the queries and responses interleave
screen, s = window(2, Screen(None, 5, 20, 0, 10, 20, 2))
num = 0
for batch in range(300):
    n = 1 + batch % 7
    s.sendall(b'\\x1b[5n' * n)
    num += n
    if batch % 3 == 0:
        while cm.parse_input_once(): pass
    if batch % 5 == 0:
        wait_for(lambda: select.select([s], [], [], 0)[0], 'query responses')
        num -= len(s.recv(4096)) // 4
while num > 0:
    wait_for(lambda: select.select([s], [], [], 0)[0], f'{num} query responses')
    num -= len(s.recv(4096)) // 4
assert num == 0
s.close()
wait_for(lambda: len(deaths) == 2, 'query window disconnect')
screen = Screen(None, 5, 20)

# input that could not be sent before disconnecting is not sent after reconnecting
del deaths[:]
s = window(1, screen)[1]
assert cm.needs_write(1, b'x' * (4 * 1024 * 1024))
assert recv_exactly(s, 1)[0] == b'x'
s.close()
wait_for(lambda: deaths, 'second disconnect')
s = window(1, screen)[1]
assert cm.needs_write(1, b'new')
assert recv_exactly(s, 3)[0] == b'new'
del deaths[:]
s.close()
wait_for(lambda: deaths, 'third disconnect')

# the same window can be connected again, closing it must wake the main loop
del deaths[:]
screen, s = window(1)
s.sendall(b'again')
wait_for(lambda: str(screen.line(0)) == 'again', 'output after reconnecting')
time.sleep(0.05)
cm.parse_input_once()
os.set_blocking(r, False)
try:
    while os.read(r, 4096): pass
except BlockingIOError:
    pass
os.set_blocking(r, True)
assert cm.mark_for_close(1)
signal.alarm(10)
os.read(r, 1)
signal.alarm(0)
wait_for(lambda: deaths, 'close')
assert deaths == [(1, False, 0, True)], deaths
assert s.recv(1) == b''
s.close()

# windows closed immediately, which can be before the I/O thread knows about them
for i in range(200):
    del deaths[:]
    s = window(2)[1]
    assert cm.mark_for_close(2)
    wait_for(lambda: deaths, 'window to be closed immediately')
    assert deaths == [(2, False, 0, True)], deaths
    s.close()

# requests made just before quitting are sent. kitty waits only a short while
# for this when quitting, so the reader must be running before then and, as the
# default buffers are tiny on macOS, must not need many reads.
pid, s = domain(256 * 1024)
big = os.urandom(1024 * 1024)  # does not fit in the buffers
# read in another process as shutdown_monitor() does not release the GIL. The
# child only reads, so it is safe to fork, even though the I/O thread is running.
# It reports over a pipe as the I/O thread can reap it.
start_r, start_w = os.pipe()
result_r, result_w = os.pipe()
import warnings
with warnings.catch_warnings():
    warnings.simplefilter('ignore', DeprecationWarning)
    child = os.fork()
if child == 0:
    os.write(result_w, b'r')
    os.read(start_r, 1)
    os.write(result_w, b'y' if recv_frame(s) == (big, []) else b'n')
    os._exit(0)
os.close(result_w)
assert os.read(result_r, 1) == b'r'
assert send_message_to_domain(pid, big)
os.write(start_w, b's')
cm.shutdown_monitor()
assert os.read(result_r, 1) == b'y'
print('ok', flush=True)
os._exit(0)
"""


MONITOR_EXITED_PROCESS = """
import os, subprocess, time
from kitty.fast_data_types import ChildMonitor, monitor_pid, report_reaped_pids, set_boss

deaths = []
class Boss:
    def on_monitored_pid_death(self, pid, status): deaths.append((pid, os.waitstatus_to_exitcode(status)))
set_boss(Boss())
cm = ChildMonitor(lambda *a: None, None)
r, w = os.pipe()
cm.set_wakeup_fd(w)
cm.start()
p = subprocess.Popen(['/bin/sh', '-c', 'exit 3'])
deadline = time.monotonic() + 10
while True:
    try:
        os.kill(p.pid, 0)
    except ProcessLookupError:
        break  # reaped by the I/O thread
    assert time.monotonic() < deadline, 'not reaped'
    time.sleep(0.001)
monitor_pid(p.pid)
while not deaths:
    report_reaped_pids()
    assert time.monotonic() < deadline, 'death not reported'
    time.sleep(0.001)
assert deaths == [(p.pid, 3)], deaths
print('ok', flush=True)
os._exit(0)
"""


MONITOR_MANY_PROCESSES = (
    MONITOR_EXITED_PROCESS.partition('p = ')[0]
    + """
r, w = os.pipe()
pids = [subprocess.Popen(['/bin/cat'], stdin=r, stdout=subprocess.DEVNULL, start_new_session=True) for i in range(100)]
pids = {p.pid: p for p in pids}
for pid in pids: monitor_pid(pid)
os.close(r), os.close(w)
def is_running(pid):
    try:
        os.kill(pid, 0)
    except ProcessLookupError:
        return False
    return True
deadline = time.monotonic() + 10
while any(map(is_running, pids)):
    assert time.monotonic() < deadline, 'not reaped'
    time.sleep(0.001)
while len(deaths) < len(pids):
    report_reaped_pids()
    assert time.monotonic() < deadline, f'only {len(deaths)} deaths reported'
    time.sleep(0.001)
assert dict(deaths) == dict.fromkeys(pids, 0), deaths
print('ok', flush=True)
os._exit(0)
"""
)


class TestTalkThread(BaseTest):
    def run_script(self, script, *args):
        # runpy executes code inside a function, so functions in it cannot see its
        # globals, and kitty disables assert statements by default
        code = f'exec(compile({script!r}, "talk-thread-test", "exec", optimize=0), {{}})'
        p = subprocess.run([kitty_exe(), '+runpy', code, *args], capture_output=True, text=True, timeout=30, start_new_session=True)
        self.assertEqual(p.returncode, 0, p.stderr)
        self.assertIn('ok', p.stdout, p.stderr)
        return p.stderr

    def test_domain_connection(self):
        self.assertIn('Invalid message size', self.run_script(DOMAIN_CONNECTION_PRELUDE + DOMAIN_CONNECTION_MESSAGES))

    def test_monitor_pid_of_exited_process(self):
        self.run_script(MONITOR_EXITED_PROCESS)

    def test_monitor_pid_of_many_processes(self):
        self.run_script(MONITOR_MANY_PROCESSES)

    def test_domain_windows(self):
        self.assertEqual('', self.run_script(DOMAIN_CONNECTION_PRELUDE + DOMAIN_WINDOWS))

    def test_writing_keys(self):
        self.run_script(DOMAIN_CONNECTION_PRELUDE + WRITING_KEYS)

    def test_responses_to_queries(self):
        self.run_script(DOMAIN_CONNECTION_PRELUDE + RESPONSES_TO_QUERIES)

    def test_talk_thread_not_blocked_by_stalled_peer(self):
        self.run_script(TALK_THREAD_STALLED_PEER)

    def test_talk_thread_survives_accept_errors(self):
        with tempfile.TemporaryDirectory() as tdir:
            stderr = self.run_script(TALK_THREAD_SURVIVES_ACCEPT_ERROR, os.path.join(tdir, 's'))
        self.assertEqual(stderr.count('accept() on talk socket failed'), 1, stderr)
