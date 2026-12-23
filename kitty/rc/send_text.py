#!/usr/bin/env python
# License: GPLv3 Copyright: 2020, Kovid Goyal <kovid at kovidgoyal.net>

import base64
import secrets
import sys
from collections import deque
from collections.abc import Iterable, Iterator
from typing import TYPE_CHECKING, Any, cast

from kitty.fast_data_types import KeyEvent as WindowSystemKeyEvent
from kitty.fast_data_types import get_boss
from kitty.key_encoding import decode_key_event_as_window_system_key
from kitty.options.utils import parse_send_text_bytes
from kitty.remote_control import close_active_stream
from kitty.utils import sanitize_for_bracketed_paste

from .base import (
    MATCH_TAB_OPTION,
    MATCH_WINDOW_OPTION,
    ArgsType,
    AsyncResponse,
    Boss,
    CmdGenerator,
    PayloadGetType,
    PayloadType,
    RCOptions,
    RemoteCommand,
    ResponseType,
    StreamError,
    Window,
)

if TYPE_CHECKING:
    from kitty.cli_stub import SendTextRCOptions as CLIOptions


class Session:
    id: str
    window_ids: set[int]

    def __init__(self, id: str):
        self.id = id
        self.window_ids = set()


sessions_map: dict[str, Session] = {}


class SessionAction:
    def __init__(self, sid: str):
        self.sid = sid


class ClearSession(SessionAction):
    def __call__(self, *a: Any) -> None:
        s = sessions_map.pop(self.sid, None)
        if s is not None:
            boss = get_boss()
            for wid in s.window_ids:
                qw = boss.window_id_map.get(wid)
                if qw is not None:
                    qw.screen.render_unfocused_cursor = False


class FocusChangedSession(SessionAction):
    def __call__(self, window: Window, focused: bool) -> None:
        s = sessions_map.get(self.sid)
        if s is not None:
            boss = get_boss()
            for wid in s.window_ids:
                qw = boss.window_id_map.get(wid)
                if qw is not None:
                    qw.screen.render_unfocused_cursor = focused


