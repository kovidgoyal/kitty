#!/usr/bin/env python
# License: GPLv3 Copyright: 2020, Kovid Goyal <kovid at kovidgoyal.net>

import weakref
from collections import deque
from collections.abc import Iterable, Iterator, Sequence
from contextlib import suppress
from itertools import chain, count
from math import ceil, sqrt
from typing import Any, Deque, Union

from .fast_data_types import Color, Region, get_options, pt_to_px
from .types import DockScope, DockSpec, FloatScope, FloatSpec, Length, OverlayType, WindowGeometry
from .typing_compat import EdgeLiteral, TabType, WindowType

WindowOrId = Union[WindowType, int]
group_id_counter = count(start=1)


def reset_group_id_counter() -> None:
    global group_id_counter
    group_id_counter = count(start=1)


def length_in_pixels(length: Length | tuple[float, str], os_window_id: int) -> int:
    "Convert a length to pixels, as for the window_border_width option, a non-zero length is at least a pixel"
    val, unit = length
    if unit == 'pt':
        return max(1 if val > 0 else 0, pt_to_px(val, os_window_id))
    return int(round(val))


def wrap_increment(val: int, num: int, delta: int) -> int:
    mult = -1 if delta < 0 else 1
    delta = mult * (abs(delta) % num)
    return (val + num + delta) % num


def collapsed_margin(margin: int, edge: EdgeLiteral) -> int:
    """
    The part of margin used by a window when margins are collapsed. Neighboring
    windows contribute the halves of their margins to the gap between them, so
    the gap equals the margin rather than twice the margin. The other half is
    supplied at the edges of the layout area by the layout.
    """
    return (margin + 1) // 2 if edge in ('left', 'top') else margin // 2


def compensatory_padding_away_from_title_bar(geom: WindowGeometry, title_bar_at_top: bool) -> WindowGeometry:
    """
    Move the compensatory padding from the title bar side of the window to the
    other side, so that the title bar is always at the same distance from the
    window border.
    """
    s, c = geom.spaces, geom.compensatory
    if title_bar_at_top:
        if not (d := c.top):
            return geom
        spaces, compensatory = s._replace(top=s.top - d, bottom=s.bottom + d), c._replace(top=0, bottom=c.bottom + d)
        d = -d
    else:
        if not (d := c.bottom):
            return geom
        spaces, compensatory = s._replace(top=s.top + d, bottom=s.bottom - d), c._replace(top=c.top + d, bottom=0)
    return geom._replace(top=geom.top + d, bottom=geom.bottom + d, spaces=spaces, compensatory=compensatory)


