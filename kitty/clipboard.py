#!/usr/bin/env python
# License: GPLv3 Copyright: 2022, Kovid Goyal <kovid at kovidgoyal.net>

import io
import os
from collections import deque
from collections.abc import Callable, Mapping
from enum import Enum, IntEnum
from gettext import gettext as _
from tempfile import TemporaryFile
from typing import IO, NamedTuple, Union

from .conf.utils import uniq
from .constants import supports_primary_selection
from .fast_data_types import (
    ESC_OSC,
    GLFW_CLIPBOARD,
    GLFW_PRIMARY_SELECTION,
    StreamingBase64Decoder,
    add_timer,
    base64_decode,
    find_in_memoryview,
    get_boss,
    get_clipboard_mime,
    get_options,
    set_clipboard_data_types,
)
from .typing_compat import WindowType
from .utils import MAX_QUEUED_DATA, log_error, sanitize_control_codes

READ_RESPONSE_CHUNK_SIZE = 4096


class Tempfile:
    def __init__(self, max_size: int) -> None:
        self.file: io.BytesIO | IO[bytes] = io.BytesIO()
        self.max_size = max_size

    def rollover_if_needed(self, sz: int) -> None:
        if isinstance(self.file, io.BytesIO) and self.file.tell() + sz > self.max_size:
            before = self.file.getvalue()
            self.file = TemporaryFile()
            self.file.write(before)

    def write(self, data: bytes) -> None:
        self.rollover_if_needed(len(data))
        self.file.write(data)

    def tell(self) -> int:
        return self.file.tell()

    def seek(self, pos: int) -> None:
        self.file.seek(pos, os.SEEK_SET)

    def read(self, offset: int, size: int) -> bytes:
        self.file.seek(offset)
        return self.file.read(size)

    def create_chunker(self, offset: int, size: int) -> Callable[[], Callable[[], bytes]]:
        def chunk_creator() -> Callable[[], bytes]:
            pos = offset
            limit = offset + size

            def chunker() -> bytes:
                nonlocal pos, limit
                if pos >= limit:
                    return b''
                ans = self.read(pos, min(io.DEFAULT_BUFFER_SIZE, limit - pos))
                pos = self.file.tell()
                return ans

            return chunker

        return chunk_creator


DataType = Union[bytes, Callable[[], Callable[[], bytes]]]
TARGETS_MIME = '.'


class ClipboardType(IntEnum):
    clipboard = GLFW_CLIPBOARD
    primary_selection = GLFW_PRIMARY_SELECTION
    unknown = -311

    @staticmethod
    def from_osc52_where_field(where: str) -> 'ClipboardType':
        if where in ('c', 's'):
            return ClipboardType.clipboard
        if where == 'p':
            return ClipboardType.primary_selection
        return ClipboardType.unknown


class Clipboard:
    def __init__(self, clipboard_type: ClipboardType = ClipboardType.clipboard) -> None:
        self.data: dict[str, DataType] = {}
        self.clipboard_type = clipboard_type
        self.enabled = self.clipboard_type is ClipboardType.clipboard or supports_primary_selection

    def set_text(self, x: str | bytes) -> None:
        if isinstance(x, str):
            x = x.encode('utf-8')
        self.set_mime({'text/plain': x})

    def set_mime(self, data: Mapping[str, DataType]) -> None:
        if self.enabled and isinstance(data, dict):
            self.data = dict(data)
            set_clipboard_data_types(self.clipboard_type, tuple(self.data))

    def get_text(self) -> str:
        parts: list[bytes] = []
        self.get_mime('text/plain', parts.append)
        return b''.join(parts).decode('utf-8', 'replace')

    def get_mime(self, mime: str, output: Callable[[bytes], None]) -> None:
        if self.enabled:
            try:
                get_clipboard_mime(self.clipboard_type, mime, output)
            except RuntimeError as err:
                if str(err) != 'is_self_offer':
                    raise
                data = self.data.get(mime, b'')
                if isinstance(data, bytes):
                    output(data)
                else:
                    chunker = data()
                    q = b' '
                    while q:
                        q = chunker()
                        output(q)

    def get_mime_data(self, mime: str) -> bytes:
        ans: list[bytes] = []
        self.get_mime(mime, ans.append)
        return b''.join(ans)

    def get_available_mime_types_for_paste(self) -> tuple[str, ...]:
        if self.enabled:
            parts: list[bytes] = []
            try:
                get_clipboard_mime(self.clipboard_type, None, parts.append)
            except RuntimeError as err:
                if str(err) != 'is_self_offer':
                    raise
                return tuple(self.data)
            return tuple(x.decode('utf-8', 'replace') for x in uniq(parts))
        return ()

    def __call__(self, mime: str) -> Callable[[], bytes]:
        data = self.data.get(mime, b'')
        if isinstance(data, str):
            data = data.encode('utf-8')
        if isinstance(data, bytes):

            def chunker() -> bytes:
                nonlocal data
                assert isinstance(data, bytes)
                ans = data
                data = b''
                return ans

            return chunker

        return data()


