#!/usr/bin/env python
# License: GPLv3 Copyright: 2020, Kovid Goyal <kovid at kovidgoyal.net>

from collections.abc import Callable
from typing import Any, NamedTuple

from .constants import is_macos, is_wayland
from .fast_data_types import get_options, glfw_get_monitor_geometry, glfw_get_monitor_workarea
from .options.types import Options
from .types import FloatEdges
from .typing_compat import EdgeLiteral
from .utils import log_error


class WindowSize(NamedTuple):
    size: int
    unit: str


class WindowSizes(NamedTuple):
    width: WindowSize
    height: WindowSize


class WindowSizeData(NamedTuple):
    initial_window_sizes: WindowSizes
    remember_window_size: bool
    single_window_margin_width: FloatEdges
    window_margin_width: FloatEdges
    single_window_padding_width: FloatEdges
    window_padding_width: FloatEdges
    draw_window_borders_for_single_window: bool = False
    window_border_width: tuple[float, str] = (0, 'px')


def sanitize_window_size(x: Any) -> int:
    ans = int(x)
    return max(20, min(ans, 50000))


def edge_spacing(which: EdgeLiteral, opts: WindowSizeData | Options | None = None) -> float:
    if opts is None:
        opts = get_options()
    margin: float = getattr(opts.single_window_margin_width, which)
    if margin < 0:
        margin = getattr(opts.window_margin_width, which)

    padding: float = getattr(opts.single_window_padding_width, which)
    if padding < 0:
        padding = getattr(opts.window_padding_width, which)
    return float(padding + margin)


def is_in_work_area(x: int, y: int, work_areas: tuple[tuple[int, ...], ...]) -> bool:
    return any(left <= x < left + width and top <= y < top + height for left, top, width, height in work_areas)


def remembered_window_position(opts: Options, cached_values: dict[str, Any]) -> tuple[int, int] | tuple[None, None]:
    "The position of the last closed OS window, if it is to be used and is still usable with the current monitors"
    if opts.remember_window_position and not is_wayland():
        try:
            geometry = tuple(tuple(x) for x in cached_values.get('monitor-geometry', ()))
            work_areas = tuple(tuple(x) for x in cached_values.get('monitor-workarea', ()))
            if not geometry and not work_areas:
                return None, None
            current_work_areas = glfw_get_monitor_workarea()
            # older versions of kitty saved only the work areas
            unchanged = geometry == glfw_get_monitor_geometry() if geometry else work_areas == current_work_areas
            if unchanged:
                x, y = map(int, cached_values['window-pos'])
                # a dock or panel may have since been moved to where the OS window was
                if not is_in_work_area(x, y, work_areas) or is_in_work_area(x, y, current_work_areas):
                    return x, y
        except Exception:
            log_error('Invalid cached window position, ignoring')
    return None, None


def window_state_from_cli(start_as: str) -> str | None:
    "The OS window state asked for with --start-as, None if no particular state was asked for"
    return None if start_as == 'auto' else start_as


def remembered_window_state(opts: Options, cached_values: dict[str, Any], session_has_size: bool) -> str | None:
    "The state, such as maximized or fullscreen, of the last closed OS window, if it is to be used"
    if opts.remember_window_size and not session_has_size:
        return cached_values.get('window-state') or None
    return None


def initial_window_size_func(opts: WindowSizeData, cached_values: dict[str, Any]) -> Callable[[int, int, float, float, float, float], tuple[int, int]]:

    if 'window-size' in cached_values and opts.remember_window_size:
        ws = cached_values['window-size']
        try:
            w, h = map(sanitize_window_size, ws)

            def initial_window_size(*a: Any) -> tuple[int, int]:
                return w, h

            return initial_window_size
        except Exception:
            log_error('Invalid cached window size, ignoring')

    w, w_unit = opts.initial_window_sizes.width
    h, h_unit = opts.initial_window_sizes.height

    def get_window_size(cell_width: int, cell_height: int, dpi_x: float, dpi_y: float, xscale: float, yscale: float) -> tuple[int, int]:
        if not is_macos and not is_wayland():
            # Not sure what the deal with scaling on X11 is
            xscale = yscale = 1

        def effective_margin(which: EdgeLiteral) -> float:
            ans: float = getattr(opts.single_window_margin_width, which)
            if ans < 0:
                ans = getattr(opts.window_margin_width, which)
            return ans

        def effective_padding(which: EdgeLiteral) -> float:
            ans: float = getattr(opts.single_window_padding_width, which)
            if ans < 0:
                ans = getattr(opts.window_padding_width, which)
            return ans

        def border(dpi: float) -> float:
            # The layout reserves space for the border around a single window
            # only when draw_window_borders_for_single_window is set
            if not opts.draw_window_borders_for_single_window:
                return 0
            val, unit = opts.window_border_width
            return 2 * (max(1 if val > 0 else 0, val * dpi / 72) if unit == 'pt' else val)

        if w_unit == 'cells':
            spacing = effective_margin('left') + effective_margin('right')
            spacing += effective_padding('left') + effective_padding('right')
            width = cell_width * w / xscale + (dpi_x / 72) * spacing + border(dpi_x) + 1
        else:
            width = w
        if h_unit == 'cells':
            spacing = effective_margin('top') + effective_margin('bottom')
            spacing += effective_padding('top') + effective_padding('bottom')
            height = cell_height * h / yscale + (dpi_y / 72) * spacing + border(dpi_y) + 1
        else:
            height = h
        return int(width), int(height)

    return get_window_size
