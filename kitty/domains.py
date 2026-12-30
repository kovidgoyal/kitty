#!/usr/bin/env python
# License: GPLv3 Copyright: 2026, Kovid Goyal <kovid at kovidgoyal.net>

# Windows whose programs are run by the daemon of a domain, see tools/cmd/domain
# for the daemon. Nothing here waits for the daemon.

import json
import os
import secrets
import signal
import socket
import subprocess
import tempfile
from collections.abc import Callable, Generator, Mapping, Sequence
from contextlib import contextmanager, nullcontext, suppress
from dataclasses import dataclass
from enum import Enum, auto
from functools import cached_property, partial
from gettext import gettext as _
from hashlib import sha256
from itertools import count
from typing import IO, TYPE_CHECKING, NamedTuple, TypedDict, cast
from uuid import uuid4

from .child import BaseChild, PreparedCommand, ProcessDesc
from .colors import parse_color_scheme_variants
from .config import atomic_save
from .constants import appname, cache_dir, clear_handled_signals, config_dir, kitten_exe, str_version, version
from .fast_data_types import (
    COLOR_LAYER_DOMAIN,
    GLFW_FKEY_ENTER,
    GLFW_FKEY_KP_ENTER,
    GLFW_MOD_SHIFT,
    GLFW_PRESS,
    ChildMonitor,
    Color,
    ColorProfile,
    CryptoError,
    EllipticCurveKey,
    KeyEvent,
    Screen,
    add_timer,
    base64_decode,
    base64_encode,
    close_connection_to_domain,
    get_boss,
    get_options,
    glfw_get_system_color_theme,
    is_modifier_key,
    monotonic,
    patch_color_profiles,
    peer_uid,
    remove_timer,
    send_message_to_domain,
    systemd_move_pid_into_new_scope,
)
from .options.utils import parse_domain_address
from .types import AsyncResponse, DataAccepted
from .utils import color_as_int, log_error

if TYPE_CHECKING:
    from .boss import RCResponse
    from .colors import ColorSchemeVariants
    from .domain_layout import Geometry
    from .tabs import TabManager
    from .window import Window

PROTOCOL_VERSION = 2  # must be the same as protocol_version in protocol.go
DEFAULT_GROUP = 'default'
# The optional escape code protocols supported by this kitty that the daemon has
# to know about, see TerminalInfo.Protocols in protocol.go
SUPPORTED_PROTOCOLS: tuple[str, ...] = ()
DOMAINS_CONF = 'domains.conf'
START_TIMEOUT = 20.0  # seconds, longer than that of the kitten that starts the daemon
MIN_RETRY_DELAY = 0.5
MAX_RETRY_DELAY = 30.0
MAX_STDIN_SIZE = 32 * 1024 * 1024  # must fit in a message, see max_message_size in protocol.go
LAYOUT_SAVE_DELAY = 0.25  # seconds
STATE_PARSE_TIME = 1.0  # seconds, an upper bound on how long parsing the state of the screen takes after attaching
MAX_STATE_TRANSFER_TIME = 30.0  # seconds, how much longer it is assumed to take at most from another computer
MAX_SCREEN_SIZE = 4096  # lines and columns, for read-only windows
MAX_READ_ONLY_CELLS = 4 * 1024 * 1024  # in all the read-only windows of a domain
MAX_UNANSWERED_REQUESTS = 4096
# For windows restricted by passwords that are not known here. No password matches it.
UNKNOWN_PASSWORDS: Mapping[str, Sequence[str]] = {'!': ()}
FEATURE_LAYOUTS = 'layouts'
FEATURE_READ_ONLY = 'read-only'
# The code of errors because another kitty took control, which is also told to us with an event
CONTROLLED_ELSEWHERE = 'controlled-elsewhere'
NO_SUCH_WINDOW = 'no-such-window'
# The error code used for all requests that were not answered
DISCONNECTED = 'disconnected'
# The same, when connecting again has to wait for the user, for example, to enter a password
NEEDS_USER = 'needs-user'
CONNECTION_ERRORS = DISCONNECTED, NEEDS_USER


class DomainError(Exception):
    def __init__(self, code: str, message: str) -> None:
        super().__init__(message)
        self.code = code


JSONValue = object
Result = Mapping[str, JSONValue]
Callback = Callable[[Result, DomainError | None], None]


class ProgramSettings(TypedDict, total=False):
    """The settings for programs from domains.conf and ssh.conf, see DomainProgramSettings in kittens/ssh"""

    shell_integration: str
    login_shell: str
    cwd: str
    env: list[dict[str, str | bool]]


class ErrorMessage(TypedDict):
    code: str
    message: str


class Message(TypedDict, total=False):
    id: int
    event: str
    error: ErrorMessage
    result: Result


class RemoteControlCommand(TypedDict):
    connection: int
    uid: str
    command: str


class RemoteControlInfo(TypedDict):
    private_key: str
    controlled_since: int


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
    protocols: list[str]
    harden_graphics_protocol: bool


class QueuedRequest(NamedTuple):
    data: bytes
    request_id: int


class DecryptionKey(NamedTuple):
    """For what a program encrypted with KITTY_PUBLIC_KEY"""

    key: EllipticCurveKey
    # In nanoseconds since the epoch. Anything encrypted earlier was for another
    # kitty, so it is not known here if that has already used it.
    not_before: int = 0


@dataclass
class RemoteControlPeer:
    """A connection from a program to the socket the daemon has for remote control"""

    peer_id: int
    window_id: int
    # How many commands are to be answered later
    num_pending: int = 0
    # Set while a command is being handled, to the later responses that were already received
    early_responses: list[str] | None = None


# These are negative so that they differ from the ids of the sockets of the child monitor
remote_control_peer_ids = count(-1, -1)
# Every character can need two in the message, see max_message_size in protocol.go
MAX_REMOTE_CONTROL_RESPONSE = 30 * 1024 * 1024


class DomainWindow(NamedTuple):
    """Which window of a domain to use, from a session file"""

    group: str = ''
    uid: str = ''


def ignore_result(result: Result, err: DomainError | None) -> None:
    if err is not None and err.code not in (*CONNECTION_ERRORS, CONTROLLED_ELSEWHERE):
        log_error(f'A request to the daemon of a domain failed with error: {err}')


def wait_status_from(exit_code: JSONValue) -> int:
    # Negative if unknown, as when a program closes the terminal but keeps running
    return (min(max(0, exit_code), 255) if isinstance(exit_code, int) else 0) << 8


def terminal_info(color_schemes: 'ColorSchemeVariants | None' = None) -> TerminalInfo:
    """What the daemon needs to answer queries while no kitty is attached"""
    from .terminfo import names, queryable_capability_values
    from .window import are_unverified_images_blocked, da1

    opts = get_options()
    cp = ColorProfile(opts)
    if color_schemes and (spec := color_schemes.get(glfw_get_system_color_theme())):
        patch_color_profiles(spec, None, (cp,), COLOR_LAYER_DOMAIN)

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
        'protocols': list(SUPPORTED_PROTOCOLS),
        'harden_graphics_protocol': are_unverified_images_blocked(opts),
    }


def address_of_domain(name_or_address: str) -> str:
    if (address := get_options().domains_conf.aliases.get(name_or_address)) is not None:
        return address
    return parse_domain_address(name_or_address)


def is_remote_domain(address: str) -> bool:
    """Whether the domain is on another computer or in a container, which is treated as if it were one"""
    return address.partition(':')[0] in ('ssh', 'podman', 'docker', 'distrobox', 'toolbox', 'k8s', 'incus', 'lxd', 'exec')


def is_remote_domain_name(name_or_address: str) -> bool:
    if not name_or_address:
        return False
    return is_remote_domain(get_options().domains_conf.aliases.get(name_or_address, name_or_address))


def is_remote_control_allowed_in(address: str) -> bool:
    """Whether the user allows all windows in the domain to control kitty. Must be checked for every command, so that changes
    of the configuration are effective immediately. Which of its names is used does not matter, as the programs are the same."""
    return get_options().domains_conf.block_for(address).allow_remote_control


# The domains on other computers in which programs were left running are
# remembered, as that cannot be found out without connecting to them. There is a file
# for each, so that several kitty instances can do this. They are used by remembered_domains() in list.go
def path_for_remembering(address: str) -> str:
    return os.path.join(cache_dir(), 'domains', sha256(address.encode()).hexdigest()[:16] + '.ssh')


def remember_domain(address: str) -> None:
    path = path_for_remembering(address)
    if not os.path.exists(path):
        os.makedirs(os.path.dirname(path), mode=0o700, exist_ok=True)
        atomic_save(json.dumps({'address': address}).encode(), path)


