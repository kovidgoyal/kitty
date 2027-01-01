#!/usr/bin/env python
# License: GPLv3 Copyright: 2026, Kovid Goyal <kovid at kovidgoyal.net>

# Collects the tabs or windows shown by the choose-window kitten, for the
# select_tab and select_window actions. The kitten shows thumbnails of them,
# which are added directly to the images of its window.

import os
import shlex
from collections.abc import Iterator, Sequence
from math import ceil, sqrt
from typing import TYPE_CHECKING, Literal, NamedTuple, TypedDict

from .child import cached_process_data
from .fast_data_types import monotonic, viewport_for_window

if TYPE_CHECKING:
    from .boss import Boss
    from .tabs import Tab, TabManager
    from .types import WindowGeometry
    from .window import Window

Kind = Literal['tab', 'window']
# In seconds. Thumbnails not ready in this time are not shown, so that the chooser always opens quickly
MAX_CAPTURE_TIME = 0.2
# The kitten does not show thumbnails much wider than this when there are too many to fit without scrolling
MIN_THUMBNAIL_CELLS = 48


class Thumbnail(NamedTuple):
    rgba: bytes
    width: int
    height: int


class Pane(TypedDict):
    id: int
    title: str
    # The left, top, right and bottom edges, as fractions of the size of the tab
    rect: tuple[float, float, float, float]


class Item(TypedDict):
    id: int
    title: str
    subtitle: str
    # Shown for the current item only
    details: list[str]
    # Matched in addition to the title when searching
    search: list[str]
    # Zero if there is no thumbnail
    image_id: int
    width: int
    height: int
    # The visible windows in a tab, topmost first, for clicking on them in the thumbnail
    panes: list[Pane]


class Section(TypedDict):
    title: str
    count: int


class ChooserData(TypedDict):
    kind: Kind
    # Items are in order of sections, one section per OS window
    items: list[Item]
    sections: list[Section]


def tabs_by_recent_use(tm: 'TabManager') -> Iterator['Tab']:
    "The active tab, then the previously active ones, most recent first, then those that were never active"
    seen: set[int] = set()
    ids = [] if tm.active_tab is None else [tm.active_tab.id]
    ids.extend(reversed(tm.active_tab_history))
    for tab_id in ids:
        if tab_id not in seen and (tab := tm.tab_for_id(tab_id)) is not None:
            seen.add(tab_id)
            yield tab
    for tab in tm:
        if tab.id not in seen:
            yield tab


def selectable_windows(tab: 'Tab') -> Iterator['Window']:
    for g in tab.windows.iter_all_groups():
        if (w := tab.windows.window_for_id(g.active_window_id)) is not None and not w.is_modal_popup and (not g.is_attached or can_focus(tab, w)):
            yield w


def can_focus(tab: 'Tab', w: 'Window') -> bool:
    g = tab.windows.group_for_window(w)
    if g is None:
        return False
    # Hidden floats are shown when they are given focus
    return g.floating.focusable if g.floating is not None else g.focusable


def windows_by_recent_use(tm: 'TabManager') -> list['Window']:
    "The active window then the other windows in all tabs, most recently focused first"
    at = tm.active_tab
    active = None if at is None else at.active_window
    windows = [w for tab in tabs_by_recent_use(tm) for w in selectable_windows(tab)]
    return sorted(windows, key=lambda w: (w is not active, -w.last_focused_at))


def os_windows_by_recent_use(boss: 'Boss', current: 'TabManager | None') -> list['TabManager']:
    def last_focused_at(tm: 'TabManager') -> float:
        return max((w.last_focused_at for tab in tm for w in tab), default=0.0)

    return sorted(boss.all_tab_managers, key=lambda tm: (tm is not current, -last_focused_at(tm)))


def display_path(path: str) -> str:
    home = os.path.expanduser('~')
    if path == home or path.startswith(home.rstrip('/') + '/'):
        return '~' + path[len(home.rstrip('/')) :]
    return path


def command_line_of(w: 'Window') -> str:
    return shlex.join(w.child.foreground_cmdline)


def pane_rect(g: 'WindowGeometry', left: int, top: int, width: int, height: int) -> tuple[float, float, float, float]:
    "The area of a window, including its padding, as fractions of the specified area"

    def f(x: int, origin: int, size: int) -> float:
        return max(0.0, min((x - origin) / max(1, size), 1.0))

    return (
        f(g.left - g.spaces.left, left, width),
        f(g.top - g.spaces.top, top, height),
        f(g.right + g.spaces.right, left, width),
        f(g.bottom + g.spaces.bottom, top, height),
    )


