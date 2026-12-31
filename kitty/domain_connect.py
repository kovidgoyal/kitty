#!/usr/bin/env python
# License: GPLv3 Copyright: 2026, Kovid Goyal <kovid at kovidgoyal.net>

# Connecting to the windows that are running in domains, creating windows for them in kitty

import json
import os
import secrets
import stat
import subprocess
import tempfile
from base64 import standard_b64encode
from collections.abc import Callable, Sequence
from functools import partial
from gettext import gettext as _
from typing import NamedTuple, NotRequired, TypedDict, cast

from .constants import appname, clear_handled_signals, config_dir, config_dir_files_ignored, config_dir_is_temporary, is_wayland, kitten_exe
from .domain_layout import GroupLayout, OSWindowLayout, TabLayout, WindowLayout, arrange_windows
from .domains import (
    DEFAULT_GROUP,
    FEATURE_LAYOUTS,
    FEATURE_READ_ONLY,
    NEEDS_USER,
    Domain,
    DomainChild,
    DomainError,
    DomainWindow,
    Result,
    address_of_domain,
    display_name_of_domain,
    is_remote_domain,
)
from .fast_data_types import add_timer, focus_os_window, get_boss, get_options, remove_timer
from .os_window_size import WindowSize, WindowSizes
from .session import Session
from .tabs import Tab, TabManager
from .typing_compat import BossType
from .utils import log_error
from .window import Window

ENTER_ADDRESS = 'enter-address'  # what is chosen to type in an address instead
MAX_WINDOWS_TO_OPEN = 256  # from another computer, which must not be able to cause all memory to be used


# These must match those in protocol.go and list.go
class WindowInfo(TypedDict):
    uid: str
    argv: list[str]
    unmodified_argv: NotRequired[list[str]]
    cwd: str
    pid: int
    title: str
    exit_status: NotRequired[int]


class SavedLayout(TypedDict):
    layout: str


class GroupInfo(TypedDict):
    name: str
    controlled_by: int
    is_ours: NotRequired[bool]  # whether this kitty controls it
    windows: list[WindowInfo]
    layouts: NotRequired[list[SavedLayout]]  # present only when asked for


class DomainInfo(TypedDict):
    address: str
    groups: list[GroupInfo]
    is_remembered: NotRequired[bool]  # on another computer and not connected to, so there are no groups


class Target(NamedTuple):
    address: str
    group: str | None = None  # None means whichever there is


def printable(x: str) -> str:
    return ''.join(c for c in x if c.isprintable())


def display_name_of_group(address: str, group: str) -> str:
    ans = display_name_of_domain(address)
    return ans if group == DEFAULT_GROUP else f'{ans} {group}'


def is_controlled_here(address: str, s: GroupInfo) -> bool:
    # the pids of other computers have no meaning here
    return s.get('is_ours', False) or (not is_remote_domain(address) and s['controlled_by'] == os.getpid())


def is_available(address: str, s: GroupInfo) -> bool:
    return s['controlled_by'] == 0 or is_controlled_here(address, s)


def open_uids(boss: BossType, address: str) -> frozenset[str]:
    return frozenset(c.uid for c in boss.domains.get(address).children if c.uid)


# Choosing what to connect to {{{
def describe_group(address: str, s: GroupInfo, uids_open_here: frozenset[str]) -> str:
    titles = [printable(w['title'] or ' '.join(w['argv'])) for w in s['windows']]
    summary = ', '.join(t if len(t) <= 30 else f'{t[:29]}…' for t in titles[:3])
    if len(titles) > 3:
        summary += ', …'
    num_open = sum(w['uid'] in uids_open_here for w in s['windows'])
    status = ''
    if num_open == len(titles):
        status = _('open in this kitty')
    elif not is_available(address, s):
        status = _('used by another kitty')
    count = _('one window') if len(titles) == 1 else _('{} windows').format(len(titles))
    return f'{printable(display_name_of_group(address, s["name"]))} — {count}: {summary}' + (f' [{status}]' if status else '')


