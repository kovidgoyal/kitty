#!/usr/bin/env python
# License: GPL v3 Copyright: 2016, Kovid Goyal <kovid at kovidgoyal.net>

from collections.abc import Callable, Iterable, Iterator
from gettext import gettext as _
from typing import TYPE_CHECKING, Any, Optional

from .constants import is_macos
from .fast_data_types import (
    GLFW_FKEY_ESCAPE,
    GLFW_MOD_ALT,
    GLFW_MOD_CONTROL,
    GLFW_MOD_HYPER,
    GLFW_MOD_META,
    GLFW_MOD_SHIFT,
    GLFW_MOD_SUPER,
    KeyEvent,
    SingleKey,
    get_boss,
    get_options,
    grab_keyboard,
    is_modifier_key,
    ring_bell,
    set_ignore_os_keyboard_processing,
)
from .options.types import Options
from .options.utils import KeyboardMode, KeyDefinition, KeyFallbackType, KeyMap, KeyMapOptions
from .typing_compat import ScreenType

if TYPE_CHECKING:
    from .key_hints import KeyHints
    from .window import Window

mod_mask = GLFW_MOD_ALT | GLFW_MOD_CONTROL | GLFW_MOD_SHIFT | GLFW_MOD_SUPER | GLFW_MOD_META | GLFW_MOD_HYPER
_global_shortcut_options = KeyMapOptions(allow_fallback=(KeyFallbackType.shifted, KeyFallbackType.alternate))


def keyboard_mode_name(screen: ScreenType) -> str:
    flags = screen.current_key_encoding_flags()
    if flags:
        return 'kitty'
    return 'application' if screen.cursor_key_mode else 'normal'


def get_shortcut(keymap: KeyMap, ev: KeyEvent) -> list[KeyDefinition] | None:
    mods = ev.mods & mod_mask
    ans = keymap.get(SingleKey(mods, False, ev.key))
    if ans is None:
        priority_map: dict[int, int] = {}
        items: list[KeyDefinition] = []

        def add(q: list[KeyDefinition] | None, ft: KeyFallbackType) -> None:
            if q:
                for d in q:
                    prio = -1
                    for i, x in enumerate(d.options.allow_fallback):
                        if x is ft:
                            prio = i
                            break
                    key = id(d)
                    if -1 < prio < priority_map.get(key, 100000):
                        if key not in priority_map:
                            items.append(d)
                        priority_map[key] = prio

        if ev.shifted_key and mods & GLFW_MOD_SHIFT:
            add(keymap.get(SingleKey(mods & (~GLFW_MOD_SHIFT), False, ev.shifted_key)), KeyFallbackType.shifted)
        if ev.alternate_key and 127 < ev.key < 0xE000:
            add(keymap.get(SingleKey(mods, False, ev.alternate_key)), KeyFallbackType.alternate)
        if items:
            ans = sorted(items, key=lambda x: priority_map[id(x)])

    if ans is None:
        ans = keymap.get(SingleKey(mods, True, ev.native_key))
    return ans


def shortcut_matches(s: SingleKey, ev: KeyEvent) -> bool:
    "used only for testing"
    mods = ev.mods & mod_mask
    smods = s.mods & mod_mask
    if s.is_native:
        return s.key == ev.native_key and smods == mods
    if s.key == ev.key and mods == smods:
        return True
    if ev.shifted_key and mods & GLFW_MOD_SHIFT and (mods & ~GLFW_MOD_SHIFT) == smods and ev.shifted_key == s.key:
        return True
    if ev.alternate_key and 127 < ev.key < 0xE000 and ev.alternate_key == s.key and mods == smods:
        return True
    return False


def resolve_key_actions(matches: list[KeyDefinition]) -> list[KeyDefinition]:
    """Resolve overrides among the mappings that passed their focus conditions."""
    if len(matches) < 2:
        return matches
    # A complete mapping shadows all earlier mappings with this prefix.
    # Later sequences in turn shadow the complete mapping.
    for i in range(len(matches) - 1, -1, -1):
        if not matches[i].rest:
            if i == len(matches) - 1:
                return matches[i:]
            matches = matches[i + 1 :]
            break
    condition = matches[-1].options.when_focus_on
    return [m for m in matches if m.options.when_focus_on == condition]


