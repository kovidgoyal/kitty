#!/usr/bin/env python
# License: GPL v3

import re
from collections import defaultdict
from collections.abc import Iterator
from gettext import gettext as _
from typing import NamedTuple

from .constants import is_macos
from .fast_data_types import (
    DECAWM,
    GLFW_FKEY_ESCAPE,
    KeyEvent,
    Screen,
    SingleKey,
    add_timer,
    is_os_window_focused,
    key_hints_visible,
    remove_timer,
    set_key_hint_render_data,
    strip_kitty_ansi,
    viewport_for_window,
    wcswidth,
)
from .keys import Mappings, get_shortcut, mod_mask, resolve_key_actions
from .options.types import Options
from .options.utils import KeyboardMode, KeyDefinition, KeyMap
from .rgb import alpha_blend
from .tab_bar import as_rgb, truncate_line
from .types import human_repr_of_single_key, mod_to_names, run_once
from .utils import color_as_int, log_error, sanitize_control_codes


class Hint(NamedTuple):
    key: SingleKey
    name: str
    label: str
    is_branch: bool


@run_once
def shortcut_titles() -> dict[str, str]:
    from .options.definition import definition

    titles: dict[str, str] = {}
    for m in definition.iter_all_maps():
        if not m.documented or (m.only and m.only != ('macos' if is_macos else 'linux')):
            continue
        if titles.setdefault(m.action_def, m.short_text) != m.short_text:
            titles[m.action_def] = ''
    return titles


@run_once
def action_titles() -> dict[str, str]:
    from .actions import get_all_actions

    def title(text: str) -> str:
        # Omit trailing documentation links, but keep the captions of inline roles.
        text = re.sub(r' (?:See :\w+:`[^`]+`(?: for details)?\.?|\(:doc:`[^`]+`\))$', '', text)
        return re.sub(r':\w+:`([^`]+?)(?: <[^`]+>)?`', r'\1', text)

    return {a.name: title(a.short_help) for group in get_all_actions().values() for a in group}


def plain_text(text: str) -> str:
    return ' '.join(sanitize_control_codes(strip_kitty_ansi(text)).split())


def action_title(action: str, opts: Options) -> str:
    # Match aliases as in resolve_aliases_and_parse_actions(), without expanding them.
    name, *args = action.split(maxsplit=2)
    for alias in opts.alias_map.aliases.get(name, ()):
        if alias.replace_second_arg:
            if not args or args[0] != alias.name:
                continue
            name = f'{name} {alias.name}'
        return plain_text(_('{0} (alias)').format(name))
    if title := shortcut_titles().get(action):
        return plain_text(title)
    # Don't display arbitrary command lines and send_text payloads.
    if not args:
        return plain_text(action_titles().get(name) or name)
    return plain_text(f'kitten {args[0]}' if name == 'kitten' else name)


def hint_candidates(keymap: KeyMap) -> Iterator[tuple[SingleKey, list[KeyDefinition]]]:
    for key, candidates in keymap.items():
        # Printable Latin-1 XKB keysyms are their own Unicode codepoints.
        # A logical binding (even an unmapping) always wins over the native
        # fallback here. Cocoa keycodes have no such correspondence.
        if key.is_native and not is_macos and (0x20 <= key.key <= 0x7E or 0xA0 <= key.key <= 0xFF):
            if SingleKey(key.mods, False, key.key) in keymap:
                continue
        yield key, resolve_key_actions(candidates)


def has_action(matches: list[KeyDefinition]) -> bool:
    # An entire branch may have been unmapped. Resolve deeper overrides only
    # when necessary, without looking up titles for any of its leaves.
    if all(d.definition for d in matches):
        return True
    if not any(d.definition for d in matches):
        return False
    groups: dict[SingleKey, list[KeyDefinition]] = defaultdict(list)
    for d in matches:
        groups[d.rest[0]].append(d.shift_sequence_and_copy())
    return any(has_action(group) for _, group in hint_candidates(groups))


def key_name(key: SingleKey, kitty_mod: int = 0) -> str:
    if key.is_native:
        return '+'.join((*mod_to_names(key.mods, key.defined_with_kitty_mod, kitty_mod), f'0x{key.key:x}'))
    return plain_text(human_repr_of_single_key(key, kitty_mod))


def next_keys(mode: KeyboardMode, opts: Options) -> list[Hint]:
    ans: list[Hint] = []
    for key, matches in hint_candidates(mode.keymap):
        if matches and has_action(matches):
            branch = bool(matches[0].rest)
            label = _('More…') if branch else action_title(matches[0].definition, opts)
            ans.append(Hint(key, key_name(key, opts.kitty_mod), label, branch))
    return ans


def clipped(text: str, width: int) -> str:
    return truncate_line(text, width) if wcswidth(text) > width else text


class Layout(NamedTuple):
    columns: int
    lines: int
    # Cell coordinates, text and whether to emphasize it
    spans: list[tuple[int, int, str, bool]]


