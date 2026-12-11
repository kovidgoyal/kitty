#!/usr/bin/env python
# License: GPLv3 Copyright: 2024, Kovid Goyal <kovid at kovidgoyal.net>


import sys
from functools import partial

from kitty.conf.types import Definition
from kitty.constants import appname
from kitty.simple_cli_definitions import CONFIG_HELP, CompletionSpec

definition = Definition(
    '!kittens.pager',
)

agr = definition.add_group
egr = definition.end_group
opt = definition.add_option
map = definition.add_map

# pager {{{
agr('pager', 'Pager')

opt(
    'wheel_scroll_multiplier',
    '5.0',
    option_type='positive_float',
    long_text="""
The number of lines to scroll for a click of a mouse wheel. Wheels and
touchpads that scroll by pixels scroll by the lines the pixels cover instead.
""",
)
egr()  # }}}

# shortcuts {{{
agr('shortcuts', 'Keyboard shortcuts')

map('Quit', 'quit --allow-fallback=shifted,ascii q quit')
map('Quit', 'quit esc quit')
map('Quit', 'quit --allow-fallback=shifted,ascii ctrl+c quit')

map('Scroll down', 'scroll_down --allow-fallback=shifted,ascii j scroll_by 1')
map('Scroll down', 'scroll_down down scroll_by 1')
map('Scroll down', 'scroll_down enter scroll_by 1')
map('Scroll down', 'scroll_down --allow-fallback=shifted,ascii ctrl+n scroll_by 1')
map('Scroll down', 'scroll_down --allow-fallback=shifted,ascii ctrl+e scroll_by 1')

map('Scroll up', 'scroll_up --allow-fallback=shifted,ascii k scroll_by -1')
map('Scroll up', 'scroll_up up scroll_by -1')
map('Scroll up', 'scroll_up --allow-fallback=shifted,ascii ctrl+p scroll_by -1')
map('Scroll up', 'scroll_up --allow-fallback=shifted,ascii ctrl+y scroll_by -1')

map('Scroll to top', 'scroll_top home scroll_to start')
map('Scroll to top', 'scroll_top --allow-fallback=shifted,ascii g scroll_to start')
map('Scroll to top', 'scroll_top < scroll_to start')

map('Scroll to bottom', 'scroll_bottom end scroll_to end')
map('Scroll to bottom', 'scroll_bottom --allow-fallback=shifted,ascii shift+g scroll_to end')
map('Scroll to bottom', 'scroll_bottom > scroll_to end')

map('Scroll to next page', 'scroll_page_down page_down scroll_to next-page')
map('Scroll to next page', 'scroll_page_down space scroll_to next-page')
map('Scroll to next page', 'scroll_page_down --allow-fallback=shifted,ascii f scroll_to next-page')
map('Scroll to next page', 'scroll_page_down --allow-fallback=shifted,ascii ctrl+f scroll_to next-page')

map('Scroll to previous page', 'scroll_page_up page_up scroll_to prev-page')
map('Scroll to previous page', 'scroll_page_up --allow-fallback=shifted,ascii b scroll_to prev-page')
map('Scroll to previous page', 'scroll_page_up --allow-fallback=shifted,ascii ctrl+b scroll_to prev-page')

map('Scroll down half page', 'scroll_half_page_down --allow-fallback=shifted,ascii d scroll_to next-half-page')
map('Scroll down half page', 'scroll_half_page_down --allow-fallback=shifted,ascii ctrl+d scroll_to next-half-page')

map('Scroll up half page', 'scroll_half_page_up --allow-fallback=shifted,ascii u scroll_to prev-half-page')
map('Scroll up half page', 'scroll_half_page_up --allow-fallback=shifted,ascii ctrl+u scroll_to prev-half-page')

map(
    'Scroll right half page',
    'scroll_right right scroll_sideways half-page-right',
    long_text="""
Scroll sideways, when lines are not wrapped. Use, for example,
:code:`scroll_sideways 4` to scroll by a number of columns, to the left if negative.
""",
)
map('Scroll right half page', 'scroll_right --allow-fallback=shifted,ascii alt+) scroll_sideways half-page-right')

map('Scroll left half page', 'scroll_left left scroll_sideways half-page-left')
map('Scroll left half page', 'scroll_left --allow-fallback=shifted,ascii alt+( scroll_sideways half-page-left')

map('Scroll to the end of the longest line shown', 'scroll_line_end ctrl+right scroll_to line-end')
map('Scroll to the end of the longest line shown', 'scroll_line_end --allow-fallback=shifted,ascii alt+} scroll_to line-end')

map('Scroll to the start of lines', 'scroll_line_start ctrl+left scroll_to line-start')
map('Scroll to the start of lines', 'scroll_line_start --allow-fallback=shifted,ascii alt+{ scroll_to line-start')

map(
    'Toggle wrapping of lines',
    'toggle_wrap --allow-fallback=shifted,ascii ->shift+s toggle_wrap',
    long_text="""
Lines that are wider than the window are wrapped onto the rows below them, or
cut at the right edge of the window, in which case the window can be scrolled
sideways to show the rest of them.
""",
)
egr()  # }}}

OPTIONS = partial(
    """\
--role
default=pager
choices=pager,scrollback
The role the pager is used for. The default is a standard less like pager.


--follow
type=bool-set
Keep showing the end of the text as it grows, if the end is shown. A file is
also read for more data forever, starting again from its beginning if it is
truncated.


--config
type=list
completion=type:file ext:conf group:"Config files" kwds:none,NONE
{config_help}


--override -o
type=list
Override individual configuration options, can be specified multiple times.
Syntax: :italic:`name=value`. For example: :italic:`-o wheel_scroll_multiplier=3`
""".format,
    config_help=CONFIG_HELP.format(conf_name='pager', appname=appname),
)

help_text = """\
Display text in a pager with various features such as searching, copy/paste, etc.
Text can come from the specified file or from STDIN. If no filename is specified
and STDIN is not a TTY, it is used.
"""
usage = '[filename]'


def main(args: list[str]) -> None:
    raise SystemExit('Must be run as kitten pager')


if __name__ == '__main__':
    main(sys.argv)
elif __name__ == '__doc__':
    cd = sys.cli_docs  # type: ignore
    cd['usage'] = usage
    cd['options'] = OPTIONS
    cd['help_text'] = help_text
    cd['short_desc'] = 'Display text in a pager with various features'
    cd['args_completion'] = CompletionSpec.from_string('type:file mime:text/* group:"Text files"')
elif __name__ == '__conf__':
    sys.options_definition = definition  # type: ignore
