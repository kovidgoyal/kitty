#!/usr/bin/env python
# License: GPLv3 Copyright: 2026, Kovid Goyal <kovid at kovidgoyal.net>

# Windows whose programs are run by the daemon of a domain, see tools/cmd/domain
# for the daemon. Nothing here waits for the daemon.

import json
import os
import signal
import socket
import subprocess
from collections.abc import Callable, Mapping, Sequence
from contextlib import suppress
from enum import Enum, auto
from functools import partial
from typing import TYPE_CHECKING, NamedTuple, TypedDict, cast
from uuid import uuid4

from .child import BaseChild, PreparedCommand, ProcessDesc
from .constants import clear_handled_signals, kitten_exe
from .fast_data_types import (
    GLFW_FKEY_ENTER,
    GLFW_FKEY_KP_ENTER,
    GLFW_MOD_SHIFT,
    GLFW_PRESS,
    ChildMonitor,
    Color,
    ColorProfile,
    KeyEvent,
    Screen,
    add_timer,
    base64_encode,
    close_connection_to_domain,
    get_boss,
    get_options,
    monotonic,
    peer_uid,
    remove_timer,
    send_message_to_domain,
    systemd_move_pid_into_new_scope,
)
from .options.utils import parse_domain_address
from .utils import color_as_int, log_error

if TYPE_CHECKING:
    from .domain_layout import Geometry
    from .tabs import TabManager
    from .window import Window

PROTOCOL_VERSION = 1  # must be the same as protocol_version in protocol.go
DEFAULT_SESSION = 'default'
START_TIMEOUT = 20.0  # seconds, longer than that of the kitten that starts the daemon
MIN_RETRY_DELAY = 0.5
MAX_RETRY_DELAY = 30.0
MAX_STDIN_SIZE = 32 * 1024 * 1024  # must fit in a message, see max_message_size in protocol.go
LAYOUT_SAVE_DELAY = 0.25  # seconds
STATE_PARSE_TIME = 1.0  # seconds, an upper bound on how long parsing the state of the screen takes after attaching
FEATURE_LAYOUTS = 'layouts'
# The code of errors because another kitty took control, which is also told to us with an event
CONTROLLED_ELSEWHERE = 'controlled-elsewhere'
NO_SUCH_WINDOW = 'no-such-window'
# The error code used for all requests that were not answered
DISCONNECTED = 'disconnected'


class DomainError(Exception):
    def __init__(self, code: str, message: str) -> None:
        super().__init__(message)
        self.code = code


JSONValue = object
Result = Mapping[str, JSONValue]
Callback = Callable[[Result, DomainError | None], None]


class ErrorMessage(TypedDict):
    code: str
    message: str


class Message(TypedDict, total=False):
    id: int
    event: str
    error: ErrorMessage
    result: Result


class RemoteProcess(TypedDict):
    pid: int
    cmdline: list[str] | None
    cwd: str


class ProcessInfo(TypedDict):
    root: RemoteProcess
    foreground: list[RemoteProcess] | None
    background: list[RemoteProcess] | None


class ProcessForCwd(TypedDict):
    uid: str
    process: str


class StartResult(TypedDict):
    pid: int
    socket: str
    started: bool


class WindowSize(TypedDict):
    lines: int
    columns: int
    width: int
    height: int


class TerminalInfo(TypedDict):
    colors: dict[str, int | None]
    da1: str
    color_scheme: str
    capabilities: dict[str, str]


class QueuedRequest(NamedTuple):
    data: bytes
    fd: int


class DomainWindow(NamedTuple):
    """Which window of a domain to use, from a session file"""

    session: str = ''
    uid: str = ''


def ignore_result(result: Result, err: DomainError | None) -> None:
    if err is not None and err.code not in (DISCONNECTED, CONTROLLED_ELSEWHERE):
        log_error(f'A request to the daemon of a domain failed with error: {err}')


def ignore_result_of_kill(result: Result, err: DomainError | None) -> None:
    if err is None or err.code != NO_SUCH_WINDOW:  # it can have ended just now
        ignore_result(result, err)


def terminal_info() -> TerminalInfo:
    """What the daemon needs to answer queries while no kitty is attached"""
    from .terminfo import names, queryable_capability_values
    from .window import da1

    opts = get_options()
    cp = ColorProfile(opts)

    def c(x: Color | None) -> int | None:
        return None if x is None else color_as_int(x)

    colors = {
        'foreground': c(cp.default_fg),
        'background': c(cp.default_bg),
        'cursor': c(cp.cursor_color),
        'cursor_text': c(cp.cursor_text_color),
        'selection_foreground': c(cp.highlight_fg),
        'selection_background': c(cp.highlight_bg),
        'visual_bell': c(cp.visual_bell_color),
    }
    for i in range(256):
        colors[str(i)] = c(cp.as_color((i << 8) | 1))
    return {
        'colors': colors,
        'da1': da1(opts),
        'color_scheme': f'?997;{1 if cp.configured_default_bg.is_dark else 2}n',
        'capabilities': {'TN': names[0], 'name': names[0]} | queryable_capability_values(),
    }