def layout_hints(hints: list[Hint], prefix: str, can_cancel: bool, width: int, height: int) -> Layout | None:
    if not hints or height < 2:
        return None
    key_width = max(wcswidth(h.name) for h in hints)
    if width < max(12, key_width + 5):
        return None
    # Prefer two columns in an ordinary 80-column terminal. Keep each key
    # intact and let long descriptions give way first.
    count = min(len(hints), max(1, width // max(38, key_width + 20)))
    lines = min(height - 1, (len(hints) + count - 1) // count)
    limit = lines * count
    columns = [hints[i : i + lines] for i in range(0, min(len(hints), limit), lines)]
    key_widths = [max(wcswidth(h.name) for h in col) for col in columns]
    widths = [k + 3 + max(wcswidth(h.label) for h in col) for k, col in zip(key_widths, columns)]
    extra = width - sum(widths)
    if extra < 0:
        widths = [width // len(columns)] * len(columns)
    else:
        widths = [w + extra // len(columns) for w in widths]
    # Reserve a wide prefix character and an ellipsis, plus padding and a gap.
    room = width - 6
    hidden = len(hints) - limit
    more = _('+{0} more').format(hidden) if hidden > 0 else ''
    if can_cancel:
        cancel = _('Esc to cancel')
        choices = (f'{more}   {cancel}', f'{more}   Esc', f'+{hidden}  Esc') if more else (cancel,)
        right = next((s for s in choices if wcswidth(s) <= room), 'Esc')
    else:
        right = more if wcswidth(more) <= room else clipped(f'+{hidden}', room)
    spans = [(1, 0, clipped(prefix, width - wcswidth(right) - 3), True)]
    if right:
        spans.append((width - wcswidth(right) - 1, 0, right, False))
    x = 1
    for col, k, w in zip(columns, key_widths, widths):
        for y, h in enumerate(col, 1):
            spans.append((x, y, h.name, True))
            spans.append((x + k + 1, y, clipped(h.label, w - k - 3), False))
        x += w
    return Layout(width, lines + 1, spans)


def draw_hints(screen: Screen, layout: Layout, opts: Options) -> None:
    if screen.lines != layout.lines or screen.columns != layout.columns:
        screen.resize(layout.lines, layout.columns)
    screen.reset_mode(DECAWM)
    c = screen.cursor
    fg = as_rgb(color_as_int(opts.foreground))
    bg = as_rgb(color_as_int(alpha_blend(opts.foreground, opts.background, 0.1)))
    header = as_rgb(color_as_int(alpha_blend(opts.foreground, opts.background, 0.22)))
    c.fg = fg
    c.bold = False
    for y in range(layout.lines):
        c.x, c.y, c.bg = 0, y, bg if y else header
        screen.draw(' ' * layout.columns)
    for x, y, text, bold in layout.spans:
        c.x, c.y, c.bg, c.bold = x, y, bg if y else header, bold
        screen.draw(text)


class KeyHints:
    """One pending sequence. The keyboard mode owns the buffered keys and mappings."""

    def __init__(self, mappings: Mappings, mode: KeyboardMode, os_window_id: int, window_id: int):
        self.mappings = mappings
        self.mode = mode
        self.os_window_id = os_window_id
        self.window_id = window_id
        self.timer: int | None = None
        self.screen: Screen | None = None

    def cancel(self) -> None:
        if self.timer is not None:
            remove_timer(self.timer)
            self.timer = None
        if self.screen is not None:
            set_key_hint_render_data(self.os_window_id, self.window_id, None)
            self.screen = None

    def current(self) -> bool:
        stack = self.mappings.keyboard_mode_stack
        if self.mappings.key_hints is not self or not stack or stack[-1] is not self.mode:
            return False
        w = self.mappings.get_active_window()
        return (
            w is not None
            and w.id == self.window_id
            and w.os_window_id == self.os_window_id
            and not w.is_modal_popup
            and is_os_window_focused(self.os_window_id)
        )

    def visible(self) -> bool:
        return self.screen is not None and self.current() and key_hints_visible(self.os_window_id, self.window_id)

    def advance(self, delay: float) -> None:
        if not self.current():
            self.mappings.cancel_key_hints()
            return
        if not delay or self.visible():
            self.show()
            return
        # Withdraw even a submitted frame if it hasn't been drawn yet.
        self.cancel()
        if not 0 < self.mode.timeout <= delay:
            self.timer = add_timer(self.on_timer, delay, False)

    def on_timer(self, timer: int | None) -> None:
        if timer is not None and self.timer == timer:
            self.timer = None
            self.show()

    def show(self) -> None:
        try:
            if self.current() and self.render():
                return
        except Exception as err:
            log_error(f'Failed to display multi-key hints: {err}')
        if self.mappings.key_hints is self:
            self.mappings.cancel_key_hints()

    def render(self) -> bool:
        mode = self.mode
        if not mode.sequence_keys or not mode.keymap:
            return False
        # All remaining mappings passed the same focus condition at the prefix.
        # Recheck it once, without the dispatcher's error or mode stack side effects.
        condition = next(iter(mode.keymap.values()))[0].options.when_focus_on
        if condition and self.mappings.get_active_window() not in self.mappings.match_windows(condition):
            return False
        region, _, _, _, cw, ch = viewport_for_window(self.os_window_id)
        if cw < 1 or ch < 1:
            return False
        opts = self.mappings.get_options()
        prefix = ' > '.join(key_name(SingleKey(e.mods & mod_mask, not e.key, e.key or e.native_key)) for e in mode.sequence_keys)
        # Bare Escape can also be bound by its native key (kVK_Escape or XKB_KEY_Escape).
        esc = KeyEvent(GLFW_FKEY_ESCAPE, native_key=0x35 if is_macos else 0xFF1B)
        can_cancel = get_shortcut(mode.keymap, esc) is None and get_shortcut(self.mappings.global_shortcuts_map, esc) is None
        layout = layout_hints(next_keys(mode, opts), prefix, can_cancel, region.width // cw, region.height // ch)
        if layout is None:
            return False
        if self.screen is None:
            self.screen = Screen(None, layout.lines, layout.columns, 0, cw, ch)
        draw_hints(self.screen, layout, opts)
        x = region.left + (region.width - layout.columns * cw) // 2
        y = region.top + region.height - layout.lines * ch
        return set_key_hint_render_data(self.os_window_id, self.window_id, self.screen, x, y)
