#!/usr/bin/env python
# License: GPLv3 Copyright: 2020, Kovid Goyal <kovid at kovidgoyal.net>


import os
import sys

from kitty.typing_compat import BossType
from kitty.utils import command_for_open, open_cmd

from ..tui.handler import result_handler

# Must match kittens/remote_file/ssh.go is_ssh_kitten_sentinel. Kept importable
# here because kitty/window.py:handle_remote_file imports it directly.
is_ssh_kitten_sentinel = '!#*&$#($ssh-kitten)(##$'
# Followed by the address of a domain, must match kittens/remote_file/ssh.go
is_domain_sentinel = '!#*&$#($domain)(##$'


def option_text() -> str:
    # The -h short alias was intentionally dropped from --hostname below:
    # Go's cli reserves -h for --help, and the only caller (internal to
    # kitty) uses the long --hostname form.
    return """\
--mode -m
choices=ask,edit,run
default=ask
Which mode to operate in.


--path -p
Path to the remote file.


--hostname
Hostname of the remote host.


--ssh-connection-data
The data used to connect over ssh.
"""


def main(args: list[str]) -> None:
    raise SystemExit('This should be run as kitten remote_file')


@result_handler()
def handle_result(args: list[str], data: str | None, target_window_id: int, boss: BossType) -> None:
    # programs on the remote machine can send results of any type
    if isinstance(data, str) and data:
        from kitty.fast_data_types import get_options

        # The file is in a temporary directory created by the open action in
        # main.go, which must outlive the program opening the file. Anything
        # else is from a program on the remote machine started by the run
        # action, which can write to the terminal, and must not be opened.
        tdir = os.path.dirname(data)
        if not os.path.basename(tdir).startswith('kitty-remote-file-open-') or not os.path.isfile(data):
            return
        boss.atexit.rmtree(tdir)
        cmd = command_for_open(get_options().open_url_with)
        open_cmd(cmd, data)


if __name__ == '__main__':
    main(sys.argv)
elif __name__ == '__doc__':
    cd = sys.cli_docs  # type: ignore
    cd['usage'] = ''
    cd['options'] = option_text
    cd['help_text'] = 'Ask the user what to do with the remote file. For internal use by kitty, do not run it directly.'
    cd['short_desc'] = 'Handle remote files'