def choose_target(
    boss: BossType,
    domains: Sequence[DomainInfo],
    callback: Callable[[Target], None],
    other_addresses: Sequence[str] = (),
    window: Window | None = None,
    on_cancel: Callable[[], None] = lambda: None,
    on_enter_address: Callable[[], None] | None = None,
) -> None:
    entries: list[tuple[Target | str | None, str]] = []
    for d in domains:
        uids = open_uids(boss, d['address'])
        entries.extend((Target(d['address'], s['name']), describe_group(d['address'], s, uids)) for s in d['groups'])
        if d.get('is_remembered'):
            entries.append((Target(d['address']), f'{printable(display_name_of_domain(d["address"]))} — ' + _('connect to see what is running')))
    in_use = {d['address'] for d in domains if d['groups'] or d.get('is_remembered')}
    for a in other_addresses:
        if a not in in_use:
            what = _('connect using {}').format(a.partition(':')[0]) if is_remote_domain(a) else _('nothing running, start a shell')
            entries.append((Target(a), f'{printable(display_name_of_domain(a))} — {what}'))
    if on_enter_address is not None:
        entries.append((ENTER_ADDRESS, _('Enter the address of another domain…')))

    def chosen(ans: Target | str | None) -> None:
        if isinstance(ans, Target):
            callback(ans)
        elif ans == ENTER_ADDRESS and on_enter_address is not None:
            on_enter_address()
        else:
            on_cancel()

    boss.choose_entry(_('Select the domain to connect to'), entries, chosen, window=window)


class Listing:
    """Get the domains that are running on this computer and the remembered ones on other computers"""

    # Whether some of the domains could be missing from the result of read()
    incomplete = False

    def __init__(self, with_layouts: bool = False) -> None:
        self.output = tempfile.TemporaryFile()
        cmd = [kitten_exe(), 'domain', 'ls', '--output-format=json']
        if with_layouts:
            cmd.append('--with-layouts')
        try:
            self.process = subprocess.Popen(cmd, stdin=subprocess.DEVNULL, stdout=self.output, preexec_fn=clear_handled_signals)
        except OSError:
            self.output.close()
            raise

    def read(self) -> tuple[list[DomainInfo], str]:
        """The domains and an error message, if any"""
        self.incomplete = self.process.returncode != 0
        with self.output:
            self.output.seek(0)
            try:
                # present even when some domains could not be listed
                return cast(list[DomainInfo], json.loads(self.output.read())), ''
            except ValueError:
                return [], f'Listing the running domains failed with exit code: {self.process.returncode}'

    def wait(self, timeout: float) -> tuple[list[DomainInfo], str]:
        try:
            self.process.wait(timeout)
        except subprocess.TimeoutExpired:
            self.process.kill()
            self.process.wait()
            self.output.close()
            self.incomplete = True
            return [], f'The running domains could not be listed in {timeout} seconds'
        return self.read()

    def when_finished(self, boss: BossType, callback: Callable[[list[DomainInfo], str], None], timeout: float = 0) -> None:
        """A non-zero timeout is how long to wait before giving up, as a daemon can be unresponsive"""
        timer = 0

        def give_up(timer_id: int | None) -> None:
            nonlocal timer
            timer = 0
            self.process.kill()

        def finished(wait_status: int, err: Exception | None) -> None:
            if timer:
                remove_timer(timer)
            self.process.returncode = os.waitstatus_to_exitcode(wait_status)  # it is already reaped
            callback(*self.read())

        boss.monitor_pid(self.process.pid, finished)
        if timeout:
            timer = add_timer(give_up, timeout, False)


def window_for_questions(window: Window | None) -> Window | None:
    """The window over which to ask something, None for the active one, which is also used if the window has been closed since"""
    # when the user closes a placeholder, there is nothing to ask any more
    return None if window is not None and window.destroyed and not window.is_connect_placeholder else window


