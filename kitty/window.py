#!/usr/bin/env python
# License: GPL v3 Copyright: 2016, Kovid Goyal <kovid at kovidgoyal.net>

import json
import os
import posixpath
import re
import shlex
import sys
import weakref
from collections import deque
from collections.abc import Callable, Generator, Iterable, Iterator, Sequence
from contextlib import contextmanager, suppress
from enum import Enum, IntEnum, auto
from functools import lru_cache, partial, wraps
from gettext import gettext as _
from itertools import chain
from re import Pattern
from time import time_ns
from typing import (
    TYPE_CHECKING,
    Any,
    Concatenate,
    Deque,
    Literal,
    NamedTuple,
    Optional,
    Union,
)

from .child import ProcessDesc, default_env
from .cli_stub import CLIOptions, SaveAsSessionOptions
from .clipboard import ClipboardRequestManager, set_clipboard_string
from .colors import ColorSchemes, SessionColorSchemes, parse_color_scheme_variants
from .constants import (
    appname,
    clear_handled_signals,
    config_dir,
    config_dir_files_ignored,
    is_macos,
    is_wayland,
    kitten_exe,
    unserialize_launch_flag,
    wakeup_io_loop,
)
from .fast_data_types import (
    COLOR_LAYER_DOMAIN,
    CURSOR_BEAM,
    CURSOR_BLOCK,
    CURSOR_UNDERLINE,
    ESC_CSI,
    ESC_DCS,
    ESC_OSC,
    GLFW_DRAG_OPERATION_COPY,
    GLFW_MOD_CONTROL,
    GLFW_PRESS,
    GLFW_RELEASE,
    GLFW_REPEAT,
    NO_CURSOR_SHAPE,
    NULL_COLOR_VALUE,
    SCROLL_FULL,
    SCROLL_LINE,
    SCROLL_PAGE,
    Color,
    ColorProfile,
    KeyEvent,
    Screen,
    add_timer,
    add_window,
    base64_decode,
    base64_encode,
    buffer_keys_in_window,
    cell_size_for_window,
    click_mouse_cmd_output,
    click_mouse_url,
    current_focused_os_window_id,
    draw_single_line_of_text,
    encode_key_for_tty,
    get_boss,
    get_click_interval,
    get_mouse_data_for_window,
    get_options,
    get_window_logo_settings_if_not_default,
    glfw_get_keyboard_repeat_interval,
    glfw_get_system_color_theme,
    global_queryable_colors,
    is_css_pointer_name_valid,
    is_modifier_key,
    is_os_window_focused,
    last_focused_os_window_id,
    mark_os_window_dirty,
    monotonic,
    mouse_selection,
    move_cursor_to_mouse_if_in_prompt,
    patch_color_profiles,
    pointer_name_to_css_name,
    pt_to_px,
    remove_timer,
    replace_c0_codes_except_nl_space_tab,
    run_with_activation_token,
    seconds_since_last_user_input,
    set_redirect_keys_to_overlay,
    set_window_logo,
    set_window_padding,
    set_window_render_data,
    set_window_title_bar_render_data,
    show_window_banner,
    start_drag_with_data,
    update_ime_position_for_window,
    update_window_title,
    update_window_visibility,
    wakeup_main_loop,
)
from .keys import keyboard_mode_name, mod_mask
from .notifications import NotificationManager
from .options.types import Options
from .options.utils import DELETE_ENV_VAR, mouse_wheel_buttons
from .program_status import ProgramStatus
from .progress import Progress
from .rgb import color_from_int, to_color
from .scrollback_pager import LIVE_TAIL_START, close_live_feeds_of, wake_live_feeds
from .terminfo import get_capabilities
from .types import CloseEvent, MouseEvent, NeighborsMap, OverlayType, WindowGeometry, ac, run_once
from .typing_compat import BossType, ChildType, EdgeLiteral, TabType, TypedDict
from .utils import (
    UnsafeURL,
    color_as_int,
    docs_url,
    escape_for_display_to_user,
    is_same_executable,
    key_val_matcher,
    log_error,
    open_cmd,
    open_url,
    parse_uri_list,
    path_from_osc7_url,
    quote_for_shell,
    resolve_custom_file,
    resolved_shell,
    sanitize_control_codes,
    sanitize_for_bracketed_paste,
    sanitize_title,
    sanitize_url_for_display_to_user,
    shlex_split,
)

MatchPatternType = Union[Pattern[str], tuple[Pattern[str], Optional[Pattern[str]]]]


class ScrollAnimation:
    timer: int = 0
    start: float = 0.0
    duration: float = 0.0
    total: float = 0.0
    start_scrolled_by: int = 0
    last_scrolled_by: int = 0
    frame_interval: float = 1.0 / 60.0  # Target ~60 fps for scroll animation ticks


if TYPE_CHECKING:
    from kittens.tui.handler import OpenUrlHandler

    from .domain_connect import ConnectHandshake
    from .fast_data_types import MousePosition
    from .file_transmission import FileTransmission
    from .launch import EditHandshake
    from .notifications import OnlyWhen


class CwdRequestType(Enum):
    current = auto()
    last_reported = auto()
    oldest = auto()
    root = auto()


class CwdRequest:
    def __init__(self, window: Optional['Window'] = None, request_type: CwdRequestType = CwdRequestType.current) -> None:
        self.window_id = -1 if window is None else window.id
        self.request_type = request_type

    def __bool__(self) -> bool:
        return self.window_id > -1

    @property
    def window(self) -> Optional['Window']:
        return get_boss().window_id_map.get(self.window_id)

    @property
    def cwd_of_child(self) -> str:
        window = self.window
        if not window or window.child.remote_domain:
            return ''  # there is no such directory on this computer
        reported_cwd = self.usable_reported_cwd(window)
        if reported_cwd and self.is_reported_cwd_current(window):
            return reported_cwd
        return self.cwd_of_process(window)

    def is_reported_cwd_current(self, window: 'Window') -> bool:
        return not window.child_is_remote and (self.request_type is CwdRequestType.last_reported or window.at_prompt)

    @property
    def is_from_process(self) -> bool:
        "Whether modify_argv_for_launch_with_cwd() uses the directory of a process, rather than one the shell reported"
        if (window := self.window) is None:
            return False
        return not self.usable_reported_cwd(window) or not (window.ssh_kitten_cmdline() or self.is_reported_cwd_current(window))

    def usable_reported_cwd(self, window: 'Window') -> str:
        reported_cwd = path_from_osc7_url(window.screen.last_reported_cwd) if window.screen.last_reported_cwd else ''
        # For root, the reported cwd is only meaningful if it comes from the
        # root process rather than from some other program it is running
        if reported_cwd and (self.request_type is not CwdRequestType.root or window.root_in_foreground_processes):
            return reported_cwd
        return ''

    def cwd_of_process(self, window: 'Window') -> str:
        if self.request_type is CwdRequestType.root:
            return window.get_cwd_of_root_child() or ''
        return window.get_cwd_of_child(oldest=self.request_type is CwdRequestType.oldest) or ''

    def modify_argv_for_launch_with_cwd(self, argv: list[str], env: dict[str, str] | None = None, hold_after_ssh: bool = False) -> str:
        window = self.window
        if not window:
            return ''
        reported_cwd = self.usable_reported_cwd(window)
        if reported_cwd:
            ssh_kitten_cmdline = window.ssh_kitten_cmdline()
            if ssh_kitten_cmdline:
                run_shell = is_same_executable(argv[0], resolved_shell(get_options())[0])
                # ssh joins these with spaces and has the login shell on the
                # remote computer, which could be fish, run the result
                server_args = [] if run_shell else list(map(quote_for_shell, argv))
                from kittens.ssh.utils import set_cwd_in_cmdline, set_env_in_cmdline, set_server_args_in_cmdline

                kitten = 'kitten' if window.child.remote_domain else kitten_exe()
                if ssh_kitten_cmdline and ssh_kitten_cmdline[0] == 'kitten':
                    ssh_kitten_cmdline[0] = kitten
                argv[:] = ssh_kitten_cmdline
                set_cwd_in_cmdline(reported_cwd, argv)
                set_server_args_in_cmdline(server_args, argv, allocate_tty=not run_shell)
                if hold_after_ssh:
                    argv[:0] = [kitten, 'run-shell']
                if env is not None:
                    # Assume env is coming from a local process so drop env
                    # vars that can cause issues when set on the remote host
                    if env.get('KITTY_KITTEN_RUN_MODULE') == 'ssh_askpass':
                        for k in ('KITTY_KITTEN_RUN_MODULE', 'SSH_ASKPASS', 'SSH_ASKPASS_REQUIRE'):
                            env.pop(k, None)
                    for k in (
                        'HOME',
                        'USER',
                        'TEMP',
                        'TMP',
                        'TMPDIR',
                        'PATH',
                        'PWD',
                        'OLDPWD',
                        'KITTY_INSTALLATION_DIR',
                        'HOSTNAME',
                        'SSH_AUTH_SOCK',
                        'SSH_AGENT_PID',
                        'KITTY_STDIO_FORWARDED',
                        'KITTY_PUBLIC_KEY',
                        'TERMINFO',
                        'XDG_RUNTIME_DIR',
                        'XDG_VTNR',
                        'XDG_DATA_DIRS',
                        'XAUTHORITY',
                        'EDITOR',
                        'VISUAL',
                    ):
                        env.pop(k, None)
                    set_env_in_cmdline(env, argv, clone=False)
                return ''
            if self.is_reported_cwd_current(window):
                return reported_cwd
        return self.cwd_of_process(window)


def process_title_from_child(title: memoryview, is_base64: bool, default_title: str) -> str:
    if is_base64:
        try:
            stitle = base64_decode(title).decode('utf-8', 'replace')
        except Exception:
            stitle = 'undecodeable title'
    else:
        stitle = str(title, 'utf-8', 'replace')
    return sanitize_title(stitle or default_title)


@lru_cache(maxsize=64)
def is_conemu_osc9_command(raw_data: str) -> bool:
    # ConEmu uses OSC 9 with numeric sub-commands 1-12, for example: 9;9;path
    # these must not be treated as iTerm2 style notifications
    return re.match(r'(?:1[0-2]|[1-9])(?:;|$)', raw_data) is not None


def compile_match_query(exp: str, is_simple: bool = True) -> MatchPatternType:
    if is_simple:
        pat: MatchPatternType = re.compile(exp)
    else:
        kp, vp = exp.partition('=')[::2]
        if vp:
            pat = re.compile(kp), re.compile(vp)
        else:
            pat = re.compile(kp), None
    return pat


def decode_cmdline(x: str) -> str:
    ctype, sep, val = x.partition('=')
    if ctype == 'cmdline':
        return next(shlex_split(val, True))
    elif ctype == 'cmdline_url':
        from urllib.parse import unquote

        return unquote(val)
    return ''


class WindowDict(TypedDict):
    id: int
    is_focused: bool
    is_active: bool
    title: str
    title_overridden: bool
    pid: int | None
    cwd: str
    cmdline: list[str]
    last_reported_cmdline: str
    last_cmd_exit_status: int
    last_focused_at: float
    env: dict[str, str]
    foreground_processes: list[ProcessDesc]
    is_self: bool
    lines: int
    columns: int
    user_vars: dict[str, str]
    at_prompt: bool
    created_at: int
    in_alternate_screen: bool
    neighbors: NeighborsMap
    session_name: str
    domain: str
    needs_attention: bool
    has_activity_since_last_focus: bool
    program_status: list[dict[str, Any]]


class PipeData(TypedDict):
    input_line_number: int
    scrolled_by: int
    cursor_x: int
    cursor_y: int
    lines: int
    columns: int
    text: str


class ClipboardPending(NamedTuple):
    where: str
    data: str
    truncated: bool = False


class DynamicColor(IntEnum):
    default_fg, default_bg, cursor_color, highlight_fg, highlight_bg = range(1, 6)


class CommandOutput(IntEnum):
    last_run, first_on_screen, last_visited, last_non_empty = 0, 1, 2, 3


DYNAMIC_COLOR_CODES = {
    10: DynamicColor.default_fg,
    11: DynamicColor.default_bg,
    12: DynamicColor.cursor_color,
    17: DynamicColor.highlight_bg,
    19: DynamicColor.highlight_fg,
}
DYNAMIC_COLOR_CODES.update({k + 100: v for k, v in DYNAMIC_COLOR_CODES.items()})
# Maximum number of characters of dragged text shown in the drag thumbnail
MAX_DRAG_PREVIEW_LENGTH = 256


class Watcher:
    def __call__(self, boss: BossType, window: 'Window', data: dict[str, Any]) -> None:
        pass


class Watchers:
    on_resize: list[Watcher]
    on_close: list[Watcher]
    on_focus_change: list[Watcher]
    on_set_user_var: list[Watcher]
    on_title_change: list[Watcher]
    on_cwd_change: list[Watcher]
    on_cmd_startstop: list[Watcher]
    on_program_status_change: list[Watcher]
    on_color_scheme_preference_change: list[Watcher]
    on_tab_bar_dirty: list[Watcher]
    on_quit: list[Watcher]

    def __init__(self) -> None:
        self.on_resize = []
        self.on_close = []
        self.on_focus_change = []
        self.on_set_user_var = []
        self.on_title_change = []
        self.on_cwd_change = []
        self.on_cmd_startstop = []
        self.on_program_status_change = []
        self.on_color_scheme_preference_change = []
        self.on_tab_bar_dirty = []
        self.on_quit = []

    def add(self, others: 'Watchers') -> None:
        def merge(base: list[Watcher], other: list[Watcher]) -> None:
            for x in other:
                if x not in base:
                    base.append(x)

        merge(self.on_resize, others.on_resize)
        merge(self.on_close, others.on_close)
        merge(self.on_focus_change, others.on_focus_change)
        merge(self.on_set_user_var, others.on_set_user_var)
        merge(self.on_title_change, others.on_title_change)
        merge(self.on_cwd_change, others.on_cwd_change)
        merge(self.on_cmd_startstop, others.on_cmd_startstop)
        merge(self.on_program_status_change, others.on_program_status_change)
        merge(self.on_color_scheme_preference_change, others.on_color_scheme_preference_change)
        merge(self.on_tab_bar_dirty, others.on_tab_bar_dirty)
        merge(self.on_quit, others.on_quit)

    def clear(self) -> None:
        del self.on_close[:], self.on_resize[:], self.on_focus_change[:]
        del self.on_set_user_var[:], self.on_title_change[:], self.on_cmd_startstop[:]
        del self.on_cwd_change[:]
        del self.on_program_status_change[:]
        del self.on_color_scheme_preference_change[:]
        del self.on_tab_bar_dirty[:]
        del self.on_quit[:]

    def copy(self) -> 'Watchers':
        ans = Watchers()
        ans.on_close = self.on_close[:]
        ans.on_resize = self.on_resize[:]
        ans.on_focus_change = self.on_focus_change[:]
        ans.on_set_user_var = self.on_set_user_var[:]
        ans.on_title_change = self.on_title_change[:]
        ans.on_cwd_change = self.on_cwd_change[:]
        ans.on_cmd_startstop = self.on_cmd_startstop[:]
        ans.on_program_status_change = self.on_program_status_change[:]
        ans.on_color_scheme_preference_change = self.on_color_scheme_preference_change[:]
        ans.on_tab_bar_dirty = self.on_tab_bar_dirty[:]
        ans.on_quit = self.on_quit[:]
        return ans

    @property
    def has_watchers(self) -> bool:
        return bool(
            self.on_close
            or self.on_resize
            or self.on_focus_change
            or self.on_color_scheme_preference_change
            or self.on_set_user_var
            or self.on_title_change
            or self.on_cwd_change
            or self.on_cmd_startstop
            or self.on_program_status_change
            or self.on_tab_bar_dirty
            or self.on_quit
        )


class DeferredWatcherCalls:
    """
    Deliver watcher calls on the next main loop tick, in order, using a single
    timer. Deferring prevents infinite recursion when a watcher causes the
    event it is watching (for example, resizing in on_resize). Using a single
    queue guarantees delivery order, which separate timers with the same
    trigger time do not. Calls made during delivery are delivered in the next
    batch.
    """

    def __init__(self) -> None:
        self.pending: list[tuple[Callable[[], Optional['Window']], str, dict[str, Any]]] = []
        self.timer_id = 0

    def __call__(self, windowref: Callable[[], Optional['Window']], which: str, data: dict[str, Any]) -> None:
        w = windowref()
        if w is None or not getattr(w.watchers, which):
            return
        self.pending.append((windowref, which, data))
        self.schedule()

    def schedule(self) -> None:
        if not self.timer_id and self.pending:
            self.timer_id = add_timer(self.deliver, 0, False)

    def deliver(self, timer_id: int | None) -> None:
        self.timer_id = 0
        batch, self.pending = self.pending, []
        delivered = 0
        try:
            for windowref, which, data in batch:
                delivered += 1
                w = windowref()
                if w is not None:
                    watchers: list[Watcher] = getattr(w.watchers, which)
                    w.call_watchers(watchers, data)
        finally:
            if delivered < len(batch):
                # An exception not handled by Window.call_watchers() interrupted
                # delivery, requeue the remaining calls ahead of any new ones
                self.pending[:0] = batch[delivered:]
                self.schedule()


call_watchers = DeferredWatcherCalls()


class SerializedChild(NamedTuple):
    # The program a saved session will restart in a window
    # A command other than the shell that the window was created with, run directly
    cmd: tuple[str, ...] = ()
    # Run by the shell at startup, either a command line as typed into the shell or as an argv
    cmd_at_shell_startup: str | list[str] = ''
    # The restarted program is the foreground process rather than the process the window was created with
    needs_foreground_cwd: bool = False


class WindowCreationSpec(NamedTuple):
    use_shell: bool = True
    cmd: list[str] | None = None
    has_stdin: bool = False
    override_title: str | None = None
    cwd_from: CwdRequest | None = None
    cwd: str | None = None
    overlay_for: int | None = None
    env: tuple[tuple[str, str], ...] | None = None
    location: str | None = None
    copy_colors_from: int | None = None
    colors: tuple[str, ...] = ()
    allow_remote_control: bool = False
    marker: str | None = None
    watchers: tuple[str, ...] = ()
    overlay_behind: bool = False
    is_clone_launch: str = ''
    remote_control_passwords: dict[str, Sequence[str]] | None = None
    hold: bool = False
    bias: float | None = None
    hold_after_ssh: bool = False
    spacing: tuple[str, ...] = ()
    user_vars: tuple[tuple[str, str], ...] = ()
    domain: str = ''


# For harden_graphics_protocol
UNVERIFIED_IMAGE_BANNER_DURATION = 10.0  # seconds
MAX_UNVERIFIED_IMAGE_REPORTS = 16  # per window, so that programs cannot use them to annoy the user or fill the log


def sanitize_cmdline_arg(x: str) -> str:
    # newlines, which sanitize_control_codes() keeps, would allow programs to forge log entries
    return sanitize_control_codes(' '.join(x.splitlines()))


def are_unverified_images_blocked(opts: Options) -> bool:
    return opts.harden_graphics_protocol in ('yes', 'y', 'true', 'warn-and-block')


def ignored_when_read_only[**P](func: Callable[Concatenate['Window', P], None]) -> Callable[Concatenate['Window', P], None]:
    """For requests from programs that must only be acted on by the kitty that controls the window"""

    @wraps(func)
    def wrapper(self: 'Window', /, *args: P.args, **kwargs: P.kwargs) -> None:
        if not self.child.is_read_only:
            func(self, *args, **kwargs)

    return wrapper


