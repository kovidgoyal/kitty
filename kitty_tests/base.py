#!/usr/bin/env python
# License: GPL v3 Copyright: 2016, Kovid Goyal <kovid at kovidgoyal.net>

import codecs
import fcntl
import io
import json
import os
import select
import shlex
import shutil
import signal
import struct
import sys
import tempfile
import termios
import time
from collections.abc import Callable, Iterable, Iterator
from contextlib import contextmanager, suppress
from functools import lru_cache, partial, wraps
from itertools import product
from typing import Literal, NotRequired, TypedDict, cast
from unittest import TestCase

from kitty import fast_data_types
from kitty.config import finalize_keys, finalize_mouse_mappings
from kitty.constants import read_kitty_resource
from kitty.fast_data_types import (
    CURSOR_BEAM,
    CURSOR_BLOCK,
    CURSOR_HOLLOW,
    CURSOR_UNDERLINE,
    ESC_OSC,
    NO_CURSOR_SHAPE,
    TEXT_SIZE_CODE,
    ColorProfile,
    Cursor,
    HistoryBuf,
    Line,
    LineBuf,
    Screen,
    get_options,
    monotonic,
    set_options,
)
from kitty.machine_id import system_id
from kitty.options.parse import merge_result_dicts
from kitty.options.types import Options, defaults
from kitty.options.utils import mouse_wheel_buttons
from kitty.rgb import to_color
from kitty.types import MouseEvent
from kitty.window import da1, decode_cmdline, process_remote_print, process_title_from_child

from . import is_ci


def parse_bytes(screen, data, dump_callback=None):
    data = memoryview(data)
    while data:
        dest = screen.test_create_write_buffer()
        s = screen.test_commit_write_buffer(data, dest)
        data = data[s:]
        screen.test_parse_written_data(dump_callback)


def draw_multicell(
    screen: Screen,
    text: str,
    width: int = 0,
    scale: int = 1,
    subscale_n: int = 0,
    subscale_d: int = 0,
    vertical_align: int = 0,
    horizontal_align: int = 0,
    part: tuple[int, int, int, int] | None = None,
) -> None:
    # part is the (x, y, columns, rows) of the part of the block of the char to draw
    p = '' if part is None else ':x={}:y={}:c={}:r={}'.format(*part)
    cmd = f'\x1b]{TEXT_SIZE_CODE};w={width}:s={scale}:n={subscale_n}:d={subscale_d}:v={vertical_align}:h={horizontal_align}{p};{text}\a'
    parse_bytes(screen, cmd.encode())


class Callbacks:
    def __init__(self, pty=None) -> None:
        self.clear()
        self.pty = pty
        self.ftc = None
        self.set_pointer_shape = lambda data: None
        self.last_cmd_at = 0
        self.last_cmd_cmdline = ''
        self.last_cmd_exit_status = sys.maxsize

    def new_screen(self, lines: int, columns: int, scrollback: int = 0, cell_width: int = 10, cell_height: int = 20, window_id: int = 0) -> Screen:
        # The color callbacks need the screen's color profile, so always create
        # screens via this method to ensure it is set.
        s = Screen(self, lines, columns, scrollback, cell_width, cell_height, window_id, self)
        # of the private image commands in the tests
        s.set_image_command_token('tk')
        self.color_profile = s.color_profile
        return s

    def write(self, data) -> None:
        self.wtcbuf += bytes(data)

    def notify_child_of_resize(self):
        self.num_of_resize_events += 1

    def on_live_history_input(self) -> None:
        self.num_of_live_history_wakeups += 1

    def on_reset(self, is_hard_reset: bool = True) -> None:
        if self.pty is not None:
            self.pty.reset_termios_state()

    def color_control(self, code, data) -> None:
        from kitty.fast_data_types import base64_decode
        from kitty.window import color_control

        response, _ = color_control(self.color_profile, code, data)
        if response:
            self.write_osc(response)

            def p(x):
                if '@' in x:
                    return (to_color(x.partition('@')[0]), float(x.partition('@')[2]))
                ans = to_color(x)
                if ans is None:
                    ans = x
                return ans

            parts = {}
            for x in response.split(';')[1:]:
                k, _, v = x.partition('=')
                if k == 'unknown':
                    # unknown field names are base64 encoded, collect the decoded names in a list
                    parts.setdefault('unknown', []).append(base64_decode(v).decode('ascii'))
                else:
                    parts[k] = p(v)
            self.color_control_responses.append(parts)

    def title_changed(self, data, is_base64=False) -> None:
        self.titlebuf.append(process_title_from_child(data, is_base64, ''))

    def on_cwd_change(self, raw_url) -> None:
        self.cwd_changes.append(raw_url)

    def osc_context(self, data):
        pass

    def program_status_report(self, data):
        self.program_status_reports.append(str(data, 'utf-8'))

    def activation_token_request(self, data):
        self.activation_token_requests.append(str(data, 'utf-8'))

    def open_url_request(self, data):
        self.open_url_requests.append(str(data, 'utf-8'))

    def icon_changed(self, data) -> None:
        self.iconbuf += str(data, 'utf-8')

    def write_osc(self, payload: str) -> None:
        self.write(b'\x1b]' + payload.encode() + b'\x1b\\')

    def set_dynamic_color(self, code, data='') -> None:
        if code == 22:
            self.set_pointer_shape(data)
        else:
            from kitty.window import dynamic_color_control

            responses: list[str] = []
            dynamic_color_control(self.color_profile, code, str(data or b'', 'utf-8', 'replace'), responses)
            for payload in responses:
                self.write_osc(payload)

    def set_color_table_color(self, code, data='') -> None:
        from kitty.window import color_table_control

        responses: list[str] = []
        color_table_control(self.color_profile, code, str(data or b'', 'utf-8', 'replace'), responses)
        for payload in responses:
            self.write_osc(payload)

    def color_profile_popped(self, x) -> None:
        pass

    def cmd_output_marking(self, is_start: bool | None, data: str = '') -> None:
        if is_start:
            self.last_cmd_at = monotonic()
            self.last_cmd_cmdline = decode_cmdline(data) if data else data
        else:
            if self.last_cmd_at != 0:
                self.last_cmd_at = 0
                with suppress(Exception):
                    self.last_cmd_exit_status = int(data)

    def request_capabilities(self, q) -> None:
        from kitty.terminfo import get_capabilities

        for c in get_capabilities(q, None):
            self.write(c.encode('ascii'))

    def desktop_notify(self, osc_code: int, raw_data: memoryview) -> None:
        self.notifications.append((osc_code, str(raw_data, 'utf-8')))

    def open_url(self, url: str, hyperlink_id: int) -> None:
        self.open_urls.append((url, hyperlink_id))

    def clipboard_control(self, data: memoryview, is_partial: bool = False) -> None:
        self.cc_buf.append((str(data, 'utf-8'), is_partial))

    def clear(self) -> None:
        self.num_of_live_history_wakeups = 0
        self.wtcbuf = b''
        self.iconbuf = ''
        self.titlebuf = []
        self.cwd_changes = []
        self.printbuf = []
        self.color_control_responses = []
        self.notifications = []
        self.program_status_reports = []
        self.activation_token_requests = []
        self.open_url_requests = []
        self.open_urls = []
        self.cc_buf = []
        self.bell_count = 0
        self.clone_cmds = []
        self.current_clone_data = ''
        self.last_cmd_exit_status = sys.maxsize
        self.last_cmd_cmdline = ''
        self.last_cmd_at = 0
        self.num_of_resize_events = 0
        self.da1 = []
        self.unverified_media = ''
        self.unverified_media_blocks = 0

    def on_unverified_image_medium(self, medium: str) -> None:
        self.unverified_media += medium

    def on_unverified_image_media_blocked(self) -> None:
        self.unverified_media_blocks += 1

    def on_bell(self) -> None:
        self.bell_count += 1

    def on_da1(self) -> None:
        opts = None
        with suppress(RuntimeError):
            opts = get_options()
        if opts is None:
            opts = defaults
        payload = da1(opts)
        self.da1.append(payload)
        if self.pty and self.pty.needs_da1:
            self.pty.send_da1_response(payload)

    def on_activity_since_last_focus(self) -> None:
        pass

    def finish_scroll_animation(self) -> None:
        pass

    def on_mouse_event(self, event):
        steps = 1
        if event['button'] in mouse_wheel_buttons:  # repeat_count is the number of wheel steps
            steps, event['repeat_count'] = event['repeat_count'], 1
        ev = MouseEvent(**event)
        opts = get_options()
        action_def = opts.mousemap.get(ev)
        if not action_def:
            return False
        self.current_mouse_button = ev.button
        for _ in range(steps):
            for action in opts.alias_map.resolve_aliases(action_def, 'mouse_map'):
                getattr(self, action.func)(*action.args)
        self.current_mouse_button = 0
        return True

    def handle_remote_print(self, msg):
        text = process_remote_print(msg)
        self.printbuf.append(text)

    def handle_remote_cmd(self, msg):
        pass

    def handle_remote_clone(self, msg):
        msg = str(msg, 'utf-8')
        if not msg:
            if self.current_clone_data:
                cdata, self.current_clone_data = self.current_clone_data, ''
                from kitty.launch import CloneCmd

                self.clone_cmds.append(CloneCmd(cdata))
            self.current_clone_data = ''
            return
        num, rest = msg.split(':', 1)
        if num == '0' or len(self.current_clone_data) > 1024 * 1024:
            self.current_clone_data = ''
        self.current_clone_data += rest

    def handle_remote_ssh(self, msg):
        from kittens.ssh.utils import get_ssh_data

        if self.pty:
            for line in get_ssh_data(msg, 'testing'):
                self.pty.write_to_child(line)

    def handle_remote_echo(self, msg):
        from base64 import standard_b64decode

        if self.pty:
            data = standard_b64decode(msg)
            self.pty.write_to_child(data)

    def file_transmission(self, data):
        if self.ftc:
            self.ftc.handle_serialized_command(data)