def address_of_domain(name_or_address: str) -> str:
    return get_options().domain.get(name_or_address) or parse_domain_address(name_or_address)


def names_of_domain(address: str) -> tuple[str, ...]:
    return tuple(name for name, a in get_options().domain.items() if a == address)


def display_name_of_domain(address: str) -> str:
    names = names_of_domain(address)
    return names[0] if names else address


class Domain:
    """The connection to the daemon of a domain, made when first needed"""

    # Whether the daemon runs on another computer
    is_remote: bool = False

    def __init__(self, address: str) -> None:
        self.address = address
        self.children: list[DomainChild] = []
        self.peer_id = 0
        self.connecting = False
        self.last_request_id = 0
        self.waiting: dict[int, Callback] = {}
        self.queue: list[QueuedRequest] = []
        self.retry_delay = MIN_RETRY_DELAY
        self.retry_timer = 0
        self.retry_callbacks: list[Callable[[], None]] = []
        self.start_timer = 0
        # The exit codes of programs that ended before the response with their uid was received
        self.early_exits: dict[str, int] = {}
        self.features: frozenset[str] = frozenset()
        # The layouts the daemon has from this kitty, by session and id
        self.sent_layouts: dict[tuple[str, str], str] = {}

    def request(self, cmd: str, args: Mapping[str, JSONValue], callback: Callback = ignore_result, fd: int = -1) -> None:
        """Takes ownership of fd, which is sent with the request. The callback is always called, later."""
        self.last_request_id += 1
        self.waiting[self.last_request_id] = callback
        q = QueuedRequest(json.dumps({'id': self.last_request_id, 'cmd': cmd, 'args': args}).encode(), fd)
        if self.peer_id and not self.connecting:
            # if this fails domain_connection_closed() will be called or has been queued
            send_message_to_domain(self.peer_id, q.data, q.fd)
        else:
            self.queue.append(q)
            self.connect()

    # Connecting {{{
    def connect(self) -> None:
        if self.connecting:
            return
        self.connecting = True
        cmd = [kitten_exe(), 'domain', 'serve', '--background', '--', self.address]
        try:
            p = subprocess.Popen(cmd, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.PIPE, preexec_fn=clear_handled_signals)
        except OSError as err:
            add_timer(partial(self.starting_failed, f'Failed to run {cmd[0]} with error: {err}'), 0, False)
            return
        self.start_timer = add_timer(partial(self.starting_failed, 'Timed out waiting for the daemon to start'), START_TIMEOUT, False)
        get_boss().monitor_pid(p.pid, partial(self.on_started, p, self.start_timer))

    def starting_failed(self, reason: str, timer_id: int | None = None) -> None:
        self.start_timer = 0
        self.on_connection_closed(reason)

    def on_started(self, p: 'subprocess.Popen[bytes]', timer_id: int, wait_status: int, err: Exception | None) -> None:
        p.returncode = os.waitstatus_to_exitcode(wait_status)  # it is already reaped
        if p.stdout is None or p.stderr is None:
            return
        with p.stdout, p.stderr:
            if timer_id != self.start_timer:
                return  # timed out
            remove_timer(self.start_timer)
            self.start_timer = 0
            output, errors = p.stdout.read(), p.stderr.read().decode('utf-8', 'replace').strip()
        if p.returncode != 0:
            self.on_connection_closed(errors.splitlines()[-1] if errors else 'The daemon failed to start')
            return
        try:
            r: StartResult = json.loads(output)
            self.connect_to_socket(r)
        except (OSError, ValueError, KeyError) as e:
            self.on_connection_closed(f'Failed to connect to the daemon with error: {e}')

    def connect_to_socket(self, r: StartResult) -> None:
        path = r['socket']
        if path.startswith('@'):
            path = '\0' + path[1:]
        with socket.socket(socket.AF_UNIX) as s:
            s.setblocking(False)  # connecting to a UNIX socket either succeeds or fails immediately
            s.connect(path)
            if (uid := peer_uid(s.fileno())) != os.geteuid():
                raise OSError(f'the daemon is run by another user, with uid: {uid}')
            self.start_talking(s.detach())
        if r['started']:
            # so that it is not killed along with kitty
            with suppress(NotImplementedError, OSError):
                systemd_move_pid_into_new_scope(r['pid'], f'kitty-domain-{r["pid"]}.scope', f'kitty daemon for the domain: {self.address}')

    def start_talking(self, control_fd: int) -> None:
        """Takes ownership of control_fd, which is a socket connected to the daemon"""
        self.peer_id = get_boss().child_monitor.inject_peer(control_fd, True)
        if not self.peer_id:
            raise OSError('too many connections')
        self.last_request_id += 1
        self.waiting[self.last_request_id] = self.on_hello
        args = {
            'version': PROTOCOL_VERSION,
            'pid': os.getpid(),
            # the daemon cannot connect to the sockets of this computer
            'listen_on': '' if self.is_remote else get_boss().listening_on,
            'inline_images': self.is_remote,
        }
        send_message_to_domain(self.peer_id, json.dumps({'id': self.last_request_id, 'cmd': 'hello', 'args': args}).encode())

    def on_hello(self, result: Result, err: DomainError | None) -> None:
        if err is not None:
            if err.code != DISCONNECTED:
                self.disconnect(str(err))
            return
        self.connecting = False
        self.features = frozenset(cast(list[str], result.get('features') or ()))
        self.retry_delay = MIN_RETRY_DELAY
        queue, self.queue = self.queue, []
        for q in queue:
            send_message_to_domain(self.peer_id, q.data, q.fd)

    # }}}

    def on_message(self, data: bytes) -> None:
        msg: Message = json.loads(data)
        if event := msg.get('event'):
            self.on_event(event, msg.get('result') or {})
            return
        if (callback := self.waiting.pop(msg.get('id', 0), None)) is not None:
            e = msg.get('error')
            callback(msg.get('result') or {}, None if e is None else DomainError(e['code'], e['message']))
        self.disconnect_if_unused()

    def on_event(self, event: str, data: Result) -> None:
        if event == 'control-lost':
            self.sent_layouts.clear()
            for c in tuple(self.children):
                if c.domain_session == data.get('session'):
                    c.on_control_lost()
            return
        uid = cast(str, data.get('uid', ''))
        child = next((c for c in self.children if c.uid == uid), None) if uid else None
        if event == 'exited':
            exit_code = cast(int, data['exit_status'])
            if child is not None:
                child.on_exit(exit_code)
            elif any(c.state is State.starting for c in self.children):
                self.early_exits[uid] = exit_code
        elif event == 'process-info' and child is not None:
            child.process_info = cast(ProcessInfo, data)

    def disconnect(self, reason: str) -> None:
        if self.peer_id:
            close_connection_to_domain(self.peer_id)
        self.on_connection_closed(reason)

    def on_connection_closed(self, reason: str = 'The connection to the daemon was lost') -> None:
        self.peer_id, self.connecting = 0, False
        self.sent_layouts.clear()
        queue, self.queue = self.queue, []
        for q in queue:
            if q.fd > -1:
                os.close(q.fd)
        waiting, self.waiting = self.waiting, {}
        for callback in waiting.values():
            callback({}, DomainError(DISCONNECTED, reason))

    def take_control(self, session: str) -> None:
        """Use the windows here again after another kitty took control of the session"""
        for c in tuple(self.children):
            if c.domain_session == session and c.state is State.controlled_elsewhere:
                c.connect(take_control=True)

    def retry_later(self, callback: Callable[[], None]) -> None:
        self.retry_callbacks.append(callback)
        if not self.retry_timer:
            self.retry_timer = add_timer(self.retry_now, self.retry_delay, False)
            self.retry_delay = min(self.retry_delay * 2, MAX_RETRY_DELAY)

    def retry_now(self, timer_id: int | None = None) -> None:
        if timer_id is None and self.retry_timer:
            remove_timer(self.retry_timer)
        self.retry_timer = 0
        callbacks, self.retry_callbacks = self.retry_callbacks, []
        for c in callbacks:
            c()

    def remove_child(self, child: 'DomainChild') -> None:
        with suppress(ValueError):
            self.children.remove(child)
        self.disconnect_if_unused()

    def disconnect_if_unused(self) -> None:
        # the daemon keeps running as long as it has clients
        if self.peer_id and not self.children and not self.waiting:
            peer_id, self.peer_id = self.peer_id, 0
            self.sent_layouts.clear()
            close_connection_to_domain(peer_id)

    def send_layout(self, session: str, layout_id: str, layout: str, uids: list[str]) -> None:
        key = session, layout_id
        if not self.peer_id or self.connecting or FEATURE_LAYOUTS not in self.features or self.sent_layouts.get(key) == layout:
            return
        self.sent_layouts[key] = layout

        def on_response(result: Result, err: DomainError | None) -> None:
            if err is not None:
                self.sent_layouts.pop(key, None)
            ignore_result(result, err)

        self.request('set-layout', {'session': session, 'id': layout_id, 'layout': layout, 'uids': uids}, on_response)


