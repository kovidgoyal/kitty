#!/usr/bin/env python
# License: GPL v3 Copyright: 2016, Kovid Goyal <kovid at kovidgoyal.net>

import json
import math
import os
import re
import stat
import weakref
from collections import deque
from collections.abc import Callable, Generator, Iterable, Iterator, Sequence
from contextlib import contextmanager, suppress
from functools import wraps
from gettext import gettext as _
from itertools import chain
from typing import TYPE_CHECKING, Any, Concatenate, Deque, Literal, NamedTuple, Optional, ParamSpec, TypeVar, cast

from .borders import Border, Borders
from .child import BaseChild, Child, process_data_cache
from .cli_stub import CLIOptions, SaveAsSessionOptions
from .constants import appname, is_wayland
from .domains import DEFAULT_GROUP, DomainChild, DomainWindow, display_name_of_domain, is_remote_domain
from .fast_data_types import (
    BOTTOM_EDGE,
    GLFW_MOUSE_BUTTON_LEFT,
    GLFW_MOUSE_BUTTON_MIDDLE,
    GLFW_PRESS,
    GLFW_RELEASE,
    LEFT_EDGE,
    RIGHT_EDGE,
    TOP_EDGE,
    WINDOW_FULLSCREEN,
    WINDOW_MAXIMIZED,
    WINDOW_MINIMIZED,
    add_tab,
    add_timer,
    attach_window,
    buffer_keys_in_window,
    capture_offscreen,
    cell_size_for_window,
    current_focused_os_window_id,
    detach_window,
    draw_single_line_of_text,
    get_boss,
    get_click_interval,
    get_options,
    get_os_window_geometry,
    get_tab_being_dragged,
    get_window_being_dragged,
    is_tab_bar_visible,
    last_focused_os_window_id,
    mark_tab_bar_dirty,
    monotonic,
    move_window_to_tab,
    next_window_id,
    remove_tab,
    remove_timer,
    remove_window,
    reorder_tabs,
    replace_c0_codes_except_nl_space_tab,
    ring_bell,
    set_active_tab,
    set_active_window,
    set_floating_windows,
    set_redirect_keys_to_overlay,
    set_tab_being_dragged,
    set_window_being_dragged,
    start_drag_with_data,
    swap_tabs,
    sync_os_window_title,
)
from .launch_wrapper import LaunchRequest, user_launch_request
from .layout.base import DragOverlayMode, Layout
from .layout.interface import all_layouts, create_layout_object_for, evict_cached_layouts
from .progress import ProgressState
from .tab_bar import TabBar, TabBarData, WindowDropTarget, apply_title_template
from .types import CloseEvent, DockSpec, FloatSpec, TooManyChildren, WindowResizeDragData, ac, float_offset
from .typing_compat import EdgeLiteral, SessionTab, SessionType, TypedDict
from .utils import cmdline_for_hold, color_as_int, log_error, natsort_key, platform_window_id, resolved_shell, shlex_split, which
from .window import CwdRequest, Watchers, Window, WindowCreationSpec, WindowDict, global_watchers
from .window_list import WindowGroup, WindowList

if TYPE_CHECKING:
    from .domain_layout import Geometry
    from .fast_data_types import OSWindowGeometry
    from .scrollback_pager import StdinStream

P = ParamSpec('P')
T = TypeVar('T')


def update_tab_bar_visibility(func: Callable[Concatenate['TabManager', P], T]) -> Callable[Concatenate['TabManager', P], T]:
    @wraps(func)
    def wrapper(self: 'TabManager', *args: P.args, **kwargs: P.kwargs) -> T:
        visible_before = is_tab_bar_visible(self.os_window_id)
        try:
            return func(self, *args, **kwargs)
        finally:
            if visible_before != self.tab_bar_should_be_visible:
                if not self.tab_bar_hidden:
                    self.layout_tab_bar()
                    self.resize(only_tabs=True)

    return cast(Callable[Concatenate['TabManager', P], T], wrapper)


class MouseEvent(NamedTuple):
    button: int
    modifiers: int
    is_press: bool
    at: float
    x: float
    y: float
    object_id: int = 0

    def distance_squared(self, other: 'MouseEvent') -> float:
        return (self.x - other.x) * (self.x - other.x) + (self.y - other.y) * (self.y - other.y)

    def is_click(self, prev: 'MouseEvent') -> bool:
        cur = self
        return (
            cur.button == prev.button
            and prev.is_press
            and not cur.is_press
            and cur.distance_squared(prev) < 25
            and cur.object_id == prev.object_id
            and cur.at - prev.at <= get_click_interval()
        )


class MouseEvents(deque[MouseEvent]):
    def add(self, button: int, modifiers: int, action: int, x: float, y: float, object_id: int) -> None:
        super().append(MouseEvent(button, modifiers, action != GLFW_RELEASE, monotonic(), x, y, object_id))
        if len(self) > 5:
            self.popleft()

    def click_count(self, button: int = GLFW_MOUSE_BUTTON_LEFT) -> Literal[0, 1, 2]:
        if len(self) > 1 and self[-1].button == button and self[-1].is_click(self[-2]):
            if (
                len(self) > 3
                and self[-3].is_click(self[-4])
                and self[-1].at - self[-4].at <= 2 * get_click_interval()
                and self[-2].distance_squared(self[-3]) < 2
            ):
                return 2
            return 1
        return 0

    def dump(self) -> None:
        for x in self:
            print(x)


class TabDict(TypedDict):
    id: int
    is_focused: bool
    is_active: bool
    title: str
    title_overridden: bool
    layout: str
    layout_state: dict[str, Any]
    layout_opts: dict[str, Any]
    enabled_layouts: list[str]
    windows: list[WindowDict]
    groups: list[dict[str, Any]]
    active_window_history: list[int]


class Inheritance(NamedTuple):
    "What a new window takes from the window it is opened from, see new_windows_inherit"

    # None means the domain of the window the working directory is taken from, if any
    domain: str | None = None
    domain_window: DomainWindow = DomainWindow()
    session_name: str = ''


class SpecialWindowInstance(NamedTuple):
    cmd: list[str] | None
    stdin: 'bytes | StdinStream | None'
    override_title: str | None
    cwd_from: CwdRequest | None
    cwd: str | None
    overlay_for: int | None
    env: dict[str, str] | None
    watchers: Watchers | None
    overlay_behind: bool
    hold: bool
    # Set for windows launched at the user's request, see launch_wrapper.py
    launch_request: LaunchRequest | None = None
    # Run the shell when there is no cmd, instead of the command kitty was started with
    use_shell: bool = False
    inherit: Inheritance = Inheritance()
    # The id of the window whose text is given to the program, see Window.set_text_source()
    text_from: int = 0


def SpecialWindow(
    cmd: list[str] | None,
    stdin: 'bytes | StdinStream | None' = None,
    override_title: str | None = None,
    cwd_from: CwdRequest | None = None,
    cwd: str | None = None,
    overlay_for: int | None = None,
    env: dict[str, str] | None = None,
    watchers: Watchers | None = None,
    overlay_behind: bool = False,
    hold: bool = False,
    launch_request: LaunchRequest | None = None,
    use_shell: bool = False,
    text_from: int = 0,
) -> SpecialWindowInstance:
    return SpecialWindowInstance(
        cmd, stdin, override_title, cwd_from, cwd, overlay_for, env, watchers, overlay_behind, hold, launch_request, use_shell, text_from=text_from
    )


def inheritance_from(source: Window | None, has_local_cwd: bool = False) -> Inheritance:
    """
    For windows the user asks for. has_local_cwd is True when the new window is for a
    directory on this computer, so that it cannot be in a domain on another one.
    """
    if source is None:
        return Inheritance()
    what = get_options().new_windows_inherit
    child = source.child
    domain, domain_window = None, DomainWindow()
    if 'domain' in what and child.domain_address and not (has_local_cwd and child.remote_domain):
        domain, domain_window = child.domain_address, DomainWindow(child.domain_group)
    return Inheritance(domain, domain_window, source.effective_session_name if 'session' in what else '')


def os_window_geometry_as_session(g: 'OSWindowGeometry', include_position: bool = True) -> list[str]:
    ans = [f'os_window_size {g["width"]} {g["height"]}']
    if include_position:
        ans.append(f'os_window_position {g["x"]}x{g["y"]}')
    state = {WINDOW_FULLSCREEN: 'fullscreen', WINDOW_MAXIMIZED: 'maximized', WINDOW_MINIMIZED: 'minimized'}.get(g['state'], 'normal')
    ans.append(f'os_window_state {state}')
    return ans


def index_of_tab_to_focus_in_session(active_tab_idx: int, last_focused_at: Sequence[float]) -> int:
    """
    The focus_tab index for a saved session, which counts only the tabs the session
    creates. active_tab_idx is the index of the active tab among the saved tabs, or
    -1 if it was not saved, in which case the saved tab with the most recently
    focused saved window is used. With --match=session:NAME that is the tab
    goto_session switches to while the session is open. last_focused_at has one
    entry per saved tab.
    """
    if 0 <= active_tab_idx < len(last_focused_at):
        return active_tab_idx
    return max(range(len(last_focused_at)), key=last_focused_at.__getitem__, default=0)


def add_active_id_to_history(items: Deque[int], item_id: int, maxlen: int = 64) -> None:
    with suppress(ValueError):
        items.remove(item_id)
    items.append(item_id)
    if len(items) > maxlen:
        items.popleft()


def tab_title_sort_key(title: str) -> tuple[tuple[tuple[int, str], ...], str]:
    # natural, case insensitive ordering, so that tab 10 comes after tab 9, ties broken by the exact title
    return natsort_key(title, case_sensitive=False), title


def index_for_new_tab(existing_titles: Sequence[str], active_idx: int, location: str, title: str = '') -> int:
    """Return the position, among the existing tabs, at which to insert a new tab.
    A return value of len(existing_titles) means the new tab is appended."""
    n = len(existing_titles)
    match location:
        case 'first':
            return 0
        case 'before':
            return min(active_idx, n)
        case 'after' | 'neighbor':
            return min(active_idx + 1, n)
        case 'by-title':
            if title:
                key = tab_title_sort_key(title)
                for i, q in enumerate(existing_titles):
                    if tab_title_sort_key(q) > key:
                        return i
    return n


class DetachedGroup(NamedTuple):
    "The windows of a group removed from a tab, along with its docks and floats"

    windows: tuple[Window, ...]
    docks: tuple[tuple[DockSpec, tuple[Window, ...]], ...] = ()
    floats: tuple[tuple[FloatSpec, tuple[Window, ...]], ...] = ()