def filled_line_buf(ynum=5, xnum=5, cursor=Cursor()):
    ans = LineBuf(ynum, xnum)
    cursor.x = 0
    for i in range(ynum):
        t = (f'{i}') * xnum
        ans.line(i).set_text(t, 0, xnum, cursor)
    return ans


def filled_cursor():
    ans = Cursor()
    ans.bold = ans.italic = ans.reverse = ans.strikethrough = ans.dim = True
    ans.fg = 0x101
    ans.bg = 0x201
    ans.decoration_fg = 0x301
    return ans


def filled_history_buf(ynum=5, xnum=5, cursor=Cursor()):
    lb = filled_line_buf(ynum, xnum, cursor)
    ans = HistoryBuf(ynum, xnum)
    for i in range(ynum):
        ans.push(lb.line(i))
    return ans


max_attempts = 4 if is_ci else 2
sleep_duration = 4 if is_ci else 2


def retry_on_failure(max_attempts=max_attempts, sleep_duration=sleep_duration):
    def decorator(func):
        @wraps(func)
        def wrapper(*args, **kwargs):
            for attempt in range(max_attempts):
                try:
                    return func(*args, **kwargs)
                except Exception:
                    if attempt < max_attempts - 1:  # Don't sleep on the last attempt
                        time.sleep(sleep_duration)
                        print(f'{func.__name__} failed, retrying in {sleep_duration} seconds', file=sys.stderr)
                    else:
                        raise  # Re-raise the last exception

        return wrapper

    return decorator


def cnv(x: object) -> object:
    if isinstance(x, memoryview):
        x = str(x, 'utf-8')
    return x


def remove_shm(name: str) -> None:
    with suppress(FileNotFoundError):
        fast_data_types.shm_unlink(name)


def unescape_bytes(x: object) -> bytes:
    if not isinstance(x, str):
        raise TypeError(f'Expected an escaped byte string, got: {x!r}')
    return codecs.escape_decode(x.encode())[0]


# The format of the test data shared with the Go VT implementation, described
# in kitty_tests/parser_tests.json


class SharedTestScreen(TypedDict, total=False):
    cols: int
    lines: int
    scrollback: int
    cell_width: int
    cell_height: int
    options: dict[str, object]
    colors: dict[str, str]


class SharedTestLine(TypedDict):
    columns: int


class SharedTestHistoryBuf(TypedDict):
    lines: int
    columns: int


class SharedTestStep(TypedDict, total=False):
    comment: str
    screen: SharedTestScreen
    line: SharedTestLine
    historybuf: SharedTestHistoryBuf
    ops: list[list[object]]
    result: object
    input: str
    graphics: str
    payload: str
    file: str
    file_name: str
    file_removed: bool
    file_metadata: str
    shm: str
    token: str
    events: list[object]
    lines: dict[str, str]
    chars: dict[str, str]
    url_start_at: list[int]
    ansi: dict[str, str]
    visual_lines: dict[str, str]
    cmd_output: dict[str, str]
    cmd_output_ansi: dict[str, str]
    # the ANSI text of the output, placing the images in it
    cmd_output_ansi_placements: dict[str, str]
    # the first row of the output, negative in the history, and the number of its rows, empty if there is none
    cmd_output_range: dict[str, list[int]]
    as_text: dict[str, str]
    continued: dict[str, bool]
    hyperlink_ids: dict[str, list[int]]
    selections: dict[str, list[int]]
    widths: dict[str, list[int]]
    state: dict[str, object]
    linebuf: str
    history: str
    cursor: dict[str, object]
    cells: list[list[object]]
    style_table: dict[str, object]
    cpu_cells: list[list[object]]
    wcswidth: dict[str, int]
    written: str
    written_params: list[object]
    written_template: str
    current_colors: dict[str, str | None]
    response_code: str | None
    images: dict[str, dict[str, object] | None]
    layer_count: int
    layers: list[dict[str, object]]
    layers_scrolled_by: int
    drawn_layers: list[dict[str, object]]
    smooth_scroll_regions: dict[str, dict[str, object]]
    smooth_scroll_region_count: int
    smooth_scroll_overflow: dict[str, dict[str, list[str]]]
    numbered_images: dict[str, dict[str, object] | None]
    callbacks: dict[str, object]
    clear_callbacks: bool
    bidi_records: dict[str, list[object]]
    dirty_lines: list[int]
    bound_glyphs: list[tuple[int, int, str | None]]
    glyph_usage: dict[str, int]
    multiline_chars: Literal['in_bounds', 'not_torn']


class SharedTest(TypedDict):
    name: str
    screen: NotRequired[SharedTestScreen]
    line: NotRequired[SharedTestLine]
    historybuf: NotRequired[SharedTestHistoryBuf]
    steps: list[SharedTestStep]
    # alternatives are a step or a list of steps in the data, always a list once loaded
    combinations: NotRequired[list[list[list[SharedTestStep]]]]


def check_keys(what: str, x: object, allowed: Iterable[str]) -> None:
    # Unknown keys are errors, so that misspelled checks do not silently pass
    if not isinstance(x, dict):
        raise TypeError(f'{what} must be an object, got: {x!r}')
    if unknown := set(x) - set(allowed):
        raise KeyError(f'{what} has unknown keys: {", ".join(sorted(unknown))}')


# the keys of the steps of tests of a line or history buffer, instead of a screen
BUFFER_STEP_KEYS = ('comment', 'line', 'historybuf', 'ops', 'result', 'lines', 'chars', 'url_start_at', 'cells', 'state')


def check_subjects(what: str, x: SharedTest | SharedTestStep) -> None:
    # A test is of a screen, a line or a history buffer
    subjects = [k for k in ('screen', 'line', 'historybuf') if k in x]
    if len(subjects) > 1:
        raise KeyError(f'{what} has more than one of: {", ".join(subjects)}')
    check_keys(f'{what} line', x.get('line', {}), SharedTestLine.__annotations__)
    check_keys(f'{what} historybuf', x.get('historybuf', {}), SharedTestHistoryBuf.__annotations__)