def forget_domain(address: str) -> None:
    with suppress(FileNotFoundError):
        os.unlink(path_for_remembering(address))


# The windows allowed to use remote control with launch --allow-remote-control are
# recorded on this computer, so that they still are when connecting to them again. What
# the daemon says cannot be relied upon for this, as any program running as the same
# user on its computer can change that. The daemon also chooses the uids, so they are
# never used without the address or as the name of a file. There is a file for each
# window, as several kitty instances can do this. When in doubt, the record is removed.
# Also used by remote_control_grants() in list.go
REMOTE_CONTROL_GRANT_SUFFIX = '.remote-control'


def path_for_remote_control_grant(address: str, uid: str) -> str:
    name = sha256(json.dumps([address, uid]).encode()).hexdigest()[:32]
    return os.path.join(cache_dir(), 'domains', name + REMOTE_CONTROL_GRANT_SUFFIX)


class RemoteControlGrant(NamedTuple):
    address: str
    uid: str
    # What is allowed with each password, everything is allowed without one if there are none
    passwords: dict[str, Sequence[str]]


def parse_remote_control_grant(raw: bytes) -> RemoteControlGrant:
    match json.loads(raw):
        case {'address': str(address), 'uid': str(uid), 'passwords': dict(passwords)}:
            pass
        case _:
            raise ValueError('the format is not correct')
    parsed: dict[str, Sequence[str]] = {}
    for pw, items in passwords.items():
        # ignoring only a part of it could allow more than was intended
        if not isinstance(items, list) or not all(isinstance(x, str) for x in items):
            raise ValueError('what the passwords allow is not correct')
        parsed[pw] = tuple(items)
    return RemoteControlGrant(address, uid, parsed)


def read_remote_control_grant(path: str) -> RemoteControlGrant | None:
    try:
        with open(path, 'rb') as f:
            return parse_remote_control_grant(f.read())
    except FileNotFoundError:
        pass
    except (OSError, ValueError) as err:
        log_error(f'Ignoring the unreadable file {path} with error: {err}')
    return None


def remote_control_grant_for(address: str, uid: str) -> RemoteControlGrant | None:
    ans = read_remote_control_grant(path_for_remote_control_grant(address, uid))
    return None if ans is None or (ans.address, ans.uid) != (address, uid) else ans


def grant_remote_control(address: str, uid: str, passwords: Mapping[str, Sequence[str]] | None = None) -> bool:
    """The passwords are not encrypted, just as in kitty.conf and session files. Only the user can read the file."""
    grant = RemoteControlGrant(address, uid, {pw: tuple(items) for pw, items in (passwords or {}).items()})
    if remote_control_grant_for(address, uid) == grant:
        return True
    path = path_for_remote_control_grant(address, uid)
    try:
        os.makedirs(os.path.dirname(path), mode=0o700, exist_ok=True)
        atomic_save(json.dumps(grant._asdict()).encode(), path)
    except OSError as err:
        log_error(f'Failed to record that a window in the domain {address} can use remote control with error: {err}')
        revoke_remote_control(address, uid)  # an older record could allow more
        return False
    return True


def revoke_remote_control(address: str, uid: str) -> None:
    try:
        os.unlink(path_for_remote_control_grant(address, uid))
    except FileNotFoundError:
        pass
    except OSError as err:
        log_error(f'Failed to remove the record that a window in the domain {address} can use remote control with error: {err}')


def windows_granted_remote_control(address: str) -> set[str]:
    """The uids of the windows in the domain that are recorded"""
    base = os.path.join(cache_dir(), 'domains')
    try:
        names = os.listdir(base)
    except FileNotFoundError:
        return set()
    grants = (read_remote_control_grant(os.path.join(base, x)) for x in names if x.endswith(REMOTE_CONTROL_GRANT_SUFFIX))
    return {g.uid for g in grants if g is not None and g.address == address}


def names_of_domain(address: str) -> tuple[str, ...]:
    return get_options().domains_conf.names_of(address)


def display_name_of_domain(address: str) -> str:
    names = names_of_domain(address)
    return names[0] if names else address


class Connection:
    """One attempt to connect to the daemon of a domain and, if it succeeds, the resulting connection.
    A subclass provides the transport, reporting to the domain with on_connection_opened() and
    on_attempt_failed(). Responses and events are given to Domain.on_message() and the loss of
    the connection to Domain.disconnect()."""

    # The id of the socket, if the transport has one
    peer_id = 0
    # For the window in which the user logs in
    prompt_fd = -1
    # Whether problems copying files have been shown
    has_shown_problems = False
    # On the computer the daemon runs on, known once it has answered
    daemon_pid = 0

    def __init__(self, domain: 'Domain') -> None:
        # Whether messages can be sent
        self.is_open = False
        # Whether the daemon has answered
        self.is_established = False
        # Whether the attempt cannot ask the user anything, which is only ever
        # needed to connect to another computer
        self.is_automatic = domain.is_remote and domain.is_automatic

    def start(self, domain: 'Domain') -> None:
        raise NotImplementedError

    def send(self, data: bytes, fd: int = -1) -> None:
        """Takes ownership of fd"""
        raise NotImplementedError

    def close_prompt(self) -> None:
        if self.prompt_fd > -1:
            os.close(self.prompt_fd)
            self.prompt_fd = -1

    def close(self) -> None:
        self.close_prompt()
        self.is_open = False


class SocketConnection(Connection):
    """A socket that is handled by the talk thread of the child monitor"""

    def start_talking(self, domain: 'Domain', control_fd: int) -> None:
        """Takes ownership of control_fd, which is a socket connected to the daemon"""
        self.peer_id = get_boss().child_monitor.inject_peer(control_fd, True)
        if not self.peer_id:
            raise OSError('too many connections')
        domain.on_connection_opened(self)

    def send(self, data: bytes, fd: int = -1) -> None:
        # if this fails domain_connection_closed() will be called or has been queued
        send_message_to_domain(self.peer_id, data, fd)

    def fail_later(self, domain: 'Domain', reason: str) -> None:
        add_timer(partial(self.failed, domain, reason), 0, False)

    def failed(self, domain: 'Domain', reason: str, timer_id: int | None = None) -> None:
        domain.on_attempt_failed(self, reason)

    def close(self) -> None:
        super().close()
        if self.peer_id:
            close_connection_to_domain(self.peer_id)  # does nothing if it is already closed
            self.peer_id = 0


class LocalConnection(SocketConnection):
    """To a daemon on this computer, which is started if needed"""

    start_timer = 0
    is_abandoned = False

    def start(self, domain: 'Domain') -> None:
        cmd = [kitten_exe(), 'domain', 'serve', '--background', '--', domain.address]
        try:
            p = subprocess.Popen(cmd, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.PIPE, preexec_fn=clear_handled_signals)
        except OSError as err:
            self.fail_later(domain, f'Failed to run {cmd[0]} with error: {err}')
            return
        self.start_timer = add_timer(partial(self.failed, domain, 'Timed out waiting for the daemon to start'), START_TIMEOUT, False)
        get_boss().monitor_pid(p.pid, partial(self.on_started, domain, p))

    def on_started(self, domain: 'Domain', p: 'subprocess.Popen[bytes]', wait_status: int, err: Exception | None) -> None:
        p.returncode = os.waitstatus_to_exitcode(wait_status)  # it is already reaped
        if p.stdout is None or p.stderr is None:
            return
        with p.stdout, p.stderr:
            if self.is_abandoned:
                return  # timed out, for example
            self.remove_start_timer()
            output, errors = p.stdout.read(), p.stderr.read().decode('utf-8', 'replace').strip()
        if p.returncode != 0:
            self.failed(domain, errors.splitlines()[-1] if errors else 'The daemon failed to start')
            return
        try:
            r: StartResult = json.loads(output)
            self.connect_to_socket(domain, r)
        except (OSError, ValueError, KeyError) as e:
            self.failed(domain, f'Failed to connect to the daemon with error: {e}')

    def connect_to_socket(self, domain: 'Domain', r: StartResult) -> None:
        path = r['socket']
        if path.startswith('@'):
            path = '\0' + path[1:]
        with socket.socket(socket.AF_UNIX) as s:
            s.setblocking(False)  # connecting to a UNIX socket either succeeds or fails immediately
            s.connect(path)
            if (uid := peer_uid(s.fileno())) != os.geteuid():
                raise OSError(f'the daemon is run by another user, with uid: {uid}')
            self.start_talking(domain, s.detach())
        if r['started']:
            # so that it is not killed along with kitty
            with suppress(NotImplementedError, OSError):
                systemd_move_pid_into_new_scope(r['pid'], f'kitty-domain-{r["pid"]}.scope', f'kitty daemon for the domain: {domain.address}')

    def remove_start_timer(self) -> None:
        if self.start_timer:
            remove_timer(self.start_timer)
            self.start_timer = 0

    def close(self) -> None:
        self.is_abandoned = True
        self.remove_start_timer()
        super().close()


