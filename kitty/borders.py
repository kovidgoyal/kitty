#!/usr/bin/env python
# License: GPL v3 Copyright: 2016, Kovid Goyal <kovid at kovidgoyal.net>

from collections.abc import Iterable
from enum import IntFlag
from functools import partial
from typing import NamedTuple

from .fast_data_types import current_focused_os_window_id, get_options, pt_to_px, set_borders_rects
from .types import float_border_styles
from .typing_compat import LayoutType
from .utils import color_as_int
from .window_list import WindowGroup, WindowList, length_in_pixels


class BorderColor(IntFlag):
    # These are indices into the array of colors in the border vertex shader
    default_bg, active, inactive, window_bg, bell, tab_bar_bg, tab_bar_margin_color, tab_bar_left_edge_color, tab_bar_right_edge_color = range(9)


class Border(NamedTuple):
    left: int
    top: int
    right: int
    bottom: int
    # A BorderColor or, for BorderColor.window_bg, the RGB color shifted left by eight bits ORed with it
    color: int
    border_type: int = 0
    horizontal: bool = False
    render: bool = True
    radius: int = 0
    thickness: int = 0
    # The id of the floating window this rect belongs to, zero for all other rects
    owner: int = 0
    # The fields below are used only for the frame of a floating window, see float_rects()
    is_frame: bool = False
    # The index of the style in float_border_styles
    style: int = 0
    # The cell area of the window, which the frame does not draw
    hole_left: int = 0
    hole_top: int = 0
    hole_right: int = 0
    hole_bottom: int = 0
    shadow_blur: int = 0
    shadow_dx: int = 0
    shadow_dy: int = 0
    shadow_color: int = 0
    shadow_opacity: float = 0


def vertical_edge(rects: list[Border], color: BorderColor, width: int, top: int, bottom: int, left: int, border_type: int, render: bool = True) -> None:
    if width > 0:
        rects.append(Border(left, top, left + width, bottom, color, border_type, False, render))


def horizontal_edge(rects: list[Border], color: BorderColor, height: int, left: int, right: int, top: int, border_type: int, render: bool = True) -> None:
    if height > 0:
        rects.append(Border(left, top, right, top + height, color, border_type, True, render))


def add_borders(rects: list[Border], color: BorderColor, wg: WindowGroup, radius: int = 0, render_edges: bool = True) -> None:
    geometry = wg.geometry
    if geometry is None:
        return
    # The compensatory padding (pixels left over after fitting whole cells) is
    # inside the border so that the frames of neighboring windows line up
    c = geometry.compensatory
    pl, pt = wg.effective_padding('left') + c.left, wg.effective_padding('top') + c.top
    pr, pb = wg.effective_padding('right') + c.right, wg.effective_padding('bottom') + c.bottom
    left = geometry.left - pl
    top = geometry.top - pt
    lr = geometry.right
    right = lr + pr
    bt = geometry.bottom
    bottom = bt + pb
    h = partial(horizontal_edge, rects, color)
    v = partial(vertical_edge, rects, color)
    width = wg.effective_border()
    bt = bottom
    lr = right
    left -= width
    top -= width
    right += width
    bottom += width
    pl = pr = pb = pt = width
    # The border type is used to find the window to resize when dragging a border
    wid = wg.active_window_id
    render_edges = render_edges and radius < 1
    h(pt, left, right, top, -wid, render_edges)
    h(pb, left, right, bt, wid, render_edges)
    v(pl, top, bottom, left, -wid, render_edges)
    v(pr, top, bottom, lr, wid, render_edges)
    if radius > 0:
        rects.append(Border(left, top, right, bottom, color, render=False, radius=radius, thickness=width))


