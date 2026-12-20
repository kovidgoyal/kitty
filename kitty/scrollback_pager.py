#!/usr/bin/env python
# License: GPL v3 Copyright: 2026, Kovid Goyal <kovid at kovidgoyal.net>

# The command line of the scrollback_pager, and what kitty gives the pager,
# see Boss.display_scrollback()

import os
from collections.abc import Sequence
from typing import TYPE_CHECKING, NamedTuple

from .constants import kitten_exe, kitty_exe
from .fast_data_types import add_timer, get_boss, monotonic, remove_timer, stdin_stream_close, stdin_stream_start, stdin_stream_write
from .utils import log_error, which

if TYPE_CHECKING:
    from .fast_data_types import Screen, StdinStreamHandle

# An argument of the command line, removed from it, that lists the features
# of kitty the pager supports, separated by commas, such as
# KITTY_PAGER_FEATURES=images,wrap-markers
FEATURES_MARKER = 'KITTY_PAGER_FEATURES='
# The environment variable listing the features kitty provides to the pager,
# for the text it is given, in the same way
PROVIDED_ENV_VAR = 'KITTY_PAGER_PROVIDED'
# images: the text places the images of the screen, which kitty gives the
# pager once it is ready, see Screen.copy_images_for_pager()
# wrap-markers: the rows of the screen end with a \r, followed by a \n only if
# the row is not continued by the next one, as with launch --stdin-add-line-wrap-markers
# live: the input stays open while the pager runs, the lines added to the
# history of the window after it is opened are appended to it, see LiveHistoryFeed
# live-tail: as live, with the rows of the screen as the tail of the input,
# which is replaced, see LIVE_TAIL_START
KNOWN_FEATURES = frozenset({'images', 'wrap-markers', 'live', 'live-tail'})
# The markers of live-tail, the data after the first is the tail, which the
# second removes
LIVE_TAIL_START = b'\x1bP@kitty-pager-tail|start\x1b\\'
LIVE_TAIL_DROP = b'\x1bP@kitty-pager-tail|drop\x1b\\'
# The mark of the start of a shell prompt in the ANSI text of a line, see Line.as_ansi()
PROMPT_START_MARK = b'\x1b]133;A'


class ScrollbackPager(NamedTuple):
    # The command line, without the features marker
    cmd: tuple[str, ...]
    # The features of kitty the pager supports
    features: frozenset[str]
    # The index in cmd of the first argument of the pager kitten, after
    # "kitten pager", zero if the pager is not the kitten
    kitten_args_at: int


def kitten_args_start(cmd: Sequence[str]) -> int:
    if not cmd:
        return 0
    exe = os.path.basename(cmd[0])
    if exe == 'kitten' and cmd[1:2] == ['pager']:
        return 2
    if exe == 'kitty' and list(cmd[1:3]) == ['+kitten', 'pager']:
        return 3
    return 0


def parse_scrollback_pager(cmd: Sequence[str]) -> ScrollbackPager:
    # The pager kitten supports all the features, unless the command line
    # lists them
    args: list[str] = []
    features: set[str] | None = None
    for arg in cmd:
        if arg.startswith(FEATURES_MARKER):
            features = features or set()
            features |= {x.strip() for x in arg[len(FEATURES_MARKER) :].split(',')} & KNOWN_FEATURES
        else:
            args.append(arg)
    k = kitten_args_start(args)
    if features is None:
        features = set(KNOWN_FEATURES) if k else set()
    return ScrollbackPager(tuple(args), frozenset(features), k)


def default_scrollback_pager() -> ScrollbackPager:
    return parse_scrollback_pager((kitten_exe(), 'pager'))


def resolve_scrollback_pager(cmd: Sequence[str]) -> ScrollbackPager:
    # With the path of its executable, the pager kitten if the pager is not
    # found. kitten and kitty are those of this kitty, so that the pager
    # kitten is that of the kitty it is the pager of.
    p = parse_scrollback_pager(cmd)
    if not p.cmd:
        return default_scrollback_pager()
    exe = p.cmd[0]
    if not os.path.isabs(exe):
        if exe == 'kitten':
            resolved = kitten_exe()
        elif exe == 'kitty':
            resolved = kitty_exe()
        else:
            resolved = which(exe) or ''
        if not resolved:
            log_error(f'The scrollback_pager {exe} was not found in PATH, falling back to the pager kitten')
            return default_scrollback_pager()
        p = p._replace(cmd=(resolved,) + p.cmd[1:])
    return p


def options_given(args: Sequence[str]) -> set[str]:
    # The names of the long options in the arguments of a kitten
    ans = set()
    for arg in args:
        if arg == '--':
            break
        if arg.startswith('--'):
            ans.add(arg.partition('=')[0])
    return ans