class ConnectorConnection(SocketConnection):
    """To a daemon on another computer or in a container, via a kitten that runs ssh, podman, etc."""

    connector: 'subprocess.Popen[bytes] | None' = None

    def start(self, domain: 'Domain') -> None:
        ours, theirs = socket.socketpair()
        prompt, theirs_for_prompt = socket.socketpair()
        with ours, theirs, prompt, theirs_for_prompt:
            cmd = [kitten_exe(), 'domain', 'connector', f'--control-fd={theirs.fileno()}', f'--prompt-fd={theirs_for_prompt.fileno()}']
            if not self.is_automatic:
                cmd.append('--interactive')
            cmd += [f'--domain-name={x}' for x in names_of_domain(domain.address)]
            cmd += ['--', domain.address]
            try:
                self.connector = p = subprocess.Popen(
                    cmd,
                    stdin=subprocess.DEVNULL,
                    stdout=subprocess.DEVNULL,
                    pass_fds=(theirs.fileno(), theirs_for_prompt.fileno()),
                    preexec_fn=clear_handled_signals,
                    start_new_session=True,  # so that it can send what is pending when kitty quits
                )
                # it exits when the connection and its prompt are closed
                get_boss().monitor_pid(p.pid, partial(self.on_connector_exit, p))
                ours.setblocking(False)
                prompt.setblocking(False)
                self.prompt_fd = prompt.detach()
                self.start_talking(domain, ours.detach())
            except OSError as err:
                self.fail_later(domain, f'Failed to run {cmd[0]} with error: {err}')

    def on_connector_exit(self, p: 'subprocess.Popen[bytes]', wait_status: int, err: Exception | None) -> None:
        # the end of the connection is noticed on its socket
        p.returncode = os.waitstatus_to_exitcode(wait_status)  # it is already reaped


