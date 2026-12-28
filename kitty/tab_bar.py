#!/usr/bin/env python
# License: GPL v3 Copyright: 2018, Kovid Goyal <kovid at kovidgoyal.net>

import ast
import math
import os
import re
from collections.abc import Callable, Generator, Sequence
from contextlib import contextmanager
from functools import lru_cache, partial, wraps
from typing import (
    Any,
    Literal,
    NamedTuple,
)

from .borders import Border, BorderColor
from .constants import config_dir, is_macos
from .fast_data_types import (
    BOTTOM_EDGE,
    DECAWM,
    EXTEND_CELL,
    LEFT_EDGE,
    LNM,
    RIGHT_EDGE,
    TOP_EDGE,
    Color,
    Region,
    Screen,
    cell_size_for_window,
    get_boss,
    get_options,
    pt_to_px,
    set_tab_bar_render_data,
    update_tab_bar_edge_colors,
    viewport_for_window,
    wcswidth,
)
from .progress import ProgressState
from .rgb import alpha_blend, color_as_sgr, color_from_int, to_color
from .types import WindowGeometry, run_once
from .typing_compat import EdgeLiteral, PowerlineStyle
from .utils import color_as_int, log_error, sgr_sanitizer_pat, split_into_cells

if is_macos:
    from .fast_data_types import cocoa_is_secure_input_enabled  # type: ignore


class TabBarData(NamedTuple):
    title: str
    is_active: bool = False
    needs_attention: bool = False
    tab_id: int = -1
    os_window_id: int = 0
    num_windows: int = 0
    num_window_groups: int = 0
    layout_name: str = ''
    has_activity_since_last_focus: bool = False
    active_fg: int | None = None
    active_bg: int | None = None
    inactive_fg: int | None = None
    inactive_bg: int | None = None
    num_of_windows_with_progress: int = 0
    total_progress: int = 0
    last_focused_window_with_progress_id: int = 0
    session_name: str = ''
    active_session_name: str = ''
    domain: str = ''


class DrawData(NamedTuple):
    leading_spaces: int
    sep: str
    trailing_spaces: int
    bell_on_tab: str
    alpha: Sequence[float]
    active_fg: Color
    active_bg: Color
    inactive_fg: Color
    inactive_bg: Color
    default_bg: Color
    title_template: str
    active_title_template: str | None
    tab_activity_symbol: str
    powerline_style: PowerlineStyle
    tab_bar_edge: EdgeLiteral
    max_tab_title_length: int
    max_tab_title_lines: int
    wrap_width: int
    os_window_id: int

    def tab_fg(self, tab: TabBarData) -> int:
        if tab.is_active:
            if tab.active_fg is not None:
                return tab.active_fg
            return int(self.active_fg)
        if tab.inactive_fg is not None:
            return tab.inactive_fg
        return int(self.inactive_fg)

    def tab_bg(self, tab: TabBarData) -> int:
        if tab.is_active:
            if tab.active_bg is not None:
                return tab.active_bg
            return int(self.active_bg)
        if tab.inactive_bg is not None:
            return tab.inactive_bg
        return int(self.inactive_bg)


def as_rgb(x: int) -> int:
    return (x << 8) | 2


VERTICAL_EDGES = frozenset({LEFT_EDGE, RIGHT_EDGE})


def is_vertical_edge(edge: int) -> bool:
    return edge in VERTICAL_EDGES


edge_name_map: dict[int, EdgeLiteral] = {
    LEFT_EDGE: 'left',
    TOP_EDGE: 'top',
    RIGHT_EDGE: 'right',
    BOTTOM_EDGE: 'bottom',
}


def normalized_tab_bar_align(align: str) -> Literal['start', 'end', 'center']:
    match align:
        case 'left' | 'start':
            return 'start'
        case 'right' | 'end':
            return 'end'
    return 'center'


@lru_cache
def report_template_failure(template: str, e: str) -> None:
    log_error(f'Invalid tab title template: "{template}" with error: {e}')


@lru_cache
def compile_template(template: str) -> Any:
    try:
        return compile('f"""' + template + '"""', '<template>', 'eval')
    except Exception as e:
        report_template_failure(template, str(e))


class ColorFormatter:
    draw_data: DrawData
    tab_data: TabBarData

    def __init__(self, which: str):
        self.which = which

    def __getattr__(self, name: str) -> str:
        q = name
        if q == 'default':
            ans = '9'
        elif q == 'tab':
            col = color_from_int((self.draw_data.tab_bg if self.which == '4' else self.draw_data.tab_fg)(self.tab_data))
            ans = f'8{color_as_sgr(col)}'
        elif q.startswith('color'):
            ans = f'8:5:{int(q[5:])}'
        else:
            if name.startswith('_'):
                q = f'#{name[1:]}'
            c = to_color(q)
            if c is None:
                raise AttributeError(f'{name} is not a valid color')
            ans = f'8{color_as_sgr(c)}'
        return f'\x1b[{self.which}{ans}m'


class Formatter:
    reset = '\x1b[0m'
    fg = ColorFormatter('3')
    bg = ColorFormatter('4')
    bold = '\x1b[1m'
    nobold = '\x1b[22m'
    italic = '\x1b[3m'
    noitalic = '\x1b[23m'


@run_once
def super_sub_maps() -> tuple[dict[int, int], dict[int, int]]:
    import string

    sup_table = str.maketrans(
        string.ascii_lowercase + string.ascii_uppercase + string.digits + '+-=()', 'ᵃᵇᶜᵈᵉᶠᵍʰⁱʲᵏˡᵐⁿᵒᵖqʳˢᵗᵘᵛʷˣʸᶻᴬᴮᶜᴰᴱᶠᴳᴴᴵᴶᴷᴸᴹᴺᴼᴾQᴿˢᵀᵁⱽᵂˣʸᶻ⁰¹²³⁴⁵⁶⁷⁸⁹⁺⁻⁼⁽⁾'
    )
    sub_table = str.maketrans(
        string.ascii_lowercase + string.ascii_uppercase + string.digits + '+-=()', 'ₐbcdₑfgₕᵢⱼₖₗₘₙₒₚqᵣₛₜᵤᵥwₓyzₐbcdₑfgₕᵢⱼₖₗₘₙₒₚqᵣₛₜᵤᵥwₓyz₀₁₂₃₄₅₆₇₈₉₊₋₌₍₎'
    )
    return sup_table, sub_table


class SupSub:
    def __init__(self, data: dict[str, Any], is_subscript: bool = False):
        self.__data = data
        self.__is_subscript = is_subscript

    def __getattr__(self, name: str) -> str:
        name = str(self.__data.get(name, name))
        table = super_sub_maps()[int(self.__is_subscript)]
        return name.translate(table)


class ExtraData:
    prev_tab: TabBarData | None = None
    next_tab: TabBarData | None = None
    # true if the draw_tab function is called just for layout. In such cases,
    # if drawing is expensive the draw_tab function should avoid drawing and
    # just move the cursor to its final position, as if drawing was performed.
    for_layout: bool = False


def draw_attributed_string(title: str, screen: Screen) -> None:
    if '\x1b' in title:
        for x in sgr_sanitizer_pat(for_splitting=True).split(title):
            if x.startswith('\x1b') and x.endswith('m'):
                screen.apply_sgr(x[2:-1])
            else:
                screen.draw(x)
    else:
        screen.draw(title)