def panes_of(tab: 'Tab') -> list[Pane]:
    central, tab_bar, vw, vh = viewport_for_window(tab.os_window_id)[:4]
    # The area rendered by Tab.capture()
    area = (central.left, central.top, central.right - central.left, central.bottom - central.top) if tab_bar.bottom > tab_bar.top else (0, 0, vw, vh)
    ans: list[Pane] = []
    for g in tab.windows.iter_visible_groups():
        if (w := tab.windows.window_for_id(g.active_window_id)) is not None and not w.is_modal_popup:
            ans.append({'id': w.id, 'title': w.title, 'rect': pane_rect(w.geometry, *area)})
    ans.reverse()
    return ans


def item_for_tab(tab: 'Tab') -> Item:
    windows = list(selectable_windows(tab))
    cwd = display_path(tab.get_cwd_of_active_window() or '')
    num = f'{len(windows)} windows' if len(windows) > 1 else ''
    search = [cwd]
    for w in windows:
        search += [w.title, command_line_of(w), display_path(w.get_cwd_of_child() or '')]
    title_window = tab.title_window
    return {
        'id': tab.id,
        'title': tab.effective_title,
        'subtitle': ' · '.join(filter(None, (num, cwd))),
        'details': list(filter(None, (num, cwd, '' if title_window is None else command_line_of(title_window)))),
        'search': list(dict.fromkeys(filter(None, search))),
        'image_id': 0, 'width': 0, 'height': 0,
        'panes': panes_of(tab) if len(windows) > 1 else [],
    }  # fmt: skip


def item_for_window(w: 'Window') -> Item:
    cwd = display_path(w.get_cwd_of_child() or '')
    tab = w.tabref()
    tab_title = '' if tab is None or tab.effective_title == w.title else tab.effective_title
    details = list(filter(None, (tab_title and f'Tab: {tab_title}', cwd, command_line_of(w))))
    return {
        'id': w.id,
        'title': w.title,
        'subtitle': cwd,
        'details': details,
        'search': list(filter(None, (tab_title, cwd, command_line_of(w)))),
        'image_id': 0, 'width': 0, 'height': 0,
        'panes': [],
    }  # fmt: skip


def capture(kind: Kind, obj_id: int, tab: 'Tab', max_width: int, max_height: int) -> Thumbnail | None:
    ans = tab.capture(window_id=obj_id if kind == 'window' else 0, max_width=max_width, max_height=max_height)
    return None if ans is None else Thumbnail(*ans)


def collect_chooser_data(boss: 'Boss', kind: Kind, max_capture_time: float = MAX_CAPTURE_TIME) -> tuple[ChooserData, dict[int, Thumbnail]]:
    """
    The data shown by the kitten and the thumbnails, by image id. Must be called
    before the window of the kitten is created, as it would be in the thumbnails.
    The current tab or window is not included, as there is no point switching to it.
    """
    current = boss.active_tab_manager
    current_tab = None if current is None else current.active_tab
    current_window = None if current is None else current.active_window
    items: list[Item] = []
    tabs: list['Tab'] = []
    sections: list[Section] = []
    with cached_process_data():
        for tm in os_windows_by_recent_use(boss, current):
            before = len(items)
            if kind == 'tab':
                for tab in tabs_by_recent_use(tm):
                    if tab is current_tab:
                        continue
                    items.append(item_for_tab(tab))
                    tabs.append(tab)
            else:
                for w in windows_by_recent_use(tm):
                    if w is not current_window and (t := w.tabref()) is not None:
                        items.append(item_for_window(w))
                        tabs.append(t)
            if count := len(items) - before:
                at = tm.active_tab
                sections.append({'title': 'This OS window' if tm is current else f'OS window: {at.effective_title if at else ""}', 'count': count})
    return (
        {'kind': kind, 'items': items, 'sections': sections},
        capture_thumbnails(kind, items, tabs, max_capture_time),
    )


def capture_thumbnails(kind: Kind, items: Sequence[Item], tabs: Sequence['Tab'], max_capture_time: float) -> dict[int, Thumbnail]:
    ans: dict[int, Thumbnail] = {}
    # An estimate of how many thumbnails the kitten shows in a row
    num_columns = min(4, max(1, ceil(sqrt(len(items)))))
    deadline = monotonic() + max_capture_time
    for item, tab in zip(items, tabs):
        if monotonic() > deadline:
            break
        vw, vh, cell_width = viewport_for_window(tab.os_window_id)[2:5]
        # In narrow OS windows there are fewer in a row
        max_width = min(vw, max(vw // num_columns, MIN_THUMBNAIL_CELLS * cell_width))
        if (t := capture(kind, item['id'], tab, max(1, max_width), max(1, max_width * vh // max(1, vw)))) is not None:
            image_id = len(ans) + 1
            ans[image_id] = t
            item['image_id'], item['width'], item['height'] = image_id, t.width, t.height
    return ans