def pagerhist(screen: Screen, as_ansi: bool = False, add_wrap_markers: bool = True, upto_output_start: bool = False) -> str:
    return screen.historybuf.pagerhist_as_text(upto_output_start, not as_ansi, not add_wrap_markers)


def as_text(
    screen: Screen,
    as_ansi: bool = False,
    add_history: bool = False,
    add_wrap_markers: bool = False,
    alternate_screen: bool = False,
    add_cursor: bool = False,
    add_placements: bool = False,
    screen_rows: int = -1,
) -> str:
    # add_placements: the ANSI text of the main screen and its history places its images, for the scrollback pager, see
    # Screen.copy_images_for_pager()
    # screen_rows: the number of rows of the screen in the text, after its history, all of them when negative. The text
    # then ends where the text of the next row, added to the history later, is to be appended, see LiveHistoryFeed.
    # Requires add_wrap_markers.
    lines: list[str] = []
    add_history = add_history and not (screen.is_using_alternate_linebuf() ^ alternate_screen)
    add_placements = add_placements and as_ansi and add_history
    if alternate_screen:
        f = screen.as_text_alternate
    else:
        f = screen.as_text_non_visual if add_history else screen.as_text
    # The history is put before the screen, see below, which continues its last bidi paragraph
    f(lines.append, as_ansi, add_wrap_markers, add_history, False, add_placements)
    if screen_rows > -1:
        lines = [rows_of_text(''.join(lines), 0, screen_rows, as_ansi)]
    ctext = ''
    if add_cursor:
        ctext += '\x1b[?25' + ('h' if screen.cursor_visible else 'l')
        ctext += f'\x1b[{screen.cursor.y + 1};{screen.cursor.x + 1}H'
        shape = screen.cursor.shape
        if shape == NO_CURSOR_SHAPE:
            ctext += '\x1b[?12' + ('h' if screen.cursor.blink else 'l')
        else:
            code = {CURSOR_BLOCK: 1, CURSOR_UNDERLINE: 3, CURSOR_BEAM: 5}[shape]
            if not screen.cursor.blink:
                code += 1
            ctext += f'\x1b[{code} q'

    if add_history:
        pht = pagerhist(screen, as_ansi, add_wrap_markers)
        h: list[str] = [pht] if pht else []
        if add_placements:
            h.insert(0, screen.pager_virtual_placements())
        screen.as_text_for_history_buf(h.append, as_ansi, add_wrap_markers, bool(pht), True, add_placements)
        if h:
            if as_ansi:
                h[-1] += '\x1b[m'
        ans = ''.join(chain(h, lines))
        if ctext:
            ans += ctext
        return ans
    ans = ''.join(lines)
    if ctext:
        ans += ctext
    return ans


def rows_of_text(text: str, start: int, end: int, as_ansi: bool) -> str:
    # The rows from start up to end of text with wrap markers, as written by
    # Screen.as_text(), each row ends with \r and the \n that ends a row not
    # continued is written before the next row. The rows before start were
    # written, with the \n that ends them, as the live readers of the history
    # write them, see HistoryLiveReader, and the \n is added after the last row,
    # as the lines written after it start a new line then.
    rows = text.split('\r')
    if start <= 0 and end >= len(rows) - 1:
        return text
    start, end = max(0, start), min(end, len(rows) - 1)
    if end <= start:
        return ''
    first = rows[start].removeprefix('\n') if start else rows[start]
    ans = '\r'.join([first] + rows[start + 1 : end]) + '\r'
    if end < len(rows) - 1 and rows[end].startswith('\n'):
        ans += '\n'
    if as_ansi:
        # a hyperlink left open by the rows is closed, as it is at the end of the text of all the rows
        ans += '\x1b]8;;\x1b\\'
    return ans


def live_tail_text(screen: Screen, rows_given: int, add_placements: bool) -> str | None:
    # The tail of the text of a live scrollback pager, the rows of the main
    # screen up to the last that is not blank or that of the cursor, after the
    # first rows_given, which it was given as lines of the history, see
    # LiveHistoryFeed. None when the alternate screen is used, the tail is then
    # what it was.
    if screen.is_using_alternate_linebuf():
        return None
    end = screen.cursor.y + 1
    for y in range(screen.lines - 1, end - 1, -1):
        if str(screen.line(y)).strip():
            end = y + 1
            break
    lines: list[str] = []
    # it continues the history, as in as_text()
    screen.as_text_non_visual(lines.append, True, True, True, False, add_placements)
    return rows_of_text(''.join(lines), rows_given, end, True)


@run_once
def load_paste_filter() -> Callable[[str], str]:
    import runpy
    import traceback

    if config_dir_files_ignored():
        return lambda text: text
    try:
        m = runpy.run_path(os.path.join(config_dir, 'paste-actions.py'))
        func: Callable[[str], str] = m['filter_paste']
    except Exception as e:
        if not isinstance(e, FileNotFoundError):
            traceback.print_exc()
            log_error(f'Failed to load paste filter function with error: {e}')

        def func(text: str) -> str:
            return text

    return func


def cmd_output(
    screen: Screen,
    which: CommandOutput = CommandOutput.last_run,
    as_ansi: bool = False,
    add_wrap_markers: bool = False,
    add_placements: bool = False,
    without_rows: int = 0,
) -> str:
    # add_placements: the ANSI text places the images of the output, for the scrollback pager, see as_text()
    # without_rows: the number of the last rows of the output left out of the text, which then ends where the text
    # of the next row is to be appended, see rows_of_text(). Requires add_wrap_markers.
    lines: list[str] = []
    search_in_pager_hist = screen.cmd_output(which, lines.append, as_ansi, add_wrap_markers, False, False, add_placements)
    if without_rows > 0:
        text = ''.join(lines)
        lines = [rows_of_text(text, 0, text.count('\r') - without_rows, as_ansi)]
    if search_in_pager_hist:
        pht = pagerhist(screen, as_ansi, add_wrap_markers, True)
        if pht:
            lines.insert(0, pht)
    for i in range(min(len(lines), 3)):
        x = lines[i]
        if x.startswith('\x1b]133;C'):
            lines[i] = x.partition('\\')[-1]
    if add_placements and as_ansi:
        lines.insert(0, screen.pager_virtual_placements())
    return ''.join(lines)


def process_remote_print(msg: memoryview) -> str:
    return replace_c0_codes_except_nl_space_tab(base64_decode(msg)).decode('utf-8', 'replace')


DECIMAL_FLOAT = re.compile(r'[+-]?(?:[0-9]+\.?[0-9]*|\.[0-9]+)(?:[eE][+-]?[0-9]+)?')


def parse_small_int(x: str) -> int | None:
    # A non-negative integer of ASCII decimal digits, None if it is not one or
    # is larger than 999, which no index in escape codes is. This avoids the
    # ValueError of int() for strings of more than 4300 digits.
    if not x.isascii() or not x.isdigit():
        return None
    x = x.lstrip('0') or '0'
    return int(x) if len(x) < 4 else None


def parse_escape_code_int(x: str) -> int | None:
    # A non-negative integer in an escape code, ASCII decimal digits that can
    # have spaces around them, None if it is not one or is larger than 999
    return parse_small_int(x.strip(' '))


def parse_escape_code_float(x: str) -> float | None:
    # A decimal floating point number in an escape code, that can have spaces
    # around it
    x = x.strip(' ')
    return float(x) if DECIMAL_FLOAT.fullmatch(x) else None


def transparent_background_color_control(cp: ColorProfile, responses: list[tuple[str, str]], index: int, key: str, sep: str, val: str) -> bool:
    # index is guaranteed to be a valid transparent background color index by
    # the caller. Returns whether the color was changed.
    if sep == '=':
        if val == '?':
            tbc = cp.get_transparent_background_color(index - 1)
            if tbc is None:
                responses.append((key, ''))
            else:
                c, opacity = tbc
                responses.append((key, f'rgb:{c.red:02x}/{c.green:02x}/{c.blue:02x}@{max(0, min(opacity, 1)):.4f}'))
        else:
            col, _, o = val.partition('@')
            # an opacity that is not a number means the opacity of the background
            if (opacity := parse_escape_code_float(o)) is None:
                opacity = -1.0
            c = to_color(col)
            if c is not None:
                cp.set_transparent_background_color(index - 1, c, opacity)
                return True
    else:
        cp.set_transparent_background_color(index - 1)
        return True
    return False


# The kitty specific keys of OSC 21, see docs/color-stack.rst. The Go code
# uses kitty_queryable_color_keys, see gen/go_code.py
kitty_tab_bar_colors = ('active_tab_foreground', 'active_tab_background', 'inactive_tab_foreground', 'inactive_tab_background')
kitty_queryable_color_keys = ('url_color', 'scrollbar_handle_color', 'scrollbar_track_color') + kitty_tab_bar_colors
kitty_queryable_colors = frozenset(kitty_queryable_color_keys)
# The colors of the tab bar of the OS window of a window, as it draws them
TabBarColors = Callable[[], dict[str, Color]]


def queryable_color(cp: ColorProfile, key: str, tab_bar_colors: TabBarColors | None = None) -> Color | None:
    # The color of one of kitty_queryable_colors as kitty draws it for the
    # window of the color profile. The scrollbar colors can be the foreground or
    # the selection background of the window, see scrollbar_color() in
    # shaders.c, the latter is None when selections are in reverse video. The
    # tab bar colors are those of the tab bar of its OS window, which set-colors
    # changes, or those of the options, if it has none.
    if key in kitty_tab_bar_colors:
        if tab_bar_colors is not None:
            return tab_bar_colors()[key]
        c: Color = getattr(get_options(), key)
        return c
    val = global_queryable_colors()[key]
    if key == 'url_color':
        return color_from_int(val)
    match val & 0xFF:
        case 0:
            return cp.default_fg
        case 1:
            return cp.highlight_bg
    return color_from_int(val >> 8)


def color_control(cp: ColorProfile, code: int, value: str | bytes | memoryview = '', tab_bar_colors: TabBarColors | None = None) -> tuple[str, bool]:
    # OSC 21, returns the payload of the reply, if any, and whether any colors
    # were changed
    if isinstance(value, (bytes, memoryview)):
        value = str(value, 'utf-8', 'replace')
    responses: list[tuple[str, str]] = []
    changed = False
    # Only printable ASCII payload allowed as it is echoed back
    value = re.sub(r'[^ -~]', '', value)

    def mark_unknown(key: str) -> None:
        # The field name is base64 encoded rather than echoed verbatim, otherwise
        # this escape code could be abused to make the terminal emit arbitrary text
        responses.append(('unknown', base64_encode(key).decode('ascii')))

    def serialize_color(c: Color | None) -> str:
        return '' if c is None else f'rgb:{c.red:02x}/{c.green:02x}/{c.blue:02x}'

    for rec in value.split(';'):
        key, sep, val = rec.partition('=')
        if not key:  # ignore empty fields, e.g. from a stray or trailing semicolon
            continue
        if key.startswith('transparent_background_color'):
            # Only respond to in-range indices, any other index is an unknown
            # field. There are 7 of these colors, as in the
            # transparent_background_colors option.
            suffix = key[len('transparent_background_color') :]
            if (index := parse_small_int(suffix)) is not None and 1 <= index <= 7:
                if transparent_background_color_control(cp, responses, index, key, sep, val):
                    changed = True
            else:
                mark_unknown(key)
            continue
        if key in kitty_queryable_colors:
            # kitty specific colors, of global options, which programs can only
            # query, setting or resetting them is ignored
            if sep == '=' and val == '?':
                responses.append((key, serialize_color(queryable_color(cp, key, tab_bar_colors))))
            continue
        attr = {
            'foreground': 'default_fg',
            'background': 'default_bg',
            'selection_background': 'highlight_bg',
            'selection_foreground': 'highlight_fg',
            'cursor': 'cursor_color',
            'cursor_text': 'cursor_text_color',
            'visual_bell': 'visual_bell_color',
        }.get(key, '')
        colnum = -1 if (n := parse_small_int(key)) is None else n
        if not attr and not 0 <= colnum <= 255:
            mark_unknown(key)
            continue

        if sep == '=':
            if val == '?':
                if attr:
                    c = getattr(cp, attr)
                    responses.append((key, serialize_color(c)))
                else:
                    c = cp.as_color((colnum << 8) | 1)
                    responses.append((key, serialize_color(c)))
            else:
                if attr:
                    if val:
                        val = val.partition('@')[0]
                        col = to_color(val)
                        if col is not None:
                            setattr(cp, attr, col)
                            changed = True
                    else:
                        with suppress(TypeError):
                            setattr(cp, attr, None)
                            changed = True
                else:
                    if 0 <= colnum <= 255:
                        if val:
                            if (col := to_color(val.partition('@')[0])) is not None:
                                cp.set_color(colnum, color_as_int(col))
                                changed = True
                        elif colnum > 15:
                            cp.set_color(colnum, NULL_COLOR_VALUE)
                            changed = True
                        else:
                            cp.reset_color(colnum)
                            changed = True
        else:
            changed = True
            if attr:
                delattr(cp, attr)
            else:
                if 0 <= colnum <= 255:
                    cp.reset_color(colnum)
    if responses:
        payload = ';'.join(f'{k}={v}' for k, v in responses)
        return f'{code};{payload}', changed
    return '', changed


def report_color_payload(code: str, col: Color) -> str:
    # The payload of the OSC reply with the 16 bit color for a query
    r, g, b = col.red, col.green, col.blue
    r |= r << 8
    g |= g << 8
    b |= b << 8
    return f'{code};rgb:{r:04x}/{g:04x}/{b:04x}'


def dynamic_color_control(cp: ColorProfile, code: int, value: str, responses: list[str]) -> bool:
    # OSC 10-12, 17, 19 and the corresponding reset codes 110-112, 117, 119. Each
    # value, separated by ;, is for the next code. The reset codes ignore their
    # values, even queries. The payloads of the replies to queries are added to
    # responses. Returns whether any colors were changed.
    dirtied = False

    def change(which: DynamicColor, val: str) -> None:
        # An empty value resets the color, a value that is not a color is ignored
        nonlocal dirtied
        if val:
            if (v := to_color(val)) is None:
                return
            setattr(cp, which.name, v)
        else:
            delattr(cp, which.name)
        dirtied = True

    for val in value.split(';'):
        w = DYNAMIC_COLOR_CODES.get(code)
        if w is not None:
            if val == '?' and code < 100:
                responses.append(report_color_payload(str(code), getattr(cp, w.name) or Color()))
            else:
                change(w, '' if code >= 100 else val)
        code += 1
    return dirtied


def color_table_control(cp: ColorProfile, code: int, value: str, responses: list[str]) -> bool:
    # OSC 4 and 104, the payloads of the replies to queries are added to
    # responses. Returns whether the screen needs to be redrawn.
    def parse_color_set(raw: str) -> Generator[tuple[int, int | None], None, None]:
        parts = raw.split(';')
        lp = len(parts)
        if lp % 2 != 0:
            return
        for c_, spec in [parts[i : i + 2] for i in range(0, len(parts), 2)]:
            if (c := parse_escape_code_int(c_)) is None or c > 255:
                continue
            if spec == '?':
                yield c, None
            elif (q := to_color(spec)) is not None:
                yield c, color_as_int(q)

    if code == 4:
        changed = False
        for c, val in parse_color_set(value):
            if val is None:  # color query
                qc = cp.as_color((c << 8) | 1)
                assert qc is not None
                responses.append(report_color_payload(f'4;{c}', qc))
            else:
                changed = True
                cp.set_color(c, val)
        return changed
    if code == 104:
        if not value.strip():
            cp.reset_color_table()
        else:
            for x in value.split(';'):
                if (y := parse_escape_code_int(x)) is not None and y <= 255:
                    cp.reset_color(y)
        return True
    return False


def da1(opts: Options) -> str:
    ans = '?62;'
    if 'write-clipboard' in opts.clipboard_control:
        # see https://github.com/contour-terminal/vt-extensions/blob/master/clipboard-extension.md
        ans += '52;'
    return ans + 'c'


class EdgeWidths:
    left: float | None
    top: float | None
    right: float | None
    bottom: float | None

    def __init__(self, serialized: dict[str, float | None] | None = None):
        if serialized is not None:
            self.left = serialized['left']
            self.right = serialized['right']
            self.top = serialized['top']
            self.bottom = serialized['bottom']
        else:
            self.left = self.top = self.right = self.bottom = None

    def serialize(self) -> dict[str, float | None]:
        return {'left': self.left, 'right': self.right, 'top': self.top, 'bottom': self.bottom}

    def copy(self) -> 'EdgeWidths':
        return EdgeWidths(self.serialize())

    def as_launch_args(self, prefix: str = 'padding') -> Iterator[str]:
        if self.left is not None:
            yield f'--spacing={prefix}-left={self.left}'
        if self.right is not None:
            yield f'--spacing={prefix}-right={self.right}'
        if self.top is not None:
            yield f'--spacing={prefix}-top={self.top}'
        if self.bottom is not None:
            yield f'--spacing={prefix}-bottom={self.bottom}'


class GlobalWatchers:
    def __init__(self) -> None:
        self.options_spec: dict[str, str] | None = None
        self.ans = Watchers()
        self.extra = ''

    def __call__(self) -> Watchers:
        raw_spec = get_options().watcher
        if raw_spec == self.options_spec:
            return self.ans
        spec = raw_spec.copy()
        if self.extra:
            spec[self.extra] = self.extra
        if spec:
            # Importing launch is slow, so do it only when there are watchers
            from .launch import load_watch_modules

            ans = load_watch_modules(spec.keys())
            self.ans = Watchers() if ans is None else ans
        else:
            self.ans = Watchers()
        self.options_spec = raw_spec.copy()
        return self.ans

    def set_extra(self, extra: str) -> None:
        if extra != self.extra:
            self.extra = extra
            self.options_spec = None


global_watchers = GlobalWatchers()


