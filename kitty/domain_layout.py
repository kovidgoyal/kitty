#!/usr/bin/env python
# License: GPLv3 Copyright: 2026, Kovid Goyal <kovid at kovidgoyal.net>

# How the windows of a domain are arranged, stored in its daemon so that they
# can be arranged like that again after detaching from them. There is one JSON
# document per OS window, that has only the windows of that domain.
#
# The daemon can be on a computer that is less trusted than this one, so
# there is nothing in the documents that can cause anything to be run, and they
# are read by copying only what is known and valid from them.

import json
from collections.abc import Callable, Iterable, Mapping, Sequence
from itertools import chain
from math import isfinite
from typing import TYPE_CHECKING, Literal, NamedTuple, NotRequired, TypedDict, TypeVar, cast

from .constants import appname, is_wayland
from .fast_data_types import WINDOW_FULLSCREEN, WINDOW_MAXIMIZED, WINDOW_MINIMIZED, get_os_window_geometry
from .layout.interface import all_layouts
from .types import DockScope, DockSpec, FloatSpec, OverlayType, parse_dock_spec, parse_float_spec
from .utils import log_error, sanitize_control_codes
from .window_list import WindowGroup

if TYPE_CHECKING:
    from .fast_data_types import OSWindowGeometry
    from .layout.splits import SerializedPair
    from .tabs import Tab, TabManager
    from .window import EdgeWidths, Window

# Different versions of kitty can use the same domain. So fields can be added, those that are not known
# are ignored and those that are absent must mean what kitty did before, but their meaning must not change.
# Change this only if that is not possible, as other versions of kitty then do not use the layout at all.
LAYOUT_VERSION = 1
MAX_LAYOUT_SIZE = 1024 * 1024  # must be the same as max_layout_size in protocol.go
MAX_TEXT_LENGTH = 4096
Spec = TypeVar('Spec', DockSpec, FloatSpec)
MAX_LAYOUT_NAME_LENGTH = 200
MAX_SPLITS_DEPTH = 100
MAX_LENGTH = 100000  # for sizes and positions

JSONValue = object
JSONObject = dict[str, JSONValue]
Edges = dict[str, float]
OSWindowState = Literal['normal', 'fullscreen', 'maximized', 'minimized']
edge_names = 'left', 'top', 'right', 'bottom'
os_window_states: tuple[OSWindowState, ...] = ('normal', 'fullscreen', 'maximized', 'minimized')
scopes: tuple[DockScope, ...] = ('window', 'tab', 'os-window')


class WindowLayout(TypedDict):
    id: int  # what the window is called in the state of the layouts
    uid: str
    title: NotRequired[str]  # present only if set by the user
    vars: NotRequired[dict[str, str]]
    padding: NotRequired[Edges]
    margin: NotRequired[Edges]
    is_main_overlay: NotRequired[bool]


class GroupLayout(TypedDict):
    windows: list[WindowLayout]  # the first is the base window, the rest are overlays
    # At most one of these is present
    dock: NotRequired[str]
    float: NotRequired[str]
    # What it is docked to or floats over. For a window that is the last group that has neither.
    scope: NotRequired[DockScope]


class TabLayout(TypedDict):
    name: str
    layout: str
    enabled_layouts: list[str]
    layout_state: JSONObject  # as in session files, empty if unknown
    groups: list[GroupLayout]
    active_window: int  # the id of a window, zero if unknown


class Geometry(TypedDict):
    width: int
    height: int
    state: OSWindowState
    # absent if the position is not known
    x: NotRequired[int]
    y: NotRequired[int]


class OSWindowLayout(TypedDict):
    version: int
    wm_class: str
    wm_name: str
    geometry: NotRequired[Geometry]
    tabs: list[TabLayout]
    active_tab: int  # index into tabs
    # Docked to and floating over the OS window
    groups: list[GroupLayout]


def all_groups(doc: OSWindowLayout) -> Iterable[GroupLayout]:
    for tab in doc['tabs']:
        yield from tab['groups']
    yield from doc['groups']


def uids_in(doc: OSWindowLayout) -> list[str]:
    return [w['uid'] for g in all_groups(doc) for w in g['windows']]


# Writing {{{
def edges_as_dict(e: 'EdgeWidths') -> Edges:
    return {k: v for k, v in e.serialize().items() if v is not None}