def enter_address(boss: BossType, callback: Callable[[Target], None], window: Window | None = None, initial_value: str = '', problem: str = '') -> None:
    """Ask for the address of a domain, until it is valid or the user gives up"""

    def entered(text: str) -> None:
        # not split into a domain and a group, as addresses can contain spaces
        if not (text := text.strip()):
            return
        try:
            address = address_of_domain(text)
        except ValueError as err:
            enter_address(boss, callback, window, text, printable(str(err)))
        else:
            callback(Target(address))

    msg = _('Enter the address of the domain to connect to, for example: {}').format('ssh://user@host')
    if problem:
        msg = f'{problem}\n\n{msg}'
    boss.get_line(msg, entered, window=window_for_questions(window), initial_value=initial_value, window_title=_('Connect to a domain'))


def choose_domain(boss: BossType, take_control: bool, read_only: bool, window: Window | None = None) -> None:
    """Show all domains on this computer that have windows, the remembered ones and those with aliases. An address can also be entered."""

    def connect(target: Target) -> None:
        c = Connector(boss, target, take_control, read_only)
        c.window = window
        c.start()

    def listed(domains: list[DomainInfo], error: str) -> None:
        if error:
            boss.show_error(_('Failed to list domains'), error, window=window_for_questions(window))
            return
        others = tuple(dict.fromkeys((*get_options().domains_conf.aliases.values(), address_of_domain(''))))
        choose_target(boss, domains, connect, others, window=window_for_questions(window), on_enter_address=partial(enter_address, boss, connect, window))

    try:
        Listing().when_finished(boss, listed)
    except OSError as err:
        boss.show_error(_('Failed to list domains'), str(err), window=window_for_questions(window))


# }}}


def session_for_document(doc: OSWindowLayout) -> Session:
    """The properties of the OS window, without any tabs"""
    s = Session()
    # as in session files, the defaults are left out so that they can be changed with command line options
    if doc['wm_class'] != appname:
        s.os_window_class = doc['wm_class'] or None
    if doc['wm_name'] != appname:
        s.os_window_name = doc['wm_name'] or None
    if (g := doc.get('geometry')) is not None:
        s.os_window_size = WindowSizes(WindowSize(g['width'], 'px'), WindowSize(g['height'], 'px'))
        if 'x' in g and 'y' in g and not is_wayland():
            s.os_window_position = g['x'], g['y']
        if g['state'] != 'minimized':
            s.os_window_state = g['state']
    return s


