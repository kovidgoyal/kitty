#!/usr/bin/env python
# License: GPLv3 Copyright: 2021, Kovid Goyal <kovid at kovidgoyal.net>

import math
from collections.abc import Callable, Iterable, Iterator, Mapping, Sequence
from enum import Enum
from functools import update_wrapper
from sys import float_info
from typing import TYPE_CHECKING, Any, Literal, NamedTuple, TypedDict, TypeVar, Union, cast

if TYPE_CHECKING:
    from kitty.fast_data_types import SingleKey


class TooManyChildren(ValueError):
    "There is no room for another window, see Boss.ensure_room_for_child()"


class SingleInstanceData(TypedDict):
    cmd: str
    args: Sequence[str]
    cmdline_args_for_open: Sequence[str]
    cwd: str
    session_data: str
    session_arg: str
    session_path: str
    environ: Mapping[str, str]
    notify_on_os_window_death: str | None


class OverlayType(Enum):
    transient = 'transient'
    main = 'main'


class ParsedShortcut(NamedTuple):
    mods: int
    key_name: str


class Edges(NamedTuple):
    left: int = 0
    top: int = 0
    right: int = 0
    bottom: int = 0


class FloatEdges(NamedTuple):
    left: float = 0
    top: float = 0
    right: float = 0
    bottom: float = 0


_float_offset_digits = 3
_float_offset_scale = 10**_float_offset_digits
_max_float_offset_units = int(float_info.max) * _float_offset_scale


def float_offset(x: float) -> float:
    "The offset of a floating window in cells, with the precision kept, enough for an exact position in pixels"
    ans = round(x, _float_offset_digits)
    return int(ans) if ans == int(ans) else ans


def number_as_string(x: float) -> str:
    "A short representation of a number that is parsed back to the same number, as used in specs saved in sessions"
    return repr(int(x)) if x == int(x) else repr(x)


DockEdge = Literal['left', 'top', 'right', 'bottom']
# What a dock is docked to: a window, a tab or an OS window
DockScope = Literal['window', 'tab', 'os-window']
# What a floating window floats over: a window, a tab or an OS window
FloatScope = DockScope
float_scopes: tuple[FloatScope, ...] = ('window', 'tab', 'os-window')
CloseReason = Literal['window', 'os_window', 'quit']


class CloseEvent(TypedDict):
    # The data passed to on_close watchers, see the watchers documentation for the possible values of cause
    reason: CloseReason
    cause: str
    confirmed: bool


dock_edges: tuple[DockEdge, ...] = ('left', 'top', 'right', 'bottom')
opposite_dock_edge: dict[DockEdge, DockEdge] = {'left': 'right', 'right': 'left', 'top': 'bottom', 'bottom': 'top'}


class DockSpec(NamedTuple):
    edge: DockEdge = 'bottom'
    # Either a number of cells or a percentage of the area being docked into
    size: float = 1
    size_is_percent: bool = False
    focusable: bool = True

    @property
    def is_horizontal(self) -> bool:
        "True if the dock is at the top or bottom edge, i.e. it spans the width of its area"
        return self.edge in ('top', 'bottom')

    @property
    def size_as_string(self) -> str:
        return f'{number_as_string(self.size)}%' if self.size_is_percent else str(int(self.size))

    @property
    def as_spec_string(self) -> str:
        "The settings in the syntax of launch --dock-spec, the edge and size are always included"
        ans = [f'edge={self.edge}', f'size={self.size_as_string}']
        if not self.focusable:
            ans.append('focusable=no')
        return ' '.join(ans)

    def as_launch_args(self, scope: DockScope) -> list[str]:
        return [f'--type={scope}-dock', f'--dock-spec={self.as_spec_string}']

    def as_dict(self) -> dict[str, Any]:
        return {'edge': self.edge, 'size': self.size_as_string, 'focusable': self.focusable, 'spec': self.as_spec_string}


def parse_spec_bool(what: str, key: str, val: str) -> bool:
    match val.lower():
        case 'y' | 'yes' | 'true':
            return True
        case 'n' | 'no' | 'false':
            return False
    raise ValueError(f'{val!r} is not a valid value for the {what} setting {key}, must be yes or no')