class Domain:
    """The connection to the daemon of a domain, made when first needed"""

    def __init__(self, address: str, connection_type: 'Callable[[Domain], Connection] | None' = None) -> None:
        self.address = address
        # Whether the daemon runs on another computer
        self.is_remote = is_remote_domain(address)
        # How to connect to the daemon, tests use this to replace it
        self.connection_type = connection_type or (ConnectorConnection if self.is_remote else LocalConnection)
        # Whether the user did not ask for the current attempt to connect
        self.is_automatic = False
        # Identifies this kitty even if the daemon does not know yet that a previous connection is gone
        self.client_id = uuid4().hex
        self.login_window_id = 0
        # What is running in it, as far as is known, used only if it is on another computer
        self.program_uids: set[str] = set()
        # Those that ended since the list of programs was requested, which can still include them
        self.ended_uids: set[str] = set()
        # The programs of windows that were closed, to be ended once connected again
        self.uids_to_kill: set[str] = set()
        self.children: list[DomainChild] = []
        # What else needs the connection, even while it has no requests, such as when asking the user what to open
        self.users: set[object] = set()
        # The current attempt to connect, or the connection
        self.connection: Connection | None = None
        self.last_request_id = 0
        self.waiting: dict[int, Callback] = {}
        self.queue: list[QueuedRequest] = []
        # The file descriptors sent with requests, by the id of the request, see send()
        self.request_fds: dict[int, int] = {}
        self.retry_delay = MIN_RETRY_DELAY
        self.retry_timer = 0
        self.retry_callbacks: list[Callable[[], None]] = []
        # The exit codes of programs that ended before the response with their uid was received
        self.early_exits: dict[str, int] = {}
        self.features: frozenset[str] = frozenset()
        self.warned_about_old_version = False
        # The layouts the daemon has from this kitty, by group and id
        self.sent_layouts: dict[tuple[str, str], str] = {}
        # Those of the groups this kitty controls, see RemoteControlInfo in protocol.go
        self.encryption_keys: dict[str, DecryptionKey] = {}
        # The programs using remote control over a socket, by the id the daemon has for the connection
        self.remote_control_peers: dict[int, RemoteControlPeer] = {}

    @property
    def peer_id(self) -> int:
        return 0 if self.connection is None else self.connection.peer_id

    @property
    def is_connected(self) -> bool:
        return self.connection is not None and self.connection.is_established

    def request(self, cmd: str, args: Mapping[str, JSONValue], callback: Callback = ignore_result, fd: int = -1) -> None:
        """Takes ownership of fd, which is sent with the request. The callback is always called, later."""
        self.last_request_id += 1
        self.waiting[self.last_request_id] = callback
        if fd > -1:
            self.request_fds[self.last_request_id] = fd
        q = QueuedRequest(json.dumps({'id': self.last_request_id, 'cmd': cmd, 'args': args}).encode(), self.last_request_id)
        if self.is_connected:
            self.send(q)
        else:
            self.queue.append(q)
            self.connect()

    def send(self, q: QueuedRequest) -> None:
        # A socket that is sent with SCM_RIGHTS and that only exists in the
        # message carrying it can be emptied by macOS when other UNIX sockets
        # are closed at the same time, so that the daemon reads EOF from it. So
        # a copy is kept until the request is answered, by when the daemon, or
        # the connector to it, has received it.
        fd = self.request_fds.get(q.request_id, -1)
        if fd > -1:
            try:
                fd = os.dup(fd)
            except OSError:
                del self.request_fds[q.request_id]
        # if this fails domain_connection_closed() will be called or has been queued
        if (connection := self.connection) is not None:
            connection.send(q.data, fd)
        elif fd > -1:
            os.close(fd)

    def close_request_fd(self, request_id: int) -> None:
        if (fd := self.request_fds.pop(request_id, -1)) > -1:
            os.close(fd)

    # Connecting {{{
    def connect(self) -> None:
        if (current := self.connection) is not None:
            if current.is_established or self.is_automatic or not current.is_automatic:
                return
            # It fails if the user is needed, so it is replaced now that they want to connect
            self.abandon_attempt()
        self.connection = connection = self.connection_type(self)
        connection.start(self)

    def abandon_attempt(self) -> None:
        if self.connection is not None:
            self.connection.close()
            self.connection = None
        self.waiting = {k: v for k, v in self.waiting.items() if v != self.on_hello}

    def show_prompt(self) -> None:
        """Let the user log in"""
        if self.connection is None:
            return
        fd, self.connection.prompt_fd = self.connection.prompt_fd, -1
        if fd < 0:
            return
        boss = get_boss()
        candidates = [w for c in self.children if (w := boss.window_id_map.get(c.window_id)) is not None]
        window = boss.active_window
        if window not in candidates:
            window = (candidates or [boss.window_id_map.get(self.login_window_id) or window])[0]
        tab = None if window is None else window.tabref()
        if window is None or tab is None:
            os.close(fd)  # the connector then gives up
            return
        tab.add_domain_window(LoginChild(fd), f'Log in to {display_name_of_domain(self.address)}', overlay_for=window.id)

    def on_connection_opened(self, connection: 'Connection') -> None:
        """The transport can now send, the daemon has yet to answer"""
        if connection is not self.connection:
            connection.close()  # it was abandoned
            return
        connection.is_open = True
        self.last_request_id += 1
        self.waiting[self.last_request_id] = self.on_hello
        args = {
            'version': PROTOCOL_VERSION,
            'pid': os.getpid(),
            'inline_images': self.is_remote,
            'client_id': self.client_id,
            'acknowledges_exits': True,
        }
        connection.send(json.dumps({'id': self.last_request_id, 'cmd': 'hello', 'args': args}).encode())

    def on_attempt_failed(self, connection: 'Connection', reason: str) -> None:
        if connection is self.connection:  # it was not abandoned
            self.disconnect(reason)

    def on_hello(self, result: Result, err: DomainError | None) -> None:
        if err is not None:
            if err.code not in CONNECTION_ERRORS:
                self.disconnect(str(err))
            return
        if (connection := self.connection) is None:
            return
        connection.is_established = True
        connection.daemon_pid = cast(int, result.get('pid') or 0)
        self.features = frozenset(cast(list[str], result.get('features') or ()))
        self.retry_delay = MIN_RETRY_DELAY
        connection.close_prompt()
        if self.is_remote:
            self.warn_if_older(result)
            self.ended_uids.clear()
        # Another kitty can record windows that are created after the list is requested
        granted = windows_granted_remote_control(self.address)
        if self.is_remote or granted:
            self.request('list', {}, partial(self.on_list_of_programs, granted))
        if self.is_remote:
            for c in self.children:
                c.on_connected()
        queue, self.queue = self.queue, []
        for q in queue:
            self.send(q)
        uids, self.uids_to_kill = self.uids_to_kill, set()
        for uid in uids.difference(c.uid for c in self.children):  # unless it was opened again
            self.kill(uid)
        self.retry_now()  # windows waiting to connect again

    def warn_if_older(self, result: Result) -> None:
        theirs = tuple(cast(Sequence[int], result.get('kitty_version') or ()))
        if theirs and theirs < tuple(version) and not self.warned_about_old_version:
            self.warned_about_old_version = True
            get_boss().notification_manager.send_old_domain_notification(self.address, '.'.join(map(str, theirs)), str_version)

    # }}}

    def on_message(self, data: bytes) -> None:
        msg: Message = json.loads(data)
        if event := msg.get('event'):
            self.on_event(event, msg.get('result') or {})
            if len(self.waiting) > MAX_UNANSWERED_REQUESTS:
                # The daemon causes requests with events. One on another computer
                # must not be able to cause all memory to be used by not answering them.
                self.disconnect('The daemon does not respond to requests')
            return
        request_id = msg.get('id', 0)
        self.close_request_fd(request_id)
        if (callback := self.waiting.pop(request_id, None)) is not None:
            e = msg.get('error')
            callback(msg.get('result') or {}, None if e is None else DomainError(e['code'], e['message']))
        self.disconnect_if_unused()

    def notify_problems(self, title: str, messages: Sequence[str]) -> None:
        # they can be from another computer
        shown = [''.join(c for c in m[:300] if c.isprintable()) for m in messages[:5]]
        if len(messages) > len(shown):
            shown.append(f'and {len(messages) - len(shown)} more')
        for m in shown:
            log_error(f'{title}: {self.address}: {m}')
        get_boss().notification_manager.send_domain_problem_notification(title, self.address, '\n'.join(shown))

    def on_event(self, event: str, data: Result) -> None:
        if event == 'prompt':
            self.show_prompt()
            return
        if event == 'connect-failed':
            self.disconnect(cast(str, data['message']), NEEDS_USER if data.get('needs_user') else DISCONNECTED)
            return
        if event == 'copy-problems':
            # The connector sends them before anything from the daemon, which
            # must not be able to cause notifications
            c = self.connection
            if c is None or c.is_established or c.has_shown_problems:
                return
            if isinstance(messages := data.get('messages'), list):
                c.has_shown_problems = True
                self.notify_problems('Problems copying files to a domain', [str(x) for x in messages])
            return
        if event == 'remote-control':
            self.on_remote_control_command(cast(RemoteControlCommand, data))
            return
        if event == 'remote-control-closed':
            self.forget_remote_control_peer(cast(int, data['connection']))
            return
        if event == 'control-lost':
            self.sent_layouts.clear()
            for c in tuple(self.children):
                if c.domain_group == data.get('group'):
                    c.on_control_lost()
            return
        uid = cast(str, data.get('uid', ''))
        child = next((c for c in self.children if c.uid == uid), None) if uid else None
        if event == 'exited':
            exit_code = cast(int, data['exit_status'])
            # The program can end before the daemon notices that a window was
            # detached, in which case the exit must not be acknowledged, so
            # that the daemon remembers it for the next time it is attached to
            if child is not None:
                if not child.is_detaching:
                    child.on_exited_event(exit_code)
            elif any(c.state is State.starting for c in self.children):
                self.early_exits[uid] = exit_code
        elif event == 'process-info' and child is not None:
            child.process_info = cast(ProcessInfo, data)

    def disconnect(self, reason: str = 'The connection to the daemon was lost', code: str = DISCONNECTED) -> None:
        """Close the connection or the attempt to make it, or forget it if it is already closed"""
        if self.connection is not None:
            self.connection.close()
            self.connection = None
        self.forget_connection_state()
        self.queue = []
        request_fds, self.request_fds = self.request_fds, {}
        for fd in request_fds.values():
            os.close(fd)
        waiting, self.waiting = self.waiting, {}
        for callback in waiting.values():
            callback({}, DomainError(code, reason))

    def forget_connection_state(self) -> None:
        """What is only for the connection that was just closed"""
        self.sent_layouts.clear()
        for x in tuple(self.remote_control_peers):
            self.forget_remote_control_peer(x)

    def take_control(self, group: str) -> None:
        """Use the windows here that are used by another kitty"""
        for c in tuple(self.children):
            if c.domain_group == group:
                if c.state is State.controlled_elsewhere:
                    c.connect(take_control=True)
                elif c.is_viewer:
                    c.stop_viewing()

    def retry_when_asked(self, callback: Callable[[], None]) -> None:
        self.retry_callbacks.append(callback)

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
        with nullcontext() if timer_id is None else self.without_user():
            for c in callbacks:
                c()

    @contextmanager
    def without_user(self) -> Generator[None, None, None]:
        """Connecting in this context does not interrupt the user with prompts"""
        self.is_automatic = True
        try:
            yield
        finally:
            self.is_automatic = False

    def remove_child(self, child: 'DomainChild') -> None:
        with suppress(ValueError):
            self.children.remove(child)
        self.disconnect_if_unused()

    def disconnect_if_unused(self) -> None:
        # the daemon keeps running as long as it has clients
        if (c := self.connection) is not None and c.is_open and not self.children and not self.waiting and not self.users:
            self.connection = None
            self.forget_connection_state()
            c.close()

    def kill(self, uid: str) -> None:
        """End the program, unless it is being used by another kitty that took control while this one was disconnected"""
        if is_connected := self.is_connected:
            self.program_ended(uid)

        def on_result(result: Result, err: DomainError | None) -> None:
            if err is None or err.code == NO_SUCH_WINDOW:  # it can have ended just now
                if not is_connected:
                    self.program_ended(uid)
            elif err.code in (*CONNECTION_ERRORS, NEEDS_USER):
                self.program_started(uid)  # it is not known to have ended
                if self.children:
                    self.uids_to_kill.add(uid)  # connected again for the other windows
                    return
                log_error(f'Not connected to the domain {self.address}, so the program of the closed window keeps running in it: {err}')
            else:
                ignore_result(result, err)

        # the user is not to be asked for a password because of closing a window
        with self.without_user():
            self.request('kill', {'uid': uid, 'unless_controlled_elsewhere': True}, on_result)

    # Remote control {{{
    def on_control(self, group: str, result: Result) -> None:
        """Called with the response to whatever caused this kitty to control the group"""
        info = cast('RemoteControlInfo | None', result.get('remote_control'))
        self.encryption_keys.pop(group, None)
        if info is None:
            return
        try:
            self.encryption_keys[group] = DecryptionKey(EllipticCurveKey(private_key=base64_decode(info['private_key'])), info['controlled_since'])
        except (CryptoError, ValueError) as err:
            log_error(f'Ignoring the invalid key from the daemon of the domain {self.address}: {err}')

    def on_remote_control_command(self, data: RemoteControlCommand) -> None:
        connection = data['connection']
        boss = get_boss()
        child = next((c for c in self.children if c.uid == data['uid'] and c.state is State.attached), None)
        window = None if child is None else boss.window_id_map.get(child.window_id)
        if window is None:
            self.send_remote_control_message(connection, serialize_remote_control_response({'ok': False, 'error': 'The window was closed'}), handled=True)
            return
        peer = self.remote_control_peers.get(connection)
        if peer is None:
            peer = self.remote_control_peers[connection] = RemoteControlPeer(next(remote_control_peer_ids), window.id)
        peer.early_responses = []
        response: RCResponse
        try:
            response = boss._handle_remote_command(memoryview(data['command'].encode('utf-8', 'surrogatepass')), window, peer.peer_id)
        except Exception as err:
            log_error(f'Failed to handle a remote control command from the domain {self.address} with error: {err}')
            response = {'ok': False, 'error': str(err)}
        early_responses, peer.early_responses = peer.early_responses, None
        pending = isinstance(response, AsyncResponse) and not isinstance(response, DataAccepted)
        if pending:
            peer.num_pending += 1
        self.send_remote_control_message(connection, serialize_remote_control_response(response), handled=True, pending=pending)
        for x in early_responses:
            self.send_pending_remote_control_response(connection, peer, x)

    def send_pending_remote_control_response(self, connection: int, peer: RemoteControlPeer, data: str) -> None:
        if peer.early_responses is not None:
            peer.early_responses.append(data)
        elif peer.num_pending > 0:
            peer.num_pending -= 1
            self.send_remote_control_message(connection, data)

    def send_remote_control_message(self, connection: int, data: str, handled: bool = False, pending: bool = False) -> None:
        if self.is_connected:  # otherwise the daemon has already told the program
            self.request('remote-control-response', {'connection': connection, 'data': data, 'handled': handled, 'pending': pending})

    def forget_remote_control_peer(self, connection: int) -> None:
        from .remote_control import abort_active_streams_from

        if (peer := self.remote_control_peers.pop(connection, None)) is not None:
            abort_active_streams_from(peer_id=peer.peer_id, window_id=peer.window_id)

    def on_window_with_remote_control_destroyed(self, window_id: int) -> None:
        error = serialize_remote_control_response({'ok': False, 'error': 'The window was closed'})
        for connection, peer in tuple(self.remote_control_peers.items()):
            if peer.window_id == window_id:
                while peer.num_pending > 0 and peer.early_responses is None:
                    self.send_pending_remote_control_response(connection, peer, error)

    # }}}

    # Remembering the domain as long as there are programs in it {{{
    def on_list_of_programs(self, granted: set[str], result: Result, err: DomainError | None) -> None:
        if err is None:
            groups = cast(list[dict[str, list[dict[str, str]]]], result.get('groups') or [])
            uids = {w['uid'] for s in groups for w in s['windows']}
            for uid in granted - uids:
                revoke_remote_control(self.address, uid)
            self.program_uids = uids - self.ended_uids
            self.update_remembered()

    def program_started(self, uid: str) -> None:
        self.ended_uids.discard(uid)
        self.program_uids.add(uid)
        self.update_remembered()

    def program_ended(self, uid: str) -> None:
        self.ended_uids.add(uid)
        self.program_uids.discard(uid)
        revoke_remote_control(self.address, uid)
        self.update_remembered()

    def update_remembered(self) -> None:
        if self.is_remote:
            try:
                if self.program_uids:
                    remember_domain(self.address)
                else:
                    forget_domain(self.address)
            except OSError as err:
                log_error(f'Failed to remember the domain {self.address} with error: {err}')

    # }}}

    def send_layout(self, group: str, layout_id: str, layout: str, uids: list[str]) -> None:
        key = group, layout_id
        if not self.is_connected or FEATURE_LAYOUTS not in self.features or self.sent_layouts.get(key) == layout:
            return
        self.sent_layouts[key] = layout

        def on_response(result: Result, err: DomainError | None) -> None:
            if err is not None:
                self.sent_layouts.pop(key, None)
            ignore_result(result, err)

        self.request('set-layout', {'group': group, 'id': layout_id, 'layout': layout, 'uids': uids}, on_response)


