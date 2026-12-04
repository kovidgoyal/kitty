#!/usr/bin/env python
# License: GPL v3 Copyright: 2026, Kovid Goyal <kovid at kovidgoyal.net>

# The placement and appearance of the floating popups used by kitty for
# confirmations, choices and questions, see Boss.confirm() and friends. The
# sizes mimic the layout done by the ask kitten in kittens/ask/choices.go so
# that the popups fit their contents.

from collections.abc import Iterable, Sequence
from typing import TYPE_CHECKING

from .fast_data_types import get_options, wcswidth
from .options.types import Options
from .options.utils import MapType
from .types import FloatSpec, parse_float_spec
from .typing_compat import EdgeLiteral
from .utils import color_as_int, kitty_ansi_sanitizer_pat, log_error

if TYPE_CHECKING:
    from .window import Window

MIN_WIDTH = 40
MAX_WIDTH = 80
# The ask kitten leaves a column on either side of the message, add a few more
# to give the text some room
HORIZONTAL_SPACE = 6
# The padding, in points, between the border of popups and their text
PADDING = 6.0
POPUP_STYLE = FloatSpec(
    width_is_percent=False,
    height_is_percent=False,
    opacity=0.85,
    border_width=(1, 'pt'),
    border_radius=(8, 'pt'),
    shadow=(24, 'px'),
    shadow_opacity=0.6,
    shadow_offset=(0, 8),
)


# Popups are modal, while one has the focus the only actions that keyboard
# shortcuts and mouse actions can trigger are these, that act on the popup
# itself, and the scroll_* actions. See Window.is_modal_popup. These also
# apply to floating windows launched with modal=yes, which can run arbitrary
# programs, so closing the popup must always be possible.
MODAL_POPUP_ACTIONS = frozenset(
    (
        'copy_to_clipboard',
        'copy_ansi_to_clipboard',
        'copy_or_interrupt',
        'copy_or_noop',
        'copy_and_clear_or_interrupt',
        'copy_to_buffer',
        'paste',
        'paste_from_clipboard',
        'paste_from_selection',
        'paste_from_buffer',
        'paste_selection',
        'paste_selection_or_clipboard',
        'change_font_size',
        'discard_event',
        'no_op',
        # Closes the popup, for kitty's own popups this is the same as cancelling them
        'close_window',
        # These act on the window that has the focus, the popup, as for line editing shortcuts
        'send_text',
        'send_key',
        'clear_selection',
    )
)
# Actions that check for themselves if a modal popup in the active tab allows
# them: closing the OS window and quitting are done when they need no
# confirmation, otherwise they are refused, as a confirmation cannot be shown
# over a modal popup. See Boss.confirm_os_window_close() and Boss.quit()
MODAL_POPUP_SELF_CHECKING_ACTIONS = frozenset(('close_os_window', 'quit'))
# Mouse actions that act on the window they are triggered in, as for selecting text and clicking links
MODAL_POPUP_MOUSE_ACTIONS = frozenset(('mouse_handle_click', 'mouse_selection', 'mouse_click_url', 'mouse_click_url_or_select'))


def is_allowed_in_modal_popup(action_definition: str, map_type: MapType = MapType.MAP, opts: Options | None = None) -> bool:
    "True if all the actions in action_definition can be triggered while a modal popup has the focus"
    try:
        actions = (opts or get_options()).alias_map.resolve_aliases(action_definition, map_type)
    except Exception as e:
        # An action that cannot be parsed is not known to act on the popup only, so it is blocked
        log_error(f'Failed to parse the action: {action_definition} with error: {e}')
        return False

    def allowed(func: str) -> bool:
        if func in MODAL_POPUP_ACTIONS or func in MODAL_POPUP_SELF_CHECKING_ACTIONS or func.startswith('scroll_'):
            return True
        return map_type is MapType.MOUSE_MAP and func in MODAL_POPUP_MOUSE_ACTIONS

    return bool(actions) and all(allowed(a.func) for a in actions)


def strip_formatting(text: str) -> str:
    return kitty_ansi_sanitizer_pat().sub('', text)


def visible_width(text: str) -> int:
    return wcswidth(strip_formatting(text))


def message_lines(message: str) -> list[str]:
    return strip_formatting(message).splitlines()