def iter_spec_settings(what: str, settings: Iterable[str]) -> Iterator[tuple[str, str]]:
    "Yield the (key, value) pairs of space separated settings of the form key=value, with underscores in keys replaced by hyphens"
    for item in (x for setting in settings for x in setting.split()):
        key, sep, val = item.partition('=')
        if not sep:
            raise ValueError(f'{item!r} is not a valid {what} setting, must be of the form key=value')
        yield key.replace('_', '-'), val


def parse_dock_size(size: str) -> tuple[float, bool]:
    raw = size.strip()
    if raw.endswith('%'):
        try:
            percent = float(raw[:-1])
        except ValueError:
            raise ValueError(f'{size!r} is not a valid dock size') from None
        if not 0 < percent <= 100:
            raise ValueError(f'The dock size {size!r} must be a percentage greater than zero and no more than 100')
        return percent, True
    try:
        cells = int(raw)
    except ValueError:
        raise ValueError(f'{size!r} is not a valid dock size, must be a number of cells or a percentage') from None
    if cells < 1:
        raise ValueError(f'The dock size {size!r} must be at least one cell')
    return cells, False


def parse_dock_spec(*settings: str, base: DockSpec = DockSpec()) -> DockSpec:
    """
    Parse the settings of launch --dock-spec. Each string contains settings of
    the form key=value separated by spaces, later settings override earlier ones.
    The settings are applied to base.
    """
    ans = base
    for key, val in iter_spec_settings('dock', settings):
        match key:
            case 'edge':
                if (edge := next((e for e in dock_edges if e == val), None)) is None:
                    raise ValueError(f'{val!r} is not a valid dock edge, must be one of: {", ".join(dock_edges)}')
                ans = ans._replace(edge=edge)
            case 'size':
                size, size_is_percent = parse_dock_size(val)
                ans = ans._replace(size=size, size_is_percent=size_is_percent)
            case 'focusable':
                ans = ans._replace(focusable=parse_spec_bool('dock', key, val))
            case _:
                raise ValueError(f'{key!r} is not a valid dock setting, must be one of: edge, size, focusable')
    return ans


FloatBorderStyle = Literal['solid', 'double', 'dashed', 'dotted', 'none']
# The order defines the numbers used for the styles by the frame shader
float_border_styles: tuple[FloatBorderStyle, ...] = ('solid', 'double', 'dashed', 'dotted', 'none')
# A length and its unit, px or pt
Length = tuple[float, Literal['px', 'pt']]


def parse_length(raw: str, what: str) -> Length:
    "A length in pixels (px) or points (pt), points if no unit is specified"
    unit: Literal['px', 'pt'] = 'pt'
    num = raw.strip()
    if num.endswith('px'):
        unit, num = 'px', num[:-2]
    elif num.endswith('pt'):
        num = num[:-2]
    try:
        val = float(num)
    except ValueError:
        raise ValueError(f'{raw!r} is not a valid {what}, must be a number with an optional px or pt suffix') from None
    if not 0 <= val < 10000:
        raise ValueError(f'{raw!r} is not a valid {what}, must be at least zero and less than 10000')
    return val, unit


def length_as_string(x: Length) -> str:
    return f'{number_as_string(x[0])}{x[1]}'


def parse_color_setting(raw: str, what: str) -> int:
    from .fast_data_types import Color

    if (c := Color.parse_color(raw)) is None:
        raise ValueError(f'{raw!r} is not a valid color for {what}')
    return int(c) & 0xFFFFFF


def color_setting_as_string(c: int) -> str:
    return f'#{c:06x}'


FloatAnchor = Literal['center', 'top', 'bottom', 'left', 'right', 'top-left', 'top-right', 'bottom-left', 'bottom-right']
float_anchors: tuple[FloatAnchor, ...] = ('center', 'top', 'bottom', 'left', 'right', 'top-left', 'top-right', 'bottom-left', 'bottom-right')


# What happens to a window floating over a tab when the last window in the tab that is not docked or floating goes away
FloatOnLastWindowClose = Literal['close', 'promote']
float_on_last_window_close_actions: tuple[FloatOnLastWindowClose, ...] = ('close', 'promote')