def serialize_remote_control_response(response: 'RCResponse') -> str:
    from .remote_control import encode_response_for_peer

    if response is None or isinstance(response, AsyncResponse):
        return ''
    ans = encode_response_for_peer(response).decode()
    if len(ans) > MAX_REMOTE_CONTROL_RESPONSE:
        ans = encode_response_for_peer({'ok': False, 'error': f'The response is too large to be sent to a domain: {len(ans)} bytes'}).decode()
    return ans


def limited_screen_size(size: 'WindowSize | None', num_cells_in_use: int = 0) -> tuple[int, int] | None:
    """The lines and columns for a read-only window, None to use those that fit in it. A daemon
    on another computer must not be able to cause all memory to be used."""
    if size is None:
        return None
    lines, columns = (min(max(1, x), MAX_SCREEN_SIZE) for x in (size['lines'], size['columns']))
    return None if lines * columns + num_cells_in_use > MAX_READ_ONLY_CELLS else (lines, columns)


class Domains:
    def __init__(self) -> None:
        self.by_address: dict[str, Domain] = {}
        self.layout_timer = 0
        # From domains.conf, by address. Empty while being read and for domains without any.
        self.color_schemes: dict[str, ColorSchemeVariants] = {}
        # Identifies the latest reading of them, by address
        self.color_requests: dict[str, int] = {}
        # The settings for programs from domains.conf and ssh.conf, by address
        self.program_settings: dict[str, ProgramSettings] = {}
        self.program_settings_requests: dict[str, int] = {}
        # What to call once they have been read, by address
        self.awaiting_program_settings: dict[str, list[Callable[[ProgramSettings], None]]] = {}

    def with_program_settings(self, address: str, callback: Callable[['ProgramSettings'], None]) -> None:
        """Call callback with the settings, immediately if they are already known"""
        if (ans := self.program_settings.get(address)) is not None:
            callback(ans)
            return
        waiting = self.awaiting_program_settings.setdefault(address, [])
        waiting.append(callback)
        if len(waiting) == 1:
            self.read_program_settings(address)

    def read_program_settings(self, address: str) -> None:
        request = self.program_settings_requests[address] = self.program_settings_requests.get(address, 0) + 1

        def done(output: bytes | None) -> None:
            if request != self.program_settings_requests.get(address):
                return
            settings: ProgramSettings = {}
            if output is not None:
                try:
                    settings = json.loads(output)
                except ValueError as e:
                    log_error(f'Invalid settings for the domain {address}: {e}')
            self.program_settings[address] = settings
            for callback in self.awaiting_program_settings.pop(address, ()):
                callback(settings)

        self.read_domains_conf('settings', address, done)

    def colors_for(self, address: str) -> 'ColorSchemeVariants':
        """The colors of the domain, if they are not known yet they are applied to its windows later"""
        if (ans := self.color_schemes.get(address)) is None:
            ans = self.color_schemes[address] = {}
            self.read_colors(address)
        return ans

    def read_domains_conf(self, what: str, address: str, callback: Callable[[bytes | None], None]) -> None:
        """Call callback with the output of kitten domain what, which is None if that failed and empty settings if there is nothing to read"""
        files = [DOMAINS_CONF]
        is_ssh = what == 'settings' and address.startswith('ssh:')
        if is_ssh:
            files.append('ssh.conf')
        # must match LoadConfig() in tools/config. The options of ssh can have settings for the kitten.
        dirs = (config_dir, f'/etc/xdg/{appname}')
        if not (is_ssh and '--kitten' in address) and not any(os.path.exists(os.path.join(x, f)) for x in dirs for f in files):
            callback(b'{}')
            return
        cmd = [kitten_exe(), 'domain', what, *(f'--domain-name={x}' for x in names_of_domain(address)), '--', address]
        # Files rather than pipes, as these are only read after it exits, and it would
        # block if its output did not fit in a pipe
        out, errs = tempfile.TemporaryFile(), tempfile.TemporaryFile()
        try:
            p = subprocess.Popen(cmd, stdin=subprocess.DEVNULL, stdout=out, stderr=errs, preexec_fn=clear_handled_signals)
        except OSError as err:
            out.close()
            errs.close()
            log_error(f'Failed to run {cmd[0]} with error: {err}')
            callback(None)
            return
        get_boss().monitor_pid(p.pid, partial(self.on_domains_conf_read, what, address, callback, p, out, errs))

    def on_domains_conf_read(
        self,
        what: str,
        address: str,
        callback: Callable[[bytes | None], None],
        p: 'subprocess.Popen[bytes]',
        out: 'IO[bytes]',
        errs: 'IO[bytes]',
        wait_status: int,
        err: Exception | None,
    ) -> None:
        p.returncode = os.waitstatus_to_exitcode(wait_status)  # it is already reaped
        with out, errs:
            out.seek(0)
            errs.seek(0)
            output, errors = out.read(), errs.read().decode('utf-8', 'replace').strip()
        if errors:
            log_error(errors)
            if p.returncode != 0:
                self.get(address).notify_problems(f'Failed to read the {what} of a domain', errors.splitlines()[-1:])
        callback(output if p.returncode == 0 else None)

    def read_colors(self, address: str) -> None:
        # A kitten reads them, as it can load themes, which can need downloading them
        request = self.color_requests[address] = self.color_requests.get(address, 0) + 1

        def done(output: bytes | None) -> None:
            if output is None or request != self.color_requests.get(address):
                return
            try:
                colors = parse_color_scheme_variants(json.loads(output))
            except ValueError as e:
                log_error(f'Invalid colors for the domain {address}: {e}')
                return
            self.set_colors(address, colors)

        self.read_domains_conf('colors', address, done)

    def set_colors(self, address: str, colors: 'ColorSchemeVariants') -> None:
        if self.color_schemes.get(address) == colors:
            return
        self.color_schemes[address] = colors
        for w in get_boss().all_windows:
            if w.color_domain == address:
                w.apply_domain_colors()
        self.send_terminal_info(address)

    def send_terminal_info(self, address: str | None = None) -> None:
        """Tell the daemons of the windows that are attached what the terminal is like"""
        for domain in self.by_address.values():
            if address is None or domain.address == address:
                children = [c for c in domain.children if c.state is State.attached]
                if children:
                    t = terminal_info(self.color_schemes.get(domain.address))
                    for c in children:
                        domain.request('set-terminal', {'uid': c.uid, 'terminal': t})

    def get(self, address: str) -> Domain:
        ans = self.by_address.get(address)
        if ans is None:
            ans = self.by_address[address] = Domain(address)
        return ans

    @property
    def num_of_windows_awaiting_attach(self) -> int:
        "The number of windows that have no child in the child monitor, but get one on attaching"
        return sum(1 for d in self.by_address.values() for c in d.children if c.window_id and not c.is_monitored and not c.window_closed)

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
            d.disconnect()

    # Remote control {{{
    def decryption_key_for(self, window: 'Window | None') -> DecryptionKey:
        """For what is sent by the programs in the window"""
        if window is not None and isinstance(c := window.child, DomainChild) and (key := c.domain.encryption_keys.get(c.domain_group)) is not None:
            return key
        return DecryptionKey(get_boss().encryption_key)

    def allow_remote_control(self, window: 'Window | None') -> bool:
        """Whether all windows in the domain of the window can use remote control. The
        restrictions that were specified for the window itself are not removed by that."""
        if window is None or not isinstance(c := window.child, DomainChild) or c.is_viewer or window.remote_control_passwords:
            return False
        return is_remote_control_allowed_in(c.domain.address)

    def can_use_socket(self, window: 'Window') -> bool:
        """Whether the programs in the window could use the socket kitty listens on. The
        restrictions of the window apply only if they do not know about that socket."""
        c = window.child
        return isinstance(c, DomainChild) and not c.domain.is_remote and bool(get_boss().listening_on) and not window.remote_control_passwords

    def send_remote_control_response(self, peer_id: int, response: 'RCResponse') -> None:
        """Does nothing if the program is gone"""
        for d in self.by_address.values():
            for connection, peer in d.remote_control_peers.items():
                if peer.peer_id == peer_id:
                    d.send_pending_remote_control_response(connection, peer, serialize_remote_control_response(response))
                    return

    # }}}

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

    def detach(self, domain: Domain, group: str | None = None) -> None:
        """Close the windows of a group, or of all groups, leaving their programs running"""
        boss = get_boss()
        self.save_layouts()
        for c in tuple(domain.children):
            if group is None or c.domain_group == group:
                c.is_detaching = True
                w = boss.window_id_map.get(c.window_id)
                if w is not None and (tm := boss.os_window_map.get(w.os_window_id)) is not None:
                    # so that the saved layout is not replaced if the OS window is used for the domain again
                    tm.domain_layout_id = ''
                boss.mark_window_for_close(c.window_id)

    def save_layout_of(self, tm: 'TabManager', geometry: 'Geometry | None') -> None:
        from .domain_layout import MAX_LAYOUT_SIZE, os_window_layout, uids_in

        children = [w.child for tab in tm for w in tab if isinstance(w.child, DomainChild) and not w.child.is_detaching]
        # When another kitty controls a group, the arrangement of its windows there is what matters
        attached = {(c.domain, c.domain_group): None for c in children if c.state is State.attached}
        if not attached:
            return
        tm.domain_layout_id = tm.domain_layout_id or uuid4().hex
        tm.domain_layout_geometry = geometry or tm.domain_layout_geometry
        for domain, group in attached:

            def uid_of(w: 'Window', domain: Domain = domain, group: str = group) -> str:
                c = w.child
                if not isinstance(c, DomainChild) or c.domain is not domain or c.domain_group != group:
                    return ''
                return c.uid if c.is_in_daemon and not c.is_detaching else ''

            if (doc := os_window_layout(tm, uid_of, tm.domain_layout_geometry)) is not None:
                data = json.dumps(doc)
                if len(data) > MAX_LAYOUT_SIZE:
                    log_error(f'Not saving how the windows in the domain {domain.address} are arranged as it needs too much space: {len(data)} bytes')
                else:
                    domain.send_layout(group, tm.domain_layout_id, data, uids_in(doc))

    # }}}

    def on_config_reload(self) -> None:
        self.send_terminal_info()
        for address in tuple(self.color_schemes):
            self.read_colors(address)  # domains.conf can have changed
        self.program_settings.clear()  # as can ssh.conf
        for address in tuple(self.awaiting_program_settings):
            self.read_program_settings(address)