class Mappings:
    "Manage all keyboard mappings"

    def __init__(self, global_shortcuts: dict[str, SingleKey] | None = None, callback_on_mode_change: Callable[[], Any] = lambda: None) -> None:
        self.keyboard_mode_stack: list[KeyboardMode] = []
        self.mode_timeout_timer_id: int | None = None
        self.key_hints: KeyHints | None = None
        self.update_keymap(global_shortcuts)
        self.callback_on_mode_change = callback_on_mode_change

    @property
    def current_keyboard_mode_name(self) -> str:
        return self.keyboard_mode_stack[-1].name if self.keyboard_mode_stack else ''

    def update_keymap(self, global_shortcuts: dict[str, SingleKey] | None = None) -> None:
        self.cancel_key_hints()
        if global_shortcuts is None:
            global_shortcuts = self.set_cocoa_global_shortcuts(self.get_options()) if is_macos else {}
        self.global_shortcuts_map: KeyMap = {v: [KeyDefinition(definition=k, options=_global_shortcut_options)] for k, v in global_shortcuts.items()}
        self.global_shortcuts = global_shortcuts
        self.keyboard_modes = self.get_options().keyboard_modes.copy()
        km = self.keyboard_modes[''].keymap
        self.keyboard_modes[''].keymap = km = km.copy()
        for sc in self.global_shortcuts.values():
            km.pop(sc, None)

    def clear_keyboard_modes(self) -> None:
        self.cancel_key_hints()
        had_mode = bool(self.keyboard_mode_stack)
        self._cancel_mode_timeout()
        self.keyboard_mode_stack = []
        self.set_ignore_os_keyboard_processing(False)
        if had_mode:
            self.callback_on_mode_change()

    def pop_keyboard_mode(self) -> bool:
        passthrough = True
        if self.keyboard_mode_stack:
            self.cancel_key_hints()
            self._cancel_mode_timeout()
            self.keyboard_mode_stack.pop()
            if not self.keyboard_mode_stack:
                self.set_ignore_os_keyboard_processing(False)
            passthrough = False
            self.callback_on_mode_change()
        return passthrough

    def pop_keyboard_mode_if_is(self, name: str) -> bool:
        if self.keyboard_mode_stack and self.keyboard_mode_stack[-1].name == name:
            return self.pop_keyboard_mode()
        return False

    def _push_keyboard_mode(self, mode: KeyboardMode) -> None:
        self.cancel_key_hints()
        self.keyboard_mode_stack.append(mode)
        self.set_ignore_os_keyboard_processing(True)
        self._start_mode_timeout(mode)
        self.callback_on_mode_change()

    def push_keyboard_mode(self, new_mode: str) -> None:
        mode = self.keyboard_modes[new_mode]
        self._push_keyboard_mode(mode)

    def cancel_key_hints(self, window_id: int = 0) -> None:
        hints = self.key_hints
        if hints is not None and (not window_id or window_id == hints.window_id):
            self.key_hints = None
            hints.cancel()

    def sequence_advanced(self, mode: KeyboardMode) -> None:
        delay = self.get_options().multi_key_hint_delay
        if delay < 0:
            return
        try:
            if self.key_hints is None:
                # After a focus change or reload don't restart a discarded hint.
                if not mode.sequence_keys or len(mode.sequence_keys) != 1 or (w := self.get_active_window()) is None:
                    return
                from .key_hints import KeyHints

                self.key_hints = KeyHints(self, mode, w.os_window_id, w.id)
            self.key_hints.advance(delay / 1000)
        except Exception as err:
            from .utils import log_error

            self.cancel_key_hints()
            log_error(f'Failed to schedule multi-key hints: {err}')

    def _start_mode_timeout(self, mode: KeyboardMode) -> None:
        if mode.timeout > 0:
            from .fast_data_types import add_timer

            self._cancel_mode_timeout()
            self.mode_timeout_timer_id = mode.timeout_timer_id = add_timer(self._on_mode_timeout, mode.timeout, False)

    def _cancel_mode_timeout(self) -> None:
        if self.mode_timeout_timer_id is not None:
            from .fast_data_types import remove_timer

            remove_timer(self.mode_timeout_timer_id)
            self.mode_timeout_timer_id = None

    def _on_mode_timeout(self, timer_id: int | None) -> None:
        self.mode_timeout_timer_id = None
        if self.keyboard_mode_stack:
            self.pop_keyboard_mode()

    def _get_effective_timeout(self, key_def: KeyDefinition) -> float:
        if key_def.options.timeout is not None:
            return key_def.options.timeout
        return self.get_options().map_timeout

    def matching_key_actions(self, candidates: Iterable[KeyDefinition]) -> list[KeyDefinition]:
        w = self.get_active_window()
        matches = []
        for x in candidates:
            is_applicable = False
            if x.options.when_focus_on:
                try:
                    if w and w in self.match_windows(x.options.when_focus_on):
                        is_applicable = True
                except Exception:
                    self.clear_keyboard_modes()
                    self.show_error(
                        _('Invalid key mapping'), _('The match expression {0} is not valid for {1}').format(x.options.when_focus_on, '--when-focus-on')
                    )
                    return []
            else:
                is_applicable = True
            if is_applicable:
                matches.append(x)
        return resolve_key_actions(matches)

    def dispatch_possible_special_key(self, ev: KeyEvent) -> bool:
        # Handles shortcuts, return True if the key was consumed
        if (w := self.get_active_window()) is not None and w.is_modal_popup and self.blocked_by_modal_popup(ev, w):
            return True
        return self._dispatch_possible_special_key(ev)

    def blocked_by_modal_popup(self, ev: KeyEvent, popup: 'Window') -> bool:
        """
        True if the shortcut for ev is blocked because the modal popup has the
        focus. Only the shortcuts for actions that act on the popup itself
        work, see is_allowed_in_modal_popup(). Other keys go to the popup.
        """
        from .popups import is_allowed_in_modal_popup

        if is_modifier_key(ev.key):
            return False
        if self.keyboard_mode_stack:
            # Keyboard modes entered before the popup appeared, such as for
            # multi-key sequences, end. The keys of an unfinished sequence go to
            # the popup, as they would to any window when the sequence is not matched.
            pending = [k for mode in self.keyboard_mode_stack if mode.sequence_keys for k in mode.sequence_keys]
            self.clear_keyboard_modes()
            if pending:
                popup.send_key_sequence(*pending)
        candidates = get_shortcut(self.keyboard_modes[''].keymap, ev)
        if candidates is None and self.global_shortcuts_map:
            candidates = get_shortcut(self.global_shortcuts_map, ev)
        if candidates is None:
            return False
        actions = self.matching_key_actions(candidates)
        if actions and (actions[0].is_sequence or not is_allowed_in_modal_popup(actions[0].definition, opts=self.get_options())):
            self.debug_print('\n\x1b[35mKeyPress\x1b[m shortcut blocked by modal popup', end='')
            popup.flash_border()
            return True
        return False

    def _dispatch_possible_special_key(self, ev: KeyEvent) -> bool:
        is_root_mode = not self.keyboard_mode_stack
        mode = self.keyboard_modes[''] if is_root_mode else self.keyboard_mode_stack[-1]
        key_action = get_shortcut(mode.keymap, ev)
        if key_action is None and self.global_shortcuts_map and (global_key_action := get_shortcut(self.global_shortcuts_map, ev)) is not None:
            if grab_keyboard(None):
                # the shortcuts in the global menubar will have been bypassed so trigger them here
                key_action = global_key_action
            else:
                # On macOS copy_or_noop is mapped to Cmd+C by default and gets
                # disabled when there is no copyable text so special case it
                # and pass it on.
                if is_macos and (w := get_boss().active_window):
                    for action in global_key_action:
                        if action.definition == 'copy_or_noop' and not w.screen.has_selection():
                            return False
                return True
        if key_action is None:
            if is_modifier_key(ev.key):
                return False
            if not is_root_mode:
                if mode.sequence_keys is not None:
                    cancel = ev.key == GLFW_FKEY_ESCAPE and not ev.mods & mod_mask and self.key_hints is not None and self.key_hints.visible()
                    self.pop_keyboard_mode()
                    if cancel:
                        return True
                    w = self.get_active_window()
                    if w is not None:
                        w.send_key_sequence(*mode.sequence_keys)
                    return False
                if mode.on_unknown in ('beep', 'ignore'):
                    if mode.on_unknown == 'beep':
                        self.ring_bell()
                    return True
                if mode.on_unknown == 'passthrough':
                    return False
                if mode.on_unknown == 'passthrough_and_end':
                    self.pop_keyboard_mode()
                    return False
            if not self.pop_keyboard_mode():
                self.ring_bell()
                return True
        else:
            final_actions = self.matching_key_actions(key_action)
            if final_actions:
                mode_pos = len(self.keyboard_mode_stack) - 1
                if final_actions[0].is_sequence:
                    if mode.sequence_keys is None:
                        sm = KeyboardMode('__sequence__')
                        sm.on_action = 'end'
                        sm.sequence_keys = [ev]
                        sm.timeout = self._get_effective_timeout(final_actions[0])
                        for fa in final_actions:
                            sm.keymap[fa.rest[0]].append(fa.shift_sequence_and_copy())
                        self._push_keyboard_mode(sm)
                        self.sequence_advanced(sm)
                        self.debug_print('\n\x1b[35mKeyPress\x1b[m matched sequence prefix, ', end='')
                    else:
                        if len(final_actions) == 1 and not final_actions[0].rest:
                            self.pop_keyboard_mode()
                            consumed = self.combine(final_actions[0].definition)
                            if not consumed:
                                w = self.get_active_window()
                                if w is not None:
                                    w.send_key_sequence(*mode.sequence_keys)
                            return consumed
                        mode.sequence_keys.append(ev)
                        self._start_mode_timeout(mode)
                        self.debug_print('\n\x1b[35mKeyPress\x1b[m matched sequence prefix, ', end='')
                        mode.keymap.clear()
                        for fa in final_actions:
                            mode.keymap[fa.rest[0]].append(fa.shift_sequence_and_copy())
                        self.sequence_advanced(mode)
                    return True
                final_action = final_actions[0]
                consumed = self.combine(final_action.definition)
                if consumed and not is_root_mode and mode.on_action == 'end':
                    if mode_pos < len(self.keyboard_mode_stack) and self.keyboard_mode_stack[mode_pos] is mode:
                        del self.keyboard_mode_stack[mode_pos]
                        if self.key_hints is not None and self.key_hints.mode is mode:
                            self.cancel_key_hints()
                        self.callback_on_mode_change()
                        if not self.keyboard_mode_stack:
                            self.set_ignore_os_keyboard_processing(False)
                elif not is_root_mode and mode_pos < len(self.keyboard_mode_stack) and self.keyboard_mode_stack[mode_pos] is mode:
                    self._start_mode_timeout(mode)
                return consumed
            # A focus condition can stop matching without a change of window.
            if self.key_hints is not None and self.key_hints.mode is mode:
                self.cancel_key_hints()
        return False

    # System integration {{{
    def get_active_window(self) -> Optional['Window']:
        return get_boss().active_window

    def match_windows(self, expr: str) -> Iterator['Window']:
        return get_boss().match_windows(expr)

    def show_error(self, title: str, msg: str) -> None:
        get_boss().show_error(title, msg)

    def ring_bell(self) -> None:
        if self.get_options().enable_audio_bell:
            ring_bell()

    def combine(self, action_definition: str) -> bool:
        return get_boss().combine(action_definition)

    def set_ignore_os_keyboard_processing(self, on: bool) -> None:
        set_ignore_os_keyboard_processing(on)

    def get_options(self) -> Options:
        return get_options()

    def debug_print(self, *args: Any, end: str = '\n') -> None:
        b = get_boss()
        if b.args.debug_keyboard:
            print(*args, end=end, flush=True)

    def set_cocoa_global_shortcuts(self, opts: Options) -> dict[str, SingleKey]:
        from .main import set_cocoa_global_shortcuts

        return set_cocoa_global_shortcuts(opts)

    # }}}