def set_clipboard_string(x: str | bytes) -> None:
    get_boss().clipboard.set_text(x)


def get_clipboard_string() -> str:
    return get_boss().clipboard.get_text()


def set_primary_selection(x: str | bytes) -> None:
    get_boss().primary_selection.set_text(x)


def get_primary_selection() -> str:
    return get_boss().primary_selection.get_text()


def develop() -> tuple[Clipboard, Clipboard]:
    from .constants import detect_if_wayland_ok, is_macos
    from .fast_data_types import set_boss
    from .main import init_glfw_module

    glfw_module = 'cocoa' if is_macos else ('wayland' if detect_if_wayland_ok() else 'x11')

    class Boss:
        clipboard = Clipboard()
        primary_selection = Clipboard(ClipboardType.primary_selection)

    init_glfw_module(glfw_module)
    set_boss(Boss())  # type: ignore
    return Boss.clipboard, Boss.primary_selection


class ProtocolType(Enum):
    osc_52 = 52
    osc_5522 = 5522


def encode_mime(x: str) -> str:
    import base64

    return base64.standard_b64encode(x.encode('utf-8')).decode('ascii')


def strict_base64_decode(x: str | bytes | memoryview) -> bytes:
    # Unlike the base64 module from the stdlib this rejects characters outside
    # the base64 alphabet as required by RFC 4648 and is faster as it uses SIMD
    return base64_decode(x, True)


def decode_metadata_value(k: str, x: str) -> str:
    if k in ('mime', 'name', 'pw'):
        x = strict_base64_decode(x).decode('utf-8')
    return x


class ReadRequest(NamedTuple):
    is_primary_selection: bool = False
    mime_types: tuple[str, ...] = ('text/plain',)
    id: str = ''
    protocol_type: ProtocolType = ProtocolType.osc_52
    human_name: str = ''
    password: str = ''
    otp_for_response: str = ''

    def encode_response(self, status: str = 'DATA', mime: str = '', payload: bytes | memoryview = b'') -> bytes:
        from base64 import standard_b64encode

        def encode_b64(s: str) -> str:
            return standard_b64encode(s.encode()).decode()

        ans = f'{self.protocol_type.value};type=read:status={status}'
        if status == 'OK' and self.is_primary_selection:
            ans += ':loc=primary'
        if self.id:
            ans += f':id={self.id}'
        if mime:
            ans += f':mime={encode_mime(mime)}'
        if self.otp_for_response:
            ans += f':pw={encode_b64(self.otp_for_response)}'
        a = ans.encode('ascii')
        if payload:
            a += b';' + standard_b64encode(payload)
        return a


def encode_osc52(loc: str, response: str) -> str:
    from base64 import standard_b64encode

    return '52;{};{}'.format(loc, standard_b64encode(response.encode('utf-8')).decode('ascii'))


class MimePos(NamedTuple):
    start: int
    size: int