class FloatSpec(NamedTuple):
    "The placement of a floating window within the window, tab or OS window it floats over"

    anchor: FloatAnchor = 'center'
    # Either a number of cells or a percentage of the area being floated over
    width: float = 50
    width_is_percent: bool = True
    height: float = 50
    height_is_percent: bool = True
    # Offsets in cells from the anchored position, positive values move right
    # and down. They can be fractional, as for floating windows moved with the
    # mouse, see float_offset()
    x_offset: float = 0
    y_offset: float = 0
    focusable: bool = True
    opacity: float = 1
    title_bar: bool = False
    # Hidden floating windows are not shown, but their programs keep running
    hidden: bool = False
    border_style: FloatBorderStyle = 'solid'
    # None means use the corresponding option
    border_width: Length | None = None
    border_radius: Length | None = None
    # RGB colors, None means use the corresponding option
    border_color: int | None = None
    border_active_color: int | None = None
    # The blur size of the shadow, None for no shadow
    shadow: Length | None = None
    shadow_color: int = 0
    shadow_opacity: float = 0.4
    # In pixels
    shadow_offset: tuple[int, int] = (0, 0)
    # A modal floating window keeps the focus and gets all the input to its OS
    # window, while its tab is active, until it is closed, see Window.is_modal_popup
    modal: bool = False
    # The step, in cells, by which a floating window that would otherwise be
    # placed exactly over another one is moved, (0, 0) to not move it, see
    # Layout.cascade_float()
    cascade: tuple[float, float] = (0, 0)
    # Only for windows floating over a tab, see WindowList.float_to_promote()
    on_last_window_close: FloatOnLastWindowClose = 'close'

    def check_scope(self, scope: FloatScope) -> None:
        "Raise ValueError if there are settings that cannot be used for windows floating over scope"
        if self.on_last_window_close != 'close' and scope != 'tab':
            raise ValueError(f'on-last-window-close={self.on_last_window_close} can only be used for windows floating over a tab, that is, of type float-tab')

    @property
    def size_as_string(self) -> str:
        def fmt(val: float, is_percent: bool) -> str:
            return f'{number_as_string(val)}%' if is_percent else str(int(val))

        return f'{fmt(self.width, self.width_is_percent)}x{fmt(self.height, self.height_is_percent)}'

    @property
    def offset_as_string(self) -> str:
        return f'{number_as_string(self.x_offset)},{number_as_string(self.y_offset)}'

    @property
    def cascade_as_string(self) -> str:
        return f'{number_as_string(self.cascade[0])},{number_as_string(self.cascade[1])}'

    @property
    def placement(self) -> tuple[FloatAnchor, float, bool, float, bool, float, float, bool, tuple[float, float]]:
        "The settings that determine the size and position of a floating window"
        return self.anchor, self.width, self.width_is_percent, self.height, self.height_is_percent, self.x_offset, self.y_offset, self.title_bar, self.cascade

    @property
    def cascade_step(self) -> tuple[float, float]:
        "The cascade step in cells, signed according to the anchor"
        dx, dy = self.cascade
        return (-dx if 'right' in self.anchor else dx), (-dy if self.anchor.startswith('bottom') else dy)

    def cascaded(self, steps: int) -> 'FloatSpec':
        """
        This spec with its offset moved by the specified number of cascade
        steps. Windows anchored at the right or bottom step away from that edge.
        """
        dx, dy = self.cascade_step

        def move(offset: float, step: float) -> float:
            # Integer arithmetic preserves fractional steps across large offsets.
            units = round(offset * _float_offset_scale) + steps * round(step * _float_offset_scale)
            units = max(-_max_float_offset_units, min(_max_float_offset_units, units))
            whole, fraction = divmod(units, _float_offset_scale)
            return float_offset(units / _float_offset_scale) if fraction else whole

        return self._replace(x_offset=move(self.x_offset, dx), y_offset=move(self.y_offset, dy))

    @property
    def as_spec_string(self) -> str:
        "The settings that differ from the defaults, in the syntax of launch --float-spec"
        d = FloatSpec()
        ans = []
        if self.size_as_string != d.size_as_string:
            ans.append(f'size={self.size_as_string}')
        if self.anchor != d.anchor:
            ans.append(f'anchor={self.anchor}')
        if self.x_offset or self.y_offset:
            ans.append(f'offset={self.offset_as_string}')
        if self.opacity != d.opacity:
            ans.append(f'opacity={number_as_string(self.opacity)}')
        if self.focusable != d.focusable:
            ans.append(f'focusable={"yes" if self.focusable else "no"}')
        if self.title_bar != d.title_bar:
            ans.append(f'title-bar={"yes" if self.title_bar else "no"}')
        if self.hidden != d.hidden:
            ans.append(f'hidden={"yes" if self.hidden else "no"}')
        if self.border_style != d.border_style:
            ans.append(f'border-style={self.border_style}')
        if self.border_width is not None:
            ans.append(f'border-width={length_as_string(self.border_width)}')
        if self.border_radius is not None:
            ans.append(f'border-radius={length_as_string(self.border_radius)}')
        if self.border_color is not None:
            ans.append(f'border-color={color_setting_as_string(self.border_color)}')
        if self.border_active_color is not None:
            ans.append(f'border-active-color={color_setting_as_string(self.border_active_color)}')
        if self.shadow is not None:
            ans.append(f'shadow={length_as_string(self.shadow)}')
        if (self.shadow_color, self.shadow_opacity) != (d.shadow_color, d.shadow_opacity):
            ans.append(f'shadow-color={color_setting_as_string(self.shadow_color)}@{number_as_string(self.shadow_opacity)}')
        if self.shadow_offset != d.shadow_offset:
            ans.append(f'shadow-offset={self.shadow_offset[0]},{self.shadow_offset[1]}')
        if self.modal != d.modal:
            ans.append(f'modal={"yes" if self.modal else "no"}')
        if self.cascade != d.cascade:
            ans.append(f'cascade={self.cascade_as_string}')
        if self.on_last_window_close != d.on_last_window_close:
            ans.append(f'on-last-window-close={self.on_last_window_close}')
        return ' '.join(ans)

    def as_launch_args(self, scope: FloatScope) -> list[str]:
        ans = [f'--type=float-{scope}']
        if spec := self.as_spec_string:
            ans.append(f'--float-spec={spec}')
        return ans

    def as_dict(self) -> dict[str, Any]:
        return {
            'anchor': self.anchor,
            'size': self.size_as_string,
            'offset': self.offset_as_string,
            'focusable': self.focusable,
            'opacity': self.opacity,
            'title_bar': self.title_bar,
            'hidden': self.hidden,
            'border_style': self.border_style,
            'border_width': None if self.border_width is None else length_as_string(self.border_width),
            'border_radius': None if self.border_radius is None else length_as_string(self.border_radius),
            'border_color': None if self.border_color is None else color_setting_as_string(self.border_color),
            'border_active_color': None if self.border_active_color is None else color_setting_as_string(self.border_active_color),
            'shadow': None if self.shadow is None else length_as_string(self.shadow),
            'shadow_color': color_setting_as_string(self.shadow_color),
            'shadow_opacity': self.shadow_opacity,
            'shadow_offset': f'{self.shadow_offset[0]},{self.shadow_offset[1]}',
            'modal': self.modal,
            'cascade': self.cascade_as_string,
            'on_last_window_close': self.on_last_window_close,
            'spec': self.as_spec_string,
        }