class Connector:
    # Whether to start a new shell, leaving the windows that are running alone
    start_only = False
    # The directory for a shell started in a domain on this computer
    cwd = ''

    def __init__(self, boss: BossType, target: Target, take_control: bool = False, read_only: bool = False) -> None:
        self.boss = boss
        self.address, self.group_name = target
        # When neither is set, a group that is used by another kitty is only viewed
        self.take_control = take_control
        self.read_only = read_only
        # The window over which questions are asked, the active one if None
        self.window: Window | None = None
        self.add_os_window: Callable[[Session], int] = boss.add_os_window
        self.activation_token = ''

    @property
    def domain(self) -> Domain:
        return self.boss.domains.get(self.address)

    def failed(self, err: DomainError) -> None:
        if err.code == NEEDS_USER:
            return  # the user chose not to log in
        title = _('Failed to connect to the domain: {}').format(display_name_of_domain(self.address))
        self.boss.show_error(title, printable(str(err)), window=window_for_questions(self.window))

    def cancelled(self) -> None:
        """The user does not want to connect after all"""

    def start(self) -> None:
        self.domain.users.add(self)  # so that the user logs in only once, even when being asked something
        self.domain.login_window_id = 0 if self.window is None else self.window.id
        self.domain.request('list', {}, self.on_list)

    def end(self, action: Callable[[], object]) -> None:
        """Run action, after which the connection is needed only by the windows that are open"""
        try:
            action()
        finally:
            self.domain.users.discard(self)
            self.domain.disconnect_if_unused()

    def on_list(self, result: Result, err: DomainError | None) -> None:
        if err is not None:
            self.end(partial(self.failed, err))
            return
        groups = cast(list[GroupInfo], result.get('groups') or [])
        if self.start_only:
            self.group_name = self.group_name or DEFAULT_GROUP
        elif self.group_name is None:
            if len(groups) > 1:
                d: DomainInfo = {'address': self.address, 'groups': groups}
                choose_target(self.boss, [d], self.on_group_chosen, window=window_for_questions(self.window), on_cancel=partial(self.end, self.cancelled))
                return
            self.group_name = groups[0]['name'] if groups else DEFAULT_GROUP
        group = next((s for s in groups if s['name'] == self.group_name), None)
        if self.start_only:
            # a new program takes control of its group
            if group is None or self.take_control or is_available(self.address, group):
                self.end(partial(self.start_shell, self.group_name))
            else:
                self.confirm_taking_control(group)
        elif group is None:
            if self.read_only:
                self.end(partial(self.failed, DomainError('failed', _('Nothing is running there'))))
            else:
                self.end(partial(self.start_shell, self.group_name))
        # When it is our pid the windows were detached so recently that the daemon does not know it yet
        elif not self.read_only and (self.take_control or is_available(self.address, group)):
            self.take_control = self.take_control or group['controlled_by'] != 0
            self.get_layouts(group)
        elif FEATURE_READ_ONLY in self.domain.features:
            self.read_only = True
            self.get_layouts(group)
        elif self.read_only:
            reason = _('The daemon of the domain is from an older version of kitty that does not support read-only windows')
            self.end(partial(self.failed, DomainError('failed', reason)))
        else:
            self.confirm_taking_control(group)

    def on_group_chosen(self, target: Target) -> None:
        self.group_name = target.group
        self.start()  # things can have changed in the meantime

    def confirm_taking_control(self, group: GroupInfo) -> None:
        name = printable(display_name_of_group(self.address, group['name']))
        msg = _('{0} is being used by another kitty, with pid: {1}.').format(name, group['controlled_by'])
        if is_remote_domain(self.address):
            msg = _('{} is being used by another kitty.').format(name)
        if FEATURE_READ_ONLY in self.domain.features:
            msg += '\n' + _('Its windows there become read-only if you take control.')
        else:
            msg += '\n' + _('Its windows there can no longer be used if you take control.')

        def on_choice(choice: str) -> None:
            if choice == 't':
                self.take_control = True
                self.start()
            else:
                self.end(self.cancelled)

        w = window_for_questions(self.window)
        self.boss.choose(msg, on_choice, 't:Take control', 'c;red:Cancel', default='t', window=w, title=_('Take control?'))

    def get_layouts(self, group: GroupInfo) -> None:
        if FEATURE_LAYOUTS in self.domain.features:
            self.domain.request('get-layouts', {'group': group['name']}, partial(self.on_layouts, group))
        else:
            self.end(partial(self.open, group, ()))

    def on_layouts(self, group: GroupInfo, result: Result, err: DomainError | None) -> None:
        if err is not None:
            self.end(partial(self.failed, err))
            return
        self.end(partial(self.open, group, [x['layout'] for x in cast(list[SavedLayout], result.get('layouts') or [])]))

    # Creating windows {{{
    def new_os_window(self, doc: OSWindowLayout | None = None) -> TabManager:
        s = Session() if doc is None else session_for_document(doc)
        tm = self.boss.os_window_map[self.add_os_window(s)]
        # not set from the session for the first OS window when kitty starts
        tm.wm_class, tm.wm_name = s.os_window_class or tm.wm_class, s.os_window_name or tm.wm_name
        return tm

    def start_shell(self, group_name: str) -> int:
        """Returns the id of the OS window that was created"""
        self.boss.ensure_room_for_child()
        tm = self.new_os_window()
        cwd = None if is_remote_domain(self.address) else self.cwd or None
        tm.new_tab(empty_tab=True).new_window(domain=self.address, domain_window=DomainWindow(group_name), cwd=cwd)
        return tm.os_window_id

    def open(self, group: GroupInfo, documents: Sequence[str]) -> list[int]:
        """Returns the ids of the OS windows that were created, or of the one that was focused"""
        # Windows can have been opened since the list of windows was requested
        already_open = {c.uid: c for c in self.domain.children if c.uid}
        infos = {w['uid']: w for w in group['windows'] if w['uid'] not in already_open}
        if not self.read_only and (self.take_control or is_available(self.address, group)):
            self.domain.take_control(group['name'])
        if not infos:
            windows = [w for x in group['windows'] if (c := already_open.get(x['uid'])) and (w := self.boss.window_id_map.get(c.window_id))]
            if windows:

                def key(w: Window) -> tuple[float, bool]:
                    return w.last_focused_at, (tab := w.tabref()) is not None and tab.active_window is w

                w = max(windows, key=key)
                self.boss.set_active_window(w, switch_os_window_if_needed=True, activation_token=self.activation_token)
                return [w.os_window_id]
            return []

        max_num = self.boss.num_of_free_window_slots
        if self.domain.is_remote:
            max_num = min(max_num, MAX_WINDOWS_TO_OPEN)
        if (num_not_opened := len(infos) - max_num) > 0:
            infos = dict(tuple(infos.items())[:max_num])
            if not infos:
                log_error(f'Not opening any windows of the domain {self.address} as there are too many windows')
                return []

        def child_for(uid: str) -> DomainChild:
            info = infos[uid]
            return DomainChild.for_running_program(
                self.domain, group['name'], uid, info['argv'], info['cwd'], info['pid'], self.take_control, info.get('unmodified_argv') or (), self.read_only
            )

        def restore(func: Callable[[], object]) -> None:
            # A problem with one of the windows must not prevent access to the rest
            try:
                func()
            except Exception:
                import traceback

                log_error(f'Failed to restore some windows of the domain {self.address} with error:\n{traceback.format_exc()}')

        arrangement = arrange_windows(documents, tuple(infos))
        created: list[TabManager] = []
        for doc in arrangement.os_windows:
            created.append(tm := self.new_os_window(doc))
            restore(partial(restore_os_window, tm, doc, child_for))
        for c in tuple(self.domain.children):
            if c.uid in infos and not c.window_id:
                self.domain.remove_child(c)  # creating its window failed
        restored = open_uids(self.boss, self.address)
        for uid in infos:
            if uid not in restored:
                if not created:
                    created.append(self.new_os_window())
                window_group: GroupLayout = {'windows': [{'id': 1, 'uid': uid}]}
                restore(partial(restore_group, created[-1].new_tab(empty_tab=True), window_group, child_for))
        for tm in created:
            for tab in tuple(tm):
                if not tab.windows.has_tab_windows and len(tm) > 1:
                    tm.remove(tab)
            if tm.any_window is None:
                self.boss.mark_os_window_for_close(tm.os_window_id)
        if self.activation_token and is_wayland():
            focus_os_window(created[-1].os_window_id, True, self.activation_token)
        if num_not_opened > 0:
            msg = _('There are too many windows in the domain, {} of them were not opened. Connect to it again to open more.').format(num_not_opened)
            self.boss.show_error(_('Some windows were not opened'), msg)
        return [tm.os_window_id for tm in created]

    # }}}