class WriteRequest:
    def __init__(
        self,
        is_primary_selection: bool = False,
        protocol_type: ProtocolType = ProtocolType.osc_52,
        id: str = '',
        rollover_size: int = 16 * 1024 * 1024,
        max_size: int = -1,
        human_name: str = '',
        password: str = '',
    ) -> None:
        self.decoder = StreamingBase64Decoder()
        self.human_name = human_name
        self.password = password
        self.id = id
        self.is_primary_selection = is_primary_selection
        self.protocol_type = protocol_type
        self.max_size_exceeded = False
        self.tempfile = Tempfile(max_size=rollover_size)
        self.mime_map: dict[str, MimePos] = {}
        self.currently_writing_mime = ''
        self.max_size = int(get_options().clipboard_max_size * 1024 * 1024) if max_size < 0 else max_size
        self.aliases: dict[str, str] = {}
        self.committed = False
        self.permission_pending = True
        self.permission_dialog_window_id = 0
        self.commit_pending = False
        self.aborted = False

    def encode_response(self, status: str = 'OK') -> bytes:
        ans = f'{self.protocol_type.value};type=write:status={status}'
        if self.id:
            ans += f':id={self.id}'
        a = ans.encode('ascii')
        return a

    def commit(self) -> None:
        if self.committed:
            return
        if self.permission_pending:
            self.commit_pending = True
            return
        self.committed = True
        self.commit_pending = False
        cp = get_boss().primary_selection if self.is_primary_selection else get_boss().clipboard
        if cp.enabled:
            for alias, src in self.aliases.items():
                pos = self.mime_map.get(src)
                if pos is not None:
                    self.mime_map[alias] = pos
            x = {mime: self.tempfile.create_chunker(pos.start, pos.size) for mime, pos in self.mime_map.items()}
            cp.set_mime(x)

    def abort(self, msg: str) -> ValueError:
        # returns the error to raise, so that callers read as: raise self.abort(...)
        self.aborted = True
        self.decoder.reset()
        return ValueError(msg)

    def add_base64_data(self, data: str | bytes | memoryview, mime: str = 'text/plain') -> None:
        if self.aborted:
            return
        if isinstance(data, str):
            data = data.encode('ascii')
        if self.currently_writing_mime and self.currently_writing_mime != mime:
            self.flush_base64_data()
        if not self.currently_writing_mime:
            self.mime_map[mime] = MimePos(self.tempfile.tell(), -1)
            self.currently_writing_mime = mime
        self.write_base64_data(data)

    def flush_base64_data(self) -> None:
        if self.currently_writing_mime:
            incomplete = self.decoder.needs_more_data()
            self.decoder.reset()
            start = self.mime_map[self.currently_writing_mime][0]
            self.mime_map[self.currently_writing_mime] = MimePos(start, self.tempfile.tell() - start)
            self.currently_writing_mime = ''
            if incomplete:
                # the data is not padded to a multiple of four bytes. This is
                # tolerated for the legacy OSC 52 protocol as it has no way to
                # report errors to the client.
                if self.protocol_type is ProtocolType.osc_5522:
                    raise self.abort('Incomplete base64 data, missing padding bytes')
                log_error('Received incomplete data for clipboard')

    def write_base64_data(self, b: bytes | memoryview) -> None:
        if not self.max_size_exceeded:
            try:
                decoded = self.decoder.decode(b)
            except ValueError as e:
                raise self.abort(f'Invalid base64 data: {e}') from e
            if decoded:
                self.tempfile.write(decoded)
                if self.max_size > 0 and self.tempfile.tell() > self.max_size:
                    log_error(f'Clipboard write request has more data than allowed by clipboard_max_size ({self.max_size} bytes), ignoring further data')
                    self.max_size_exceeded = True

    def data_for(self, mime: str = 'text/plain', offset: int = 0, size: int = -1) -> bytes:
        start, full_size = self.mime_map[mime]
        if size == -1:
            size = full_size
        return self.tempfile.read(start + offset, size)


class GrantedPermission:
    one_time: bool = False
    write_ban: bool = False
    read_ban: bool = False

    def __init__(self, read: bool = False, write: bool = False, one_time: bool = False):
        self.read, self.write = read, write
        self.one_time = one_time