class SendText(RemoteCommand):
    disallow_responses = True
    protocol_spec = __doc__ = """
    data+/str: The data being sent. Can be either: text: followed by text or base64: followed by standard base64 encoded bytes
    match/str: A string indicating the window to send text to
    match_tab/str: A string indicating the tab to send text to
    all/bool: A boolean indicating all windows should be matched.
    exclude_active/bool: A boolean that prevents sending text to the active window
    session_id/str: A string that identifies a "broadcast session"
    bracketed_paste/choices.disable.auto.enable: Whether to wrap the text in bracketed paste escape codes
    stream_id/str: When pasting data that needs more than one command, a random id that is the same for all of them.\
        The data is pasted when a command with empty data is received
    """
    short_desc = 'Send arbitrary text to specified windows'
    desc = (
        'Send arbitrary text to specified windows. The text follows Python'
        ' escaping rules. So you can use :link:`escapes <https://www.gnu.org/software/bash/manual/html_node/ANSI_002dC-Quoting.html>`'
        " like :code:`'\\\\e'` to send control codes"
        " and :code:`'\\\\u21fa'` to send Unicode characters. Remember to use single-quotes otherwise"
        ' the backslash is interpreted as a shell escape character. If you use the :option:`kitten @ send-text --match` option'
        ' the text will be sent to all matched windows. By default, text is sent to'
        ' only the currently active window. Note that errors are not reported, for technical reasons,'
        ' so send-text always succeeds, even if no text was sent to any window.'
    )
    # since send-text can send data over the tty to the window in which it was
    # run --no-reponse is always in effect for it, hence errors are not
    # reported.
    options_spec = (
        MATCH_WINDOW_OPTION
        + '\n\n'
        + MATCH_TAB_OPTION.replace('--match -m', '--match-tab -t')
        + """\n
--all
type=bool-set
Match all windows.


--exclude-active
type=bool-set
Do not send text to the active window, even if it is one of the matched windows.


--stdin
type=bool-set
Read the text to be sent from :italic:`stdin`. Note that in this case the text is sent as is,
not interpreted for escapes. If stdin is a terminal, you can press :kbd:`Ctrl+D` to end reading.


--from-file
Path to a file whose contents you wish to send. Note that in this case the file contents
are sent as is, not interpreted for escapes.


--bracketed-paste
choices=disable,auto,enable
default=disable
When sending text to a window, wrap the text in bracketed paste escape codes. The default is to not do this.
A value of :code:`auto` means, bracketed paste will be used only if the program running in the window has turned
on bracketed paste mode. All the text is sent as a single paste, once all of it has been read, except for text
typed interactively when :option:`kitten @ send-text --stdin` is a terminal.
"""
    )
    args = RemoteCommand.Args(spec='[TEXT TO SEND]', json_field='data', special_parse='+session_id,stream_id:parse_send_text(io_data, args)')

    def __init__(self) -> None:
        super().__init__()
        # Pastes that exceeded the size limit, their remaining data must be ignored
        self.failed_pastes: deque[str] = deque(maxlen=32)

    def payload_stream_id(self, payload: dict[str, Any]) -> str:
        return str(payload.get('stream_id') or '')

    def message_to_kitty(self, global_opts: RCOptions, opts: 'CLIOptions', args: ArgsType) -> PayloadType:
        limit = 1024
        ret = {
            'match': opts.match,
            'data': '',
            'match_tab': opts.match_tab,
            'all': opts.all,
            'exclude_active': opts.exclude_active,
            'bracketed_paste': opts.bracketed_paste,
        }

        def payload(data: bytes) -> dict[str, Any]:
            ret['data'] = f'base64:{base64.standard_b64encode(data).decode("ascii")}'
            return ret

        def tty_pipe() -> CmdGenerator:
            ret['exclude_active'] = True
            keep_going = True
            from kitty.utils import TTYIO

            with TTYIO(read_with_timeout=False) as tty:
                while keep_going:
                    if not tty.wait_till_read_available():
                        break
                    data = tty.read(limit)
                    if not data:
                        break
                    decoded_data = data.decode('utf-8')
                    if '\x04' in decoded_data:
                        decoded_data = decoded_data[: decoded_data.index('\x04')]
                        keep_going = False
                    ret['data'] = f'text:{decoded_data}'
                    yield ret

        def stdin_chunks() -> Iterator[bytes]:
            while data := sys.stdin.buffer.read(limit):
                yield data

        def text_chunks(text: str) -> Iterator[bytes]:
            data = parse_send_text_bytes(text)
            while data:
                yield data[:limit]
                data = data[limit:]

        def file_chunks(path: str) -> Iterator[bytes]:
            with open(path, 'rb') as f:
                while data := f.read(limit):
                    yield data

        def single_paste(chunks: Iterator[bytes]) -> CmdGenerator:
            # Data that fits in one command is sent as is, otherwise kitty
            # collects the chunks and pastes them when it gets an empty one
            pending = next(chunks, b'')
            if not pending:
                return
            stream_id = ''
            for data in chunks:
                if not stream_id:
                    stream_id = ret['stream_id'] = secrets.token_urlsafe()
                yield payload(pending)
                pending = data
            yield payload(pending)
            if stream_id:
                yield payload(b'')
                del ret['stream_id']

        def chain() -> CmdGenerator:
            sources: list[Iterable[bytes]] = []
            if opts.stdin:
                if sys.stdin.isatty():
                    yield from tty_pipe()
                else:
                    sources.append(stdin_chunks())
            if opts.from_file:
                sources.append(file_chunks(opts.from_file))
            sources.append(text_chunks(' '.join(args)))
            chunks = (data for source in sources for data in source)
            if opts.bracketed_paste == 'disable':
                for data in chunks:
                    yield payload(data)
            else:
                yield from single_paste(chunks)

        return chain()

    def response_from_kitty(self, boss: Boss, window: Window | None, payload_get: PayloadGetType) -> ResponseType:
        sid = payload_get('session_id', '')
        pdata: str = payload_get('data')
        encoding, _, q = pdata.partition(':')
        session = ''
        if encoding == 'text':
            data: bytes | WindowSystemKeyEvent = q.encode('utf-8')
        elif encoding == 'base64':
            data = base64.standard_b64decode(q)
        elif encoding == 'kitty-key':
            bdata = base64.standard_b64decode(q)
            candidate = decode_key_event_as_window_system_key(bdata.decode('ascii'))
            if candidate is None:
                raise ValueError(f'Could not decode window system key: {q}')
            data = candidate
        elif encoding == 'session':
            session = q
        else:
            raise TypeError(f'Invalid encoding for send-text data: {encoding}')

        if encoding in ('text', 'base64') and (stream_id := payload_get('stream_id', missing='')):
            paste = self.collect_paste(stream_id, cast(bytes, data), payload_get)
            if paste is None:
                return None
            data = paste
        windows = self.windows_for_payload(boss, window, payload_get, window_match_name='match')

        def create_or_update_session() -> Session:
            s = sessions_map.setdefault(sid, Session(sid))
            return s

        if session == 'end':
            s = create_or_update_session()
            for w in windows:
                w.screen.render_unfocused_cursor = False
                s.window_ids.discard(w.id)
            ClearSession(sid)()
        elif session == 'start':
            s = create_or_update_session()
            if window is not None:

                def is_ok(x: Any) -> bool:
                    return not isinstance(x, SessionAction) or x.sid != sid

                window.actions_on_removal = list(filter(is_ok, window.actions_on_removal))
                window.actions_on_focus_change = list(filter(is_ok, window.actions_on_focus_change))
                window.actions_on_removal.append(ClearSession(sid))
                window.actions_on_focus_change.append(FocusChangedSession(sid))
            for w in windows:
                w.screen.render_unfocused_cursor = True
                s.window_ids.add(w.id)
        else:
            bp = payload_get('bracketed_paste')
            if sid:
                s = create_or_update_session()
            for w in windows:
                if sid:
                    w.screen.render_unfocused_cursor = True
                    s.window_ids.add(w.id)
                if isinstance(data, WindowSystemKeyEvent):
                    kdata = w.encoded_key(data)
                    if kdata:
                        w.write_to_child(kdata)
                # an empty paste is not a no-op, some programs react to it
                elif data and (bp == 'enable' or (bp == 'auto' and w.screen.in_bracketed_paste_mode)):
                    w.write_to_child(b'\x1b[200~' + sanitize_for_bracketed_paste(data) + b'\x1b[201~')
                else:
                    w.write_to_child(data)
        return None

    def collect_paste(self, stream_id: str, chunk: bytes, payload_get: PayloadGetType) -> bytes | None:
        # Returns the full data once the last, empty, chunk is received
        if stream_id in self.failed_pastes:
            close_active_stream(stream_id)
            return None
        try:
            ans = self.handle_streamed_data(chunk, payload_get)
        except StreamError:
            # otherwise later chunks would start afresh and only the tail be pasted
            self.failed_pastes.append(stream_id)
            raise
        return None if isinstance(ans, AsyncResponse) else ans.getvalue()


send_text = SendText()