def window_layout(w: 'Window', uid: str, is_overlay: bool) -> WindowLayout:
    ans: WindowLayout = {'id': w.id, 'uid': uid}
    if w.override_title:
        ans['title'] = w.override_title
    if w.user_vars:
        ans['vars'] = dict(w.user_vars)
    if padding := edges_as_dict(w.padding):
        ans['padding'] = padding
    if margin := edges_as_dict(w.margin):
        ans['margin'] = margin
    if is_overlay and w.overlay_type is OverlayType.main:
        ans['is_main_overlay'] = True
    return ans


UidOf = Callable[['Window'], str]


def group_layout(g: WindowGroup, scope: DockScope | None, uid_of: UidOf) -> GroupLayout | None:
    windows: list[WindowLayout] = []
    for w in g:
        if uid := uid_of(w):
            windows.append(window_layout(w, uid, bool(windows)))
    if not windows:
        return None
    ans: GroupLayout = {'windows': windows}
    if scope is not None:
        if g.dock is not None:
            ans['dock'] = g.dock.as_spec_string
        elif g.floating is not None:
            ans['float'] = g.floating.as_spec_string
        ans['scope'] = scope
    return ans


def tab_layout(tab: 'Tab', uid_of: UidOf) -> TabLayout | None:
    groups: list[GroupLayout] = []
    top_windows: dict[int, int] = {}  # by the id of the group
    for g, scope in tab.windows.groups_to_save():
        if (gl := group_layout(g, scope, uid_of)) is None:
            continue
        if scope == 'window' and ((owner := tab.windows.dock_owner(g)) is None or owner.id not in top_windows):
            gl['scope'] = 'tab'  # the window it belongs to is not in the domain
        top_windows[g.id] = gl['windows'][-1]['id']
        groups.append(gl)
    if not groups:
        return None
    # The most recently active of the groups that are in the document
    active_group = tab.windows.active_group
    candidates = chain((() if active_group is None else (active_group.id,)), reversed(tab.windows.active_group_history))
    active_window = next((top_windows[gid] for gid in candidates if gid in top_windows), 0)
    layout = tab._current_layout_name or tab.current_layout.full_name
    enabled_layouts = list(tab.enabled_layouts)
    if layout not in enabled_layouts:
        enabled_layouts.append(layout)
    return {
        'name': tab.name,
        'layout': layout,
        'enabled_layouts': enabled_layouts,
        'layout_state': tab.serialize_layout_state_for_session(),
        'groups': groups,
        'active_window': active_window,
    }


def geometry_of_os_window(g: 'OSWindowGeometry') -> Geometry:
    states: dict[int, OSWindowState] = {WINDOW_FULLSCREEN: 'fullscreen', WINDOW_MAXIMIZED: 'maximized', WINDOW_MINIMIZED: 'minimized'}
    ans: Geometry = {'width': g['width'], 'height': g['height'], 'state': states.get(g['state'], 'normal')}
    if not is_wayland():
        ans['x'], ans['y'] = g['x'], g['y']
    return ans


def os_window_layout(tm: 'TabManager', uid_of: UidOf, geometry: Geometry | None) -> OSWindowLayout | None:
    """The arrangement of the windows for which uid_of() is not empty, None if there are none"""
    from .tabs import index_of_tab_to_focus_in_session

    tabs: list[TabLayout] = []
    active_tab, last_focused_at = -1, []
    for tab in tm:
        if (tl := tab_layout(tab, uid_of)) is not None:
            if tab is tm.active_tab:
                active_tab = len(tabs)
            tabs.append(tl)
            last_focused_at.append(max((w.last_focused_at for w in tab if uid_of(w)), default=0.0))
    groups: list[GroupLayout] = []
    for g in chain(tm.os_window_docks, tm.os_window_floats):
        if (g.floating is None or not g.floating.modal) and (gl := group_layout(g, 'os-window', uid_of)) is not None:
            groups.append(gl)
    if not tabs and not groups:
        return None
    ans: OSWindowLayout = {
        'version': LAYOUT_VERSION,
        'wm_class': tm.wm_class or appname,
        'wm_name': tm.wm_name or appname,
        'tabs': tabs,
        'active_tab': index_of_tab_to_focus_in_session(active_tab, last_focused_at),
        'groups': groups,
    }
    if geometry is not None:
        ans['geometry'] = geometry
    return ans


def current_geometry(os_window_id: int) -> Geometry | None:
    g = get_os_window_geometry(os_window_id)
    return None if g is None else geometry_of_os_window(g)


# }}}