@lru_cache(maxsize=16)
def template_has_field(template: str, field: str) -> bool:
    # Templates are evaluated as f-strings, so parse them the same way.
    # string.Formatter cannot handle expressions containing braces, such as
    # {'{}'.format(title)}
    try:
        tree = ast.parse('f"""' + template + '"""', mode='eval')
    except Exception:
        return False
    return any(isinstance(node, ast.Name) and node.id == field for node in ast.walk(tree))


class TabAccessor:
    def __init__(self, tab_id: int):
        self.tab_id = tab_id

    @property
    def active_wd(self) -> str:
        tab = get_boss().tab_for_id(self.tab_id)
        return (tab.get_cwd_of_active_window() if tab else '') or ''

    @property
    def active_oldest_wd(self) -> str:
        tab = get_boss().tab_for_id(self.tab_id)
        return (tab.get_cwd_of_active_window(oldest=True) if tab else '') or ''

    @property
    def active_exe(self) -> str:
        tab = get_boss().tab_for_id(self.tab_id)
        return os.path.basename((tab.get_exe_of_active_window() if tab else '') or '')

    @property
    def active_oldest_exe(self) -> str:
        tab = get_boss().tab_for_id(self.tab_id)
        return os.path.basename((tab.get_exe_of_active_window(oldest=True) if tab else '') or '')

    @property
    def last_focused_progress_percent(self) -> str:
        tab = get_boss().tab_for_id(self.tab_id)
        if not tab or not tab.last_focused_window_with_progress_id:
            return ''
        w = get_boss().window_id_map.get(tab.last_focused_window_with_progress_id)
        if w is None:
            return ''
        if w.progress.state is ProgressState.error:
            return '  '
        if w.progress.state is ProgressState.unset:
            return ''
        if w.progress.state is ProgressState.indeterminate:
            return '  '
        p = f'{w.progress.percent}% '
        if w.progress.state is ProgressState.paused:
            return f'  {p}'
        return p

    @property
    def progress_percent(self) -> str:
        tab = get_boss().tab_for_id(self.tab_id)
        if not tab or not tab.last_focused_window_with_progress_id:
            return ''
        if tab.num_of_windows_with_progress <= 1:
            return self.last_focused_progress_percent
        p = int(tab.total_progress / tab.num_of_windows_with_progress)
        return f'{p}% '

    @property
    def program_status(self) -> str:
        from .program_status import combined_status_symbol

        tab = get_boss().tab_for_id(self.tab_id)
        return combined_status_symbol(w.program_status for w in tab) if tab else ''

    @property
    def children_mem_usage(self) -> str:
        from kittens.tui.utils import human_size

        tab = get_boss().tab_for_id(self.tab_id)
        if not tab:
            return ''
        ans = 0
        for w in tab:
            if (m := w.child.get_memory_used_by_child()) > 0:
                ans += m

        return human_size(ans, max_num_of_decimals=0)


safe_builtins = {
    'max': max,
    'min': min,
    'str': str,
    'repr': repr,
    'abs': abs,
    'len': len,
    'chr': chr,
    'ord': ord,
    're': re,
    'wcswidth': wcswidth,
}


@lru_cache(maxsize=16)
def template_uses_max_title_length(template: str) -> bool:
    # Conservative, as the length can be used anywhere in an expression, or by
    # a custom draw_title() function
    return 'max_title_length' in template or 'custom' in template


# Laying out the tab bar draws each tab several times, each of which evaluates
# its title template, so cache the titles for the duration of a single update.
# Not across updates, as templates can use state not in TabBarData, such as
# the progress of the windows in the tab.
title_cache: dict[tuple[DrawData, TabBarData, int, int], str] | None = None


@contextmanager
def caching_titles() -> Generator[None, None, None]:
    global title_cache
    title_cache = {}
    try:
        yield
    finally:
        title_cache = None


def apply_title_template(draw_data: DrawData, tab: TabBarData, index: int, max_title_length: int = 0) -> str:
    if title_cache is None:
        return evaluate_title_template(draw_data, tab, index, max_title_length)
    template = draw_data.title_template
    if tab.is_active and draw_data.active_title_template is not None:
        template = draw_data.active_title_template
    key_length = -1  # the title does not depend on the length
    if template_uses_max_title_length(template):
        key_length = max_title_length
        if draw_data.max_tab_title_length > 0:
            key_length = min(key_length, draw_data.max_tab_title_length)
    key = draw_data, tab, index, key_length
    if (title := title_cache.get(key)) is None:
        title = title_cache[key] = evaluate_title_template(draw_data, tab, index, max_title_length)
    return title


def evaluate_title_template(draw_data: DrawData, tab: TabBarData, index: int, max_title_length: int = 0) -> str:
    if tab.tab_id < 0:
        return tab.title  # synthetic tab — render title literally, skip user template
    ta = TabAccessor(tab.tab_id)
    si = ('🔑' if cocoa_is_secure_input_enabled() else '') if is_macos and tab.is_active else ''
    data = {
        'index': index,
        'layout_name': tab.layout_name,
        'num_windows': tab.num_windows,
        'num_window_groups': tab.num_window_groups,
        'title': tab.title,
        'tab': ta,
    }
    if draw_data.max_tab_title_length > 0:
        max_title_length = min(max_title_length, draw_data.max_tab_title_length)
    ColorFormatter.draw_data = draw_data
    ColorFormatter.tab_data = tab
    boss = get_boss()
    eval_locals = {
        'index': index,
        'layout_name': tab.layout_name,
        'session_name': tab.session_name,
        'active_session_name': tab.active_session_name,
        'domain': tab.domain,
        'num_windows': tab.num_windows,
        'num_window_groups': tab.num_window_groups,
        'title': tab.title,
        'tab': ta,
        'tab_id': tab.tab_id,
        'fmt': Formatter,
        'sup': SupSub(data),
        'sub': SupSub(data, True),
        'bell_symbol': draw_data.bell_on_tab if tab.needs_attention else '',
        'secure_input_symbol': si,
        'activity_symbol': draw_data.tab_activity_symbol if tab.has_activity_since_last_focus else '',
        'max_title_length': max_title_length,
        'keyboard_mode': boss.mappings.current_keyboard_mode_name,
    }
    template = draw_data.title_template
    if tab.is_active and draw_data.active_title_template is not None:
        template = draw_data.active_title_template
    prefix = ''
    for default_prefix in ('bell_symbol', 'activity_symbol', 'secure_input_symbol'):
        if eval_locals[default_prefix] and not template_has_field(template, default_prefix):
            prefix += '{' + default_prefix + '}'
    if prefix:
        template = '{fmt.fg.red}' + prefix + '{fmt.fg.tab}' + template
    eval_locals['custom'] = load_custom_draw_title(eval_locals)
    try:
        title: str = eval(compile_template(template), {'__builtins__': safe_builtins}, eval_locals)
    except Exception as e:
        report_template_failure(template, str(e))
        title = tab.title
    return title


