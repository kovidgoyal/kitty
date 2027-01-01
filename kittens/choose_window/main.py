#!/usr/bin/env python
# License: GPLv3 Copyright: 2026, Kovid Goyal <kovid at kovidgoyal.net>

import sys

from kitty.conf.types import Definition

definition = Definition(
    '!kittens.choose_window',
)

agr = definition.add_group
egr = definition.end_group
map = definition.add_map

agr('shortcuts', 'Keyboard shortcuts')  # {{{
map('Quit', 'quit esc quit')
map('Quit', 'quit ctrl+c quit')

map('Switch to the selected tab or window', 'accept enter accept')

map('Next', 'next_item right next 1')
map('Next', 'next_item tab next 1')
map('Previous', 'prev_item left next -1')
map('Previous', 'prev_item shift+tab next -1')
map('Below', 'down_item down next down')
map('Above', 'up_item up next up')
map('Page down', 'page_down page_down next page_down')
map('Page up', 'page_up page_up next page_up')
map('First', 'first_item home next first')
map('Last', 'last_item end next last')
egr()  # }}}


def main(args: list[str]) -> None:
    raise SystemExit('This kitten must be used only via the select_tab and select_window actions mapped to shortcuts in kitty.conf')


help_text = 'Switch to another tab or window by choosing it from thumbnails'
usage = ''
OPTIONS = r"""
""".format


if __name__ == '__main__':
    main(sys.argv)
elif __name__ == '__doc__':
    cd = sys.cli_docs  # type: ignore
    cd['usage'] = usage
    cd['options'] = OPTIONS
    cd['help_text'] = help_text
    cd['short_desc'] = help_text
elif __name__ == '__conf__':
    sys.options_definition = definition  # type: ignore