class Domains:
    def __init__(self) -> None:
        self.by_address: dict[str, Domain] = {}
        self.layout_timer = 0

    def get(self, address: str) -> Domain:
        ans = self.by_address.get(address)
        if ans is None:
            ans = self.by_address[address] = Domain(address)
        return ans

    def window_id_for_uid(self, uid: str) -> int:
        return next((c.window_id for d in self.by_address.values() for c in d.children if uid and c.uid == uid), 0)

    def for_peer(self, peer_id: int) -> Domain | None:
        for d in self.by_address.values():
            if d.peer_id == peer_id:
                return d
        return None

    def on_message(self, peer_id: int, data: bytes) -> None:
        if (d := self.for_peer(peer_id)) is not None:
            d.on_message(data)

    def on_connection_closed(self, peer_id: int) -> None:
        if (d := self.for_peer(peer_id)) is not None:
            d.on_connection_closed()

    # Saving how the windows are arranged {{{
    def on_layout_change(self) -> None:
        """Called often, whenever something that is saved might have changed in any tab"""
        if not self.layout_timer and any(d.children for d in self.by_address.values()):
            self.layout_timer = add_timer(self.save_layouts, LAYOUT_SAVE_DELAY, False)

    def save_layouts(self, timer_id: int | None = None) -> None:
        if timer_id is None and self.layout_timer:
            remove_timer(self.layout_timer)
        self.layout_timer = 0
        if any(d.children for d in self.by_address.values()):
            from .domain_layout import current_geometry

            for tm in get_boss().all_tab_managers:
                self.save_layout_of(tm, current_geometry(tm.os_window_id))

    def on_os_window_closed(self, tm: 'TabManager', x: int, y: int, width: int, height: int) -> None:
        """Called before the windows in tm are destroyed, but after the OS window is"""
        if (g := tm.domain_layout_geometry) is not None:
            g = g.copy()
            g['width'], g['height'] = width, height
            if 'x' in g:
                g['x'], g['y'] = x, y
        self.save_layout_of(tm, g)

    def detach(self, domain: Domain, session: str | None = None) -> None:
        """Close the windows of a session, or of all sessions, leaving their programs running"""
        boss = get_boss()
        self.save_layouts()
        for c in tuple(domain.children):
            if session is None or c.domain_session == session:
                c.is_detaching = True
                w = boss.window_id_map.get(c.window_id)
                if w is not None and (tm := boss.os_window_map.get(w.os_window_id)) is not None:
                    # so that the saved layout is not replaced if the OS window is used for the domain again
                    tm.domain_layout_id = ''
                boss.mark_window_for_close(c.window_id)

    def save_layout_of(self, tm: 'TabManager', geometry: 'Geometry | None') -> None:
        from .domain_layout import MAX_LAYOUT_SIZE, os_window_layout, uids_in

        children = [w.child for tab in tm for w in tab if isinstance(w.child, DomainChild) and not w.child.is_detaching]
        # When another kitty controls a session, the arrangement of its windows there is what matters
        attached = {(c.domain, c.domain_session): None for c in children if c.state is State.attached}
        if not attached:
            return
        tm.domain_layout_id = tm.domain_layout_id or uuid4().hex
        tm.domain_layout_geometry = geometry or tm.domain_layout_geometry
        for domain, session in attached:

            def uid_of(w: 'Window', domain: Domain = domain, session: str = session) -> str:
                c = w.child
                if not isinstance(c, DomainChild) or c.domain is not domain or c.domain_session != session:
                    return ''
                return c.uid if c.is_in_daemon and not c.is_detaching else ''

            if (doc := os_window_layout(tm, uid_of, tm.domain_layout_geometry)) is not None:
                data = json.dumps(doc)
                if len(data) > MAX_LAYOUT_SIZE:
                    log_error(f'Not saving how the windows in the domain {domain.address} are arranged as it needs too much space: {len(data)} bytes')
                else:
                    domain.send_layout(session, tm.domain_layout_id, data, uids_in(doc))

    # }}}

    def on_config_reload(self) -> None:
        children = [c for d in self.by_address.values() for c in d.children if c.state is State.attached]
        if children:
            t = terminal_info()
            for c in children:
                c.domain.request('set-terminal', {'uid': c.uid, 'terminal': t})