def wrap_title(title: str, width: int) -> str:
    """Insert newlines into title so that no line is wider than width cells.

    SGR escapes are zero width, so they never count towards the width and are
    left attached to the text that follows them. Splitting happens on grapheme
    boundaries, as the terminal puts them into cells, so that a wrap can never
    land inside a multi-codepoint grapheme or before a spacing mark.
    """
    if width < 1:
        return title
    lines = []
    for paragraph in title.split('\n'):
        cur, cur_width = '', 0
        for part in sgr_sanitizer_pat(for_splitting=True).split(paragraph):
            if not part:
                continue
            if part.startswith('\x1b'):
                cur += part
                continue
            part_width = max(0, wcswidth(part))
            if cur_width + part_width <= width:
                cur += part
                cur_width += part_width
            else:
                ginfo = tuple((max(0, wcswidth(g)), len(g)) for g in split_into_cells(part))
                n = len(ginfo)
                i = 0
                pos = 0
                while i < n:
                    j, batch_w, batch_len = i, 0, 0
                    while j < n:
                        w, glen = ginfo[j]
                        if cur_width + batch_w and cur_width + batch_w + w > width:
                            break
                        batch_w += w
                        batch_len += glen
                        j += 1
                    if j > i:
                        cur += part[pos : pos + batch_len]
                        cur_width += batch_w
                        pos += batch_len
                        i = j
                    if i < n:
                        lines.append(cur)
                        cur, cur_width = '', 0
        lines.append(cur)
    return '\n'.join(lines)


def truncate_line(line: str, width: int) -> str:
    """Append an ellipsis to line, trimming it so the result fits in width cells.

    Used to mark a title as having had content dropped, so the ellipsis is added
    even when line already fits.
    """
    if width < 1:
        return line
    out, cur_width = '', 0
    for part in sgr_sanitizer_pat(for_splitting=True).split(line):
        if not part:
            continue
        if part.startswith('\x1b'):
            out += part
            continue
        part_width = max(0, wcswidth(part))
        if cur_width + part_width <= width - 1:
            out += part
            cur_width += part_width
        else:
            for grapheme in split_into_cells(part):
                w = max(0, wcswidth(grapheme))
                if cur_width + w > width - 1:
                    return out + '…'
                out += grapheme
                cur_width += w
    return out + '…'


def draw_title(draw_data: DrawData, screen: Screen, tab: TabBarData, index: int, max_title_length: int = 0) -> None:
    title = apply_title_template(draw_data, tab, index, max_title_length)
    if draw_data.max_tab_title_lines > 1 and draw_data.wrap_width:
        title = wrap_title(title, draw_data.wrap_width)
    if '\n' in title:
        # Drop lines that do not fit, so a title cannot bleed into the tab below
        # it. A limit of one also keeps horizontal tab bars on a single row.
        lines = title.split('\n')
        limit = max(1, draw_data.max_tab_title_lines)
        if len(lines) > limit:
            # Mark the truncation, since the caller's ellipsis logic only fires
            # when the final line reaches the full width of the tab.
            del lines[limit:]
            lines[-1] = truncate_line(lines[-1], draw_data.wrap_width or max_title_length)
        title = '\n'.join(lines)
    before_draw = screen.cursor.x
    draw_attributed_string(title, screen)
    if draw_data.max_tab_title_length > 0:
        x_limit = before_draw + draw_data.max_tab_title_length
        if screen.cursor.x > x_limit:
            screen.cursor.x = x_limit - 1
            screen.draw('…')


DrawTabFunc = Callable[[DrawData, Screen, TabBarData, int, int, int, bool, ExtraData], int]


def draw_tab_with_slant(
    draw_data: DrawData, screen: Screen, tab: TabBarData, before: int, max_tab_length: int, index: int, is_last: bool, extra_data: ExtraData
) -> int:
    orig_fg = screen.cursor.fg
    left_sep, right_sep = ('', '') if draw_data.tab_bar_edge in ('top', 'left') else ('', '')
    tab_bg = screen.cursor.bg
    slant_fg = as_rgb(color_as_int(draw_data.default_bg))

    def draw_sep(which: str) -> None:
        screen.cursor.bg = tab_bg
        screen.cursor.fg = slant_fg
        screen.draw(which)
        screen.cursor.bg = tab_bg
        screen.cursor.fg = orig_fg

    max_tab_length += 1
    if max_tab_length <= 1:
        screen.draw('…')
    elif max_tab_length == 2:
        screen.draw('…|')
    elif max_tab_length < 6:
        draw_sep(left_sep)
        screen.draw((' ' if max_tab_length == 5 else '') + '…' + (' ' if max_tab_length >= 4 else ''))
        draw_sep(right_sep)
    else:
        draw_sep(left_sep)
        screen.draw(' ')
        draw_title(draw_data, screen, tab, index, max_tab_length)
        extra = screen.cursor.x - before - max_tab_length
        if extra >= 0:
            screen.cursor.x -= extra + 3
            screen.draw('…')
        elif extra == -1:
            screen.cursor.x -= 2
            screen.draw('…')
        screen.draw(' ')
        draw_sep(right_sep)

    return screen.cursor.x


def draw_tab_with_separator(
    draw_data: DrawData, screen: Screen, tab: TabBarData, before: int, max_tab_length: int, index: int, is_last: bool, extra_data: ExtraData
) -> int:
    if draw_data.leading_spaces:
        screen.draw(' ' * draw_data.leading_spaces)
    draw_title(draw_data, screen, tab, index, max_tab_length)
    trailing_spaces = min(max_tab_length - 1, draw_data.trailing_spaces)
    max_tab_length -= trailing_spaces
    extra = screen.cursor.x - before - max_tab_length
    if extra > 0:
        screen.cursor.x -= extra + 1
        screen.draw('…')
    if trailing_spaces:
        screen.draw(' ' * trailing_spaces)
    end = screen.cursor.x
    screen.cursor.bold = screen.cursor.italic = False
    screen.cursor.fg = 0
    if not is_last:
        screen.cursor.bg = as_rgb(color_as_int(draw_data.inactive_bg))
        screen.draw(draw_data.sep)
    screen.cursor.bg = 0
    return end


def draw_tab_with_fade(
    draw_data: DrawData, screen: Screen, tab: TabBarData, before: int, max_tab_length: int, index: int, is_last: bool, extra_data: ExtraData
) -> int:
    orig_bg = screen.cursor.bg
    first_row = screen.cursor.y
    tab_bg = color_from_int(orig_bg >> 8)
    fade_colors = [as_rgb(color_as_int(alpha_blend(tab_bg, draw_data.default_bg, alpha))) for alpha in draw_data.alpha]
    for bg in fade_colors:
        screen.cursor.bg = bg
        screen.draw(' ')
    screen.cursor.bg = orig_bg
    attrs = screen.cursor.fg, screen.cursor.bold, screen.cursor.italic
    draw_title(draw_data, screen, tab, index, max(0, max_tab_length - 8))
    extra = screen.cursor.x - before - max_tab_length
    if extra > 0:
        # undo any formatting from the title
        screen.cursor.reset_display_attrs()
        screen.cursor.bg = orig_bg
        screen.cursor.fg, screen.cursor.bold, screen.cursor.italic = attrs
        for y in range(first_row, screen.cursor.y + 1) if screen.cursor.y > first_row else ():
            # Clear the lines of the title, it is drawn again from its first line
            screen.cursor.x, screen.cursor.y = 0, y
            screen.draw(' ' * screen.columns)
        screen.cursor.x, screen.cursor.y = before, first_row
        draw_title(draw_data, screen, tab, index, max(0, max_tab_length - 4))
        extra = screen.cursor.x - before - max_tab_length
        if extra > 0:
            screen.cursor.x -= extra + 1
            screen.draw('…')
    if draw_data.tab_bar_edge in ('left', 'right'):
        # For vertical tabs the background is pre-filled, so place trailing
        # fade cells flush with the right edge of the last title line.
        num_fade = len(fade_colors)
        fade_start = screen.columns - num_fade
        text_end = screen.cursor.x
        last_row = screen.cursor.y
        if text_end < max_tab_length:
            fade_to_skip = max(0, text_end - fade_start)
            screen.cursor.x = max(text_end, fade_start)
            screen.cursor.y = last_row
            for bg in list(reversed(fade_colors))[fade_to_skip:]:
                screen.cursor.bg = bg
                screen.draw(' ')
        end = screen.cursor.x
        screen.cursor.bg = as_rgb(color_as_int(draw_data.default_bg))
    else:
        for bg in reversed(fade_colors):
            if extra >= 0:
                break
            extra += 1
            screen.cursor.bg = bg
            screen.draw(' ')
        end = screen.cursor.x
        screen.cursor.bg = as_rgb(color_as_int(draw_data.default_bg))
        screen.draw(' ')
    return end


