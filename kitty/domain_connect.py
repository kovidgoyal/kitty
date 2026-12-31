#!/usr/bin/env python
# License: GPLv3 Copyright: 2026, Kovid Goyal <kovid at kovidgoyal.net>

# Connecting to the windows that are running in domains, creating windows for them in kitty

import json
import os
import subprocess
import tempfile
from collections.abc import Callable, Sequence
from functools import partial
from gettext import gettext as _
from typing import NamedTuple, NotRequired, TypedDict, cast

from .constants import appname, clear_handled_signals, is_wayland, kitten_exe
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
from .fast_data_types import add_timer, focus_os_window, get_options, remove_timer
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


def enter_address(boss: BossType, callback: Callable[[Target], None], initial_value: str = '', problem: str = '') -> None:
    """Ask for the address of a domain, until it is valid or the user gives up"""

    def entered(text: str) -> None:
        # not split into a domain and a group, as addresses can contain spaces
        if not (text := text.strip()):
            return
        try:
            address = address_of_domain(text)
        except ValueError as err:
            enter_address(boss, callback, text, printable(str(err)))
        else:
            callback(Target(address))

    msg = _('Enter the address of the domain to connect to, for example: {}').format('ssh://user@host')
    if problem:
        msg = f'{problem}\n\n{msg}'
    boss.get_line(msg, entered, initial_value=initial_value, window_title=_('Connect to a domain'))


def choose_domain(boss: BossType, take_control: bool, read_only: bool) -> None:
    """Show all domains on this computer that have windows, the remembered ones and those with aliases. An address can also be entered."""

    def connect(target: Target) -> None:
        Connector(boss, target, take_control, read_only).start()

    def listed(domains: list[DomainInfo], error: str) -> None:
        if error:
            boss.show_error(_('Failed to list domains'), error)
            return
        others = tuple(dict.fromkeys((*get_options().domains_conf.aliases.values(), address_of_domain(''))))
        choose_target(boss, domains, connect, others, on_enter_address=partial(enter_address, boss, connect))

    try:
        Listing().when_finished(boss, listed)
    except OSError as err:
        boss.show_error(_('Failed to list domains'), str(err))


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
        self.boss.show_error(_('Failed to connect to the domain: {}').format(display_name_of_domain(self.address)), printable(str(err)))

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
                choose_target(self.boss, [d], self.on_group_chosen, window=self.window, on_cancel=partial(self.end, self.cancelled))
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

        self.boss.choose(msg, on_choice, 't:Take control', 'c;red:Cancel', default='t', window=self.window, title=_('Take control?'))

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


def connect_domain(boss: BossType, args: Sequence[str]) -> None:
    take_control, read_only = '--take-control' in args, '--read-only' in args
    args = [a for a in args if a not in ('--take-control', '--read-only')]
    if take_control and read_only:
        boss.show_error(_('Invalid connect_domain action'), _('--take-control and --read-only cannot be used together'))
        return
    if len(args) > 2 or (args and args[0].startswith('-')):
        boss.show_error(_('Invalid connect_domain action'), _('Expected at most a domain and a group, not: {}').format(' '.join(args)))
        return
    if not args:
        choose_domain(boss, take_control, read_only)
        return
    try:
        address = address_of_domain(args[0])
    except ValueError as err:
        boss.show_error(_('Invalid connect_domain action'), str(err))
        return
    Connector(boss, Target(address, args[1] if len(args) > 1 else None), take_control, read_only).start()