def is_buffer_test(test: SharedTest) -> bool:
    # whether the test is of a line or history buffer, given by the test or its first step
    combinations = test.get('combinations')
    first = combinations[0][0][0] if combinations else test['steps'][0] if test['steps'] else {}
    return any(k in test or k in first for k in ('line', 'historybuf'))


def cursor_from_test_value(attrs: object) -> Cursor:
    # A cursor given by its attributes, colors as in as_test_value()
    if not isinstance(attrs, dict):
        raise TypeError(f'invalid cursor: {attrs!r}')
    c = Cursor()
    for attr, val in attrs.items():
        if attr in ('fg', 'bg', 'decoration_fg'):
            val = 0 if val is None else (int(val[1:], 16) << 8 | 2) if isinstance(val, str) else (int(val) << 8 | 1)
        setattr(c, attr, val)
    return c


def expand_repeated_string(obj: dict[str, object]) -> object:
    # {"repeat": text or [text, ...], "times": n} is the concatenated text n
    # times, usable in place of any string value. Inner objects are expanded
    # first, so they can be nested.
    if 'repeat' not in obj:
        return obj
    check_keys('repeated string', obj, ('repeat', 'times'))
    text, times = obj['repeat'], obj.get('times')
    parts = text if isinstance(text, list) else [text]
    if not parts or not all(isinstance(x, str) for x in parts):
        raise TypeError(f'repeated string must repeat a string or a non-empty list of strings, got: {text!r}')
    if not isinstance(times, int) or isinstance(times, bool) or times < 1:
        raise TypeError(f'repeated string must have a positive integer times, got: {times!r}')
    return ''.join(cast(list[str], parts)) * times


@lru_cache(maxsize=None)
def load_shared_tests(name: str) -> tuple[SharedTest, ...]:
    data = json.loads(read_kitty_resource(name, __name__.rpartition('.')[0]), object_hook=expand_repeated_string)
    check_keys(name, data, ('description', 'tests'))
    tests: list[SharedTest] = []
    for i, test in enumerate(data['tests']):
        what = f'{name} test {test.get("name", i) if isinstance(test, dict) else i}'
        check_keys(what, test, SharedTest.__annotations__)
        check_keys(f'{what} screen', test.get('screen', {}), SharedTestScreen.__annotations__)
        check_subjects(what, test)
        steps = [(f'step {j}', step) for j, step in enumerate(test['steps'])]
        for a, axis in enumerate(test.get('combinations', ())):
            if not isinstance(axis, list) or not axis:
                raise TypeError(f'{what} combination axis {a} must be a non-empty list, got: {axis!r}')
            for j, alt in enumerate(axis):
                if isinstance(alt, list):
                    if not alt:
                        raise ValueError(f'{what} combination axis {a} alternative {j} is an empty list of steps')
                else:
                    axis[j] = alt = [alt]
                steps.extend((f'combination axis {a} alternative {j} step {k}', step) for k, step in enumerate(alt))
        buffer_test = is_buffer_test(test)
        for where, step in steps:
            check_keys(f'{what} {where}', step, SharedTestStep.__annotations__)
            check_keys(f'{what} {where} screen', step.get('screen', {}), SharedTestScreen.__annotations__)
            check_subjects(f'{what} {where}', step)
            if buffer_test:
                if unknown := set(step) - set(BUFFER_STEP_KEYS):
                    raise KeyError(f'{what} {where} has keys that are only for a screen: {", ".join(sorted(unknown))}')
            elif 'line' in step or 'historybuf' in step:
                raise KeyError(f'{what} {where} has a line or history buffer in a test of a screen')
            if step.get('multiline_chars', 'in_bounds') not in ('in_bounds', 'not_torn'):
                raise ValueError(f'{what} {where} has invalid multiline_chars: {step["multiline_chars"]!r}')
        tests.append(cast(SharedTest, test))
    return tuple(tests)


# The value of the position field of a smooth scroll command when no position
# is specified, SMOOTH_SCROLL_NO_POSITION in kitty/screen.h
SMOOTH_SCROLL_NO_POSITION = -(2**31)


# The attributes of the images checked by the shared tests, besides data, frames and displayed_frame
IMAGE_KEYS = ('width', 'height', 'client_id', 'client_number', 'is_4byte_aligned', 'indexed_px_sz', 'root_frame_gap', 'current_frame_index')


# The attributes of the layers checked by the shared tests, besides the rects
LAYER_KEYS = ('group_count', 'z_index', 'image_id', 'ref_id', 'indexed_px_sz', 'is_unscaled', 'smooth_scroll_region', 'sampling_mode')


class GraphicsFrame(TypedDict):
    # A frame after the root frame, as returned by GraphicsManager.image_for_client_id()
    gap: int
    id: int
    data: bytes


class GraphicsImage(TypedDict):
    # The parts of the image returned by GraphicsManager.image_for_client_id() that are not in IMAGE_KEYS
    data: bytes
    root_frame_id: int
    displayed_frame_id: int
    extra_frames: tuple[GraphicsFrame, ...]


def graphics_command_escape_code(keys: str, payload: str) -> str:
    # The input of the graphics command with the given keys and the payload, a byte string, base64 encoded
    data = unescape_bytes(payload)
    ans = '\\x1b_G' + keys
    if data:
        ans += ';' + fast_data_types.base64_encode(data).decode('ascii')
    return ans + '\\x1b\\\\'


def command_fields(event: str, fields: dict[str, object]) -> dict[str, object]:
    # command structs as their specified fields with flags as strings. A field
    # is specified when non-zero, except for the position of smooth scroll
    # commands, for which zero is a valid position. Glyph protocol commands
    # have all the fields that were parsed, as zero is a valid value for them.
    ans: dict[str, object] = {}
    if event == 'glyph_command':
        return {k: v.decode() if isinstance(v, bytes) else as_json(v) for k, v in fields.items()}
    for k, v in fields.items():
        k = k or 'payload'
        if isinstance(v, bytes):
            v = v.decode()
        if event == 'smooth_scroll_command' and k == 'position':
            if v != SMOOTH_SCROLL_NO_POSITION:
                ans[k] = v
        elif v not in (0, '', '\0'):
            ans[k] = v
    return ans


class EventDump(list[str | list[object]]):
    # The dispatches of the parser as in kitty_tests/parser_tests.json: drawn
    # text as strings, merged, everything else as lists
    def __call__(self, window_id: int, *a: object) -> None:
        if not a or a[0] == 'bytes':
            return
        event = str(a[0])
        try:
            args = [command_fields(event, x) if isinstance(x, dict) else cnv(x) for x in a[1:]]
        except UnicodeDecodeError:
            # events with strings that are not valid UTF-8 are not recorded,
            # as the C parser fails to build the arguments of some of them
            return
        if event == 'draw':
            text = str(args[0])
            if self and isinstance(self[-1], str):
                self[-1] += text
            else:
                self.append(text)
        else:
            self.append([event, *args])


def reply_to_pointer_shape(screen: Screen, data: str | bytes) -> None:
    # OSC 22, as handled by Window.set_dynamic_color()
    from kitty.window import set_pointer_shape

    if ret := set_pointer_shape(screen, data if isinstance(data, str) else str(data, 'utf-8', 'replace')):
        screen.send_escape_code_to_child(ESC_OSC, '22;' + ret)


def as_json(x: object) -> object:
    # tuples as lists and sets as sorted lists, for comparison with values from JSON
    if isinstance(x, (list, tuple)):
        return list(map(as_json, x))
    if isinstance(x, (set, frozenset)):
        return sorted(map(as_json, x), key=repr)
    if isinstance(x, dict):
        return {k: as_json(v) for k, v in x.items()}
    return x