# Reading {{{
# These raise ValueError for invalid values


def as_object(x: JSONValue) -> Mapping[str, JSONValue]:
    if not isinstance(x, dict):
        raise ValueError(f'expected an object, not {type(x).__name__}')
    return cast(dict[str, JSONValue], x)


def as_list(x: JSONValue) -> list[JSONValue]:
    if not isinstance(x, list):
        raise ValueError(f'expected a list, not {type(x).__name__}')
    return cast(list[JSONValue], x)


def as_int(x: JSONValue, minimum: int = 0, maximum: int = 2**63) -> int:
    if not isinstance(x, int) or isinstance(x, bool) or not minimum <= x <= maximum:
        raise ValueError('expected an integer that is not too small or large')
    return x


def as_number(x: JSONValue, minimum: float, maximum: float) -> float:
    if not isinstance(x, (int, float)) or isinstance(x, bool) or not isfinite(x) or not minimum <= x <= maximum:
        raise ValueError('expected a number that is not too small or large')
    return x


def as_bool(x: JSONValue) -> bool:
    if not isinstance(x, bool):
        raise ValueError('expected a boolean')
    return x


def as_text(x: JSONValue) -> str:
    if not isinstance(x, str):
        raise ValueError('expected a string')
    x = x[:MAX_TEXT_LENGTH].encode('utf-8', 'replace').decode('utf-8')  # there can be lone surrogates
    return sanitize_control_codes(x).replace('\n', ' ')


def as_layout_name(x: JSONValue) -> str:
    if not isinstance(x, str) or len(x) > MAX_LAYOUT_NAME_LENGTH or not x.isprintable() or x.partition(':')[0] not in all_layouts:
        raise ValueError('expected the name of a layout')
    return x


def read_biases_by_index(x: JSONValue) -> dict[str, float]:
    return {str(as_int(int(k), 0, MAX_LENGTH)): as_number(v, -1, 1) for k, v in as_object(x).items()}


def read_pair(x: JSONValue, seen: set[int], depth: int = 0) -> 'SerializedPair':
    if depth > MAX_SPLITS_DEPTH:
        raise ValueError('too many nested splits')
    raw = as_object(x)
    ans: SerializedPair = {}
    if 'horizontal' in raw:
        ans['horizontal'] = as_bool(raw['horizontal'])
    if 'bias' in raw:
        ans['bias'] = as_number(raw['bias'], 0, 1)

    def child(x: JSONValue) -> 'int | SerializedPair':
        if isinstance(x, dict):
            return read_pair(x, seen, depth + 1)
        gid = as_int(x)
        if gid in seen:
            raise ValueError('a window is present in more than one split')
        seen.add(gid)
        return gid

    if raw.get('one') is not None:
        ans['one'] = child(raw['one'])
    if raw.get('two') is not None:
        ans['two'] = child(raw['two'])
    return ans


def read_maximized(x: JSONValue) -> JSONObject:
    raw = as_object(x)
    biases: list[JSONObject] = []
    for item in map(as_object, as_list(raw['saved_biases'])):
        path = as_list(item['path'])
        if len(path) > MAX_SPLITS_DEPTH or any(p not in ('one', 'two') for p in path):
            raise ValueError('not a path to a split')
        biases.append({'path': path, 'bias': as_number(item['bias'], 0, 1)})
    return {'window_id': as_int(raw['window_id']), 'is_horizontal': as_bool(raw['is_horizontal']), 'saved_biases': biases}


def read_state_of_layout(name: str, x: JSONValue) -> JSONObject:
    """The part of the state of a layout that is not about other layouts"""
    cls = all_layouts[name.partition(':')[0]]
    raw = as_object(x)
    if raw['class'] != cls.__name__:
        raise ValueError(f'expected the state of the layout {name}')
    windows = as_object(raw['all_windows'])
    opts = {k: str(v)[:MAX_LAYOUT_NAME_LENGTH] for k, v in as_object(raw['opts']).items() if isinstance(v, (str, int))}
    ans: JSONObject = {
        'class': cls.__name__,
        'opts': type(cls.layout_opts)(opts).serialized(),
        'all_windows': {
            'active_group_idx': as_int(windows['active_group_idx'], -1),
            'active_group_history': [as_int(i) for i in as_list(windows['active_group_history'])],
            'window_groups': [
                {'id': as_int(g['id']), 'window_ids': [as_int(i) for i in as_list(g['window_ids'])]} for g in map(as_object, as_list(windows['window_groups']))
            ],
        },
    }
    match cls.name:
        case 'tall' | 'fat':
            ans['main_bias'] = [as_number(b, 0.0001, 1) for b in as_list(raw['main_bias'])]
            ans['biased_map'] = read_biases_by_index(raw['biased_map'])
        case 'vertical' | 'horizontal':
            ans['biased_map'] = read_biases_by_index(raw['biased_map'])
        case 'grid':
            ans['biased_cols'] = read_biases_by_index(raw['biased_cols'])
            ans['biased_rows'] = read_biases_by_index(raw['biased_rows'])
        case 'splits':
            ans['pairs'] = read_pair(raw['pairs'], set())
            if 'maximized' in raw:
                ans['maximized'] = [read_maximized(m) for m in as_list(raw['maximized'])]
        case 'stack':
            pass
        case _:
            raise ValueError(f'the state of the layout {name} is not supported')
    return ans