class Tab:  # {{{
    active_fg: int | None = None
    active_bg: int | None = None
    inactive_fg: int | None = None
    inactive_bg: int | None = None
    confirm_close_window_id: int = 0
    force_show_title_bars: bool = False
    renaming_in_window: int = 0
    num_of_windows_with_progress: int = 0
    total_progress: int = 0
    has_indeterminate_progress: bool = False
    last_focused_window_with_progress_id: int = 0
    allow_relayouts: bool = True
    # The session of the last window to leave this tab, see current_session_name
    emptied_session_name: str = ''
    # The windows of the session that were skipped as there are too many windows
    num_of_windows_not_created: int = 0

    def __init__(
        self,
        tab_manager: 'TabManager',
        session_tab: Optional['SessionTab'] = None,
        special_window: SpecialWindowInstance | None = None,
        cwd_from: CwdRequest | None = None,
        no_initial_window: bool = False,
        session_name: str = '',
        inherit: Inheritance = Inheritance(),
    ):
        self.created_in_session_name = session_name
        self.tab_manager_ref = weakref.ref(tab_manager)
        self.os_window_id: int = tab_manager.os_window_id
        self.id: int = add_tab(self.os_window_id)
        if not self.id:
            raise Exception(f'No OS window with id {self.os_window_id} found, or tab counter has wrapped')
        self.args = tab_manager.args
        self.name = getattr(session_tab, 'name', '')
        self.enabled_layouts = [x.lower() for x in getattr(session_tab, 'enabled_layouts', None) or get_options().enabled_layouts]
        self.borders = Borders(self.os_window_id, self.id)
        self.windows: WindowList = WindowList(self, tab_manager.os_window_docks, tab_manager.os_window_floats)
        self._last_used_layout: str | None = None
        self._current_layout_name: str | None = None
        # Layouts this tab has used, by name. Their state is preserved when
        # switching away, so it can be saved to a session as well.
        self._used_layouts: dict[str, Layout] = {}
        # The OS window dock or float a session focuses in this tab, see _startup()
        self.session_os_window_focus_id = 0
        self.cwd = self.args.directory
        # Session files expand variables in the cwd when they are parsed, so it
        # must not be expanded again when launching children.
        self.cwd_is_expanded = False
        if no_initial_window:
            self._set_current_layout(self.enabled_layouts[0])
        elif session_tab is None:
            sl = self.enabled_layouts[0]
            self._set_current_layout(sl)
            if special_window is None:
                self.new_window(
                    cwd_from=cwd_from, launch_request=user_launch_request('tab', cwd_from), domain=inherit.domain, domain_window=inherit.domain_window
                )
            else:
                self.new_special_window(special_window)
        else:
            if session_tab.cwd:
                self.cwd, self.cwd_is_expanded = session_tab.cwd, True
            l0 = session_tab.layout
            self._set_current_layout(l0)
            self.startup(session_tab)

    def update_progress(self) -> None:
        self.num_of_windows_with_progress = 0
        self.total_progress = 0
        self.last_focused_window_with_progress_id = 0
        self.has_indeterminate_progress = False
        focused_at = 0.0
        for window in self:
            p = window.progress
            if p.state is ProgressState.unset:
                continue
            if p.state in (ProgressState.set, ProgressState.paused):
                self.total_progress += p.percent
                self.num_of_windows_with_progress += 1
            elif p.state is ProgressState.indeterminate:
                self.has_indeterminate_progress = True
            if window.last_focused_at > focused_at or (not window.last_focused_at and window.id > self.last_focused_window_with_progress_id):
                focused_at = window.last_focused_at
                self.last_focused_window_with_progress_id = window.id
        self.mark_tab_bar_dirty()
        tm = self.tab_manager_ref()
        if tm is not None:
            tm.update_progress()

    def has_single_window_visible(self) -> bool:
        if not self.current_layout.only_active_window_visible:
            for i, g in enumerate(self.windows.iter_all_layoutable_groups(only_visible=True)):
                if i > 0:
                    return False
        # Docks are shown alongside the windows of the layout, so a tab with
        # docks never shows a single window. This keeps the spacing of the docks,
        # and hence their size, independent of the number of windows in the tab,
        # and the same in every tab for the OS window docks.
        return not self.windows.has_docks

    def set_enabled_layouts(self, val: Iterable[str]) -> None:
        self.enabled_layouts = [x.lower() for x in val] or ['tall']
        name = self.current_layout.name
        # Entries can have options, such as tall:bias=70. The current layout is
        # kept if it is enabled exactly, or if its bare name is.
        if self._current_layout_name not in self.enabled_layouts and name not in self.enabled_layouts:
            variant = next((x for x in self.enabled_layouts if x.partition(':')[0] == name), '')
            last_used = self._last_used_layout
            self._set_current_layout(variant or self.enabled_layouts[0])
            if variant:  # only the options changed, this is not a switch of layout
                self._last_used_layout = last_used
        self.relayout()

    def apply_options(self, is_active: bool) -> None:
        aw = self.active_window
        for window in self:
            window.apply_options(is_active and aw is window)
        self.set_enabled_layouts(get_options().enabled_layouts)

    @property
    def current_session_name(self) -> str:
        """
        The session of the active window. Once this tab has no windows of its own,
        which is the case while it is being closed, that of the last one to leave it.
        """
        if not self.windows.has_tab_windows:
            return self.emptied_session_name or self.created_in_session_name
        w = self.active_window
        return self.created_in_session_name if w is None else w.effective_session_name

    def os_window_docks_changed(self) -> None:
        "Re-layout the other tabs in the OS window, as the space they reserve for the OS window docks has changed"
        if (tm := self.tab_manager_ref()) is not None:
            for tab in tm:
                if tab is not self:
                    tab.relayout()

    def take_over_from(self, other_tab: 'Tab') -> None:
        # The OS window docks stay in their OS windows, so take them out of both
        # tabs before the windows of other_tab are moved, see TabManager.sync_os_window_docks()
        tm, other_tm = self.tab_manager_ref(), other_tab.tab_manager_ref()
        if other_tm is not None:
            other_tm.park_os_window_docks(other_tab)
        if tm is not None:
            tm.park_os_window_docks(self)
        self.name, self.cwd, self.created_in_session_name = other_tab.name, other_tab.cwd, other_tab.created_in_session_name
        self.cwd_is_expanded = other_tab.cwd_is_expanded
        self.enabled_layouts = list(other_tab.enabled_layouts)
        self._last_used_layout = other_tab._last_used_layout
        if clname := other_tab._current_layout_name:
            cl = other_tab.current_layout
            other_tab._set_current_layout(clname)
            cl.set_owner(self.os_window_id, self.id)
            self.current_layout: Layout = cl
            self._current_layout_name = clname
            self.mark_tab_bar_dirty()
        other_tab.emptied_session_name = other_tab.current_session_name
        for window in other_tab.windows:
            detach_window(other_tab.os_window_id, other_tab.id, window.id)
        # Each WindowList must keep referring to the OS window docks and floats of the OS window its tab is in
        own_os_window_docks, other_os_window_docks = self.windows.os_window_docks, other_tab.windows.os_window_docks
        own_os_window_floats, other_os_window_floats = self.windows.os_window_floats, other_tab.windows.os_window_floats
        self.windows = other_tab.windows
        self.windows.change_tab(self)
        self.windows.os_window_docks = own_os_window_docks
        self.windows.os_window_floats = own_os_window_floats
        other_tab.windows = WindowList(other_tab, other_os_window_docks, other_os_window_floats)
        for window in self.windows:
            window.change_tab(self)
            attach_window(self.os_window_id, self.id, window.id)
        self.active_window_changed()
        self.relayout()
        if other_tm is not None:
            other_tm.sync_os_window_docks()
        if tm is not None:
            tm.sync_os_window_docks()

    def _set_current_layout(self, layout_name: str) -> None:
        if layout_name != self._current_layout_name:  # reselecting is not a switch of layout
            self._last_used_layout = self._current_layout_name
        self.current_layout = self.create_layout_object(layout_name)
        self._current_layout_name = layout_name
        self._used_layouts[layout_name] = self.current_layout
        self.mark_tab_bar_dirty()

    def startup(self, session_tab: SessionTab) -> None:
        self.allow_relayouts = False
        # Modal windows would keep the focus while the rest of the session is
        # created, preventing later windows and focus commands from taking it,
        # so they are made modal only once the whole session is loaded. The
        # deferral is done by the tab manager, as OS window floats are created
        # in its active tab, which is not this tab while it is starting up.
        tm = self.tab_manager_ref()
        owns_deferral = tm is not None and tm.deferred_modal_window_ids is None
        if tm is not None and owns_deferral:
            tm.deferred_modal_window_ids = []
        try:
            self._startup(session_tab)
        finally:
            self.allow_relayouts = True
            if tm is not None and owns_deferral:
                deferred, tm.deferred_modal_window_ids = tm.deferred_modal_window_ids or [], None
                tm.make_windows_modal(deferred)
            self.relayout()

    def init_modal_state(self, window: Window, floating: FloatSpec | None, overlay_for: int | None = None) -> None:
        """
        Make a new window modal if floating.modal, or if it is an overlay over a
        modal window, so that the window that has the focus in the modal group
        is modal. Deferred while a session is loaded, see startup().
        """
        modal = floating is not None and floating.modal
        tm = self.tab_manager_ref()
        deferred = None if tm is None else tm.deferred_modal_window_ids
        if not modal and overlay_for is not None and (overlaid := self.windows.id_map.get(overlay_for)) is not None:
            modal = overlaid.is_modal_popup or (deferred is not None and overlaid.id in deferred)
        if modal:
            if deferred is None:
                window.is_modal_popup = True
            else:
                deferred.append(window.id)

    def _startup(self, session_tab: SessionTab) -> None:
        target_tab = self
        boss = get_boss()
        active_window_id = 0
        did_focus_matching_spec = False
        first_window_id = 0
        # The window that saved overlays are placed on top of. Saved groups are
        # written consecutively, base window first, including groups whose
        # windows cannot take focus, such as hidden floats.
        saved_overlay_target: Window | None = None
        saved_group_failed = False
        for i, window in enumerate(session_tab.windows):
            spec = window.launch_spec
            launched_window: Window | None = None
            is_saved_overlay = False
            skipped = False
            try:
                if isinstance(spec, SpecialWindowInstance):
                    launched_window = self.new_special_window(spec)
                    if launched_window is not None:
                        launched_window.created_in_session_name = self.created_in_session_name
                else:
                    from .launch import launch, overlay_launch_types, tab_containing

                    spec.opts.add_to_session = self.created_in_session_name
                    is_saved_overlay = bool(window.serialized_id) and spec.opts.type in overlay_launch_types and not spec.opts.next_to
                    if is_saved_overlay and (saved_group_failed or (saved_overlay_target is not None and tab_containing(saved_overlay_target) is None)):
                        # Placing the overlay on whatever window is active would put it in the wrong group
                        log_error(f'Not restoring saved overlay window {window.serialized_id} as the window it belongs to failed to launch or was closed')
                        saved_group_failed = True
                    else:
                        launched_window = launch(
                            boss,
                            spec.opts,
                            spec.args,
                            target_tab=target_tab,
                            force_target_tab=True,
                            startup_command_via_shell_integration=window.run_command_at_shell_startup,
                            restored_scrollback=window.restored_scrollback,
                            domain_window=window.domain_window,
                            # The session parser has already expanded and resolved --cwd
                            expand_cwd=False,
                            overlay_target=saved_overlay_target if is_saved_overlay else None,
                        )
            except TooManyChildren:
                skipped = True
                self.num_of_windows_not_created += 1
            window.restored_scrollback = b''  # free the memory, it is no longer needed
            if launched_window is not None:
                launched_window.serialized_id = window.serialized_id
            if not window.serialized_id:
                saved_overlay_target, saved_group_failed = None, False
            elif not is_saved_overlay:
                # A new saved group starts
                saved_overlay_target, saved_group_failed = launched_window, launched_window is None
            if launched_window is not None:
                if not first_window_id:
                    first_window_id = launched_window.id
                if session_tab.active_window_idx == i:
                    active_window_id = launched_window.id
                    did_focus_matching_spec = False
            # resizing would change the size of some other window
            if window.resize_spec is not None and not skipped:
                self.resize_window(*window.resize_spec)
            if window.focus_matching_window_spec:
                # include windows from this tab when matching windows
                all_windows = list(boss.all_windows)
                awq = {w.id for w in all_windows}
                all_windows.extend(w for w in self if w.id not in awq)
                for w in boss.match_windows(window.focus_matching_window_spec, launched_window or boss.active_window, all_windows):
                    tab = w.tabref()
                    if tab:
                        did_focus_matching_spec = True
                        active_window_id = 0
                        target_tab = tab or self
                        tm = tab.tab_manager_ref()
                        if tm and boss.active_tab is not target_tab:
                            tm.set_active_tab(target_tab)
                        if target_tab.active_window is not w:
                            target_tab.set_active_window(w)
                        boss.focus_os_window(w.os_window_id)

        if not did_focus_matching_spec and not active_window_id:
            active_window_id = first_window_id
        if active_window_id and not did_focus_matching_spec:
            if self.windows.window_for_id(active_window_id) is None:
                # An OS window dock or float, hosted in the active tab while the
                # session is loaded. It is focused when this tab becomes the active
                # tab, see TabManager.add_tabs_from_session()
                self.session_os_window_focus_id = active_window_id
            else:
                self.windows.set_active_window_group_for(active_window_id)
        if session_tab.layout_state:
            self.unserialize_layout_state_from_session(session_tab.layout_state)

    def unserialize_layout_state_from_session(self, layout_state: dict[str, Any]) -> None:
        self.current_layout.unserialize(layout_state, self.windows)
        # Restore the state of layouts that were not active when the session was
        # saved, so that switching to them gives back their saved arrangement
        # rather than a freshly built one.
        for name, state in (layout_state.get('other_layouts') or {}).items():
            if name == self._current_layout_name:
                continue
            if name.partition(':')[0] not in all_layouts:
                continue
            layout = self.create_layout_object(name)
            if layout.unserialize(state, self.windows, apply_to_window_list=False):
                self._used_layouts[name] = layout
        last_used = layout_state.get('last_used_layout')
        if last_used and last_used != self._current_layout_name and last_used in self.enabled_layouts:
            self._last_used_layout = last_used

    def serialize_state(self) -> dict[str, Any]:
        return {
            'version': 1,
            'id': self.id,
            'window_list': self.windows.serialize_state(),
            'current_layout': self._current_layout_name,
            'last_used_layout': self._last_used_layout,
            'layout_state': self.current_layout.serialize(self.windows),
            'enabled_layouts': self.enabled_layouts,
            'name': self.name,
        }

    def serialize_state_as_session(
        self,
        session_path: str,
        matched_windows: frozenset[Window] | None,
        ser_opts: SaveAsSessionOptions,
        saved_windows: list[Window] | None = None,
        os_window_docks: Sequence[WindowGroup] = (),
        os_window_floats: Sequence[WindowGroup] = (),
        os_window_focus: WindowGroup | None = None,
    ) -> list[str]:
        """
        If saved_windows is not None, the windows written to the session are
        appended to it. The os_window_docks and os_window_floats are written
        after the windows of this tab, but only if this tab has some windows to write.
        If os_window_focus is one of them and is written, it gets the focus.
        """
        from .session import escape_session_value, is_safe_for_session_line, sanitize_for_session_line, session_launch_line

        launch_cmds = []
        active_group = self.windows.active_group
        groups: list[WindowGroup] = []
        dock_args: dict[int, list[str]] = {}
        os_window_dock_ids: set[int] = set()
        for g, scope in self.windows.groups_to_save(os_window_docks, os_window_floats):
            groups.append(g)
            if scope is not None and (attachment := g.dock or g.floating) is not None:
                dock_args[g.id] = attachment.as_launch_args(scope)
                if scope == 'os-window':
                    os_window_dock_ids.add(g.id)
        session_base_dir = os.path.dirname(session_path) if session_path else ''

        def make_relative(cwd: str) -> str:
            if session_base_dir and ser_opts.relocatable:
                cwd = os.path.relpath(cwd, session_base_dir)
                if not cwd.startswith('.'):
                    # The prefix keeps directory names such as current and ~user literal.
                    cwd = os.path.join('.', cwd)
            return cwd

        most_common_cwd = ''
        # Computed once per window, as it inspects running processes, which can change between calls
        serialized = {w.id: w.serialized_child(ser_opts) for g in groups for w in g}
        cwds: dict[int, str] = {}
        for g in groups:
            for w in g:
                cwd = w.cwd_for_serialization(serialized[w.id])
                cwds[w.id] = cwd if w.child.remote_domain else make_relative(cwd)
        # The OS window docks and floats do not belong to this tab, so they do not influence its cwd
        # The tab cwd is written as is in a cd line, so only cwds that are safe
        # for that are eligible. Windows with other cwds get an explicit,
        # quoted --cwd in their launch command.
        candidates = (w for g in groups if g.id not in os_window_dock_ids for w in g if not w.child.remote_domain)
        if tab_cwds := [cwds[w.id] for w in candidates if is_safe_for_session_line(cwds[w.id])]:
            from collections import Counter

            most_common_cwd, _ = Counter(tab_cwds).most_common(1)[0]
        emitted_group_ids: set[int] = set()
        group_cmds: list[tuple[WindowGroup, list[str]]] = []
        for g in groups:
            if (owner := self.windows.dock_owner(g)) is not None and owner.id not in emitted_group_ids:
                # cannot dock or float over a group that is not in the session
                continue
            if g.id in os_window_dock_ids and not group_cmds:
                break
            gw: list[str] = []
            for window in g:
                if matched_windows is not None and window not in matched_windows:
                    continue
                cwd = cwds[window.id]
                lc = window.as_launch_command(
                    ser_opts,
                    '' if cwd == most_common_cwd and not window.child.remote_domain else cwd,
                    is_overlay=bool(gw),
                    extra_launch_args=() if gw else dock_args.get(g.id, ()),
                    serialized=serialized[window.id],
                )
                if lc:
                    gw.append(session_launch_line(lc))
                    if saved_windows is not None:
                        saved_windows.append(window)
            if gw:
                emitted_group_ids.add(g.id)
                group_cmds.append((g, gw))
        if os_window_focus is not None and os_window_focus.id in emitted_group_ids:
            focus_group_id = os_window_focus.id
        elif active_group is not None and active_group.id in emitted_group_ids:
            focus_group_id = active_group.id
        else:
            # The active group is not saved, either because it is a modal window
            # or because none of its windows matched, focus the saved group that
            # had the focus before it. Groups that cannot take the focus, such as
            # hidden floats, are skipped, and so are the OS window docks and floats
            # unless this tab hosts them, as they lose the focus when they move
            # between tabs.
            hosted_os_window_group_ids = {g.id for g in chain(self.windows.os_window_docks, self.windows.os_window_floats)}
            focus_candidates = {g.id for g, _gw in group_cmds if g.focusable and (g.id not in os_window_dock_ids or g.id in hosted_os_window_group_ids)}
            focus_group_id = next((gid for gid in reversed(self.windows.active_group_history) if gid in focus_candidates), -1)
        for g, gw in group_cmds:
            launch_cmds.extend(gw)
            if g.id == focus_group_id:
                launch_cmds.append('focus')
        if launch_cmds:
            enabled_layouts = list(self.enabled_layouts)
            layout = self._current_layout_name
            if layout not in enabled_layouts:
                enabled_layouts.append(layout)
            return [
                '',
                f'new_tab {sanitize_for_session_line(self.name)}'.rstrip(),
                f'layout {layout}',
                f'enabled_layouts {",".join(enabled_layouts)}',
                f'set_layout_state {json.dumps(self.serialize_layout_state_for_session())}',
                f'cd {escape_session_value(most_common_cwd)}',
                '',
            ] + launch_cmds
        return []

    def serialize_layout_state_for_session(self) -> dict[str, Any]:
        """
        The state of the current layout, with the state of any other layouts this tab
        has used nested under other_layouts. Nesting rather than adding new session
        commands keeps the file readable by older versions of kitty, which ignore
        unknown keys in this dict but abort on unknown commands.
        """
        ans = self.current_layout.serialize(self.windows)
        others = {name: layout.serialize(self.windows) for name, layout in self._used_layouts.items() if name != self._current_layout_name}
        if others:
            ans['other_layouts'] = others
        if self._last_used_layout:
            ans['last_used_layout'] = self._last_used_layout
        return ans

    def data_for_tab_bar(self, is_active: bool) -> TabBarData:
        t = self
        title = t.name or t.title or appname
        needs_attention = False
        has_activity_since_last_focus = False
        for w in t:
            if w.needs_attention:
                needs_attention = True
            if w.has_activity_since_last_focus:
                has_activity_since_last_focus = True
        return TabBarData(
            title,
            is_active,
            needs_attention,
            t.id,
            t.os_window_id,
            len(t),
            t.num_window_groups,
            t.current_layout.name or '',
            has_activity_since_last_focus,
            t.active_fg,
            t.active_bg,
            t.inactive_fg,
            t.inactive_bg,
            t.num_of_windows_with_progress,
            t.total_progress,
            t.last_focused_window_with_progress_id,
            t.created_in_session_name,
            t.active_session_name,
            '' if (w := t.active_window) is None else display_name_of_domain(w.child.domain_address),
        )

    def sync_active_window(self) -> None:
        "Tell the C code which window is active and which one supplies the title of the tab and OS window"
        w = self.active_window
        tw = self.title_window
        set_active_window(self.os_window_id, self.id, 0 if w is None else w.id, 0 if tw is None or tw is w else tw.id)

    def title_window_changed(self) -> None:
        "Called when the window that supplies the title may have changed without the active window changing"
        self.sync_active_window()
        if (tw := self.title_window) is not None:
            self.title_changed(tw)

    def active_window_changed(self) -> None:
        self.sync_active_window()
        # Focusing a floating window raises it
        self.update_floating_windows()
        self.mark_tab_bar_dirty()
        if self.current_layout.only_active_window_visible and any(g.docks or g.floats for g in self.windows.groups):
            # Which docks and floats are visible depends on the active window, and
            # the blank areas around them need to be recalculated
            self.relayout()
        else:
            # The borders depend on which windows are visible, a floating
            # window is drawn only if the top window in its group is visible
            self.current_layout.update_visibility(self.windows)
            self.relayout_borders()

    def mark_tab_bar_dirty(self) -> None:
        tm = self.tab_manager_ref()
        if tm is not None:
            tm.mark_tab_bar_dirty()

    @property
    def active_window(self) -> Window | None:
        return self.windows.active_window

    @property
    def active_window_for_cwd(self) -> Window | None:
        """
        The window new windows copy the working directory, environment, colors,
        etc. from. This is the main window of the active group, ignoring any
        overlays over it. Similarly, modal popups are ignored, as they ask
        something about the window below them, so for them, it is the main window
        of the active normal group, which is the owner of a popup floating over a
        window. Other floating windows count, they are used like other windows.
        """
        w = self.active_window
        if w is not None and w.is_modal_popup and (g := self.windows.active_main_group) is not None:
            return self.windows.id_map.get(g.main_window_id) or self.windows.active_group_main
        return self.windows.active_group_main

    @property
    def title_window(self) -> Window | None:
        """
        The window whose title is the title of this tab and its OS window. This
        is the active window, unless it is a modal popup or in an OS window dock
        or float, which do not belong to the tab, in which case it is the active
        window of the active normal group. That is the owner of a popup floating
        over a window, otherwise the normal window that had the focus last.
        """
        w = self.active_window
        if w is not None and (w.is_modal_popup or self.windows.is_in_os_window_scope(w)):
            return self.windows.active_main_window or w
        return w

    @property
    def title(self) -> str:
        w = self.title_window
        return w.title if w else appname

    @property
    def effective_title(self) -> str:
        return self.name or self.title

    def get_cwd_of_active_window(self, oldest: bool = False) -> str | None:
        "The working directory of the window that supplies the title, so that it matches the title in the tab bar"
        w = self.title_window
        return w.get_cwd_of_child(oldest) if w else None

    def get_exe_of_active_window(self, oldest: bool = False) -> str | None:
        "The program running in the window that supplies the title, so that it matches the title in the tab bar"
        w = self.title_window
        return w.get_exe_of_child(oldest) if w else None

    def set_title(self, title: str) -> None:
        self.name = title or ''
        self.mark_tab_bar_dirty()

    def update_window_title_bars(self) -> None:
        active_group = self.windows.active_group
        # {window.wd} in the title bar template needs the process group map,
        # share it between windows and rapid updates as the render loop does
        prev = process_data_cache.start_caching()
        try:
            for wg in self.windows.iter_visible_groups():
                is_active = wg is active_group
                for w in wg.windows:
                    w.update_title_bar(is_active=is_active)
        finally:
            process_data_cache.stop_caching(prev)

    def title_changed(self, window: Window) -> None:
        self.update_window_title_bars()
        if window is self.title_window:
            tm = self.tab_manager_ref()
            if tm is not None:
                tm.title_changed(self)

    def on_bell(self, window: Window) -> None:
        self.mark_tab_bar_dirty()

    def capture(self, window_id: int = 0, max_width: int = 0, max_height: int = 0, skip_window_id: int = 0) -> tuple[bytes, int, int] | None:
        """
        Render this tab, without the tab bar, or only the window window_id in it, whether or not they are visible, see
        capture_offscreen(). Includes the OS window docks, as they are shown with every tab, but the OS window floats only
        in the active tab. skip_window_id is left out.
        """
        tm = self.tab_manager_ref()
        docks = () if tm is None or window_id else tuple(g.active_window_id for g in tm.os_window_docks if g.active_window_id != skip_window_id)
        return capture_offscreen(self.os_window_id, self.id, window_id, max_width, max_height, skip_window_id, docks)

    def relayout(self) -> None:
        if self.allow_relayouts:
            if self.windows:
                self.windows.force_show_title_bars = self.force_show_title_bars
                self.current_layout(self.windows)
                self.windows.force_show_title_bars = False
            self.update_floating_windows()
            self.relayout_borders()
            get_boss().domains.on_layout_change()

    def update_floating_windows(self) -> None:
        "Tell the rendering code which windows are floating, in stacking order, bottommost first, and which is a modal popup"
        modal = self.windows.modal_window
        set_floating_windows(
            self.os_window_id,
            self.id,
            tuple((w.id, g.floating.opacity) for g in self.windows.iter_float_groups() if g.floating is not None for w in g),
            0 if modal is None else modal.id,
        )

    def relayout_borders(self) -> None:
        tm = self.tab_manager_ref()
        if tm is not None:
            ly = self.current_layout
            opts = get_options()
            draw_borders = (
                ly.must_draw_borders or opts.draw_window_borders_for_single_window or (ly.needs_window_borders and self.windows.has_more_than_one_visible_group)
            )
            self.borders(all_windows=self.windows, current_layout=ly, tab_bar_rects=tm.tab_bar_rects, draw_window_borders=draw_borders)
            self.update_window_title_bars()

    def create_layout_object(self, name: str) -> Layout:
        return create_layout_object_for(name, self.os_window_id, self.id)

    @ac('lay', 'Go to the next enabled layout. Can optionally supply an integer to jump by the specified number.')
    def next_layout(self, delta: int = 1) -> None:
        if len(self.enabled_layouts) > 1:
            for i, layout_name in enumerate(self.enabled_layouts):
                if layout_name == self.current_layout.full_name:
                    idx = i
                    break
            else:
                idx = -1
            if abs(delta) >= len(self.enabled_layouts):
                mult = -1 if delta < 0 else 1
                delta = mult * (abs(delta) % len(self.enabled_layouts))
            nl = self.enabled_layouts[(idx + delta + len(self.enabled_layouts)) % len(self.enabled_layouts)]
            self._set_current_layout(nl)
            self.relayout()

    @ac('lay', 'Go to the previously used layout')
    def last_used_layout(self) -> None:
        if len(self.enabled_layouts) > 1 and self._last_used_layout and self._last_used_layout != self._current_layout_name:
            self._set_current_layout(self._last_used_layout)
            self.relayout()

    def match_layout_name(self, layout_name: str) -> tuple[str, int]:
        """
        Find the layout that the lowercase layout_name refers to. Returns it, or
        the empty string if there is no unique match, along with the number of
        enabled layouts that have the same base name.
        """
        q = layout_name.partition(':')[0]
        matches = []
        prefix_matches = []
        for candidate in self.enabled_layouts:
            x = candidate.partition(':')[0]
            if x == q:
                if candidate == layout_name:
                    return candidate, 1
                if candidate.startswith(layout_name):
                    prefix_matches.append(candidate)
                matches.append(x)
        if len(prefix_matches) == 1:
            return prefix_matches[0], len(matches)
        return (matches[0] if len(matches) == 1 else ''), len(matches)

    @ac(
        'lay',
        """
        Switch to the named layout
        In case there are multiple layouts with the same name and different options,
        specify the full layout definition or a unique prefix of the full definition.

        For example::

            map f1 goto_layout tall
            map f2 goto_layout fat:bias=20
        """,
    )
    def goto_layout(self, layout_name: str, raise_exception: bool = False) -> None:
        layout_name = layout_name.lower()
        matched_layout, num_matches = self.match_layout_name(layout_name)
        if matched_layout:
            self._set_current_layout(matched_layout)
            self.relayout()
        else:
            if num_matches == 0:
                if raise_exception:
                    raise ValueError(layout_name)
                log_error(f'Unknown or disabled layout: {layout_name}')
            else:
                if raise_exception:
                    raise ValueError(layout_name)
                log_error(f'Multiple layouts match: {layout_name}')

    @ac(
        'lay',
        """
        Toggle the named layout

        Switches to the named layout if another layout is current, otherwise
        switches to the last used layout. Useful to "zoom" a window temporarily
        by switching to the stack layout. See also :opt:`scrollback_fill_enlarged_window`
        if you would like content from the scrollback buffer to scroll down into the
        zoomed window. For example::

            map f1 toggle_layout stack
        """,
    )
    def toggle_layout(self, layout_name: str) -> None:
        layout_name = layout_name.lower()
        # The current layout need not be enabled exactly as it is named, for
        # instance after the config is reloaded, so check its own name as well
        # as the enabled layout that goto_layout() would switch to.
        if self._current_layout_name in (layout_name, self.match_layout_name(layout_name)[0]):
            self.last_used_layout()
        else:
            self.goto_layout(layout_name)

    def resize_window_by(self, window_id: int, increment: float, is_horizontal: bool, fraction: float = 0) -> str | None:
        if (f := self.windows.float_for_window_id(window_id)) is not None:
            if fraction and (box := self.float_box(f)) is not None:
                # Resize by a fraction of the current size, as for the steps of the resize_window kitten
                increment *= max(1, box[2] if is_horizontal else box[3]) * fraction
            # At least one cell, like docks
            cells = math.copysign(max(1, round(abs(increment))), increment) if increment else 0
            return self.resize_float(f, int(cells), is_horizontal)
        if (dock := self.windows.dock_for_window_id(window_id)) is not None and dock.dock is not None:
            if is_horizontal == dock.dock.is_horizontal:
                which = 'taller or shorter' if dock.dock.is_horizontal else 'wider or narrower'
                return f'A dock at the {dock.dock.edge} edge can only be made {which}'
            return None if self.resize_dock(dock, increment, fraction) else 'Could not resize'
        increment_as_percent = self.current_layout.bias_increment_for_cell(self.windows, is_horizontal) * increment
        if fraction:
            changed = self.current_layout.modify_size_of_window_by_fraction(self.windows, window_id, increment_as_percent, is_horizontal, fraction)
        else:
            changed = self.current_layout.modify_size_of_window(self.windows, window_id, increment_as_percent, is_horizontal)
        if changed:
            self.relayout()
            return None
        return 'Could not resize'

    def resize_dock(self, dock: WindowGroup, increment: float, fraction: float = 0, relayout_other_tabs: bool = True) -> int:
        "Resize a docked group by a number of cells, see Layout.resize_dock()"
        # Round away from zero, so that fractional increments still resize
        cells = int(math.copysign(math.ceil(abs(increment)), increment))
        is_os_window_dock = self.windows.is_os_window_dock(dock)
        max_room: int | None = None
        if is_os_window_dock and cells > 0 and dock.dock is not None and (tm := self.tab_manager_ref()) is not None:
            # Growing an OS window dock must not shrink the tab docks of the other tabs either
            is_horizontal = dock.dock.is_horizontal
            max_room = min((t.current_layout.room_for_os_window_docks(t.windows, is_horizontal) for t in tm if t is not self), default=None)
        applied = self.current_layout.resize_dock(self.windows, dock, cells, fraction, max_room)
        if applied:
            self.relayout()
            if is_os_window_dock and relayout_other_tabs:
                self.os_window_docks_changed()
        return applied

    def float_box(self, group: WindowGroup) -> tuple[float, float, int, int] | None:
        """
        The position, relative to the area it floats over, and the size of the
        content of a floating group, in cells, as (x, y, width, height). The
        position can be fractional, the size is whole cells. The title bar is
        not included in the height.
        """
        if group.floating is None or group.float_area is None or (geom := group.geometry) is None:
            return None
        cw, ch = cell_size_for_window(self.os_window_id)
        if cw < 1 or ch < 1:
            return None
        area, s = group.float_area, geom.spaces
        x = float_offset((geom.left - s.left - area.left) / cw)
        y = float_offset((geom.top - s.top - area.top) / ch)
        title_bar = 1 if group.floating.title_bar and geom.ynum > 1 else 0
        return x, y, geom.xnum, geom.ynum - title_bar

    def clamped_float_box(self, group: WindowGroup, x: float, y: float, width: int, height: int) -> tuple[float, float, int, int] | None:
        "The specified box of a floating group, as for set_float_box(), limited to the area it floats over. None if it has no area."
        if (spec := group.floating) is None or (area := group.float_area) is None:
            return None
        cw, ch = cell_size_for_window(self.os_window_id)
        if cw < 1 or ch < 1:
            return None
        xdec = group.decoration('left') + group.decoration('right')
        ydec = group.decoration('top') + group.decoration('bottom') + (ch if spec.title_bar else 0)
        width = max(1, min(width, (area.width - xdec) // cw))
        height = max(1, min(height, (area.height - ydec) // ch))
        x = float_offset(max(0, min(x, (area.width - width * cw - xdec) / cw)))
        y = float_offset(max(0, min(y, (area.height - height * ch - ydec) / ch)))
        return x, y, width, height

    def set_float_box(self, group: WindowGroup, x: float, y: float, width: int, height: int) -> bool:
        """
        Place a floating group at the specified position, relative to the
        area it floats over, with the specified size of its content, in cells,
        keeping it inside that area. Its placement becomes absolute, anchored at
        the top left corner of the area. Returns True if anything changed.
        """
        if (spec := group.floating) is None or (box := self.clamped_float_box(group, x, y, width, height)) is None:
            return False
        x, y, width, height = box
        new_spec = spec._replace(anchor='top-left', width=width, width_is_percent=False, height=height, height_is_percent=False, x_offset=x, y_offset=y)
        if new_spec == spec:
            return False
        group.floating = new_spec
        self.relayout()
        return True

    def resize_float(self, group: WindowGroup, increment: int, is_horizontal: bool) -> str | None:
        "Resize a floating group by a number of cells, keeping its anchor and offset. Its size becomes a number of cells."
        if (spec := group.floating) is None or (box := self.float_box(group)) is None or (area := group.float_area) is None:
            return 'Could not resize'
        cw, ch = cell_size_for_window(self.os_window_id)
        _, _, width, height = box
        if is_horizontal:
            limit = (area.width - group.decoration('left') - group.decoration('right')) // max(1, cw)
            new_spec = spec._replace(width=max(1, min(width + increment, limit)), width_is_percent=False)
        else:
            ydec = group.decoration('top') + group.decoration('bottom') + (ch if spec.title_bar else 0)
            limit = (area.height - ydec) // max(1, ch)
            new_spec = spec._replace(height=max(1, min(height + increment, limit)), height_is_percent=False)
        if (new_spec.width, new_spec.height) == (width, height) and not spec.width_is_percent and not spec.height_is_percent:
            return 'Could not resize'
        group.floating, group.cascade_pending = new_spec, True
        self.relayout()
        return None

    def drag_float(self, window_id: int, edges: int, start: tuple[float, float, int, int], dx: int, dy: int, only_if_changed: bool = False) -> bool:
        """
        Move a floating window, when edges is zero, or resize it by moving the
        specified edges, by the specified number of cells from where it was when
        the drag started. When only_if_changed is True, nothing is done if the
        box of the window would be the same as at the start, as that would still
        make its placement absolute. Returns True if the box was set.
        """
        if (group := self.windows.float_for_window_id(window_id)) is None or group.floating is None or (area := group.float_area) is None:
            return False
        cw, ch = cell_size_for_window(self.os_window_id)
        if cw < 1 or ch < 1:
            return False
        xdec = group.decoration('left') + group.decoration('right')
        ydec = group.decoration('top') + group.decoration('bottom') + (ch if group.floating.title_bar else 0)
        x, y, width, height = start
        if not edges:
            x, y = x + dx, y + dy
        else:
            if edges & LEFT_EDGE:
                # The right edge stays put
                dx = min(dx, width - 1)
                x, width = x + dx, width - dx
                if x < 0:
                    x, width = 0, int(width + x)
            elif edges & RIGHT_EDGE:
                # The left edge stays put, so the window can only grow up to the edge of the area
                width = min(width + dx, int((area.width - xdec - x * cw) // cw))
            if edges & TOP_EDGE:
                dy = min(dy, height - 1)
                y, height = y + dy, height - dy
                if y < 0:
                    y, height = 0, int(height + y)
            elif edges & BOTTOM_EDGE:
                height = min(height + dy, int((area.height - ydec - y * ch) // ch))
        if only_if_changed and self.clamped_float_box(group, x, y, width, height) == self.clamped_float_box(group, *start):
            return False
        self.set_float_box(group, x, y, width, height)
        return True

    def move_float_by_pixels(self, window_id: int, start: tuple[float, float, int, int], dx: int, dy: int) -> None:
        """
        Move a floating window by the specified number of pixels from where it
        was when the drag started, so that it follows the mouse smoothly. The
        move is made permanent by end_float_move().
        """
        if (group := self.windows.float_for_window_id(window_id)) is None or group.floating is None:
            return
        changed = self.set_float_box(group, *start)
        if group.float_drag_offset != (dx, dy):
            group.float_drag_offset = (dx, dy)
            changed = True
        if changed:
            self.relayout()

    def end_float_move(self, window_id: int) -> None:
        "Store the position of a floating window moved by move_float_by_pixels() in its spec, as a fractional number of cells"
        if (group := self.windows.float_for_window_id(window_id)) is None or group.float_drag_offset == (0, 0):
            return
        box = self.float_box(group)
        group.float_drag_offset = (0, 0)
        if box is None or not self.set_float_box(group, *box):
            self.relayout()

    def drag_resize_target_windows(self, window: Window, x: float, y: float, edges: int) -> WindowResizeDragData:
        if (f := self.windows.float_for_window_id(window.id)) is not None:
            if (box := self.float_box(f)) is None:
                return WindowResizeDragData()
            # Grabbing a floating window focuses and raises it
            if f.focusable:
                self.set_active_window(window)
            else:
                self.raise_float(f)
            return WindowResizeDragData(horizontal_id=window.id, vertical_id=window.id, is_float=True, float_edges=edges, float_start=box)
        if (dock := self.windows.dock_for_window_id(window.id)) is None or dock.dock is None:
            return self.current_layout.drag_resize_target_windows(window, x, y, edges, self.windows)
        # A dock has a border only on its inner edge, its outer edges stay put
        edge = dock.dock.edge
        if dock.dock.is_horizontal:
            return WindowResizeDragData(vertical_id=window.id, height_increases_downwards=edge == 'top', is_dock=True)
        return WindowResizeDragData(horizontal_id=window.id, width_increases_rightwards=edge == 'left', is_dock=True)

    def drag_resize_window(self, object_id: int, increment: float, is_horizontal: bool, is_dock: bool = False) -> float:
        if is_dock:
            # The other tabs are re-laid out once, when the drag ends, see drag_resize_ended()
            dock = self.windows.dock_for_window_id(object_id)
            return 0 if dock is None else self.resize_dock(dock, increment, relayout_other_tabs=False)
        if resized := self.current_layout.drag_resize_window(self.windows, object_id, increment, is_horizontal):
            self.relayout()
        return resized

    def drag_resize_ended(self, data: WindowResizeDragData) -> None:
        if data.is_dock:
            for wid in (data.horizontal_id, data.vertical_id):
                if wid is not None and (dock := self.windows.dock_for_window_id(wid)) is not None and self.windows.is_os_window_dock(dock):
                    self.os_window_docks_changed()
                    break

    @ac(
        'win',
        """
        Resize the active window by the specified amount

        See :ref:`window_resizing` for details.
        """,
    )
    def resize_window(self, quality: str, increment: int) -> None:
        if quality == 'reset':
            self.reset_window_sizes()
            return
        if increment < 1:
            raise ValueError(increment)
        w = self.active_window
        if w is None:
            return
        if quality.startswith('towards_'):
            horizontal = quality in ('towards_left', 'towards_right')
            trailing: EdgeLiteral = 'right' if horizontal else 'bottom'
            leading: EdgeLiteral = 'left' if horizontal else 'top'
            layout = self.current_layout
            edge = trailing if layout.has_resizable_window_edge(self.windows, w.id, trailing) else leading
            if quality in ('towards_left', 'towards_top'):
                increment = -increment
            if layout.modify_size_of_window_edge(self.windows, w.id, edge, increment):
                self.relayout()
                return
        else:
            horizontal = quality in ('wider', 'narrower')
            if quality not in ('wider', 'taller'):
                increment = -increment
            if self.resize_window_by(w.id, increment, horizontal) is None:
                return
        if get_options().enable_audio_bell:
            ring_bell(self.os_window_id)

    @ac('win', 'Reset window sizes undoing any dynamic resizing of windows')
    def reset_window_sizes(self) -> None:
        if self.current_layout.remove_all_biases():
            self.relayout()

    @ac('lay', 'Perform a layout specific action. See :doc:`layouts` for details')
    def layout_action(self, action_name: str, args: Sequence[str]) -> None:
        # Layouts only know about normal windows, not docked ones
        ret = None if self.windows.active_attached is not None else self.current_layout.layout_action(action_name, args, self.windows)
        if ret is None:
            if get_options().enable_audio_bell:
                ring_bell(self.os_window_id)
            return
        self.relayout()

    def launch_child(
        self,
        use_shell: bool = False,
        cmd: list[str] | None = None,
        stdin: 'bytes | StdinStream | None' = None,
        cwd_from: CwdRequest | None = None,
        cwd: str | None = None,
        env: dict[str, str] | None = None,
        is_clone_launch: str = '',
        add_listen_on_env_var: bool = True,
        hold: bool = False,
        pass_fds: tuple[int, ...] = (),
        remote_control_fd: int = -1,
        process_exit_token_fd: int = -1,
        hold_after_ssh: bool = False,
        startup_command_via_shell_integration: Sequence[str] | str = (),
        launch_request: LaunchRequest | None = None,
        expand_cwd: bool = True,
        domain: str | None = None,
        domain_window: DomainWindow = DomainWindow(),
    ) -> BaseChild:
        check_for_suitability = True
        runs_on_other_computer = bool(domain) and is_remote_domain(domain or '')
        requested_cwd = cwd or ''
        if cwd_from and (sw := cwd_from.window) is not None and sw.child.remote_domain != (domain if runs_on_other_computer else ''):
            cwd_from = None  # the directory is on a different computer
        if cmd is None:
            if use_shell:
                cmd = resolved_shell(get_options())
                check_for_suitability = False
            else:
                if self.args.args:
                    cmd = list(self.args.args)
                else:
                    cmd = resolved_shell(get_options())
                    check_for_suitability = False
        runs_default_shell = not check_for_suitability
        if check_for_suitability and not runs_on_other_computer:
            old_exe = cmd[0]
            if not os.path.isabs(old_exe):
                actual_exe = which(old_exe)
                old_exe = actual_exe if actual_exe else os.path.abspath(old_exe)
            try:
                is_executable = os.access(old_exe, os.X_OK)
            except OSError:
                pass
            else:
                try:
                    st = os.stat(old_exe)
                except OSError:
                    pass
                else:
                    if stat.S_ISDIR(st.st_mode):
                        cwd, expand_cwd = old_exe, False
                        cmd = resolved_shell(get_options())
                    elif not is_executable:
                        with suppress(OSError):
                            with open(old_exe) as f:
                                if f.read(2) == '#!':
                                    line = f.read(4096).splitlines()[0]
                                    cmd[:0] = shlex_split(line)
                                else:
                                    cmd[:0] = [resolved_shell(get_options())[0]]
                                cmd[0] = which(cmd[0]) or cmd[0]
                                cmd = cmdline_for_hold(cmd)
        fenv: dict[str, str] = {}
        if env:
            fenv.update(env)
        fenv['KITTY_WINDOW_ID'] = str(next_window_id())
        pwid = platform_window_id(self.os_window_id)
        if pwid is not None:
            fenv['WINDOWID'] = str(pwid)
        if not cwd:
            cwd, expand_cwd = self.cwd, not self.cwd_is_expanded
        if runs_on_other_computer:
            cwd, expand_cwd = requested_cwd or '/', False
        shell_cmd = list(cmd)
        child_class: type[BaseChild] = DomainChild if domain else Child
        ans = child_class(
            cmd,
            cwd,
            stdin,
            fenv,
            cwd_from,
            is_clone_launch=is_clone_launch,
            add_listen_on_env_var=add_listen_on_env_var,
            hold=hold,
            pass_fds=pass_fds,
            remote_control_fd=remote_control_fd,
            process_exit_token_fd=process_exit_token_fd,
            hold_after_ssh=hold_after_ssh,
            startup_command_via_shell_integration=startup_command_via_shell_integration,
            launch_request=launch_request,
            expand_cwd=expand_cwd,
        )
        if domain and isinstance(ans, DomainChild):
            ans.domain = get_boss().domains.get(domain)
            ans.domain_group = domain_window.group or DEFAULT_GROUP
            if runs_on_other_computer:
                if not cwd_from:
                    ans.cwd = requested_cwd  # when empty, the daemon chooses it
                # using the cwd of a window can change the command to run the ssh kitten
                ans.runs_default_shell = runs_default_shell and ans.argv == shell_cmd
            if domain_window.uid:
                ans.attach_if_running(domain_window.uid)
        ans.fork()
        return ans

    def _add_window(
        self,
        window: Window,
        location: str | None = None,
        overlay_for: int | None = None,
        overlay_behind: bool = False,
        bias: float | None = None,
        next_to: Window | None = None,
        dock: DockSpec | None = None,
        dock_owner: WindowGroup | None = None,
        os_window_dock: bool = False,
        floating: FloatSpec | None = None,
    ) -> None:
        self.current_layout.add_window(
            self.windows,
            window,
            location,
            overlay_for,
            put_overlay_behind=overlay_behind,
            bias=bias,
            next_to=next_to,
            dock=dock,
            dock_owner=dock_owner,
            os_window_dock=os_window_dock,
            floating=floating,
        )
        if os_window_dock and floating is None:
            self.os_window_docks_changed()
        if overlay_behind and (w := self.active_window):
            set_redirect_keys_to_overlay(self.os_window_id, self.id, w.id, window.id)
            buffer_keys_in_window(self.os_window_id, self.id, window.id, True)
            window.keys_redirected_till_ready_from = w.id
        self.mark_tab_bar_dirty()
        self.relayout()

    def new_window(
        self,
        use_shell: bool = True,
        cmd: list[str] | None = None,
        stdin: 'bytes | StdinStream | None' = None,
        override_title: str | None = None,
        cwd_from: CwdRequest | None = None,
        cwd: str | None = None,
        overlay_for: int | None = None,
        env: dict[str, str] | None = None,
        location: str | None = None,
        copy_colors_from: Window | None = None,
        allow_remote_control: bool = False,
        marker: str | None = None,
        watchers: Watchers | None = None,
        overlay_behind: bool = False,
        is_clone_launch: str = '',
        remote_control_passwords: dict[str, Sequence[str]] | None = None,
        hold: bool = False,
        bias: float | None = None,
        pass_fds: tuple[int, ...] = (),
        remote_control_fd: int = -1,
        process_exit_token_fd: int = -1,
        next_to: Window | None = None,
        hold_after_ssh: bool = False,
        startup_command_via_shell_integration: Sequence[str] | str = (),
        dock: DockSpec | None = None,
        dock_owner: WindowGroup | None = None,
        restored_scrollback: bytes = b'',
        os_window_dock: bool = False,
        launch_request: LaunchRequest | None = None,
        expand_cwd: bool = True,
        floating: FloatSpec | None = None,
        domain: str | None = None,
        domain_window: DomainWindow = DomainWindow(),
    ) -> Window:
        """
        Create a new window. When dock is specified, the window is docked to
        dock_owner, or if dock_owner is None, to the OS window if os_window_dock
        is True, otherwise to the tab. Docking to the OS window requires this
        tab to host the OS window docks, see TabManager.host_os_window_docks_in().
        When floating is specified, the window floats over dock_owner, the OS
        window or the tab, in the same way. A floating window with floating.modal
        is a popup that keeps the focus and the input until it is closed, see
        Window.is_modal_popup. While a session is being loaded into this tab, it
        is made modal only once all the windows of the session are created, see
        startup().
        domain is the address of the domain whose daemon runs the program, or
        empty for none. When it is None, windows the user asked for are created
        in the domain of the window their working directory is taken from.
        domain_window is the group in the domain, the default one if empty, and
        optionally a window in it to use instead of running the program, if it still exists.
        """
        if domain is None and launch_request is not None and cwd_from and (sw := cwd_from.window) is not None:
            domain, domain_window = sw.child.domain_address, DomainWindow(sw.child.domain_group)
        cs = WindowCreationSpec(
            use_shell=use_shell,
            cmd=cmd,
            has_stdin=bool(stdin),
            override_title=override_title,
            cwd_from=cwd_from,
            cwd=cwd,
            overlay_for=overlay_for,
            env=None if env is None else tuple(env.items()),
            location=location,
            copy_colors_from=None if copy_colors_from is None else copy_colors_from.id,
            allow_remote_control=allow_remote_control,
            remote_control_passwords=None if remote_control_passwords is None else remote_control_passwords.copy(),
            marker=marker,
            overlay_behind=overlay_behind,
            is_clone_launch=is_clone_launch,
            hold=hold,
            bias=bias,
            hold_after_ssh=hold_after_ssh,
            domain=domain or '',
        )
        get_boss().ensure_room_for_child()
        child = self.launch_child(
            use_shell=use_shell,
            cmd=cmd,
            stdin=stdin,
            cwd_from=cwd_from,
            cwd=cwd,
            env=env,
            is_clone_launch=is_clone_launch,
            add_listen_on_env_var=False if allow_remote_control and remote_control_passwords else True,
            hold=hold,
            pass_fds=pass_fds,
            remote_control_fd=remote_control_fd,
            process_exit_token_fd=process_exit_token_fd,
            hold_after_ssh=hold_after_ssh,
            startup_command_via_shell_integration=startup_command_via_shell_integration,
            launch_request=launch_request,
            expand_cwd=expand_cwd,
            domain=domain,
            domain_window=domain_window,
        )
        window = Window(
            self,
            child,
            self.args,
            override_title=override_title,
            copy_colors_from=copy_colors_from,
            watchers=watchers,
            allow_remote_control=allow_remote_control,
            remote_control_passwords=remote_control_passwords,
        )
        window.creation_spec = cs
        window.restored_scrollback = restored_scrollback
        if copy_colors_from is not None and overlay_for is not None and (under := self.windows.id_map.get(overlay_for)) is not None:
            if under is not copy_colors_from:
                window.show_domain_colors_of(under)
        # Before adding the window, so that it can take the focus from another modal popup
        self.init_modal_state(window, floating, overlay_for)
        # Must add child before laying out so that resize_pty succeeds
        get_boss().add_child(window)
        self._add_window(
            window,
            location=location,
            overlay_for=overlay_for,
            overlay_behind=overlay_behind,
            bias=bias,
            next_to=next_to,
            dock=dock,
            dock_owner=dock_owner,
            os_window_dock=os_window_dock,
            floating=floating,
        )
        if marker:
            try:
                window.set_marker(marker)
            except Exception:
                import traceback

                traceback.print_exc()
        return window

    def add_domain_window(
        self,
        child: BaseChild,
        override_title: str | None = None,
        overlay_for: int | None = None,
        dock: DockSpec | None = None,
        dock_owner: WindowGroup | None = None,
        os_window_dock: bool = False,
        floating: FloatSpec | None = None,
    ) -> Window:
        "Create a window for a program that is already running in a domain, see new_window() for the arguments"
        get_boss().ensure_room_for_child()
        window = Window(self, child, self.args, override_title=override_title)
        window.creation_spec = WindowCreationSpec(use_shell=False, cmd=list(child.unmodified_argv), override_title=override_title, domain=child.domain_address)
        self.init_modal_state(window, floating, overlay_for)
        get_boss().add_child(window)
        self._add_window(window, overlay_for=overlay_for, dock=dock, dock_owner=dock_owner, os_window_dock=os_window_dock, floating=floating)
        return window

    @contextmanager
    def restoring_layout(self, layout: str, enabled_layouts: Sequence[str], layout_state: dict[str, Any]) -> Generator[None, None, None]:
        "Set the layout of this tab, restoring its state once the windows have been created in the context"
        self.allow_relayouts = False
        try:
            self.enabled_layouts = list(enabled_layouts)
            self._set_current_layout(layout)
            self._last_used_layout = None
            yield
            if layout_state:
                self.unserialize_layout_state_from_session(layout_state)
        finally:
            self.allow_relayouts = True
            self.relayout()

    def new_special_window(
        self,
        special_window: SpecialWindowInstance,
        location: str | None = None,
        copy_colors_from: Window | None = None,
        allow_remote_control: bool = False,
        remote_control_passwords: dict[str, Sequence[str]] | None = None,
        pass_fds: tuple[int, ...] = (),
        remote_control_fd: int = -1,
        floating: FloatSpec | None = None,
        dock_owner: WindowGroup | None = None,
        os_window_dock: bool = False,
    ) -> Window:
        ans = self.new_window(
            use_shell=special_window.use_shell,
            domain=special_window.inherit.domain,
            domain_window=special_window.inherit.domain_window,
            cmd=special_window.cmd,
            stdin=special_window.stdin,
            override_title=special_window.override_title,
            cwd_from=special_window.cwd_from,
            cwd=special_window.cwd,
            overlay_for=special_window.overlay_for,
            env=special_window.env,
            location=location,
            copy_colors_from=copy_colors_from,
            allow_remote_control=allow_remote_control,
            watchers=special_window.watchers,
            overlay_behind=special_window.overlay_behind,
            hold=special_window.hold,
            remote_control_passwords=remote_control_passwords,
            pass_fds=pass_fds,
            remote_control_fd=remote_control_fd,
            launch_request=special_window.launch_request,
            floating=floating,
            dock_owner=dock_owner,
            os_window_dock=os_window_dock,
        )
        if special_window.text_from and (source := get_boss().window_id_map.get(special_window.text_from)) is not None:
            ans.set_text_source(source)
        return ans

    @ac('win', 'Close all windows in the tab other than the currently active window')
    def close_other_windows_in_tab(self) -> None:
        if len(self.windows) > 1:
            active_window = self.active_window
            keep = {active_window.id} if active_window is not None else set()
            if active_window is not None and self.windows.active_attached is not None and not self.windows.is_in_os_window_scope(active_window):
                # The active dock or float would be closed along with its owner or
                # the last normal window, so keep the normal window it is attached
                # to, or for a tab dock or float, the active normal window.
                if (host := self.windows.active_main_window) is not None:
                    keep.add(host.id)
            # The OS window docks and floats do not belong to this tab
            removed = False
            for window in tuple(self.windows.iter_tab_windows()):
                if window.id not in keep:
                    self.remove_window(window, do_post_removal_update=False)
                    removed = True
            if removed:
                self.post_window_removal_update()

    def move_window_to_top_of_group(self, window: Window) -> bool:
        return self.windows.move_window_to_top_of_group(window)

    def overlay_parent(self, window: Window) -> Window | None:
        prev: Window | None = None
        for x in self.windows.windows_in_group_of(window):
            if x is window:
                break
            prev = x
        return prev

    def remove_window(self, window: Window, destroy: bool = True, do_post_removal_update: bool = True) -> None:
        had_normal_windows = bool(self.windows.groups)
        orphans_before = list(self.windows.orphaned_docks)
        num_os_window_docks = len(self.windows.os_window_docks)
        had_tab_windows = self.windows.has_tab_windows
        session_name = window.effective_session_name
        self.windows.remove_window(window)
        if had_tab_windows and not self.windows.has_tab_windows:
            self.emptied_session_name = session_name
        if num_os_window_docks != len(self.windows.os_window_docks):
            self.os_window_docks_changed()
        if destroy:
            remove_window(self.os_window_id, self.id, window.id)
        else:
            detach_window(self.os_window_id, self.id, window.id)
        # Docks and floats go away with whatever they are attached to. If a float
        # was promoted to a normal window, the tab still has a normal window.
        doomed = [w for d in self.windows.orphaned_docks if d not in orphans_before for w in d]
        if had_normal_windows and not self.windows.groups:
            doomed.extend(w for d in chain(self.windows.tab_docks, self.windows.tab_floats) for w in d)
        if doomed:
            boss = get_boss()
            for w in doomed:
                boss.mark_window_for_close(w)
        if do_post_removal_update:
            self.post_window_removal_update()

    def post_window_removal_update(self) -> None:
        self.mark_tab_bar_dirty()
        self.relayout()  # prunes the closed window from the layout's internal tree
        # equalize_on_close rebalances the pruned tree, requiring a second relayout
        if self.current_layout.on_window_removed(self.windows):
            self.relayout()
        # The C code must know the new title window before the OS window title is updated
        self.sync_active_window()
        if (tw := self.title_window) is not None:
            self.title_changed(tw)

    def detach_window(self, window: Window) -> DetachedGroup:
        """
        Remove the group containing window from this tab, along with its docks and floats.
        A docked or floating group becomes a normal group when re-attached.
        """
        group = self.windows.group_for_window(window)
        windows = tuple(self.windows.windows_in_group_of(window))
        if group is not None and group.floating is not None:
            # A floating group becomes a normal group, which cannot be modal
            for w in windows:
                w.is_modal_popup = False
        docks: list[tuple[DockSpec, tuple[Window, ...]]] = []
        floats: list[tuple[FloatSpec, tuple[Window, ...]]] = []
        if group is not None and not group.is_attached:
            for d in tuple(group.docks):
                dock_windows = tuple(d)
                for w in reversed(dock_windows):
                    self.remove_window(w, destroy=False, do_post_removal_update=False)
                if d.dock is not None:
                    docks.append((d.dock, dock_windows))
            for f in tuple(group.floats):
                float_windows = tuple(f)
                for w in reversed(float_windows):
                    self.remove_window(w, destroy=False, do_post_removal_update=False)
                if f.floating is not None:
                    floats.append((f.floating, float_windows))
        for w in reversed(windows):
            self.remove_window(w, destroy=False, do_post_removal_update=False)
        self.post_window_removal_update()
        return DetachedGroup(windows, tuple(docks), tuple(floats))

    def _take_ownership_of_window(self, window: Window) -> None:
        window.change_tab(self)
        attach_window(self.os_window_id, self.id, window.id)

    def attach_window(self, window: Window, overlay_for: int | None = None) -> None:
        self._take_ownership_of_window(window)
        self._add_window(window, overlay_for=overlay_for)

    def attach_window_at_edge(self, window: Window, next_to: Window, horizontal: bool, after: bool) -> None:
        "Attach window as a new split at the specified edge of next_to, which must already be in this tab"
        self._take_ownership_of_window(window)
        # Create the group already in its final position and then let the layout
        # place it. Adding it at the layout's default location and moving it
        # afterwards would perturb the existing split proportions.
        self.windows.add_window(window, next_to=next_to, before=not after)
        self.current_layout.insert_window_next_to(self.windows, window, next_to, horizontal, after)
        self.mark_tab_bar_dirty()
        self.relayout()

    def attach_windows(self, windows: Iterable[Window] | DetachedGroup, *, next_to: Window | None = None, horizontal: bool = True, after: bool = True) -> None:
        docks: Sequence[tuple[DockSpec, tuple[Window, ...]]] = ()
        floats: Sequence[tuple[FloatSpec, tuple[Window, ...]]] = ()
        if isinstance(windows, DetachedGroup):
            windows, docks, floats = windows.windows, windows.docks, windows.floats
        if next_to is not None:
            next_to = self.windows.main_window_for(next_to)
        overlay_for: int | None = None
        for window in windows:
            if overlay_for is None and next_to is not None:
                self.attach_window_at_edge(window, next_to, horizontal, after)
            else:
                self.attach_window(window, overlay_for)
            overlay_for = window.id
        if (docks or floats) and overlay_for is not None and (owner := self.windows.group_for_window(overlay_for)) is not None:
            attached: list[tuple[DockSpec | None, FloatSpec | None, tuple[Window, ...]]] = [(spec, None, ws) for spec, ws in docks]
            attached.extend((None, spec, ws) for spec, ws in floats)
            for dock_spec, float_spec, attached_windows in attached:
                attached_overlay_for: int | None = None
                for window in attached_windows:
                    self._take_ownership_of_window(window)
                    if attached_overlay_for is None:
                        self._add_window(window, dock=dock_spec, dock_owner=owner, floating=float_spec)
                    else:
                        self._add_window(window, overlay_for=attached_overlay_for)
                    attached_overlay_for = window.id
            self.set_active_window(overlay_for)

    def set_active_window(self, x: Window | int, for_keep_focus: Window | None = None) -> None:
        if (w := self.windows.window_for_id(x) if isinstance(x, int) else x) is not None:
            if self.windows.focus_blocked_by_modal(self.windows.group_for_window(w)):
                # Do not raise or show floats either, they could cover the modal popup
                return
            if (f := self.windows.float_for_window_id(w.id)) is not None and f.floating is not None and f.floating.hidden:
                # Focusing a hidden floating window, for instance with kitten @ focus-window, shows it
                self.set_float_hidden(w, False)
            self.windows.set_active_window_group_for(w, for_keep_focus=for_keep_focus)
            self.windows.move_window_to_top_of_group(w)
            # Focusing a floating window raises it, even when it already had the focus
            if f is not None:
                self.raise_float(f)

    def raise_float(self, group: WindowGroup) -> bool:
        "Raise a floating group above the other floats in its container, see WindowList.raise_float(). Returns True if it was raised."
        if self.windows.raise_float(group):
            self.update_floating_windows()
            self.relayout_borders()
            return True
        return False

    def get_nth_window(self, n: int) -> Window | None:
        if self.windows:
            return self.current_layout.nth_window(self.windows, n)
        return None

    @ac(
        'win',
        """
        Focus the nth window if positive or the previously active windows if negative. When the number is larger
        than the number of windows focus the last window. For example::

            # focus the previously active window
            map ctrl+p nth_window -1
            # focus the first window
            map ctrl+1 nth_window 0
        """,
    )
    def nth_window(self, num: int = 0) -> None:
        if self.windows:
            if num < 0:
                self.windows.make_previous_group_active(-num)
            elif self.windows.num_groups:
                self.current_layout.activate_nth_window(self.windows, min(num, self.windows.num_groups - 1))
            self.relayout_borders()

    @ac('win', 'Focus the first window')
    def first_window(self) -> None:
        self.nth_window(0)

    @ac('win', 'Focus the second window')
    def second_window(self) -> None:
        self.nth_window(1)

    @ac('win', 'Focus the third window')
    def third_window(self) -> None:
        self.nth_window(2)

    @ac('win', 'Focus the fourth window')
    def fourth_window(self) -> None:
        self.nth_window(3)

    @ac('win', 'Focus the fifth window')
    def fifth_window(self) -> None:
        self.nth_window(4)

    @ac('win', 'Focus the sixth window')
    def sixth_window(self) -> None:
        self.nth_window(5)

    @ac('win', 'Focus the seventh window')
    def seventh_window(self) -> None:
        self.nth_window(6)

    @ac('win', 'Focus the eighth window')
    def eighth_window(self) -> None:
        self.nth_window(7)

    @ac('win', 'Focus the ninth window')
    def ninth_window(self) -> None:
        self.nth_window(8)

    @ac('win', 'Focus the tenth window')
    def tenth_window(self) -> None:
        self.nth_window(9)

    def _next_window(self, delta: int = 1) -> None:
        if len(self.windows) > 1:
            self.current_layout.next_window(self.windows, delta)
            self.relayout_borders()

    @ac('win', 'Focus the next window in the current tab. Does not traverse overlay windows.')
    def next_window(self) -> None:
        self._next_window()

    @ac('win', 'Focus the previous window in the current tab. Does not traverse overlay windows.')
    def previous_window(self) -> None:
        self._next_window(-1)

    prev_window = previous_window

    def most_recent_group(self, groups: Sequence[int]) -> int | None:
        groups_set = frozenset(groups)

        for window_id in reversed(self.windows.active_window_history):
            group = self.windows.group_for_window(window_id)
            if group and group.id in groups_set:
                return group.id

        if groups:
            return groups[0]
        return None

    def nth_active_window_id(self, n: int = 0) -> int:
        if n <= 0:
            return self.active_window.id if self.active_window else 0
        ids = tuple(reversed(self.windows.active_window_history))
        return ids[min(n - 1, len(ids) - 1)] if ids else 0

    def neighboring_group_id(self, which: EdgeLiteral) -> int | None:
        neighbors = self.current_layout.neighbors(self.windows)
        candidates = neighbors.get(which)
        if candidates:
            return self.most_recent_group(candidates)
        return None

    @ac(
        'win',
        """
        Focus the neighboring window in the current tab

        For example::

            map ctrl+left neighboring_window left
            map ctrl+down neighboring_window bottom
        """,
    )
    def neighboring_window(self, which: EdgeLiteral) -> None:
        neighbor = self.neighboring_group_id(which)
        if neighbor:
            self.windows.set_active_group(neighbor)

    @ac(
        'win',
        """
        Move the window in the specified direction

        For example::

            map ctrl+left move_window left
            map ctrl+down move_window bottom
        """,
    )
    def move_window(self, delta: EdgeLiteral | int = 1) -> None:
        if (f := self.windows.active_float) is not None:
            # Floating windows are moved by a cell in the specified direction
            if isinstance(delta, str) and (box := self.float_box(f)) is not None:
                x, y, width, height = box
                dx, dy = {'left': (-1, 0), 'right': (1, 0), 'top': (0, -1), 'bottom': (0, 1)}.get(delta, (0, 0))
                self.set_float_box(f, x + dx, y + dy, width, height)
            return
        if isinstance(delta, int):
            if self.current_layout.move_window(self.windows, delta):
                self.relayout()
        elif isinstance(delta, str):
            neighbor = self.neighboring_group_id(delta)
            if neighbor:
                if self.current_layout.move_window_to_group(self.windows, neighbor):
                    self.relayout()

    def swap_active_window_with(self, window_id: int) -> None:
        group = self.windows.group_for_window(window_id)
        if group is not None:
            w = self.active_window
            if w is not None and w.id != window_id:
                if self.current_layout.move_window_to_group(self.windows, group.id):
                    self.relayout()

    @property
    def all_window_ids_except_active_window(self) -> set[int]:
        all_window_ids = {w.id for w in self}
        aw = self.active_window
        if aw is not None:
            all_window_ids.discard(aw.id)
        return all_window_ids

    @ac(
        'win',
        """
        Focus a visible window by pressing the number of the window. Window numbers are displayed
        over the windows for easy selection in this mode. When a number would be covered by
        a floating window, or a window would have no number, the window is chosen from a
        list of window titles instead. See :opt:`visual_window_select_characters`.
        """,
    )
    def focus_visible_window(self) -> None:
        def callback(tab: Tab | None, window: Window | None) -> None:
            if tab and window:
                tab.set_active_window(window)

        get_boss().visual_window_select_action(self, callback, 'Choose window to switch to', only_window_ids=self.all_window_ids_except_active_window)

    @ac('win', 'Swap the current window with another window in the current tab, selected visually. See :opt:`visual_window_select_characters`')
    def swap_with_window(self) -> None:
        def callback(tab: Tab | None, window: Window | None) -> None:
            if tab and window:
                tab.swap_active_window_with(window.id)

        docked = {w.id for g in self.windows.iter_attached_groups() for w in g}
        get_boss().visual_window_select_action(self, callback, 'Choose window to swap with', only_window_ids=self.all_window_ids_except_active_window - docked)

    @ac(
        'win',
        """
        Switch the keyboard focus between the floating windows and the other windows in the tab

        When a floating window has the focus, the focus moves to the window that
        last had it, otherwise to the topmost visible floating window that can be focused.
        See :ref:`floats`.
        """,
    )
    def toggle_float_focus(self) -> None:
        if self.windows.active_float is not None:
            # Focusing a float makes its owner the active normal group, which
            # need not be the window that had the focus before, so use the history
            candidates = {g.id: g for g in self.windows.groups}
            candidates.update((g.id, g) for g in self.windows.iter_dock_groups() if g.focusable)
            for gid in reversed(self.windows.active_group_history):
                if (g := candidates.get(gid)) is not None:
                    self.windows.set_active_group(g.id)
                    return
            self.windows.set_active_group_idx(self.windows.active_group_idx)
            return
        for g in reversed(tuple(self.windows.iter_float_groups(only_visible=True))):
            if g.focusable:
                self.windows.set_active_group(g.id)
                break

    def visual_select_chars_covered(self, windows: Iterable[Window]) -> bool:
        "True if floating windows cover the character of any of the windows when selecting windows visually, see WindowList.visual_select_chars_covered()"
        cw, ch = cell_size_for_window(self.os_window_id)
        return self.windows.visual_select_chars_covered(windows, cw, ch)

    def focus_nth_next_float(self, delta: int) -> bool:
        """
        Focus and raise the floating window delta places after the focused one,
        in the order they were added to the tab, wrapping around. When no floating window has the
        focus, focus the first one for a positive delta and the last one
        otherwise. Only visible floating windows that can be focused count.
        Returns True if the focus or the stacking order changed.
        """
        floats = sorted((g for g in self.windows.iter_float_groups(only_visible=True) if g.focusable), key=lambda g: g.id)
        if not floats:
            return False
        if (active := self.windows.active_float) is not None and active in floats:
            target = floats[(floats.index(active) + delta) % len(floats)]
        else:
            target = floats[0 if delta > 0 else -1]
        if self.windows.focus_blocked_by_modal(target):
            return False
        changed = self.windows.set_active_group(target.id)
        # Focusing does not raise a float that already has the focus
        return self.raise_float(target) or changed

    @ac(
        'win',
        """
        Focus the next floating window in the tab

        Cycles through the visible floating windows that can be focused, in the
        order they were added to the tab, raising each one. When no floating window has
        the focus, focuses the first one. See :ref:`floats`.
        """,
    )
    def next_float(self) -> None:
        self.focus_nth_next_float(1)

    @ac(
        'win',
        """
        Focus the previous floating window in the tab

        Cycles through the visible floating windows that can be focused, in the
        reverse of the order they were added to the tab, raising each one. When no
        floating window has the focus, focuses the last one. See :ref:`floats`.
        """,
    )
    def previous_float(self) -> None:
        self.focus_nth_next_float(-1)

    def set_float_spec(self, window: Window, spec: FloatSpec) -> bool:
        """
        Change the placement and appearance of a floating window. Showing it
        focuses it, hiding it moves the focus to the previously active window.
        Returns True if anything changed.
        """
        if (group := self.windows.float_for_window_id(window.id)) is None or (current := group.floating) is None or spec == current:
            return False
        group.floating = spec._replace(hidden=current.hidden, modal=current.modal)
        if spec.placement != current.placement:
            group.cascade_pending = True
        if not spec.focusable and self.windows.active_float is group:
            # A window that can no longer be focused gives the focus back
            self.windows.make_previous_group_active()
        self.windows.set_float_hidden(group, spec.hidden)
        self.relayout()
        return True

    def set_float_hidden(self, window: Window, hidden: bool) -> bool:
        "Hide or show the floating window, returns True if it was changed"
        if (group := self.windows.float_for_window_id(window.id)) is None or not self.windows.set_float_hidden(group, hidden):
            return False
        self.relayout()
        return True

    @ac('win', 'Move active window to the top (make it the first window)')
    def move_window_to_top(self) -> None:
        n = self.windows.active_group_idx
        if n > 0:
            self.move_window(-n)

    @ac('win', 'Move active window forward (swap it with the next window)')
    def move_window_forward(self) -> None:
        self.move_window()

    @ac('win', 'Move active window backward (swap it with the previous window)')
    def move_window_backward(self) -> None:
        self.move_window(-1)

    def list_windows(self, self_window: Window | None = None, window_filter: Callable[[Window], bool] | None = None) -> Generator[WindowDict, None, None]:
        active_window = self.active_window
        cl = self.current_layout
        for w in self:
            if window_filter is None or window_filter(w):
                yield w.as_dict(
                    is_active=w is active_window,
                    is_focused=w.os_window_id == current_focused_os_window_id() and w is active_window,
                    is_self=w is self_window,
                    neighbors_map=cl.neighbors_for_any_window(w, self.windows),
                )

    def list_groups(self) -> list[dict[str, Any]]:
        return [g.as_simple_dict() for g in self.windows.groups] + [g.as_simple_dict() for g in self.windows.iter_attached_groups()]

    def matches_query(
        self, field: str, query: str, active_tab_manager: Optional['TabManager'] = None, active_session: str = '', most_recent_session: str = ''
    ) -> bool:
        match field:
            case 'title':
                return re.search(query, self.effective_title) is not None
            case 'id':
                return query == str(self.id)
            case 'window_id' | 'window_title':
                field = field.partition('_')[-1]
                for w in self:
                    if w.matches_query(field, query):
                        return True
                return False
            case 'pid' | 'cwd' | 'cmdline' | 'var' | 'env' | 'domain':
                for w in self:
                    if w.matches_query(field, query):
                        return True
                return False
            case 'index' | 'recent':
                if active_tab_manager and len(active_tab_manager.tabs):
                    try:
                        q = int(query)
                    except Exception:
                        return False
                    if field == 'recent':
                        return self is active_tab_manager.nth_active_tab(q)
                    idx = (q + len(active_tab_manager.tabs)) % len(active_tab_manager.tabs)
                    return active_tab_manager.tabs[idx] is self
                return False
            case 'state':
                match query:
                    case 'active':
                        tm = self.tab_manager_ref()
                        return tm is not None and self is tm.active_tab
                    case 'focused':
                        return active_tab_manager is not None and self is active_tab_manager.active_tab and self.os_window_id == last_focused_os_window_id()
                    case 'needs_attention':
                        for w in self:
                            if w.needs_attention:
                                return True
                    case 'parent_active':
                        return active_tab_manager is not None and self.tab_manager_ref() is active_tab_manager
                    case 'parent_focused':
                        return (
                            active_tab_manager is not None and self.tab_manager_ref() is active_tab_manager and self.os_window_id == last_focused_os_window_id()
                        )
                    case 'focused_os_window':
                        return self.os_window_id == last_focused_os_window_id()
                return False
            case 'session':
                match query:
                    case '.':
                        return self.created_in_session_name == active_session
                    case '~':
                        return self.created_in_session_name == active_session or self.created_in_session_name == most_recent_session
                return re.search(query, self.created_in_session_name) is not None
        return False

    def __iter__(self) -> Iterator[Window]:
        return iter(self.windows)

    def __len__(self) -> int:
        return len(self.windows)

    @property
    def num_window_groups(self) -> int:
        return self.windows.num_groups

    @property
    def active_session_name(self) -> str:
        w = self.active_window
        return '' if w is None else w.effective_session_name

    def __contains__(self, window: Window) -> bool:
        return window in self.windows

    def destroy(self, close_event: CloseEvent | None = None) -> None:
        evict_cached_layouts(self.id)
        for w in self.windows:
            w.destroy(close_event)
        self.windows = WindowList(self, self.windows.os_window_docks, self.windows.os_window_floats)

    def __repr__(self) -> str:
        return f'Tab(title={self.effective_title}, id={self.id})'

    def make_active(self) -> None:
        tm = self.tab_manager_ref()
        if tm is not None:
            tm.set_active_tab(self)

    def swap_windows(self, window_a: Window, window_b: Window) -> None:
        if (wg_b := self.windows.group_for_window(window_b)) is None:
            return
        with get_boss().suppress_focus_change_events():
            self.windows.set_active_window_group_for(window_a)
            self.current_layout.move_window_to_group(self.windows, wg_b.id)
            self.relayout()


# }}}


class TabBeingDropped(NamedTuple):
    tab_id: int
    tab_ids: Sequence[int] = ()


class DragHover(NamedTuple):
    "A tab to be switched to once the pointer has rested on it for a while during a drag"

    tab_id: int
    source_id: int  # The id of the window or tab being dragged
    source_is_window: bool
    deadline: float
    timer: int


DropDirection = Literal['left', 'right', 'top', 'bottom']
quadrant_for_direction: dict[DropDirection, int] = {'left': 1, 'right': 2, 'top': 3, 'bottom': 4}
SWAP_QUADRANT = 5  # the whole window and its title bar are highlighted
WHOLE_WINDOW_QUADRANT = 6


class WindowBeingDropped(NamedTuple):
    window_id: int  # the window whose title bar is currently highlighted as a drop target
    quadrant: int = 0  # 0=none, 1=left, 2=right, 3=top, 4=bottom, 5=full+titlebar, 6=full
    # The edge of window_id the dragged window will be inserted at, None for quadrant 5 (swap).
    # Needed because quadrant 6 highlights the whole window but still inserts directionally.
    direction: DropDirection | None = None


class TabManager:  # {{{
    confirm_close_window_id: int = 0
    # The ids of the modal windows created while a session is loaded, see Tab.startup()
    deferred_modal_window_ids: list[int] | None = None
    # Set when the user confirmed closing this OS window
    close_confirmed: bool = False
    num_of_windows_with_progress: int = 0
    total_progress: int = 0
    has_indeterminate_progress: bool = False
    tab_being_dropped: TabBeingDropped | None = None
    window_being_dropped: WindowBeingDropped | None = None
    # See Domains.save_layout_of()
    domain_layout_id: str = ''
    domain_layout_geometry: 'Geometry | None' = None
    window_drag_target_tab_id: int = 0
    window_drag_over_me: bool = False
    drag_hover: DragHover | None = None
    drag_hover_delay: float = 0.6
    tab_drag_focus_before_hover: int = 0
    tab_drag_history_before_hover: tuple[int, ...] = ()

    def __init__(self, os_window_id: int, args: CLIOptions, wm_class: str, wm_name: str, startup_session: SessionType | None = None):
        self.os_window_id = os_window_id
        self.wm_class = wm_class
        self.created_in_session_name = startup_session.session_name if startup_session else ''
        self.recent_tab_bar_mouse_events = MouseEvents()
        self.recent_title_bar_mouse_events = MouseEvents()
        self.wm_name = wm_name
        self.args = args
        self.tab_bar_hidden = get_options().tab_bar_style == 'hidden'
        self.tabs: list[Tab] = []
        self.active_tab_history: Deque[int] = deque()
        self.tab_bar = TabBar(self.os_window_id)
        self._active_tab_idx = 0
        # The groups docked to the edges of this OS window, outermost first.
        # They are shared by all its tabs, but their windows are present only in
        # the host tab, which is kept equal to the active tab, see sync_os_window_docks()
        self.os_window_docks: list[WindowGroup] = []
        # The groups floating over this OS window, bottommost first. They are
        # hosted together with the OS window docks.
        self.os_window_floats: list[WindowGroup] = []
        self._os_window_docks_host: weakref.ReferenceType[Tab] | None = None
        # True when the windows of the OS window docks are in no tab, see park_os_window_docks()
        self._os_window_docks_parked = False

        if startup_session is not None:
            self.add_tabs_from_session(startup_session)

    @update_tab_bar_visibility
    def add_tabs_from_session(self, session: SessionType, session_name: str = '') -> None:
        active_tab = self.active_tab
        added_tabs = []
        for i, t in enumerate(session.tabs):
            tab = Tab(self, session_tab=t, session_name=session_name or self.created_in_session_name)
            self.tabs.append(tab)
            added_tabs.append(tab)
            if i == session.active_tab_idx:
                active_tab = tab

        # Handle focus_tab_spec if specified
        if session.focus_tab_spec is not None:
            spec = session.focus_tab_spec.strip()
            # Try to parse as a plain number (index)
            try:
                idx = int(spec)
                # Clamp to valid range
                idx = max(0, min(idx, len(added_tabs) - 1))
                active_tab = added_tabs[idx]
            except ValueError:
                # Not a plain number, treat as match expression
                boss = get_boss()
                matched_tabs = list(boss.match_tabs(spec, self.tabs))
                if matched_tabs:
                    active_tab = matched_tabs[0]

        if active_tab is not None:
            idx = self.tabs.index(active_tab)
            # Moves the OS window docks and floats into the active tab
            self._set_active_tab(idx)
        self.apply_session_os_window_focus(added_tabs)
        if active_tab is not None:
            # We need to update last_focused_at so that switch_to_session is
            # called after the session is created respects the result of
            # focus_tab.
            if (at := self.active_tab) and (w := at.active_window):
                w.last_focused_at = monotonic()
        active_tab = self.active_tab
        for tab in added_tabs:
            w = tab.active_window
            for q in tab:
                q.focus_changed(w is q and tab is active_tab)
        if num := sum(tab.num_of_windows_not_created for tab in added_tabs):
            log_error(f'Not creating {num} windows of the session as there are too many windows')
            for tab in added_tabs:
                if tab.num_of_windows_not_created:
                    # removes the tab, and the OS window, if they are empty
                    get_boss()._cleanup_tab_after_window_removal(tab)

    def apply_session_os_window_focus(self, added_tabs: Sequence[Tab]) -> None:
        """
        Focus the OS window dock or float that a just loaded session focuses in
        the active tab, which now hosts them, see Tab._startup(). Only the tabs
        added by the session are considered, the OS window docks and floats do
        not keep the focus in the other tabs.
        """
        pending = {t.id: t.session_os_window_focus_id for t in added_tabs}
        for t in added_tabs:
            t.session_os_window_focus_id = 0
        if (at := self.active_tab) is None or not (wid := pending.get(at.id, 0)):
            return
        if (w := at.windows.window_for_id(wid)) is not None and (g := at.windows.group_for_window(w)) is not None and g.focusable:
            at.set_active_window(w)

    @property
    def active_tab_idx(self) -> int:
        return self._active_tab_idx

    @active_tab_idx.setter
    def active_tab_idx(self, val: int) -> None:
        new_active_tab_idx = max(0, min(val, len(self.tabs) - 1))
        if new_active_tab_idx == self._active_tab_idx:
            return
        try:
            old_active_tab: Tab | None = self.tabs[self._active_tab_idx]
        except Exception:
            old_active_tab = None
        else:
            assert old_active_tab is not None
            add_active_id_to_history(self.active_tab_history, old_active_tab.id)
        self._active_tab_idx = new_active_tab_idx
        try:
            new_active_tab: Tab | None = self.tabs[self._active_tab_idx]
        except Exception:
            new_active_tab = None
        if old_active_tab is not new_active_tab:
            if old_active_tab is not None:
                w = old_active_tab.active_window
                if w is not None:
                    w.focus_changed(False)
            if new_active_tab is not None:
                w = new_active_tab.active_window
                if w is not None:
                    w.focus_changed(True)

    def refresh_sprite_positions(self) -> None:
        if not self.tab_bar_hidden:
            self.tab_bar.screen.refresh_sprite_positions()

    @property
    def tab_bar_should_be_visible(self) -> bool:
        if self.tab_being_dropped is not None or self.window_drag_over_me:
            return True  # keep tab bar visible in the dest
        count = get_options().tab_bar_min_tabs
        if count < 1:
            return True
        tab_id, drag_started = get_tab_being_dragged()[:2]
        if drag_started and self.tab_for_id(tab_id) is not None:
            return True  # keep tab bar visible in the source
        for t in self.tabs_to_be_shown_in_tab_bar:
            count -= 1
            if count < 1:
                return True
        return count < 1

    def _set_active_tab(self, idx: int, store_in_history: bool = True) -> None:
        if store_in_history:
            self.active_tab_idx = idx
        else:
            self._active_tab_idx = idx
        # Move the OS window docks before telling the C code about the new
        # active tab, so that they are never reported as hidden to the
        # programs running in them
        self.sync_os_window_docks()
        set_active_tab(self.os_window_id, idx)

    @property
    def os_window_docks_host(self) -> Tab | None:
        "The tab containing the windows of the OS window docks"
        return None if self._os_window_docks_host is None else self._os_window_docks_host()

    def host_os_window_docks_in(self, tab: Tab) -> None:
        """
        Move the windows of the OS window docks into tab, which must belong to
        this OS window. No focus change notifications are sent, the docks do
        not have focus in tab after the move.
        """
        host = self.os_window_docks_host
        if host is tab:
            return
        moved: list[Window] = []
        if host is not None:
            moved = host.windows.release_os_window_docks()
            for w in moved:
                if not move_window_to_tab(self.os_window_id, host.id, tab.id, w.id):
                    log_error(f'Failed to move the OS window dock window {w.id} from tab {host.id} to tab {tab.id}, re-attaching it instead')
                    detach_window(self.os_window_id, host.id, w.id)
                    attach_window(self.os_window_id, tab.id, w.id)
            if moved:
                host.sync_active_window()
        elif self._os_window_docks_parked:
            moved = [w for g in chain(self.os_window_docks, self.os_window_floats) for w in g]
            for w in moved:
                attach_window(self.os_window_id, tab.id, w.id)
        self._os_window_docks_parked = False
        self._os_window_docks_host = weakref.ref(tab)
        for w in moved:
            w.change_tab(tab)
        tab.windows.adopt_os_window_docks()
        # A modal OS window float keeps the focus in every tab it is shown in
        if tab.windows.focus_modal_group(notify=False) and tab.active_window is not None:
            tab.sync_active_window()
        if moved:
            # The space for the docks is reserved in every tab, so the other
            # windows in tab are not resized, but the docks need to be placed
            # and the borders and blank areas of tab need to include them
            tab.relayout()

    def park_os_window_docks(self, tab: Tab) -> None:
        """
        Take the windows of the OS window docks out of tab, if it hosts them.
        Used when tab is about to be removed or have its windows replaced. The
        windows are put into the active tab by the next call to sync_os_window_docks().
        """
        if self.os_window_docks_host is not tab:
            return
        self._os_window_docks_host = None
        windows = tab.windows.release_os_window_docks()
        for w in windows:
            detach_window(self.os_window_id, tab.id, w.id)
        self._os_window_docks_parked = bool(windows)

    def make_windows_modal(self, window_ids: Sequence[int]) -> None:
        "Make the specified windows modal, in each tab the topmost shown modal window takes the focus"
        boss = get_boss()
        tabs: dict[int, Tab] = {}
        for wid in window_ids:
            if (w := boss.window_id_map.get(wid)) is not None and (tab := w.tabref()) is not None:
                w.is_modal_popup = True
                tabs[tab.id] = tab
        for tab in tabs.values():
            tab.windows.focus_modal_group()
            # The window may already have had the focus, it no longer supplies the title
            tab.title_window_changed()
            tab.relayout()

    def sync_os_window_docks(self) -> None:
        "Ensure the windows of the OS window docks are in the active tab"
        if (at := self.active_tab) is not None:
            self.host_os_window_docks_in(at)

    def layout_tab_bar(self) -> None:
        # set tab_bar_should_be_visible so that tab_bar.layout() gets correct dimensions
        self.mark_tab_bar_dirty()
        self.tab_bar.layout()

    @property
    def any_window(self) -> Window | None:
        for t in self:
            for w in t:
                return w
        return None

    def mark_tab_bar_dirty(self) -> None:
        should_be_shown = not self.tab_bar_hidden and self.tab_bar_should_be_visible
        mark_tab_bar_dirty(self.os_window_id, should_be_shown)
        get_boss().domains.on_layout_change()
        w = self.active_window or self.any_window
        if w is not None:
            data = {'tab_manager': self}
            boss = get_boss()
            for watcher in global_watchers().on_tab_bar_dirty:
                watcher(boss, w, data)

    def update_tab_bar_data(self) -> None:
        if self.tab_bar.update(self.tab_bar_data):
            for tab in self.tabs:
                tab.relayout_borders()

    def title_changed(self, tab: Tab) -> None:
        self.mark_tab_bar_dirty()
        if tab is self.active_tab:
            sync_os_window_title(self.os_window_id)

    def resize(self, only_tabs: bool = False) -> None:
        if not only_tabs and not self.tab_bar_hidden:
            self.layout_tab_bar()
        # The central region also changes when the tab bar appears or disappears.
        if get_options().multi_key_hint_delay >= 0:
            hints = get_boss().mappings.key_hints
            if hints is not None:
                hints.defer_sync()
        for tab in self.tabs:
            tab.relayout()

    def set_active_tab_idx(self, idx: int) -> None:
        self._set_active_tab(idx)
        tab = self.active_tab
        if tab is not None:
            tab.relayout_borders()
        self.mark_tab_bar_dirty()

    @update_tab_bar_visibility
    def set_active_tab(self, tab: Tab, for_keep_focus: Tab | None = None) -> bool:
        try:
            idx = self.tabs.index(tab)
        except Exception:
            return False
        self.set_active_tab_idx(idx)
        h = self.active_tab_history
        if for_keep_focus and len(h) > 2 and h[-2] == for_keep_focus.id and h[-1] != for_keep_focus.id:
            h.pop()
            h.pop()
        return True

    @property
    def tabs_to_be_shown_in_tab_bar(self) -> Iterable[Tab]:
        f = get_options().tab_bar_filter
        if f:
            at = self.active_tab
            m = frozenset(get_boss().match_tabs(f, all_tabs=self))
            return (t for t in self if t is at or t in m)
        return self.tabs

    def next_tab(self, delta: int = 1) -> None:
        if (len(tabs := tuple(self.tabs_to_be_shown_in_tab_bar))) == len(self.tabs):
            if (num := len(tabs)) > 1:
                self.set_active_tab_idx((self.active_tab_idx + num + delta) % num)
        else:
            num = len(tabs)
            at = self.active_tab
            if at is not None:
                active_idx = tabs.index(at)
                new_active_tab = (active_idx + num + delta) % num
                self.set_active_tab(tabs[new_active_tab])

    def toggle_tab(self, match_expression: str) -> None:
        tabs = set(get_boss().match_tabs(match_expression, all_tabs=self))
        if not tabs:
            get_boss().show_error(_('No matching tab'), _('No tab found matching the expression: {}').format(match_expression))
            return
        if self.active_tab and self.active_tab in tabs:
            self.goto_tab(-1)
        else:
            for x in tabs:
                self.set_active_tab(x)
                break

    def tab_at_location(self, loc: str) -> Tab | None:
        tabs = tuple(self.tabs_to_be_shown_in_tab_bar)
        if loc == 'prev':
            if self.active_tab_history:
                return self.tab_for_id(self.active_tab_history[-1])
        elif loc in ('left', 'right'):
            delta = -1 if loc == 'left' else 1
            if (at := self.active_tab) is not None:
                try:
                    active_idx = tabs.index(at)
                except ValueError:
                    return None
                idx = (len(tabs) + active_idx + delta) % len(tabs)
                return tabs[idx]
        return None

    def goto_tab(self, tab_num: int) -> None:
        tabs = tuple(self.tabs_to_be_shown_in_tab_bar)
        if tab_num >= len(tabs):
            tab_num = max(0, len(tabs) - 1)
        if tab_num >= 0:
            self.set_active_tab(tabs[tab_num])
        elif self.active_tab_history:
            try:
                old_active_tab_id = self.active_tab_history[tab_num]
            except IndexError:
                old_active_tab_id = self.active_tab_history[0]
            if tab := self.tab_for_id(old_active_tab_id):
                self.set_active_tab(tab)

    def nth_active_tab(self, n: int = 0) -> Tab | None:
        if n <= 0:
            return self.active_tab
        tab_ids = tuple(reversed(self.active_tab_history))
        return self.tab_for_id(tab_ids[min(n - 1, len(tab_ids) - 1)]) if tab_ids else None

    def __iter__(self) -> Iterator[Tab]:
        return iter(self.tabs)

    def __len__(self) -> int:
        return len(self.tabs)

    def list_tabs(
        self, self_window: Window | None = None, tab_filter: Callable[[Tab], bool] | None = None, window_filter: Callable[[Window], bool] | None = None
    ) -> Generator[TabDict, None, None]:
        active_tab = self.active_tab
        for tab in self:
            if tab_filter is None or tab_filter(tab):
                windows = list(tab.list_windows(self_window, window_filter))
                if windows:
                    yield {
                        'id': tab.id,
                        'is_focused': tab is active_tab and tab.os_window_id == current_focused_os_window_id(),
                        'is_active': tab is active_tab,
                        'title': tab.name or tab.title,
                        'title_overridden': bool(tab.name),
                        'layout': str(tab.current_layout.name),
                        'layout_state': tab.current_layout.serialize(tab.windows),
                        'layout_opts': tab.current_layout.layout_opts.serialized(),
                        'enabled_layouts': tab.enabled_layouts,
                        'windows': windows,
                        'groups': tab.list_groups(),
                        'active_window_history': list(tab.windows.active_window_history),
                    }

    def serialize_state(self) -> dict[str, Any]:
        return {
            'version': 1,
            'id': self.os_window_id,
            'tabs': [tab.serialize_state() for tab in self],
            'active_tab_idx': self.active_tab_idx,
        }

    def serialize_state_as_session(
        self, session_path: str, matched_windows: frozenset[Window] | None, ser_opts: SaveAsSessionOptions, is_first: bool = False
    ) -> list[str]:
        ans: list[str] = []
        active_tab_idx = -1
        last_focused_at: list[float] = []
        # The OS window docks and floats are written once, in the active tab if
        # it has windows to write, otherwise in the first tab that does. When
        # restored, they are moved to the active tab. Writing them in the active
        # tab means the focus is restored to them when one of them had it.
        os_window_docks: Sequence[WindowGroup] = self.os_window_docks
        os_window_floats: Sequence[WindowGroup] = self.os_window_floats
        active_tab = self.active_tab
        os_window_focus: WindowGroup | None = None
        active_tab_session: tuple[list[str], list[Window]] | None = None
        if active_tab is not None:
            ag = active_tab.windows.active_group
            if ag is not None and any(g is ag for g in chain(os_window_docks, os_window_floats)):
                os_window_focus = ag
            active_windows: list[Window] = []
            lines = active_tab.serialize_state_as_session(session_path, matched_windows, ser_opts, active_windows, os_window_docks, os_window_floats)
            active_tab_session = lines, active_windows
            if lines:
                os_window_docks = os_window_floats = ()
        saved_tabs: list[tuple[Tab, list[str]]] = []
        # The tab that is not the active tab and hosts the OS window docks and floats, with its index in saved_tabs
        fallback_host: tuple[Tab, int] | None = None
        for tab in self.tabs:
            if tab is active_tab and active_tab_session is not None:
                lines, saved_windows = active_tab_session
            else:
                saved_windows = []
                lines = tab.serialize_state_as_session(
                    session_path, matched_windows, ser_opts, saved_windows, os_window_docks, os_window_floats, os_window_focus
                )
            if lines:
                if tab is active_tab:
                    active_tab_idx = len(last_focused_at)
                elif os_window_docks or os_window_floats:
                    fallback_host = tab, len(saved_tabs)
                os_window_docks = os_window_floats = ()
                last_focused_at.append(max((w.last_focused_at for w in saved_windows), default=0))
                saved_tabs.append((tab, lines))
        focus_tab_idx = index_of_tab_to_focus_in_session(active_tab_idx, last_focused_at)
        if fallback_host is not None and os_window_focus is not None and fallback_host[1] != focus_tab_idx:
            # The OS window docks and floats are moved to the focused tab when the
            # session is loaded, losing the focus, so the fallback host keeps its own
            tab, i = fallback_host
            saved_tabs[i] = tab, tab.serialize_state_as_session(session_path, matched_windows, ser_opts, None, self.os_window_docks, self.os_window_floats)
        for _tab, lines in saved_tabs:
            ans.extend(lines)
        if ans:
            prefix = [] if is_first else ['', '', 'new_os_window']
            from .session import sanitize_for_session_line

            if self.wm_class and self.wm_class != appname:
                prefix.append(f'os_window_class {sanitize_for_session_line(self.wm_class)}')
            if self.wm_name and self.wm_name != appname:
                prefix.append(f'os_window_name {sanitize_for_session_line(self.wm_name)}')
            if ser_opts.os_window_geometry:
                prefix.extend(self.serialize_geometry_as_session())
            ans = prefix + ans
            ans.append('')
            ans.append(f'focus_tab {focus_tab_idx}')
        return ans

    def serialize_geometry_as_session(self) -> list[str]:
        g = get_os_window_geometry(self.os_window_id)
        return [] if g is None else os_window_geometry_as_session(g, include_position=not is_wayland())

    @property
    def active_tab(self) -> Tab | None:
        return self.tabs[self.active_tab_idx] if 0 <= self.active_tab_idx < len(self.tabs) else None

    @property
    def active_window(self) -> Window | None:
        return t.active_window if (t := self.active_tab) else None

    def new_tab_from_tab_bar(self) -> None:
        source = t.active_window_for_cwd if (t := self.active_tab) else None
        self.new_tab(inherit=inheritance_from(source))

    def tab_for_id(self, tab_id: int) -> Tab | None:
        for t in self.tabs:
            if t.id == tab_id:
                return t
        return None

    def move_tab(self, delta: int = 1) -> None:
        tabs = tuple(self.tabs_to_be_shown_in_tab_bar)
        if len(tabs) > 1:
            if (at := self.active_tab) is None:
                return
            try:
                filtered_idx = tabs.index(at)
            except ValueError:
                return
            new_active_tab = tabs[(filtered_idx + len(tabs) + delta) % len(tabs)]
            idx = self.tabs.index(at)
            nidx = self.tabs.index(new_active_tab)
            step = 1 if idx < nidx else -1
            for i in range(idx, nidx, step):
                self.swap_tabs(i, i + step)
            self._set_active_tab(nidx)
            self.mark_tab_bar_dirty()

    @update_tab_bar_visibility
    def new_tab(
        self,
        special_window: SpecialWindowInstance | None = None,
        cwd_from: CwdRequest | None = None,
        as_neighbor: bool = False,
        empty_tab: bool = False,
        location: str = 'last',
        title: str = '',
        inherit: Inheritance = Inheritance(),
    ) -> Tab:
        if not empty_tab:
            get_boss().ensure_room_for_child()
        idx = len(self.tabs)
        tabs = tuple(self.tabs_to_be_shown_in_tab_bar)
        orig_active_tab_idx = 0
        with suppress(ValueError):
            orig_active_tab_idx = tabs.index(self.active_tab)
        if as_neighbor:
            location = 'after'
        insert_at = index_for_new_tab(tuple(x.effective_title for x in tabs), orig_active_tab_idx, location, title)
        session_name = inherit.session_name
        if not session_name and cwd_from is not None and (sw := cwd_from.window):
            session_name = sw.effective_session_name
        t = (
            Tab(self, no_initial_window=True, session_name=session_name)
            if empty_tab
            else Tab(self, special_window=special_window, cwd_from=cwd_from, session_name=session_name, inherit=inherit)
        )
        if not empty_tab and session_name:
            for w in t:
                w.created_in_session_name = session_name
        if title:
            t.set_title(title)
        self.tabs.append(t)
        if insert_at < len(tabs):
            desired_idx = self.tabs.index(tabs[insert_at])
            if idx != desired_idx:
                for i in range(idx, desired_idx, -1):
                    self.swap_tabs(i, i - 1)
                idx = desired_idx
        self._set_active_tab(idx)
        self.mark_tab_bar_dirty()
        return t

    @update_tab_bar_visibility
    def remove(self, removed_tab: Tab) -> None:
        active_tab_before_removal = self.active_tab
        tabs = tuple(self.tabs_to_be_shown_in_tab_bar)
        try:
            idx_before_removal = tabs.index(active_tab_before_removal)
        except Exception:
            idx_before_removal = -1
        if len(self.tabs) > 1:
            # The OS window docks outlive the tab, they move to the next active tab
            self.park_os_window_docks(removed_tab)
        remove_tab(self.os_window_id, removed_tab.id)
        self.tabs.remove(removed_tab)
        while True:
            try:
                self.active_tab_history.remove(removed_tab.id)
            except ValueError:
                break

        def remove_from_end_of_active_history(tab: Tab) -> None:
            while self.active_tab_history and self.active_tab_history[-1] == tab.id:
                self.active_tab_history.pop()

        def previous_active_tab() -> Tab | None:
            while self.active_tab_history:
                tab_id = self.active_tab_history.pop()
                if tab_id != removed_tab.id:
                    if (ans := self.tab_for_id(tab_id)) is not None:
                        return ans
            return self.tabs[0] if self.tabs else None

        if active_tab_before_removal is removed_tab:
            if len(tabs) == 0 or (len(tabs) == 1 and removed_tab is tabs[0]):
                tab = previous_active_tab()
                if tab is None:
                    self._active_tab_idx = 0
                else:
                    self._set_active_tab(self.tabs.index(tab), store_in_history=False)
            else:
                next_active_tab: Tab | None = None
                match get_options().tab_switch_strategy:
                    case 'previous':
                        while self.active_tab_history and next_active_tab is None:
                            tab_id = self.active_tab_history.pop()
                            next_active_tab = self.tab_for_id(tab_id)
                            if next_active_tab not in tabs:
                                next_active_tab = None
                    case 'left':
                        tab_id = tabs.index(active_tab_before_removal)
                        if tab_id > 0:
                            next_active_tab = tabs[tab_id - 1]
                            remove_from_end_of_active_history(next_active_tab)
                    case 'right':
                        tab_id = tabs.index(active_tab_before_removal)
                        if tab_id < len(tabs) - 1:
                            next_active_tab = tabs[tab_id + 1]
                            remove_from_end_of_active_history(next_active_tab)
                    case 'last':
                        next_active_tab = tabs[-1]
                        remove_from_end_of_active_history(next_active_tab)
                if next_active_tab not in self.tabs:
                    if idx_before_removal > -1 and (left_tabs := tuple(t for t in tabs if t is not removed_tab)):
                        next_active_tab = left_tabs[max(0, min(idx_before_removal, len(left_tabs) - 1))]
                    else:
                        next_active_tab = self.tabs[max(0, min(self.active_tab_idx, len(self.tabs) - 1))]
                self._set_active_tab(self.tabs.index(next_active_tab), store_in_history=False)
        else:
            if len(self.tabs):
                if active_tab_before_removal is None:
                    self._set_active_tab(0, store_in_history=False)
                else:
                    self._set_active_tab(self.tabs.index(active_tab_before_removal), store_in_history=False)
            else:
                self._active_tab_idx = 0
        self.sync_os_window_docks()
        self.mark_tab_bar_dirty()
        removed_tab.destroy()

    @property
    def tab_bar_data(self) -> Sequence[TabBarData]:
        at = self.active_tab
        wdtt = self.window_drag_target_tab_id
        # Drag previews only draw an insertion marker. Keeping the real tabs in
        # place also keeps custom renderers' tab counts and hit testing stable.
        tabs = tuple(t.data_for_tab_bar(t is at or t.id == wdtt) for t in self.tabs_to_be_shown_in_tab_bar)
        if get_window_being_dragged()[1] or get_options().tab_bar_show_new_tab_button:
            tabs += (TabBarData(title='+', is_active=wdtt == -1, os_window_id=self.os_window_id),)
        return tabs

    def apply_tab_ordering(self, tab_ids: Sequence[int]) -> None:
        id_map = {t.id: t for t in self.tabs}
        ordered_ids = frozenset(tab_ids)
        positions = (i for i, t in enumerate(self.tabs) if t.id in ordered_ids)
        for pos, tab_id in zip(positions, tab_ids):
            self.tabs[pos] = id_map[tab_id]
        reorder_tabs(self.os_window_id, *(t.id for t in self.tabs))

    @update_tab_bar_visibility
    def on_tab_drop_move(self, tab_id: int = 0, is_dest: bool = False, x: int = 0, y: int = 0) -> None:
        if not is_dest:
            self._cancel_drag_hover()
            if self.tab_being_dropped:
                self.tab_being_dropped = None
                self.tab_bar.tab_drop_insert_before = None
                self.layout_tab_bar()
            return
        if (tab := get_boss().tab_for_id(tab_id)) is None:
            self.on_tab_drop_move()
            return
        # Dropping a tab on the tab bar always re-orders. Hovering a single window
        # tab over another tab switches to it, so that the window can then be
        # dropped into that tab's content area.
        hover_tab_id = 0
        if tab.windows.num_groups == 1 and (target := self.tab_bar.window_drop_target_at(x, y).tab_id) != tab_id:
            hover_tab_id = target
        self._update_drag_hover(hover_tab_id, tab_id, source_is_window=False)
        all_tabs = [t.id for t in self.tabs_to_be_shown_in_tab_bar]
        before = self.tab_bar.tab_insertion_target_at(x, y)
        idx = all_tabs.index(before) if before in all_tabs else len(all_tabs)
        # Insert at the indicated boundary, preserving the order of every other tab.
        order = [tid for tid in all_tabs[:idx] if tid != tab_id] + [tab_id] + [tid for tid in all_tabs[idx:] if tid != tab_id]
        self.tab_being_dropped = TabBeingDropped(tab_id=tab_id, tab_ids=order)
        if self.tab_bar.tab_drop_insert_before != before:
            self.tab_bar.tab_drop_insert_before = before
            self.mark_tab_bar_dirty()

    @update_tab_bar_visibility
    def on_tab_drop(self, x: int, y: int, bypass_move: bool = False) -> None:
        if (td := self.tab_being_dropped) is None:
            return
        if (tab := get_boss().tab_for_id(td.tab_id)) is None:
            self.on_tab_drop_move()
            set_tab_being_dragged()
            return
        if not bypass_move:
            self.on_tab_drop_move(td.tab_id, True, x, y)
        if (td := self.tab_being_dropped) is None:
            return
        self.tab_being_dropped = None
        self.tab_bar.tab_drop_insert_before = None
        self._cancel_drag_hover()
        active_tab_id = self.active_tab.id if self.active_tab else 0
        set_tab_being_dragged()
        if tab.os_window_id != self.os_window_id:
            if (t := get_boss()._move_tab_to(tab, self.os_window_id)) is None:
                self.layout_tab_bar()
                return
            td = td._replace(tab_ids=[t.id if tid == td.tab_id else tid for tid in td.tab_ids])
            active_tab_id = t.id
        self.apply_tab_ordering([tid for tid in td.tab_ids if self.tab_for_id(tid) is not None])
        # Re-ordering leaves active_tab_idx pointing at whichever tab now occupies the old index
        if active_tab_id and (at := self.tab_for_id(active_tab_id)) is not None:
            self._set_active_tab(self.tabs.index(at), store_in_history=False)
        self.layout_tab_bar()

    def swap_tabs(self, idx: int, nidx: int) -> None:
        if idx != nidx:
            self.tabs[idx], self.tabs[nidx] = self.tabs[nidx], self.tabs[idx]
            swap_tabs(self.os_window_id, idx, nidx)

    def start_tab_drag(self, pixels: bytes, width: int, height: int) -> None:
        dragged_tab_id = get_tab_being_dragged()[0]
        for i, tab in enumerate(self.tabs_to_be_shown_in_tab_bar):
            if tab.id == dragged_tab_id:
                td = tab.data_for_tab_bar(tab is self.active_tab)
                title = apply_title_template(self.tab_bar.draw_data, td, i + 1)
                title = re.sub(r'\x1b\[.+?[a-zA-Z]', '', title).strip()  # strip CSI codes ]
                title = re.sub(r'[\n\r]', ' ', title)
                title = replace_c0_codes_except_nl_space_tab(title.encode()).decode()
                opts = get_options()
                if td.is_active:
                    fg = color_as_int(opts.active_tab_foreground)
                    bg = color_as_int(opts.active_tab_background)
                else:
                    fg = color_as_int(opts.inactive_tab_foreground)
                    bg = color_as_int(opts.inactive_tab_background)
                title_pixels, width = draw_single_line_of_text(self.os_window_id, title, 0xFF000000 | fg, 0xFF000000 | bg, width)
                title_height = len(title_pixels) // (width * 4)
                thumbnails = ((title_pixels, width, title_height), (title_pixels + pixels, width, title_height + height))
                drag_data = {
                    f'application/net.kovidgoyal.kitty-tab-{os.getpid()}': str(tab.id).encode(),
                }
                try:
                    start_drag_with_data(self.os_window_id, drag_data, thumbnails)
                except OSError as e:
                    log_error(f'Failed to start tab drag: {e}')
                    set_tab_being_dragged()
                    self.mark_tab_bar_dirty()
                break
        else:
            set_tab_being_dragged()

    def handle_tab_bar_mouse(self, x: float, y: float, button: int, modifiers: int, action: int) -> None:
        tab_bar = self.tab_bar
        if button == -1:  # motion
            if tab_bar.selection is not None:
                tab_bar.update_selection(x, y)
                return
            dragged_tab_id, drag_started, start_x, start_y = get_tab_being_dragged()
            if dragged_tab_id and self.tab_for_id(dragged_tab_id) is not None and not drag_started:
                threshold = get_options().drag_threshold
                if threshold and math.sqrt((x - start_x) ** 2 + (y - start_y) ** 2) > threshold:
                    set_tab_being_dragged(dragged_tab_id, True, start_x, start_y)
                    get_boss().request_thumbnail(self.os_window_id, get_boss().start_tab_drag)
                    self.recent_tab_bar_mouse_events.clear()
            return

        is_left_release = button == GLFW_MOUSE_BUTTON_LEFT and action == GLFW_RELEASE
        if action == GLFW_PRESS:
            tab_bar.cancel_selection()  # left over, if the release that should have ended it was lost
        elif is_left_release and tab_bar.selection is not None:
            text = tab_bar.finish_selection()
            if text:  # a drag, which must not count towards a double click
                get_boss().copy_selected_text(text)
                return
        tab_id_at_pointer = tab_bar.tab_id_at(int(x), int(y))
        self.recent_tab_bar_mouse_events.add(button, modifiers, action, x, y, tab_id_at_pointer)
        drag_started = get_tab_being_dragged()[1]
        if tab_id_at_pointer < 0:  # synthetic tab (e.g. "+" new-tab button)
            if is_left_release and not drag_started:
                set_tab_being_dragged()  # clear potential drag from a press on a tab
            if self.recent_tab_bar_mouse_events.click_count(GLFW_MOUSE_BUTTON_LEFT) == 1:
                self.new_tab_from_tab_bar()
                self.recent_tab_bar_mouse_events.clear()
            return
        if drag_started:
            return
        tab = self.tab_for_id(tab_id_at_pointer)
        if tab is None:
            if is_left_release:
                set_tab_being_dragged()  # clear potential drag from a press on a tab
            elif button == GLFW_MOUSE_BUTTON_LEFT and action == GLFW_PRESS and tab_bar.contains(x, y):
                tab_bar.start_selection(x, y)  # of text outside the tabs
            if self.recent_tab_bar_mouse_events.click_count(GLFW_MOUSE_BUTTON_LEFT) == 2:
                self.new_tab_from_tab_bar()
                self.recent_tab_bar_mouse_events.clear()
            return
        if button == GLFW_MOUSE_BUTTON_LEFT:
            if action == GLFW_PRESS:
                set_tab_being_dragged(tab.id, False, x, y)
                return
            match self.recent_tab_bar_mouse_events.click_count(GLFW_MOUSE_BUTTON_LEFT):
                case 2:
                    self.set_active_tab(tab)
                    get_boss().set_tab_title()
                    set_tab_being_dragged()
                    self.recent_tab_bar_mouse_events.clear()
                case 1:
                    if self.active_tab is not tab:
                        self.set_active_tab(tab)
                        self.recent_tab_bar_mouse_events.clear()
            set_tab_being_dragged()
            return
        if button == GLFW_MOUSE_BUTTON_MIDDLE:
            if self.recent_tab_bar_mouse_events.click_count(GLFW_MOUSE_BUTTON_MIDDLE) == 1:
                get_boss().close_tab(tab)
                self.recent_tab_bar_mouse_events.clear()
            return

    def handle_window_title_bar_mouse(self, window_id: int, x: float, y: float, button: int, modifiers: int, action: int) -> None:
        boss = get_boss()
        if button == -1:  # motion event
            dragged_window_id, drag_started, start_x, start_y = get_window_being_dragged()
            if dragged_window_id and not drag_started:
                threshold = get_options().drag_threshold
                dist_sq = (x - start_x) ** 2 + (y - start_y) ** 2
                if threshold and dist_sq > threshold * threshold:
                    set_window_being_dragged(dragged_window_id, True, start_x, start_y)
                    boss.request_thumbnail(self.os_window_id, boss.start_window_drag, window_id=dragged_window_id)
                    self.recent_title_bar_mouse_events.clear()
            return
        self.recent_title_bar_mouse_events.add(button, modifiers, action, x, y, window_id)
        if button != GLFW_MOUSE_BUTTON_LEFT:
            return
        if action == GLFW_PRESS:
            if (w := boss.window_id_map.get(window_id)) is not None:
                boss.set_active_window(w, switch_os_window_if_needed=True)
            threshold = get_options().drag_threshold
            if threshold:
                set_window_being_dragged(window_id, False, x, y)
            return

        dragged_window_id, drag_started = get_window_being_dragged()[:2]
        set_window_being_dragged()
        if not drag_started and self.recent_title_bar_mouse_events.click_count() == 2:
            self.recent_title_bar_mouse_events.clear()
            if (w := boss.window_id_map.get(window_id)) is not None:
                w.set_window_title()

    def start_window_drag(self, pixels: bytes, width: int, height: int) -> None:
        window_id = get_window_being_dragged()[0]
        boss = get_boss()
        if (w := boss.window_id_map.get(window_id)) is None:
            set_window_being_dragged()
            return
        boss.awaiting_window_drop = False
        opts = get_options()
        min_w = opts.window_title_bar_min_windows
        for tm in boss.all_tab_managers:
            tm.mark_tab_bar_dirty()
            for t in tm:
                visible = sum(1 for _ in t.windows.iter_all_layoutable_groups(only_visible=True))
                if not (min_w > 0 and visible >= min_w):
                    t.force_show_title_bars = True
                    t.relayout()
        title = str(w.title or '')
        fg = color_as_int(opts.window_title_bar_active_foreground or opts.active_tab_foreground)
        bg = color_as_int(opts.window_title_bar_active_background or opts.active_tab_background)
        title_pixels, width = draw_single_line_of_text(self.os_window_id, title, 0xFF000000 | fg, 0xFF000000 | bg, width)
        title_height = len(title_pixels) // (width * 4)
        thumbnails = ((title_pixels + pixels, width, title_height + height),)
        drag_data = {f'application/net.kovidgoyal.kitty-window-{os.getpid()}': str(window_id).encode()}
        try:
            start_drag_with_data(self.os_window_id, drag_data, thumbnails)
        except OSError as e:
            log_error(f'Failed to start window drag: {e}')
            set_window_being_dragged()
            self._clear_force_show_title_bars()

    def _set_drag_target_tab(self, tab_id: int) -> None:
        if self.window_drag_target_tab_id == tab_id:
            return
        self.window_drag_target_tab_id = tab_id
        self.mark_tab_bar_dirty()

    def _cancel_drag_hover(self) -> None:
        if (h := self.drag_hover) is not None:
            self.drag_hover = None
            if h.timer:
                remove_timer(h.timer)

    def finish_tab_drag_hover(self, restore_focus: bool = True) -> None:
        """Discard a tab drag's hover selection, restoring the previous tab if needed."""
        tab_id = self.tab_drag_focus_before_hover
        history = self.tab_drag_history_before_hover
        self.tab_drag_focus_before_hover = 0
        self.tab_drag_history_before_hover = ()
        if restore_focus and tab_id and (tab := self.tab_for_id(tab_id)) is not None:
            if tab is not self.active_tab:
                self.set_active_tab(tab)
            self.active_tab_history.clear()
            self.active_tab_history.extend(tid for tid in history if self.tab_for_id(tid) is not None)

    def _activate_drag_hover(self, timer_id: int | None = None) -> None:
        if (h := self.drag_hover) is None or (timer_id is not None and timer_id != h.timer):
            return
        self.drag_hover = None
        if timer_id is None and h.timer:
            remove_timer(h.timer)  # activated by a drag event before the timer fired
        if not self.window_drag_over_me:
            return
        if h.source_is_window:
            if get_window_being_dragged()[:2] != (h.source_id, True):
                return
        else:
            # Only a single window tab can be dropped into the content area of another tab
            if get_tab_being_dragged()[:2] != (h.source_id, True):
                return
            source = get_boss().tab_for_id(h.source_id)
            if source is None or source.windows.num_groups != 1 or source.id == h.tab_id:
                return
        if (tab := self.tab_for_id(h.tab_id)) is not None:
            if not h.source_is_window and not self.tab_drag_focus_before_hover and self.active_tab is not None:
                self.tab_drag_focus_before_hover = self.active_tab.id
                self.tab_drag_history_before_hover = tuple(self.active_tab_history)
            self.set_active_tab(tab)

    def _update_drag_hover(self, tab_id: int, source_id: int, source_is_window: bool) -> None:
        "Switch to tab_id once the pointer rests on it for drag_hover_delay seconds, zero cancels"
        tab = self.tab_for_id(tab_id) if tab_id else None
        if tab is None or tab is self.active_tab:
            self._cancel_drag_hover()
        elif (h := self.drag_hover) is None or (h.tab_id, h.source_id, h.source_is_window) != (tab_id, source_id, source_is_window):
            self._cancel_drag_hover()
            delay = self.drag_hover_delay
            timer = add_timer(self._activate_drag_hover, delay, False)
            self.drag_hover = DragHover(tab_id, source_id, source_is_window, monotonic() + delay, timer)
        elif monotonic() >= h.deadline:
            # Cocoa sends periodic drag updates even while stationary, including in
            # tracking run loop modes where ordinary timers do not fire.
            self._activate_drag_hover()

    def _set_window_drop_tab_target(self, target: WindowDropTarget | None = None, window_id: int = 0) -> None:
        before = target.before_tab_id if target is not None else None
        if self.tab_bar.window_drop_insert_before != before:
            self.tab_bar.window_drop_insert_before = before
            self.mark_tab_bar_dirty()
        tab_id = target.tab_id if target is not None else 0
        # Highlight the "+" button only when appending, elsewhere the insertion marker is enough
        self._set_drag_target_tab(-1 if before == 0 else tab_id)
        # Tab drags clear the window preview before updating the tab preview on
        # every drag event. Keep an existing tab hover timer across those events.
        if tab_id or self.drag_hover is None or self.drag_hover.source_is_window:
            self._update_drag_hover(tab_id, window_id, source_is_window=True)

    def _clear_force_show_title_bars(self) -> None:
        boss = get_boss()
        for tm in boss.all_tab_managers:
            tm._set_drag_target_window(0)
            tm._set_window_drop_tab_target()
            for tab in tm:
                if tab.force_show_title_bars:
                    tab.force_show_title_bars = False
                    tab.relayout()

    def _find_window_at(self, x: int, y: int) -> 'Window | None':
        from .fast_data_types import viewport_for_window

        central = viewport_for_window(self.os_window_id)[0]
        if not (central.left <= x < central.right and central.top <= y < central.bottom):
            return None
        # Window geometry is already relative to the OS window.
        rel_x, rel_y = x, y
        if (active_tab := self.active_tab) is None:
            return None
        # Visible floating windows are on top of the other windows, so they hide
        # them, up to the outer edge of their border, their margin is transparent.
        # The topmost one is found first.
        for fg in reversed(tuple(active_tab.windows.iter_float_groups(only_visible=True))):
            if (edges := fg.frame_edges()) is not None:
                left, top, right, bottom = edges
                if left <= rel_x < right and top <= rel_y < bottom:
                    return active_tab.windows.window_for_id(fg.active_window_id)
        # Only visible windows can be drop targets. Overlaid windows and the
        # inactive groups of a Stack layout share the geometry of the window
        # covering them, so without this the hit test depends on iteration order.
        for win in active_tab:
            if not win.is_visible_in_layout:
                continue
            g = win.geometry
            if g.left <= rel_x < g.right and g.top <= rel_y < g.bottom:
                return win
        return None

    def _pointer_in_title_bar_of(self, win: 'Window', y: int) -> bool:
        if not win.show_title_bar:
            return False
        _, ch = cell_size_for_window(self.os_window_id)
        g = win.geometry
        tb_top = g.top if get_options().window_title_bar == 'top' else g.bottom - ch
        return tb_top <= y < tb_top + ch

    def _drop_direction_for(self, dest_window: 'Window', x: int, y: int) -> DropDirection:
        "The edge of dest_window that the pointer at x, y is closest to"
        g = dest_window.geometry
        dx = x - (g.left + g.right) / 2
        dy = y - (g.top + g.bottom) / 2
        return ('right' if dx > 0 else 'left') if abs(dx) >= abs(dy) else ('bottom' if dy > 0 else 'top')

    def set_drag_over_me(self, over: bool) -> None:
        """Keep the tab bar of this OS Window visible while a drag is over it, so that its "+"
        button is reachable. Callers that classify a drop by position must do this before reading
        the viewport regions, as it changes the size of the central region."""
        if over == self.window_drag_over_me:
            return
        self.window_drag_over_me = over
        if not self.tab_bar_hidden:
            self.layout_tab_bar()
            self.resize(only_tabs=True)

    def _set_drag_target_window(self, window_id: int, quadrant: int = 0, direction: DropDirection | None = None) -> None:
        """Highlight the area of window_id given by quadrant as the drop target, window_id 0 clears. The quadrant
        is one of quadrant_for_direction for a half of the window, SWAP_QUADRANT for the whole window and its title
        bar or WHOLE_WINDOW_QUADRANT. direction is the edge of window_id the dropped window is inserted at, None to
        swap with it."""
        from .fast_data_types import set_window_drag_overlay

        boss = get_boss()
        prev = self.window_being_dropped
        prev_id = prev.window_id if prev else 0
        prev_quadrant = prev.quadrant if prev else 0
        prev_direction = prev.direction if prev else None
        if prev_id == window_id and prev_quadrant == quadrant and prev_direction == direction:
            return
        if prev_id and (prev_w := boss.window_id_map.get(prev_id)):
            prev_w.is_drag_target = False
            set_window_drag_overlay(self.os_window_id, prev_w.tab_id, prev_id, 0)
            if prev_w._title_bar_screen is not None:
                tab = prev_w.tabref()
                prev_w.update_title_bar(is_active=tab is not None and tab.active_window is prev_w)
        if window_id and (new_w := boss.window_id_map.get(window_id)):
            if quadrant == SWAP_QUADRANT:
                new_w.is_drag_target = True
                new_w.update_title_bar(is_active=True)
            set_window_drag_overlay(self.os_window_id, new_w.tab_id, window_id, quadrant)
            self.window_being_dropped = WindowBeingDropped(window_id=window_id, quadrant=quadrant, direction=direction)
        else:
            self.window_being_dropped = None

    def on_window_drop_move(self, window_id: int = 0, is_dest: bool = False, x: int = 0, y: int = 0) -> None:
        """Update the drop preview drawn over this OS Window, is_dest False clears it. Tab bar
        visibility is owned by set_drag_over_me(), which the caller must have already updated."""
        if not is_dest:
            self._set_drag_target_window(0)
            self._set_window_drop_tab_target()
            return
        from .fast_data_types import viewport_for_window

        tab_bar = viewport_for_window(self.os_window_id)[1]
        if tab_bar.left <= x < tab_bar.right and tab_bar.top <= y < tab_bar.bottom:
            self._set_drag_target_window(0)
            self._set_window_drop_tab_target(self.tab_bar.window_drop_target_at(x, y), window_id)
            return
        self._set_window_drop_tab_target()
        dest_window = self._find_window_at(x, y)
        if dest_window is not None and dest_window.id != window_id and (tab := self.active_tab) is not None:
            if (target := self._window_drop_target(tab, window_id, dest_window, x, y)) is not None:
                self._set_drag_target_window(dest_window.id, *target)
                return
        self._set_drag_target_window(0)

    def _window_drop_target(self, tab: Tab, window_id: int, dest_window: 'Window', x: int, y: int) -> tuple[int, DropDirection | None] | None:
        """The quadrant of dest_window to highlight for a window dropped at x, y, which is the part of
        dest_window the window will be placed in, and the edge of dest_window it is placed at, None to swap
        with dest_window. Returns None if dest_window is not a drop target."""
        windows = tab.windows
        dest = windows.group_for_window(dest_window)
        w = get_boss().window_id_map.get(window_id)
        src = None if w is None or w.tabref() is not tab else windows.group_for_window(w)
        # Docks and floats are outside the layout so windows cannot be swapped with or inserted next to them
        if dest is None or dest.is_attached or (src is not None and (src is dest or src.is_attached)):
            return None
        if self._pointer_in_title_bar_of(dest_window, y):
            return SWAP_QUADRANT, None
        layout = tab.current_layout
        mode = layout.drag_overlay_mode
        if mode in (DragOverlayMode.axis_x, DragOverlayMode.axis_y):
            # The windows can only be reordered, so the window takes the place of dest_window, moving the
            # windows in between along, which is placing it after dest_window when moving it forward
            after = src is not None and windows.groups.index(src) < windows.groups.index(dest)
            if mode is DragOverlayMode.axis_y:
                return WHOLE_WINDOW_QUADRANT, ('bottom' if after else 'top')
            return WHOLE_WINDOW_QUADRANT, ('right' if after else 'left')
        direction = self._drop_direction_for(dest_window, x, y)
        if mode is DragOverlayMode.full:
            # The whole window is highlighted, but the drop still inserts directionally
            return WHOLE_WINDOW_QUADRANT, direction
        if (
            mode is DragOverlayMode.free
            and src is not None
            and not layout.insert_window_next_to_changes_layout(windows, src, dest, direction in ('left', 'right'), direction in ('right', 'bottom'))
        ):
            # The window is already on this side of dest_window, all that is left is to swap them
            return SWAP_QUADRANT, None
        # The window is split off dest_window, which first takes over the space the window leaves if
        # they are next to each other, so the dropped window gets that side of the enlarged dest_window
        return quadrant_for_direction[direction], direction

    def _insert_window_as_tab(self, window: Window, before_tab_id: int) -> None:
        "Put window into a tab of its own, placed before the tab before_tab_id, or last if zero"
        boss = get_boss()
        if (src_tab := window.tabref()) is None:
            return
        if boss._sole_window_of_tab(src_tab) is window:
            # The window already has a tab of its own, move that tab instead,
            # preserving its title and layout
            if src_tab.os_window_id == self.os_window_id:
                tab: Tab | None = src_tab
            else:
                tab = boss._move_tab_to(src_tab, self.os_window_id)
        else:
            boss._move_window_to(window, target_tab_id='new', target_os_window_id=self.os_window_id)
            tab = window.tabref()
        if tab is None or tab.os_window_id != self.os_window_id:
            return
        order = [t.id for t in self.tabs if t is not tab]
        idx = order.index(before_tab_id) if before_tab_id in order else len(order)
        order.insert(idx, tab.id)
        self.apply_tab_ordering(order)
        self.set_active_tab(tab)

    def on_window_drop(self, x: int, y: int, window_id: int) -> None:
        from .fast_data_types import viewport_for_window

        boss = get_boss()
        # A window is being dropped on this tab manager, so the tab bar must have been
        # visible to the user (showing the "+" button). Ensure it stays visible for the
        # drop position calculation. This is needed because on_drag_source_finished can
        # run before the on_drop data transfer completes, clearing window_drag_over_me
        # and hiding the tab bar for the single-tab case before we get here.
        self.set_drag_over_me(True)
        central, tab_bar = viewport_for_window(self.os_window_id)[:2]
        in_tab_bar = tab_bar.left <= x < tab_bar.right and tab_bar.top <= y < tab_bar.bottom
        tab_target = self.tab_bar.window_drop_target_at(x, y) if in_tab_bar else None
        in_central = central.left <= x < central.right and central.top <= y < central.bottom
        # Classify the drop before hiding the title bars shown only for the drag, as
        # hiding them changes the window geometry the preview was drawn against.
        dest_window = self._find_window_at(x, y) if tab_target is None and in_central else None
        target = None
        if dest_window is not None and dest_window.id != window_id and (tab := self.active_tab) is not None:
            target = self._window_drop_target(tab, window_id, dest_window, x, y)
        if target is None:
            # Not a drop target, treat it like a drop on empty space
            dest_window = None
        direction = None if target is None else target[1]
        self._clear_force_show_title_bars()
        w = boss.window_id_map.get(window_id)
        if w is None:
            return
        set_window_being_dragged()
        self.mark_tab_bar_dirty()
        # Case 1: Drop on tab bar → move to that tab
        if tab_target is not None:
            if tab_target.before_tab_id is not None:
                self._insert_window_as_tab(w, tab_target.before_tab_id)
            elif (dest_tab := self.tab_for_id(tab_target.tab_id)) is not None:
                boss._move_window_to(w, target_tab_id=dest_tab.id)
            return

        # Case 2: Drop in central area
        if not in_central:
            return

        if (active_tab := self.active_tab) is None:
            return

        if dest_window is None:
            # Dropped on empty space or self; if different tab, move there
            if active_tab is not w.tabref():
                boss._move_window_to(w, target_tab_id=active_tab.id)
            return

        if direction is None:
            if (src_tab := w.tabref()) is dest_window.tabref() and src_tab is not None:
                # Same tab: swap positions
                src_tab.swap_windows(w, dest_window)
            else:
                # Cross-tab title bar drop: move to the destination tab
                boss._move_window_to(w, target_tab_id=active_tab.id)
        else:
            boss._insert_window_in_direction(w, dest_window, direction)

    def update_progress(self) -> None:
        self.num_of_windows_with_progress = 0
        self.total_progress = 0
        self.has_indeterminate_progress = False
        for tab in self:
            if tab.num_of_windows_with_progress:
                self.total_progress += tab.total_progress
                self.num_of_windows_with_progress += tab.num_of_windows_with_progress
            if tab.has_indeterminate_progress:
                self.has_indeterminate_progress = True
        get_boss().update_progress_in_dock()

    @property
    def tab_bar_rects(self) -> tuple[Border, ...]:
        return self.tab_bar.blank_rects if self.tab_bar_should_be_visible else ()

    def destroy(self, close_event: CloseEvent | None = None) -> None:
        if close_event is None:
            close_event = {'reason': 'os_window', 'cause': 'closed', 'confirmed': self.close_confirmed}
        self._cancel_drag_hover()
        # Parked docks are destroyed along with the tab they are put back into
        self.sync_os_window_docks()
        for t in self:
            t.destroy(close_event)
        self.tab_bar.destroy()
        del self.tab_bar
        del self.tabs

    def apply_options(self) -> None:
        at = self.active_tab
        for tab in self:
            tab.apply_options(at is tab)
        self.tab_bar_hidden = get_options().tab_bar_style == 'hidden'
        self.tab_bar.apply_options()
        self.update_tab_bar_data()
        self.layout_tab_bar()
        for tab in self.tabs:
            tab.relayout_borders()  # these include the blank areas around the tab bar


# }}}
