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
from typing import IO, NamedTuple, NotRequired, TypedDict, cast

from .constants import clear_handled_signals, is_wayland, kitten_exe
from .domain_layout import GroupLayout, OSWindowLayout, TabLayout, WindowLayout, arrange_windows
from .domains import DEFAULT_SESSION, FEATURE_LAYOUTS, Domain, DomainChild, DomainError, Result, address_of_domain, display_name_of_domain
from .fast_data_types import get_options
from .os_window_size import WindowSize, WindowSizes
from .session import Session
from .tabs import Tab, TabManager
from .typing_compat import BossType
from .utils import log_error
from .window import Window


# These must match those in protocol.go and list.go
class WindowInfo(TypedDict):
    uid: str
    argv: list[str]
    cwd: str
    pid: int
    title: str
    exit_status: NotRequired[int]


class SessionInfo(TypedDict):
    name: str
    controlled_by: int
    windows: list[WindowInfo]


class DomainInfo(TypedDict):
    address: str
    sessions: list[SessionInfo]


class SavedLayout(TypedDict):
    layout: str


class Target(NamedTuple):
    address: str
    session: str | None = None  # None means whichever there is


def printable(x: str) -> str:
    return ''.join(c for c in x if c.isprintable())


def display_name_of_session(address: str, session: str) -> str:
    ans = display_name_of_domain(address)
    return ans if session == DEFAULT_SESSION else f'{ans} {session}'


def open_uids(boss: BossType, address: str) -> frozenset[str]:
    return frozenset(c.uid for c in boss.domains.get(address).children if c.uid)


# Choosing what to connect to {{{
def describe_session(address: str, s: SessionInfo, uids_open_here: frozenset[str]) -> str:
    titles = [printable(w['title'] or ' '.join(w['argv'])) for w in s['windows']]
    summary = ', '.join(t if len(t) <= 30 else f'{t[:29]}…' for t in titles[:3])
    if len(titles) > 3:
        summary += ', …'
    num_open = sum(w['uid'] in uids_open_here for w in s['windows'])
    status = ''
    if num_open == len(titles):
        status = _('open in this kitty')
    elif s['controlled_by'] not in (0, os.getpid()):
        status = _('used by another kitty')
    count = _('one window') if len(titles) == 1 else _('{} windows').format(len(titles))
    return f'{printable(display_name_of_session(address, s["name"]))} — {count}: {summary}' + (f' [{status}]' if status else '')


def choose_target(boss: BossType, domains: Sequence[DomainInfo], callback: Callable[[Target], None], other_addresses: Sequence[str] = ()) -> None:
    entries: list[tuple[Target | str | None, str]] = []
    for d in domains:
        uids = open_uids(boss, d['address'])
        entries.extend((Target(d['address'], s['name']), describe_session(d['address'], s, uids)) for s in d['sessions'])
    in_use = {d['address'] for d in domains if d['sessions']}
    entries.extend((Target(a), f'{printable(display_name_of_domain(a))} — ' + _('nothing running, start a shell')) for a in other_addresses if a not in in_use)

    def chosen(ans: Target | str | None) -> None:
        if isinstance(ans, Target):
            callback(ans)

    boss.choose_entry(_('Select the domain to connect to'), entries, chosen)


def choose_domain(boss: BossType, take_control: bool) -> None:
    """Show all domains on this computer that have windows and those from kitty.conf"""
    output = tempfile.TemporaryFile()
    try:
        p = subprocess.Popen([kitten_exe(), 'domain', 'ls', '--output-format=json'], stdin=subprocess.DEVNULL, stdout=output, preexec_fn=clear_handled_signals)
    except OSError as err:
        output.close()
        boss.show_error(_('Failed to list domains'), str(err))
        return
    boss.monitor_pid(p.pid, partial(on_domains_listed, boss, p, output, take_control))


def on_domains_listed(boss: BossType, p: 'subprocess.Popen[bytes]', output: IO[bytes], take_control: bool, wait_status: int, err: Exception | None) -> None:
    p.returncode = os.waitstatus_to_exitcode(wait_status)  # it is already reaped
    with output:
        output.seek(0)
        try:
            # present even when some domains could not be listed
            domains = cast(list[DomainInfo], json.loads(output.read()))
        except ValueError:
            boss.show_error(_('Failed to list domains'), _('Listing domains failed with exit code: {}').format(p.returncode))
            return
    others = tuple(dict.fromkeys((*get_options().domain.values(), address_of_domain(''))))
    choose_target(boss, domains, lambda t: Connector(boss, t, take_control).start(), others)


# }}}