def read_layout_state(name: str, x: JSONValue) -> JSONObject:
    raw = as_object(x)
    if not raw:
        return {}
    ans = read_state_of_layout(name, raw)
    if 'other_layouts' in raw:
        ans['other_layouts'] = {as_layout_name(k): read_state_of_layout(k, v) for k, v in as_object(raw['other_layouts']).items()}
    if 'last_used_layout' in raw:
        ans['last_used_layout'] = as_layout_name(raw['last_used_layout'])
    return ans


def read_edges(x: JSONValue) -> Edges:
    raw = as_object(x)
    return {k: as_number(raw[k], 0, MAX_LENGTH) for k in edge_names if k in raw}


def read_window(x: JSONValue) -> WindowLayout:
    raw = as_object(x)
    uid = raw['uid']
    if not isinstance(uid, str) or not uid:
        raise ValueError('expected the uid of a window')
    ans: WindowLayout = {'id': as_int(raw['id'], 1), 'uid': uid}
    if 'title' in raw:
        ans['title'] = as_text(raw['title'])
    if 'vars' in raw:
        ans['vars'] = {as_text(k): as_text(v) for k, v in as_object(raw['vars']).items()}
    if 'padding' in raw:
        ans['padding'] = read_edges(raw['padding'])
    if 'margin' in raw:
        ans['margin'] = read_edges(raw['margin'])
    if 'is_main_overlay' in raw:
        ans['is_main_overlay'] = as_bool(raw['is_main_overlay'])
    return ans


def read_spec(what: str, x: JSONValue, spec: Spec, apply: Callable[[str, Spec], Spec]) -> Spec:
    """
    The daemon does not interpret layouts, so this can be from a newer kitty.
    Settings, or values of them, that this version does not know are ignored, as
    the window is still usable without them.
    """
    ignored: list[str] = []
    for setting in as_text(x).split():
        try:
            spec = apply(setting, spec)
        except ValueError:
            ignored.append(setting)
    if ignored:
        log_error(f'Ignoring unknown settings of a {what} window received from the daemon of a domain: {" ".join(ignored)!r}')
    return spec


def read_dock_spec(x: JSONValue) -> DockSpec:
    return read_spec('docked', x, DockSpec(), lambda setting, base: parse_dock_spec(setting, base=base))


def read_float_spec(x: JSONValue) -> FloatSpec:
    # a modal window would prevent the rest from being used
    return read_spec('floating', x, FloatSpec(), lambda setting, base: parse_float_spec(setting, base=base))._replace(modal=False)


def read_group(x: JSONValue) -> GroupLayout:
    raw = as_object(x)
    ans: GroupLayout = {'windows': [read_window(w) for w in as_list(raw['windows'])]}
    if 'dock' in raw:
        ans['dock'] = read_dock_spec(raw['dock']).as_spec_string
    elif 'float' in raw:
        ans['float'] = read_float_spec(raw['float']).as_spec_string
    else:
        return ans
    if (scope := next((s for s in scopes if s == raw['scope']), None)) is None:
        raise ValueError('expected what the window is attached to')
    ans['scope'] = scope
    return ans


def read_tab(x: JSONValue) -> TabLayout:
    raw = as_object(x)
    layout = as_layout_name(raw['layout'])
    try:
        layout_state = read_layout_state(layout, raw['layout_state'])
    except (ValueError, KeyError, OverflowError) as err:
        log_error(f'Ignoring the invalid state of the layout {layout} received from the daemon of a domain: {err!r}')
        layout_state = {}
    return {
        'name': as_text(raw['name']),
        'layout': layout,
        'enabled_layouts': [as_layout_name(n) for n in as_list(raw['enabled_layouts'])] or [layout],
        'layout_state': layout_state,
        'groups': [read_group(g) for g in as_list(raw['groups'])],
        'active_window': as_int(raw['active_window']),
    }