ChildFor = Callable[[str], DomainChild]


def restore_window(window: Window, w: WindowLayout) -> None:
    from .types import OverlayType
    from .window import EdgeWidths

    window.serialized_id = w['id']
    if w.get('is_main_overlay'):
        window.overlay_type = OverlayType.main
    no_edges: dict[str, float | None] = dict.fromkeys(('left', 'top', 'right', 'bottom'))
    if 'padding' in w:
        window.padding = EdgeWidths(no_edges | w['padding'])
        window.update_effective_padding()
    if 'margin' in w:
        window.margin = EdgeWidths(no_edges | w['margin'])
    for k, v in w.get('vars', {}).items():
        window.set_user_var(k, v)


def restore_group(tab: Tab, g: GroupLayout, child_for: ChildFor, owner: Window | None = None) -> list[Window]:
    from .types import parse_dock_spec, parse_float_spec

    windows: list[Window] = []
    scope = g.get('scope')
    for w in g['windows']:
        if windows:
            window = tab.add_domain_window(child_for(w['uid']), w.get('title'), overlay_for=windows[0].id)
        else:
            window = tab.add_domain_window(
                child_for(w['uid']),
                w.get('title'),
                dock=parse_dock_spec(g['dock']) if 'dock' in g else None,
                floating=parse_float_spec(g['float']) if 'float' in g else None,
                dock_owner=tab.windows.group_for_window(owner) if scope == 'window' and owner is not None else None,
                os_window_dock=scope == 'os-window',
            )
        restore_window(window, w)
        windows.append(window)
    return windows