class Connector:
    def __init__(self, boss: BossType, target: Target, take_control: bool = False) -> None:
        self.boss = boss
        self.address, self.session_name = target
        self.take_control = take_control

    @property
    def domain(self) -> Domain:
        return self.boss.domains.get(self.address)

    def failed(self, err: DomainError) -> None:
        self.boss.show_error(_('Failed to connect to the domain: {}').format(display_name_of_domain(self.address)), str(err))

    def start(self) -> None:
        self.domain.request('list', {}, self.on_list)

    def on_list(self, result: Result, err: DomainError | None) -> None:
        if err is not None:
            self.failed(err)
            return
        sessions = cast(list[SessionInfo], result.get('sessions') or [])
        if self.session_name is None:
            if len(sessions) > 1:
                choose_target(self.boss, [{'address': self.address, 'sessions': sessions}], self.on_session_chosen)
                return
            self.session_name = sessions[0]['name'] if sessions else DEFAULT_SESSION
        session = next((s for s in sessions if s['name'] == self.session_name), None)
        if session is None:
            self.start_shell(self.session_name)
        # When it is our pid the windows were detached so recently that the daemon does not know it yet
        elif session['controlled_by'] in (0, os.getpid()) or self.take_control:
            self.take_control = self.take_control or session['controlled_by'] != 0
            self.get_layouts(session)
        else:
            self.confirm_taking_control(session)

    def on_session_chosen(self, target: Target) -> None:
        self.session_name = target.session
        self.start()  # things can have changed in the meantime

    def confirm_taking_control(self, session: SessionInfo) -> None:
        msg = _('{0} is being used by another kitty, with pid: {1}.\nIts windows there can no longer be used if you take control.').format(
            printable(display_name_of_session(self.address, session['name'])), session['controlled_by']
        )

        def on_choice(choice: str) -> None:
            if choice == 't':
                self.take_control = True
                self.start()

        self.boss.choose(msg, on_choice, 't:Take control', 'c;red:Cancel', default='t', title=_('Take control?'))

    def get_layouts(self, session: SessionInfo) -> None:
        if FEATURE_LAYOUTS in self.domain.features:
            self.domain.request('get-layouts', {'session': session['name']}, partial(self.on_layouts, session))
        else:
            self.open(session, ())

    def on_layouts(self, session: SessionInfo, result: Result, err: DomainError | None) -> None:
        if err is not None:
            self.failed(err)
            return
        self.open(session, [x['layout'] for x in cast(list[SavedLayout], result.get('layouts') or [])])

    # Creating windows {{{
    def new_os_window(self, doc: OSWindowLayout | None = None) -> TabManager:
        s = Session()
        if doc is not None:
            s.os_window_class, s.os_window_name = doc['wm_class'] or None, doc['wm_name'] or None
            if (g := doc.get('geometry')) is not None:
                s.os_window_size = WindowSizes(WindowSize(g['width'], 'px'), WindowSize(g['height'], 'px'))
                if 'x' in g and 'y' in g and not is_wayland():
                    s.os_window_position = g['x'], g['y']
                if g['state'] != 'minimized':
                    s.os_window_state = g['state']
        return self.boss.os_window_map[self.boss.add_os_window(s)]

    def start_shell(self, session_name: str) -> None:
        tab = self.new_os_window().new_tab(empty_tab=True)
        tab.new_window(domain=self.address, domain_session=session_name)

    def open(self, session: SessionInfo, documents: Sequence[str]) -> None:
        # Windows can have been opened since the list of windows was requested
        already_open = {c.uid: c for c in self.domain.children if c.uid}
        infos = {w['uid']: w for w in session['windows'] if w['uid'] not in already_open}
        if self.take_control:
            self.domain.take_control(session['name'])
        if not infos:
            windows = [w for x in session['windows'] if (c := already_open.get(x['uid'])) and (w := self.boss.window_id_map.get(c.window_id))]
            if windows:

                def key(w: Window) -> tuple[float, bool]:
                    return w.last_focused_at, (tab := w.tabref()) is not None and tab.active_window is w

                self.boss.set_active_window(max(windows, key=key), switch_os_window_if_needed=True)
            return

        def child_for(uid: str) -> DomainChild:
            info = infos[uid]
            return DomainChild.for_running_program(self.domain, session['name'], uid, info['argv'], info['cwd'], info['pid'], self.take_control)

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
                group: GroupLayout = {'windows': [{'id': 1, 'uid': uid}]}
                restore(partial(restore_group, created[-1].new_tab(empty_tab=True), group, child_for))
        for tm in created:
            for tab in tuple(tm):
                if not tab.windows.has_tab_windows and len(tm) > 1:
                    tm.remove(tab)
            if tm.any_window is None:
                self.boss.mark_os_window_for_close(tm.os_window_id)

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
    take_control = '--take-control' in args
    args = [a for a in args if a != '--take-control']
    if len(args) > 2 or (args and args[0].startswith('-')):
        boss.show_error(_('Invalid connect_domain action'), _('Expected at most a domain and a session, not: {}').format(' '.join(args)))
        return
    if not args:
        choose_domain(boss, take_control)
        return
    try:
        address = address_of_domain(args[0])
    except ValueError as err:
        boss.show_error(_('Invalid connect_domain action'), str(err))
        return
    Connector(boss, Target(address, args[1] if len(args) > 1 else None), take_control).start()