def visual_select_char_rect(geometry: WindowGeometry, cell_width: int, cell_height: int) -> tuple[int, int, int, int] | None:
    """
    An area, as (left, top, right, bottom), that contains the character that
    identifies a window, whose screen is drawn in geometry, when selecting
    windows visually, see draw_window_number() in shaders.c. The area is a little
    larger than the character, as the exact size of the title bar drawn above it
    and the width of the character depend on the font. None if no character is drawn.
    """
    width, height = geometry.right - geometry.left, geometry.bottom - geometry.top

    def size_for(title_bar_height: int) -> int:
        return min(12 * cell_height, height - title_bar_height - cell_height, width - cell_width)

    # The title bar is one cell tall plus its borders, assume no more than two cells
    max_title_bar_height = 2 * cell_height if height > (cell_height + 1) * 2 else 0
    if (size := size_for(0)) < 4:
        return None
    # The character is lowest with the tallest title bar and highest without one
    smallest = max(0, size_for(max_title_bar_height))
    top = geometry.top + max(0, (height - size) // 2)
    bottom = geometry.top + max_title_bar_height + max(0, (height - smallest - max_title_bar_height) // 2) + smallest
    # Characters can be a little wider than they are tall
    char_width = min(width, size * 5 // 4)
    left = geometry.left + (width - char_width) // 2
    return left, top, left + char_width, max(bottom, top + size)


class WindowGroup:
    def __init__(self, dock: DockSpec | None = None, dock_scope: DockScope = 'tab', floating: FloatSpec | None = None, float_scope: FloatScope = 'tab') -> None:
        self.windows: list[WindowType] = []
        self.id = next(group_id_counter)
        # Set when this group is itself docked to an edge of its owner group, tab or OS window
        self.dock = dock
        # What this group is docked to, only meaningful when dock is set
        self.dock_scope: DockScope = dock_scope
        # The groups docked to the edges of this group, outermost first
        self.docks: list[WindowGroup] = []
        # Set when this group floats over its owner group, tab or OS window
        self.floating = floating
        # What this group floats over, only meaningful when floating is set
        self.float_scope: FloatScope = float_scope
        # The groups floating over this group, bottommost first
        self.floats: list[WindowGroup] = []
        # The area a floating group was placed in by the last layout, see Layout.layout_floats()
        self.float_area: Region | None = None
        # A temporary offset in pixels, added to the placement of a floating
        # group while it is being moved with the mouse, so that it follows the
        # pointer smoothly rather than jumping a cell at a time, see Tab.move_float_by_pixels()
        self.float_drag_offset: tuple[int, int] = (0, 0)
        # Set when a floating group that uses the cascade setting is to be moved
        # by the next layout, if it is placed exactly over another float, see
        # Layout.cascade_float()
        self.cascade_pending = False
        # The geometry the layout allocated to this group, includes the area of its docks
        self.allocated_geometry: WindowGeometry | None = None

    def __repr__(self) -> str:
        return f'WindowGroup(id={self.id}, windows={", ".join(str(w.id) for w in self.windows)})'

    @property
    def is_attached(self) -> bool:
        "True for docked and floating groups, which are not part of the layout"
        return self.dock is not None or self.floating is not None

    @property
    def focusable(self) -> bool:
        if self.dock is not None:
            return self.dock.focusable
        if self.floating is not None:
            return self.floating.focusable and not self.floating.hidden
        return True

    def stop_floating(self) -> None:
        "Turn a floating group into a normal one"
        self.floating = self.float_area = None
        self.float_drag_offset = 0, 0
        self.cascade_pending = False

    def __len__(self) -> int:
        return len(self.windows)

    def __bool__(self) -> bool:
        return bool(self.windows)

    def __iter__(self) -> Iterator[WindowType]:
        return iter(self.windows)

    def __contains__(self, window: WindowType) -> bool:
        for w in self.windows:
            if w is window:
                return True
        return False

    def has_window_id(self, wid: int) -> bool:
        for w in self.windows:
            if w.id == wid:
                return True
        return False

    @property
    def needs_attention(self) -> bool:
        for w in self.windows:
            if w.needs_attention:
                return True
        return False

    @property
    def main_window_id(self) -> int:
        for w in reversed(self.windows):
            if w.overlay_type is OverlayType.main:
                return w.id
        return self.windows[0].id if self.windows else 0

    @property
    def active_window_id(self) -> int:
        return self.windows[-1].id if self.windows else 0

    def add_window(self, window: WindowType, head_of_group: bool = False) -> None:
        if head_of_group:
            self.windows.insert(0, window)
        else:
            self.windows.append(window)

    def move_window_to_top_of_group(self, window: WindowType) -> bool:
        try:
            idx = self.windows.index(window)
        except ValueError:
            return False
        if idx == len(self.windows) - 1:
            return False
        del self.windows[idx]
        self.windows.append(window)
        return True

    def remove_window(self, window: WindowType) -> None:
        with suppress(ValueError):
            self.windows.remove(window)

    def serialize_state(self) -> dict[str, Any]:
        ans: dict[str, Any] = {
            'id': self.id,
            'windows': tuple(w.serialize_state() for w in self.windows),
        }
        if self.dock is not None:
            ans['dock'] = self.dock_as_dict()
        if self.docks:
            ans['docks'] = [d.serialize_state() for d in self.docks]
        if self.floating is not None:
            ans['float'] = self.float_as_dict()
        if self.floats:
            ans['floats'] = [d.serialize_state() for d in self.floats]
        return ans

    def serialize_layout_state(self) -> dict[str, Any]:
        return {
            'id': self.id,
            'window_ids': tuple(w.id for w in self.windows),
        }

    def unserialize_layout_state(self, window_ids: Sequence[int]) -> None:
        order_map = {wid: i for i, wid in enumerate(window_ids)}

        def sort_key(w: WindowType) -> int:
            return order_map.get(w.id, -1)

        self.windows.sort(key=sort_key)

    def as_simple_dict(self) -> dict[str, Any]:
        ans: dict[str, Any] = {
            'id': self.id,
            'windows': [w.id for w in self.windows],
        }
        if self.dock is not None:
            ans['dock'] = self.dock_as_dict()
        if self.docks:
            ans['docks'] = [d.id for d in self.docks]
        if self.floating is not None:
            ans['float'] = self.float_as_dict()
        if self.floats:
            ans['floats'] = [d.id for d in self.floats]
        return ans

    def dock_as_dict(self) -> dict[str, Any]:
        ans = self.dock.as_dict() if self.dock is not None else {}
        ans['scope'] = self.dock_scope
        return ans

    def float_as_dict(self) -> dict[str, Any]:
        ans = self.floating.as_dict() if self.floating is not None else {}
        ans['scope'] = self.float_scope
        return ans

    def decoration(self, which: EdgeLiteral, border_mult: int = 1, is_single_window: bool = False) -> int:
        if not self.windows:
            return 0
        w = self.windows[0]
        margin = w.effective_margin(which)
        # Floating windows are not part of the layout, which supplies the rest of collapsed margins
        if get_options().collapse_window_margins and self.floating is None:
            margin = collapsed_margin(margin, which)
        return margin + self.effective_border() * border_mult + w.effective_padding(which)

    def frame_edges(self) -> tuple[int, int, int, int] | None:
        """
        The outer edges of the border of the window, as (left, top, right, bottom)
        in pixels. For floating windows, this is the area that belongs to them, for
        drawing and the mouse, their margin is transparent.
        """
        if (geometry := self.geometry) is None:
            return None
        c, width = geometry.compensatory, self.effective_border()
        return (
            geometry.left - self.effective_padding('left') - c.left - width,
            geometry.top - self.effective_padding('top') - c.top - width,
            geometry.right + self.effective_padding('right') + c.right + width,
            geometry.bottom + self.effective_padding('bottom') + c.bottom + width,
        )

    def float_corner_padding(self) -> int:
        """
        The padding a floating window with rounded corners needs at least, so
        that its cells, which are drawn as a rectangle, fit inside the inner
        curve of its border and do not stick out of its rounded corners.
        """
        if (spec := self.floating) is None or not self.windows:
            return 0
        w = self.windows[0]
        radius = length_in_pixels(spec.border_radius if spec.border_radius is not None else get_options().window_border_radius, w.os_window_id)
        inner_radius = radius - self.effective_border()
        # The corner of a square of side inner_radius is this far from the curve, along each axis
        return ceil(inner_radius * (1 - 1 / sqrt(2))) if inner_radius > 0 else 0

    def effective_padding(self, which: EdgeLiteral) -> int:
        if not self.windows:
            return 0
        w = self.windows[0]
        return w.effective_padding(which)

    def effective_border(self) -> int:
        if not self.windows:
            return 0
        w = self.windows[0]
        if (spec := self.floating) is not None:
            # Floating windows can have their own border
            if spec.border_style == 'none':
                return 0
            if spec.border_width is not None:
                return length_in_pixels(spec.border_width, w.os_window_id)
        return w.effective_border()

    def set_geometry(self, geom: WindowGeometry) -> None:
        "Called by layouts to allocate an area to this group. When the group has docks, the area is shared with them."
        self.allocated_geometry = geom
        if not self.docks:
            self.set_content_geometry(geom)

    def set_content_geometry(self, geom: WindowGeometry) -> None:
        if self.windows and self.windows[0].show_title_bar and geom.ynum > 1:
            geom = compensatory_padding_away_from_title_bar(geom, get_options().window_title_bar == 'top')
        for w in self.windows:
            w.set_geometry(geom)

    @property
    def default_bg(self) -> Color:
        if self.windows:
            w = self.windows[-1]
            return w.screen.color_profile.default_bg or get_options().background
        return get_options().background

    @property
    def geometry(self) -> WindowGeometry | None:
        if self.windows:
            w = self.windows[-1]
            return w.geometry
        return None

    @property
    def is_visible_in_layout(self) -> bool:
        if self.windows:
            w = self.windows[-1]
            return w.is_visible_in_layout
        return False


class WindowList:
    force_show_title_bars: bool = False

    def __init__(self, tab: TabType, os_window_docks: list[WindowGroup] | None = None, os_window_floats: list[WindowGroup] | None = None) -> None:
        self.all_windows: list[WindowType] = []
        self.id_map: dict[int, WindowType] = {}
        # The normal window groups, these are the only groups layouts arrange
        self.groups: list[WindowGroup] = []
        # Groups docked to the edges of the tab, outermost first
        self.tab_docks: list[WindowGroup] = []
        # Groups docked to the edges of the OS window, outermost first. This
        # list is shared by all the tabs in an OS window, so that every tab
        # reserves space for them. Their windows are present only in the tab
        # that hosts them, which is the active tab, see TabManager.
        self.os_window_docks: list[WindowGroup] = [] if os_window_docks is None else os_window_docks
        # Groups floating over the tab, bottommost first
        self.tab_floats: list[WindowGroup] = []
        # Groups floating over the OS window, bottommost first. Shared by all
        # the tabs in an OS window and hosted like the OS window docks.
        self.os_window_floats: list[WindowGroup] = [] if os_window_floats is None else os_window_floats
        # True when the windows of the OS window docks and floats are in this list
        self.hosts_os_window_docks = False
        # Docks and floats whose owner group has been removed, kept until their windows are closed
        self.orphaned_docks: list[WindowGroup] = []
        self._active_group_idx: int = -1
        # Non-zero when a docked or floating group has the focus. In that case,
        # _active_group_idx refers to the normal group that was last active.
        self._active_attached_id: int = 0
        self.active_group_history: Deque[int] = deque((), 64)
        self.tabref = weakref.ref(tab)

    def __len__(self) -> int:
        return len(self.all_windows)

    def __bool__(self) -> bool:
        return bool(self.all_windows)

    def __iter__(self) -> Iterator[WindowType]:
        return iter(self.all_windows)

    def __contains__(self, window: WindowOrId) -> bool:
        q = window if isinstance(window, int) else window.id
        return q in self.id_map

    def serialize_state(self) -> dict[str, Any]:
        return {
            'active_group_idx': self.active_group_idx,
            'active_group_history': list(self.active_group_history),
            'window_groups': [g.serialize_state() for g in self.groups],
            'tab_docks': [g.serialize_state() for g in self.tab_docks],
            'os_window_docks': [g.serialize_state() for g in self.hosted_os_window_docks()],
            'tab_floats': [g.serialize_state() for g in self.tab_floats],
            'os_window_floats': [g.serialize_state() for g in self.hosted_os_window_floats()],
        }

    def serialize_layout_state(self) -> dict[str, Any]:
        return {
            'active_group_idx': self.active_group_idx,
            'active_group_history': list(self.active_group_history),
            'window_groups': [g.serialize_layout_state() for g in self.groups],
        }

    def unserialize_layout_state(self, state: dict[str, Any], window_id_map: dict[int, int], apply: bool = True) -> dict[int, int] | None:
        """
        Returns a map of serialized group id to current group id. With apply=False the
        map is computed but the window list is left unchanged, so that the state of
        several layouts can be restored while only one of them orders the windows.
        """
        # Docked and floating windows are not part of the layout state
        if not {w.id for g in self.groups for w in g}.issubset(window_id_map.values()):
            # some window in this collection does not correspond to a
            # serialized window
            return None
        ans = {}
        gmap = {g.id: g for g in self.groups}
        present_wids_map = {g.id: {w.id for w in g} for g in self.groups}

        def unmapped_group_having_subset_of_windows(wids: Sequence[int]) -> Iterator[WindowGroup]:
            mapped_wids = set()
            for wid in wids:
                new_wid = window_id_map.get(wid)
                if new_wid is not None:
                    mapped_wids.add(new_wid)
            for gid in tuple(gmap):
                present_wids = present_wids_map[gid]
                if present_wids.issubset(mapped_wids):
                    yield gmap.pop(gid)
                    break

        for wg in state['window_groups']:
            old_group_id = wg['id']
            for group in unmapped_group_having_subset_of_windows(wg['window_ids']):
                ans[old_group_id] = group.id
        # check that all the groups present were also in the serialized state.
        # there could have been extra windows/groups in the serialized state,
        # we ignore them.
        if len(ans) != len(self.groups):
            return None
        if not apply:
            return ans
        gmap = {g.id: g for g in self.groups}
        groups = []
        for wg in state['window_groups']:
            old_group_id = wg['id']
            if new_group_id := ans.get(old_group_id):
                groups.append(g := gmap[new_group_id])
                new_window_ids = []
                for old_window_id in wg['window_ids']:
                    if new_window_id := window_id_map.get(old_window_id):
                        new_window_ids.append(new_window_id)
                g.unserialize_layout_state(new_window_ids)
        active_group = self.active_main_group
        self.groups = groups
        if active_group is not None:
            for i, g in enumerate(self.groups):
                if g is active_group:
                    self._active_group_idx = i
                    break
        history = []
        for old_wid in state['active_group_history']:
            if new_wid := window_id_map.get(old_wid):
                history.append(new_wid)
        self.active_group_history = deque(history, 64)
        return ans

    @property
    def active_group_idx(self) -> int:
        "The index of the active normal group. When a dock or float has focus, this is the normal group that was last active."
        return self._active_group_idx

    @property
    def active_window_history(self) -> list[int]:
        ans = []
        seen = set()
        gid_map = {g.id: g for g in self.iter_all_groups()}
        for gid in self.active_group_history:
            g = gid_map.get(gid)
            if g is not None:
                w = g.active_window_id
                if w > 0 and w not in seen:
                    seen.add(w)
                    ans.append(w)
        return ans

    def notify_on_active_window_change(self, old_active_window: WindowType | None, new_active_window: WindowType | None) -> None:
        if old_active_window is not None:
            old_active_window.focus_changed(False)
        if new_active_window is not None:
            new_active_window.focus_changed(True)
        tab = self.tabref()
        if tab is not None:
            tab.active_window_changed()

    def notify_on_change(self, old_active_window: WindowType | None, old_active_main_window: WindowType | None) -> bool:
        """
        Notify the tab if the active window changed or, when a dock or float has
        the focus, if the active window of the active normal group changed, as
        that can be the window that supplies the title of the tab, see Tab.title_window.
        Returns True if the active window changed.
        """
        new_active_window = self.active_window
        if new_active_window is not old_active_window:
            self.notify_on_active_window_change(old_active_window, new_active_window)
            return True
        if self.active_main_window is not old_active_main_window and (tab := self.tabref()) is not None:
            tab.title_window_changed()
        return False

    def _push_to_history(self, g: WindowGroup | None) -> None:
        if g is not None:
            with suppress(ValueError):
                self.active_group_history.remove(g.id)
            self.active_group_history.append(g.id)

    @property
    def modal_group(self) -> WindowGroup | None:
        """
        The topmost floating group that is a modal popup, see
        Window.is_modal_popup. A hidden popup is not modal, as it cannot be
        seen, it becomes modal again when it is shown.
        """
        ans = None
        for g in self.iter_float_groups():
            # A window being closed is no longer in id_map and is not modal
            if g.floating is not None and not g.floating.hidden and any(w.is_modal_popup and w.id in self.id_map for w in g):
                ans = g
        return ans

    @property
    def modal_window(self) -> WindowType | None:
        "The modal popup that has the focus and gets all input, if any"
        g = self.modal_group
        return None if g is None else self.id_map.get(g.active_window_id)

    def focus_modal_group(self, notify: bool = True) -> bool:
        "Give the focus to the modal popup, if there is one and it does not have the focus. Returns True if the focus changed."
        if (m := self.modal_group) is not None and self.active_group is not m:
            return self._set_active_group(m, notify)
        return False

    def focus_blocked_by_modal(self, group: WindowGroup | None) -> bool:
        "True if focusing group is not allowed, because a modal popup keeps the focus until it is closed"
        m = self.modal_group
        return m is not None and group is not m

    def set_active_group_idx(self, i: int, notify: bool = True) -> bool:
        changed = False
        if 0 <= i < len(self.groups) and self.focus_blocked_by_modal(self.groups[i]):
            return False
        if 0 <= i < len(self.groups) and (i != self._active_group_idx or self._active_attached_id):
            old_active_window = self.active_window
            self._push_to_history(self.active_group)
            self._active_group_idx = i
            self._active_attached_id = 0
            new_active_window = self.active_window
            if old_active_window is not new_active_window:
                if notify:
                    self.notify_on_active_window_change(old_active_window, new_active_window)
                changed = True
        return changed

    def _set_active_attached(self, group: WindowGroup, notify: bool = True) -> bool:
        if not group.is_attached or not group.focusable or group.id == self._active_attached_id or self.focus_blocked_by_modal(group):
            return False
        old_active_window = self.active_window
        self._push_to_history(self.active_group)
        self._active_attached_id = group.id
        if group.floating is not None:
            self.raise_float(group)
        # A docked or floating group is part of its owner, so focusing it makes
        # the owner the active normal group
        if (owner := self.dock_owner(group)) is not None:
            self._active_group_idx = self.groups.index(owner)
        new_active_window = self.active_window
        if old_active_window is not new_active_window:
            if notify:
                self.notify_on_active_window_change(old_active_window, new_active_window)
            return True
        return False

    def _set_active_group(self, g: WindowGroup, notify: bool = True) -> bool:
        if g.is_attached:
            return self._set_active_attached(g, notify)
        for i, q in enumerate(self.groups):
            if q is g:
                return self.set_active_group_idx(i, notify)
        return False

    def set_active_group(self, group_id: int) -> bool:
        if (g := self.group_for_id(group_id)) is not None:
            return self._set_active_group(g)
        return False

    def change_tab(self, tab: TabType) -> None:
        self.tabref = weakref.ref(tab)

    def iter_windows_with_visibility(self) -> Iterator[tuple[WindowType, bool]]:
        for g in self.groups:
            aw = g.active_window_id
            for window in g:
                yield window, window.id == aw

    def iter_all_layoutable_groups(self, only_visible: bool = False) -> Iterator[WindowGroup]:
        return iter(g for g in self.groups if g.is_visible_in_layout) if only_visible else iter(self.groups)

    def iter_dock_groups(self, only_visible: bool = False) -> Iterator[WindowGroup]:
        "Iterate over the tab docks, the docks of every normal group and the OS window docks, if hosted"
        for d in self.tab_docks:
            if not only_visible or d.is_visible_in_layout:
                yield d
        for g in self.groups:
            for d in g.docks:
                if not only_visible or d.is_visible_in_layout:
                    yield d
        for d in self.hosted_os_window_docks():
            if not only_visible or d.is_visible_in_layout:
                yield d

    def iter_float_groups(self, only_visible: bool = False) -> Iterator[WindowGroup]:
        "Iterate over the floats of every normal group, the tab floats and the OS window floats, if hosted, bottommost first"
        for g in self.groups:
            for f in g.floats:
                if not only_visible or f.is_visible_in_layout:
                    yield f
        for f in self.tab_floats:
            if not only_visible or f.is_visible_in_layout:
                yield f
        for f in self.hosted_os_window_floats():
            if not only_visible or f.is_visible_in_layout:
                yield f

    def float_container(self, group: WindowGroup) -> list[WindowGroup] | None:
        "The list of floats that group is in, which defines their stacking order"
        for container in chain((self.tab_floats, self.os_window_floats), (g.floats for g in self.groups)):
            if any(f is group for f in container):
                return container
        return None

    def raise_float(self, group: WindowGroup) -> bool:
        """
        Put a floating group on top of the other floats in its container. Floats
        over windows are always below floats over the tab, which are always below
        floats over the OS window. Returns True if the stacking order changed.
        """
        if (container := self.float_container(group)) is None or container[-1] is group:
            return False
        container.remove(group)
        container.append(group)
        return True

    def set_float_hidden(self, group: WindowGroup, hidden: bool) -> bool:
        """
        Hide or show a floating group. A shown group is raised and focused, if it
        is focusable. When the focused group is hidden, the focus goes to the
        previously active group. Returns True if the group was changed.
        """
        if group.floating is None or group.floating.hidden == hidden:
            return False
        group.floating = group.floating._replace(hidden=hidden)
        if hidden:
            if group.id == self._active_attached_id:
                self.make_previous_group_active()
        else:
            group.cascade_pending = True
            self.raise_float(group)
            self._set_active_group(group)
        return True

    def is_in_float(self, window: WindowType) -> bool:
        return any(window in g for g in self.iter_float_groups())

    def iter_attached_groups(self, only_visible: bool = False) -> Iterator[WindowGroup]:
        "Iterate over all docked and then all floating groups"
        yield from self.iter_dock_groups(only_visible)
        yield from self.iter_float_groups(only_visible)

    @property
    def has_docks(self) -> bool:
        """
        True if any docks are shown alongside the windows of the layout. The OS
        window docks count even when this list does not host them, as every tab
        in the OS window reserves space for them. Docks of groups hidden by the
        layout count too, so that the spacing of windows does not change when
        switching between groups. Orphaned docks are hidden and do not count.
        """
        return bool(self.os_window_docks or self.tab_docks) or any(g.docks for g in self.groups)

    def hosted_os_window_docks(self) -> Sequence[WindowGroup]:
        "The OS window docks if this list hosts them, outermost first"
        return self.os_window_docks if self.hosts_os_window_docks else ()

    def hosted_os_window_floats(self) -> Sequence[WindowGroup]:
        "The OS window floats if this list hosts them, bottommost first"
        return self.os_window_floats if self.hosts_os_window_docks else ()

    def is_os_window_dock(self, group: WindowGroup) -> bool:
        return any(g is group for g in self.os_window_docks)

    def is_os_window_float(self, group: WindowGroup) -> bool:
        return any(g is group for g in self.os_window_floats)

    def is_in_os_window_dock(self, window: WindowType) -> bool:
        return any(window in g for g in self.hosted_os_window_docks())

    def is_in_os_window_scope(self, window: WindowType) -> bool:
        "True if window is in an OS window dock or float, which do not belong to any one tab"
        return any(window in g for g in chain(self.hosted_os_window_docks(), self.hosted_os_window_floats()))

    def iter_os_window_scoped_windows(self) -> Iterator[WindowType]:
        "The windows of the OS window docks and floats, if this list hosts them"
        for g in chain(self.hosted_os_window_docks(), self.hosted_os_window_floats()):
            yield from g

    def iter_tab_windows(self) -> Iterator[WindowType]:
        "All windows except those in the OS window docks and floats, which do not belong to any one tab"
        dock_windows = {w.id for w in self.iter_os_window_scoped_windows()}
        for w in self.all_windows:
            if w.id not in dock_windows:
                yield w

    @property
    def has_tab_windows(self) -> bool:
        return next(self.iter_tab_windows(), None) is not None

    def release_os_window_docks(self) -> list[WindowType]:
        """
        Remove the windows of the OS window docks and floats from this list, when it hosts
        them. Their groups remain, as they are shared by all tabs in the OS window.
        Returns the removed windows. Does not send focus change notifications.
        """
        if not self.hosts_os_window_docks:
            return []
        ans = list(self.iter_os_window_scoped_windows())
        self.hosts_os_window_docks = False
        if self._active_attached_id and any(g.id == self._active_attached_id for g in chain(self.os_window_docks, self.os_window_floats)):
            self._active_attached_id = 0
        for w in ans:
            with suppress(ValueError):
                self.all_windows.remove(w)
            self.id_map.pop(w.id, None)
        return ans

    def adopt_os_window_docks(self) -> list[WindowType]:
        "Add the windows of the OS window docks and floats to this list. Returns the added windows."
        ans: list[WindowType] = []
        self.hosts_os_window_docks = True
        for w in self.iter_os_window_scoped_windows():
            if w.id not in self.id_map:
                self.all_windows.append(w)
                self.id_map[w.id] = w
                ans.append(w)
        return ans

    def iter_all_groups(self) -> Iterator[WindowGroup]:
        yield from self.groups
        yield from self.iter_attached_groups()
        yield from self.orphaned_docks

    def iter_visible_groups(self) -> Iterator[WindowGroup]:
        "All visible groups, normal, docked and floating, in the order they are drawn"
        yield from self.iter_all_layoutable_groups(only_visible=True)
        yield from self.iter_attached_groups(only_visible=True)

    def dock_owner(self, group: WindowGroup) -> WindowGroup | None:
        "The normal group a dock or float belongs to, or None for tab and OS window docks and floats"
        for g in self.groups:
            for d in chain(g.docks, g.floats):
                if d is group:
                    return g
        return None

    def is_last_normal_window(self, window: WindowType) -> bool:
        "True if no normal groups remain when window is closed"
        return len(self.groups) == 1 and len(self.groups[0]) == 1 and window in self.groups[0]

    def windows_attached_to(self, window: WindowType) -> Iterator[WindowType]:
        "The windows docked to or floating over the group of window, if window is the only one in it, as they are closed along with the group"
        if (g := self.group_for_window(window)) is not None and len(g) == 1:
            for attached in chain(g.docks, g.floats):
                yield from attached

    def groups_to_save(
        self, os_window_docks: Iterable[WindowGroup] = (), os_window_floats: Iterable[WindowGroup] = ()
    ) -> Iterator[tuple[WindowGroup, DockScope | None]]:
        """
        The groups with what they are docked to or float over, in the order in
        which they have to be created again. The docks and floats of a normal
        group follow it, so that it is the active group when they are created. Tab
        docks and floats come next, followed by the OS window docks and floats,
        if specified. Modal floats, along with any overlays in their groups, are
        left out: they are transient dialogs, restoring one would block its tab.
        """

        def attached(docks: Iterable[WindowGroup], floats: Iterable[WindowGroup], scope: DockScope) -> Iterator[tuple[WindowGroup, DockScope]]:
            yield from ((d, scope) for d in docks if d.dock is not None)
            yield from ((f, scope) for f in floats if f.floating is not None and not f.floating.modal)

        for g in self.groups:
            yield g, None
            yield from attached(g.docks, g.floats, 'window')
        yield from attached(self.tab_docks, self.tab_floats, 'tab')
        yield from attached(os_window_docks, os_window_floats, 'os-window')

    def main_window_for(self, window: WindowType) -> WindowType | None:
        "The window itself if it is a normal window, otherwise the active window of the normal group nearest to the dock or float"
        g = self.group_for_window(window)
        if g is None or not g.is_attached:
            return window if g is not None else None
        owner = self.dock_owner(g) or self.active_main_group
        return None if owner is None else self.id_map.get(owner.active_window_id)

    def popup_target_for(self, window: WindowType, over_tab: bool = False) -> tuple[WindowGroup | None, bool]:
        """
        What a popup for the window should float over, as (dock_owner,
        os_window_dock) suitable for add_window(). Popups float over the group
        of a normal window, or over the tab, when over_tab is True. For docked
        and floating windows they float over whatever the window is attached
        to, or the tab if that is lower in the stacking order, so that they are
        drawn above it.
        """
        g = self.group_for_window(window)
        if g is None:
            return None, False
        if over_tab:
            return None, self.popup_target_for(window)[1]
        if not g.is_attached:
            return g, False
        scope = g.float_scope if g.floating is not None else g.dock_scope
        if scope == 'os-window':
            return None, self.hosts_os_window_docks
        if scope == 'window':
            return self.dock_owner(g), False
        return None, False

    def iter_windows_with_number(self, only_visible: bool = True) -> Iterator[tuple[int, WindowType]]:
        for i, g in enumerate(self.groups):
            if not only_visible or g.is_visible_in_layout:
                aw = g.active_window_id
                for window in g:
                    if window.id == aw:
                        yield i, window
                        break
        # Focusable docks and floats are numbered after the normal groups
        num = len(self.groups)
        for g in self.iter_attached_groups():
            if g.focusable and (not only_visible or g.is_visible_in_layout):
                if (w := self.id_map.get(g.active_window_id)) is not None:
                    yield num, w
                    num += 1

    def visual_select_chars_covered(self, windows: Iterable[WindowType], cell_width: int, cell_height: int) -> bool:
        """
        True if the character that identifies any of the specified windows, when
        selecting windows visually, would be covered, even partly, by a
        floating window drawn above it.
        """
        floats = [(g, edges) for g in self.iter_float_groups(only_visible=True) if (edges := g.frame_edges()) is not None]
        if not floats:
            return False
        for w in windows:
            if (r := visual_select_char_rect(w.render_geometry, cell_width, cell_height)) is None:
                continue
            group = self.group_for_window(w)
            # Only the floats drawn after the group of the window can cover it
            above = floats
            for i, (g, _) in enumerate(floats):
                if g is group:
                    above = floats[i + 1 :]
                    break
            if any(r[0] < e[2] and e[0] < r[2] and r[1] < e[3] and e[1] < r[3] for _, e in above):
                return True
        return False

    def _most_recent_main_group_idx(self) -> int:
        gid_map = {g.id: i for i, g in enumerate(self.groups)}
        for gid in reversed(self.active_group_history):
            if (x := gid_map.get(gid)) is not None:
                return x
        return len(self.groups) - 1

    def _previous_group_in_history(self, which: int = 1, exclude: WindowGroup | None = None) -> WindowGroup | None:
        "The which-th most recently focused group, other than exclude, that still exists and can be focused, if any"
        gid_map = {g.id: g for g in self.groups}
        for d in self.iter_attached_groups():
            if d.focusable and d is not exclude:
                gid_map[d.id] = d
        for gid in reversed(self.active_group_history):
            if (x := gid_map.get(gid)) is not None:
                which -= 1
                if which < 1:
                    return x
        return None

    def make_previous_group_active(self, which: int = 1, notify: bool = True) -> None:
        if (x := self._previous_group_in_history(max(1, which))) is not None:
            self._set_active_group(x, notify=notify)
        else:
            self.set_active_group_idx(len(self.groups) - 1, notify=notify)

    @property
    def num_groups(self) -> int:
        return len(self.groups)

    def window_for_id(self, x: int) -> WindowType | None:
        return self.id_map.get(x)

    def group_for_window(self, x: WindowOrId) -> WindowGroup | None:
        q = self.id_map[x] if isinstance(x, int) else x
        for g in self.iter_all_groups():
            if q in g:
                return g
        return None

    def float_for_window_id(self, window_id: int) -> WindowGroup | None:
        "The floating group containing the window, None if the window is not floating or not in this list"
        if (w := self.id_map.get(window_id)) is not None and (g := self.group_for_window(w)) is not None and g.floating is not None:
            return g
        return None

    def dock_for_window_id(self, window_id: int) -> WindowGroup | None:
        "The docked group containing the window, None if the window is not docked or not in this list"
        if (w := self.id_map.get(window_id)) is not None and (g := self.group_for_window(w)) is not None and g.dock is not None:
            return g
        return None

    def group_for_id(self, gid: int) -> WindowGroup | None:
        for g in self.iter_all_groups():
            if g.id == gid:
                return g
        return None

    def group_idx_for_window(self, x: WindowOrId) -> int | None:
        "The index of the normal group containing the window, None for docked and floating windows"
        q = self.id_map[x] if isinstance(x, int) else x
        for i, g in enumerate(self.groups):
            if q in g:
                return i
        return None

    def move_window_to_top_of_group(self, window: WindowType) -> bool:
        g = self.group_for_window(window)
        if g is None:
            return False
        before, before_main = self.active_window, self.active_main_window
        if not g.move_window_to_top_of_group(window):
            return False
        return self.notify_on_change(before, before_main)

    def windows_in_group_of(self, x: WindowOrId) -> Iterator[WindowType]:
        g = self.group_for_window(x)
        if g is not None:
            return iter(g)
        return iter(())

    @property
    def active_attached(self) -> WindowGroup | None:
        "The docked or floating group that has focus, if any"
        if self._active_attached_id:
            for g in self.iter_attached_groups():
                if g.id == self._active_attached_id:
                    return g
        return None

    @property
    def active_dock(self) -> WindowGroup | None:
        g = self.active_attached
        return g if g is not None and g.dock is not None else None

    @property
    def active_float(self) -> WindowGroup | None:
        g = self.active_attached
        return g if g is not None and g.floating is not None else None

    @property
    def active_main_group(self) -> WindowGroup | None:
        "The active normal group, this is the owner of the active dock or float if one owned by a group has focus"
        if 0 <= self._active_group_idx < len(self.groups):
            return self.groups[self._active_group_idx]
        return None

    @property
    def active_group(self) -> WindowGroup | None:
        "The group that has focus, which may be a dock or a float"
        return self.active_attached or self.active_main_group

    @property
    def active_window(self) -> WindowType | None:
        g = self.active_group
        return None if g is None else self.id_map.get(g.active_window_id)

    @property
    def active_main_window(self) -> WindowType | None:
        g = self.active_main_group
        return None if g is None else self.id_map.get(g.active_window_id)

    @property
    def active_group_main(self) -> WindowType | None:
        g = self.active_group
        return None if g is None else self.id_map.get(g.main_window_id)

    def set_active_window_group_for(self, x: WindowOrId, for_keep_focus: WindowType | None = None) -> None:
        try:
            q = self.id_map[x] if isinstance(x, int) else x
        except KeyError:
            return
        if (group := self.group_for_window(q)) is not None:
            self._set_active_group(group)
            h = self.active_group_history
            if for_keep_focus and len(h) > 2 and h[-2] == for_keep_focus.id and h[-1] != for_keep_focus.id:
                h.pop()
                h.pop()

    def add_window(
        self,
        window: WindowType,
        group_of: WindowOrId | None = None,
        next_to: WindowOrId | None = None,
        before: bool = False,
        make_active: bool = True,
        head_of_group: bool = False,
        dock: DockSpec | None = None,
        dock_owner: WindowGroup | None = None,
        os_window_dock: bool = False,
        floating: FloatSpec | None = None,
    ) -> WindowGroup:
        """
        Add a window. When dock is specified a new docked group is created, at
        the edge of dock_owner if specified, otherwise at the edge of the OS
        window if os_window_dock is True, otherwise at the edge of the tab.
        Similarly, when floating is specified a new floating group is created,
        over dock_owner if specified, otherwise over the OS window if
        os_window_dock is True, otherwise over the tab.
        """
        if dock is not None and floating is not None:
            raise ValueError('A window cannot be both docked and floating')
        if (dock is not None or floating is not None) and group_of is None:
            what = 'docked to' if floating is None else 'floated over'
            if os_window_dock and not self.hosts_os_window_docks:
                raise ValueError(f'Windows can only be {what} the OS window in the tab that has its docks and floats')
            if dock_owner is not None and (dock_owner.is_attached or dock_owner not in self.groups):
                raise ValueError(f'Windows can only be {what} normal window groups present in this tab')
        self.all_windows.append(window)
        self.id_map[window.id] = window
        target_group: WindowGroup | None = None

        if group_of is not None:
            target_group = self.group_for_window(group_of)
        if target_group is None and dock is not None:
            if dock_owner is not None:
                target_group = WindowGroup(dock, 'window')
                dock_owner.docks.append(target_group)
            elif os_window_dock:
                target_group = WindowGroup(dock, 'os-window')
                self.os_window_docks.append(target_group)
            else:
                target_group = WindowGroup(dock, 'tab')
                self.tab_docks.append(target_group)
            make_active = make_active and dock.focusable
        if target_group is None and floating is not None:
            if dock_owner is not None:
                target_group = WindowGroup(floating=floating, float_scope='window')
                dock_owner.floats.append(target_group)
            elif os_window_dock:
                target_group = WindowGroup(floating=floating, float_scope='os-window')
                self.os_window_floats.append(target_group)
            else:
                target_group = WindowGroup(floating=floating, float_scope='tab')
                self.tab_floats.append(target_group)
            make_active = make_active and floating.focusable
            target_group.cascade_pending = True
        if target_group is None and next_to is not None:
            q = self.id_map[next_to] if isinstance(next_to, int) else next_to
            pos = -1
            for i, g in enumerate(self.groups):
                if q in g:
                    pos = i
                    break
            if pos > -1:
                target_group = WindowGroup()
                self.groups.insert(pos + (0 if before else 1), target_group)
        if target_group is None:
            target_group = WindowGroup()
            if before:
                self.groups.insert(0, target_group)
            else:
                self.groups.append(target_group)

        old_active_window, old_active_main_window = self.active_window, self.active_main_window
        target_group.add_window(window, head_of_group=head_of_group)
        if make_active:
            self._set_active_group(target_group, notify=False)
        self.notify_on_change(old_active_window, old_active_main_window)
        return target_group

    def remove_window(self, x: WindowOrId) -> None:
        old_active_window = self.active_window
        q = self.id_map[x] if isinstance(x, int) else x
        try:
            self.all_windows.remove(q)
        except ValueError:
            pass
        self.id_map.pop(q.id, None)
        group = self.group_for_window(q)
        if group is not None:
            if group.floating is not None and group.id == self._active_attached_id and len(group) == 1:
                self._focus_previous_before_closing_float(group)
            group.remove_window(q)
            if not group:
                if group.is_attached:
                    self._remove_attached_group(group)
                else:
                    self._remove_main_group(group)
        if (modal := self.modal_group) is not None and self.active_group is not modal:
            # The focus returns to a modal popup below the removed window, as when closing a popup over a popup
            self._set_active_attached(modal, notify=False)
        new_active_window = self.active_window
        if old_active_window is not new_active_window:
            self.notify_on_active_window_change(old_active_window, new_active_window)

    def _focus_previous_before_closing_float(self, group: WindowGroup) -> None:
        """
        The focused floating group is being closed, give the focus to the
        previously focused group. This is done before the group is removed, as
        otherwise the focus would pass through its owner, putting the owner at
        the top of the focus history. When there is no previously focused group,
        the focus goes to the active normal group, once the group is removed.
        """
        if (previous := self._previous_group_in_history(exclude=group)) is not None:
            self._set_active_group(previous, notify=False)
        # Focusing previous pushes the closing group to the history
        with suppress(ValueError):
            self.active_group_history.remove(group.id)

    def _remove_attached_group(self, group: WindowGroup) -> None:
        containers = [self.tab_docks, self.orphaned_docks, self.os_window_docks, self.tab_floats, self.os_window_floats]
        containers += [g.docks for g in self.groups] + [g.floats for g in self.groups]
        for container in containers:
            if group in container:
                container.remove(group)
                break
        if group.id == self._active_attached_id:
            # focus returns to the normal group that was active
            self._active_attached_id = 0

    def _remove_main_group(self, group: WindowGroup) -> None:
        i = self.groups.index(group)
        del self.groups[i]
        if group.docks or group.floats:
            # The windows in these docks and floats are closed by the tab
            if any(d.id == self._active_attached_id for d in chain(group.docks, group.floats)):
                self._active_attached_id = 0
            self.orphaned_docks.extend(group.docks)
            self.orphaned_docks.extend(group.floats)
            group.docks, group.floats = [], []
        if self.groups:
            if self.active_group_idx == i:
                if self._active_attached_id:
                    # A tab or OS window dock or float has focus, so just pick a new active normal group
                    self._active_group_idx = self._most_recent_main_group_idx()
                else:
                    self.make_previous_group_active(notify=False)
            elif self.active_group_idx > i:
                # The active group shifted down by one
                self._active_group_idx -= 1
            if (attached := self.active_attached) is not None and (owner := self.dock_owner(attached)) is not None:
                # The active normal group must remain the owner of the active dock or float
                self._active_group_idx = self.groups.index(owner)
        else:
            self._active_group_idx = -1
            self._promote_float()

    def float_to_promote(self) -> WindowGroup | None:
        """
        The group floating over the tab that becomes a normal group when the last
        normal group is removed, because of its on-last-window-close setting.
        Prefers the most recently focused shown group, then the topmost
        shown one and then the topmost hidden one. Groups that are
        about to go away, as when closing the whole tab, are not considered.
        """
        candidates: list[WindowGroup] = []
        shown: dict[int, WindowGroup] = {}
        for g in self.tab_floats:
            if (spec := g.floating) is None or spec.on_last_window_close != 'promote' or spec.modal or all(w.marked_for_close for w in g):
                continue
            candidates.append(g)
            if not spec.hidden:
                shown[g.id] = g
        for gid in chain((self._active_attached_id,), reversed(self.active_group_history)):
            if (ans := shown.get(gid)) is not None:
                return ans
        return next(chain(reversed(shown.values()), reversed(candidates)), None)

    def _promote_float(self) -> None:
        if (group := self.float_to_promote()) is None:
            return
        self.tab_floats.remove(group)
        group.stop_floating()
        self.groups.append(group)
        self._active_group_idx = 0
        if self._active_attached_id == group.id:
            # It keeps the focus, as a normal group
            self._active_attached_id = 0

    def active_window_in_nth_group(self, n: int, clamp: bool = False) -> WindowType | None:
        if clamp:
            n = max(0, min(n, self.num_groups - 1))
        if 0 <= n < self.num_groups:
            return self.id_map.get(self.groups[n].active_window_id)
        return None

    def active_window_in_group_id(self, group_id: int) -> WindowType | None:
        if (g := self.group_for_id(group_id)) is not None:
            return self.id_map.get(g.active_window_id)
        return None

    def activate_next_window_group(self, delta: int) -> None:
        if self.groups:
            self.set_active_group_idx(wrap_increment(self.active_group_idx, self.num_groups, delta))

    def move_window_group(self, by: int | None = None, to_group: int | None = None) -> bool:
        if self.active_group_idx < 0 or not self.groups or self._active_attached_id:
            return False
        target = -1
        if by is not None:
            target = wrap_increment(self.active_group_idx, self.num_groups, by)
        if to_group is not None:
            for i, group in enumerate(self.groups):
                if group.id == to_group:
                    target = i
                    break
        if target > -1:
            if target == self.active_group_idx:
                return False
            self.groups[self.active_group_idx], self.groups[target] = self.groups[target], self.groups[self.active_group_idx]
            self.set_active_group_idx(target)
            return True
        return False

    def insert_window_group_next_to(self, target_group_id: int, after: bool) -> bool:
        """Move the active window group immediately before or after target_group_id.

        Unlike move_window_group (which swaps), this is a positional insert that
        preserves the relative order of all other groups.
        """
        src_idx = self.active_group_idx
        if src_idx < 0 or not self.groups or self._active_attached_id:
            return False
        target_idx = next((i for i, g in enumerate(self.groups) if g.id == target_group_id), -1)
        if target_idx < 0 or src_idx == target_idx:
            return False
        group = self.groups.pop(src_idx)
        # All indices above src shift down by one after the pop
        if src_idx < target_idx:
            target_idx -= 1
        insert_pos = target_idx + (1 if after else 0)
        self.groups.insert(insert_pos, group)
        self.set_active_group_idx(insert_pos)
        return True

    def compute_needs_borders_map(self, draw_active_borders: bool) -> dict[int, bool]:
        ag = self.active_group
        return {gr.id: ((gr is ag and draw_active_borders) or gr.needs_attention) for gr in self.iter_all_groups()}

    @property
    def has_more_than_one_visible_group(self) -> bool:
        # Floats are not counted, as they must not change how the layout arranges the other windows
        ans = 0
        for gr in chain(self.iter_all_layoutable_groups(only_visible=True), self.iter_dock_groups(only_visible=True)):
            ans += 1
            if ans > 1:
                return True
        return False