def restore_tab(tab: Tab, t: TabLayout, child_for: ChildFor) -> None:
    with tab.restoring_layout(t['layout'], t['enabled_layouts'], t['layout_state']):
        owner: Window | None = None
        by_id: dict[int, Window] = {}
        for g in t['groups']:
            windows = restore_group(tab, g, child_for, owner)
            if 'scope' not in g:
                owner = windows[0]
            by_id.update((w.serialized_id, w) for w in windows)
        if (w := by_id.get(t['active_window']) or owner) is not None:
            tab.windows.set_active_window_group_for(w)


def restore_os_window(tm: TabManager, doc: OSWindowLayout, child_for: ChildFor) -> None:
    tabs: list[Tab] = []
    for t in doc['tabs']:
        tabs.append(tab := tm.new_tab(empty_tab=True, title=t['name']))
        restore_tab(tab, t, child_for)
    tm.set_active_tab(active_tab := tabs[doc['active_tab']])
    focused = active_tab.active_window
    for g in doc['groups']:
        restore_group(active_tab, g, child_for)
    if focused is not None:
        active_tab.set_active_window(focused)


class ConnectRequest(NamedTuple):
    target: Target | None  # None means let the user choose
    take_control: bool
    read_only: bool

    def start(self, boss: BossType, window: Window | None = None) -> None:
        """Questions are asked over window, which defaults to the active one"""
        if self.target is None:
            choose_domain(boss, self.take_control, self.read_only, window)
        else:
            c = Connector(boss, self.target, self.take_control, self.read_only)
            c.window = window
            c.start()


def connect_request(names: Sequence[str], take_control: bool, read_only: bool) -> ConnectRequest:
    """Raises ValueError if the request is not valid"""
    if take_control and read_only:
        raise ValueError(_('--take-control and --read-only cannot be used together'))
    if len(names) > 2 or (names and names[0].startswith('-')):
        raise ValueError(_('Expected at most a domain and a group, not: {}').format(' '.join(names)))
    target = Target(address_of_domain(names[0]), names[1] if len(names) > 1 else None) if names else None
    return ConnectRequest(target, take_control, read_only)


def connect_domain(boss: BossType, args: Sequence[str]) -> None:
    names = [a for a in args if a not in ('--take-control', '--read-only')]
    try:
        r = connect_request(names, '--take-control' in args, '--read-only' in args)
    except ValueError as err:
        boss.show_error(_('Invalid connect_domain action'), str(err))
        return
    r.start(boss)


# Requests from kitten domain connect {{{
# These must match those in connect.go, which has a description of the protocol
CONNECT_REQUEST_PREFIX = '.domain-connect-'
CONNECT_TOKEN_TIMEOUT = 30.0  # seconds
MAX_CONNECT_REQUEST_SIZE = 64 * 1024
MAX_CONNECT_TOKENS = 8  # for a window, there is more than one only when several kittens are run in it at the same time


def remove_request_file(token: str, dir_fd: int | None = None) -> None:
    name = CONNECT_REQUEST_PREFIX + token
    try:
        os.unlink(name if dir_fd is not None else os.path.join(config_dir, name), dir_fd=dir_fd)
    except FileNotFoundError:
        pass
    except OSError as err:
        log_error(f'Failed to remove the request to connect to a domain: {name} with error: {err}')