def float_rects(wg: WindowGroup, is_active: bool, draw_active_borders: bool, radius: int) -> list[Border]:
    """
    The rects of a floating window: its frame, which draws its shadow, its padding in its
    background color and its border, in one pass, see frame.slang, and the edges of its border,
    which are not drawn, but can be dragged to resize it. Its margin is left transparent, so
    that the windows below it show through. They are drawn just before the window, over the
    windows below it.
    """
    from .layout.base import lgd  # layout.base imports this module

    geometry, spec = wg.geometry, wg.floating
    if geometry is None or spec is None or not wg.windows:
        return []
    os_window_id = wg.windows[0].os_window_id
    color: int
    if wg.needs_attention or any(w.border_flash_on for w in wg.windows):
        # Modal popups flash their border when input to other windows is blocked
        color = BorderColor.bell
    elif is_active and draw_active_borders:
        color = BorderColor.active if spec.border_active_color is None else (spec.border_active_color << 8) | BorderColor.window_bg
    else:
        color = BorderColor.inactive if spec.border_color is None else (spec.border_color << 8) | BorderColor.window_bg
    if spec.border_radius is not None:
        radius = length_in_pixels(spec.border_radius, os_window_id)
    width = wg.effective_border()
    if (edges := wg.frame_edges()) is None:
        return []
    left, top, right, bottom = edges
    rects: list[Border] = []
    # The edges of the border are not drawn, the frame draws the border, but are used to resize
    # the window by dragging its border. Windows without a border get invisible edges, one pixel
    # wide, inside their outer edges, so that they can be resized by dragging too.
    if width > 0:
        add_borders(rects, BorderColor.inactive, wg, render_edges=False)
    else:
        h = partial(horizontal_edge, rects, BorderColor.inactive, 1)
        v = partial(vertical_edge, rects, BorderColor.inactive, 1)
        wid = wg.active_window_id
        h(left, right, top, -wid, False)
        h(left, right, bottom - 1, wid, False)
        v(top, bottom, left, -wid, False)
        v(top, bottom, right - 1, wid, False)
    c = geometry.compensatory
    # The compensatory padding is drawn by the padding shader, to match the neighboring cells
    hole = (geometry.left, geometry.top, geometry.right, geometry.bottom)
    if lgd.fill_padding_with_neighboring_cell:
        hole = (hole[0] - c.left, hole[1] - c.top, hole[2] + c.right, hole[3] + c.bottom)
    shadow_blur = 0 if spec.shadow is None else length_in_pixels(spec.shadow, os_window_id)
    rects.append(
        Border(
            left,
            top,
            right,
            bottom,
            color,
            render=False,
            radius=radius,
            thickness=width,
            is_frame=True,
            style=float_border_styles.index(spec.border_style),
            hole_left=hole[0],
            hole_top=hole[1],
            hole_right=hole[2],
            hole_bottom=hole[3],
            shadow_blur=shadow_blur,
            shadow_dx=spec.shadow_offset[0],
            shadow_dy=spec.shadow_offset[1],
            shadow_color=spec.shadow_color,
            shadow_opacity=spec.shadow_opacity,
        )
    )
    owner = wg.active_window_id
    return [r._replace(owner=owner) for r in rects]


class Borders:
    def __init__(self, os_window_id: int, tab_id: int):
        self.os_window_id = os_window_id
        self.tab_id = tab_id

    def __call__(
        self,
        all_windows: WindowList,
        current_layout: LayoutType,
        tab_bar_rects: Iterable[Border],
        draw_window_borders: bool = True,
    ) -> None:
        opts = get_options()
        draw_active_borders = opts.active_border_color is not None
        rects: list[Border] = []
        for br in current_layout.blank_rects:
            rects.append(Border(*br, BorderColor.default_bg))
        rects.extend(tab_bar_rects)
        bw = 0
        # Floating windows are drawn separately, over the other windows
        groups = tuple(g for g in all_windows.iter_visible_groups() if g.floating is None)
        if groups:
            bw = groups[0].effective_border()
        draw_borders = bw > 0 and draw_window_borders
        active_group = all_windows.active_group

        # Count visible windows
        num_visible_groups = len(groups)

        # When draw_window_borders_for_single_window is set and there's only 1 window,
        # behave like draw_minimal_borders is False (draw full borders around the window)
        if opts.draw_window_borders_for_single_window and num_visible_groups == 1:
            draw_minimal_borders = False
        else:
            draw_minimal_borders = opts.draw_minimal_borders and max(opts.window_margin_width) < 1

        # For single window with the option enabled, check OS window focus state
        # When unfocused, the border should appear inactive
        os_window_focused = True
        if opts.draw_window_borders_for_single_window and num_visible_groups == 1:
            os_window_focused = current_focused_os_window_id() == self.os_window_id

        radius_val, radius_unit = opts.window_border_radius
        radius = pt_to_px(radius_val, self.os_window_id) if radius_unit == 'pt' else round(radius_val)

        if draw_borders and not draw_minimal_borders:
            for i, wg in enumerate(groups):
                window_bg = color_as_int(wg.default_bg)
                window_bg = (window_bg << 8) | BorderColor.window_bg
                # Draw the border rectangles
                if wg is active_group and draw_active_borders and os_window_focused:
                    color = BorderColor.active
                else:
                    color = BorderColor.bell if wg.needs_attention else BorderColor.inactive
                add_borders(rects, color, wg, radius)

        if draw_minimal_borders:
            for border_line in current_layout.get_minimal_borders(all_windows):
                rects.append(Border(*border_line.edges, border_line.color, border_line.window_id, border_line.horizontal))
        # The rects of floating windows come after all other rects, see set_borders_rects()
        for wg in all_windows.iter_float_groups(only_visible=True):
            rects.extend(float_rects(wg, wg is active_group, draw_active_borders, radius))
        set_borders_rects(self.os_window_id, self.tab_id, rects)