class State(Enum):
    not_started = auto()
    starting = auto()
    attached = auto()
    # As above, but another kitty controls the window
    viewing = auto()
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
    domain_group: str = DEFAULT_GROUP
    command: PreparedCommand | None = None
    uid: str = ''
    window_id: int = 0
    state: State = State.not_started
    remote_pid: int | None = None
    process_info: ProcessInfo | None = None
    size: tuple[int, int, int, int] = 0, 0, 0, 0
    attach_requested_at: float = 0
    # When the daemon sent the state of the screen, on attaching
    state_sent_at: float = -STATE_PARSE_TIME
    state_parse_time: float = STATE_PARSE_TIME
    # On another computer, the arguments that depend on it cannot be worked out here
    runs_default_shell: bool = False
    # Whether there is a socket for the window in the child monitor
    is_monitored: bool = False
    # Running the program waits for the settings from domains.conf
    is_awaiting_settings: bool = False
    # Whether the daemon has the window, even if its program has ended
    is_in_daemon: bool = False
    ended_while_disconnected: bool = False
    window_closed: bool = False
    close_requested: bool = False
    # The window is being closed, but its program is to be left running
    is_detaching: bool = False
    take_control_on_attach: bool = False
    has_attached: bool = False
    # Whether there is a record that the window can use remote control
    is_remote_control_recorded: bool = False
    # Whether it was created with passwords for remote control, by any kitty
    is_remote_control_restricted: bool = False
    # The number of cells in the screen, when it is read-only
    num_read_only_cells: int = 0
    # Received before the first attach was answered
    exit_while_attaching: int | None = None
    # Only show what the program does, without being able to use it
    is_viewer: bool = False
    # Whether the user is being asked about taking control
    is_asking: bool = False
    # Run the program if the daemon does not have the window with our uid
    run_if_gone: bool = False
    # Whether the daemon can run the program again after it ended while disconnected
    can_run_again: bool = False
    # Whether the window shows why it is disconnected
    has_message: bool = False
    # Why attaching failed because of the connection, until attaching succeeds
    connection_error: DomainError | None = None
    # For the daemon, until it is sent
    socket_fd: int = -1

    @cached_property
    def image_command_token(self) -> str:
        """The daemon puts it in the private commands it uses to restore images,
        the window rejects those without it, so that programs cannot use them"""
        return secrets.token_hex(16)

    @classmethod
    def for_running_program(
        cls,
        domain: Domain,
        group: str,
        uid: str,
        argv: list[str],
        cwd: str,
        pid: int,
        take_control: bool,
        unmodified_argv: Sequence[str] = (),
        read_only: bool = False,
    ) -> 'DomainChild':
        """The daemon already runs the program, it is attached to once the size of the window is known"""
        ans = cls(argv, cwd or '/', expand_cwd=False)
        ans.domain, ans.domain_group, ans.uid, ans.remote_pid = domain, group, uid, pid
        ans.command = PreparedCommand(exe='', argv=tuple(argv), env=(), cwd=ans.cwd, pass_fds=(), env_with_pid=None)
        ans.unmodified_argv = list(unmodified_argv or argv)
        ans.exit_callbacks = []
        ans.is_in_daemon, ans.take_control_on_attach, ans.is_viewer = True, take_control, read_only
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
        self.command = self.prepare_command_for_other_computer() if self.domain.is_remote else self.prepare_command()
        self.domain.children.append(self)
        return None

    def prepare_command_for_other_computer(self) -> PreparedCommand:
        """See RemoteArgs in protocol.go. The environment has only the changes to that of the daemon."""
        from .options.utils import DELETE_ENV_VAR

        env = self.env.copy()
        env['TERM'] = get_options().term
        env['COLORTERM'] = 'truecolor'
        if self.is_clone_launch:
            env['KITTY_IS_CLONE_LAUNCH'] = self.is_clone_launch
            self.is_clone_launch = '1'  # free memory
        if isinstance(self.startup_command_via_shell_integration, str) and self.startup_command_via_shell_integration:
            env['KITTY_SI_RUN_COMMAND_AT_STARTUP'] = self.startup_command_via_shell_integration
        self.final_env = {k: v for k, v in env.items() if v is not DELETE_ENV_VAR}
        argv = () if self.runs_default_shell else tuple(self.argv)
        self.unmodified_argv = list(argv)
        items = tuple(k if v is DELETE_ENV_VAR else f'{k}={v}' for k, v in env.items())
        return PreparedCommand(exe='', argv=argv, env=items, cwd=self.cwd, pass_fds=(), env_with_pid=None)

    def remote_args(self, settings: 'ProgramSettings') -> dict[str, JSONValue] | None:
        if not self.domain.is_remote:
            return None
        shell_integration = settings.get('shell_integration', '')
        startup = self.startup_command_via_shell_integration
        return {
            'shell_integration': shell_integration or ' '.join(get_options().shell_integration),
            'login_shell': settings.get('login_shell', ''),
            'default_cwd': settings.get('cwd', ''),
            'domain_env': settings.get('env', []),
            'hold': self.hold,
            'startup_command': [] if isinstance(startup, str) else list(startup),
        }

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
        # before anything from the daemon is parsed
        screen.set_image_command_token(self.image_command_token)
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
        send_state = monotonic() < self.state_sent_at + self.state_parse_time
        # resizing a window is not a reason to ask the user for a password
        with self.domain.without_user():
            self.domain.request('resize', {'uid': self.uid, 'size': self.window_size, 'send_state': send_state})

    def mark_terminal_ready(self) -> None:
        if self.command is None or self.state is not State.not_started:
            return
        if self.domain.is_remote and not self.domain.is_connected:
            self.show_message(f'Connecting to {display_name_of_domain(self.domain.address)}…')
        self.connect(not self.uid)

    def on_connected(self) -> None:
        # The program uses the screen from here on. On attaching the daemon resets the screen.
        if self.state is State.starting and self.has_message:
            self.has_message = False
            if (window := get_boss().window_id_map.get(self.window_id)) is not None:
                window.screen.reset()

    def connect(self, take_control: bool) -> None:
        if self.uid:
            self.attach(take_control)
        else:
            self.run_program(take_control)

    def run_program(self, take_control: bool) -> None:
        if self.command is None or self.window_closed or self.is_awaiting_settings:
            return
        if not self.domain.is_remote:  # domains.conf has settings for programs only in other domains
            self.start_program(take_control, {})
            return
        self.is_awaiting_settings = True
        get_boss().domains.with_program_settings(self.domain.address, partial(self.start_program, take_control))

    def start_program(self, take_control: bool, settings: 'ProgramSettings') -> None:
        self.is_awaiting_settings = False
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
            'group': self.domain_group,
            'argv': self.command.argv,
            'unmodified_argv': self.unmodified_argv,
            'env': self.command.env,
            'cwd': self.command.cwd,
            'cwd_from': self.process_for_cwd(),
            'stdin': base64_encode(self.stdin, True).decode('ascii') if isinstance(self.stdin, bytes) else None,
            'size': self.window_size,
            'scrollback': opts.scrollback_lines,
            'pager_history_size': opts.scrollback_pager_history_size,
            'close_on_child_death': opts.close_on_child_death,
            'terminal': terminal_info(get_boss().domains.colors_for(self.domain.address)),
            'take_control': take_control,
            'remote': self.remote_args(settings),
            'remote_control_restricted': (w := get_boss().window_id_map.get(self.window_id)) is not None and bool(w.remote_control_passwords),
            'image_command_token': self.image_command_token,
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
        self.domain.on_control(self.domain_group, result)
        self.domain.program_started(self.uid)
        exit_code = self.domain.early_exits.pop(self.uid, None)
        self.domain.early_exits.clear()
        if self.close_requested:
            self.close_program()
            self.domain.remove_child(self)
        elif exit_code is not None:
            self.state = State.attached
            self.acknowledge_exit(exit_code)
        elif not self.window_closed:
            self.on_attached(size, is_new=True)

    def update_remote_control(self, is_new: bool) -> None:
        """Remember whether the window can use remote control, or restore that, if it was not created by this kitty"""
        window = get_boss().window_id_map.get(self.window_id)
        if window is None:
            return
        address = self.domain.address
        if window.allow_remote_control:
            if self.is_remote_control_recorded and not is_new and remote_control_grant_for(address, self.uid) is None:
                # removed using kitten domain forget. The passwords are kept, as they are restrictions.
                window.allow_remote_control = self.is_remote_control_recorded = False
            else:
                self.is_remote_control_recorded = grant_remote_control(address, self.uid, window.remote_control_passwords)
        elif is_new:
            revoke_remote_control(address, self.uid)  # the daemon used the uid of an earlier window
        elif (grant := remote_control_grant_for(address, self.uid)) is not None and (grant.passwords or not self.is_remote_control_restricted):
            window.remote_control_passwords = grant.passwords or None
            window.allow_remote_control = self.is_remote_control_recorded = True
        elif self.is_remote_control_restricted and not window.remote_control_passwords:
            # The record was removed or is on another computer. Without this
            # Domains.allow_remote_control() and can_use_socket() would allow everything.
            window.remote_control_passwords = dict(UNKNOWN_PASSWORDS)

    def on_attached(self, size: tuple[int, int, int, int], is_new: bool = False) -> None:
        self.update_remote_control(is_new)
        self.state = State.attached
        self.has_attached = True
        get_boss().domains.on_layout_change()
        if get_boss().domains.color_schemes.get(self.domain.address):
            # they can have been read after the daemon was told about the terminal
            self.domain.request('set-terminal', {'uid': self.uid, 'terminal': terminal_info(get_boss().domains.colors_for(self.domain.address))})
        if self.size != size:
            self.send_size()
        if not self.is_monitored:
            self.on_io_ended()  # the daemon closed the socket already

    def on_exited_event(self, exit_code: int) -> None:
        if self.state is State.attaching and not self.has_attached:
            # this can be about an earlier attachment, the response to attaching tells
            self.exit_while_attaching = exit_code
        else:
            self.acknowledge_exit(exit_code)

    def acknowledge_exit(self, exit_code: int) -> None:
        # only now does the daemon forget how the program ended
        self.domain.request('acknowledge-exit', {'uid': self.uid})
        self.on_exit(exit_code)

    def on_exit(self, exit_code: int) -> None:
        self.is_in_daemon = False
        self.domain.program_ended(self.uid)
        self.wait_status = wait_status_from(exit_code)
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
        if self.state in (State.attached, State.viewing):
            with self.domain.without_user():
                self.attach()
        return True

    def on_control_lost(self) -> None:
        if FEATURE_READ_ONLY not in self.domain.features:
            if self.state in (State.attached, State.attaching):
                self.set_controlled_elsewhere()
        elif self.state is State.attached:
            self.set_is_viewer(True)
            self.state = State.viewing  # attaches again in on_io_ended()
            if not self.is_monitored:
                self.on_io_ended()
        # When attaching, the daemon has yet to answer, refusing it if it is not to take control

    def set_is_viewer(self, val: bool) -> None:
        if self.is_viewer is not val:
            self.is_viewer = val
            if (window := get_boss().window_id_map.get(self.window_id)) is not None:
                window.title_updated()

    def stop_viewing(self) -> None:
        """Attach again, taking control"""
        self.set_is_viewer(False)
        self.take_control_on_attach = True
        if self.state is State.viewing and self.is_monitored:
            # the socket has to be closed first, after which on_io_ended() attaches
            self.domain.request('detach', {'uid': self.uid})
        elif self.state is State.reconnecting:
            self.domain.retry_now()

    def attach(self, take_control: bool = False) -> None:
        if self.window_closed:
            return
        self.state = State.attaching
        take_control, self.take_control_on_attach = take_control or self.take_control_on_attach, False
        read_only = self.is_viewer
        ours = self.create_socket()
        args = {
            'uid': self.uid,
            'size': self.window_size,
            'terminal': terminal_info(get_boss().domains.colors_for(self.domain.address)),
            'reset': True,
            'take_control': take_control and not read_only,
            'read_only': read_only,
            'image_command_token': self.image_command_token,
        }
        self.attach_requested_at = monotonic()
        self.domain.request('attach', args, partial(self.on_attach_result, ours, self.size, read_only=read_only), self.take_socket_fd())

    def on_attach_result(self, ours: socket.socket, size: tuple[int, int, int, int], result: Result, err: DomainError | None, read_only: bool = False) -> None:
        if err is None and read_only and not self.is_viewer:
            # the user wants to take control since this was requested
            ours.close()
            self.attach()
            return
        exit_while_attaching, self.exit_while_attaching = self.exit_while_attaching, None
        window = get_boss().window_id_map.get(self.window_id)
        if err is not None or window is None:
            ours.close()
            if err is None or window is None:
                return
            if err.code == NO_SUCH_WINDOW and self.run_if_gone:
                if self.has_message:
                    window.screen.reset()
                self.run_if_gone = self.is_in_daemon = self.has_message = False
                revoke_remote_control(self.domain.address, self.uid)
                self.uid = ''
                self.run_program(take_control=False)
            elif err.code == NO_SUCH_WINDOW:
                self.is_in_daemon = False
                revoke_remote_control(self.domain.address, self.uid)
                self.finish('The program that was running in this window is gone.')
            elif err.code == CONTROLLED_ELSEWHERE:
                if FEATURE_READ_ONLY in self.domain.features:
                    self.set_is_viewer(True)
                    self.attach()
                else:
                    self.set_controlled_elsewhere()
            elif err.code == NEEDS_USER:
                self.connection_error = err
                self.state = State.reconnecting
                self.show_message(f'Not connected to the domain {self.domain.address}: {err}\nPress Enter to connect.')
                self.domain.retry_when_asked(self.reconnect)
            else:
                self.connection_error = err
                self.state = State.reconnecting
                if not self.has_message:
                    self.show_message(f'Disconnected from the domain {self.domain.address}: {err}\nReconnecting, press Enter to try now.')
                self.domain.retry_later(self.reconnect)
            return
        self.has_message = self.run_if_gone = False
        self.connection_error = None
        self.remote_pid = cast(int, result['pid'])
        self.is_remote_control_restricted = bool(result.get('remote_control_restricted'))
        if not read_only:
            self.domain.on_control(self.domain_group, result)
        self.state_sent_at = now = monotonic()
        self.state_parse_time = STATE_PARSE_TIME
        if self.domain.is_remote:
            # assumes at least 100 KB/s
            transfer_time = 4 * (now - self.attach_requested_at) + cast(int, result.get('state_size') or 0) / 1e5
            self.state_parse_time += min(transfer_time, MAX_STATE_TRANSFER_TIME)
        if env := cast(list[str], result.get('env') or ()):
            self.final_env = dict(x.partition('=')[::2] for x in env)
        # before the state of the screen, which is for this size, is parsed
        self.num_read_only_cells = 0
        fixed_size = None
        if read_only:
            fixed_size = limited_screen_size(cast(WindowSize | None, result.get('size')), sum(c.num_read_only_cells for c in self.domain.children))
            if fixed_size is not None:
                self.num_read_only_cells = fixed_size[0] * fixed_size[1]
        window.set_fixed_screen_size(fixed_size)
        get_boss().child_monitor.add_child(self.window_id, 0, ours.detach(), window.screen)
        self.is_monitored = self.has_attached = True
        if (exit_code := result.get('exit_status')) is None:
            if exit_while_attaching is not None:
                # it ended after being attached to
                self.state = State.attached
                self.acknowledge_exit(exit_while_attaching)
            elif read_only:
                self.state = State.viewing
                if not self.is_monitored:
                    self.on_io_ended()
            else:
                self.on_attached(size)
        else:
            self.ended_while_disconnected = True
            self.can_run_again = bool(result.get('can_run_again'))
            self.wait_status = wait_status_from(exit_code)
            self.call_exit_callbacks(self.wait_status)

    def run_again(self) -> None:
        if self.window_closed or not self.can_run_again:
            return
        self.can_run_again = self.ended_while_disconnected = False
        self.set_is_viewer(False)
        self.wait_status = self.process_info = None
        self.state = State.attaching
        ours = self.create_socket()
        terminal = terminal_info(get_boss().domains.colors_for(self.domain.address))
        args = {
            'uid': self.uid,
            'size': self.window_size,
            'terminal': terminal,
            'reset': True,
            'take_control': False,
            'image_command_token': self.image_command_token,
        }
        self.domain.request('run-again', args, partial(self.on_run_again_result, ours, self.size), self.take_socket_fd())

    def on_run_again_result(self, ours: socket.socket, size: tuple[int, int, int, int], result: Result, err: DomainError | None) -> None:
        if err is None or err.code in (NO_SUCH_WINDOW, *CONNECTION_ERRORS, CONTROLLED_ELSEWHERE):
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
        if self.is_viewer and (window := get_boss().window_id_map.get(self.window_id)) is not None:
            window.title_updated()  # it is no longer read-only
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
    def remote_domain(self) -> str:
        return self.domain.address if self.domain.is_remote else ''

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
    def is_read_only(self) -> bool:
        return self.is_viewer and self.state is not State.finished

    def on_key_while_read_only(self, ev: KeyEvent) -> None:
        # Not taking control immediately, as someone could be typing without
        # having noticed that the window is read-only
        if ev.action != GLFW_PRESS or is_modifier_key(ev.key) or self.is_asking:
            return
        boss = get_boss()
        if (window := boss.window_id_map.get(self.window_id)) is None:
            return
        self.is_asking = True

        def on_choice(choice: str) -> None:
            self.is_asking = False
            if choice == 't':
                self.domain.take_control(self.domain_group)

        msg = _('This window is read-only, as it is being used by another kitty.')
        msg += '\n' + _('If you take control, the windows there become read-only instead.')
        boss.choose(msg, on_choice, 't:Take control', 'k;green:Keep viewing', default='k', window=window, title=_('Take control?'))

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
            self.domain.take_control(self.domain_group)
        elif self.state is State.reconnecting:
            self.domain.retry_now()

    def on_close_requested(self) -> None:
        if self.is_detaching or self.is_read_only or self.state is State.controlled_elsewhere:
            return  # the program continues to be used by another kitty
        self.close_requested = True
        self.close_program()

    def close_program(self) -> None:
        if self.is_in_daemon:
            self.is_in_daemon = False
            self.state = State.finished
            revoke_remote_control(self.domain.address, self.uid)  # even if the program cannot be ended now
            self.domain.kill(self.uid)
            self.call_exit_callbacks(signal.SIGHUP)

    def on_window_destroyed(self) -> None:
        # Without on_close_requested() being called before, this detaches from the window
        self.call_exit_callbacks(1 << 8, DomainError('detached', 'The window was closed, but not its program'))
        self.window_closed = True
        self.domain.on_window_with_remote_control_destroyed(self.window_id)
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