def parse_float_size(size: str) -> tuple[float, bool, float, bool]:
    parts = size.lower().split('x')
    if len(parts) != 2:
        raise ValueError(f'{size!r} is not a valid float size, must be of the form WIDTHxHEIGHT, for example: 80x24 or 50%x40%')

    def component(raw: str) -> tuple[float, bool]:
        raw = raw.strip()
        if raw.endswith('%'):
            try:
                percent = float(raw[:-1])
            except ValueError:
                raise ValueError(f'{size!r} is not a valid float size') from None
            if not 0 < percent <= 100:
                raise ValueError(f'The percentages in the float size {size!r} must be greater than zero and no more than 100')
            return percent, True
        try:
            cells = int(raw)
        except ValueError:
            raise ValueError(f'{size!r} is not a valid float size, each of the width and height must be a number of cells or a percentage') from None
        if cells < 1:
            raise ValueError(f'The sizes in the float size {size!r} must be at least one cell')
        return cells, False

    return component(parts[0]) + component(parts[1])


def parse_float_cascade(val: str) -> tuple[float, float]:
    "Parse the cascade setting of launch --float-spec: X,Y in cells, or yes for 2,1 and no for 0,0"
    match val.lower():
        case 'y' | 'yes' | 'true':
            return 2, 1
        case 'n' | 'no' | 'false':
            return 0, 0
    parts = val.split(',')
    if len(parts) != 2:
        raise ValueError(f'{val!r} is not a valid float cascade, must be yes, no or of the form X,Y, for example: 2,1')
    try:
        x, y = float(parts[0]), float(parts[1])
    except ValueError:
        raise ValueError(f'{val!r} is not a valid float cascade, the steps must be numbers of cells') from None
    if not (math.isfinite(x) and math.isfinite(y)):
        raise ValueError(f'{val!r} is not a valid float cascade, the steps must be finite numbers of cells')
    return float_offset(x), float_offset(y)