powerline_symbols: dict[PowerlineStyle, tuple[str, str]] = {'slanted': ('', '╱'), 'round': ('', '')}


def draw_tab_with_powerline(
    draw_data: DrawData, screen: Screen, tab: TabBarData, before: int, max_tab_length: int, index: int, is_last: bool, extra_data: ExtraData
) -> int:
    tab_bg = screen.cursor.bg
    tab_fg = screen.cursor.fg
    default_bg = as_rgb(int(draw_data.default_bg))
    if extra_data.next_tab:
        next_tab_bg = as_rgb(draw_data.tab_bg(extra_data.next_tab))
        needs_soft_separator = next_tab_bg == tab_bg
    else:
        next_tab_bg = default_bg
        needs_soft_separator = False

    separator_symbol, soft_separator_symbol = powerline_symbols.get(draw_data.powerline_style, ('', ''))
    is_vertical = draw_data.tab_bar_edge in ('left', 'right')
    # Vertical tabs draw their separator in a column of its own, so they need
    # room only for the leading space and a single character of the title.
    min_title_length = 1 if is_vertical else 1 + 2
    start_draw = 2
    first_row = screen.cursor.y

    if screen.cursor.x == 0:
        screen.cursor.bg = tab_bg
        screen.draw(' ')
        start_draw = 1

    if is_vertical and draw_data.wrap_width:
        # Keep wrapped lines clear of the last column, which holds the separator.
        draw_data = draw_data._replace(wrap_width=min(draw_data.wrap_width, max(1, screen.columns - 1 - screen.cursor.x)))

    screen.cursor.bg = tab_bg
    if min_title_length >= max_tab_length:
        screen.draw('…')
    else:
        draw_title(draw_data, screen, tab, index, max_tab_length)
        extra = screen.cursor.x + start_draw - before - max_tab_length
        if extra > 0 and extra + 1 < screen.cursor.x:
            screen.cursor.x -= extra + 1
            screen.draw('…')

    if is_vertical:
        # Clear anything left after a truncation ellipsis.
        screen.cursor.bg = tab_bg
        screen.draw(' ' * (screen.columns - 1 - screen.cursor.x))
        # Draw the separator at the right edge of every row the title occupies,
        # so that wrapped titles have a straight edge.
        screen.cursor.fg = tab_bg
        screen.cursor.bg = default_bg
        for y in range(first_row, screen.cursor.y + 1):
            screen.cursor.x = screen.columns - 1
            screen.cursor.y = y
            screen.draw(separator_symbol)
        return screen.cursor.x

    if not needs_soft_separator:
        screen.draw(' ')
        screen.cursor.fg = tab_bg
        screen.cursor.bg = next_tab_bg
        screen.draw(separator_symbol)
    else:
        prev_fg = screen.cursor.fg
        if tab_bg == tab_fg:
            screen.cursor.fg = default_bg
        elif tab_bg != default_bg:
            c1 = draw_data.inactive_bg.contrast(draw_data.default_bg)
            c2 = draw_data.inactive_bg.contrast(draw_data.inactive_fg)
            if c1 < c2:
                screen.cursor.fg = default_bg
        screen.draw(f' {soft_separator_symbol}')
        screen.cursor.fg = prev_fg

    end = screen.cursor.x
    if end < screen.columns:
        screen.draw(' ')
    return end


@run_once
def load_custom_draw_tab_module() -> dict[str, Any]:
    import runpy
    import traceback

    try:
        return runpy.run_path(os.path.join(config_dir, 'tab_bar.py'))
    except FileNotFoundError:
        return {}
    except Exception as e:
        traceback.print_exc()
        log_error(f'Failed to load custom tab_bar.py module with error: {e}')
        return {}


@run_once
def load_custom_draw_tab() -> DrawTabFunc:
    m = load_custom_draw_tab_module()
    func: DrawTabFunc | None = m.get('draw_tab')
    if func is None:
        return draw_tab_with_fade

    @wraps(func)
    def draw_tab(
        draw_data: DrawData, screen: Screen, tab: TabBarData, before: int, max_tab_length: int, index: int, is_last: bool, extra_data: ExtraData
    ) -> int:
        try:
            return func(draw_data, screen, tab, before, max_tab_length, index, is_last, extra_data)
        except Exception as e:
            log_error(f'Custom draw tab function failed with error: {e}')
            return draw_tab_with_fade(draw_data, screen, tab, before, max_tab_length, index, is_last, extra_data)

    return draw_tab


def clear_caches() -> None:
    load_custom_draw_tab.clear_cached()
    load_custom_draw_tab_module.clear_cached()


class CustomDrawTitleFunc:
    def __init__(self, data: dict[str, Any], implementation: Callable[[dict[str, Any]], str] | None = None):
        self._implementation = implementation
        self._data = {} if implementation is None else data.copy()

    def __str__(self) -> str:
        if self._implementation is None:
            return ''
        return str(self._implementation(self._data))

    __repr__ = __str__


def load_custom_draw_title(data: dict[str, Any]) -> CustomDrawTitleFunc:
    m = load_custom_draw_tab_module()
    return CustomDrawTitleFunc(data, m.get('draw_title'))


class CellRange(NamedTuple):
    start: int
    end: int


class TabExtent(NamedTuple):
    tab_id: int
    x: CellRange
    y: CellRange = CellRange(0, 0)

    def shifted(self, x: int = 0, y: int = 0) -> 'TabExtent':
        return TabExtent(
            self.tab_id,
            CellRange(self.x.start + x, self.x.end + x),
            CellRange(self.y.start + y, self.y.end + y),
        )

    def contains(self, x: int, y: int) -> bool:
        return self.x.start <= x <= self.x.end and self.y.start <= y <= self.y.end


class WindowDropTarget(NamedTuple):
    tab_id: int = 0
    # None means an existing tab; zero means append, otherwise insert before this tab.
    before_tab_id: int | None = None