CURSOR_SHAPE_NAMES: dict[int, str | None] = {
    NO_CURSOR_SHAPE: None,
    CURSOR_BLOCK: 'block',
    CURSOR_BEAM: 'beam',
    CURSOR_UNDERLINE: 'underline',
    CURSOR_HOLLOW: 'hollow',
}


# the colors of the program running in the terminal, by the names of the kitty
# options that configure them
DYNAMIC_COLOR_OPTIONS = {
    'foreground': 'default_fg',
    'background': 'default_bg',
    'cursor': 'cursor_color',
    'cursor_text_color': 'cursor_text_color',
    'selection_foreground': 'highlight_fg',
    'selection_background': 'highlight_bg',
    'visual_bell_color': 'visual_bell_color',
}


def current_color(cp: ColorProfile, name: str) -> str | None:
    if attr := DYNAMIC_COLOR_OPTIONS.get(name):
        c = getattr(cp, attr)
    elif name.startswith('color') and name[5:].isdigit():
        c = cp.as_color((int(name[5:]) << 8) | 1)
    else:
        raise KeyError(f'Unknown color name: {name}')
    return None if c is None else f'#{c.red:02x}{c.green:02x}{c.blue:02x}'


def as_test_value(attr: str, val: object) -> object:
    # values as in kitty_tests/parser_tests.json: palette colors as their
    # index, RGB as #rrggbb and the default as None, cursor shapes by name
    if attr in ('fg', 'bg', 'decoration_fg') and isinstance(val, int):
        match val & 0xFF:
            case 0:
                return None
            case 1:
                return val >> 8
            case 2:
                return f'#{val >> 8:06x}'
    if attr == 'shape' and isinstance(val, int):
        return CURSOR_SHAPE_NAMES[val]
    return val


def cell_range(pos: list[object]) -> tuple[int, int, int, int]:
    # [x, y] or [x1, y1, x2, y2] of the cells checks
    if len(pos) not in (2, 4) or not all(isinstance(p, int) for p in pos):
        raise ValueError(f'Invalid cell position: {pos!r}')
    x1, y1, x2, y2 = cast(list[int], pos * 2 if len(pos) == 2 else pos)
    return x1, y1, x2, y2


def line_at(s: Screen, y: int) -> Line:
    # negative y for the history, -1 being the line above the screen, as for cpu_cells
    if y >= 0:
        return s.line(y)
    if s.is_using_alternate_linebuf():
        # the history belongs to the main screen, so as for cpu_cells there is
        # no line above the alternate screen
        raise IndexError(f'y out of bounds on the alternate screen: {y}')
    return s.historybuf.line(-y - 1)


def cells_in(pos: list[object]) -> Iterator[tuple[int, int]]:
    x1, y1, x2, y2 = cell_range(pos)
    for y in range(y1, y2 + 1):
        for x in range(x1, x2 + 1):
            yield x, y


def shared_screen_options(options: dict[str, object]) -> dict[str, object]:
    # the options of a screen in the shared tests, as given to create_screen(), detect_url_regex is a list of expressions
    if 'detect_url_regex' in options:
        patterns = options['detect_url_regex']
        if not isinstance(patterns, list):
            raise TypeError(f'detect_url_regex must be a list of expressions, not: {patterns!r}')
        options = {**options, 'detect_url_regex': {str(p): str(p) for p in patterns}}
    return options


