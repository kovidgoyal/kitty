#!/usr/bin/env python
# License: GPL v3 Copyright: 2026, Kovid Goyal <kovid at kovidgoyal.net>

# The command line of the scrollback_pager, and what kitty gives the pager,
# see Boss.display_scrollback()

import os
from collections.abc import Sequence
from typing import NamedTuple

from .constants import kitten_exe, kitty_exe
from .utils import log_error, which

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
KNOWN_FEATURES = frozenset({'images', 'wrap-markers'})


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