def rows_for_line(line: str, text_width: int) -> int:
    "The number of rows the ask kitten wraps line into, see truncate_at_space() in kittens/ask/choices.go"
    rows = 1
    while visible_width(line) > text_width:
        p, width = 0, 0
        while p < len(line) and width + (cw := wcswidth(line[p])) <= text_width:
            width += cw
            p += 1
        if p == 0:
            p = 1
        elif (i := line.rfind(' ', 0, p)) > 0 and wcswidth(line[i:p]) < 12:
            p = i + 1
        line = line[p:]
        rows += 1
    return rows


def rows_for_message(lines: Iterable[str], text_width: int) -> int:
    "The number of rows needed to show lines wrapped at text_width"
    return sum(rows_for_line(line, text_width) for line in lines)


def choice_box_widths(choices: Iterable[str]) -> list[int]:
    "The widths of the boxes drawn by the ask kitten for choices of the form letter[;color]:text, including the space after them"
    # A box is the text with a space on either side, its borders and two spaces of separation
    return [visible_width(c.partition(':')[2]) + 6 for c in choices]


def rows_of_boxes(box_widths: Sequence[int], text_width: int) -> int:
    rows, current = 0, 0
    for w in box_widths:
        if current and current + w > text_width:
            rows += 1
            current = 0
        current += w
    return rows + (1 if current else 0)


def styled(spec: FloatSpec, title: str) -> FloatSpec:
    # The color for active borders is typically too loud for popups
    border = color_as_int(get_options().inactive_border_color)
    spec = spec._replace(border_color=border, border_active_color=border)
    # Without a title, the title bar would show the command line of the kitten
    return spec._replace(title_bar=True) if title else spec


def popup_for_choices(message: str, choices: Sequence[str] = (), title: str = '') -> FloatSpec:
    """
    The popup for a yes/no question when choices is empty, otherwise for a
    choice between choices, each of the form letter[;color]:text
    """
    lines = message_lines(message)
    boxes = choice_box_widths(choices or ('y:Yes', 'n:No'))
    width = min(MAX_WIDTH, max(MIN_WIDTH, max(map(wcswidth, lines), default=0) + HORIZONTAL_SPACE, sum(boxes) + HORIZONTAL_SPACE))
    text_width = width - 2
    num_message_rows = rows_for_message(lines, text_width)
    content_rows = num_message_rows + 1 + 3 * rows_of_boxes(boxes, text_width)
    height = content_rows + 2
    while True:
        # The ask kitten places the message at this row
        top = min(max(0, (height - num_message_rows) // 2 - 2), height - content_rows)
        if top >= 1 and height - top - content_rows >= 1:
            break
        height += 1
    return styled(POPUP_STYLE._replace(width=width, height=height), title)


def popup_for_line(message: str, title: str = '', extra_rows: int = 0) -> FloatSpec:
    "The popup for reading a line of text, with extra_rows below the prompt, for example, for completions"
    lines = message_lines(message)
    width = min(MAX_WIDTH, max(MIN_WIDTH + 20, max(map(wcswidth, lines), default=0) + HORIZONTAL_SPACE))
    # The message is followed by the prompt and an empty row for the
    # completions, or the text wrapping onto another row
    height = rows_for_message(lines, width) + 2 + extra_rows
    return styled(POPUP_STYLE._replace(width=width, height=height), title)


def popup_for_kitten(*settings: str) -> FloatSpec:
    """
    The popup for a kitten, such as the command palette, filling most of the
    area it floats over, with settings of the form used by launch --float-spec
    applied. Raises ValueError for invalid settings.
    """
    base = styled(POPUP_STYLE._replace(width=80, width_is_percent=True, height=80, height_is_percent=True), '')
    return parse_float_spec(*settings, base=base)


def parse_kitten_popup_args(args: Sequence[str]) -> tuple[list[str] | None, list[str]]:
    """
    Split the leading --float-spec options, used by the kitten and
    command_palette actions, off args. Returns the float specs, None if there
    were no such options, and the remaining arguments.
    """
    specs: list[str] | None = None
    i = 0
    while i < len(args):
        arg = args[i]
        if arg == '--float-spec':
            if i + 1 >= len(args):
                raise ValueError('The --float-spec option needs a value')
            val = args[i + 1]
            i += 2
        elif arg.startswith('--float-spec='):
            val = arg.partition('=')[2]
            i += 1
        else:
            break
        specs = (specs or []) + [val]
    return specs, list(args[i:])


def pad_popup(window: 'Window') -> None:
    "Add space between the border of a popup and its text, the caller must relayout the tab of the window"
    edges: tuple[EdgeLiteral, ...] = ('left', 'top', 'right', 'bottom')
    for edge in edges:
        window.patch_edge_width('padding', edge, PADDING)