class BaseTest(TestCase):
    ae = TestCase.assertEqual
    maxDiff = 2048
    is_ci = is_ci

    def rmtree_ignoring_errors(self, tdir):
        try:
            shutil.rmtree(tdir)
        except FileNotFoundError as err:
            print('Failed to delete the directory:', tdir, 'with error:', err, file=sys.stderr)

    def tearDown(self):
        # Check that every cell of every screen created by the test has a
        # valid index into the style table of the screen
        screens, self._screens_to_verify_styles = getattr(self, '_screens_to_verify_styles', []), []
        for s in screens:
            mismatches = s.test_verify_styles()
            if mismatches:
                self.fail(f'Cell style mismatches: {mismatches}')
        set_options(None)

    def set_options(self, options=None):
        final_options = {'scrollback_pager_history_size': 1024, 'click_interval': 0.5}
        if options:
            final_options.update(options)
        options = Options(merge_result_dicts(defaults._asdict(), final_options))
        finalize_keys(options, {})
        finalize_mouse_mappings(options, {})
        set_options(options)
        return options

    def cmd_to_run_python_code(self, code):
        from kitty.constants import kitty_exe

        return [kitty_exe(), '+runpy', code]

    def create_screen(self, cols=5, lines=5, scrollback=5, cell_width=10, cell_height=20, options=None):
        self.set_options(options)
        s = Callbacks().new_screen(lines, cols, scrollback, cell_width, cell_height)
        if not hasattr(self, '_screens_to_verify_styles'):
            self._screens_to_verify_styles = []
        self._screens_to_verify_styles.append(s)
        return s

    def run_shared_tests(self, name: str, screen_options: dict[str, object] | None = None) -> None:
        # Run the tests in kitty_tests/name, the test data shared with the Go
        # VT implementation, see the description in kitty_tests/parser_tests.json.
        # screen_options override the options of every screen of the tests.
        for test in load_shared_tests(name):
            if combinations := test.get('combinations'):
                for combination in product(*map(enumerate, combinations)):
                    indices = [i for i, _ in combination]
                    with self.subTest(test['name'], combination=indices):
                        steps = [step for _, alt in combination for step in alt] + test['steps']
                        subject = {k: v for k, v in test.items() if k in ('screen', 'line', 'historybuf')}
                        self.run_shared_test(cast(SharedTest, {'name': f'{test["name"]} combination {indices}', **subject, 'steps': steps}), screen_options)
            else:
                with self.subTest(test['name']):
                    self.run_shared_test(test, screen_options)

    def check_image(self, expected: dict[str, object] | None, img: GraphicsImage | None, msg: str) -> None:
        # The images and numbered_images checks of the shared tests, see kitty_tests/parser_tests.json
        if expected is None:
            self.assertIsNone(img, msg)
            return
        self.assertIsNotNone(img, msg)
        assert img is not None
        # frames after the root frame, as {gap, data} and the id of every frame, the root frame first
        frames: list[dict[str, object]] = [{'gap': f['gap'], 'data': f['data']} for f in img['extra_frames']]
        frame_ids = [img['root_frame_id'], *(f['id'] for f in img['extra_frames'])]
        attrs: dict[str, object] = dict(img)
        for key, val in expected.items():
            if key == 'data':
                self.ae(unescape_bytes(val), img['data'], f'{msg} {key}')
            elif key == 'frames':
                if not isinstance(val, list):
                    raise TypeError(f'{msg}: invalid frames: {val!r}')
                self.ae(len(val), len(frames), f'{msg} number of frames')
                for i, (want, got) in enumerate(zip(val, frames)):
                    check_keys(f'{msg} frame {i}', want, ('gap', 'data'))
                    for k, v in want.items():
                        self.ae(unescape_bytes(v) if k == 'data' else v, got[k], f'{msg} frame {i} {k}')
            elif key == 'displayed_frame':
                displayed = img['displayed_frame_id']
                self.assertIn(displayed, frame_ids, f'{msg} {key}: the displayed frame {displayed} is not a frame of the image')
                self.ae(val, frame_ids.index(displayed), f'{msg} {key}')
            elif key in IMAGE_KEYS:
                self.ae(val, attrs[key], f'{msg} {key}')
            else:
                raise KeyError(f'{msg}: unknown image key: {key}')

    def check_layers(self, expected: list[dict[str, object]], layers: tuple[dict[str, object], ...], msg: str) -> None:
        # The layers check of the shared tests, see kitty_tests/parser_tests.json
        self.ae(len(expected), len(layers), f'{msg}: number of layers')
        for i, (want, got) in enumerate(zip(expected, layers)):
            for key, val in want.items():
                if key in ('src_rect', 'dest_rect', 'sample_rect'):
                    if not isinstance(val, list) or len(val) != 4:
                        raise TypeError(f'{msg}: invalid {key}: {val!r}')
                    rect = cast(dict[str, float], got[key])
                    for side, x in zip(('left', 'top', 'right', 'bottom'), cast(list[float], val)):
                        self.assertAlmostEqual(x, rect[side], delta=0.0001, msg=f'{msg} {i} {key} {side}')
                elif key in LAYER_KEYS:
                    self.ae(val, got[key], f'{msg} {i} {key}')
                else:
                    raise KeyError(f'{msg}: unknown layer key: {key}')

    def check_multiline_chars(self, s: Screen, not_torn: bool, msg: str) -> None:
        # The multiline_chars check of the shared tests, see kitty_tests/parser_tests.json
        first = 0 if s.is_using_alternate_linebuf() else -s.historybuf.count

        def cell(x: int, y: int) -> tuple[int, int, int] | None:
            # the x, y and scale of a cell of a multiline char
            c = s.cpu_cells(y, x)
            mcd = c['mcd']
            return (int(c['x']), int(c['y']), int(mcd['scale'])) if mcd and mcd['scale'] > 1 else None

        def continues(above: tuple[int, int, int] | None, below: tuple[int, int, int] | None) -> bool:
            # below is the next row of the same char as above
            return above is not None and below is not None and below == (above[0], above[1] + 1, above[2])

        for y in range(first, s.lines):
            for x in range(s.columns):
                if (c := cell(x, y)) is None or (y > first and continues(cell(x, y - 1), c)):
                    continue
                last = c
                n = 1
                while y + n < s.lines and continues(last, below := cell(x, y + n)):
                    last = below
                    n += 1
                _, cy, scale = c
                where = f'{msg} multiline char run at ({x}, {y}): y={cy} rows={n} scale={scale}'
                self.assertLessEqual(cy + n, scale, where)
                if not_torn:
                    if cy > 0:
                        self.ae(y, first, f'{where} has its top rows removed')
                    if cy + n < scale:
                        self.ae(y + n, s.lines, f'{where} has its bottom rows removed')

    def token_contents(self, data: bytes, wrong: str) -> bytes:
        "The contents of a file or shared memory object for t=T or t=S, the header followed by data"
        marker, token = b'tty-graphics-protocol'.ljust(48, b'\0'), bytes(range(0xA0, 0xB0))
        match wrong:
            case 'marker':
                return marker.upper() + token + data
            case 'short':
                return marker + token[:-1]
        return marker + token + data

    def token_payload(self, name: str, wrong: str) -> str:
        "The payload of t=T or t=S for the file or shared memory object name"
        hex_token = bytes(range(0xA0, 0xB0)).hex()
        match wrong:
            case 'wrong':
                hex_token = hex_token[:-1] + '0'
            case 'uppercase':
                hex_token = hex_token.upper()
            case 'none':
                return name
            case 'nul':
                name += '\0junk'
            case 'ok' | 'marker' | 'short':
                pass
            case _:
                raise ValueError(f'Unknown token: {wrong}')
        return f'{hex_token}:{name}'

    def run_shared_buffer_test(self, test: SharedTest) -> None:
        # A test of a line or history buffer, see the description in kitty_tests/parser_tests.json
        self.set_options()
        subject: Line | HistoryBuf | None = None
        buffers: list[LineBuf] = []  # the line buffers of the lines, as lines do not keep them alive

        def line_of(y: int) -> Line:
            if isinstance(subject, HistoryBuf):
                return subject.line(y)
            if y != 0:
                raise IndexError(f'only line 0 of a line: {y}')
            return cast(Line, subject)

        for i, step in enumerate(test['steps']):
            msg = f'{test["name"]} step {i}'
            if subject is None or 'line' in step or 'historybuf' in step:
                if 'historybuf' in step or ('historybuf' in test and 'line' not in step):
                    hb = step.get('historybuf') or test['historybuf']
                    subject = HistoryBuf(hb['lines'], hb['columns'])
                else:
                    buffers.append(LineBuf(1, (step.get('line') or test['line'])['columns']))
                    subject = buffers[-1].line(0)
            result: object = None
            for name, *args in step.get('ops', ()):
                if not isinstance(name, str):
                    raise TypeError(f'{msg}: invalid op name: {name!r}')
                # cursors are given by their attributes
                args = [cursor_from_test_value(x) if isinstance(x, dict) else x for x in args]
                if isinstance(subject, HistoryBuf):
                    if name == 'push':
                        # a line of the text, written with the cursor if given
                        text, *cursor = args
                        buffers.append(LineBuf(1, subject.xnum))
                        line = buffers[-1].line(0)
                        line.set_text(text, 0, len(text), cursor[0] if cursor else Cursor())
                        result = subject.push(line)
                    elif name == 'rewrap':
                        result = subject = subject.rewrap(*args)
                    elif name == 'set_wrapped_flag':
                        y, flag = args
                        result = subject.line(y).set_wrapped_flag(flag)
                    else:
                        result = getattr(subject, name)(*args)
                elif name == 'copy_char':
                    # from one cell of the line to another
                    src, dest = args
                    result = subject.copy_char(src, subject, dest)
                else:
                    result = getattr(subject, name)(*args)
            if 'result' in step:
                self.ae(step['result'], as_json(result), msg)
            for y, text in step.get('lines', {}).items():
                self.ae(text, str(line_of(int(y))), f'{msg} line: {y}')
            for x, text in step.get('chars', {}).items():
                self.ae(text, line_of(0)[int(x)], f'{msg} char: {x}')
            if 'url_start_at' in step:
                line = line_of(0)
                self.ae(step['url_start_at'], [line.url_start_at(x) for x in range(len(line))], f'{msg} url_start_at')
            for *pos, attrs in step.get('cells', ()):
                if not isinstance(attrs, dict):
                    raise TypeError(f'{msg}: invalid cell attributes: {attrs!r}')
                for x, y in cells_in(pos):
                    cell = line_of(y).cursor_from(x)
                    for attr, val in attrs.items():
                        self.ae(val, as_test_value(attr, getattr(cell, attr)), f'{msg} cell: {x}, {y} {attr}')
            for path, val in step.get('state', {}).items():
                obj: object = subject
                for attr in path.split('.'):
                    obj = getattr(obj, attr)
                self.ae(val, obj, f'{msg} {path}')

    def run_shared_test(self, test: SharedTest, screen_options: dict[str, object] | None = None) -> None:
        if is_buffer_test(test):
            return self.run_shared_buffer_test(test)
        try:
            self.run_shared_screen_test(test, screen_options)
        finally:
            # set by the vg_set_window_limits op
            fast_data_types.vg_set_window_limits()

    def run_shared_screen_test(self, test: SharedTest, screen_options: dict[str, object] | None) -> None:
        screens: list[Screen] = []
        try:
            self._run_shared_screen_test(test, screen_options, screens)
        finally:
            for s in screens:
                # break the reference cycle of the pointer shape handler, screens are not garbage collected
                s.callbacks.set_pointer_shape = lambda data: None

    def _run_shared_screen_test(self, test: SharedTest, screen_options: dict[str, object] | None, screens: list[Screen]) -> None:
        s: Screen | None = None
        for i, step in enumerate(test['steps']):
            msg = f'{test["name"]} step {i}'
            if s is None or 'screen' in step:
                sc: SharedTestScreen = {**test.get('screen', {}), **step.get('screen', {})}
                s = self.create_screen(
                    cols=sc.get('cols', 5),
                    lines=sc.get('lines', 5),
                    scrollback=sc.get('scrollback', 5),
                    cell_width=sc.get('cell_width', 10),
                    cell_height=sc.get('cell_height', 20),
                    options={
                        **shared_screen_options(sc.get('options', {})),
                        **{k: to_color(v, True) for k, v in sc.get('colors', {}).items()},
                        **(screen_options or {}),
                    },
                )
                cell_size = sc.get('cell_width', 10), sc.get('cell_height', 20)
                s.callbacks.set_pointer_shape = partial(reply_to_pointer_shape, s)
                screens.append(s)
            c: Callbacks = s.callbacks
            result: object = None
            for name, *args in step.get('ops', ()):
                if not isinstance(name, str):
                    raise TypeError(f'{msg}: invalid op name: {name!r}')
                if name in ('parse_vg', 'vg_set_window_limits'):
                    # functions of the glyph protocol that are not methods of the screen
                    if name == 'vg_set_window_limits':
                        result = fast_data_types.vg_set_window_limits(*args)
                        continue
                    payload, vb = args
                    if not isinstance(payload, str) or not isinstance(vb, list):
                        raise TypeError(f'{msg}: invalid parse_vg args: {args!r}')
                    try:
                        result = fast_data_types.parse_vg(payload.encode(), tuple(vb))
                    except ValueError as e:
                        result = {'error': str(e)}
                    continue
                if name == 'set':
                    path, val = args
                    if not isinstance(path, str):
                        raise TypeError(f'{msg}: invalid attribute path: {path!r}')
                    obj_name, _, attr = path.rpartition('.')
                    setattr(getattr(s, obj_name) if obj_name else s, attr, val)
                    continue
                if name in ('set_mode', 'reset_mode'):
                    # modes by name, as their values are internal to kitty
                    args = [getattr(fast_data_types, x) if isinstance(x, str) else x for x in args]
                elif name == 'scroll':
                    # as are the scroll amounts SCROLL_LINE, SCROLL_PAGE and SCROLL_FULL
                    args = [getattr(fast_data_types, x) if isinstance(x, str) and x.startswith('SCROLL_') else x for x in args]
                elif name == 'start_selection':
                    # and the extend modes EXTEND_CELL, EXTEND_WORD, ...
                    args = [getattr(fast_data_types, x) if isinstance(x, str) and x.startswith('EXTEND_') else x for x in args]
                func: object = s
                for x in name.split('.'):
                    func = getattr(func, x)
                result = cast(Callable[..., object], func)(*args)
                if name == 'rescale_images':
                    cell_size = args[0], args[1]
            if 'result' in step:
                self.ae(step['result'], as_json(result), msg)
            if 'file' in step:
                if 'payload' in step:
                    raise KeyError(f'{msg}: file and payload are alternatives')
                # the payload is the name of a file with these contents
                tdir = tempfile.TemporaryDirectory()
                self.addCleanup(tdir.cleanup)
                path = os.path.join(tdir.name, step.get('file_name', 'image'))
                contents = unescape_bytes(step['file'])
                payload = path
                if token := step.get('token'):
                    contents = self.token_contents(contents, token)
                    payload = self.token_payload(path, token)
                with open(path, 'wb') as f:
                    f.write(contents)
                step = {**step, 'payload': payload}
                if wrong := step.get('file_metadata'):
                    st = os.stat(path)
                    metadata = {'size': st.st_size, 'mtime': st.st_mtime_ns, 'ctime': st.st_ctime_ns, 'file_id': st.st_ino}
                    sid = system_id()
                    if wrong == 'system_id':
                        sid = '0' * len(sid)
                    elif wrong == 'no_system_id':
                        sid = ''
                    elif wrong != 'ok':
                        metadata[wrong] += 1
                    step['payload'] = ':'.join(map(str, (*metadata.values(), sid, path)))
            shm_name = ''
            if 'shm' in step:
                if 'payload' in step or 'file' in step:
                    raise KeyError(f'{msg}: shm, file and payload are alternatives')
                shm_name = f'/kitty-json-{os.getpid()}'
                fast_data_types.shm_write(shm_name, self.token_contents(unescape_bytes(step['shm']), step['token']))
                self.addCleanup(remove_shm, shm_name)
                step = {**step, 'payload': self.token_payload(shm_name, step['token'])}
            if 'graphics' in step or 'payload' in step:
                if 'input' in step or 'graphics' not in step:
                    raise KeyError(f'{msg}: payload and input need a graphics command, and are alternatives')
                step = {**step, 'input': graphics_command_escape_code(step['graphics'], step.get('payload', ''))}
                c.clear()  # so that written is the response to the command
            if 'input' in step:
                events = EventDump()
                parse_bytes(s, unescape_bytes(step['input']), events)
                if 'events' in step:
                    self.ae(step['events'], events, msg)
            for y, text in step.get('lines', {}).items():
                self.ae(text, str(line_at(s, int(y))), f'{msg} line: {y}')
            for y, text in step.get('ansi', {}).items():
                self.ae(text, line_at(s, int(y)).as_ansi(), f'{msg} line: {y}')
            for y, text in step.get('visual_lines', {}).items():
                if not 0 <= int(y) < s.lines:
                    raise IndexError(f'{msg} visual line out of bounds: {y}')
                self.ae(text, str(s.visual_line(int(y))), f'{msg} visual line: {y}')
            for key, as_ansi, with_placements in (
                ('cmd_output', False, False),
                ('cmd_output_ansi', True, False),
                ('cmd_output_ansi_placements', True, True),
            ):
                for which, text in step.get(key, {}).items():
                    output: list[str] = []
                    s.cmd_output(int(which), output.append, as_ansi, False, False, False, with_placements)
                    self.ae(text, ''.join(output), f'{msg} {key}: {which}')
            for which, expected in step.get('cmd_output_range', {}).items():
                r = s.cmd_output_range(int(which))
                self.ae(expected, list(r) if r is not None else [], f'{msg} cmd_output_range: {which}')
            if 'as_text' in step:
                from kitty.window import as_text

                for flags, text in step['as_text'].items():
                    self.ae(text, as_text(s, **{f: True for f in flags.split(',') if f}), f'{msg} as_text: {flags}')
            for y, cont in step.get('continued', {}).items():
                self.ae(cont, s.linebuf.is_continued(int(y)), msg)
            for y, widths in step.get('widths', {}).items():
                line = s.line(int(y))
                self.ae(widths, [line.width(x) for x in range(s.columns)], msg)
            for y, ids in step.get('hyperlink_ids', {}).items():
                self.ae(ids, list(s.line(int(y)).hyperlink_ids()), msg)
            if 'selections' in step:
                sel = s.current_selections()
                # the rows of the renderer that are not of the screen, for the line above it, come first
                extra = len(sel) // s.columns - s.lines
                for y, flags in step['selections'].items():
                    if not 0 <= int(y) < s.lines:
                        raise IndexError(f'{msg} selections line out of bounds: {y}')
                    start = (int(y) + extra) * s.columns
                    self.ae(flags, list(sel[start : start + s.columns]), f'{msg} selections line: {y}')
            for path, val in step.get('state', {}).items():
                obj: object = s
                for attr in path.split('.'):
                    obj = getattr(obj, attr)
                if isinstance(obj, bytes):
                    obj = obj.decode()
                self.ae(val, obj, f'{msg} {path}')
            if 'linebuf' in step:
                self.ae(step['linebuf'], str(s.linebuf), msg)
            if 'history' in step:
                self.ae(step['history'], str(s.historybuf), msg)
            for attr, val in step.get('cursor', {}).items():
                self.ae(val, as_test_value(attr, getattr(s.cursor, attr)), msg)
            for *pos, attrs in step.get('cells', ()):
                if not isinstance(attrs, dict):
                    raise TypeError(f'{msg}: invalid cell attributes: {attrs!r}')
                for x, y in cells_in(pos):
                    cell = line_at(s, y).cursor_from(x)
                    for attr, val in attrs.items():
                        self.ae(val, as_test_value(attr, getattr(cell, attr)), f'{msg} cell: {x}, {y} {attr}')
            if 'style_table' in step:
                info = s.style_table_info()
                self.ae(step['style_table'], {k: info[k] for k in step['style_table']}, f'{msg} style_table')
            for *pos, attrs in step.get('cpu_cells', ()):
                if not isinstance(attrs, dict):
                    raise TypeError(f'{msg}: invalid cell attributes: {attrs!r}')
                for x, y in cells_in(pos):
                    cpu_cell = s.cpu_cells(y, x)
                    for key, val in attrs.items():
                        actual = cpu_cell[key]
                        if isinstance(val, dict) and isinstance(actual, dict):
                            # mcd is compared for the given keys only
                            actual = {k: actual[k] for k in val}
                        self.ae(val, actual, f'{msg} cpu_cell: {x}, {y} {key}')
            for text, width in step.get('wcswidth', {}).items():
                self.ae(width, fast_data_types.wcswidth(text), msg)
            if 'written' in step:
                self.ae(unescape_bytes(step['written']), c.wtcbuf, msg)
            if 'written_template' in step:
                # with the version of kitty for {primary}, {secondary} and {version}, as in the replies to CSI > c and XTVERSION
                from kitty.constants import version

                expected = step['written_template'].replace('{primary}', str(version.major + 4000)).replace('{secondary}', str(version.minor))
                expected = expected.replace('{version}', f'{version.major}.{version.minor}.{version.patch}')
                self.ae(unescape_bytes(expected), c.wtcbuf, msg)
            if 'current_colors' in step:
                self.ae(step['current_colors'], {name: current_color(s.color_profile, name) for name in step['current_colors']}, msg)
            if 'written_params' in step:
                prefix, params, suffix = step['written_params']
                if not isinstance(params, list):
                    raise TypeError(f'{msg}: invalid written_params: {params!r}')
                pb, sb, w = unescape_bytes(prefix), unescape_bytes(suffix), c.wtcbuf
                self.assertTrue(w.startswith(pb) and w.endswith(sb) and len(w) >= len(pb) + len(sb), f'{msg} written: {w!r}')
                middle = w[len(pb) : len(w) - len(sb)]
                self.ae(sorted(str(x).encode() for x in params), sorted(middle.split(b';')) if middle else [], msg)
            if 'file_removed' in step:
                if shm_name:
                    removed = False
                    try:
                        fast_data_types.shm_unlink(shm_name)
                    except FileNotFoundError:
                        removed = True
                else:
                    removed = not os.path.exists(path)
                self.ae(step['file_removed'], removed, f'{msg} file_removed')
            if 'response_code' in step:
                response = c.wtcbuf.decode('ascii')
                self.ae(step['response_code'], response.partition(';')[2].partition('\x1b')[0].partition(':')[0] if response else None, msg)
            self.assertTrue(s.grman.client_id_index_is_valid(), f'{msg}: client id index')
            for key, lookup in (('images', s.grman.image_for_client_id), ('numbered_images', s.grman.image_for_client_number)):
                for ident, expected in step.get(key, {}).items():
                    self.check_image(expected, cast(GraphicsImage | None, lookup(int(ident))), f'{msg} {key}: {ident}')
            if 'layer_count' in step or 'layers' in step:
                # the layers as if the screen was scrolled back by layers_scrolled_by, without the smooth scroll regions
                scrolled_by = step.get('layers_scrolled_by', s.scrolled_by)
                layers = s.grman.update_layers(scrolled_by, -1, -1, 2 / s.columns, 2 / s.lines, s.columns, s.lines, *cell_size)
                if 'layer_count' in step:
                    self.ae(step['layer_count'], len(layers), f'{msg} layer_count')
                if 'layers' in step:
                    self.check_layers(step['layers'], layers, f'{msg} layers')
            if 'drawn_layers' in step:
                # the layers as they are drawn, with the smooth scroll regions
                self.check_layers(step['drawn_layers'], s.update_graphics_layers(), f'{msg} drawn_layers')
            if 'smooth_scroll_region_count' in step:
                self.ae(step['smooth_scroll_region_count'], len(s.smooth_scroll_regions()), f'{msg} smooth_scroll_region_count')
            for ident, expected_region in step.get('smooth_scroll_regions', {}).items():
                regions = {r['id']: r for r in s.smooth_scroll_regions()}
                self.assertIn(int(ident), regions, f'{msg} smooth_scroll_regions: {ident}')
                for key, val in expected_region.items():
                    self.ae(val, regions[int(ident)][key], f'{msg} smooth_scroll_regions: {ident} {key}')
            for ident, sides in step.get('smooth_scroll_overflow', {}).items():
                for side, rows in sides.items():
                    if side not in ('before', 'after'):
                        raise KeyError(f'{msg}: invalid smooth_scroll_overflow side: {side}')
                    self.ae(tuple(rows), s.smooth_scroll_overflow(int(ident), side == 'before'), f'{msg} smooth_scroll_overflow: {ident} {side}')
            for y, record in step.get('bidi_records', {}).items():
                self.ae(tuple(record), s.test_bidi_line_record(int(y)), f'{msg} bidi_records: {y}')
            if 'dirty_lines' in step:
                self.ae(step['dirty_lines'], list(s.linebuf.dirty_lines()), f'{msg} dirty_lines')
            for x, y, payload in step.get('bound_glyphs', ()):
                self.ae(payload, s.registered_glyph_at(x, y), f'{msg} bound_glyphs: {x}, {y}')
            if 'glyph_usage' in step:
                # only the keys given are checked, the memory only on 64 bit systems, as it is counted with the sizes of C structs
                usage = s.glyph_usage()
                expected = {k: v for k, v in step['glyph_usage'].items() if sys.maxsize > 2**32 or not k.endswith('_memory')}
                self.ae(expected, {k: usage[k] for k in expected}, f'{msg} glyph_usage')
            for attr, val in step.get('callbacks', {}).items():
                self.ae(val, as_json(getattr(c, attr)), msg)
            if 'multiline_chars' in step:
                self.check_multiline_chars(s, step['multiline_chars'] == 'not_torn', msg)
            if step.get('clear_callbacks'):
                c.clear()

    def create_pty(
        self,
        argv=None,
        cols=80,
        lines=100,
        scrollback=100,
        cell_width=10,
        cell_height=20,
        options=None,
        cwd=None,
        env=None,
        stdin_fd=None,
        needs_da1=False,
    ):
        self.set_options(options)
        return PTY(
            argv,
            lines,
            cols,
            scrollback,
            cell_width,
            cell_height,
            cwd,
            env,
            stdin_fd=stdin_fd,
            needs_da1=needs_da1,
        )

    def assertEqualAttributes(self, c1, c2):
        x1, y1, c1.x, c1.y = c1.x, c1.y, 0, 0
        x2, y2, c2.x, c2.y = c2.x, c2.y, 0, 0
        try:
            self.assertEqual(c1, c2)
        finally:
            c1.x, c1.y, c2.x, c2.y = x1, y1, x2, y2