def read_geometry(x: JSONValue) -> Geometry:
    raw = as_object(x)
    if (state := next((s for s in os_window_states if s == raw['state']), None)) is None:
        raise ValueError('expected the state of an OS window')
    ans: Geometry = {'width': as_int(raw['width'], 1, MAX_LENGTH), 'height': as_int(raw['height'], 1, MAX_LENGTH), 'state': state}
    if 'x' in raw and 'y' in raw:
        ans['x'], ans['y'] = as_int(raw['x'], -MAX_LENGTH, MAX_LENGTH), as_int(raw['y'], -MAX_LENGTH, MAX_LENGTH)
    return ans


def read_os_window_layout(data: str) -> OSWindowLayout | None:
    """Returns None if the document cannot be used. Nothing in the return value needs to be checked further."""
    try:
        if len(data) > MAX_LAYOUT_SIZE:
            raise ValueError('it is too large')
        raw = as_object(json.loads(data))
        if raw['version'] != LAYOUT_VERSION:
            raise ValueError('it was made by an incompatible version of kitty')
        ans: OSWindowLayout = {
            'version': LAYOUT_VERSION,
            'wm_class': as_text(raw['wm_class']),
            'wm_name': as_text(raw['wm_name']),
            'tabs': [read_tab(t) for t in as_list(raw['tabs'])],
            'active_tab': as_int(raw['active_tab']),
            'groups': [read_group(g) for g in as_list(raw['groups'])],
        }
        if 'geometry' in raw:
            ans['geometry'] = read_geometry(raw['geometry'])
        return ans
    except (ValueError, KeyError, OverflowError, RecursionError) as err:
        log_error(f'Ignoring the arrangement of windows received from the daemon of a domain: {err!r}')
        return None


class Arrangement(NamedTuple):
    os_windows: list[OSWindowLayout]
    # The windows that are in none of the documents
    others: list[str]


def make_normal(g: GroupLayout) -> GroupLayout:
    return {'windows': g['windows']}


def arrange_windows(documents: Iterable[str], uids: Sequence[str]) -> Arrangement:
    """How to arrange the windows that exist, each of which is present once in the return value"""
    remaining = dict.fromkeys(uids)

    def existing(groups: Iterable[GroupLayout], ids: set[int], allowed_scopes: Sequence[DockScope]) -> list[GroupLayout]:
        ans: list[GroupLayout] = []
        owner_exists = False
        for g in groups:
            windows = []
            for w in g['windows']:
                if w['uid'] in remaining and w['id'] not in ids:
                    del remaining[w['uid']]
                    ids.add(w['id'])
                    windows.append(w)
            scope = g.get('scope')
            if scope is None:
                owner_exists = bool(windows)
            if not windows:
                continue
            g = g.copy()
            g['windows'] = windows
            if scope is not None and (scope not in allowed_scopes or (scope == 'window' and not owner_exists)):
                g['scope'] = allowed_scopes[-1]
            ans.append(g)
        return ans

    os_windows: list[OSWindowLayout] = []
    for data in documents:
        if (doc := read_os_window_layout(data)) is None:
            continue
        tabs: list[TabLayout] = []
        active_tab = 0
        ids: set[int] = set()
        for i, tab in enumerate(doc['tabs']):
            if groups := existing(tab['groups'], ids, ('window', 'tab')):
                if all('scope' in g for g in groups):
                    # there must be something to dock to
                    groups[0] = make_normal(groups[0])
                if i == doc['active_tab']:
                    active_tab = len(tabs)
                tab['groups'] = groups
                tabs.append(tab)
        os_window_groups = existing(doc['groups'], ids, ('os-window',))
        if os_window_groups and not tabs:
            first = os_window_groups.pop(0)
            tabs.append({'name': '', 'layout': 'tall', 'enabled_layouts': ['tall'], 'layout_state': {}, 'groups': [make_normal(first)], 'active_window': 0})
        if tabs:
            doc['tabs'], doc['active_tab'], doc['groups'] = tabs, active_tab, os_window_groups
            os_windows.append(doc)
    return Arrangement(os_windows, list(remaining))


# }}}