def parse_float_spec(*settings: str, base: FloatSpec = FloatSpec()) -> FloatSpec:
    """
    Parse the settings of launch --float-spec. Each string contains settings of
    the form key=value separated by spaces, later settings override earlier ones.
    The settings are applied to base.
    """
    ans = base
    for key, val in iter_spec_settings('float', settings):
        match key:
            case 'size':
                w, wp, h, hp = parse_float_size(val)
                ans = ans._replace(width=w, width_is_percent=wp, height=h, height_is_percent=hp)
            case 'anchor':
                if (anchor := next((a for a in float_anchors if a == val), None)) is None:
                    raise ValueError(f'{val!r} is not a valid float anchor, must be one of: {", ".join(float_anchors)}')
                ans = ans._replace(anchor=anchor)
            case 'offset':
                parts = val.split(',')
                if len(parts) != 2:
                    raise ValueError(f'{val!r} is not a valid float offset, must be of the form X,Y, for example: 2,-1')
                try:
                    x_offset, y_offset = float(parts[0]), float(parts[1])
                except ValueError:
                    raise ValueError(f'{val!r} is not a valid float offset, the offsets must be numbers of cells') from None
                if not (math.isfinite(x_offset) and math.isfinite(y_offset)):
                    raise ValueError(f'{val!r} is not a valid float offset, the offsets must be finite numbers of cells')
                ans = ans._replace(x_offset=float_offset(x_offset), y_offset=float_offset(y_offset))
            case 'opacity':
                try:
                    opacity = float(val)
                except ValueError:
                    raise ValueError(f'{val!r} is not a valid float opacity') from None
                if not 0 <= opacity <= 1:
                    raise ValueError(f'The float opacity {val!r} must be between zero and one')
                ans = ans._replace(opacity=opacity)
            case 'focusable':
                ans = ans._replace(focusable=parse_spec_bool('float', key, val))
            case 'title-bar':
                ans = ans._replace(title_bar=parse_spec_bool('float', key, val))
            case 'hidden':
                ans = ans._replace(hidden=parse_spec_bool('float', key, val))
            case 'modal':
                ans = ans._replace(modal=parse_spec_bool('float', key, val))
            case 'border-style':
                if (style := next((x for x in float_border_styles if x == val), None)) is None:
                    raise ValueError(f'{val!r} is not a valid border style, must be one of: {", ".join(float_border_styles)}')
                ans = ans._replace(border_style=style)
            case 'border-width':
                ans = ans._replace(border_width=parse_length(val, 'border width'))
            case 'border-radius':
                ans = ans._replace(border_radius=parse_length(val, 'border radius'))
            case 'border-color':
                ans = ans._replace(border_color=parse_color_setting(val, key))
            case 'border-active-color':
                ans = ans._replace(border_active_color=parse_color_setting(val, key))
            case 'shadow':
                if val.lower() == 'none':
                    ans = ans._replace(shadow=None)
                else:
                    blur = parse_length(val, 'shadow size')
                    ans = ans._replace(shadow=blur if blur[0] > 0 else None)
            case 'shadow-color':
                color, sep, opacity = val.partition('@')
                shadow_opacity = ans.shadow_opacity
                if sep:
                    try:
                        shadow_opacity = float(opacity)
                    except ValueError:
                        raise ValueError(f'{val!r} is not a valid shadow color, the opacity after the @ must be a number') from None
                    if not 0 <= shadow_opacity <= 1:
                        raise ValueError(f'The shadow opacity in {val!r} must be between zero and one')
                ans = ans._replace(shadow_color=parse_color_setting(color, key), shadow_opacity=shadow_opacity)
            case 'shadow-offset':
                parts = val.split(',')
                try:
                    dx, dy = int(parts[0]), int(parts[1])
                    if len(parts) != 2:
                        raise IndexError()
                except (ValueError, IndexError):
                    raise ValueError(f'{val!r} is not a valid shadow offset, must be of the form X,Y, a number of pixels for each') from None
                ans = ans._replace(shadow_offset=(dx, dy))
            case 'cascade':
                ans = ans._replace(cascade=parse_float_cascade(val))
            case 'on-last-window-close':
                if (action := next((x for x in float_on_last_window_close_actions if x == val), None)) is None:
                    raise ValueError(f'{val!r} is not a valid value for on-last-window-close, must be one of: {", ".join(float_on_last_window_close_actions)}')
                ans = ans._replace(on_last_window_close=action)
            case _:
                raise ValueError(
                    f'{key!r} is not a valid float setting, must be one of: size, anchor, offset, opacity, focusable, title-bar, hidden,'
                    ' border-style, border-width, border-radius, border-color, border-active-color, shadow, shadow-color, shadow-offset, modal, cascade,'
                    ' on-last-window-close'
                )
    if ans.modal and not ans.focusable:
        raise ValueError('A modal floating window must be focusable, as it keeps the focus until it is closed')
    if ans.modal and ans.on_last_window_close == 'promote':
        raise ValueError('A modal floating window cannot be promoted to a normal window')
    return ans