debug_stdout = debug_stderr = -1


@contextmanager
def forwardable_stdio():
    global debug_stderr, debug_stdout
    debug_stdout = fd = os.dup(sys.stdout.fileno())
    os.set_inheritable(fd, True)
    debug_stderr = fd = os.dup(sys.stderr.fileno())
    os.set_inheritable(fd, True)
    try:
        yield
    finally:
        os.close(debug_stderr)
        os.close(debug_stdout)
        debug_stderr = debug_stdout = -1


class PTY:
    def __init__(
        self,
        argv=None,
        rows=25,
        columns=80,
        scrollback=100,
        cell_width=10,
        cell_height=20,
        cwd=None,
        env=None,
        stdin_fd=None,
        needs_da1=True,
        window_id=0,
        log_data_flow=False,
    ):
        self.log_data_flow = log_data_flow
        if isinstance(argv, str):
            argv = shlex.split(argv)
        self.write_buf = b''
        self.child_pid = 0
        self.child_waited_for = False
        self.child_exit_status = None
        self.cell_width = cell_width
        self.cell_height = cell_height
        if argv is None:
            from kitty.child import openpty

            self.master_fd, self.slave_fd = openpty()
            self.initial_termios_state = termios.tcgetattr(self.master_fd)
        else:
            self.child_pid, self.master_fd = self.spawn_child(argv, rows, columns, cwd, env, stdin_fd)
        if stdin_fd is not None:
            os.close(stdin_fd)
        os.set_blocking(self.master_fd, False)
        self.set_window_size(rows=rows, columns=columns)
        self.needs_da1 = needs_da1
        self.callbacks = Callbacks(self)
        self.screen = self.callbacks.new_screen(rows, columns, scrollback, cell_width, cell_height, window_id)
        self.received_bytes = b''

    def spawn_child(self, argv, rows, columns, cwd, env, stdin_fd):
        # Do not use pty.fork() as that runs Python code in the forked child
        # before exec(), and macOS (since Tahoe 26.2) sometimes kills processes
        # that do anything non-trivial between fork() and exec() with SIGKILL.
        # spawn() does all the child setup in C using only async-signal-safe
        # functions. The window size is set before spawning so that the child
        # sees the correct size from the start.
        from kitty.child import openpty
        from kitty.constants import kitten_exe
        from kitty.fast_data_types import spawn

        master, slave = openpty()
        try:
            s = struct.pack('HHHH', rows, columns, columns * self.cell_width, rows * self.cell_height)
            fcntl.ioctl(master, termios.TIOCSWINSZ, s)
            env = dict(os.environ if env is None else env)
            pass_fds: tuple[int, ...] = ()
            if debug_stdout > -1:
                env['KITTY_STDIO_FORWARDED'] = str(debug_stdout)
                pass_fds = (debug_stdout, debug_stderr)
            ready_read_fd, ready_write_fd = os.pipe()
            try:
                pid = spawn(
                    argv[0],
                    cwd or os.getcwd(),
                    tuple(argv),
                    tuple(f'{k}={v}' for k, v in env.items()),
                    master,
                    slave,
                    -1 if stdin_fd is None else stdin_fd,
                    -1,
                    ready_read_fd,
                    ready_write_fd,
                    (),
                    kitten_exe(),
                    False,
                    pass_fds,
                )
            finally:
                os.close(ready_read_fd)
                # Closing the write end tells the child it can exec
                os.close(ready_write_fd)
        except BaseException:
            os.close(master)
            raise
        finally:
            os.close(slave)
        return pid, master

    def reset_termios_state(self):
        if s := getattr(self, 'initial_termios_state', None):
            termios.tcsetattr(self.master_fd, termios.TCSANOW, s)

    def turn_off_echo(self):
        s = termios.tcgetattr(self.master_fd)
        s[3] &= ~termios.ECHO
        termios.tcsetattr(self.master_fd, termios.TCSANOW, s)

    def is_echo_on(self):
        s = termios.tcgetattr(self.master_fd)
        return True if s[3] & termios.ECHO else False

    def __enter__(self):
        return self

    def __exit__(self, *a):
        self.__del__()

    def __del__(self):
        if hasattr(self, 'master_fd'):
            os.close(self.master_fd)
            del self.master_fd
        if hasattr(self, 'slave_fd'):
            os.close(self.slave_fd)
            del self.slave_fd
        if getattr(self, 'child_pid', 0) > 0 and not self.child_waited_for:
            st = time.monotonic()
            while time.monotonic() - st < 2:
                pid, ec = os.waitpid(self.child_pid, os.WNOHANG)
                if pid == self.child_pid:
                    self.child_waited_for = True
                    break
                time.sleep(0.1)
            if not self.child_waited_for:
                os.kill(self.child_pid, signal.SIGKILL)
                os.waitpid(self.child_pid, 0)
                self.child_waited_for = True

    def write_to_child(self, data, flush=False):
        if isinstance(data, str):
            data = data.encode('utf-8')
        if self.log_data_flow:
            print('t -> c:', bytes(data))
        self.write_buf += data
        if flush:
            self.process_input_from_child(0)

    def send_da1_response(self, data: str) -> None:
        self.write_to_child('\x1b[' + data, flush=False)  # ]]]]]]

    def send_cmd_to_child(self, cmd, flush=False):
        self.callbacks.last_cmd_exit_status = sys.maxsize
        self.last_cmd = cmd
        self.write_to_child(cmd + '\r', flush=flush)

    def process_input_from_child(self, timeout=10):
        rd, wd, _ = select.select([self.master_fd], [self.master_fd] if self.write_buf else [], [], max(0, timeout))
        if wd:
            n = os.write(self.master_fd, self.write_buf)
            self.write_buf = self.write_buf[n:]

        bytes_read = 0
        if rd:
            data = os.read(self.master_fd, io.DEFAULT_BUFFER_SIZE)
            bytes_read += len(data)
            self.received_bytes += data
            if self.log_data_flow:
                print('c -> t:', data)
            parse_bytes(self.screen, data)
        return bytes_read

    def wait_till(self, q, timeout=10, timeout_msg=None):
        end_time = time.monotonic() + timeout
        while not q() and time.monotonic() <= end_time:
            try:
                self.process_input_from_child(timeout=end_time - time.monotonic())
            except OSError as e:
                if not q():
                    raise Exception(f'Failed to read from pty with error: {e}. {self.screen_contents_for_error()}') from e
                return
        if not q():
            msg = 'The condition was not met'
            if timeout_msg is not None:
                msg = timeout_msg()
            if not msg.endswith('\n'):
                msg += '. '
            raise TimeoutError(f'Timed out after {timeout} seconds: {msg}{self.screen_contents_for_error()}')

    def reap_child(self):
        """Reap the child if it has exited, without blocking. Returns the wait
        status of the child or None if it is still running."""
        if self.child_exit_status is None and not self.child_waited_for:
            si_pid, status = os.waitpid(self.child_pid, os.WNOHANG)
            if si_pid == self.child_pid:
                # The child has been reaped, calling waitpid() on it again
                # would fail with ECHILD, so remember its status.
                self.child_waited_for = True
                self.child_exit_status = status
        return self.child_exit_status

    def wait_till_child_exits(self, timeout=30 if BaseTest.is_ci else 10, require_exit_code=None):
        end_time = time.monotonic() + timeout
        while time.monotonic() <= end_time:
            status = self.reap_child()
            if status is not None:
                with suppress(OSError):
                    while self.process_input_from_child(timeout=0):
                        pass
                if os.WIFSIGNALED(status):
                    sig = os.WTERMSIG(status)
                    try:
                        signame = signal.Signals(sig).name
                    except ValueError:
                        signame = str(sig)
                    raise AssertionError(
                        f'Child was killed by signal: {signame} after sending {len(self.received_bytes)} bytes. {self.screen_contents_for_error()}'
                    )
                ec = os.waitstatus_to_exitcode(status)
                if require_exit_code is not None and ec != require_exit_code:
                    raise AssertionError(f'Child exited with exit status: {status} code: {ec} != {require_exit_code}. {self.screen_contents_for_error()}')
                return status
            with suppress(OSError):
                self.process_input_from_child(timeout=0.02)
        raise AssertionError(f'Child did not exit in {timeout} seconds. {self.screen_contents_for_error()}')

    def set_window_size(self, rows=25, columns=80, send_signal=True):
        if hasattr(self, 'screen'):
            self.screen.resize(rows, columns)
        if send_signal:
            x_pixels = columns * self.cell_width
            y_pixels = rows * self.cell_height
            s = struct.pack('HHHH', rows, columns, x_pixels, y_pixels)
            fcntl.ioctl(self.master_fd, termios.TIOCSWINSZ, s)

    def screen_contents_for_error(self):
        from kitty.window import as_text

        ans = as_text(self.screen, add_history=True, as_ansi=False)
        return f'Screen contents as repr:\n{ans!r}\nScreen contents:\n{ans.rstrip()}'

    def screen_contents(self):
        lines = []
        for i in range(self.screen.lines):
            x = str(self.screen.line(i))
            if x:
                lines.append(x)
        return '\n'.join(lines)

    def last_cmd_output(self, as_ansi=False, add_wrap_markers=False):
        from kitty.window import cmd_output

        return cmd_output(self.screen, as_ansi=as_ansi, add_wrap_markers=add_wrap_markers)