class TabBar:
    def __init__(self, os_window_id: int):
        self.os_window_id = os_window_id
        self.last_laid_out_tabs: Sequence[TabBarData] = ()
        self.num_tabs = 1
        self.data_buffer_size = 0
        self.blank_rects: tuple[Border, ...] = ()
        self.tab_extents: Sequence[TabExtent] = ()
        # Number of blank lines left after each tab in a vertical tab bar
        self.vertical_tab_spacing = 0
        self.window_drop_insert_before: int | None = None
        self.tab_drop_insert_before: int | None = None
        self.laid_out_once = False
        self.left_edge_is_default = True
        self.right_edge_is_default = True
        self._last_viewport: tuple[Region, Region, int, int] | None = None
        # (column, row, in left half of cell) of the start and end of a selection of text being dragged with the mouse
        self.selection: tuple[tuple[int, int, bool], tuple[int, int, bool]] | None = None
        # pixel position of the press that started the selection, until the mouse moves past drag_threshold
        self.selection_press_position: tuple[float, float] | None = None
        self.apply_options()

    def apply_options(self) -> None:
        opts = get_options()
        self.dirty = True
        self.tab_bar_edge = opts.tab_bar_edge
        self.is_vertical = is_vertical_edge(opts.tab_bar_edge)
        # Multi-line titles only make sense for vertical tab bars, where each
        # tab gets its own row(s).
        self.max_tab_title_lines = max(1, opts.tab_title_max_lines) if self.is_vertical else 1
        self.tab_title_wrap = opts.tab_title_wrap if self.is_vertical else 0
        self.margin_width = pt_to_px(opts.tab_bar_margin_width, self.os_window_id)
        self.cell_width, cell_height = cell_size_for_window(self.os_window_id)
        if not hasattr(self, 'screen'):
            self.screen = s = Screen(None, 1, 10, 0, self.cell_width, cell_height)
        else:
            s = self.screen
        s.color_profile.default_fg = opts.inactive_tab_foreground
        s.color_profile.default_bg = opts.tab_bar_background or opts.background
        sep = opts.tab_separator
        self.trailing_spaces = self.leading_spaces = 0
        while sep and sep[0] == ' ':
            sep = sep[1:]
            self.trailing_spaces += 1
        while sep and sep[-1] == ' ':
            self.leading_spaces += 1
            sep = sep[:-1]
        self.sep = sep
        self.active_font_style = opts.active_tab_font_style
        self.inactive_font_style = opts.inactive_tab_font_style

        self.active_bg = as_rgb(color_as_int(opts.active_tab_background))
        self.active_fg = as_rgb(color_as_int(opts.active_tab_foreground))
        self.draw_data = DrawData(
            self.leading_spaces,
            self.sep,
            self.trailing_spaces,
            opts.bell_on_tab,
            opts.tab_fade,
            opts.active_tab_foreground,
            opts.active_tab_background,
            opts.inactive_tab_foreground,
            opts.inactive_tab_background,
            opts.tab_bar_background or opts.background,
            opts.tab_title_template,
            opts.active_tab_title_template,
            opts.tab_activity_symbol,
            opts.tab_powerline_style,
            edge_name_map[opts.tab_bar_edge],
            opts.tab_title_max_length,
            self.max_tab_title_lines,
            0,  # resolved per-layout, since 'yes' means the tab bar's width
            self.os_window_id,
        )
        ts = opts.tab_bar_style
        self.draw_func_is_custom = ts == 'custom'
        if ts == 'separator':
            self.draw_func: DrawTabFunc = draw_tab_with_separator
        elif ts == 'powerline':
            self.draw_func = draw_tab_with_powerline
        elif ts == 'slant':
            self.draw_func = draw_tab_with_slant
        elif ts == 'custom':
            self.draw_func = load_custom_draw_tab()
        else:
            self.draw_func = draw_tab_with_fade
        self.tab_bar_align = normalized_tab_bar_align(opts.tab_bar_align)
        match self.tab_bar_align:
            case 'center':
                self.align: Callable[[], None] = partial(self.align_with_factor, 2)
            case 'end':
                self.align = self.align_with_factor
            case 'start':
                self.align = lambda: None

    def patch_colors(self, spec: dict[str, int | None]) -> None:
        opts = get_options()
        atf = spec.get('active_tab_foreground')
        if isinstance(atf, int):
            self.active_fg = (atf << 8) | 2
            self.draw_data = self.draw_data._replace(active_fg=color_from_int(atf))
        atb = spec.get('active_tab_background')
        if isinstance(atb, int):
            self.active_bg = (atb << 8) | 2
            self.draw_data = self.draw_data._replace(active_bg=color_from_int(atb))
        itb = spec.get('inactive_tab_background')
        if isinstance(itb, int):
            self.draw_data = self.draw_data._replace(inactive_bg=color_from_int(itb))
        if 'tab_bar_background' in spec:
            val = spec['tab_bar_background']
            if val is None:
                val = color_as_int(opts.background)
            self.draw_data = self.draw_data._replace(default_bg=color_from_int(val))
        elif not opts.tab_bar_background:
            self.draw_data = self.draw_data._replace(default_bg=opts.background)
        bg = spec.get('tab_bar_background', False)
        if bg is None:
            bg = color_as_int(opts.background)
        elif bg is False:
            bg = color_as_int(opts.tab_bar_background or opts.background)
        fg = spec.get('inactive_tab_foreground')
        if fg is None:
            fg = color_as_int(opts.inactive_tab_foreground)
        else:
            ifg = color_from_int(fg)
            if ifg is not None:
                self.draw_data = self.draw_data._replace(inactive_fg=ifg)
        self.screen.color_profile.reload_from_opts()
        self.screen.color_profile.default_fg = color_from_int(fg)
        self.screen.color_profile.default_bg = color_from_int(bg)

    @property
    def current_colors(self) -> dict[str, Color]:
        return {
            'active_tab_foreground': self.draw_data.active_fg,
            'inactive_tab_foreground': self.draw_data.inactive_fg,
            'active_tab_background': self.draw_data.active_bg,
            'inactive_tab_background': self.draw_data.inactive_bg,
            'tab_bar_background': self.draw_data.default_bg,
        }

    def update_blank_rects(self, central: Region, tab_bar: Region, vw: int, vh: int) -> None:
        opts = get_options()
        blank_rects: list[Border] = []
        bg = BorderColor.tab_bar_margin_color if opts.tab_bar_margin_color is not None else BorderColor.default_bg
        if opts.tab_bar_margin_height:
            if self.is_vertical:
                if opts.tab_bar_edge == LEFT_EDGE:
                    if opts.tab_bar_margin_height.outer:
                        blank_rects.append(Border(0, 0, tab_bar.left, vh, bg))
                    if opts.tab_bar_margin_height.inner:
                        blank_rects.append(Border(tab_bar.right, 0, central.left, vh, bg))
                else:
                    if opts.tab_bar_margin_height.outer:
                        blank_rects.append(Border(tab_bar.right, 0, vw, vh, bg))
                    if opts.tab_bar_margin_height.inner:
                        blank_rects.append(Border(central.right, 0, tab_bar.left, vh, bg))
            elif opts.tab_bar_edge == BOTTOM_EDGE:
                if opts.tab_bar_margin_height.outer:
                    blank_rects.append(Border(0, tab_bar.bottom, vw, vh, bg))
                if opts.tab_bar_margin_height.inner:
                    blank_rects.append(Border(0, central.bottom, vw, tab_bar.top, bg))
            else:  # top
                if opts.tab_bar_margin_height.outer:
                    blank_rects.append(Border(0, 0, vw, tab_bar.top, bg))
                if opts.tab_bar_margin_height.inner:
                    blank_rects.append(Border(0, tab_bar.bottom, vw, central.top, bg))
        g = self.window_geometry
        # The strips at the ends of the tab bar, perpendicular to its edge, are
        # margins only when tab_bar_margin_width is non-zero. Otherwise they are
        # just the space left over by the cells, so they are drawn to match the
        # neighboring cells, whatever tab_bar_margin_color is.
        use_edge_colors = opts.tab_bar_margin_color is None or self.margin_width == 0
        if self.is_vertical:
            if use_edge_colors:
                top_bg = BorderColor.tab_bar_bg if self.left_edge_is_default else BorderColor.tab_bar_left_edge_color
                bottom_bg = BorderColor.tab_bar_bg if self.right_edge_is_default else BorderColor.tab_bar_right_edge_color
            else:
                top_bg = bottom_bg = bg
            if g.left > tab_bar.left:
                blank_rects.append(Border(tab_bar.left, g.top, g.left, g.bottom, bg))
            if g.right < tab_bar.right:
                blank_rects.append(Border(g.right, g.top, tab_bar.right, g.bottom, bg))
            if g.top > tab_bar.top:
                blank_rects.append(Border(g.left, tab_bar.top, g.right, g.top, top_bg))
            if g.bottom < tab_bar.bottom:
                blank_rects.append(Border(g.left, g.bottom, g.right, tab_bar.bottom, bottom_bg))
        else:
            if use_edge_colors:
                left_bg = BorderColor.tab_bar_bg if self.left_edge_is_default else BorderColor.tab_bar_left_edge_color
                right_bg = BorderColor.tab_bar_bg if self.right_edge_is_default else BorderColor.tab_bar_right_edge_color
            else:
                left_bg = right_bg = bg
            if g.left > tab_bar.left:
                blank_rects.append(Border(tab_bar.left, g.top, g.left, g.bottom, left_bg))
            if g.right < tab_bar.right:
                blank_rects.append(Border(g.right, g.top, tab_bar.right, g.bottom, right_bg))
            if g.top > tab_bar.top:
                blank_rects.append(Border(g.left, tab_bar.top, g.right, g.top, bg))
            if g.bottom < tab_bar.bottom:
                blank_rects.append(Border(g.left, g.bottom, g.right, tab_bar.bottom, bg))
        self.blank_rects = tuple(blank_rects)

    def layout(self) -> None:
        self.cancel_selection()  # its cells mean nothing in another layout
        central, tab_bar, vw, vh, cell_width, cell_height = viewport_for_window(self.os_window_id)
        if self.is_vertical:
            if tab_bar.width < cell_width or tab_bar.height < cell_height:
                return
        elif tab_bar.width < 2:
            return
        self.cell_width = cell_width
        self.cell_height = cell_height
        s = self.screen
        if self.is_vertical:
            available_height = tab_bar.height - 2 * self.margin_width
            nlines = max(1, available_height // cell_height)
            ncols = max(1, tab_bar.width // cell_width)
            s.resize(nlines, ncols)
            s.reset_mode(DECAWM)
            # So that a newline in a tab title returns to the start of the next
            # line rather than staircasing to the right.
            s.set_mode(LNM)
            cell_area_height = nlines * cell_height
            available_height_for_top_margin = max(0, tab_bar.height - self.margin_width - cell_area_height)
            extra_height = max(0, tab_bar.height - 2 * self.margin_width - cell_area_height)
            top_margin = min(self.margin_width + extra_height // 2, available_height_for_top_margin)
            self.window_geometry = g = WindowGeometry(
                tab_bar.left, tab_bar.top + top_margin, tab_bar.right, tab_bar.top + top_margin + cell_area_height, s.columns, s.lines
            )
        else:
            available_width = tab_bar.width - 2 * self.margin_width
            ncells = max(4, available_width // cell_width)
            s.resize(1, ncells)
            s.reset_mode(DECAWM)
            cell_area_width = ncells * cell_width
            available_width_for_left_margin = max(0, tab_bar.width - self.margin_width - cell_area_width)
            extra_width = max(0, tab_bar.width - 2 * self.margin_width - cell_area_width)
            left_margin = min(self.margin_width + extra_width // 2, available_width_for_left_margin)
            self.window_geometry = g = WindowGeometry(left_margin, tab_bar.top, left_margin + cell_area_width, tab_bar.bottom, s.columns, s.lines)
        self.laid_out_once = True
        self._last_viewport = (central, tab_bar, vw, vh)
        self.update_blank_rects(central, tab_bar, vw, vh)
        set_tab_bar_render_data(self.os_window_id, self.screen, *g[:4])

    def _update_edge_defaults(self, is_vertical: bool) -> bool:
        """Call update_tab_bar_edge_colors, update cached is-default flags.
        Returns True when the flags changed and blank_rects need rebuilding."""
        result = update_tab_bar_edge_colors(self.os_window_id, is_vertical)
        if result is None:
            return False
        left_is_default, right_is_default = result
        if left_is_default != self.left_edge_is_default or right_is_default != self.right_edge_is_default:
            self.left_edge_is_default = left_is_default
            self.right_edge_is_default = right_is_default
            if self._last_viewport is not None:
                self.update_blank_rects(*self._last_viewport)
                return True
        return False

    def update(self, data: Sequence[TabBarData]) -> bool:
        if not self.laid_out_once:
            return False
        with caching_titles():
            ans = self.update_vertical(data) if self.is_vertical else self.update_horizontal(data)
        self.apply_selection()  # redrawing erased it
        return ans

    def contains(self, x: float, y: float) -> bool:
        g = self.window_geometry
        return self.laid_out_once and g.left <= x < g.right and g.top <= y < g.bottom

    def cell_at(self, x: float, y: float) -> tuple[int, int, bool]:
        "The cell at the pixel position, clamped to the tab bar, and whether the position is in its left half"
        g = self.window_geometry
        x = min(max(x - g.left, 0), self.screen.columns * self.cell_width - 1)
        y = min(max(y - g.top, 0), self.screen.lines * self.cell_height - 1)
        return int(x // self.cell_width), int(y // self.cell_height), x % self.cell_width < self.cell_width / 2

    def apply_selection(self) -> None:
        if self.selection is not None:
            (x, y, in_left_half_of_cell), end = self.selection
            self.screen.start_selection(x, y, False, EXTEND_CELL, in_left_half_of_cell)
            # not ended: ending a selection makes the selection of the active window the primary selection
            self.screen.update_selection(*end, False)

    def start_selection(self, x: float, y: float) -> None:
        cell = self.cell_at(x, y)
        self.selection = cell, cell
        self.selection_press_position = x, y
        self.apply_selection()

    def update_selection(self, x: float, y: float) -> None:
        if (p := self.selection_press_position) is not None:
            # ignore jitter so that a click, as in a double click to open a new tab, selects nothing
            if math.hypot(x - p[0], y - p[1]) <= get_options().drag_threshold:
                return
            self.selection_press_position = None
        end = self.cell_at(x, y)
        if self.selection is not None and end != self.selection[1]:
            self.selection = self.selection[0], end
            self.screen.update_selection(*end, False)

    def finish_selection(self) -> str:
        "Clear the selection, returning its text"
        text = ''.join(self.screen.text_for_selection(False, get_options().strip_trailing_spaces != 'never'))
        self.cancel_selection()
        return text

    def cancel_selection(self) -> None:
        if self.selection is not None:
            self.selection = self.selection_press_position = None
            self.screen.clear_selection()

    def update_horizontal(self, data: Sequence[TabBarData]) -> bool:
        s = self.screen
        last_tab = data[-1] if data else None
        ed = ExtraData()
        self.last_laid_out_tabs = data

        def draw_tab(i: int, tab: TabBarData, cell_ranges: list[TabExtent], max_tab_length: int) -> None:
            ed.prev_tab = data[i - 1] if i > 0 else None
            ed.next_tab = data[i + 1] if i + 1 < len(data) else None
            s.cursor.bg = as_rgb(self.draw_data.tab_bg(tab))
            s.cursor.fg = as_rgb(self.draw_data.tab_fg(tab))
            s.cursor.bold, s.cursor.italic = self.active_font_style if tab.is_active else self.inactive_font_style
            before = s.cursor.x
            end = self.draw_func(self.draw_data, s, tab, before, max_tab_length, i + 1, tab is last_tab, ed)
            s.cursor.bg = s.cursor.fg = 0
            cell_ranges.append(TabExtent(tab_id=tab.tab_id, x=CellRange(before, end)))
            if not ed.for_layout and tab is not last_tab and s.cursor.x > s.columns - max_tab_lengths[i + 1]:
                # Stop if there is no space for next tab
                s.cursor.x = s.columns - 2
                s.cursor.bg = as_rgb(color_as_int(self.draw_data.default_bg))
                s.cursor.fg = as_rgb(0xFF0000)
                s.draw(' …')
                raise StopIteration()

        unconstrained_tab_length = max(1, s.columns - 2)
        ideal_tab_lengths = [i for i in range(len(data))]
        default_max_tab_length = max(1, (s.columns // max(1, len(data))) - 1)
        max_tab_lengths = [default_max_tab_length for _ in range(len(data))]
        overhangs = [0] * len(data)
        truncated: list[int] = []
        active_idx = 0
        ed.for_layout = True
        for i, t in enumerate(data):
            s.cursor.x = 0
            draw_tab(i, t, [], unconstrained_tab_length)
            ideal_tab_lengths[i] = tl = max(1, s.cursor.x)
            if t.is_active:
                active_idx = i
            if tl < default_max_tab_length:
                max_tab_lengths[i] = tl
            elif tl > default_max_tab_length:
                truncated.append(i)

        def tab_width(i: int) -> int:
            return min(ideal_tab_lengths[i], max_tab_lengths[i] + overhangs[i])

        # The overhang is measured at the default max length, the built-in
        # styles draw the same overhang at any length, but custom ones might
        # not, so leave them a cell of slack per truncated tab
        margin = len(truncated) if self.draw_func_is_custom else 0

        # A truncated tab can be drawn wider than its max length, for example
        # by a separator after the title, so measure by how much. Draw it at a
        # column like the one it will actually start at, as styles may draw
        # differently at column zero. Overhangs only use up free space, so once
        # there is none left, the remaining ones cannot change the layout and
        # measuring them, which means drawing the tab again, can be skipped.
        free = s.columns - margin - sum(min(tl, ml) for tl, ml in zip(ideal_tab_lengths, max_tab_lengths))
        for i in truncated:
            if free <= 0:
                break
            s.cursor.x = start = min(i, 1)
            draw_tab(i, data[i], [], default_max_tab_length)
            overhangs[i] = max(0, s.cursor.x - start - default_max_tab_length)
            free -= min(overhangs[i], ideal_tab_lengths[i] - max_tab_lengths[i])

        def space_left() -> int:
            return s.columns - margin - sum(tab_width(i) for i in range(len(data)))

        extra = space_left()
        if data and extra > 0:
            if ideal_tab_lengths[active_idx] > max_tab_lengths[active_idx]:
                d = min(extra, ideal_tab_lengths[active_idx] - max_tab_lengths[active_idx])
                max_tab_lengths[active_idx] += d
            # Hand out the remaining space evenly, repeating as a tab may need
            # less than its share, leaving more for the others. A tab whose
            # overhang already covers its ideal length stays an over achiever,
            # raising its max length is harmless as it does not change its width.
            while (extra := space_left()) > 0:
                over_achievers = tuple(i for i in range(len(data)) if ideal_tab_lengths[i] > max_tab_lengths[i])
                if not over_achievers:
                    break
                amt, rem = divmod(extra, len(over_achievers))
                for n, i in enumerate(over_achievers):
                    max_tab_lengths[i] = min(ideal_tab_lengths[i], max_tab_lengths[i] + amt + (n < rem))

        s.cursor.x = 0
        s.erase_in_line(2, False)
        cr: list[TabExtent] = []
        ed.for_layout = False
        for i, t in enumerate(data):
            try:
                draw_tab(i, t, cr, max_tab_lengths[i])
            except StopIteration:
                break
        self.tab_extents = cr
        s.erase_in_line(0, False)  # Ensure no long titles bleed after the last tab
        self.align()
        self.draw_drop_insert_marker()
        return self._update_edge_defaults(False)

    def update_vertical(self, data: Sequence[TabBarData]) -> bool:
        s = self.screen
        self.last_laid_out_tabs = data
        self.tab_extents = ()
        self.vertical_tab_spacing = 0
        s.cursor.x = s.cursor.y = 0
        s.erase_in_display(2, False)
        if not data:
            return self._update_edge_defaults(True)
        max_tab_length = max(1, s.columns - 1)
        # Never allow a title to use more lines than remain below it, otherwise
        # drawing it would scroll the tab bar and lose the tabs already drawn.
        max_tab_lines = max(1, min(self.max_tab_title_lines, s.lines))
        # tab_title_wrap of -1 ('yes') means wrap at whatever width the tab bar
        # happens to have, which is only known now that the screen is laid out.
        wrap_width = max_tab_length if self.tab_title_wrap < 0 else min(self.tab_title_wrap, max_tab_length)

        def draw_one(i: int, t: TabBarData, row: int, for_layout: bool, height: int = 0) -> int:
            "Draw tab i at row, returning the number of lines it occupies"
            bg = as_rgb(self.draw_data.tab_bg(t))
            s.cursor.bg = bg
            s.cursor.fg = as_rgb(self.draw_data.tab_fg(t))
            s.cursor.bold, s.cursor.italic = self.active_font_style if t.is_active else self.inactive_font_style
            if height:
                # Fill the tab's full width first and draw the title over it, so
                # that a short line does not leave the rest of the row showing
                # the tab bar background.
                for line in range(row, min(s.lines, row + height)):
                    s.cursor.x = 0
                    s.cursor.y = line
                    s.draw(' ' * s.columns)
            s.cursor.x = 0
            s.cursor.y = row
            ed = ExtraData()
            ed.prev_tab = data[i - 1] if i > 0 else None
            ed.next_tab = data[i + 1] if i + 1 < len(data) else None
            ed.for_layout = for_layout
            dd = self.draw_data._replace(max_tab_title_lines=min(max_tab_lines, s.lines - row), wrap_width=wrap_width)
            self.draw_func(dd, s, t, 0, max_tab_length, i + 1, True, ed)
            return min(max_tab_lines, max(1, s.cursor.y - row + 1))

        # Measure how many lines each title actually needs, so that tabs can be
        # packed without overlapping. Drawing is the only way to measure, since
        # a custom draw_tab function may render anything it likes.
        heights = [draw_one(i, t, 0, True) for i, t in enumerate(data)]
        s.cursor.x = s.cursor.y = 0
        s.erase_in_display(2, False)

        def num_that_fit(budget: int, spacing: int) -> tuple[int, int]:
            n = total = 0
            for h in heights:
                needed = h + (spacing if n else 0)
                if total + needed > budget:
                    break
                total += needed
                n += 1
            return n, total

        # Leave a blank line between tabs while there is room for it, dropping it
        # automatically once the tabs need the space.
        spacing = 1
        rows_to_draw, drawn_lines = num_that_fit(s.lines, spacing)
        if rows_to_draw < len(data):
            spacing = 0
            rows_to_draw, drawn_lines = num_that_fit(s.lines, spacing)
        draw_ellipsis = rows_to_draw < len(data) and s.lines > 1
        if draw_ellipsis:
            # Reserve a line for the ellipsis, unless that leaves no room for
            # even a single tab, in which case prefer showing the tab.
            n, total = num_that_fit(s.lines - 1, spacing)
            if n:
                rows_to_draw, drawn_lines = n, total
            else:
                draw_ellipsis = False
        total_lines = drawn_lines + int(draw_ellipsis)
        if self.tab_bar_align == 'center':
            start_row = max(0, (s.lines - total_lines) // 2)
        elif self.tab_bar_align == 'end':
            start_row = max(0, s.lines - total_lines)
        else:
            start_row = 0
        cr: list[TabExtent] = []
        row = start_row
        for i, t in enumerate(data[:rows_to_draw]):
            if i:
                row += spacing
            draw_one(i, t, row, False, height=heights[i])
            cr.append(TabExtent(tab_id=t.tab_id, x=CellRange(0, s.columns - 1), y=CellRange(row, min(s.lines - 1, row + heights[i] - 1))))
            row += heights[i]
        if draw_ellipsis:
            s.cursor.x = 0
            s.cursor.y = row
            # Do not let attributes left over from drawing the last tab
            # bleed into the erased overflow row.
            s.cursor.reset_display_attrs()
            s.cursor.bg = as_rgb(color_as_int(self.draw_data.default_bg))
            s.cursor.fg = as_rgb(0xFF0000)
            # A custom tab style can draw a separator in the reserved row.
            s.erase_in_line(2, False)
            s.draw('…')
        self.tab_extents = tuple(cr)
        self.vertical_tab_spacing = spacing
        self.draw_drop_insert_marker()
        return self._update_edge_defaults(True)

    def draw_drop_insert_marker(self) -> None:
        before = self.tab_drop_insert_before if self.tab_drop_insert_before is not None else self.window_drop_insert_before
        if before is None:
            return
        extents = tuple(te for te in self.tab_extents if te.tab_id > 0)
        idx = next((i for i, te in enumerate(extents) if te.tab_id == before), len(extents))
        s = self.screen
        s.cursor.fg, s.cursor.bg = self.active_fg, self.active_bg
        s.cursor.bold, s.cursor.italic = False, False
        if self.is_vertical:
            prev_end = extents[idx - 1].y.end if idx else -1
            next_start = extents[idx].y.start if idx < len(extents) else s.lines
            # Prefer a blank line next to the insertion point, so no tab title is hidden
            occupied = {y for te in self.tab_extents for y in range(te.y.start, te.y.end + 1)}
            candidates = range(next_start - 1, prev_end, -1) if idx == 0 else range(prev_end + 1, next_start)
            if (gap := next((y for y in candidates if y not in occupied and 0 <= y < s.lines), None)) is None:
                # Crowded tab bar, mark just the first cell of the tab after the insertion point
                s.cursor.x, s.cursor.y = 0, max(0, min(s.lines - 1, next_start if idx < len(extents) else prev_end + 1))
                s.draw('▶')
            else:
                s.cursor.x, s.cursor.y = 0, gap
                s.draw('━' * s.columns)
        else:
            coordinate = extents[idx].x.start if idx < len(extents) else (extents[-1].x.end + 1 if extents else 0)
            s.cursor.x, s.cursor.y = min(s.columns - 1, coordinate), 0
            s.draw('┃')
        s.cursor.fg = s.cursor.bg = 0

    def align_with_factor(self, factor: int = 1) -> None:
        if not self.tab_extents:
            return
        end = self.tab_extents[-1].x.end
        if end < self.screen.columns - 1:
            shift = (self.screen.columns - end) // factor
            self.screen.cursor.x = 0
            self.screen.insert_characters(shift)
            self.tab_extents = tuple(te.shifted(x=shift) for te in self.tab_extents)

    def destroy(self) -> None:
        self.screen.reset_callbacks()
        del self.screen

    def tab_id_at(self, x: int, y: int) -> int:
        if self.laid_out_once:
            g = self.window_geometry
            if not (g.left <= x < g.right and g.top <= y < g.bottom):
                return 0
            x = (x - g.left) // self.cell_width
            y = (y - g.top) // self.cell_height
            for te in self.tab_extents:
                if te.contains(x, y):
                    return te.tab_id
            if self.is_vertical and self.vertical_tab_spacing:
                # The blank line after a tab belongs to it, so that clicking
                # just below a tab's title still activates the tab.
                for te in self.tab_extents:
                    if te.tab_id > 0 and te.x.start <= x <= te.x.end and te.y.end < y <= te.y.end + self.vertical_tab_spacing:
                        return te.tab_id
        return 0

    def drag_axis_coordinate(self, x: int, y: int) -> int:
        return y if self.is_vertical else x

    def _drop_spans(self, x: int, y: int) -> tuple[float, list[tuple[int, int, int]]]:
        "The pointer position and the non-empty (tab_id, start, end) pixel spans of the tabs along the tab bar axis"
        g = self.window_geometry
        coordinate = y - g.top if self.is_vertical else x - g.left
        cell_size = self.cell_height if self.is_vertical else self.cell_width
        limit = self.screen.lines if self.is_vertical else self.screen.columns
        extents = tuple(te.y if self.is_vertical else te.x for te in self.tab_extents if te.tab_id > 0)
        ids = tuple(te.tab_id for te in self.tab_extents if te.tab_id > 0)
        spans = []
        for i, cells in enumerate(extents):
            start, end = cells.start * cell_size, min(limit, cells.end + 1) * cell_size
            # Some custom renderers include the next tab's first cell in their extent.
            if i + 1 < len(extents):
                end = min(end, extents[i + 1].start * cell_size)
            if end > start:
                spans.append((ids[i], start, end))
        return coordinate, spans

    def tab_insertion_target_at(self, x: int, y: int) -> int:
        "The tab after the nearest insertion boundary, or zero to append."
        if not self.laid_out_once:
            return 0
        coordinate, spans = self._drop_spans(x, y)
        for tab_id, start, end in spans:
            if coordinate < (start + end) / 2:
                return tab_id
        return 0

    def window_drop_target_at(self, x: int, y: int) -> WindowDropTarget:
        """The middle 80% of a tab accepts a window. Its outer 10% and gaps insert a new tab.
        Called only for points inside the tab bar viewport, including its blank margins."""
        if not self.laid_out_once:
            return WindowDropTarget(before_tab_id=0)
        coordinate, spans = self._drop_spans(x, y)
        for i, (tab_id, start, end) in enumerate(spans):
            if coordinate < start + (end - start) * 0.1:
                return WindowDropTarget(before_tab_id=tab_id)
            if coordinate < end - (end - start) * 0.1:
                return WindowDropTarget(tab_id=tab_id)
            if coordinate < end:
                return WindowDropTarget(before_tab_id=spans[i + 1][0] if i + 1 < len(spans) else 0)
        return WindowDropTarget(before_tab_id=0)