class WindowGeometry(NamedTuple):
    left: int
    top: int
    right: int
    bottom: int
    xnum: int
    ynum: int
    spaces: Edges = Edges()
    # The part of spaces that comes from the window size not being an exact
    # multiple of the cell size (as opposed to intentional margin/border/padding
    # decoration). This is the innermost slice of the padding, adjacent to the
    # cells, see layout_dimension().
    compensatory: Edges = Edges()


class SignalInfo(NamedTuple):
    si_signo: int
    si_code: int
    si_pid: int
    si_uid: int
    si_addr: int
    si_status: int
    sival_int: int
    sival_ptr: int


class LayerShellConfig(NamedTuple):
    type: int = 0
    edge: int = 0
    focus_policy: int = 0
    output_name: str = ''
    x_size_in_pixels: int = 0
    y_size_in_pixels: int = 0
    x_size_in_cells: int = 0
    y_size_in_cells: int = 0
    requested_top_margin: int = 0
    requested_left_margin: int = 0
    requested_bottom_margin: int = 0
    requested_right_margin: int = 0
    requested_exclusive_zone: int = -1
    override_exclusive_zone: bool = False
    hide_on_focus_loss: bool = False


def mod_to_names(mods: int, has_kitty_mod: bool = False, kitty_mod: int = 0) -> Iterator[str]:
    if has_kitty_mod:
        mods &= ~kitty_mod
        yield 'kitty_mod'
    for name, val in modmap().items():
        if mods & val:
            yield name


def human_repr_of_single_key(self: 'SingleKey', kitty_mod: int) -> str:
    from .fast_data_types import glfw_get_key_name

    names = []
    names = list(mod_to_names(self.mods, self.defined_with_kitty_mod, kitty_mod))
    if self.key > 0:
        kname = (glfw_get_key_name(0, self.key) if self.is_native else glfw_get_key_name(self.key, 0)) or f'{self.key}'
        kname = {' ': 'space'}.get(kname, kname)
        names.append(kname)
    return '+'.join(names)


class Shortcut(NamedTuple):
    keys: tuple['SingleKey', ...]

    def human_repr(self, kitty_mod: int = 0) -> str:
        return ' > '.join(human_repr_of_single_key(k, kitty_mod) for k in self.keys)


class MouseEvent(NamedTuple):
    button: int = 0
    mods: int = 0
    repeat_count: int = 1
    grabbed: bool = False

    def human_repr(self, kitty_mod: int = 0) -> str:
        from .options.utils import mouse_button_map, mouse_trigger_count_map, mouse_wheel_map

        def mouse_button_num_to_name(num: int) -> str:
            for k, v in mouse_wheel_map.items():
                if v == num:
                    return k
            button_map = {v: k for k, v in mouse_button_map.items()}
            name = f'b{num + 1}'
            return button_map.get(name, name)

        def mouse_trigger_count_to_name(count: int) -> str:
            trigger_count_map = {str(v): k for k, v in mouse_trigger_count_map.items()}
            k = str(count)
            return trigger_count_map.get(k, k)

        names = list(mod_to_names(self.mods)) + [mouse_button_num_to_name(self.button)]
        when = mouse_trigger_count_to_name(self.repeat_count)
        grabbed = 'grabbed' if self.grabbed else 'ungrabbed'
        return ' '.join(('+'.join(names), when, grabbed))