def scrollback_pager_cmdline(
    p: ScrollbackPager,
    input_line_number: int,
    cursor_line: int,
    cursor_column: int,
    provided: frozenset[str],
    kitten_args: Sequence[str] = (),
    title: str = '',
) -> list[str]:
    # provided: the features kitty provides for the text given to the pager
    # kitten_args: arguments added for the pager kitten, as they are
    # title: the title of the window of the pager, which the pager kitten
    # shows in its status line, and sets the title of the window to
    def prepare_arg(x: str) -> str:
        x = x.replace('INPUT_LINE_NUMBER', str(input_line_number))
        x = x.replace('CURSOR_LINE', str(cursor_line))
        x = x.replace('CURSOR_COLUMN', str(cursor_column))
        return x

    cmd = list(map(prepare_arg, p.cmd))
    if k := p.kitten_args_at:
        # the options the command line does not have are added before its
        # arguments, which can be files and the commands of + arguments
        auto: list[str] = []
        if 'images' in p.features:
            auto.append('--role=scrollback')
        if 'wrap-markers' in provided:
            auto.append('--wrap-markers')
        if 'live' in provided or 'live-tail' in provided:
            auto.append('--live-input')
        if title:
            auto.append(f'--title={title}')
        auto += [f'--line={input_line_number}', f'--cursor-line={cursor_line}', f'--cursor-column={cursor_column}']
        given = options_given(cmd[k:])
        cmd[k:k] = [x for x in auto if x.partition('=')[0] not in given] + list(kitten_args)
    elif os.path.basename(cmd[0]) == 'less':
        cmd.append('-+F')  # reset --quit-if-one-screen
    return cmd


def env_for_pager(provided: frozenset[str]) -> dict[str, str]:
    return {PROVIDED_ENV_VAR: ','.join(sorted(provided))}


class StdinStream:
    # The STDIN of a child written to while it runs, see stdin_stream_start().
    # Writing stops, closing it, when the child stops reading it or more than
    # max_pending bytes are waiting to be written.

    def __init__(self, data: bytes, max_pending: int = 64 * 1024 * 1024):
        self.data: bytes | None = data
        self.max_pending = max_pending
        self.initial_size = len(data)
        self.handle: 'StdinStreamHandle | None' = None
        self.closed = False

    def start(self, fd: int) -> None:
        # fd: the write end of the pipe that is the STDIN of the child, which
        # is closed when writing stops
        data, self.data = self.data or b'', None
        if self.closed:
            if data:
                # the data given before it was closed is still written
                stdin_stream_close(stdin_stream_start(fd, data, len(data)))
            else:
                os.close(fd)
            return
        self.handle = stdin_stream_start(fd, data, self.max_pending)

    def write(self, data: bytes) -> bool:
        # Returns False once writing has stopped
        if self.closed:
            return False
        if self.handle is None:
            # the child is not started yet, the data waits for it, as much as once it is started
            pending = (self.data or b'') + data
            # the data it was created with can be more, as when it is started, see stdin_stream_start()
            if len(pending) > max(self.max_pending, self.initial_size):
                log_error('No longer writing to the STDIN of the child, as there is too much pending')
                self.close()
                return False
            self.data = pending
            return True
        if failure := stdin_stream_write(self.handle, data):
            if failure != 'closed':
                log_error(f'No longer writing to the STDIN of the child, as there is {failure}')
            self.close()
        return not self.closed

    def close(self) -> None:
        if not self.closed:
            self.closed = True
            if self.handle is not None:
                stdin_stream_close(self.handle)
                self.handle = None


def live_update(
    screen: 'Screen', reader_id: int, tail: str | None, with_images: bool, final: bool = False, virtual_placements: bytes = b''
) -> tuple[bytes, str | None] | None:
    # The data to append to the input of a live scrollback pager, the lines
    # added to the history of the screen since the last update, and, if tail
    # is not None, the new tail, which replaces tail, with the markers of
    # live-tail, see LIVE_TAIL_START, and the new tail. Empty data when
    # nothing changed. None when the reader is gone. When final, the text is
    # the output of a command that finished, see Window.show_cmd_output(),
    # the end of which, up to the prompt after it, replaces the tail. With
    # with_images, the text places the images of the screen, and the
    # virtual_placements of the images placed since are put before the lines.
    from .window import live_tail_text

    ans = screen.live_history_read(reader_id, with_images)
    if ans is None:
        return None
    data, rows_given = ans
    data = virtual_placements + data
    if tail is None:
        return data, None
    new_tail = live_tail_text(screen, rows_given, with_images)
    if new_tail is None:
        # the tail stays as it is while the alternate screen is used
        new_tail = tail
    if final:
        data += new_tail.encode()
        if (end := data.find(PROMPT_START_MARK)) > -1:
            data = data[:end]
        return LIVE_TAIL_DROP + data, None
    if not data and new_tail == tail:
        return b'', tail
    return LIVE_TAIL_DROP + data + LIVE_TAIL_START + new_tail.encode(), new_tail