class LoginChild(BaseChild):
    """The terminal of ssh, in which it asks for passwords and the like while connecting to a domain on another computer"""

    is_temporary = True

    def __init__(self, fd: int) -> None:
        super().__init__(['ssh'], '/', expand_cwd=False)
        self.fd = fd
        self.unmodified_argv = ['ssh']

    def __del__(self) -> None:
        if self.fd > -1:
            os.close(self.fd)
            self.fd = -1

    def fork(self) -> int | None:
        return None

    def add_to_monitor(self, monitor: ChildMonitor, window_id: int, screen: Screen) -> None:
        fd, self.fd = self.fd, -1
        monitor.add_child(window_id, 0, fd, screen)

    def resize(self, monitor: ChildMonitor, window_id: int, size: tuple[int, int, int, int]) -> None:
        pass

    def mark_terminal_ready(self) -> None:
        pass

    def notify_on_exit(self, callback: Callable[[int, Exception | None], None]) -> None:
        pass

    def signal_foreground_process(self, *signals: int) -> None:
        pass

    def cmdline_of_pid(self, pid: int) -> list[str]:
        return []

    @property
    def root_pid(self) -> int | None:
        return None

    @property
    def pid_for_cwd(self) -> int | None:
        return None

    @property
    def cmdline(self) -> list[str]:
        return list(self.argv)

    @property
    def current_cwd(self) -> str | None:
        return None

    @property
    def environ(self) -> dict[str, str]:
        return {}

    @property
    def foreground_processes(self) -> list[ProcessDesc]:
        return []

    @property
    def background_processes(self) -> list[ProcessDesc]:
        return []

    @property
    def foreground_cmdline(self) -> list[str]:
        return list(self.argv)

    @property
    def foreground_environ(self) -> dict[str, str]:
        return {}

    def get_foreground_cwd(self, oldest: bool = False) -> str | None:
        return None

    def get_foreground_exe(self, oldest: bool = False) -> str | None:
        return None

    def send_signal_for_key(self, key_num: bytes) -> bool:
        return False  # the key is sent to the terminal of ssh, which generates the signal

    def reset_termios_state(self) -> None:
        pass

    def get_memory_used_by_child(self) -> int:
        return -1