class WindowSystemMouseEvent(NamedTuple):
    in_tab_bar: bool
    window_id: int
    action: int
    modifiers: int
    button: int
    currently_pressed_button: int
    x: float
    y: float


ConvertibleToNumbers = Union[str, bytes, int, float]


class sentinel_type:
    pass


sentinel = sentinel_type()


class AsyncResponse:
    pass


class DataAccepted(AsyncResponse):
    """A part of the data of a streamed command was accepted. There is no response to
    it, only one to the last part."""


class RunOnce[T]:
    def __init__(self, f: Callable[[], T]) -> None:
        self._override: T | sentinel_type = sentinel
        self._cached_result: T | sentinel_type = sentinel
        update_wrapper(self, f)

    if TYPE_CHECKING:

        def __call__(self) -> T:
            return cast(T, 1)
    else:

        def __call__(self) -> T:
            if self._override is not sentinel:
                return self._override
            if self._cached_result is sentinel:
                self._cached_result = self.__wrapped__()
            return self._cached_result

    def clear_cached(self) -> None:
        self._cached_result = sentinel

    def set_override(self, val: T) -> None:
        self._override = val

    def clear_override(self) -> None:
        self._override = sentinel


def run_once[T](f: Callable[[], T]) -> RunOnce[T]:
    return RunOnce(f)


@run_once
def modmap() -> dict[str, int]:
    from .constants import is_macos
    from .fast_data_types import (
        GLFW_MOD_ALT,
        GLFW_MOD_CAPS_LOCK,
        GLFW_MOD_CONTROL,
        GLFW_MOD_HYPER,
        GLFW_MOD_META,
        GLFW_MOD_NUM_LOCK,
        GLFW_MOD_SHIFT,
        GLFW_MOD_SUPER,
    )

    return {
        'ctrl': GLFW_MOD_CONTROL,
        'shift': GLFW_MOD_SHIFT,
        ('opt' if is_macos else 'alt'): GLFW_MOD_ALT,
        ('cmd' if is_macos else 'super'): GLFW_MOD_SUPER,
        'hyper': GLFW_MOD_HYPER,
        'meta': GLFW_MOD_META,
        'caps_lock': GLFW_MOD_CAPS_LOCK,
        'num_lock': GLFW_MOD_NUM_LOCK,
    }


ActionGroup = Literal['cp', 'sc', 'win', 'tab', 'fs', 'mouse', 'mk', 'lay', 'misc', 'debug', 'session', 'domain']


class ActionSpec(NamedTuple):
    group: str
    doc: str


def ac[_T](group: ActionGroup, doc: str) -> Callable[[_T], _T]:
    def w(f: _T) -> _T:
        setattr(f, 'action_spec', ActionSpec(group, doc))
        return f

    return w


WindowMapper = Callable[[int], int | None]
DecoratedFunc = TypeVar('DecoratedFunc', bound=Callable[..., Any])


class NeighborsMap(TypedDict, total=False):
    left: list[int]
    top: list[int]
    right: list[int]
    bottom: list[int]


class WindowResizeDragData(NamedTuple):
    horizontal_id: int | None = None
    width_increases_rightwards: bool = True
    vertical_id: int | None = None
    height_increases_downwards: bool = True
    # The ids are window ids of a docked window, rather than layout specific ids
    is_dock: bool = False
    # Set when moving or resizing a floating window, the ids are its window id.
    # The edges being dragged, zero when moving it, and its position and size
    # in cells, as (x, y, width, height), when the drag started, see Tab.float_box()
    is_float: bool = False
    float_edges: int = 0
    float_start: tuple[float, float, int, int] = (0, 0, 0, 0)


class WindowResizeDrag(NamedTuple):
    is_active: bool = False
    cell_width: int = 0
    cell_height: int = 0
    initial_x: float = 0
    initial_y: float = 0
    last_step_x: float = 0
    last_step_y: float = 0
    # Set once the pointer has moved far enough for a floating window being moved or resized to follow it
    float_move_started: bool = False
    tab_id: int = 0
    data: WindowResizeDragData = WindowResizeDragData()

    def __bool__(self) -> bool:
        return self.is_active