def take_request_file(token: str) -> bytes:
    """Read and remove the request, raising OSError or ValueError if there is none that can be trusted"""
    dir_fd = os.open(config_dir, os.O_RDONLY | os.O_DIRECTORY | os.O_CLOEXEC)
    try:
        try:
            # must not block if it is a pipe or follow symlinks to something the program cannot write
            fd = os.open(CONNECT_REQUEST_PREFIX + token, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK | os.O_CLOEXEC, dir_fd=dir_fd)
        finally:
            remove_request_file(token, dir_fd)
        try:
            st = os.fstat(fd)
            if not stat.S_ISREG(st.st_mode) or st.st_uid != os.geteuid() or st.st_mode & (stat.S_IWGRP | stat.S_IWOTH):
                raise ValueError('it is not a regular file that only the current user can write to')
            with open(fd, 'rb', closefd=False) as f:
                ans = f.read(MAX_CONNECT_REQUEST_SIZE + 1)
            if len(ans) > MAX_CONNECT_REQUEST_SIZE:
                raise ValueError('it is too large')
            return ans
        finally:
            os.close(fd)
    finally:
        os.close(dir_fd)


def parse_request_file(raw: bytes) -> ConnectRequest:
    match json.loads(raw):
        case {'args': list(names), 'take_control': bool(take_control), 'read_only': bool(read_only)} if all(isinstance(x, str) for x in names):
            return connect_request(names, take_control, read_only)
    raise ValueError('The request to connect to a domain is malformed')


class ConnectHandshake:
    """
    Receive requests from kitten domain connect. There is no confirmation, so that a
    program can make a request has to mean that it can run arbitrary commands
    outside any sandbox it is in anyway. It is sent a random token and has to put
    the request in a file with the token in its name, in the kitty config directory. The
    escape codes themselves are not trusted, as they can be in any output, and neither
    are they a way to specify a path. As with edit-in-kitty, replies must not
    contain newlines.
    """

    def __init__(self) -> None:
        self.timers: dict[str, int] = {}  # by token, oldest first

    def reply(self, window: Window, kind: str, payload: str) -> None:
        window.write_to_child(f'\x1bP@kitty-domain-connect|{kind};{payload}\x1b\\')

    def done(self, window: Window, problem: str = '') -> None:
        self.reply(window, 'DONE', standard_b64encode(problem.encode('utf-8', 'replace')).decode('ascii'))

    def forget(self, token: str) -> None:
        """Also removes the file for the token, in case the kitten was killed"""
        if timer := self.timers.pop(token, 0):
            remove_timer(timer)
        remove_request_file(token)

    def close(self) -> None:
        for token in tuple(self.timers):
            self.forget(token)

    def on_timeout(self, token: str, timer_id: int | None) -> None:
        self.timers[token] = 0
        self.forget(token)

    def send_token(self, window: Window) -> None:
        if config_dir_is_temporary or config_dir_files_ignored():
            # kitty does not run code from it, or programs in a sandbox could write to it, so
            # that a file can be created in it proves nothing
            self.done(window, _('This kitty is not using a config directory, which is needed for this command. Use the connect_domain action instead.'))
            return
        # Not one that is pending, so that kittens do not interfere with each other
        # and the file of one that was killed is not in the way
        while len(self.timers) >= MAX_CONNECT_TOKENS:
            self.forget(next(iter(self.timers)))
        token = secrets.token_hex(16)
        self.timers[token] = add_timer(partial(self.on_timeout, token), CONNECT_TOKEN_TIMEOUT, False)
        self.reply(window, 'TOKEN', token)

    def handle(self, msg: str, window: Window) -> None:
        action, _sep, token = msg.partition(':')
        if action == 'hello':
            self.send_token(window)
            return
        if action != 'connect' or token not in self.timers:
            return
        try:
            request = parse_request_file(take_request_file(token))
        except FileNotFoundError:
            self.done(
                window,
                _(
                    'kitty did not find the request in its config directory. This command can be used only on the computer'
                    ' kitty is running on and with the same config directory. Use the connect_domain action in kitty.conf instead.'
                ),
            )
            return
        except (OSError, ValueError, RecursionError) as err:
            self.done(window, printable(str(err)) or _('The request is not valid'))
            return
        finally:
            self.forget(token)  # it can be used only once
        self.done(window)
        boss = get_boss()
        try:
            request.start(boss, window)
        except Exception as err:
            import traceback

            log_error(f'Failed to connect to a domain with error:\n{traceback.format_exc()}')
            boss.show_error(_('Failed to connect to a domain'), printable(str(err)), window=window)


# }}}