# The feeds of live scrollback pagers, by the id of the window they show
live_feeds: dict[int, list['LiveHistoryFeed']] = {}


def wake_live_feeds(window_id: int) -> None:
    # The window got input, or was resized, see Screen.on_live_history_input()
    for feed in live_feeds.get(window_id, ()):
        feed.wakeup()


def close_live_feeds_of(window_id: int) -> None:
    # The window was closed, the feeds of the pagers of it, or that it is the pager of, stop
    for feeds in tuple(live_feeds.values()):
        for feed in tuple(feeds):
            if window_id in (feed.window_id, feed.pager_window_id):
                feed.close()


class LiveHistoryFeed:
    # Appends the lines added to the history of a window to the input of its
    # scrollback pager, with the rows of its screen as the tail of the input,
    # if tail is not None, until either window is closed, or, if
    # until_cmd_finished, the command running in the window finishes, as the
    # input is its output then. The lines are read from the history when the
    # window gets input, at most once per interval, so that there is no cost
    # for the lines added, see HistoryLiveReader, and none at all when there is
    # no input. Reading them stops the moment the pager stops reading its input.

    interval = 1 / 30

    def __init__(
        self,
        window_id: int,
        reader_id: int,
        stream: StdinStream,
        tail: str | None = None,
        with_images: bool = False,
        until_cmd_finished: bool = False,
    ):
        self.window_id, self.reader_id, self.stream = window_id, reader_id, stream
        self.tail, self.with_images = tail, with_images
        # the virtual placements of the images the pager was given, see Screen.pager_virtual_placements()
        self.virtual_placements_sent: set[bytes] = set()
        # the start of the command the output of which is the input
        self.until_cmd_finished, self.cmd_started_at = until_cmd_finished, 0
        if (w := get_boss().window_id_map.get(window_id)) is not None:
            if until_cmd_finished:
                self.cmd_started_at = w.screen.command_started_at
            if with_images:
                self.new_virtual_placements(w.screen)
        self.pager_window_id = 0
        self.timer_id = 0
        self.last_update_at = 0.0
        self.closed = False
        live_feeds.setdefault(window_id, []).append(self)

    def wakeup(self) -> None:
        # Update the pager soon, unless an update is pending
        if not self.timer_id and not self.closed:
            delay = max(0.0, self.last_update_at + self.interval - monotonic())
            self.timer_id = add_timer(self.tick, delay, False)

    def tick(self, timer_id: int | None = None) -> None:
        self.timer_id = 0
        self.last_update_at = monotonic()
        boss = get_boss()
        w = boss.window_id_map.get(self.window_id)
        if w is None or w.destroyed or (self.pager_window_id and self.pager_window_id not in boss.window_id_map):
            self.close()
            return
        # the command finished, or another one started since the last update
        final = self.until_cmd_finished and (not w.screen.command_running or w.screen.command_started_at != self.cmd_started_at)
        virtual_placements = self.new_virtual_placements(w.screen) if self.with_images else b''
        ans = live_update(w.screen, self.reader_id, self.tail, self.with_images, final, virtual_placements)
        if ans is None:
            self.close()
            return
        data, self.tail = ans
        if self.with_images and b'\x1b_G' in data and (pw := boss.window_id_map.get(self.pager_window_id)) is not None:
            # the images the data places that the pager does not have, before it reads the data
            pw.screen.copy_images_for_pager(w.screen, True)
        if (data and not self.stream.write(data)) or final:
            self.close()

    def new_virtual_placements(self, screen: 'Screen') -> bytes:
        # The virtual placements of the images that were not given to the pager
        ans = []
        for cmd in screen.pager_virtual_placements().encode().split(b'\x1b\\'):
            if cmd and cmd not in self.virtual_placements_sent:
                self.virtual_placements_sent.add(cmd)
                ans.append(cmd + b'\x1b\\')
        return b''.join(ans)

    def close(self) -> None:
        if self.closed:
            return
        self.closed = True
        if self.timer_id:
            remove_timer(self.timer_id)
            self.timer_id = 0
        if (feeds := live_feeds.get(self.window_id)) is not None:
            feeds.remove(self)
            if not feeds:
                del live_feeds[self.window_id]
        w = get_boss().window_id_map.get(self.window_id)
        if w is not None and not w.destroyed:
            w.screen.live_history_unsubscribe(self.reader_id)
        self.stream.close()