class State(Enum):
    not_started = auto()
    starting = auto()
    attached = auto()
    # Trying to attach to the window again
    attaching = auto()
    # The states below are explained to the user in the window, which has no
    # connection to the daemon.
    reconnecting = auto()
    controlled_elsewhere = auto()
    # There is no longer a program, the window can only be closed
    finished = auto()


def as_process_desc(p: RemoteProcess) -> ProcessDesc:
    return {'pid': p['pid'], 'cmdline': p['cmdline'] or None, 'cwd': p['cwd'] or None}


class DomainChild(BaseChild):
    """A program run in a window by the daemon of a domain"""

    # Must be set before fork() is called
    domain: Domain
    domain_session: str = DEFAULT_SESSION
    command: PreparedCommand | None = None
    uid: str = ''
    window_id: int = 0
    state: State = State.not_started
    remote_pid: int | None = None
    process_info: ProcessInfo | None = None
    size: tuple[int, int, int, int] = 0, 0, 0, 0
    # When the daemon sent the state of the screen, on attaching
    state_sent_at: float = -STATE_PARSE_TIME
    # Whether there is a socket for the window in the child monitor
    is_monitored: bool = False
    # Whether the daemon has the window, even if its program has ended
    is_in_daemon: bool = False
    ended_while_disconnected: bool = False
    window_closed: bool = False
    close_requested: bool = False
    # The window is being closed, but its program is to be left running
    is_detaching: bool = False
    take_control_on_attach: bool = False
    # Run the program if the daemon does not have the window with our uid
    run_if_gone: bool = False
    # Whether the daemon can run the program again after it ended while disconnected
    can_run_again: bool = False
    # Whether the window shows why it is disconnected
    has_message: bool = False
    # For the daemon, until it is sent
    socket_fd: int = -1

    @classmethod
    def for_running_program(
        cls, domain: Domain, session: str, uid: str, argv: list[str], cwd: str, pid: int, take_control: bool, unmodified_argv: Sequence[str] = ()
    ) -> 'DomainChild':
        """The daemon already runs the program, it is attached to once the size of the window is known"""
        ans = cls(argv, cwd or '/', expand_cwd=False)
        ans.domain, ans.domain_session, ans.uid, ans.remote_pid = domain, session, uid, pid
        ans.command = PreparedCommand(exe='', argv=tuple(argv), env=(), cwd=ans.cwd, pass_fds=(), env_with_pid=None)
        ans.unmodified_argv = list(unmodified_argv or argv)
        ans.exit_callbacks = []
        ans.is_in_daemon, ans.take_control_on_attach = True, take_control
        domain.children.append(ans)
        return ans

    def attach_if_running(self, uid: str) -> None:
        """Attach to the window with uid, running the program only if the daemon no longer has that window. Must be called before fork()."""
        if not any(c.uid == uid and not c.is_detaching for c in self.domain.children):  # not used by another window here
            self.uid = uid
            self.is_in_daemon = self.run_if_gone = True

    def fork(self) -> int | None:
        if self.command is not None:
            return None
        # run-shell cannot be given the token, so the exit of the program is
        # reported when the window is closed, as when using a launch wrapper
        self.process_exit_token_fd = -1
        if self.pass_fds or self.remote_control_fd > -1:
            raise ValueError('Programs run in a domain cannot be given file descriptors by kitty')
        if self.stdin is not None:
            if not isinstance(self.stdin, bytes):
                raise ValueError('Programs run in a domain can only be given input that is complete')
            if len(self.stdin) > MAX_STDIN_SIZE:
                raise ValueError(f'Programs run in a domain cannot be given more than {MAX_STDIN_SIZE} bytes of input')
        self.exit_callbacks: list[Callable[[int, Exception | None], None]] = []
        self.command = self.prepare_command()
        self.domain.children.append(self)
        return None

    def __del__(self) -> None:
        if self.socket_fd > -1:
            os.close(self.socket_fd)
            self.socket_fd = -1

    # Life cycle {{{
    def create_socket(self) -> socket.socket:
        ours, theirs = socket.socketpair()
        ours.setblocking(False)
        self.socket_fd = theirs.detach()
        return ours

    def take_socket_fd(self) -> int:
        ans, self.socket_fd = self.socket_fd, -1
        return ans

    def add_to_monitor(self, monitor: ChildMonitor, window_id: int, screen: Screen) -> None:
        self.window_id = window_id
        if self.uid:
            return  # there is a socket for it only after attaching
        monitor.add_child(window_id, 0, self.create_socket().detach(), screen)
        self.is_monitored = True

    @property
    def window_size(self) -> WindowSize:
        lines, columns, width, height = self.size
        return {'lines': lines, 'columns': columns, 'width': width, 'height': height}

    def resize(self, monitor: ChildMonitor, window_id: int, size: tuple[int, int, int, int]) -> None:
        self.size = size
        if self.state is State.attached and not self.is_detaching:
            self.send_size()

    def send_size(self) -> None:
        # The state of the screen that is received after attaching is for a
        # screen of the size at that time. It might not have been parsed yet.
        send_state = monotonic() < self.state_sent_at + STATE_PARSE_TIME
        self.domain.request('resize', {'uid': self.uid, 'size': self.window_size, 'send_state': send_state})

    def mark_terminal_ready(self) -> None:
        if self.command is None or self.state is not State.not_started:
            return
        self.connect(self.take_control_on_attach or not self.uid)

    def connect(self, take_control: bool) -> None:
        if self.uid:
            self.attach(take_control)
        else:
            self.run_program(take_control)

    def run_program(self, take_control: bool) -> None:
        if self.command is None or self.window_closed:
            return
        if not self.is_monitored:
            window = get_boss().window_id_map.get(self.window_id)
            if window is None:
                return
            get_boss().child_monitor.add_child(self.window_id, 0, self.create_socket().detach(), window.screen)
            self.is_monitored = True
        self.state = State.starting
        opts = get_options()
        args = {
            'session': self.domain_session,
            'argv': self.command.argv,
            'unmodified_argv': self.unmodified_argv,
            'env': self.command.env,
            'cwd': self.command.cwd,
            'cwd_from': self.process_for_cwd(),
            'stdin': base64_encode(self.stdin, True).decode('ascii') if isinstance(self.stdin, bytes) else None,
            'size': self.window_size,
            'scrollback': opts.scrollback_lines,
            'close_on_child_death': opts.close_on_child_death,
            'terminal': terminal_info(),
            'take_control': take_control,
        }
        self.domain.request('new-window', args, partial(self.on_started, self.size), self.take_socket_fd())

    def process_for_cwd(self) -> ProcessForCwd | None:
        """The process whose working directory to use, as the daemon knows it exactly,
        while kitty is told about it only some time after it changes"""
        if self.command is None or self.command.cwd != self.cwd or not self.cwd_from or not self.cwd_from.is_from_process:
            return None
        w = self.cwd_from.window
        if w is None or not isinstance(w.child, DomainChild) or w.child.domain is not self.domain or not w.child.uid:
            return None
        return {'uid': w.child.uid, 'process': self.cwd_from.request_type.name}

    def on_started(self, size: tuple[int, int, int, int], result: Result, err: DomainError | None) -> None:
        if err is not None and err.code == CONTROLLED_ELSEWHERE:
            self.set_controlled_elsewhere()
            return
        self.stdin = None  # free memory
        if err is not None:
            self.finish(f'Failed to run the program in the domain {self.domain.address}: {err}')
            return
        self.uid, self.remote_pid = cast(str, result['uid']), cast(int, result['pid'])
        self.is_in_daemon = True
        exit_code = self.domain.early_exits.pop(self.uid, None)
        self.domain.early_exits.clear()
        if self.close_requested:
            self.close_program()
            self.domain.remove_child(self)
        elif exit_code is not None:
            self.state = State.attached
            self.on_exit(exit_code)
        elif not self.window_closed:
            self.on_attached(size)

    def on_attached(self, size: tuple[int, int, int, int]) -> None:
        self.state = State.attached
        get_boss().domains.on_layout_change()
        if self.size != size:
            self.send_size()
        if not self.is_monitored:
            self.on_io_ended()  # the daemon closed the socket already

    def on_exit(self, exit_code: int) -> None:
        # Negative if unknown, as when a program closes the terminal but keeps running
        self.is_in_daemon = False
        self.wait_status = max(0, exit_code) << 8
        self.call_exit_callbacks(self.wait_status)
        if not self.is_monitored:
            get_boss().on_child_death(self.window_id, True, self.wait_status)

    def call_exit_callbacks(self, wait_status: int, err: Exception | None = None) -> None:
        callbacks, self.exit_callbacks = self.exit_callbacks, []
        for callback in callbacks:
            callback(wait_status, err)

    def notify_on_exit(self, callback: Callable[[int, Exception | None], None]) -> None:
        self.exit_callbacks.append(callback)

    def on_io_ended(self) -> bool:
        # The daemon sends the exited and control-lost events before closing
        # the socket. They are on another connection and so can still arrive
        # after this, but always before the response to attaching again.
        self.is_monitored = False
        if self.ended_while_disconnected and self.wait_status is not None:
            self.finish(f'The program ended with exit code: {self.wait_status >> 8}')
            return True
        if self.wait_status is not None:
            return False
        if self.state is State.attached:
            self.attach()
        return True

    def on_control_lost(self) -> None:
        if self.state in (State.attached, State.attaching):
            self.set_controlled_elsewhere()

    def attach(self, take_control: bool = False) -> None:
        if self.window_closed:
            return
        self.state = State.attaching
        ours = self.create_socket()
        args = {'uid': self.uid, 'size': self.window_size, 'terminal': terminal_info(), 'reset': True, 'take_control': take_control}
        self.domain.request('attach', args, partial(self.on_attach_result, ours, self.size), self.take_socket_fd())

    def on_attach_result(self, ours: socket.socket, size: tuple[int, int, int, int], result: Result, err: DomainError | None) -> None:
        window = get_boss().window_id_map.get(self.window_id)
        if err is not None or window is None:
            ours.close()
            if err is None or window is None:
                return
            if err.code == NO_SUCH_WINDOW and self.run_if_gone:
                self.run_if_gone = self.is_in_daemon = self.has_message = False
                self.uid = ''
                self.run_program(take_control=False)
            elif err.code == NO_SUCH_WINDOW:
                self.is_in_daemon = False
                self.finish('The program that was running in this window is gone.')
            elif err.code == CONTROLLED_ELSEWHERE:
                self.set_controlled_elsewhere()
            else:
                self.state = State.reconnecting
                if not self.has_message:
                    self.show_message(f'Disconnected from the domain {self.domain.address}: {err}\nReconnecting, press Enter to try now.')
                self.domain.retry_later(self.reconnect)
            return
        self.has_message = self.run_if_gone = False
        self.remote_pid = cast(int, result['pid'])
        self.state_sent_at = monotonic()
        if env := cast(list[str], result.get('env') or ()):
            self.final_env = dict(x.partition('=')[::2] for x in env)
        get_boss().child_monitor.add_child(self.window_id, 0, ours.detach(), window.screen)
        self.is_monitored = True
        if (exit_code := result.get('exit_status')) is None:
            self.on_attached(size)
        else:
            self.ended_while_disconnected = True
            self.can_run_again = bool(result.get('can_run_again'))
            self.wait_status = max(0, cast(int, exit_code)) << 8
            self.call_exit_callbacks(self.wait_status)

    def run_again(self) -> None:
        if self.window_closed or not self.can_run_again:
            return
        self.can_run_again = self.ended_while_disconnected = False
        self.wait_status = self.process_info = None
        self.state = State.attaching
        ours = self.create_socket()
        args = {'uid': self.uid, 'size': self.window_size, 'terminal': terminal_info(), 'reset': True, 'take_control': False}
        self.domain.request('run-again', args, partial(self.on_run_again_result, ours, self.size), self.take_socket_fd())

    def on_run_again_result(self, ours: socket.socket, size: tuple[int, int, int, int], result: Result, err: DomainError | None) -> None:
        if err is None or err.code in (NO_SUCH_WINDOW, DISCONNECTED, CONTROLLED_ELSEWHERE):
            self.on_attach_result(ours, size, result, err)
        else:
            ours.close()
            self.can_run_again = True
            self.finish(f'Failed to run the program again: {err}')

    def reconnect(self) -> None:
        if self.state is State.reconnecting:
            self.attach()

    def set_controlled_elsewhere(self) -> None:
        if self.state is not State.controlled_elsewhere:
            self.state = State.controlled_elsewhere
            self.show_message('This window is now being used by another kitty.\nPress Enter to use it here.')

    def finish(self, reason: str) -> None:
        self.state = State.finished
        self.call_exit_callbacks(1 << 8, DomainError('failed', reason))
        what = 'Press R to run it again or Enter to close this window.' if self.can_run_again else 'Press Enter to close this window.'
        self.show_message(f'{reason}\n{what}')
        if self.window_closed:
            self.domain.remove_child(self)

    def show_message(self, text: str) -> None:
        # The contents of the screen are replaced on attaching again
        window = get_boss().window_id_map.get(self.window_id)
        if window is None:
            return
        self.has_message = True
        s = window.screen
        if not s.is_main_linebuf():
            s.cursor_position(s.lines, 1)
        s.apply_sgr('')
        for line in text.splitlines():
            s.linefeed()
            s.carriage_return()
            s.draw(''.join(x for x in line if x.isprintable()))
        window.refresh()

    @property
    def domain_address(self) -> str:
        return self.domain.address

    @property
    def uid_in_domain(self) -> str:
        return self.uid if self.is_in_daemon else ''

    @property
    def ssh_request_id(self) -> str:
        return self.uid

    @property
    def has_ended(self) -> bool:
        return self.state is State.finished

    @property
    def is_disconnected(self) -> bool:
        return not self.is_monitored

    def on_key_while_disconnected(self, ev: KeyEvent) -> None:
        if ev.action != GLFW_PRESS:
            return
        if self.state is State.finished and self.can_run_again and ord('r') in (ev.key, ev.alternate_key) and ev.mods in (0, GLFW_MOD_SHIFT):
            self.run_again()
            return
        if ev.key not in (GLFW_FKEY_ENTER, GLFW_FKEY_KP_ENTER):
            return
        if self.state is State.finished:
            get_boss().mark_window_for_close(self.window_id)
        elif self.state is State.controlled_elsewhere:
            self.domain.take_control(self.domain_session)
        elif self.state is State.reconnecting:
            self.domain.retry_now()

    def on_close_requested(self) -> None:
        if self.is_detaching:
            return
        self.close_requested = True
        self.close_program()

    def close_program(self) -> None:
        if self.is_in_daemon:
            self.is_in_daemon = False
            self.state = State.finished
            self.domain.request('kill', {'uid': self.uid}, ignore_result_of_kill)
            self.call_exit_callbacks(signal.SIGHUP)

    def on_window_destroyed(self) -> None:
        # Without on_close_requested() being called before, this detaches from the window
        self.call_exit_callbacks(1 << 8, DomainError('detached', 'The window was closed, but not its program'))
        self.window_closed = True
        if self.state is State.starting and self.close_requested:
            return  # the program has to be ended once it has started
        self.domain.remove_child(self)

    # }}}

    # Information about the program {{{
    @property
    def foreground(self) -> list[ProcessDesc]:
        return [as_process_desc(x) for x in (self.process_info or {}).get('foreground') or ()]

    @property
    def root(self) -> ProcessDesc | None:
        return None if self.process_info is None else as_process_desc(self.process_info['root'])

    def foreground_process(self, oldest: bool = False) -> ProcessDesc | None:
        # sorted by pid, see Child.get_pid_for_cwd()
        if f := self.foreground:
            return f[0 if oldest else -1]
        return self.root

    def cmdline_of_pid(self, pid: int) -> list[str]:
        for p in (self.root, *self.foreground, *self.background_processes):
            if p is not None and p['pid'] == pid and p['cmdline']:
                return list(p['cmdline'])
        return list(self.argv) if pid == self.remote_pid else []

    @property
    def root_pid(self) -> int | None:
        return self.remote_pid

    @property
    def pid_for_cwd(self) -> int | None:
        p = self.foreground_process()
        return self.remote_pid if p is None else p['pid']

    @property
    def cmdline(self) -> list[str]:
        p = self.root
        return list(self.argv if p is None or not p['cmdline'] else p['cmdline'])

    @property
    def current_cwd(self) -> str | None:
        return None if (p := self.root) is None else p['cwd']

    @property
    def environ(self) -> dict[str, str]:
        return self.final_env.copy()

    @property
    def foreground_processes(self) -> list[ProcessDesc]:
        return self.foreground

    @property
    def background_processes(self) -> list[ProcessDesc]:
        return [as_process_desc(x) for x in (self.process_info or {}).get('background') or ()]

    @property
    def foreground_cmdline(self) -> list[str]:
        p = self.foreground_process()
        return list(p['cmdline']) if p is not None and p['cmdline'] else self.cmdline

    @property
    def foreground_environ(self) -> dict[str, str]:
        return self.environ

    def get_foreground_cwd(self, oldest: bool = False) -> str | None:
        return None if (p := self.foreground_process(oldest)) is None else p['cwd']

    def get_foreground_exe(self, oldest: bool = False) -> str | None:
        p = self.foreground_process(oldest)
        return p['cmdline'][0] if p is not None and p['cmdline'] else None

    def get_memory_used_by_child(self) -> int:
        return -1

    # }}}

    def send_signal_for_key(self, key_num: bytes) -> bool:
        if self.state is not State.attached:
            return False
        # the daemon sends the key to the program if it does not cause a signal
        self.domain.request('signal-key', {'uid': self.uid, 'key': key_num[0]})
        return True

    def signal_foreground_process(self, *signals: int) -> None:
        if self.state is State.attached:
            self.domain.request('signal', {'uid': self.uid, 'signals': [signal.Signals(s).name for s in signals]})

    def reset_termios_state(self) -> None:
        if self.state is State.attached:
            self.domain.request('reset-termios', {'uid': self.uid})