class Window:
    window_custom_type: str = ''
    is_resize_overlay: bool = False
    overlay_type = OverlayType.transient
    initial_ignore_focus_changes: bool = False
    initial_ignore_focus_changes_context_manager_in_operation: bool = False
    creation_spec: WindowCreationSpec | None = None
    created_in_session_name: str = ''
    serialized_id: int = 0
    show_title_bar: bool = False  # must be set before calling set_geometry
    is_drag_target: bool = False  # highlight this window's title bar as a drop target
    child_died: bool = False
    is_connect_placeholder: bool = False  # see StartupConnect.ensure_placeholder()
    # Set when the user confirmed closing this window or its tab
    close_confirmed: bool = False
    # Set when this window is going to be closed by kitty, see Boss.mark_window_for_close()
    marked_for_close: bool = False
    child_exit_status: int = 0
    child_exit_code: int = 0

    @classmethod
    @contextmanager
    def set_ignore_focus_changes_for_new_windows(cls, value: bool = True) -> Generator[None, None, None]:
        if cls.initial_ignore_focus_changes_context_manager_in_operation:
            yield
        else:
            orig, cls.initial_ignore_focus_changes = cls.initial_ignore_focus_changes, value
            cls.initial_ignore_focus_changes_context_manager_in_operation = True
            try:
                yield
            finally:
                cls.initial_ignore_focus_changes = orig
                cls.initial_ignore_focus_changes_context_manager_in_operation = False

    def __init__(
        self,
        tab: TabType,
        child: ChildType,
        args: CLIOptions,
        override_title: str | None = None,
        copy_colors_from: Optional['Window'] = None,
        watchers: Watchers | None = None,
        allow_remote_control: bool = False,
        remote_control_passwords: dict[str, Sequence[str]] | None = None,
    ):
        if watchers:
            self.watchers = watchers
            self.watchers.add(global_watchers())
        else:
            self.watchers = global_watchers().copy()
        self.keys_redirected_till_ready_from: int = 0
        self.last_focused_at = 0.0
        self.is_focused: bool = False
        self.progress = Progress()
        self.program_status = ProgramStatus()
        self.clear_progress_timer: int = 0
        self.last_resized_at = 0.0
        self.started_at = monotonic()
        self.created_at = time_ns()
        self.current_remote_data: list[str] = []
        self.edit_handshake: 'EditHandshake | None' = None
        self.connect_handshake: 'ConnectHandshake | None' = None
        self.old_edit_protocol_reported = False
        self.current_mouse_event_button = 0
        self.current_clipboard_read_ask: bool | None = None
        self.last_cmd_output_start_time = 0.0
        self.last_cmd_end_notification: tuple[int, 'OnlyWhen'] | None = None
        self.open_url_handler: 'OpenUrlHandler' = None
        # The window whose text this one shows, such as a history pager, and the
        # domain on another computer that window is in, see window_for_files()
        self.text_source_window_id = 0
        self.text_source_domain = ''
        self.last_cmd_cmdline = ''
        # The programs, transmission media and option values reported because of harden_graphics_protocol
        # and when the program using each medium was last looked up
        self.unverified_image_reports: set[tuple[str, str, str]] = set()
        self.unverified_image_checks: dict[str, float] = {}
        self.unverified_image_media_block_reported = False
        self.last_cmd_exit_status = 0
        self.actions_on_close: list[Callable[['Window'], None]] = []
        # Like actions_on_close, but they only report on the window to whoever
        # launched it, so unlike actions_on_close they do not prevent the window
        # from being serialized, see launch()
        self.reporting_actions_on_close: list[Callable[['Window'], None]] = []
        # The token the run-shell kitten reports the exit of the program
        # launched with --hold with, and the callback for the wait status of the
        # program, see launch()
        self.on_held_program_exit: tuple[bytes, Callable[[int], None]] | None = None
        self.actions_on_focus_change: list[Callable[['Window', bool], None]] = []
        self.actions_on_removal: list[Callable[['Window'], None]] = []
        self.current_marker_spec: tuple[str, str | tuple[tuple[int, str], ...]] | None = None
        self.kitten_result_processors: list[Callable[['Window', Any], None]] = []
        self.child_is_launched = False
        self.restored_scrollback = b''
        self.last_reported_pty_size = (-1, -1, -1, -1)
        self._pause_resize_notifications_to_child: tuple[int, int, int, int] | None = None
        self.needs_attention = False
        # A popup that keeps the focus, and gets all the input to its OS
        # window, while its tab is active, until it is closed
        self.is_modal_popup = False
        # One of the popups kitty uses for confirmations, choices and
        # questions, see Boss.run_kitten_with_metadata()
        self.is_kitty_popup = False
        # The number of remaining steps of the flashing of the border, see flash_border()
        self.border_flash_steps = 0
        self.border_flash_timer_id: int | None = None
        self.activation_token_request_pending = False
        self.open_url_invalid_request_logged = False
        self.activation_token_invalid_request_logged = False
        self.ignore_focus_changes = self.initial_ignore_focus_changes
        self.child = child
        self.override_title = override_title
        self.default_title = os.path.basename(child.argv[0] or appname)
        self.child_title = self.default_title
        self.title_stack: Deque[str] = deque(maxlen=10)
        self.user_vars: dict[str, str] = {}
        self.id: int = add_window(tab.os_window_id, tab.id, self.title)
        if not self.id:
            raise Exception(f'No tab with id: {tab.id} in OS Window: {tab.os_window_id} was found, or the window counter wrapped')
        self.clipboard_request_manager = ClipboardRequestManager(self.id)
        self.margin = EdgeWidths()
        self.padding = EdgeWidths()
        self.kitten_result: dict[str, Any] | None = None
        self.tab_id = tab.id
        self.os_window_id = tab.os_window_id
        self.tabref: Callable[[], TabType | None] = weakref.ref(tab)
        self.destroyed = False
        self.geometry: WindowGeometry = WindowGeometry(0, 0, 0, 0, 0, 0)
        self.fixed_screen_size: tuple[int, int] | None = None
        # The part of geometry in which the screen is drawn, without the title bar, if any
        self.render_geometry: WindowGeometry = self.geometry
        self._title_bar_screen: Any = None
        self.needs_layout = True
        self.is_visible_in_layout: bool = True
        cell_width, cell_height = cell_size_for_window(self.os_window_id)
        opts = get_options()
        self.screen: Screen = Screen(self, 24, 80, opts.scrollback_lines, cell_width, cell_height, self.id)
        self.screen.track_activity = bool(opts.tab_activity_symbol)
        self.session_color_schemes = SessionColorSchemes()
        if copy_colors_from is not None:
            self.screen.copy_colors_from(copy_colors_from.screen)
            self.session_color_schemes.copy_from(copy_colors_from.session_color_schemes)
        # The domain whose colors are shown, that of the window colors are copied from, for example,
        # for overlays, unless this window is in a domain
        self.color_domain = child.domain_address or (copy_colors_from.color_domain if copy_colors_from is not None else '')
        if self.color_domain:
            self.apply_domain_colors(notify_on_bg_change=False)
        self.remote_control_passwords = remote_control_passwords
        self.allow_remote_control = allow_remote_control
        self.scroll_animation = ScrollAnimation()

    def remote_control_allowed(self, pcmd: dict[str, Any], extra_data: dict[str, Any]) -> bool:
        if not self.allow_remote_control:
            return False
        from .remote_control import remote_control_allowed

        return remote_control_allowed(pcmd, self.remote_control_passwords, self, extra_data)

    @property
    def file_transmission_control(self) -> 'FileTransmission':
        ans: Optional['FileTransmission'] = getattr(self, '_file_transmission', None)
        if ans is None:
            from .file_transmission import FileTransmission

            ans = self._file_transmission = FileTransmission(self.id)
        return ans

    def on_dpi_change(self, font_sz: float) -> None:
        self.update_effective_padding()

    def change_tab(self, tab: TabType) -> None:
        self.tab_id = tab.id
        self.os_window_id = tab.os_window_id
        self.tabref = weakref.ref(tab)

    def uses_single_window_spacing(self) -> bool:
        """
        True if this window uses the single window margin and padding. Floating
        windows never do, so that their size does not depend on the number of
        windows in the tab they are in, and OS window floats have the same size
        in every tab.
        """
        tab = self.tabref()
        return tab is not None and tab.has_single_window_visible() and not tab.windows.is_in_float(self)

    def effective_margin(self, edge: EdgeLiteral) -> int:
        q = getattr(self.margin, edge)
        if q is not None:
            return pt_to_px(q, self.os_window_id)
        return self.default_margin(edge)

    def default_margin(self, edge: EdgeLiteral) -> int:
        "The margin from the options, ignoring any margin set for this window specifically"
        opts = get_options()
        is_single_window = self.uses_single_window_spacing()
        if is_single_window:
            q = getattr(opts.single_window_margin_width, edge)
            if q > -0.1:
                return pt_to_px(q, self.os_window_id)
        q = getattr(opts.window_margin_width, edge)
        return pt_to_px(q, self.os_window_id)

    def effective_padding(self, edge: EdgeLiteral) -> int:
        ans = self.configured_padding(edge)
        tab = self.tabref()
        if tab is not None and (group := tab.windows.float_for_window_id(self.id)) is not None:
            # Floating windows with rounded corners need some padding to keep their cells inside their border
            ans = max(ans, group.float_corner_padding())
        return ans

    def configured_padding(self, edge: EdgeLiteral) -> int:
        "The padding from the options or set for this window specifically"
        q = getattr(self.padding, edge)
        if q is not None:
            return pt_to_px(q, self.os_window_id)
        opts = get_options()
        is_single_window = self.uses_single_window_spacing()
        if is_single_window:
            q = getattr(opts.single_window_padding_width, edge)
            if q > -0.1:
                return pt_to_px(q, self.os_window_id)
        q = getattr(opts.window_padding_width, edge)
        return pt_to_px(q, self.os_window_id)

    def update_effective_padding(self) -> None:
        set_window_padding(
            self.os_window_id,
            self.tab_id,
            self.id,
            self.effective_padding('left'),
            self.effective_padding('top'),
            self.effective_padding('right'),
            self.effective_padding('bottom'),
        )

    def patch_edge_width(self, which: str, edge: EdgeLiteral, val: float | None) -> None:
        q = self.padding if which == 'padding' else self.margin
        setattr(q, edge, val)
        if q is self.padding:
            self.update_effective_padding()

    def effective_border(self) -> int:
        val, unit = get_options().window_border_width
        if unit == 'pt':
            val = max(1 if val > 0 else 0, pt_to_px(val, self.os_window_id))
        else:
            val = round(val)
        return int(val)

    def apply_options(self, is_active: bool) -> None:
        self.update_effective_padding()
        self.screen.track_activity = bool(get_options().tab_activity_symbol)
        self.screen.color_profile.reload_from_opts()

    @property
    def title(self) -> str:
        ans = self.override_title or self.child_title
        return _('[read-only] {}').format(ans) if self.child.is_read_only else ans

    def __repr__(self) -> str:
        return f'Window(title={self.title}, id={self.id})'

    @property
    def overlay_parent(self) -> Optional['Window']:
        tab = self.tabref()
        if tab is None:
            return None
        return tab.overlay_parent(self)

    @property
    def effective_session_name(self) -> str:
        """
        The session this window belongs to: the one it was created in, or else the one its tab was created in.
        OS window docks and floats move between the tabs of their OS window, so they do not belong to the session of a tab.
        """
        if self.created_in_session_name:
            return self.created_in_session_name
        tab = self.tabref()
        if tab is None or tab.windows.is_in_os_window_scope(self):
            return ''
        return tab.created_in_session_name

    @property
    def current_colors(self) -> dict[str, int | None | tuple[tuple[Color, float], ...]]:
        return self.screen.color_profile.as_dict()

    @property
    def at_prompt(self) -> bool:
        return self.screen.cursor_at_prompt()

    @property
    def has_running_program(self) -> bool:
        return not self.at_prompt and not self.child.has_ended

    def matches(self, field: str, pat: MatchPatternType, active_session: str, most_recent_session: str) -> bool:
        if isinstance(pat, tuple):
            if field == 'env':
                return key_val_matcher(self.child.environ.items(), *pat)
            if field == 'var':
                return key_val_matcher(self.user_vars.items(), *pat)
            return False

        if field in ('id', 'window_id'):
            return pat.pattern == str(self.id)
        if field == 'pid':
            return pat.pattern == str(self.child.root_pid)
        if field == 'title':
            return pat.search(self.override_title or self.child_title) is not None
        if field in 'cwd':
            return pat.search(self.child.current_cwd or self.child.cwd) is not None
        if field == 'cmdline':
            for x in self.child.cmdline:
                if pat.search(x) is not None:
                    return True
            return False
        if field == 'domain':
            from .domains import names_of_domain

            address = self.child.domain_address
            return any(pat.search(x) is not None for x in (address, *names_of_domain(address)))
        if field == 'session':
            # Windows created in no session can belong to the session of their tab
            session_name = self.effective_session_name
            match pat.pattern:
                case '.':
                    return session_name == active_session
                case '~':
                    return session_name == active_session or session_name == most_recent_session

            return pat.search(session_name) is not None
        return False

    def matches_query(
        self,
        field: str,
        query: str,
        active_tab: TabType | None = None,
        self_window: Optional['Window'] = None,
        active_session: str = '',
        most_recent_session: str = '',
    ) -> bool:
        if field in ('num', 'recent'):
            if active_tab is not None:
                try:
                    q = int(query)
                except Exception:
                    return False
                with suppress(Exception):
                    if field == 'num':
                        return active_tab.get_nth_window(q) is self
                    return active_tab.nth_active_window_id(q) == self.id
            return False
        if field == 'state':
            if query == 'active':
                tab = self.tabref()
                return tab is not None and tab.active_window is self
            if query == 'focused':
                return active_tab is not None and self is active_tab.active_window and last_focused_os_window_id() == self.os_window_id
            if query == 'needs_attention':
                return self.needs_attention
            if query == 'parent_active':
                tab = self.tabref()
                if tab is not None:
                    tm = tab.tab_manager_ref()
                    return tm is not None and tm.active_tab is tab
                return False
            if query == 'parent_focused':
                return active_tab is not None and self.tabref() is active_tab and last_focused_os_window_id() == self.os_window_id
            if query == 'focused_os_window':
                return last_focused_os_window_id() == self.os_window_id
            if query == 'self':
                return self is self_window
            if query == 'overlay_parent':
                return self_window is not None and self is self_window.overlay_parent
            if query == 'visible':
                # Shown on screen: visible in the layout of its tab, which is the active tab of its OS window
                tab = self.tabref()
                if tab is None or not self.is_visible_in_layout:
                    return False
                tm = tab.tab_manager_ref()
                return tm is not None and tm.active_tab is tab
            if query in ('floating', 'hidden'):
                tab = self.tabref()
                if tab is None or (group := tab.windows.float_for_window_id(self.id)) is None or group.floating is None:
                    return False
                return query == 'floating' or group.floating.hidden
            return False
        if field == 'neighbor':
            t = get_boss().active_tab
            if t is None:
                return False
            gid: int | None = None
            if query == 'left':
                gid = t.neighboring_group_id('left')
            elif query == 'right':
                gid = t.neighboring_group_id('right')
            elif query == 'top':
                gid = t.neighboring_group_id('top')
            elif query == 'bottom':
                gid = t.neighboring_group_id('bottom')
            return gid is not None and t.windows.active_window_in_group_id(gid) is self

        pat = compile_match_query(query, field not in ('env', 'var'))
        return self.matches(field, pat, active_session, most_recent_session)

    def set_visible_in_layout(self, val: bool) -> None:
        val = bool(val)
        if val is not self.is_visible_in_layout:
            self.is_visible_in_layout = val
            update_window_visibility(self.os_window_id, self.tab_id, self.id, val)
            if val:
                self.refresh()

    def refresh(self, reload_all_gpu_data: bool = False) -> None:
        self.screen.mark_as_dirty()
        if reload_all_gpu_data:
            self.screen.reload_all_gpu_data()
        wakeup_io_loop()
        wakeup_main_loop()

    def pause_resize_notifications_to_child(self, pause: bool = True) -> None:
        if pause:
            if self._pause_resize_notifications_to_child is None:
                self._pause_resize_notifications_to_child = -1, -1, -1, -1
        else:
            p, self._pause_resize_notifications_to_child = self._pause_resize_notifications_to_child, None
            if p and p[0] > 0:
                if self.resize_child(p):
                    update_ime_position_for_window(self.id, True)

    def resize_child(self, current_pty_size: tuple[int, int, int, int]) -> bool:
        boss = get_boss()
        self.child.resize(boss.child_monitor, self.id, current_pty_size)
        self.last_resized_at = monotonic()
        self.last_reported_pty_size = current_pty_size
        self.notify_child_of_resize()
        update_ime_position = False
        if not self.child_is_launched:
            if self.restored_scrollback:
                # The screen now has its actual size, so restored lines are wrapped correctly, and the child cannot produce any
                # output until it is marked as ready, so the restored output comes before it.
                data, self.restored_scrollback = self.restored_scrollback, b''
                try:
                    self.screen.restore_scrollback(data)
                except Exception:
                    import traceback

                    log_error('Failed to restore the scrollback with error:\n' + traceback.format_exc())
            self.child.mark_terminal_ready()
            self.child_is_launched = True
            update_ime_position = True
            if boss.args.debug_rendering:
                now = monotonic()
                print(f'[{now:.3f}] Child launched', file=sys.stderr)
        elif boss.args.debug_rendering:
            print(f'[{monotonic():.3f}] SIGWINCH sent to child in window: {self.id} with size: {current_pty_size}', file=sys.stderr)
        return update_ime_position

    def set_fixed_screen_size(self, size: tuple[int, int] | None) -> None:
        """Make the screen have the specified number of lines and columns, no matter the
        size of the window. If it does not fit, only the part with the cursor is shown."""
        if size != self.fixed_screen_size:
            self.fixed_screen_size = size
            self.set_geometry(self.geometry)

    def set_geometry(self, new_geometry: WindowGeometry) -> None:
        if self.destroyed:
            return
        # Determine if we need a title bar and compute adjusted dimensions
        opts = get_options()
        position = opts.window_title_bar
        show_tb = self.show_title_bar and new_geometry.ynum > 1

        if show_tb:
            render_ynum = new_geometry.ynum - 1
            cell_width, cell_height = cell_size_for_window(self.os_window_id)
            if position == 'top':
                render_top = new_geometry.top + cell_height
                render_bottom = new_geometry.bottom
                tb_top = new_geometry.top
                tb_bottom = new_geometry.top + cell_height
            else:
                render_top = new_geometry.top
                render_bottom = new_geometry.bottom - cell_height
                tb_top = new_geometry.bottom - cell_height
                tb_bottom = new_geometry.bottom
        else:
            render_ynum = new_geometry.ynum
            render_top = new_geometry.top
            render_bottom = new_geometry.bottom

        lines, columns = self.fixed_screen_size or (render_ynum, new_geometry.xnum)
        if self.needs_layout or columns != self.screen.columns or lines != self.screen.lines:
            self.screen.resize(max(0, lines), max(0, columns))
            self.needs_layout = False
            # the rows of the screen given to a live scrollback pager changed
            wake_live_feeds(self.id)
            call_watchers(weakref.ref(self), 'on_resize', {'old_geometry': self.geometry, 'new_geometry': new_geometry})
        lines, columns = (self.screen.lines, self.screen.columns) if self.fixed_screen_size is None else (max(1, render_ynum), max(1, new_geometry.xnum))
        current_pty_size = (lines, columns, max(0, new_geometry.right - new_geometry.left), max(0, render_bottom - render_top))
        update_ime_position = False
        if current_pty_size != self.last_reported_pty_size:
            if self._pause_resize_notifications_to_child is None:
                update_ime_position = self.resize_child(current_pty_size)
            else:
                self._pause_resize_notifications_to_child = current_pty_size
        else:
            mark_os_window_dirty(self.os_window_id)

        # Store original geometry for borders/padding calculations
        self.geometry = g = new_geometry
        self.render_geometry = g._replace(top=render_top, bottom=render_bottom)
        content_right, content_bottom = g.right, render_bottom
        if self.fixed_screen_size is not None:
            # the rest of the window is blank
            cell_width, cell_height = cell_size_for_window(self.os_window_id)
            content_right = min(content_right, g.left + self.screen.columns * cell_width)
            content_bottom = min(content_bottom, render_top + self.screen.lines * cell_height)
        # Set C-side render data with adjusted top/bottom for content area
        set_window_render_data(
            self.os_window_id,
            self.tab_id,
            self.id,
            self.screen,
            g.left,
            render_top,
            content_right,
            content_bottom,
            g.spaces.left,
            g.spaces.top,
            g.spaces.right + g.right - content_right,
            g.spaces.bottom + render_bottom - content_bottom,
            g.compensatory.left,
            g.compensatory.top,
            g.compensatory.right + g.right - content_right,
            g.compensatory.bottom + render_bottom - content_bottom,
            self.fixed_screen_size is not None,
        )
        self.update_effective_padding()

        # Handle title bar screen
        if show_tb:
            if self._title_bar_screen is None:
                from .window_title_bar import WindowTitleBarScreen

                self._title_bar_screen = WindowTitleBarScreen(cell_width, cell_height)
            tb_geom = WindowGeometry(
                left=g.left,
                top=tb_top,
                right=g.right,
                bottom=tb_bottom,
                xnum=0,
                ynum=1,
            )
            self._title_bar_screen.layout(tb_geom, cell_width)
            set_window_title_bar_render_data(
                self.os_window_id,
                self.tab_id,
                self.id,
                self._title_bar_screen.screen,
                tb_geom.left,
                tb_geom.top,
                tb_geom.right,
                tb_geom.bottom,
            )
        elif self._title_bar_screen is not None:
            # Clear title bar render data
            set_window_title_bar_render_data(
                self.os_window_id,
                self.tab_id,
                self.id,
                self._title_bar_screen.screen,
                0,
                0,
                0,
                0,
            )
            self._title_bar_screen = None

        if update_ime_position:
            update_ime_position_for_window(self.id, True)

    def update_title_bar(self, is_active: bool = False) -> None:
        if (pts := self._title_bar_screen) is None:
            return
        from .progress import ProgressState
        from .window_title_bar import WindowTitleData

        progress_percent = ''
        if self.progress.state is not ProgressState.unset:
            if self.progress.state is ProgressState.indeterminate:
                progress_percent = '[…] '
            elif self.progress.percent > 0:
                progress_percent = f'[{self.progress.percent}%] '

        has_activity = self.has_activity_since_last_focus

        data = WindowTitleData(
            title=self.title or '',
            is_active=is_active or self.is_drag_target,
            window_id=self.id,
            tab_id=self.tab_id,
            needs_attention=self.needs_attention,
            has_activity_since_last_focus=has_activity,
        )
        # If template evaluates to empty string, zero title bar geometry to hide it
        if pts.render(data, progress_percent):
            g = pts.geometry
            set_window_title_bar_render_data(
                self.os_window_id,
                self.tab_id,
                self.id,
                pts.screen,
                g.left,
                g.top,
                g.right,
                g.bottom,
            )
        else:
            set_window_title_bar_render_data(
                self.os_window_id,
                self.tab_id,
                self.id,
                pts.screen,
                0,
                0,
                0,
                0,
            )

    def close(self) -> None:
        get_boss().mark_window_for_close(self)

    @ac(
        'misc',
        """
        Send the specified text to the active window

        See :sc:`send_text <send_text>` for details.
        """,
    )
    def send_text(self, *args: str) -> bool:
        mode = keyboard_mode_name(self.screen)
        required_mode_, text = args[-2:]
        required_mode = frozenset(required_mode_.split(','))
        if not required_mode & {mode, 'all'}:
            return True
        if not text:
            return True
        self.write_to_child(text)
        return False

    @ac(
        'misc',
        """
        Send the specified keys to the active window.
        Note that the key will be sent only if the current keyboard mode of the program running in the terminal supports it.
        Both key press and key release are sent. First presses for all specified keys and then releases in reverse order.
        To send a pattern of press and release for multiple keys use the :ac:`combine` action. For example::

            map f1 send_key ctrl+x alt+y
            map f1 combine : send_key ctrl+x : send_key alt+y
    """,
    )
    def send_key(self, *args: str) -> bool:
        from .options.utils import parse_shortcut

        km = get_options().kitty_mod
        passthrough = True
        events = []
        prev = ''
        for human_key in args:
            sk = parse_shortcut(human_key)
            if sk.is_native:
                raise ValueError(f'Native key codes not allowed in send_key: {human_key}')
            sk = sk.resolve_kitty_mod(km)
            events.append(KeyEvent(key=sk.key, mods=sk.mods, action=GLFW_REPEAT if human_key == prev else GLFW_PRESS))
            prev = human_key
        scroll_needed = False
        for ev in events + [KeyEvent(key=x.key, mods=x.mods, action=GLFW_RELEASE) for x in reversed(events)]:
            enc = self.encoded_key(ev)
            if enc:
                self.write_to_child(enc)
                if ev.action != GLFW_RELEASE and not is_modifier_key(ev.key):
                    scroll_needed = True
                passthrough = False
        if scroll_needed:
            self.scroll_end()
        return passthrough

    def send_key_sequence(self, *keys: KeyEvent, synthesize_release_events: bool = True) -> None:
        for key in keys:
            enc = self.encoded_key(key)
            if enc:
                self.write_to_child(enc)
            if synthesize_release_events and key.action != GLFW_RELEASE:
                rkey = KeyEvent(key=key.key, mods=key.mods, action=GLFW_RELEASE)
                enc = self.encoded_key(rkey)
                if enc:
                    self.write_to_child(enc)

    @ac('debug', 'Show a dump of the current lines in the scrollback + screen with their line attributes')
    def dump_lines_with_attrs(self, which_screen: Literal['main', 'alternate', 'current'] = 'current') -> None:
        strings: list[str] = []
        ws = 0 if which_screen == 'main' else (1 if which_screen == 'alternate' else -1)
        self.screen.dump_lines_with_attrs(strings.append, ws)
        text = ''.join(strings)
        get_boss().display_scrollback(self, text, title='Dump of lines', report_cursor=False)

    def write_to_child(self, data: str | bytes | memoryview) -> None:
        if data and not self.child.is_read_only:
            if isinstance(data, str):
                data = data.encode('utf-8')
            if get_boss().child_monitor.needs_write(self.id, data) is not True and not self.child.is_disconnected:
                log_error(f'Failed to write to child {self.id} as it does not exist')

    def write_reply_to_child(self, data: str) -> bool:
        """
        For replies that can be larger than the write buffer limit. Must not be
        used for replies that any output can cause. Returns False if the reply
        should be sent again later, as the program has not read earlier ones.
        """
        if self.child.is_read_only or self.child.is_disconnected:
            return True
        return get_boss().child_monitor.needs_write_reply(self.id, data.encode('utf-8'))

    def match_state_changed(self) -> None:
        # The --when-focus-on condition of a pending shortcut can depend on it.
        # Deferred as this window may still be under construction.
        if get_options().multi_key_hint_delay >= 0:
            get_boss().mappings.defer_key_hint_sync()

    def title_updated(self) -> None:
        self.match_state_changed()
        update_window_title(self.os_window_id, self.tab_id, self.id, self.title)
        t = self.tabref()
        if t is not None:
            t.title_changed(self)

    def set_title(self, title: str | None) -> None:
        if title:
            title = sanitize_title(title)
        self.override_title = title or None
        self.call_watchers(self.watchers.on_title_change, {'title': self.title, 'from_child': False})
        self.title_updated()

    @ac(
        'win',
        """
        Change the title of the active window interactively, by typing in the new title.
        If you specify an argument to this action then that is used as the title instead of asking for it.
        Use the empty string ("") to reset the title to default. Use a space (" ") to indicate that the
        prompt should not be pre-filled. For example::

            # interactive usage
            map f1 set_window_title
            # set a specific title
            map f2 set_window_title some title
            # reset to default
            map f3 set_window_title ""
            # interactive usage without prefilled prompt
            map f3 set_window_title " "
        """,
    )
    def set_window_title(self, title: str | None = None) -> None:
        if title is not None and title not in ('" "', "' '"):
            if title in ('""', "''"):
                title = ''
            self.set_title(title)
            return
        prefilled = self.override_title or self.child_title
        if title in ('" "', "' '"):
            prefilled = ''
        get_boss().get_line(
            _('Enter the new title for this window below. An empty title will cause the default title to be used.'),
            self.set_title,
            window=self,
            initial_value=prefilled,
            window_title=_('Rename window'),
        )

    def set_user_var(self, key: str, val: str | bytes | None) -> None:
        key = sanitize_control_codes(key).replace('\n', ' ')
        self.user_vars.pop(key, None)  # ensure key will be newest in user_vars even if already present
        if len(self.user_vars) > 64:  # dont store too many user vars
            oldest_key = next(iter(self.user_vars))
            self.user_vars.pop(oldest_key)
        if val is not None:
            if isinstance(val, bytes):
                val = val.decode('utf-8', 'replace')
            self.user_vars[key] = val = sanitize_control_codes(val).replace('\n', ' ')
            self.call_watchers(self.watchers.on_set_user_var, {'key': key, 'value': val})
        else:
            self.call_watchers(self.watchers.on_set_user_var, {'key': key, 'value': None})
        if self.child.domain_address:
            get_boss().domains.on_layout_change()
        self.match_state_changed()

    # screen callbacks {{{

    def osc_1337(self, raw_data: str) -> None:
        for record in raw_data.split(';'):
            key, _, val = record.partition('=')
            if key == 'SetUserVar':
                ukey, has_equal, uval = val.partition('=')
                self.set_user_var(ukey, (base64_decode(uval) if uval else b'') if has_equal == '=' else None)

    def desktop_notify(self, osc_code: int, raw_datab: memoryview) -> None:
        raw_data = str(raw_datab, 'utf-8', 'replace')
        if osc_code == 1337:
            self.osc_1337(raw_data)
        if osc_code == 777:
            if not raw_data.startswith('notify;'):
                log_error(f'Ignoring unknown OSC 777: {raw_data}')
                return  # unknown OSC 777
            raw_data = raw_data[len('notify;') :]
        if osc_code == 9 and raw_data.startswith('4;'):
            # This is probably the ConEmu "progress reporting" conflicting
            # implementation which sadly some thoughtless people have
            # implemented in unix CLI programs.
            # See for example: https://github.com/kovidgoyal/kitty/issues/8011
            try:
                parts = tuple(map(int, raw_data[2:].rstrip(';').split(';')))
            except ValueError:
                log_error(f'Ignoring malformed OSC 9;4 progress report: {raw_data!r}')
                return
            self.progress.update(*parts[:2])
            self.screen.set_progress(self.progress.state.value, self.progress.percent)
            if (tab := self.tabref()) is not None:
                tab.update_progress()
            self.clear_progress_if_needed()
            return
        if osc_code == 9 and is_conemu_osc9_command(raw_data):
            # Other ConEmu OSC 9 sub-commands (9;9 cwd reporting is handled in the parser)
            log_error(f'Ignoring unsupported ConEmu OSC 9 command: {raw_data[:64]!r}')
            return
        if self.child.is_read_only:
            return  # the kitty that controls the window notifies the user
        get_boss().notification_manager.handle_notification_cmd(self.id, osc_code, raw_data)

    @ignored_when_read_only
    def on_unverified_image_medium(self, medium: str) -> None:
        """A program displayed an image using t=f, t=t or t=s or was prevented from doing so, see harden_graphics_protocol"""
        now = monotonic()
        # Finding the program is slow and programs can display many images a second
        if (last := self.unverified_image_checks.get(medium)) is not None and now - last < UNVERIFIED_IMAGE_BANNER_DURATION:
            return
        self.unverified_image_checks[medium] = now
        if len(self.unverified_image_reports) >= MAX_UNVERIFIED_IMAGE_REPORTS:
            return
        cmdline = self.child.foreground_cmdline
        cmdlines = [list(p['cmdline']) for p in self.child.foreground_processes if p['cmdline']] or [cmdline]
        for q in cmdlines:
            if q and os.path.basename(q[0]) == 'ssh':
                cmdline = q  # the actual program is not known
                break
        program = sanitize_cmdline_arg(os.path.basename(cmdline[0]) if cmdline else '')[:32] or _('A program')
        opts = get_options()
        if (key := (program, medium, opts.harden_graphics_protocol)) in self.unverified_image_reports:
            return
        self.unverified_image_reports.add(key)
        running = ' and '.join(shlex.join(map(sanitize_cmdline_arg, q)) for q in cmdlines)
        blocked = are_unverified_images_blocked(opts)
        log_error(
            f'{"Blocked" if blocked else "Allowed"} an image sent with the insecure t={medium} transmission medium in window {self.id} by:'
            f' {running[:1024] or program}. The program should use t={medium.upper()} instead,'
            ' see harden_graphics_protocol in the kitty documentation'
        )
        if opts.harden_graphics_protocol.startswith('warn-'):
            fmt = (
                _('{0}: blocked insecure image transfer (t={1}), see harden_graphics_protocol')
                if blocked
                else _('{0}: used insecure image transfer (t={1}), see harden_graphics_protocol')
            )
            show_window_banner(self.os_window_id, self.tab_id, self.id, fmt.format(program, medium), UNVERIFIED_IMAGE_BANNER_DURATION)

    @ignored_when_read_only
    def on_unverified_image_media_blocked(self) -> None:
        """Loading images with t=f, t=t or t=s failed so often that they are now blocked, as that is how a program searches for files"""
        if self.unverified_image_media_block_reported:
            return
        self.unverified_image_media_block_reported = True
        cmdline = self.child.foreground_cmdline
        program = sanitize_cmdline_arg(os.path.basename(cmdline[0]) if cmdline else '')[:32] or _('A program')
        log_error(
            f'Too many images sent with the insecure t=f, t=t or t=s transmission media failed to load in window {self.id}, the last one from: {program}.'
            ' These media are blocked in this window until the terminal is reset with the clear_terminal action,'
            ' as such failures tell programs which files exist'
        )
        show_window_banner(
            self.os_window_id,
            self.tab_id,
            self.id,
            _('{}: too many failed image transfers, file transfer of images is blocked until you reset the terminal').format(program),
            UNVERIFIED_IMAGE_BANNER_DURATION,
        )

    def clear_progress_if_needed(self, timer_id: int | None = None) -> None:
        # Clear stuck or completed progress
        if timer_id is not None:  # this is a timer callback
            self.clear_progress_timer = 0
        if self.progress.clear_progress():
            if hasattr(self, 'screen'):
                self.screen.set_progress(0, 0)
            if (tab := self.tabref()) is not None:
                tab.update_progress()
        else:
            if not self.clear_progress_timer:
                self.clear_progress_timer = add_timer(self.clear_progress_if_needed, 1.0, False)

    def on_mouse_event(self, event: dict[str, Any]) -> bool:
        event['mods'] = event.get('mods', 0) & mod_mask
        steps = 1
        if event['button'] in mouse_wheel_buttons:  # repeat_count is the number of wheel steps
            steps, event['repeat_count'] = event['repeat_count'], 1
        ev = MouseEvent(**event)
        self.current_mouse_event_button = ev.button
        action = get_options().mousemap.get(ev)
        if action is None:
            return False
        if self.is_modal_popup:
            from .options.utils import MapType
            from .popups import is_allowed_in_modal_popup

            if not is_allowed_in_modal_popup(action, MapType.MOUSE_MAP):
                # Only the actions that act on the popup itself work in a modal popup
                self.flash_border()
                return True
        handled = False
        for _step in range(steps):
            handled = get_boss().combine(action, window_for_dispatch=self, dispatch_type='MouseEvent') or handled
        return handled

    def drag_thumbnails(self, label: str) -> tuple[tuple[bytes, int, int], ...]:
        # Render label as a single line of text, clipped to the width of this window
        fg = color_as_int(self.screen.color_profile.default_fg)
        bg = color_as_int(self.screen.color_profile.default_bg)
        pixels, width = draw_single_line_of_text(
            self.os_window_id, f' {label} ', 0xFF000000 | fg, 0xFF000000 | bg, self.geometry.right - self.geometry.left, max_width=True
        )
        if width < 1:
            return ()
        return ((pixels, width, len(pixels) // (width * 4)),)

    def drag_url(self, url: str, hyperlink_id: int) -> None:
        if not url:
            return
        if url.startswith('/'):
            from urllib.parse import quote

            url = 'file://' + quote(os.path.abspath(url))
        drag_data = {'text/uri-list': (url + '\r\n').encode()}
        try:
            start_drag_with_data(self.os_window_id, drag_data, self.drag_thumbnails(url))
        except OSError as e:
            log_error(f'Failed to start URL drag: {e}')

    def drag_selection(self) -> None:
        text = self.text_for_selection()
        if not text:
            return
        # Bound the preview, but always offer the complete selection as plain text.
        preview = ' '.join(text[:MAX_DRAG_PREVIEW_LENGTH].split()) + ('…' if len(text) > MAX_DRAG_PREVIEW_LENGTH else '')
        thumbnails = self.drag_thumbnails(preview)
        data = text.encode('utf-8')
        drag_data = {'text/plain': data}
        if not is_macos:
            # Some receivers interpret bare text/plain as a legacy encoding.
            # Cocoa maps text/plain to a native string and makes each MIME type a separate drag item.
            drag_data['text/plain;charset=utf-8'] = data
        try:
            start_drag_with_data(self.os_window_id, drag_data, thumbnails, GLFW_DRAG_OPERATION_COPY)
        except OSError as e:
            log_error(f'Failed to drag selected text: {e}')

    def open_url(self, url: str, hyperlink_id: int, cwd: str | None = None, text: str = '', is_remote: bool | None = None) -> None:
        # text is the text of the link, if known and is_remote whether the URL
        # comes from a program on a different machine, None if not known, in
        # which case it is guessed from the hostname of file URLs
        boss = get_boss()
        try:
            if self.open_url_handler and self.open_url_handler(boss, self, url, hyperlink_id, cwd or ''):
                return
        except Exception:
            import traceback

            traceback.print_exc()
        opts = get_options()
        if hyperlink_id:
            if not opts.allow_hyperlinks:
                return
            if self.handle_remote_file_url(url, is_remote):
                return
            from urllib.parse import urlparse, urlunparse

            purl = urlparse(url)
            if purl.netloc and purl.scheme in ('', 'file'):
                url = urlunparse(purl._replace(netloc=''))
            if opts.allow_hyperlinks & 0b10:
                from kittens.tui.operations import styled

                msg = 'What would you like to do with this URL:\n' + styled(sanitize_url_for_display_to_user(url), fg='yellow')
                # The text can differ from the URL, for instance, to mislead
                if (text := ' '.join(text.split())) and text != url:
                    if len(text) > 200:
                        text = text[:199] + '…'
                    msg += '\nThe text of the link is:\n' + styled(escape_for_display_to_user(text), fg='yellow')
                boss.choose(
                    msg,
                    partial(self.hyperlink_open_confirmed, url, cwd),
                    'o:Open',
                    'c:Copy to clipboard',
                    'n;red:Nothing',
                    default='o',
                    window=self,
                    title=_('Hyperlink activated'),
                )
                return
        elif url[:5].lower() == 'file:' and self.handle_remote_file_url(url, is_remote):
            # A URL in the text, unlike a hyperlink, is only a file if it says so
            return
        boss.open_url(url, cwd=cwd)

    def set_text_source(self, window: 'Window') -> None:
        """This window shows text from window, links in it refer to files where window is"""
        if window.text_source_window_id:
            self.text_source_window_id, self.text_source_domain = window.text_source_window_id, window.text_source_domain
        else:
            self.text_source_window_id, self.text_source_domain = window.id, window.child.remote_domain

    def window_for_files(self) -> 'Window | None':
        """
        The window that files named in the text of this window belong to. None if
        they are on another computer and the window connected to it is closed.
        """
        # A program run in a domain, showing text of a window on this computer
        if not self.text_source_window_id or (self.child.remote_domain and not self.text_source_domain):
            return self
        source = get_boss().window_id_map.get(self.text_source_window_id)
        if source is not None:
            return source
        return None if self.text_source_domain else self

    def handle_remote_file_url(self, url: str, is_remote: bool | None = None) -> bool:
        """
        If url refers to a file on another computer, ask the user what to do with
        it. Returns True if the URL must not be opened on this computer.
        """
        from urllib.parse import unquote, urlsplit

        try:
            purl = urlsplit(url)
        except ValueError as e:
            log_error(f'Not opening the invalid URL: {url!r} with error: {e}')
            return True
        if purl.scheme not in ('', 'file'):
            return False
        window = self.window_for_files()
        if window is None:
            get_boss().show_error('Could not handle remote file', 'The window the file was named in has been closed')
            return True
        if window is not self:
            # is_remote is about the program in this window, not the one that output the text
            return window.handle_remote_file_url(url)
        if self.child.remote_domain:
            # containers can have the same hostname as this computer
            is_remote = True
        elif is_remote is None and purl.netloc:
            from .utils import is_local_netloc

            is_remote = not is_local_netloc(purl.netloc)
        if not is_remote:
            return False
        # No hostname or localhost means the machine the program runs on, which is not known
        from .utils import host_of_netloc, is_loopback_name

        netloc = '' if is_loopback_name(host_of_netloc(purl.netloc)) else purl.netloc
        try:
            path = unquote(purl.path, errors='strict')
        except UnicodeDecodeError:
            # kittens cannot be passed such names, and replacing the invalid bytes would name a different file
            get_boss().show_error('Could not handle remote file', f'The file name is not valid UTF-8: {purl.path}')
            return True
        self.handle_remote_file(netloc, path)
        return True

    def handle_remote_path(self, path: str) -> bool:
        """
        If path, found in the text of this window, is of a file in a domain on
        another computer, ask the user what to do with it. Returns True if it
        must not be opened on this computer.
        """
        window = self.window_for_files()
        if window is not None and not window.child.remote_domain:
            return False
        error = 'The window the file was named in has been closed'
        if window is not None:
            cwd = path_from_osc7_url(window.screen.last_reported_cwd) if window.screen.last_reported_cwd else ''
            if not path.startswith('~') and (cwd or posixpath.isabs(path)):
                window.handle_remote_file('', posixpath.join(cwd, path))
                return True
            error = f'The full path of {path} on the other computer is not known'
        get_boss().show_error('Could not handle remote file', error)
        return True

    def hyperlink_open_confirmed(self, url: str, cwd: str | None, q: str) -> None:
        if q == 'o':
            get_boss().open_url(url, cwd=cwd)
        elif q == 'c':
            set_clipboard_string(url)

    def handle_remote_file(self, netloc: str, remote_path: str) -> None:
        from kittens.remote_file.main import is_domain_sentinel, is_ssh_kitten_sentinel, ssh_kitten_overrides
        from kittens.ssh.utils import get_connection_data

        from .utils import SSHConnectionData

        conn_data: None | list[str] | SSHConnectionData = None
        overrides: list[str] = []
        if self.child.remote_domain:
            # The command lines are those reported by the other computer, so must not be run on this one
            if any(os.path.basename((p['cmdline'] or [''])[0]) == 'ssh' for p in self.child.foreground_processes):
                get_boss().show_error('Could not handle remote file', 'Files on a computer connected to from inside a domain cannot be opened')
                return
            conn_data = [is_domain_sentinel, self.child.remote_domain]
        elif kitten_cmdline := self.ssh_kitten_cmdline():
            overrides = ssh_kitten_overrides(kitten_cmdline)
            ssh_cmdline = sorted(self.child.foreground_processes, key=lambda p: p['pid'])[-1]['cmdline'] or ['']
            if 'ControlPath=' in ' '.join(ssh_cmdline):
                idx = ssh_cmdline.index('--')
                conn_data = [is_ssh_kitten_sentinel] + list(ssh_cmdline[: idx + 2])
        if conn_data is None:
            args = self.child.foreground_cmdline
            conn_data = get_connection_data(args, self.child.foreground_cwd or self.child.current_cwd or '')
            if conn_data is None:
                get_boss().show_error('Could not handle remote file', f'No SSH connection data found in: {args}')
                return
        get_boss().run_kitten(
            'remote_file', '--hostname', netloc.partition(':')[0], '--path', remote_path, '--ssh-connection-data', json.dumps(conn_data), *overrides
        )

    def send_signal_for_key(self, key_num: bytes) -> bool:
        try:
            return self.child.send_signal_for_key(key_num)
        except OSError as err:
            log_error(f'Failed to send signal for key to child with err: {err}')
            return False

    def focus_changed(self, focused: bool) -> None:
        if self.destroyed or self.ignore_focus_changes:
            return
        # An OS window can regain focus after this window already became active.
        if get_options().multi_key_hint_delay >= 0:
            get_boss().mappings.sync_key_hints()
        if self.is_focused == focused:
            return
        self.is_focused = focused
        call_watchers(weakref.ref(self), 'on_focus_change', {'focused': focused})
        for c in self.actions_on_focus_change:
            try:
                c(self, focused)
            except Exception:
                import traceback

                traceback.print_exc()
        self.screen.focus_changed(focused)
        if focused:
            self.last_focused_at = monotonic()
            update_ime_position_for_window(self.id, False, 1)
            self.program_status_seen_by_user()
            self.clear_needs_attention()
            if self.last_cmd_end_notification is not None:
                from .notifications import OnlyWhen

                opts = get_options()
                if self.last_cmd_end_notification[1] in (OnlyWhen.unfocused, OnlyWhen.invisible) and 'focus' in opts.notify_on_cmd_finish.clear_on:
                    get_boss().notification_manager.close_notification(self.last_cmd_end_notification[0])
                    self.last_cmd_end_notification = None
        elif self.os_window_id == current_focused_os_window_id():
            # Cancel IME composition after loses focus
            update_ime_position_for_window(self.id, False, -1)

    @property
    def border_flash_on(self) -> bool:
        "True while the border is shown in the bell color by flash_border()"
        return self.border_flash_steps > 0 and self.border_flash_steps % 2 == 0

    def flash_border(self) -> None:
        "Flash the border, as when input is blocked by this window being a modal popup. Ignored while already flashing."
        if self.border_flash_steps or self.destroyed:
            return
        # Two flashes, each on and then off, the steps count down from 4: on, off, on, off
        self.border_flash_steps = 4
        self._update_border_flash()
        self.border_flash_timer_id = add_timer(self._border_flash_step, 0.1, True)

    def _border_flash_step(self, timer_id: int | None) -> None:
        self.border_flash_steps = max(0, self.border_flash_steps - 1)
        if not self.border_flash_steps or self.destroyed:
            self.border_flash_steps = 0
            self._stop_border_flash_timer()
        self._update_border_flash()

    def _stop_border_flash_timer(self) -> None:
        if self.border_flash_timer_id is not None:
            remove_timer(self.border_flash_timer_id)
            self.border_flash_timer_id = None

    def _update_border_flash(self) -> None:
        if not self.destroyed and (tab := self.tabref()) is not None:
            tab.relayout_borders()

    def clear_needs_attention(self) -> None:
        if self.needs_attention:
            self.needs_attention = False
            if (tab := self.tabref()) is not None:
                tab.relayout_borders()
                tab.mark_tab_bar_dirty()

    def title_changed(self, new_title: memoryview | None, is_base64: bool = False) -> None:
        self.child_title = process_title_from_child(new_title or memoryview(b''), is_base64, self.default_title)
        self.call_watchers(self.watchers.on_title_change, {'title': self.child_title, 'from_child': True})
        if self.override_title is None:
            self.title_updated()

    def on_cwd_change(self, raw_url: bytes) -> None:
        if self._title_bar_screen is not None and (t := self.tabref()) is not None:
            # {window.wd} in the title bar template may have changed
            self.update_title_bar(is_active=t.active_window is self)
        if self.watchers.on_cwd_change:
            url = raw_url.decode('utf-8', 'replace')
            host = ''
            if url.startswith(('file://', 'kitty-shell-cwd://')):
                host = url.partition('://')[2].partition('/')[0]
            self.call_watchers(self.watchers.on_cwd_change, {'cwd': path_from_osc7_url(url), 'host': host})

    def osc_context(self, ctx_data: memoryview) -> None:
        pass  # this is systemd's useless OSC 3008 context protocol https://systemd.io/OSC_CONTEXT/

    @ignored_when_read_only
    def activation_token_request(self, raw_data: memoryview) -> None:
        # OSC 5524, see docs/misc-protocol.rst
        from .activation_token import (
            MAX_SECONDS_SINCE_INPUT,
            REPLY_TIMEOUT,
            InvalidRequest,
            error_reply,
            parse_request,
            query_reply,
            token_reply,
        )

        try:
            req = parse_request(str(raw_data, 'utf-8', 'replace'))
        except InvalidRequest as e:
            if not self.activation_token_invalid_request_logged:
                # log only once, so that programs cannot flood the log
                self.activation_token_invalid_request_logged = True
                log_error(f'Ignoring invalid OSC 5524 activation token request: {e}')
            return

        def send(payload: str) -> None:
            self.screen.send_escape_code_to_child(ESC_OSC, payload)

        if req.is_query:
            send(query_reply(req))
            return
        if not is_wayland():
            send(error_reply(req, 'EUNSUPPORTED'))
            return
        error = self.activation_token_denial(MAX_SECONDS_SINCE_INPUT)
        if error:
            send(error_reply(req, error))
            return
        if self.activation_token_request_pending:
            send(error_reply(req, 'EFAILED'))
            return
        self.activation_token_request_pending = True
        window_id = self.id
        # Every request gets exactly one reply, the token or an error from the
        # compositor, or ETIMEDOUT if the compositor does not respond in time,
        # whichever comes first
        done = False
        timer_id = 0

        def finish(reply: str) -> None:
            nonlocal done
            if done:
                return
            done = True
            if timer_id:
                remove_timer(timer_id)
            w = get_boss().window_id_map.get(window_id)
            if w is not None:
                w.activation_token_request_pending = False
                w.screen.send_escape_code_to_child(ESC_OSC, reply)

        def on_token(token: str) -> None:
            w = get_boss().window_id_map.get(window_id)
            # the user might have switched to another window while the
            # compositor was providing the token
            error = w.activation_token_denial(MAX_SECONDS_SINCE_INPUT + REPLY_TIMEOUT) if w is not None else 'EFAILED'
            if error:
                finish(error_reply(req, error))
            else:
                finish(token_reply(req, token) if token else error_reply(req, 'EFAILED'))

        timer_id = add_timer(lambda _: finish(error_reply(req, 'ETIMEDOUT')), REPLY_TIMEOUT, False)
        if not run_with_activation_token(on_token, self.os_window_id):
            finish(error_reply(req, 'EFAILED'))

    def is_active_in_focused_os_window(self) -> bool:
        # Whether this is the window the user is interacting with: the active
        # window of the OS window that has keyboard focus
        tm = get_boss().os_window_map.get(self.os_window_id)
        return tm is not None and tm.active_window is self and is_os_window_focused(self.os_window_id)

    def activation_token_denial(self, max_seconds_since_input: float) -> str:
        # A token allows another program to take focus, so only grant it to
        # the window the user is interacting with, in which the user has recently
        # pressed a key or mouse button. Returns the error code if not granted.
        if not self.is_active_in_focused_os_window():
            return 'ENOTFOCUSED'
        since_input = seconds_since_last_user_input(self.id)
        if since_input < 0 or since_input > max_seconds_since_input:
            return 'ENOINPUT'
        return ''

    @ignored_when_read_only
    def open_url_request(self, raw_data: memoryview) -> None:
        # OSC 5525, see docs/open-url-protocol.rst
        from .open_url_request import InvalidRequest, error_reply, is_remote_url, ok_reply, parse_request, query_reply
        from .utils import get_hostname

        try:
            req = parse_request(str(raw_data, 'utf-8', 'replace'))
        except InvalidRequest as e:
            if not self.open_url_invalid_request_logged:
                # log only once, so that programs cannot flood the log
                self.open_url_invalid_request_logged = True
                log_error(f'Ignoring invalid OSC 5525 open URL request: {e}')
            return

        def send(payload: str) -> None:
            self.screen.send_escape_code_to_child(ESC_OSC, payload)

        if req.is_query:
            send(query_reply(req))
            return
        if req.error:
            send(error_reply(req, req.error))
            return
        if not get_options().allow_hyperlinks:
            send(error_reply(req, 'EDISABLED'))
            return
        # The URL is opened as if the user clicked on a hyperlink, so only in
        # response to a click or key press by the user, in the window the user
        # is interacting with
        if not self.is_active_in_focused_os_window():
            send(error_reply(req, 'ENOTFOCUSED'))
            return
        if not self.screen.consume_activation_serial(req.serial):
            send(error_reply(req, 'ENOINPUT'))
            return
        send(ok_reply(req))
        # as for a click on a hyperlink, without a working directory
        self.open_url(req.url, hyperlink_id=1, text=req.text, is_remote=is_remote_url(req, get_hostname()))

    def program_status_report(self, raw_data: memoryview) -> None:
        # OSC 7501 https://www.superlogical.com/rex/docs/build/program-status
        from .program_status import InvalidReport, process_exit_report

        if self.on_held_program_exit is not None and (report := process_exit_report(raw_data)) is not None:
            from secrets import compare_digest

            token, cb = self.on_held_program_exit
            status, reported_token = report
            if compare_digest(token, reported_token):
                self.on_held_program_exit = None
                try:
                    cb(status)
                except Exception:
                    import traceback

                    traceback.print_exc()
        try:
            reply, changed = self.program_status.handle_escape_code(raw_data)
        except InvalidReport as e:
            log_error(f'Ignoring invalid OSC 7501 program status report: {e}')
            return
        if reply:
            self.screen.send_escape_code_to_child(ESC_OSC, reply)
        if changed:
            self.program_status_changed()

    def program_status_seen_by_user(self) -> None:
        if self.program_status.on_seen_by_user():
            self.program_status_changed()

    def program_status_changed(self) -> None:
        if self.watchers.on_program_status_change:
            self.call_watchers(self.watchers.on_program_status_change, {'program_status': self.program_status.as_list()})
        if (tab := self.tabref()) is not None:
            tab.mark_tab_bar_dirty()

    def icon_changed(self, new_icon: memoryview) -> None:
        pass  # TODO: Implement this

    @property
    def is_active(self) -> bool:
        return get_boss().active_window is self

    @property
    def has_activity_since_last_focus(self) -> bool:
        return self.screen.has_activity_since_last_focus()

    def on_live_history_input(self) -> None:
        # The screen got input, a live scrollback pager is to be updated, see LiveHistoryFeed
        wake_live_feeds(self.id)

    def on_activity_since_last_focus(self) -> bool:
        if get_options().tab_activity_symbol and (monotonic() - self.last_resized_at) > 0.5:
            # Ignore activity soon after a resize as the child program is probably redrawing the screen
            get_boss().on_activity_since_last_focus(self)
            return True
        return False

    def on_da1(self) -> None:
        self.screen.send_escape_code_to_child(ESC_CSI, da1(get_options()))

    def on_bell(self) -> None:
        cb = get_options().command_on_bell
        if cb and cb != ['none']:
            import shlex
            import subprocess

            env, cwd = self.child.foreground_environ, self.child.foreground_cwd
            if self.child.remote_domain:
                # those are of the other computer, which must not affect programs run on this one
                env, cwd = {k: v for k, v in default_env().items() if v is not DELETE_ENV_VAR}, None
            env['KITTY_CHILD_CMDLINE'] = ' '.join(map(shlex.quote, self.child.cmdline))
            try:
                subprocess.Popen(cb, env=env, cwd=cwd, preexec_fn=clear_handled_signals)
            except OSError as err:
                log_error(f'Failed to run command_on_bell with error: {err}')
        # Mark as needing attention unless the user is looking at this window,
        # which requires both that it be the active window and that its OS
        # window have keyboard focus. Attention is cleared when the window gains focus.
        if not self.is_active or self.os_window_id != current_focused_os_window_id():
            changed = not self.needs_attention
            self.needs_attention = True
            tab = self.tabref()
            if tab is not None:
                if changed:
                    tab.relayout_borders()
                tab.on_bell(self)

    def color_profile_popped(self, bg_changed: bool) -> None:
        if self.session_color_schemes.color_stack_popped(self.screen.color_profile.color_stack_depth()):
            self.apply_session_color_scheme()
        if bg_changed:
            get_boss().default_bg_changed_for(self.id, via_escape_code=True)

    def apply_session_color_scheme(self, scheme: ColorSchemes | None = None, *, notify_on_bg_change: bool = True) -> None:
        bg_before = self.background_state() if notify_on_bg_change else None
        self.session_color_schemes.apply(self.screen.color_profile, glfw_get_system_color_theme() if scheme is None else scheme)
        if bg_before is not None:
            self.on_background_maybe_changed(bg_before)
        self.refresh()

    def forget_inherited_domain_colors(self) -> None:
        """For windows that are not part of the window their colors were copied from"""
        if self.color_domain != self.child.domain_address:
            self.color_domain = self.child.domain_address
            self.apply_domain_colors()

    def show_domain_colors_of(self, under: 'Window') -> None:
        """For overlays that copied their colors from a window other than the one they are over"""
        address = self.child.domain_address or under.color_domain
        if self.color_domain != address:
            self.color_domain = address
            self.apply_domain_colors()

    def apply_domain_colors(self, scheme: ColorSchemes | None = None, *, notify_on_bg_change: bool = True) -> None:
        """Set the colors of color_domain, from domains.conf"""
        bg_before = self.background_state() if notify_on_bg_change else None
        cp = self.screen.color_profile
        cp.reset_layer(COLOR_LAYER_DOMAIN)
        if self.color_domain:
            variants = get_boss().domains.colors_for(self.color_domain)
            if variants and (spec := variants.get(glfw_get_system_color_theme() if scheme is None else scheme)):
                patch_color_profiles(spec, None, (cp,), COLOR_LAYER_DOMAIN)
        if bg_before is not None:
            self.on_background_maybe_changed(bg_before)
            self.refresh()

    def background_state(self) -> tuple[Color, bool]:
        # The current background color and whether the configured background is
        # dark, for use with on_background_maybe_changed()
        cp = self.screen.color_profile
        return cp.default_bg, cp.configured_default_bg.is_dark

    def on_background_maybe_changed(self, before: tuple[Color, bool]) -> None:
        # Notify about changes to the background color since before was
        # captured, by anything other than escape codes from the program
        # running in the window. The program is notified only when the color
        # scheme preference, that is the darkness of the configured background,
        # changes. This happens even if the program has set the background
        # color itself, so that it can, for example, switch to a theme with a
        # different background color.
        cp = self.screen.color_profile
        if cp.configured_default_bg.is_dark != before[1]:
            self.report_color_scheme_preference_if_wanted()
        if cp.default_bg != before[0]:
            get_boss().default_bg_changed_for(self.id)

    def on_reset(self, is_hard_reset: bool = True) -> None:
        from .progress import ProgressState

        if is_hard_reset and self.program_status.clear():
            self.program_status_changed()
        # A reset also resets the escape code parser, discarding the rest of
        # any OSC 52 being received in parts
        self.clipboard_request_manager.abandon_incomplete_osc52_write()
        # A reset clears the color stack, so the session color schemes, which
        # are associated with color stack entries, are cleared as well
        if self.session_color_schemes.clear():
            self.apply_session_color_scheme()
        if self.progress.state is not ProgressState.unset:
            self.progress.update(0)  # unset
            if (tab := self.tabref()) is not None:
                tab.update_progress()

    def notify_child_of_resize(self) -> None:
        pty_size = self.last_reported_pty_size
        if pty_size[0] > -1 and self.screen.in_band_resize_notification:
            self.screen.send_escape_code_to_child(ESC_CSI, f'48;{pty_size[0]};{pty_size[1]};{pty_size[3]};{pty_size[2]}t')

    def color_control(self, code: int, value: str | bytes | memoryview = '') -> None:
        bg_before = self.screen.color_profile.default_bg
        response, changed = color_control(self.screen.color_profile, code, value, self.tab_bar_colors)
        if response:
            self.screen.send_escape_code_to_child(ESC_OSC, response)
        if changed:
            self.screen.mark_as_dirty()
            if self.screen.color_profile.default_bg != bg_before:
                get_boss().default_bg_changed_for(self.id, via_escape_code=True)

    def tab_bar_colors(self) -> dict[str, Color]:
        # The colors of the tab bar of the OS window, as it draws them, or
        # those of the options, if it has none
        tm = get_boss().os_window_map.get(self.os_window_id)
        if tm is None:
            opts = get_options()
            return {k: getattr(opts, k) for k in kitty_tab_bar_colors}
        return tm.tab_bar.current_colors

    def set_dynamic_color(self, code: int, value: str | bytes | memoryview = '') -> None:
        if isinstance(value, (bytes, memoryview)):
            value = str(value, 'utf-8', 'replace')
        if code == 22:
            ret = set_pointer_shape(self.screen, value)
            if ret:
                self.screen.send_escape_code_to_child(ESC_OSC, '22;' + ret)
            return

        responses: list[str] = []
        bg_before = self.screen.color_profile.default_bg
        dirtied = dynamic_color_control(self.screen.color_profile, code, value, responses)
        for payload in responses:
            self.screen.send_escape_code_to_child(ESC_OSC, payload)
        if dirtied:
            self.screen.mark_as_dirty()
            # as for OSC 21, only when the background is a different color
            if self.screen.color_profile.default_bg != bg_before:
                get_boss().default_bg_changed_for(self.id, via_escape_code=True)

    @property
    def is_dark(self) -> bool:
        return self.screen.color_profile.default_bg.is_dark

    def on_color_scheme_preference_change(self, via_escape_code: bool = False) -> None:
        # Called when the background color changes, the program running in the
        # window is notified by on_background_maybe_changed() if needed
        self.call_watchers(self.watchers.on_color_scheme_preference_change, {'is_dark': self.is_dark, 'via_escape_code': via_escape_code})

    def report_color_scheme_preference_if_wanted(self) -> None:
        if self.screen.color_preference_notification:
            self.report_color_scheme_preference()

    def report_color_scheme_preference(self) -> None:
        # Report the color scheme of the configured background, ignoring any
        # background set by the program running in the window, as that is the
        # color scheme preference of the user and what the program will get if
        # it stops setting the background.
        n = 1 if self.screen.color_profile.configured_default_bg.is_dark else 2
        self.screen.send_escape_code_to_child(ESC_CSI, f'?997;{n}n')

    def set_color_table_color(self, code: int, bvalue: memoryview | None = None) -> None:
        responses: list[str] = []
        redraw = color_table_control(self.screen.color_profile, code, str(bvalue or b'', 'utf-8', 'replace'), responses)
        for payload in responses:
            self.screen.send_escape_code_to_child(ESC_OSC, payload)
        if redraw:
            self.refresh()

    def request_capabilities(self, q: str) -> None:
        for result in get_capabilities(q, get_options(), self.id, self.os_window_id):
            self.screen.send_escape_code_to_child(ESC_DCS, result)

    @ignored_when_read_only
    def handle_remote_cmd(self, cmd: memoryview) -> None:
        get_boss().handle_remote_cmd(cmd, self)

    def handle_remote_echo(self, msg: memoryview) -> None:
        # This is used by the ssh kitten to flush garbage from the tty on exit
        data = base64_decode(msg)
        if data.isdigit():
            self.write_to_child(data)
        else:
            log_error(f'Invalid echo message received from client: {data!r}')

    @ignored_when_read_only
    def handle_remote_ssh(self, msg: memoryview) -> None:
        from kittens.ssh.utils import get_ssh_data

        for line in get_ssh_data(msg, self.child.ssh_request_id or f'{os.getpid()}-{self.id}'):
            self.write_to_child(line)

    def handle_remote_color_scheme(self, msg: memoryview) -> None:
        # Used by the ssh kitten to set colors for the dark, light and no
        # preference system color schemes, after pushing the current colors onto
        # the color stack. The colors are removed when the stack is popped.
        try:
            variants = parse_color_scheme_variants(json.loads(base64_decode(msg)))
        except Exception as e:
            log_error(f'Invalid color scheme received from client: {e}')
            return
        depth = self.screen.color_profile.color_stack_depth()
        if not depth:
            log_error('Ignoring color scheme received from client as it was not preceded by pushing colors onto the color stack')
            return
        self.session_color_schemes.add(depth, variants)
        self.apply_session_color_scheme()

    def handle_kitten_result(self, msg: memoryview) -> None:
        import base64

        self.kitten_result = json.loads(base64.b85decode(msg))
        for processor in self.kitten_result_processors:
            try:
                processor(self, self.kitten_result)
            except Exception:
                import traceback

                traceback.print_exc()

    def add_kitten_result_processor(self, callback: Callable[['Window', Any], None]) -> None:
        self.kitten_result_processors.append(callback)

    def handle_overlay_ready(self, msg: memoryview) -> None:
        # The scrollback pager is ready, on the screen it places the images of
        # the scrollback on, see Boss.display_scrollback()
        if self.screen.receive_images_for_pager():
            # with which the pager reads the data of the images, to save them
            self.screen.grant_image_read_token(os.urandom(32))
        tab = self.tabref()
        if tab is not None:
            tab.move_window_to_top_of_group(self)
        if self.keys_redirected_till_ready_from:
            set_redirect_keys_to_overlay(self.os_window_id, self.tab_id, self.keys_redirected_till_ready_from, 0)
            buffer_keys_in_window(self.os_window_id, self.tab_id, self.id, False)
            self.keys_redirected_till_ready_from = 0

    def append_remote_data(self, msgb: memoryview) -> str:
        if not msgb:
            cdata = ''.join(self.current_remote_data)
            self.current_remote_data = []
            return cdata
        msg = str(msgb, 'utf-8', 'replace')
        num, rest = msg.split(':', 1)
        max_size = get_options().clipboard_max_size * 1024 * 1024
        if num == '0' or (max_size > 0 and sum(map(len, self.current_remote_data)) > max_size):
            self.current_remote_data = []
        self.current_remote_data.append(rest)
        return ''

    @ignored_when_read_only
    def handle_remote_edit(self, msg: memoryview) -> None:
        # The protocol of edit-in-kitty before 1.0.0. Its replies would submit
        # whatever is typed at a shell prompt and any output can contain its
        # requests, so nothing is sent. Only the first part of a request is
        # reported, ignoring requests to abort.
        if msg[:2] != b'0:' or msg[2:16] == b'abort_signaled':
            return
        # only once, as the message takes keyboard focus and any output can cause it
        if self.old_edit_protocol_reported:
            return
        self.old_edit_protocol_reported = True
        get_boss().show_error(
            _('edit-in-kitty is too old'),
            _(
                'The edit-in-kitty running in this window is too old to be used with this version of kitty.'
                ' Update kitty on the computer it is running on, or if only the kitten is installed there,'
                ' run: kitten update-self\n\nAfter closing this message, press Esc to stop edit-in-kitty.'
            ),
            window=self,
        )

    @ignored_when_read_only
    def handle_remote_edit2(self, msg: memoryview) -> None:
        from .launch import EditHandshake

        if self.edit_handshake is None:
            self.edit_handshake = EditHandshake()
        self.edit_handshake.handle(str(msg, 'utf-8', 'replace'), self)

    @ignored_when_read_only
    def handle_remote_clone(self, msg: memoryview) -> None:
        cdata = self.append_remote_data(msg)
        if cdata:
            ac = get_options().allow_cloning
            if ac == 'ask':
                get_boss().confirm(
                    _(
                        'A program running in this window wants to clone it into another window.'
                        ' WARNING: cloning a window is unsafe, as it allows arbitrary code execution,'
                        ' only accept this request if you trust the environment you are cloning. Allow the clone, once?'
                    ),
                    partial(self.handle_remote_clone_confirmation, cdata),
                    window=self,
                    title=_('Allow cloning of window?'),
                )
            elif ac in ('yes', 'y', 'true'):
                self.handle_remote_clone_confirmation(cdata, True)

    def handle_remote_clone_confirmation(self, cdata: str, confirmed: bool) -> None:
        if confirmed:
            from .launch import clone_and_launch

            clone_and_launch(cdata, self)

    @ignored_when_read_only
    def handle_remote_askpass(self, msgb: memoryview) -> None:
        from .shm import SharedMemory

        name = str(msgb, 'utf-8')
        # the name comes from the output, do not touch unrelated objects
        if not name.lstrip('/').startswith('askpass-'):
            log_error(f'Ignoring ask request with invalid shared memory name: {name!r}')
            return
        try:
            shm = SharedMemory(name=name)
        except OSError as err:
            log_error(f'Ignoring ask request as opening its shared memory object failed with error: {err}')
            return
        try:
            # The askpass client polls its own mapping for the answer, so
            # unlinking the name here does not affect it and prevents anyone
            # else from opening this object while we are using it.
            shm.verify_owner_and_mode()
            shm.unlink()
            shm.seek(1)
            data = json.loads(shm.read_data_with_size())
            q = str(data['type'])
            message: str = sanitize_control_codes(data['message'])
            choices = tuple(map(sanitize_control_codes, data['choices'])) if q == 'choose' else ()
        except Exception as err:
            shm.close()
            log_error(f'Ignoring invalid ask request with error: {err}')
            return

        def callback(ans: Any) -> None:
            try:
                shm.seek(1)
                shm.write_data_with_size(json.dumps(ans))
                shm.flush()
                shm.seek(0)
                shm.write(b'\x01')
            finally:
                shm.close()

        window_title = 'A program wants your input'
        if q == 'confirm':
            get_boss().confirm(
                message,
                callback,
                window=self,
                confirm_on_cancel=bool(data.get('confirm_on_cancel')),
                confirm_on_accept=bool(data.get('confirm_on_accept', True)),
                title=window_title,
            )
        elif q == 'choose':
            get_boss().choose(message, callback, *choices, window=self, default=data.get('default', ''), title=window_title)
        elif q == 'get_line':
            which = 'password' if data.get('is_password') else 'input'
            message = f'\x1b[33mA program running in this window is asking for your {which}\x1b[m\n\n{message}'
            get_boss().get_line(
                message,
                callback,
                window=self,
                is_password=bool(data.get('is_password')),
                prompt=sanitize_control_codes(data.get('prompt', '> ')),
                window_title=window_title,
            )
        else:
            shm.close()
            log_error(f'Ignoring ask request with unknown type: {q}')

    @ignored_when_read_only
    def handle_domain_event(self, msg: memoryview) -> None:
        # Sent by the daemon of a domain. The only event is state-end, which
        # follows all of the state of the screen, including the data of its
        # images, which can have output of the program in between. Nothing is
        # done with it yet. As programs can send it too, it must not be trusted.
        pass

    @ignored_when_read_only
    def handle_domain_connect(self, msg: memoryview) -> None:
        from .domain_connect import ConnectHandshake

        if self.connect_handshake is None:
            self.connect_handshake = ConnectHandshake()
        self.connect_handshake.handle(str(msg, 'utf-8', 'replace'), self)

    def handle_remote_print(self, msg: memoryview) -> None:
        text = process_remote_print(msg)
        print(text, end='', flush=True)

    def handle_restore_cursor_appearance(self, msg: memoryview | None = None) -> None:
        opts = get_options()
        self.screen.cursor.blink = opts.cursor_blink_interval[0] != 0
        self.screen.cursor.shape = opts.cursor_shape
        self.screen.cursor_visible = True
        delattr(self.screen.color_profile, 'cursor_color')

    def send_cmd_response(self, response: Any) -> None:
        self.screen.send_escape_code_to_child(ESC_DCS, '@kitty-cmd' + json.dumps(response))

    @ignored_when_read_only
    def file_transmission(self, data: memoryview) -> None:
        self.file_transmission_control.handle_serialized_command(data)

    @ignored_when_read_only
    def clipboard_control(self, data: memoryview, is_partial: bool | None = False) -> None:
        if is_partial is None:
            self.clipboard_request_manager.parse_osc_5522(data)
        else:
            self.clipboard_request_manager.parse_osc_52(data, is_partial)

    def manipulate_title_stack(self, pop: bool, title: str, icon: Any) -> None:
        if title:
            if pop:
                if self.title_stack:
                    self.child_title = self.title_stack.pop()
                    self.call_watchers(self.watchers.on_title_change, {'title': self.child_title, 'from_child': True})
                    self.title_updated()
            else:
                if self.child_title:
                    self.title_stack.append(self.child_title)

    def handle_cmd_end(self, exit_status: str = '') -> None:
        if self.last_cmd_output_start_time == 0.0:
            return
        try:
            self.last_cmd_exit_status = int(exit_status)
        except Exception:
            self.last_cmd_exit_status = 0
        end_time = monotonic()
        last_cmd_output_duration = end_time - self.last_cmd_output_start_time
        self.last_cmd_output_start_time = 0.0

        self.call_watchers(
            self.watchers.on_cmd_startstop, {'is_start': False, 'time': end_time, 'cmdline': self.last_cmd_cmdline, 'exit_status': self.last_cmd_exit_status}
        )

        if self.child.is_read_only:
            return  # the kitty that controls the window notifies the user
        opts = get_options()
        when, duration, action, notify_cmdline, _ = opts.notify_on_cmd_finish

        if last_cmd_output_duration >= duration and when != 'never':
            from .notifications import OnlyWhen

            nm = get_boss().notification_manager
            cmd = nm.create_notification_cmd()
            cmd.title = 'kitty'
            s = self.last_cmd_cmdline.replace('\\\n', ' ')
            cmd.body = f'Command {s} finished with status: {exit_status}.\nClick to focus.'
            cmd.only_when = OnlyWhen(when)
            if not nm.is_notification_allowed(cmd, self.id):
                return

            def notify(window: Window, opts: Options, nm: NotificationManager) -> None:
                if window.last_cmd_end_notification is not None:
                    if 'next' in opts.notify_on_cmd_finish.clear_on:
                        nm.close_notification(window.last_cmd_end_notification[0])
                    window.last_cmd_end_notification = None
                notification_id = nm.notify_with_command(cmd, window.id)
                if notification_id is not None:
                    window.last_cmd_end_notification = notification_id, cmd.only_when

            if action == 'notify':
                notify(self, opts, nm)
            elif action == 'bell':
                self.screen.bell()
            elif action == 'notify-bell':
                notify(self, opts, nm)
                self.screen.bell()
            elif action == 'command':
                open_cmd([x.replace('%c', self.last_cmd_cmdline).replace('%s', exit_status) for x in notify_cmdline])
            else:
                raise ValueError(f'Unknown action in option `notify_on_cmd_finish`: {action}')

    def cmd_output_marking(self, is_start: bool | None, cmdline: str = '') -> None:
        if is_start:
            start_time = monotonic()
            self.last_cmd_output_start_time = start_time
            cmdline = decode_cmdline(cmdline) if cmdline else ''
            self.last_cmd_cmdline = cmdline
            self.call_watchers(self.watchers.on_cmd_startstop, {'is_start': True, 'time': start_time, 'cmdline': cmdline, 'exit_status': 0})
        else:
            if is_start is False and self.program_status.on_process_exit_or_prompt():  # a new shell prompt
                self.program_status_changed()
            self.handle_cmd_end(cmdline)

    # }}}

    # mouse actions {{{
    @ac(
        'mouse',
        """
        Handle a mouse click

        Try to perform the specified actions one after the other till one of them is successful.
        Supported actions are::

            selection - check for a selection and if one exists abort processing
            link - if a link exists under the mouse, click it
            prompt - if the mouse click happens at a shell prompt move the cursor to the mouse location

        For examples, see :ref:`conf-kitty-mouse.mousemap`
        """,
    )
    def mouse_handle_click(self, *actions: str) -> None:
        for a in actions:
            if a == 'selection':
                if self.screen.has_selection():
                    break
            if a == 'link':
                if click_mouse_url(self.os_window_id, self.tab_id, self.id):
                    break
            if a == 'prompt':
                # Do not send move cursor events too soon after the window is
                # focused, this is because there are people that click on
                # windows and start typing immediately and the cursor event
                # can interfere with that. See https://github.com/kovidgoyal/kitty/issues/4128
                if monotonic() - self.last_focused_at < 1.5 * get_click_interval():
                    return
                if move_cursor_to_mouse_if_in_prompt(self.os_window_id, self.tab_id, self.id):
                    self.screen.ignore_bells_for(1)
                    break

    @ac('mouse', 'Click the URL under the mouse')
    def mouse_click_url(self) -> None:
        self.mouse_handle_click('link')

    @ac('mouse', 'Click the URL under the mouse only if the screen has no selection')
    def mouse_click_url_or_select(self) -> None:
        self.mouse_handle_click('selection', 'link')

    @ac(
        'mouse',
        """
        Manipulate the selection based on the current mouse position

        For examples, see :ref:`conf-kitty-mouse.mousemap`
        """,
    )
    def mouse_selection(self, code: int) -> None:
        mouse_selection(self.os_window_id, self.tab_id, self.id, code, self.current_mouse_event_button)

    @ac('mouse', 'Paste the current primary selection')
    def paste_selection(self) -> None:
        txt = get_boss().current_primary_selection()
        if txt:
            self.paste_with_actions(txt)

    @ac('mouse', 'Paste the current primary selection or the clipboard if no selection is present')
    def paste_selection_or_clipboard(self) -> None:
        txt = get_boss().current_primary_selection_or_clipboard()
        if txt:
            self.paste_with_actions(txt)

    @ac(
        'mouse',
        """
        Select clicked command output

        Requires :ref:`shell_integration` to work
        """,
    )
    def mouse_select_command_output(self) -> None:
        click_mouse_cmd_output(self.os_window_id, self.tab_id, self.id, True)

    @ac(
        'mouse',
        """
        Show clicked command output in a pager

        Requires :ref:`shell_integration` to work
        """,
    )
    def mouse_show_command_output(self) -> None:
        if click_mouse_cmd_output(self.os_window_id, self.tab_id, self.id, False):
            self.show_cmd_output(CommandOutput.last_visited)

    # }}}

    def text_for_selection(self, as_ansi: bool = False) -> str:
        sts = get_options().strip_trailing_spaces
        strip_trailing_spaces = sts == 'always' or (sts == 'smart' and not self.screen.is_rectangle_select())
        lines = self.screen.text_for_selection(as_ansi, strip_trailing_spaces)
        return ''.join(lines)

    def has_selection(self) -> bool:
        return self.screen.has_selection()

    def call_watchers(self, which: Iterable[Watcher], data: dict[str, Any]) -> None:
        boss = get_boss()
        for w in which:
            try:
                w(boss, self, data)
            except Exception:
                import traceback

                traceback.print_exc()

    def destroy(self, close_event: CloseEvent | None = None) -> None:
        from .remote_control import abort_active_streams_from

        if close_event is None:
            close_event = {'reason': 'window', 'cause': 'closed', 'confirmed': self.close_confirmed}
        self.call_watchers(self.watchers.on_close, dict(close_event))
        self.destroyed = True
        if self.connect_handshake is not None:
            self.connect_handshake.close()
        self.child.on_window_destroyed()
        abort_active_streams_from(window_id=self.id)
        close_live_feeds_of(self.id)
        if self.clear_progress_timer:
            remove_timer(self.clear_progress_timer)
            self.clear_progress_timer = 0
        self._stop_border_flash_timer()
        self.clipboard_request_manager.close()
        del self.kitten_result_processors
        if hasattr(self, 'screen'):
            self.finish_scroll_animation()
            if self.is_active and self.os_window_id == current_focused_os_window_id():
                # Cancel IME composition when window is destroyed
                update_ime_position_for_window(self.id, False, -1)
            # Remove cycles so that screen is de-allocated immediately
            self.screen.reset_callbacks()
            del self.screen

    def as_text(
        self,
        as_ansi: bool = False,
        add_history: bool = False,
        add_wrap_markers: bool = False,
        alternate_screen: bool = False,
        add_cursor: bool = False,
        add_placements: bool = False,
        screen_rows: int = -1,
    ) -> str:
        return as_text(self.screen, as_ansi, add_history, add_wrap_markers, alternate_screen, add_cursor, add_placements, screen_rows)

    def cmd_output(
        self,
        which: CommandOutput = CommandOutput.last_run,
        as_ansi: bool = False,
        add_wrap_markers: bool = False,
        add_placements: bool = False,
        without_rows: int = 0,
    ) -> str:
        return cmd_output(self.screen, which, as_ansi, add_wrap_markers, add_placements, without_rows)

    def get_cwd_of_child(self, oldest: bool = False) -> str | None:
        return self.child.get_foreground_cwd(oldest) or self.child.current_cwd

    def get_cwd_of_root_child(self) -> str | None:
        return self.child.current_cwd

    def get_exe_of_child(self, oldest: bool = False) -> str:
        return self.child.get_foreground_exe(oldest) or self.child.argv[0]

    @property
    def cwd_of_child(self) -> str | None:
        return self.get_cwd_of_child()

    @property
    def root_in_foreground_processes(self) -> bool:
        q = self.child.root_pid
        for p in self.child.foreground_processes:
            if p['pid'] == q:
                return True
        return False

    @property
    def child_is_remote(self) -> bool:
        if self.child.remote_domain:
            return True
        for p in self.child.foreground_processes:
            q = list(p['cmdline'] or ())
            if q and os.path.basename(q[0]).lower() == 'ssh':
                return True
        return False

    def ssh_kitten_cmdline_with_pid(self) -> tuple[int, list[str]]:
        from kittens.ssh.utils import is_kitten_cmdline

        for p in self.child.foreground_processes:
            q = list(p['cmdline'] or ())
            if len(q) > 3 and os.path.basename(q[0]) == 'kitten' and q[1] == 'run-shell':
                q = q[2:]  # --hold-after-ssh causes kitten run-shell wrapper to be added
            if is_kitten_cmdline(q):
                return p['pid'], q
        return -1, []

    def ssh_kitten_cmdline(self) -> list[str]:
        return self.ssh_kitten_cmdline_with_pid()[1]

    def pipe_data(self, text: str, has_wrap_markers: bool = False, keep_wrap_markers: bool = False) -> PipeData:
        # keep_wrap_markers: the text keeps its wrap markers, rather than its rows being made lines
        text = text or ''
        if has_wrap_markers:
            # the rows, which end with a \r, followed by a \n if the row is not continued, or a \n
            lines = text.count('\n') + text.count('\r') - text.count('\r\n')
            if not keep_wrap_markers:
                text = text.replace('\r\n', '\n').replace('\r', '\n')
        else:
            lines = text.count('\n')
        input_line_number = lines - (self.screen.lines - 1) - self.screen.scrolled_by
        return {
            'input_line_number': input_line_number,
            'scrolled_by': self.screen.scrolled_by,
            'cursor_x': self.screen.cursor.x + 1,
            'cursor_y': self.screen.cursor.y + 1,
            'lines': self.screen.lines,
            'columns': self.screen.columns,
            'text': text,
        }

    def set_logo(self, path: str, position: str = '', alpha: float = -1, png_data: bytes = b'') -> None:
        path = resolve_custom_file(path) if path else ''
        set_window_logo(self.os_window_id, self.tab_id, self.id, path, position or '', alpha, png_data)

    def send_paste_event(self, is_primary_selection: bool = False) -> bool:
        if not self.screen.paste_events:
            return False
        self.clipboard_request_manager.send_paste_event(is_primary_selection)
        return True

    def paste_with_actions(self, text: str, from_drop: bool = False, is_uri_list: bool = False) -> None:
        if self.destroyed or not text:
            return
        opts = get_options()
        if 'filter' in opts.paste_actions:
            text = load_paste_filter()(text)
            if not text:
                return
        if 'quote-urls-at-prompt' in opts.paste_actions and self.at_prompt:
            if is_uri_list:
                urls = text.splitlines(keepends=False)
                text = ' '.join(map(quote_for_shell, urls))
            else:
                prefixes = '|'.join(map(re.escape, opts.url_prefixes))
                m = re.match(f'({prefixes}):(.+)', text)
                if m is not None:
                    scheme, rest = m.group(1), m.group(2)
                    if rest.startswith('//') or scheme in ('mailto', 'irc'):
                        text = quote_for_shell(text)
        if 'replace-dangerous-control-codes' in opts.paste_actions:
            text = replace_c0_codes_except_nl_space_tab(text)
        if 'replace-newline' in opts.paste_actions and 'confirm' not in opts.paste_actions:
            text = text.replace('\n', '\x1bE')
        btext = text.encode('utf-8')
        which = 'drop' if from_drop else 'paste'
        if 'confirm' in opts.paste_actions:
            sanitized = replace_c0_codes_except_nl_space_tab(btext)
            replaced_c0_control_codes = sanitized != btext
            if 'replace-newline' in opts.paste_actions:
                sanitized = sanitized.replace(b'\n', b'\x1bE')
            replaced_newlines = False
            if not self.screen.in_bracketed_paste_mode:
                # \n is converted to \r and \r is interpreted as the enter key
                # by legacy programs that dont support the full kitty keyboard protocol,
                # which in the case of shells can lead to command execution, so
                # replace with <ESC>E (NEL) which has the newline visual effect \r\n but
                # isnt interpreted as Enter.
                t = sanitized.replace(b'\n', b'\x1bE')
                replaced_newlines = t != sanitized
                sanitized = t
            if replaced_c0_control_codes or replaced_newlines:
                msg = _(
                    'The text to be {0} contains terminal control codes.\n\nIf the terminal program you are {1}'
                    ' into does not properly sanitize text, this can lead to'
                    ' \x1b[31mcode execution vulnerabilities\x1b[39m.\n\nHow would you like to proceed?'
                ).format('dropped' if from_drop else 'pasted', 'dropping' if from_drop else 'pasting')
                get_boss().choose(
                    msg,
                    partial(self.handle_dangerous_paste_confirmation, btext, sanitized),
                    's;green:Sanitize and ' + which,
                    f'a;red:{which.capitalize()} anyway',
                    'c;yellow:Cancel',
                    window=self,
                    default='s',
                    title=_('Allow {}?').format(which),
                )
                return
        if 'confirm-if-large' in opts.paste_actions:
            msg = ''
            if len(btext) > 16 * 1024:
                msg = _('{1} very large amounts of text ({0} bytes) can be slow.').format(len(btext), 'Dropping' if from_drop else 'Pasting')
                get_boss().confirm(
                    msg + _(' Are you sure?'),
                    partial(self.handle_large_paste_confirmation, btext),
                    window=self,
                    title=_('Allow large {}?').format('drop' if from_drop else 'paste'),
                )
                return
        self.paste_text(btext)

    def handle_dangerous_paste_confirmation(self, unsanitized: bytes, sanitized: bytes, choice: str) -> None:
        if choice == 's':
            self.paste_text(sanitized)
        elif choice == 'a':
            self.paste_text(unsanitized)

    def handle_large_paste_confirmation(self, btext: bytes, confirmed: bool) -> None:
        if confirmed:
            self.paste_text(btext)

    def paste_bytes(self, text: str | bytes) -> None:
        # paste raw bytes without any processing
        if isinstance(text, str):
            text = text.encode('utf-8')
        self.screen.paste_bytes(text)

    def paste_text(self, text: str | bytes) -> None:
        if text and not self.destroyed:
            if isinstance(text, str):
                text = text.encode('utf-8')
            if self.screen.in_bracketed_paste_mode:
                text = sanitize_for_bracketed_paste(text)
            else:
                # Workaround for broken editors like nano that cannot handle
                # newlines in pasted text see https://github.com/kovidgoyal/kitty/issues/994
                text = text.replace(b'\r\n', b'\n').replace(b'\n', b'\r')
            self.screen.paste(text)

    def clear_screen(self, reset: bool = False, scrollback: bool = False) -> None:
        self.screen.cursor.x = self.screen.cursor.y = 0
        if reset:
            self.screen.reset()
            # Only the user gets here, the escape codes of programs that reset the terminal do not
            self.screen.allow_unverified_image_media()
            self.unverified_image_media_block_reported = False
            self.child.reset_termios_state()
        else:
            self.screen.erase_in_display(3 if scrollback else 2, False)

    def current_mouse_position(self) -> Optional['MousePosition']:
        "Return the last position at which a mouse event was received by this window"
        return get_mouse_data_for_window(self.os_window_id, self.tab_id, self.id)

    def on_drop(self, drop: dict[str, bytes]) -> None:
        text = ''
        is_uri_list = False
        if uri_list := drop.pop('text/uri-list', b''):
            urls = parse_uri_list(uri_list.decode('utf-8', 'replace'))
            text = '\n'.join(urls)
            is_uri_list = True
        elif tp := drop.pop('text/plain', b''):
            text = tp.decode('utf-8', 'replace')
        elif tp := drop.pop('text/plain;charset=utf-8', b''):
            text = tp.decode('utf-8', 'replace')
        if text:
            self.paste_with_actions(text, from_drop=True, is_uri_list=is_uri_list)

    # Serialization {{{
    def as_dict(
        self,
        is_focused: bool = False,
        is_self: bool = False,
        is_active: bool = False,
        neighbors_map: NeighborsMap | None = None,
    ) -> WindowDict:
        if neighbors_map is None:
            neighbors_map = {}
        return {
            'id': self.id,
            'is_focused': is_focused,
            'is_active': is_active,
            'title': self.title,
            'title_overridden': self.override_title is not None,
            'pid': self.child.root_pid,
            'cwd': self.child.current_cwd or self.child.cwd,
            'cmdline': self.child.cmdline,
            'last_reported_cmdline': self.last_cmd_cmdline,
            'last_cmd_exit_status': self.last_cmd_exit_status,
            'last_focused_at': self.last_focused_at,
            'env': self.child.environ or self.child.final_env,
            'foreground_processes': self.child.foreground_processes,
            'is_self': is_self,
            'at_prompt': self.at_prompt,
            'lines': self.screen.lines,
            'columns': self.screen.columns,
            'user_vars': self.user_vars,
            'created_at': self.created_at,
            'in_alternate_screen': self.screen.is_using_alternate_linebuf(),
            'neighbors': neighbors_map,
            'session_name': self.created_in_session_name,
            'domain': self.child.domain_address,
            'needs_attention': self.needs_attention,
            'has_activity_since_last_focus': self.has_activity_since_last_focus,
            'program_status': self.program_status.as_list(),
        }

    def serialize_state(self) -> dict[str, Any]:
        ans = {
            'version': 1,
            'id': self.id,
            'child_title': self.child_title,
            'override_title': self.override_title,
            'default_title': self.default_title,
            'title_stack': list(self.title_stack),
            'allow_remote_control': self.allow_remote_control,
            'remote_control_passwords': self.remote_control_passwords,
            'cwd': self.child.current_cwd or self.child.cwd,
            'env': self.child.environ,
            'cmdline': self.child.cmdline,
            'last_reported_cmdline': self.last_cmd_cmdline,
            'last_cmd_exit_status': self.last_cmd_exit_status,
            'margin': self.margin.serialize(),
            'user_vars': self.user_vars,
            'padding': self.padding.serialize(),
        }
        if self.window_custom_type:
            ans['window_custom_type'] = self.window_custom_type
        if self.overlay_type is not OverlayType.transient:
            ans['overlay_type'] = self.overlay_type.value
        if self.user_vars:
            ans['user_vars'] = self.user_vars
        return ans

    def serialized_child(self, ser_opts: SaveAsSessionOptions) -> SerializedChild:
        "Return what a saved session will restart in this window"
        from kittens.ssh.utils import is_kitten_cmdline as is_ssh_kitten_cmdline
        from kittens.ssh.utils import remove_env_var_from_cmdline, set_cwd_in_cmdline, set_single_env_var_in_cmdline

        if self.creation_spec and self.creation_spec.cmd and self.creation_spec.cmd != resolved_shell(get_options()):
            cmd = list(self.creation_spec.cmd)
            if is_ssh_kitten_cmdline(cmd) and self.at_prompt and self.screen.last_reported_cwd:
                set_cwd_in_cmdline(path_from_osc7_url(self.screen.last_reported_cwd), cmd)
            return SerializedChild(cmd=tuple(cmd))
        if not ser_opts.use_foreground_process:
            return SerializedChild()
        if kssh_cmdline := self.ssh_kitten_cmdline():
            remove_env_var_from_cmdline('KITTY_SI_RUN_COMMAND_AT_STARTUP', kssh_cmdline)
            if self.at_prompt:
                if self.screen.last_reported_cwd:
                    set_cwd_in_cmdline(path_from_osc7_url(self.screen.last_reported_cwd), kssh_cmdline)
            elif self.last_cmd_cmdline:
                set_single_env_var_in_cmdline('KITTY_SI_RUN_COMMAND_AT_STARTUP', self.last_cmd_cmdline, kssh_cmdline)
            return SerializedChild(cmd_at_shell_startup=kssh_cmdline)
        if self.at_prompt:
            return SerializedChild()
        if self.last_cmd_cmdline:
            # The command is re-run as typed, so it must run in the shell's cwd
            return SerializedChild(cmd_at_shell_startup=self.last_cmd_cmdline)
        if self.child.root_pid != (pid := self.child.pid_for_cwd) and pid is not None:
            # we have a shell running some command
            if fcmd := self.child.cmdline_of_pid(pid):
                if not os.path.isabs(fcmd[0]) and not self.child.remote_domain:
                    from .child import abspath_of_exe

                    try:
                        fcmd[0] = abspath_of_exe(pid)
                    except Exception as e:
                        log_error(f'Failed to get absolute path of executable for process {pid} with error: {e}')
                return SerializedChild(cmd_at_shell_startup=fcmd, needs_foreground_cwd=True)
        return SerializedChild()

    def cwd_for_serialization(self, serialized: SerializedChild) -> str:
        if not serialized.needs_foreground_cwd:
            # The process the window was created with is restarted, possibly
            # re-running a command typed into it, so use its cwd rather than
            # that of whatever it is running. The reported cwd is used only
            # when it comes from a shell at its prompt or from the root
            # process, as programs run by the shell can report their own cwd,
            # for example, zsh reports it in subshells such as: (cd /tmp && cmd)
            if self.screen.last_reported_cwd and (self.at_prompt or self.root_in_foreground_processes) and not self.child_is_remote:
                if cwd := path_from_osc7_url(self.screen.last_reported_cwd):
                    return cwd
            if cwd := self.get_cwd_of_root_child():
                return cwd
        return self.get_cwd_of_child(oldest=False) or self.get_cwd_of_child(oldest=True) or self.child.cwd

    def as_launch_command(
        self,
        ser_opts: SaveAsSessionOptions,
        cwd: str,
        is_overlay: bool = False,
        extra_launch_args: Sequence[str] = (),
        serialized: SerializedChild | None = None,
    ) -> list[str]:
        "Return a launch command that can be used to serialize this window. Empty list indicates not serializable."
        if self.actions_on_close or self.actions_on_focus_change or self.actions_on_removal or self.child.is_temporary:
            # such windows are typically UI kittens. The actions are not
            # serializable anyway, so skip.
            return []
        from .session import escape_session_value

        ans: list[str] = []
        if cwd:
            ans.append(f'--cwd={cwd}')
        # In a domain passwords can be restrictions without allowing anything, they are ignored without this
        if self.allow_remote_control or self.remote_control_passwords:
            ans.append('--allow-remote-control')
        if self.remote_control_passwords:
            import shlex

            for pw, rcp_items in self.remote_control_passwords.items():
                ans.append(f'--remote-control-password={shlex.join((pw,) + tuple(rcp_items))}')
        if self.creation_spec:
            if self.creation_spec.env:
                for k, v in self.creation_spec.env:
                    if k not in ('KITTY_PIPE_DATA',):
                        # Environment values are expanded again when launching the child.
                        ans.append(f'--env={k}' if v is DELETE_ENV_VAR else f'--env={k}={escape_session_value(v)}')
            for cs in self.creation_spec.colors:
                ans.append(f'--color={cs}')
            for wr in self.creation_spec.watchers:
                # These are the paths as specified by the user, before expansion,
                # so the expansion when loading the watcher must happen again.
                ans.append(f'--watcher={wr}')
            if self.creation_spec.hold:
                ans.append('--hold')
            if self.creation_spec.domain:
                ans.append(f'--domain={self.creation_spec.domain}')
        ans.extend(f'--var={k}={v}' for k, v in self.user_vars.items())
        ans.extend(self.padding.as_launch_args())
        ans.extend(self.margin.as_launch_args('margin'))
        if self.override_title:
            ans.append(f'--title={self.override_title}')
        wl = get_window_logo_settings_if_not_default(self.os_window_id, self.tab_id, self.id)
        if wl is not None:
            logo_path, logo_alpha, logo_pos = wl
            # set_logo() expands variables while resolving its path.
            ans.extend((f'--logo={escape_session_value(logo_path)}', f'--logo-alpha={logo_alpha}'))
            xpos = ypos = ''
            if logo_pos[0] == logo_pos[2] != 0.5:
                xpos = 'right' if logo_pos[0] else 'left'
            if logo_pos[1] == logo_pos[3] != 0.5:
                ypos = 'bottom' if logo_pos[1] else 'top'
            lpos = 'center'
            if xpos or ypos:
                lpos = (f'{ypos}-{xpos}' if ypos else xpos) if xpos else ypos
            ans.append(f'--logo-position={lpos}')

        if is_overlay:
            t = 'overlay-main' if self.overlay_type is OverlayType.main else 'overlay'
            ans.append(f'--type={t}')
        ans.extend(extra_launch_args)

        sc = self.serialized_child(ser_opts) if serialized is None else serialized
        unserialize_data: dict[str, int | list[str] | str] = {'id': self.id}
        if sc.cmd_at_shell_startup:
            unserialize_data['cmd_at_shell_startup'] = sc.cmd_at_shell_startup
        if self.creation_spec and self.creation_spec.domain:
            unserialize_data['domain_group'], unserialize_data['domain_window'] = self.child.domain_group, self.child.uid_in_domain
        # Session parsing expands variables in options once, so every option
        # is escaped once here. Options whose already expanded values are
        # expanded again when the window is created, such as --env, must be
        # escaped once more where they are added above. The metadata and
        # command are read verbatim.
        return ['launch', unserialize_launch_flag + json.dumps(unserialize_data), *map(escape_session_value, ans), *sc.cmd]

    # }}}

    # actions {{{

    @ac('sc', 'Show scrollback in a pager')
    def show_scrollback(self) -> Optional['Window']:
        return self.show_scrollback_in_pager()

    def show_scrollback_in_pager(self, search_for: str | None = None) -> Optional['Window']:
        # search_for: the text to search for in the pager, empty to open its search prompt, see search_scrollback()
        boss = get_boss()
        pager = boss.scrollback_pager()
        # the images of the main screen are in its text only, see as_text()
        with_images = not self.screen.is_using_alternate_linebuf() and 'images' in pager.features
        with_wrap_markers = 'wrap-markers' in pager.features
        # A live pager gets the lines added to the history while it runs, see
        # LiveHistoryFeed. The rows of the screen, which can still change,
        # are the tail of its text, which is replaced, with live-tail, or are
        # left out, from the row of the cursor on, until they are added to
        # the history, with live
        live = with_wrap_markers and not self.screen.is_using_alternate_linebuf()
        tail = live_tail_text(self.screen, 0, with_images) if live and 'live-tail' in pager.features else None
        live = live and (tail is not None or 'live' in pager.features)
        screen_rows = -1
        if tail is not None:
            text = self.as_text(as_ansi=True, add_history=True, add_wrap_markers=True, add_placements=with_images, screen_rows=0)
            text += LIVE_TAIL_START.decode() + tail
            screen_rows = tail.count('\r')
        else:
            screen_rows = self.screen.cursor.y if live else -1
            text = self.as_text(as_ansi=True, add_history=True, add_wrap_markers=True, add_placements=with_images, screen_rows=screen_rows)
        data = self.pipe_data(text, has_wrap_markers=True, keep_wrap_markers=with_wrap_markers)
        if live:
            # the row at the top of the window, as if the text had all the rows of the screen, or its last row, so that
            # the pager does not wait for the rows of the screen to be added to the history to show it
            num_rows = text.count('\r')
            data['input_line_number'] = min(data['input_line_number'] + self.screen.lines - screen_rows, num_rows)
        # the cursor is in the text of a live pager only in its tail
        cursor_on_screen = (not live or tail is not None) and self.screen.scrolled_by < self.screen.lines - self.screen.cursor.y
        kitten_args: list[str] = []
        if search_for is not None and pager.kitten_args_at:
            # the searches of the pager kitten are of a line, see --pattern
            search_for = search_for.strip().partition('\n')[0].rstrip()
            kitten_args.append(f'--pattern={search_for}' if search_for else '--start-in=search')
        w = boss.display_scrollback(
            self,
            data['text'],
            data['input_line_number'],
            report_cursor=cursor_on_screen,
            with_images=with_images,
            with_wrap_markers=with_wrap_markers,
            pager=pager,
            kitten_args=kitten_args,
            live_skip=-1 if tail is not None or not live else screen_rows,
            live_tail=tail,
        )
        if w is not None and search_for is not None and not pager.kitten_args_at:
            # other pagers are assumed to search with the / key, as less does
            w.send_key('/')
            if search_for:
                btext = search_for.encode()
                sanitized = replace_c0_codes_except_nl_space_tab(btext)
                if not w.screen.in_bracketed_paste_mode:
                    sanitized = sanitized.replace(b'\n', b'\x1bE')
                w.screen.paste_bytes(sanitized)
                w.send_key('enter')
        return w

    @ac(
        'sc',
        """
        Search scrollback in a pager. If there is selected text, it is automatically searched for.
        Note that this assumes that pressing the / key triggers search mode in the pager configured as the
        scrollback pager, if it is not the pager kitten.
    """,
    )
    def search_scrollback(self) -> None:
        self.show_scrollback_in_pager(search_for=self.text_for_selection())

    def cmd_output_title(self, which: CommandOutput) -> str:
        # The command of the output followed by (output), if it is known,
        # which it is for the output of the last command run only, as the
        # shell integration tells, see cmd_output_marking()
        cmdline = ''
        if self.last_cmd_cmdline and self.screen.cmd_output_is_latest(which):
            cmdline = sanitize_title(self.last_cmd_cmdline.replace('\\\n', ' ')).strip()
        return _('{} (output)').format(cmdline or self.title)

    def show_cmd_output(self, which: CommandOutput, as_ansi: bool = True, add_wrap_markers: bool = True) -> None:
        boss = get_boss()
        pager = boss.scrollback_pager()
        with_images = as_ansi and not self.screen.is_using_alternate_linebuf() and 'images' in pager.features
        with_wrap_markers = add_wrap_markers and 'wrap-markers' in pager.features
        # The output of the command that is running is live, as the scrollback
        # is, see show_scrollback_in_pager(), until the command finishes. Its
        # rows on the screen are the tail of the text.
        tail: str | None = None
        screen_start = without_rows = 0
        if as_ansi and with_wrap_markers and 'live-tail' in pager.features and self.screen.command_running and self.screen.cmd_output_is_latest(which):
            if (r := self.screen.cmd_output_range(which)) is not None:
                start, num_rows = r
                screen_start = max(0, start)
                without_rows = max(0, start + num_rows - screen_start)
                tail = live_tail_text(self.screen, screen_start, with_images)
        if tail is None:
            without_rows = 0
        text = self.cmd_output(which, as_ansi=as_ansi, add_wrap_markers=add_wrap_markers, add_placements=with_images, without_rows=without_rows)
        if tail is not None:
            text += LIVE_TAIL_START.decode() + tail
        if not with_wrap_markers:
            text = text.replace('\r\n', '\n').replace('\r', '\n')
        title = self.cmd_output_title(which)
        boss.display_scrollback(
            self,
            text,
            title=title,
            report_cursor=False,
            with_images=with_images,
            with_wrap_markers=with_wrap_markers,
            pager=pager,
            live_skip=screen_start if tail is not None else -1,
            live_tail=tail,
            live_until_cmd_finished=tail is not None,
        )

    @ac(
        'sc',
        """
        Show output from the first shell command on screen in a pager

        Requires :ref:`shell_integration` to work
        """,
    )
    def show_first_command_output_on_screen(self) -> None:
        self.show_cmd_output(CommandOutput.first_on_screen)

    @ac(
        'sc',
        """
        Show output from the last shell command in a pager

        Requires :ref:`shell_integration` to work
        """,
    )
    def show_last_command_output(self) -> None:
        self.show_cmd_output(CommandOutput.last_run)

    @ac(
        'sc',
        """
        Show the first command output below the last scrolled position via scroll_to_prompt
        or the last mouse clicked command output in a pager

        Requires :ref:`shell_integration` to work
        """,
    )
    def show_last_visited_command_output(self) -> None:
        self.show_cmd_output(CommandOutput.last_visited)

    @ac(
        'sc',
        """
        Show the last non-empty output from a shell command in a pager

        Requires :ref:`shell_integration` to work
        """,
    )
    def show_last_non_empty_command_output(self) -> None:
        self.show_cmd_output(CommandOutput.last_non_empty)

    @ac(
        'cp',
        """
        Copy the last non-empty output from a shell command to the clipboard

        Requires :ref:`shell_integration` to work
        """,
    )
    def copy_last_command_output(self) -> None:
        text = self.cmd_output(CommandOutput.last_non_empty, as_ansi=False, add_wrap_markers=False)
        if text:
            set_clipboard_string(text)

    @ac('cp', 'Paste the specified text into the current window. ANSI C escapes are decoded.')
    def paste(self, text: str) -> None:
        self.paste_with_actions(text)

    @ac('cp', 'Copy the selected text from the active window to the clipboard')
    def copy_to_clipboard(self) -> None:
        text = self.text_for_selection()
        if text:
            set_clipboard_string(text)

    @ac('cp', 'Copy the selected text from the active window to the clipboard with ANSI formatting codes')
    def copy_ansi_to_clipboard(self) -> None:
        text = self.text_for_selection(as_ansi=True)
        if text:
            set_clipboard_string(text)

    def encoded_key(self, key_event: KeyEvent) -> bytes:
        return encode_key_for_tty(
            key=key_event.key,
            shifted_key=key_event.shifted_key,
            alternate_key=key_event.alternate_key,
            mods=key_event.mods,
            action=key_event.action,
            text=key_event.text,
            screen=self.screen,
        ).encode('ascii')

    @ac('cp', 'Copy the selected text from the active window to the clipboard, if no selection, send SIGINT (aka :kbd:`ctrl+c`)')
    def copy_or_interrupt(self) -> None:
        text = self.text_for_selection()
        if text:
            set_clipboard_string(text)
        else:
            self.scroll_end()
            self.write_to_child(self.encoded_key(KeyEvent(key=ord('c'), mods=GLFW_MOD_CONTROL)))

    @ac(
        'cp',
        'Copy the selected text from the active window to the clipboard, if no selection, pass the key through to the application running in the terminal.',
    )
    def copy_or_noop(self) -> bool:
        text = self.text_for_selection()
        if text:
            set_clipboard_string(text)
            return False
        return True

    @ac('cp', 'Copy the selected text from the active window to the clipboard and clear selection, if no selection, send SIGINT (aka :kbd:`ctrl+c`)')
    def copy_and_clear_or_interrupt(self) -> None:
        self.copy_or_interrupt()
        self.screen.clear_selection()

    @ac(
        'cp',
        'Copy the selected text from the active window to the clipboard, if no selection, copy the last command output (requires shell integration to work)',
    )
    def copy_selection_or_last_command_output(self) -> None:
        if text := self.text_for_selection() or self.cmd_output(CommandOutput.last_non_empty, as_ansi=False, add_wrap_markers=False):
            set_clipboard_string(text)

    @ac('cp', 'Pass the selected text from the active window to the specified program')
    def pass_selection_to_program(self, *args: str) -> None:
        cwd = self.cwd_of_child
        text = self.text_for_selection()
        if text:
            if args:
                open_cmd(args, text, cwd=cwd)
            elif text[:5].lower() != 'file:' or not self.handle_remote_file_url(text):
                try:
                    open_url(text, cwd=cwd)
                except UnsafeURL as e:
                    get_boss().show_error(_('Unsafe URL'), str(e))

    @ac('cp', 'Clear the current selection')
    def clear_selection(self) -> None:
        self.screen.clear_selection()

    def scroll_fractional_lines(self, amt: float) -> bool | None:
        "Scroll fractionally, negative values are up and positive values are down"
        if self.screen.is_main_linebuf():
            self.finish_scroll_animation()
            self.screen.fractional_scroll(amt)
            return None
        return True

    def scroll_animation_to(self, target: float) -> None:
        a = self.scroll_animation
        # Follow changes to scrolled_by not made by the animation, such as the
        # viewport being kept anchored while new output is added to the scrollback
        drift = self.screen.scrolled_by - a.last_scrolled_by
        a.start_scrolled_by += drift
        self.screen.scroll_to_absolute(max(0.0, target + drift))
        a.last_scrolled_by = self.screen.scrolled_by

    def scroll_animation_tick(self, timer_id: int | None) -> None:
        a = self.scroll_animation
        if not a.timer:
            return
        now = monotonic()
        elapsed = now - a.start
        progress = min(1.0, elapsed / a.duration) if a.duration > 0 else 1.0
        if progress >= 1.0:
            # Ensure we land exactly on a line boundary with pixel_scroll_offset_y = 0
            self.scroll_animation_to(a.start_scrolled_by - a.total)
            remove_timer(a.timer)
            a.timer = 0
        else:
            # Use absolute positioning to avoid pixel rounding errors from incremental fractional scrolls
            self.scroll_animation_to(a.start_scrolled_by - a.total * progress)

    def finish_scroll_animation(self) -> None:
        "Finish any in-progress scroll animation immediately"
        a = self.scroll_animation
        if a.timer:
            remove_timer(a.timer)
            a.timer = 0
            # Scroll to the exact integer target line, ensuring pixel_scroll_offset_y = 0
            self.scroll_animation_to(a.start_scrolled_by - a.total)

    def start_scroll_animation(self, lines: float) -> None:
        "Start a smooth scroll animation for the given number of lines (negative=up, positive=down)"
        self.finish_scroll_animation()
        if not self.screen.is_main_linebuf():
            return
        duration = glfw_get_keyboard_repeat_interval()
        if duration <= 0:
            self.screen.fractional_scroll(lines)
            return
        a = self.scroll_animation
        a.start = monotonic()
        a.duration = duration
        a.total = lines
        a.start_scrolled_by = self.screen.scrolled_by
        a.last_scrolled_by = a.start_scrolled_by
        a.timer = add_timer(self.scroll_animation_tick, min(ScrollAnimation.frame_interval, duration / 2), True)

    @ac(
        'sc',
        """
        Scroll up by one line when in main screen. To scroll by different amounts, you can map the remote_control
        scroll-window action. Pass the ``smooth`` argument to have the scrolling be animated. For example::

            map kitty_mod+up scroll_line_up smooth
        """,
    )
    def scroll_line_up(self, smooth: bool = False) -> bool | None:
        if self.screen.is_main_linebuf():
            if smooth:
                self.start_scroll_animation(-1.0)
            else:
                self.finish_scroll_animation()
                self.screen.scroll(SCROLL_LINE, True)
            return None
        return True

    @ac(
        'sc',
        """
        Scroll down by one line when in main screen. To scroll by different amounts, you can map the remote_control
        scroll-window action. Pass the ``smooth`` argument to have the scrolling be animated. For example::

            map kitty_mod+down scroll_line_down smooth
        """,
    )
    def scroll_line_down(self, smooth: bool = False) -> bool | None:
        if self.screen.is_main_linebuf():
            if smooth:
                self.start_scroll_animation(1.0)
            else:
                self.finish_scroll_animation()
                self.screen.scroll(SCROLL_LINE, False)
            return None
        return True

    @ac('sc', 'Scroll up by one page when in main screen. To scroll by different amounts, you can map the remote_control scroll-window action.')
    def scroll_page_up(self) -> bool | None:
        if self.screen.is_main_linebuf():
            self.finish_scroll_animation()
            self.screen.scroll(SCROLL_PAGE, True)
            return None
        return True

    @ac('sc', 'Scroll down by one page when in main screen. To scroll by different amounts, you can map the remote_control scroll-window action.')
    def scroll_page_down(self) -> bool | None:
        if self.screen.is_main_linebuf():
            self.finish_scroll_animation()
            self.screen.scroll(SCROLL_PAGE, False)
            return None
        return True

    @ac('sc', 'Scroll to the top of the scrollback buffer when in main screen')
    def scroll_home(self) -> bool | None:
        if self.screen.is_main_linebuf():
            self.finish_scroll_animation()
            self.screen.scroll(SCROLL_FULL, True)
            return None
        return True

    @ac('sc', 'Scroll to the bottom of the scrollback buffer when in main screen')
    def scroll_end(self) -> bool | None:
        if self.screen.is_main_linebuf():
            self.finish_scroll_animation()
            self.screen.scroll(SCROLL_FULL, False)
            return None
        return True

    @ac(
        'sc',
        """
        Scroll to the previous/next shell command prompt
        Allows easy jumping from one command to the next. Requires working
        :ref:`shell_integration`. Takes two optional numbers as arguments:

        The first is the number of prompts to jump; negative values jump up and
        positive values jump down. A value of zero will jump to the last prompt
        visited by this action. Defaults to -1

        The second is the number of lines to show above the prompt that was
        jumped to. This is somewhat like `less`'s `--jump-target` option or
        vim's `scrolloff` setting. Defaults to 0.

        For example::

            # jump to previous, showing 3 lines prior
            map ctrl+p scroll_to_prompt -1 3
            # jump to next
            map ctrl+n scroll_to_prompt 1
            # jump to last visited
            map ctrl+o scroll_to_prompt 0
        """,
    )
    def scroll_to_prompt(self, num_of_prompts: int = -1, scroll_offset: int = 0) -> bool | None:
        if self.screen.is_main_linebuf():
            self.finish_scroll_animation()
            self.screen.scroll_to_prompt(num_of_prompts, scroll_offset)
            return None
        return True

    @ac(
        'sc',
        'Scroll prompt to the top of the screen, filling screen with empty lines, when in main screen.'
        ' To avoid putting the lines above the prompt into the scrollback use scroll_prompt_to_top y',
    )
    def scroll_prompt_to_top(self, clear_scrollback: bool = False) -> bool | None:
        if self.screen.is_main_linebuf():
            self.screen.scroll_until_cursor_prompt(not clear_scrollback)
            if self.screen.scrolled_by > 0:
                self.scroll_end()
            return None
        return True

    @ac('sc', 'Scroll prompt to the bottom of the screen, filling in extra lines from the scrollback buffer, when in main screen')
    def scroll_prompt_to_bottom(self) -> bool | None:
        if self.screen.is_main_linebuf():
            self.screen.scroll_prompt_to_bottom()
            return None
        return True

    @ac('mk', 'Toggle the current marker on/off')
    def toggle_marker(self, ftype: str, spec: str | tuple[tuple[int, str], ...], flags: int) -> None:
        from .marks import marker_from_spec

        key = ftype, spec
        if key == self.current_marker_spec:
            self.remove_marker()
            return
        self.screen.set_marker(marker_from_spec(ftype, spec, flags))
        self.current_marker_spec = key

    def set_marker(self, spec: str | Sequence[str]) -> None:
        from .marks import marker_from_spec
        from .options.utils import parse_marker_spec, toggle_marker

        if isinstance(spec, str):
            func, (ftype, spec_, flags) = toggle_marker('toggle_marker', spec)
        else:
            ftype, spec_, flags = parse_marker_spec(spec[0], spec[1:])
        key = ftype, spec_
        self.screen.set_marker(marker_from_spec(ftype, spec_, flags))
        self.current_marker_spec = key

    @ac('mk', 'Remove a previously created marker')
    def remove_marker(self) -> None:
        if self.current_marker_spec is not None:
            self.screen.set_marker()
            self.current_marker_spec = None

    @ac('mk', 'Scroll to the next or previous mark of the specified type')
    def scroll_to_mark(self, prev: bool = True, mark: int = 0) -> None:
        self.screen.scroll_to_next_mark(mark, prev)

    @ac(
        'misc',
        """
        Send the specified SIGNAL to the foreground process in the active window

        For example::

            map f1 signal_child SIGTERM
        """,
    )
    def signal_child(self, *signals: int) -> None:
        self.child.signal_foreground_process(*signals)

    @ac(
        'misc',
        """
    Display the specified kitty documentation, preferring a local copy, if found.

    For example::

        # show the config docs
        map f1 show_kitty_doc conf
        # show the ssh kitten docs
        map f1 show_kitty_doc kittens/ssh
    """,
    )
    def show_kitty_doc(self, which: str = '') -> None:
        url = docs_url(which)
        get_boss().open_url(url)

    # }}}


def set_pointer_shape(screen: Screen, value: str) -> str:
    # The OS pointer shape is updated once after the current batch of child
    # output is parsed, see do_parse() in child-monitor.c
    op, ret = '=', ''
    if value and value[0] in '><=?':
        op = value[0]
        value = value[1:]
    if op in '=>':
        for v in value.split(','):
            if v or op == '=':
                try:
                    screen.change_pointer_shape(op, v)
                except KeyError:
                    log_error(f'Ignoring unknown pointer shape name: {v!r}')
    elif op == '<':
        screen.change_pointer_shape('<', '')
    elif op == '?':
        ans = []
        for q in value.split(','):
            if is_css_pointer_name_valid(q):
                ans.append('1')
            else:
                if q == '__default__':
                    ans.append(pointer_name_to_css_name(get_options().default_pointer_shape))
                elif q == '__grabbed__':
                    ans.append(pointer_name_to_css_name(get_options().pointer_shape_when_grabbed))
                elif q == '__current__':
                    ans.append(screen.current_pointer_shape())
                else:
                    ans.append('0')
        ret = ','.join(ans)
    return ret