class ClipboardRequestManager:
    def __init__(self, window_id: int) -> None:
        self.window_id = window_id
        self.currently_asking_permission_for: ReadRequest | None = None
        self.in_flight_write_request: WriteRequest | None = None
        # the requests of an OSC 52 write that is being received in parts
        self.osc52_in_flight_write_requests: dict[ClipboardType, WriteRequest] | None = None
        self.granted_passwords: dict[str, GrantedPermission] = {}
        self.read_responses: deque[bytes] = deque()

    def parse_osc_5522(self, data: memoryview) -> None:
        from .notifications import sanitize_id

        idx = find_in_memoryview(data, ord(b';'))
        if idx > -1:
            metadata = str(data[:idx], 'utf-8', 'replace')
            epayload = data[idx + 1 :]
        else:
            metadata = str(data, 'utf-8', 'replace')
            epayload = data[len(data) :]
        m: dict[str, str] = {}
        for record in metadata.split(':'):
            try:
                k, v = record.split('=', 1)
            except Exception:
                log_error('Malformed OSC 5522: metadata is not key=value pairs')
                return
            m[k] = v
        typ = m.get('type', '')
        try:
            m = {k: decode_metadata_value(k, v) for k, v in m.items()}
        except Exception as e:
            log_error(f'Malformed OSC 5522: could not decode a metadata value. Error: {e}')
            if typ in ('wdata', 'walias') and self.in_flight_write_request is not None:
                self.abort_write_request(self.in_flight_write_request, 'EINVAL')
            return
        if typ == 'read':
            try:
                mime_types = tuple(strict_base64_decode(epayload).decode('utf-8').split())
            except Exception as e:
                log_error(f'Malformed OSC 5522: read request payload is not valid base64 encoded UTF-8. Error: {e}')
                return
            rr = ReadRequest(
                is_primary_selection=m.get('loc', '') == 'primary',
                mime_types=mime_types,
                protocol_type=ProtocolType.osc_5522,
                id=sanitize_id(m.get('id', '')),
                human_name=sanitize_control_codes(m.get('name', '')),
                password=m.get('pw', ''),
            )
            self.handle_read_request(rr)
        elif typ == 'write':
            if (old := self.in_flight_write_request) is not None:
                # The client has abandoned the previous write
                self.close_permission_dialog(old)
            self.in_flight_write_request = WriteRequest(
                is_primary_selection=m.get('loc', '') == 'primary',
                protocol_type=ProtocolType.osc_5522,
                id=sanitize_id(m.get('id', '')),
                human_name=sanitize_control_codes(m.get('name', '')),
                password=m.get('pw', ''),
            )
            self.handle_write_request(self.in_flight_write_request)
        elif typ == 'walias':
            wr = self.in_flight_write_request
            if wr is None:
                return
            mime = m.get('mime', '')
            if not mime:
                log_error('Clipboard alias request has no MIME type, aborting the write request')
                self.abort_write_request(wr, 'EINVAL')
                return
            try:
                aliases = strict_base64_decode(epayload).decode('utf-8').split()
            except Exception as e:
                log_error(f'Clipboard alias request payload is not valid base64 encoded UTF-8, aborting the write request. Error: {e}')
                self.abort_write_request(wr, 'EINVAL')
                return
            for alias in aliases:
                wr.aliases[alias] = mime
        elif typ == 'wdata':
            wr = self.in_flight_write_request
            if wr is None:
                return
            mime = m.get('mime', '')
            try:
                if not mime:
                    self.commit_write_request(wr)
                    return
                wr.add_base64_data(epayload, mime)
            except OSError:
                self.abort_write_request(wr, 'EIO')
                raise
            except ValueError as e:
                log_error(f'Clipboard write request payload is not valid base64, aborting the write request. Error: {e}')
                self.abort_write_request(wr, 'EINVAL')
                return
            except Exception:
                self.abort_write_request(wr, 'EINVAL')
                raise
            if wr.max_size_exceeded:
                self.abort_write_request(wr, 'EFBIG')

    def close_permission_dialog(self, wr: WriteRequest) -> None:
        if wr.permission_dialog_window_id:
            get_boss().mark_window_for_close(wr.permission_dialog_window_id)
            wr.permission_dialog_window_id = 0

    def abort_write_request(self, wr: WriteRequest, status: str) -> None:
        self.in_flight_write_request = None
        self.close_permission_dialog(wr)
        w = get_boss().window_id_map.get(self.window_id)
        if w is not None:
            w.screen.send_escape_code_to_child(ESC_OSC, wr.encode_response(status=status))

    def commit_write_request(self, wr: WriteRequest, needs_flush: bool = True) -> None:
        if needs_flush:
            wr.flush_base64_data()
        wr.commit()
        if wr.committed:
            self.in_flight_write_request = None
            w = get_boss().window_id_map.get(self.window_id)
            if w is not None:
                w.screen.send_escape_code_to_child(ESC_OSC, wr.encode_response(status='DONE'))

    def parse_osc_52(self, data: memoryview, is_partial: bool = False) -> None:
        idx = find_in_memoryview(data, ord(b';'))
        if idx > -1:
            where = str(data[:idx], 'utf-8', 'replace')
            data = data[idx + 1 :]
        else:
            where = str(data, 'utf-8', 'replace')
            data = data[len(data) :]
        requests = self.osc52_in_flight_write_requests
        if requests is None or where:
            # a new request, any incomplete write is abandoned
            destinations = {ClipboardType.from_osc52_where_field(where) for where in where or 's0'}
            destinations.discard(ClipboardType.unknown)
            if len(data) == 1 and data.tobytes() == b'?':
                self.osc52_in_flight_write_requests = None
                for d in destinations:
                    rr = ReadRequest(is_primary_selection=d is ClipboardType.primary_selection)
                    self.handle_read_request(rr)
                return
            requests = {d: WriteRequest(d is ClipboardType.primary_selection) for d in destinations}
        # else this is the rest of a write that was too long to be sent in one
        # piece, it has an empty where field, see continue_osc_52() in vt-parser.c
        error = ''
        for wr in requests.values():
            try:
                wr.add_base64_data(data)
            except ValueError as e:
                # OSC 52 has no way to report errors to the client so just
                # discard the entire request
                error = str(e)
        if error:
            # once for all destinations, they all received the same data
            log_error(f'Ignoring OSC 52 clipboard write request as it is not valid base64. Error: {error}')
        if is_partial:
            self.osc52_in_flight_write_requests = requests
            return
        self.osc52_in_flight_write_requests = None
        for wr in requests.values():
            if not wr.aborted:
                self.handle_write_request(wr)

    def abandon_incomplete_osc52_write(self) -> None:
        # Called when the parser is reset, so the rest of an OSC 52 write that
        # was being received in parts will never arrive. Without this a later
        # OSC 52 with an empty where field would be taken as its continuation.
        self.osc52_in_flight_write_requests = None

    def handle_write_request(self, wr: WriteRequest) -> None:
        wr.flush_base64_data()
        q = 'write-primary' if wr.is_primary_selection else 'write-clipboard'
        allowed = q in get_options().clipboard_control
        self.fulfill_write_request(wr, allowed)

    def fulfill_write_request(self, wr: WriteRequest, allowed: bool = True) -> None:
        wr.permission_pending = not allowed
        if wr.protocol_type is ProtocolType.osc_52:
            self.fulfill_legacy_write_request(wr, allowed)
            return
        cp = get_boss().primary_selection if wr.is_primary_selection else get_boss().clipboard
        w = get_boss().window_id_map.get(self.window_id)
        if w is None:
            self.in_flight_write_request = None
            return
        if not cp.enabled:
            self.in_flight_write_request = None
            w.screen.send_escape_code_to_child(ESC_OSC, wr.encode_response(status='ENOSYS'))
            return
        if not allowed:
            if wr.password and wr.human_name:
                if self.password_is_allowed_already(wr.password, for_write=True):
                    wr.permission_pending = False
                else:
                    wid = w.id

                    def callback(granted: bool) -> None:
                        wr.permission_dialog_window_id = 0
                        if wr is not self.in_flight_write_request:
                            return
                        if granted:
                            wr.permission_pending = False
                            if wr.commit_pending:
                                self.commit_write_request(wr, needs_flush=False)
                        else:
                            w = get_boss().window_id_map.get(wid)
                            if w is not None:
                                w.screen.send_escape_code_to_child(ESC_OSC, wr.encode_response(status='EPERM'))
                            self.in_flight_write_request = None

                    wr.permission_dialog_window_id = self.request_permission(w, wr.human_name, wr.password, callback, for_write=True)
            else:
                self.in_flight_write_request = None
                w.screen.send_escape_code_to_child(ESC_OSC, wr.encode_response(status='EPERM'))

    def request_permission(self, window: WindowType, human_name: str, password: str, callback: Callable[[bool], None], for_write: bool = False) -> int:
        "Returns the id of the permission dialog window or zero if no dialog was shown"
        if (gp := self.granted_passwords.get(password)) and (gp.write_ban if for_write else gp.read_ban):
            callback(False)
            return 0

        def cb(q: str) -> None:
            p = self.granted_passwords.get(password)
            if p is None:
                p = self.granted_passwords[password] = GrantedPermission()
            callback(q in ('a', 'w'))
            match q:
                case 'w':
                    if for_write:
                        p.write = True
                    else:
                        p.read = True
                case 'b':
                    if for_write:
                        p.write = False
                        p.write_ban = True
                    else:
                        p.read = False
                        p.read_ban = True

        if for_write:
            msg = _('The program {0} running in this window wants to write to the system clipboard.')
        else:
            msg = _('The program {0} running in this window wants to read from the system clipboard.')
        msg += '\n\n' + ('If you choose "Always" similar requests from this program will be automatically allowed for the rest of this session.')
        msg += '\n\n' + ('If you choose "Ban" similar requests from this program will be automatically dis-allowed for the rest of this session.')
        from kittens.tui.operations import styled

        dialog = get_boss().choose(
            msg.format(styled(human_name, fg='yellow')),
            cb,
            'a;green:Allow',
            'w;yellow:Always',
            'd;red:Deny',
            'b;red:Ban',
            default='d',
            window=window,
            title=_('A program wants to access the clipboard'),
        )
        return 0 if dialog is None else dialog.id

    def password_is_allowed_already(self, password: str, for_write: bool = False) -> bool:
        q = self.granted_passwords.get(password)
        if q is not None:
            if q.one_time:
                self.granted_passwords.pop(password, None)
            return q.write if for_write else q.read
        return False

    def fulfill_legacy_write_request(self, wr: WriteRequest, allowed: bool = True) -> None:
        cp = get_boss().primary_selection if wr.is_primary_selection else get_boss().clipboard
        w = get_boss().window_id_map.get(self.window_id)
        if w is not None and cp.enabled and allowed:
            wr.commit()

    def handle_read_request(self, rr: ReadRequest) -> None:
        cc = get_options().clipboard_control
        if rr.is_primary_selection:
            ask_for_permission = 'read-primary-ask' in cc
            allowed = 'read-primary' in cc
        else:
            ask_for_permission = 'read-clipboard-ask' in cc
            allowed = 'read-clipboard' in cc
        if ask_for_permission:
            self.ask_to_read_clipboard(rr)
        else:
            self.fulfill_read_request(rr, allowed=allowed)

    def send_paste_event(self, is_primary_selection: bool) -> None:
        from kitty.short_uuid import uuid4

        pw = uuid4()
        self.granted_passwords[pw] = GrantedPermission(read=True, one_time=True)
        rr = ReadRequest(is_primary_selection=is_primary_selection, mime_types=(TARGETS_MIME,), protocol_type=ProtocolType.osc_5522)
        rr = rr._replace(otp_for_response=pw)
        self.fulfill_read_request(rr)

    def fulfill_read_request(self, rr: ReadRequest, allowed: bool = True) -> None:
        if rr.protocol_type is ProtocolType.osc_52:
            return self.fulfill_legacy_read_request(rr, allowed)
        cp = get_boss().primary_selection if rr.is_primary_selection else get_boss().clipboard
        if not cp.enabled:
            self.queue_read_responses([rr.encode_response(status='ENOSYS')])
            return
        if not allowed:
            self.queue_read_responses([rr.encode_response(status='EPERM')])
            return
        responses = [rr.encode_response(status='OK')]

        current_mime = ''

        def write_chunks(data: bytes) -> None:
            mv = memoryview(data)
            while mv:
                responses.append(rr.encode_response(payload=mv[:READ_RESPONSE_CHUNK_SIZE], mime=current_mime))
                mv = mv[READ_RESPONSE_CHUNK_SIZE:]

        for mime in rr.mime_types:
            current_mime = mime
            if mime == TARGETS_MIME:
                payload = ' '.join(cp.get_available_mime_types_for_paste()).encode('utf-8')
                if payload:
                    payload += b'\n'
                responses.append(rr.encode_response(payload=payload, mime=current_mime))
                continue
            try:
                cp.get_mime(mime, write_chunks)
            except Exception as e:
                log_error(f'Failed to read requested mime type {mime} with error: {e}')
        responses.append(rr.encode_response(status='DONE'))
        self.queue_read_responses(responses)

    def queue_read_responses(self, responses: list[bytes]) -> None:
        waiting = len(self.read_responses)
        # drop responses to a program that does not read them
        if waiting <= 32768:
            self.read_responses.extend(responses)
        if not waiting:
            self.send_read_responses()

    def send_read_responses(self, timer_id: int | None = None) -> None:
        w = get_boss().window_id_map.get(self.window_id)
        while w is not None and self.read_responses:
            if w.screen.write_buf_used > MAX_QUEUED_DATA:
                add_timer(self.send_read_responses, 0.01, False)
                break
            w.screen.send_escape_code_to_child(ESC_OSC, self.read_responses.popleft())

    def reject_read_request(self, rr: ReadRequest) -> None:
        if rr.protocol_type is ProtocolType.osc_52:
            return self.fulfill_legacy_read_request(rr, False)
        self.queue_read_responses([rr.encode_response(status='EPERM')])

    def fulfill_legacy_read_request(self, rr: ReadRequest, allowed: bool = True) -> None:
        cp = get_boss().primary_selection if rr.is_primary_selection else get_boss().clipboard
        w = get_boss().window_id_map.get(self.window_id)
        if w is not None:
            text = ''
            if cp.enabled and allowed:
                text = cp.get_text()
            loc = 'p' if rr.is_primary_selection else 'c'
            w.screen.send_escape_code_to_child(ESC_OSC, encode_osc52(loc, text))

    def ask_to_read_clipboard(self, rr: ReadRequest) -> None:
        if rr.mime_types == (TARGETS_MIME,):
            self.fulfill_read_request(rr, True)
            return
        if self.currently_asking_permission_for is not None:
            self.reject_read_request(rr)
            return
        w = get_boss().window_id_map.get(self.window_id)
        if w is not None:
            self.currently_asking_permission_for = rr
            if rr.password and rr.human_name:
                if self.password_is_allowed_already(rr.password):
                    self.handle_clipboard_confirmation(True)
                    return
                if (p := self.granted_passwords.get(rr.password)) and p.read_ban:
                    self.handle_clipboard_confirmation(False)
                    return
                self.request_permission(w, rr.human_name, rr.password, self.handle_clipboard_confirmation)
            else:
                if rr.human_name:
                    msg = _('The program {} running in this window wants to read from the system clipboard. Allow it to do so, once?').format(rr.human_name)
                else:
                    msg = _('A program running in this window wants to read from the system clipboard. Allow it to do so, once?')
                get_boss().confirm(msg, self.handle_clipboard_confirmation, window=w)

    def handle_clipboard_confirmation(self, confirmed: bool) -> None:
        rr = self.currently_asking_permission_for
        self.currently_asking_permission_for = None
        if rr is not None:
            self.fulfill_read_request(rr, confirmed)

    def close(self) -> None:
        if self.in_flight_write_request is not None:
            self.close_permission_dialog(self.in_flight_write_request)
            self.in_flight_write_request = None
        self.abandon_incomplete_osc52_write()
