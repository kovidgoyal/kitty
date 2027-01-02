#!/usr/bin/env python
# License: GPLv3 Copyright: 2024, Kovid Goyal <kovid at kovidgoyal.net>


import sys
from functools import partial

from kitty.conf.types import Definition
from kitty.constants import appname
from kitty.simple_cli_definitions import CONFIG_HELP, CompletionSpec

definition = Definition(
    '!kittens.pager',
    # for the help, see help.go
    has_shortcut_titles=True,
)

agr = definition.add_group
egr = definition.end_group
opt = definition.add_option
map = definition.add_map
mma = definition.add_mouse_map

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

opt(
    'auto_scroll_speed',
    '1',
    option_type='positive_float',
    long_text="""
The speed, in lines per second, at which continuous scrolling starts, limited to
the range from 0.25 to 30. It can be changed while scrolling.
""",
)

opt(
    'pygments_style',
    'default',
    long_text="""
The pygments color scheme to highlight the syntax of files with when the colors
of the terminal are light. See :link:`pygments builtin styles
<https://pygments.org/styles/>` for a list of schemes.
""",
)

opt(
    'dark_pygments_style',
    'github-dark',
    long_text="""
The pygments color scheme to highlight the syntax of files with when the colors
of the terminal are dark. When the terminal switches between light and dark
colors, the files are highlighted again in the other scheme.
""",
)

opt(
    'scrollbar',
    'kitty',
    choices=('kitty', 'yes', 'no'),
    long_text="""
Show a scrollbar at the right edge of the window, drawn with the
:doc:`graphics protocol </graphics-protocol>`, that looks and behaves like the
scrollbar of kitty windows. Its appearance and behavior are controlled by the
:opt:`scrollbar <kitty.scrollbar>` options in :file:`kitty.conf`.
A value of :code:`kitty` means show the scrollbar when :opt:`kitty.scrollbar`
says to, with the view being scrolled meaning that it is not at the end of the
text. A value of :code:`yes` means always show it when the text does not fit in
the window and :code:`no` means never show it.
""",
)

opt(
    'scrollbar_search_marks',
    'yes',
    option_type='to_bool',
    long_text="""
Show marks on the scrollbar where the matches of a search are, see
:opt:`scrollbar_mark_color <kitten-pager.scrollbar_mark_color>`.
While a search has matches, the scrollbar is shown even when it would otherwise
be shown only when the view is scrolled, see :opt:`scrollbar <kitten-pager.scrollbar>`.
""",
)

opt(
    'incremental_search',
    'yes',
    option_type='to_bool',
    long_text="""
Search as the text to search for is typed, as with :code:`less --incsearch`.
Every change to the text goes to its first match from the rows shown before the
search was started, and highlights its matches. Pressing :kbd:`Esc` goes back
to what was shown before, along with the previous search, if any, and pressing
:kbd:`Enter` keeps the search. While typing, a search with a :code:`*` before
the text, that goes on to the next file, only searches the current file, the
search goes on to the other files when :kbd:`Enter` is pressed. Text that is
not a valid search yet, such as a regular expression that is not typed in
full, shows what was shown before the search.
""",
)

opt(
    'incremental_filter',
    'yes',
    option_type='to_bool',
    long_text="""
Show only the lines that match the pattern to filter with, typed after
pressing :kbd:`&`, as it is typed. Pressing :kbd:`Esc` goes back to the lines shown before, and
pressing :kbd:`Enter` keeps the filter. A pattern that is not valid yet, such
as a regular expression that is not typed in full, shows the lines shown
before.
""",
)

opt(
    'jump_target',
    '1',
    long_text="""
The row of the window at which the line gone to by a jump is shown, as with
:code:`less --jump-target`. The jumps are those to a match of a search, to a
line number, such as with :kbd:`g` after a count, and to a percentage of the
text. The row can be a number, counting from :code:`1` for the top row, or a
negative number, counting from :code:`-1` for the bottom row. It can also be a
fraction of the height of the window, starting with a decimal point, such as
:code:`.5` for its middle, or a percentage of it, such as :code:`50%`. Near the
start and the end of the text, the line can be shown above or below the row.
When the row is below the top, a repeated search, such as with :kbd:`n` or
:kbd:`N`, that is not from the match that was gone to, as it is no longer shown,
starts after the line at the row, going forward, or before it, going backward,
as in :program:`less`. As for any option, it can be set on the command line
with :option:`--override <kitty +kitten pager --override>`, such as with
:code:`-o jump_target=.5`.
""",
)

opt(
    'show_as',
    '*:image binary:hex archive:list compressed:text',
    long_text="""
What to show image files, and other :ref:`binary files <pager_binary_files>`, as.
A space separated list of the name of a format, followed by a colon and one of
:code:`image`, :code:`hex`, for a hex dump, or :code:`text`. The formats are
:code:`png`, :code:`jpeg`, :code:`gif`, :code:`webp`, :code:`jxl`, :code:`tiff`,
:code:`bmp`, :code:`pbm`, :code:`pgm`, :code:`ppm`, :code:`pam` and :code:`svg`. :code:`*` is
all image formats that are not in the list, and :code:`binary` all binary files
that are not images, which cannot be shown as :code:`image`. :code:`archive` is
all :ref:`archives <pager_archives>`, for which :code:`list` shows the files in
them, and :code:`compressed` all other compressed files, for which :code:`text`
shows what they are when decompressed. What is not in the
list is shown as it is by default. For example, to show GIF files as hex dumps
and other binary files as text::

    show_as gif:hex binary:text

Images in the text variants of :code:`pbm`, :code:`pgm` and :code:`ppm` are shown
as text, unless the format is in the list by name. SVG images can be shown as
:code:`image` only if the :program:`rsvg-convert` program is installed, otherwise
they are shown as text, use :code:`svg:text` to always show them as text. To see the data of an
image once, use :option:`--override <kitty +kitten pager --override>`, as in
:code:`kitten pager -o 'show_as=*:hex' image.png`.
""",
)

egr()  # }}}

# status {{{
agr('status', 'Status line')

opt(
    'status_style',
    'powerline',
    choices=('powerline', 'fade', 'separator', 'slant'),
    long_text="""
The style of the segments of the status line, the name of the text, its
position and the key of the help, as for the :opt:`tab_bar_style
<kitty.tab_bar_style>` of kitty, can be one of:

:code:`powerline`
    The segments are a continuous line with "fancy" separators. (See also
    :opt:`status_powerline_style <kitten-pager.status_powerline_style>`)
:code:`fade`
    The edges of each segment fade into the background. (See also
    :opt:`status_fade <kitten-pager.status_fade>`)
:code:`separator`
    The segments are separated by a configurable separator. (See also
    :opt:`status_separator <kitten-pager.status_separator>`)
:code:`slant`
    The segments look like the tabs in a physical file.

The separators are drawn by kitty itself, they do not need a font that has them.
""",
)

opt(
    'status_powerline_style',
    'angled',
    choices=('angled', 'round', 'slanted'),
    long_text="""
The separators of the segments of the status line with :code:`powerline` as
the :opt:`status_style <kitten-pager.status_style>`, as for the
:opt:`tab_powerline_style <kitty.tab_powerline_style>` of kitty, can be one of:
:code:`angled`, :code:`slanted`, :code:`round`.
""",
)

opt(
    'status_fade',
    '0.25 0.5 0.75 1',
    long_text="""
How each segment of the status line fades into the background with
:code:`fade` as the :opt:`status_style <kitten-pager.status_style>`, as for
the :opt:`tab_fade <kitty.tab_fade>` of kitty. Each number, from zero to one,
is how much of the color of the segment is in a cell at its edges, starting
with the outermost. The number of numbers is the number of cells at each edge.
""",
)

opt(
    'status_separator',
    '" ┇"',
    long_text="""
The separator between the segments of the status line with :code:`separator`
as the :opt:`status_style <kitten-pager.status_style>`, as for the
:opt:`tab_separator <kitty.tab_separator>` of kitty. Surround it with quotes
to have spaces at its edges.
""",
)
egr()  # }}}

# colors {{{
agr(
    'colors',
    'Colors',
    """
The colors can be any color name, or :code:`#rrggbb`, or similar, as in
:file:`kitty.conf`, or a number from 0 to 255, for that color of the 256 color
palette of the terminal, so that it suits the colors of the terminal. The
options prefixed with :code:`dark_` are used when the colors of the terminal are
dark, the others when they are light. When the terminal switches between light
and dark colors, the colors change with it.

Most colors can also be :code:`auto`, the default, for colors that follow those
of the terminal, which it is asked for, or the settings of :file:`kitty.conf`,
as each option says. A foreground of :code:`auto` is whichever of the
foreground or background of the terminal, black or white, is readable on its
background, in that order.
""",
)


def color_opt(name: str, light: str, dark: str = '', long_text: str = '', auto: bool = False) -> None:
    option_type = 'to_color_or_index_or_auto' if auto else 'to_color_or_index'
    opt(name, light, option_type=option_type, long_text=long_text)
    opt(f'dark_{name}', dark or light, option_type=option_type)


color_opt(
    'match_color',
    'auto',
    auto=True,
    long_text="""
The color the colors of matches of a search are derived from, when they are
:code:`auto`. With :code:`auto`, it is the yellow of the palette of the
terminal, :code:`color3`, unless that is too close to the background or is not
a color, as in a grayscale theme, when a fixed amber is used instead. For
example, use :code:`4` for the blue of the palette.
""",
)
color_opt(
    'search_fg',
    'auto',
    auto=True,
    long_text="""
The colors of the matches of a search. A background of :code:`auto` is
:opt:`match_color <kitten-pager.match_color>` mixed into the background of the
terminal, as a tint.
""",
)
color_opt('search_bg', 'auto', auto=True)
color_opt(
    'current_match_fg',
    'auto',
    auto=True,
    long_text="""
The colors of the match of a search that was gone to. A background of
:code:`auto` is :opt:`match_color <kitten-pager.match_color>`.
""",
)
color_opt('current_match_bg', 'auto', auto=True)
color_opt(
    'select_fg',
    'auto',
    auto=True,
    long_text="""
The colors of the text that is selected. With :code:`auto`, they are the
selection colors of the terminal, :opt:`selection_foreground and
selection_background <kitty.selection_foreground>`, unless the background is too
close to the colors of matches, when it is a fixed blue.
""",
)
color_opt('select_bg', 'auto', auto=True)
color_opt(
    'hint_fg',
    'auto',
    auto=True,
    long_text="""
The colors of the labels of the hyperlinks to choose from, after pressing
:kbd:`o`. A background of :code:`auto` is
:opt:`match_color <kitten-pager.match_color>`.
""",
)
color_opt('hint_bg', 'auto', auto=True)
color_opt(
    'link_color',
    'auto',
    auto=True,
    long_text="""
The color of the underline of the hyperlink under the mouse. With :code:`auto`,
it is :opt:`url_color <kitty.url_color>` of :file:`kitty.conf`.
""",
)
color_opt(
    'scrollbar_mark_color',
    'auto',
    auto=True,
    long_text="""
The color of the marks of the matches of a search on the scrollbar, see
:opt:`scrollbar_search_marks <kitten-pager.scrollbar_search_marks>`. With
:code:`auto`, it is :opt:`search_bg <kitten-pager.search_fg>`, if that is set to a color,
otherwise :opt:`match_color <kitten-pager.match_color>`, at full strength.
""",
)
color_opt(
    'scrollbar_current_mark_color',
    'auto',
    auto=True,
    long_text="""
The color of the mark of the match that was gone to on the scrollbar, which is
taller than the others. With :code:`auto`, it is the background of the match
that was gone to, see :opt:`current_match_bg <kitten-pager.current_match_fg>`.
""",
)
color_opt(
    'scrollbar_handle_color',
    'auto',
    auto=True,
    long_text="""
The colors of the handle and the track of the scrollbar. With :code:`auto`, they
are :opt:`scrollbar_handle_color <kitty.scrollbar_handle_color>` and
:opt:`scrollbar_track_color <kitty.scrollbar_track_color>` of :file:`kitty.conf`.
Their opacity is that of :file:`kitty.conf`.
""",
)
color_opt('scrollbar_track_color', 'auto', auto=True)
color_opt(
    'status_fg',
    'auto',
    auto=True,
    long_text="""
The colors of the name of the text, at the left of the status line. When both
are :code:`auto`, they are the colors of the active tab of the tab bar of kitty,
:opt:`active_tab_foreground and active_tab_background
<kitty.active_tab_foreground>`, so that the status line looks like the tab bar.
In terminals that do not report those colors, a background of :code:`auto` is
the blue of the palette of the terminal, :code:`color4`, unless that is too
close to the background or is not a color, as in a grayscale theme, when a fixed
blue is used instead.
""",
)
color_opt('status_bg', 'auto', auto=True)
color_opt(
    'status_dim_fg',
    'auto',
    auto=True,
    long_text="""
The colors of the position in the text, after its name, and of the key of the
help, at the right of the status line. When both are :code:`auto`, they are
the colors of the inactive tabs of the tab bar of kitty,
:opt:`inactive_tab_foreground and inactive_tab_background
<kitty.active_tab_foreground>`. In terminals that do not report those
colors, a background of :code:`auto` is the foreground of the terminal mixed
into its background, a shade that is a little different from the background.
""",
)
color_opt('status_dim_bg', 'auto', auto=True)
color_opt(
    'status_mode_fg',
    'auto',
    auto=True,
    long_text="""
The colors of the mode of cursor mode, when it is on, before the name of the
text in the status line. With :code:`auto`, they are those of
:opt:`current_match_fg <kitten-pager.current_match_fg>` and
:opt:`current_match_bg <kitten-pager.current_match_bg>`.
""",
)
color_opt('status_mode_bg', 'auto', auto=True)
color_opt(
    'man_bold_color',
    'auto',
    auto=True,
    long_text="""
The colors of the bold text and of the underlined text of man pages, such as
their headings and the arguments of commands, see :ref:`pager_man`. Text that
has a color of its own keeps it. With :code:`auto`, the text is in the
foreground of the terminal, as :program:`man` formats it. For example, to show
the bold text in the red of the palette of the terminal, and the underlined
text in its green, with both light and dark colors::

    man_bold_color 1
    dark_man_bold_color 1
    man_underline_color 2
    dark_man_underline_color 2
""",
)
color_opt('man_underline_color', 'auto', auto=True)
egr()  # }}}

# mouse {{{
agr(
    'mouse',
    'Mouse actions',
    """
Map mouse buttons to actions, as :ref:`mouse_map <conf-kitty-mouse.mousemap>` does in :file:`kitty.conf`,
without its modes. The text selected is copied to the primary selection, and
also to the clipboard if :opt:`copy_on_select <kitty.copy_on_select>` is set to
:code:`clipboard` in :file:`kitty.conf`, as kitty does.
""",
)

mma('Click a hyperlink', 'click_link left click mouse_handle_click link')
mma('Select text', 'start_selection left press mouse_selection normal')
mma('Select a word', 'select_word left doublepress mouse_selection word')
mma('Select a line', 'select_line left triplepress mouse_selection line')
mma('Extend the selection', 'extend_selection right press mouse_selection extend')
egr()  # }}}

# shortcuts {{{
agr('shortcuts', 'Keyboard shortcuts')

map('Quit', 'quit --allow-fallback=shifted,ascii q quit')
map('Quit', 'quit esc clear_selection_or_quit')
map('Quit', 'quit --allow-fallback=shifted,ascii ctrl+c quit')
map('Quit', 'quit --allow-fallback=shifted,ascii shift+q quit')
map('Quit', 'quit --allow-fallback=shifted,ascii shift+z>shift+z quit')

map('Scroll down', 'scroll_down --allow-fallback=shifted,ascii j scroll_by 1')
map('Scroll down', 'scroll_down down scroll_by 1')
map('Scroll down', 'scroll_down enter scroll_by 1')
map('Scroll down', 'scroll_down --allow-fallback=shifted,ascii ctrl+n scroll_by 1')
map('Scroll down', 'scroll_down --allow-fallback=shifted,ascii ctrl+e scroll_by 1')
map('Scroll down', 'scroll_down --allow-fallback=shifted,ascii e scroll_by 1')
map('Scroll down', 'scroll_down --allow-fallback=shifted,ascii shift+j scroll_by 1')

map('Scroll up', 'scroll_up --allow-fallback=shifted,ascii k scroll_by -1')
map('Scroll up', 'scroll_up up scroll_by -1')
map('Scroll up', 'scroll_up --allow-fallback=shifted,ascii ctrl+p scroll_by -1')
map('Scroll up', 'scroll_up --allow-fallback=shifted,ascii ctrl+y scroll_by -1')
map('Scroll up', 'scroll_up --allow-fallback=shifted,ascii shift+k scroll_by -1')

map(
    'Scroll down continuously',
    'auto_scroll_down --allow-fallback=shifted,ascii ctrl+j auto_scroll down',
    long_text="""
Scroll the text continuously, without any further input. Pressing the key again
speeds up, the key for the opposite direction slows down, pausing at the slowest
speed. While scrolling, :kbd:`space` pauses and resumes and :kbd:`esc` stops.
The keys that scroll, and the mouse wheel, move as usual, without stopping.
The initial speed is set by :opt:`auto_scroll_speed`.
""",
)
map('Scroll up continuously', 'auto_scroll_up --allow-fallback=shifted,ascii ctrl+k auto_scroll up')
map('Scroll to top', 'scroll_top home scroll_to start')
map('Scroll to top', 'scroll_top --allow-fallback=shifted,ascii g scroll_to start')
map('Scroll to top', 'scroll_top < scroll_to start')
map('Scroll to top', 'scroll_top alt+< scroll_to start')

map('Scroll to bottom', 'scroll_bottom end scroll_to end')
map('Scroll to bottom', 'scroll_bottom --allow-fallback=shifted,ascii shift+g scroll_to end')
map('Scroll to bottom', 'scroll_bottom > scroll_to end')
map('Scroll to bottom', 'scroll_bottom alt+> scroll_to end')

map(
    'Follow the end of the text',
    'follow --allow-fallback=shifted,ascii shift+f follow',
    long_text="""
Show the end of the text, and keep showing it as it grows, as :program:`tail -f`
does, until a key is pressed, :kbd:`ctrl+c` to only stop following. A file is
read for more data, as with :option:`--follow <kitty +kitten pager --follow>`.
""",
)

map(
    'Scroll to a percentage of the text',
    'scroll_percent --allow-fallback=shifted,ascii p scroll_to percent',
    long_text='Type the percentage first, for example :kbd:`50p`. Without one, scroll to the top.',
)
map('Scroll to a percentage of the text', 'scroll_percent % scroll_to percent')

map('Scroll to next page', 'scroll_page_down page_down scroll_to next-page')
map('Scroll to next page', 'scroll_page_down space scroll_to next-page')
map('Scroll to next page', 'scroll_page_down --allow-fallback=shifted,ascii f scroll_to next-page')
map('Scroll to next page', 'scroll_page_down --allow-fallback=shifted,ascii ctrl+f scroll_to next-page')
map('Scroll to next page', 'scroll_page_down --allow-fallback=shifted,ascii ctrl+v scroll_to next-page')
map('Scroll to next page', 'scroll_page_down --allow-fallback=shifted,ascii z scroll_to next-page')

map('Scroll to previous page', 'scroll_page_up page_up scroll_to prev-page')
map('Scroll to previous page', 'scroll_page_up --allow-fallback=shifted,ascii b scroll_to prev-page')
map('Scroll to previous page', 'scroll_page_up --allow-fallback=shifted,ascii ctrl+b scroll_to prev-page')
map('Scroll to previous page', 'scroll_page_up --allow-fallback=shifted,ascii alt+v scroll_to prev-page')
map('Scroll to previous page', 'scroll_page_up --allow-fallback=shifted,ascii w scroll_to prev-page')

map('Scroll down half page', 'scroll_half_page_down --allow-fallback=shifted,ascii d scroll_to next-half-page')
map('Scroll down half page', 'scroll_half_page_down --allow-fallback=shifted,ascii ctrl+d scroll_to next-half-page')

map('Scroll up half page', 'scroll_half_page_up --allow-fallback=shifted,ascii u scroll_to prev-half-page')
map('Scroll up half page', 'scroll_half_page_up --allow-fallback=shifted,ascii ctrl+u scroll_to prev-half-page')

map(
    'Scroll right half page',
    'scroll_right right scroll_sideways half-page-right',
    long_text="""
Scroll sideways, when lines are not wrapped. A number typed before the key is
the number of columns to scroll by, so :kbd:`4l` scrolls four columns right.
Use, for example, :code:`scroll_sideways 4` to always scroll by a number of
columns, to the left if negative.
""",
)
map('Scroll right half page', 'scroll_right --allow-fallback=shifted,ascii l scroll_sideways half-page-right')
map('Scroll right half page', 'scroll_right --allow-fallback=shifted,ascii alt+) scroll_sideways half-page-right')

map('Scroll left half page', 'scroll_left left scroll_sideways half-page-left')
map('Scroll left half page', 'scroll_left --allow-fallback=shifted,ascii h scroll_sideways half-page-left')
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

map(
    'Toggle the numbers of lines',
    'toggle_line_numbers --allow-fallback=shifted,ascii ->shift+n toggle_line_numbers',
    long_text='Show the number of each line at its left, or stop showing them, as :code:`-N` does in :program:`less`',
)

map(
    'Toggle ignoring case in searches',
    'toggle_case --allow-fallback=shifted,ascii ->i toggle_case',
    long_text="""
Searches ignore case, unless the text has an upper case letter, as with
:code:`less -i`. Make them case sensitive, or ignore case again, as :code:`-i`
does in :program:`less`.
""",
)

map(
    'Go to the matching bracket',
    'match_bracket --allow-fallback=shifted,ascii { match_bracket {',
    long_text="""
As in :program:`less`, an open bracket, :kbd:`{`, :kbd:`(` or :kbd:`[`, goes to
the bracket that matches the first one of its kind in the top line, showing it in
the bottom line, and a closing one, :kbd:`}`, :kbd:`)` or :kbd:`]`, goes to the
bracket that matches the first one of its kind in the bottom line, showing it in
the top line. A number typed before is the bracket of the line, counting from one.
""",
)
map('Go to the matching bracket', 'match_bracket --allow-fallback=shifted,ascii } match_bracket }')
map('Go to the matching bracket', 'match_bracket --allow-fallback=shifted,ascii ( match_bracket (')
map('Go to the matching bracket', 'match_bracket --allow-fallback=shifted,ascii ) match_bracket )')
map('Go to the matching bracket', 'match_bracket --allow-fallback=shifted,ascii [ match_bracket [')
map('Go to the matching bracket', 'match_bracket --allow-fallback=shifted,ascii ] match_bracket ]')

map(
    'Search forward',
    'search_forward --allow-fallback=shifted,ascii / start_search forward',
    long_text="""
Type text to search for and press :kbd:`Enter`. A search is case sensitive only
if the text has an upper case letter. Press :kbd:`ctrl+r` while typing to search
for a regular expression instead, in which the letters of escapes, such as
:code:`\\S`, do not count as upper case. Press :kbd:`Enter` without typing text to
search for the text of the last search again.

As in :program:`less`, a :code:`!` before the text searches for the lines that do
not have it, and a :code:`@` searches from the start of the text, or its end for a
search backward, rather than from the rows shown, and a :code:`*` goes on to the
next file, or the previous one, when there are no more matches in the file shown,
as :kbd:`alt+n` does, when more than one file is shown. Press :kbd:`ctrl+k` while
typing to highlight the matches without going to the first one.

The text is searched for as it is typed, unless :opt:`incremental_search
<kitten-pager.incremental_search>` is off.
""",
)
map('Search backward', 'search_backward --allow-fallback=shifted,ascii ? start_search backward')
map(
    'Show only the lines that match',
    'filter --allow-fallback=shifted,ascii & filter',
    long_text="""
Type text and press :kbd:`Enter` to show only the lines that have it, as
:kbd:`&` does in :program:`less`, or those that do not, if it starts with
:code:`!`. It is found as for a search, :kbd:`ctrl+r` switches to a regular
expression. Press :kbd:`Enter` without typing text to show all the lines again.
The lines are filtered as the text is typed, unless :opt:`incremental_filter
<kitten-pager.incremental_filter>` is off.
""",
)
map('Scroll to next match', 'next_match --allow-fallback=shifted,ascii n next_match next')
map('Scroll to previous match', 'prev_match --allow-fallback=shifted,ascii shift+n next_match previous')
map(
    'Scroll to next match in the files',
    'next_match_in_files --allow-fallback=shifted,ascii alt+n next_match next-in-files',
    long_text='Go to the next match, in the next file if there are no more in the one shown, when more than one file is shown',
)
map('Scroll to previous match in the files', 'prev_match_in_files --allow-fallback=shifted,ascii alt+shift+n next_match previous-in-files')
map('Copy the selection to the clipboard', 'copy_to_clipboard --allow-fallback=shifted,ascii y copy_to_clipboard')
map(
    'Move a cursor in the text',
    'cursor_mode --allow-fallback=shifted,ascii c cursor_mode',
    long_text="""
Move a cursor in the text with the keys of vim, to select text from it with
:kbd:`v` or :kbd:`V`, see :ref:`pager_cursor_mode`. The cursor starts where
the cursor of the screen the text came from is, if it is shown, see
:option:`--cursor-line <kitty +kitten pager --cursor-line>`.
""",
)
map(
    'Select text with the keyboard',
    'start_visual_selection --allow-fallback=shifted,ascii v start_visual_selection',
    long_text='Move a cursor in the text, selecting from where it starts',
)
map('Select lines with the keyboard', 'start_line_selection --allow-fallback=shifted,ascii shift+v start_visual_selection line')
map('Open a hyperlink with the keyboard', 'hyperlink_hints --allow-fallback=shifted,ascii o hyperlink_hints')
map(
    'Go back to the previous man page, or the archive or folder a file is in',
    'man_back --allow-fallback=shifted,ascii ctrl+t man_back',
    long_text="""
Go back to the man page shown before the one opened last, from a reference to
it, see :ref:`pager_man`, or from a file in an archive or folder to the list of
the files it was opened from, see :ref:`pager_archives` and :ref:`pager_folders`.
""",
)
map(
    'Scroll to the next section of a man page',
    'next_section alt+down scroll_to next-section',
    long_text="""
Show the heading of the next section or subsection of the man page at the top
of the window, see :ref:`pager_man`. A count typed first, such as :kbd:`3`,
goes that many sections on.
""",
)
map('Scroll to the previous section of a man page', 'prev_section alt+up scroll_to prev-section')
map(
    'Type a command',
    'command_mode --allow-fallback=shifted,ascii : command_mode',
    long_text='Type a command as in vim, such as :code:`:quit`, see :ref:`pager_commands`.',
)
map(
    'Run a shell command',
    'shell_command --allow-fallback=shifted,ascii ! shell_command',
    long_text="""
Type a command and press :kbd:`Enter` to run it with the shell, in the
terminal, as :kbd:`!` does in :program:`less`, a :code:`%` in it is the path of
the file shown. Press :kbd:`Enter` without typing a command to run a shell.
""",
)
map(
    'Pipe the text to a shell command',
    'pipe --allow-fallback=shifted,ascii | pipe',
    long_text="""
Press the letter of a mark, then type a command, to give the lines from the
mark to the rows shown, including all of them, to the command, as :kbd:`|` does
in :program:`less`. :kbd:`^` and :kbd:`$` are the start and end of the text,
and :kbd:`.` gives only the rows shown.
""",
)
map(
    'Save to a file',
    'save --allow-fallback=shifted,ascii s save',
    long_text="""
Type the path of a file that does not exist, to save the text read to it, with
its formatting. When showing the scrollback of a kitty window, the data of the
images in it is saved too, so that the file shows them when written to the
terminal, with :code:`cat` for instance.
""",
)
map('Show help', 'help f1 help', long_text='Show the keyboard shortcuts and commands, the key is shown in the status line')
map('Show where in the text the view is', 'show_position --allow-fallback=shifted,ascii = show_position')
map('Show where in the text the view is', 'show_position --allow-fallback=shifted,ascii ctrl+g show_position')
map('Redraw the screen', 'redraw --allow-fallback=shifted,ascii r redraw')
map('Redraw the screen', 'redraw --allow-fallback=shifted,ascii ctrl+r redraw')
map('Redraw the screen', 'redraw --allow-fallback=shifted,ascii ctrl+l redraw')
map(
    'Switch highlighting the matches of the search on or off',
    'toggle_search_highlight --allow-fallback=shifted,ascii alt+u toggle_search_highlight',
    long_text='The search is kept, :kbd:`n` and :kbd:`N` highlight its matches again',
)
map(
    'Set a mark',
    'set_mark --allow-fallback=shifted,ascii m set_mark',
    long_text='Press a letter to mark the top of the rows shown with it',
)
map(
    'Go to a mark',
    'goto_mark --allow-fallback=shifted,ascii apostrophe goto_mark',
    long_text="""
Press the letter of a mark to go to it, :kbd:`'` again to go back to where
the view was before the last jump, such as to a match, the start or the end,
:kbd:`^` for the start and :kbd:`$` for the end.
""",
)
# Keys of cursor mode, see the docs of the pager. Keys not mapped here do
# what they do in the default mode.
map('Cursor mode: move left', 'cursor_left --mode=cursor --allow-fallback=shifted,ascii h cursor_move left')
map('Cursor mode: move left', 'cursor_left --mode=cursor left cursor_move left')
map('Cursor mode: move left', 'cursor_left --mode=cursor backspace cursor_move left')
map('Cursor mode: move right', 'cursor_right --mode=cursor --allow-fallback=shifted,ascii l cursor_move right')
map('Cursor mode: move right', 'cursor_right --mode=cursor right cursor_move right')
map('Cursor mode: move right', 'cursor_right --mode=cursor space cursor_move right')
map('Cursor mode: move down', 'cursor_down --mode=cursor --allow-fallback=shifted,ascii j cursor_move down')
map('Cursor mode: move down', 'cursor_down --mode=cursor down cursor_move down')
map('Cursor mode: move down', 'cursor_down --mode=cursor --allow-fallback=shifted,ascii ctrl+n cursor_move down')
map('Cursor mode: move up', 'cursor_up --mode=cursor --allow-fallback=shifted,ascii k cursor_move up')
map('Cursor mode: move up', 'cursor_up --mode=cursor up cursor_move up')
map('Cursor mode: move up', 'cursor_up --mode=cursor --allow-fallback=shifted,ascii ctrl+p cursor_move up')
map('Cursor mode: copy the selection, open the file of an archive or folder, or move down', 'cursor_copy_or_down --mode=cursor enter cursor_copy_or_down')
map('Cursor mode: move to the next word', 'cursor_next_word --mode=cursor --allow-fallback=shifted,ascii w cursor_word next')
map(
    'Cursor mode: move to the next word, of WORDs, separated by blanks',
    'cursor_next_word_big --mode=cursor --allow-fallback=shifted,ascii shift+w cursor_word next big',
)
map('Cursor mode: move to the previous word', 'cursor_previous_word --mode=cursor --allow-fallback=shifted,ascii b cursor_word previous')
map(
    'Cursor mode: move to the previous word, of WORDs, separated by blanks',
    'cursor_previous_word_big --mode=cursor --allow-fallback=shifted,ascii shift+b cursor_word previous big',
)
map('Cursor mode: move to the end of the word', 'cursor_word_end --mode=cursor --allow-fallback=shifted,ascii e cursor_word end')
map(
    'Cursor mode: move to the end of the word, of WORDs, separated by blanks',
    'cursor_word_end_big --mode=cursor --allow-fallback=shifted,ascii shift+e cursor_word end big',
)
map('Cursor mode: move to the start of the line', 'cursor_line_start --mode=cursor --allow-fallback=shifted,ascii 0 cursor_line start')
map('Cursor mode: move to the start of the line', 'cursor_line_start --mode=cursor home cursor_line start')
map(
    'Cursor mode: move to the first char of the line that is not blank',
    'cursor_first_char --mode=cursor --allow-fallback=shifted,ascii ^ cursor_line first-char',
)
map('Cursor mode: move to the end of the line', 'cursor_line_end --mode=cursor --allow-fallback=shifted,ascii $ cursor_line end')
map('Cursor mode: move to the end of the line', 'cursor_line_end --mode=cursor end cursor_line end')
map(
    'Cursor mode: move to the last char of the line that is not blank',
    'cursor_last_char --mode=cursor --allow-fallback=shifted,ascii g>_ cursor_line last-char',
)
map('Cursor mode: move to the next char typed in the line', 'cursor_find --mode=cursor --allow-fallback=shifted,ascii f cursor_find forward')
map(
    'Cursor mode: move to the previous char typed in the line', 'cursor_find_backward --mode=cursor --allow-fallback=shifted,ascii shift+f cursor_find backward'
)
map('Cursor mode: move before the next char typed in the line', 'cursor_till --mode=cursor --allow-fallback=shifted,ascii t cursor_find till-forward')
map(
    'Cursor mode: move after the previous char typed in the line',
    'cursor_till_backward --mode=cursor --allow-fallback=shifted,ascii shift+t cursor_find till-backward',
)
map('Cursor mode: repeat the last move to a char', 'cursor_repeat_find --mode=cursor --allow-fallback=shifted,ascii ; cursor_repeat_find same')
map(
    'Cursor mode: repeat the last move to a char, in the other direction',
    'cursor_reverse_find --mode=cursor --allow-fallback=shifted,ascii , cursor_repeat_find reverse',
)
map('Cursor mode: search forward for the word of the cursor', 'cursor_search_word --mode=cursor --allow-fallback=shifted,ascii * cursor_search_word forward')
map(
    'Cursor mode: search backward for the word of the cursor',
    'cursor_search_word_backward --mode=cursor --allow-fallback=shifted,ascii # cursor_search_word backward',
)
map('Cursor mode: open the link or man page at the cursor', 'cursor_open_link --mode=cursor --allow-fallback=shifted,ascii shift+k cursor_open_link')
map('Cursor mode: open the link or man page at the cursor', 'cursor_open_link --mode=cursor --allow-fallback=shifted,ascii ctrl+] cursor_open_link')
map(
    'Cursor mode: move to the empty line before the paragraph',
    'cursor_previous_paragraph --mode=cursor --allow-fallback=shifted,ascii { cursor_paragraph previous',
)
map('Cursor mode: move to the empty line after the paragraph', 'cursor_next_paragraph --mode=cursor --allow-fallback=shifted,ascii } cursor_paragraph next')
map(
    'Cursor mode: move to the previous section of a man page',
    'cursor_previous_section --mode=cursor --allow-fallback=shifted,ascii [>[ cursor_section previous',
)
map('Cursor mode: move to the next section of a man page', 'cursor_next_section --mode=cursor --allow-fallback=shifted,ascii ]>] cursor_section next')
map('Cursor mode: move to the matching bracket, or a percentage of the text', 'cursor_percent --mode=cursor --allow-fallback=shifted,ascii % cursor_percent')
map('Cursor mode: move to the first line', 'cursor_first_line --mode=cursor --allow-fallback=shifted,ascii g>g cursor_goto first-line')
map('Cursor mode: move to the last line', 'cursor_last_line --mode=cursor --allow-fallback=shifted,ascii shift+g cursor_goto last-line')
map('Cursor mode: move to the top of the window', 'cursor_window_top --mode=cursor --allow-fallback=shifted,ascii shift+h cursor_window top')
map('Cursor mode: move to the middle of the window', 'cursor_window_middle --mode=cursor --allow-fallback=shifted,ascii shift+m cursor_window middle')
map('Cursor mode: move to the bottom of the window', 'cursor_window_bottom --mode=cursor --allow-fallback=shifted,ascii shift+l cursor_window bottom')
map('Cursor mode: scroll down a line', 'cursor_scroll_down --mode=cursor --allow-fallback=shifted,ascii ctrl+e cursor_scroll line-down')
map('Cursor mode: scroll up a line', 'cursor_scroll_up --mode=cursor --allow-fallback=shifted,ascii ctrl+y cursor_scroll line-up')
map('Cursor mode: scroll down half a page', 'cursor_half_page_down --mode=cursor --allow-fallback=shifted,ascii ctrl+d cursor_scroll half-page-down')
map('Cursor mode: scroll up half a page', 'cursor_half_page_up --mode=cursor --allow-fallback=shifted,ascii ctrl+u cursor_scroll half-page-up')
map('Cursor mode: scroll down a page', 'cursor_page_down --mode=cursor --allow-fallback=shifted,ascii ctrl+f cursor_scroll page-down')
map('Cursor mode: scroll down a page', 'cursor_page_down --mode=cursor page_down cursor_scroll page-down')
map('Cursor mode: scroll up a page', 'cursor_page_up --mode=cursor --allow-fallback=shifted,ascii ctrl+b cursor_scroll page-up')
map('Cursor mode: scroll up a page', 'cursor_page_up --mode=cursor page_up cursor_scroll page-up')
map('Cursor mode: select chars', 'cursor_select_chars --mode=cursor --allow-fallback=shifted,ascii v cursor_select chars')
map('Cursor mode: select lines', 'cursor_select_lines --mode=cursor --allow-fallback=shifted,ascii shift+v cursor_select lines')
map('Cursor mode: select a block', 'cursor_select_block --mode=cursor --allow-fallback=shifted,ascii ctrl+v cursor_select block')
map('Cursor mode: move to the other end of the selection', 'cursor_other_end --mode=cursor --allow-fallback=shifted,ascii o cursor_other_end')
map(
    'Cursor mode: select the word',
    'cursor_inner_word --mode=cursor --allow-fallback=shifted,ascii i>w cursor_select_word inner',
    long_text='Only when selecting, or after :kbd:`y`.',
)
map('Cursor mode: select the word and the blanks next to it', 'cursor_outer_word --mode=cursor --allow-fallback=shifted,ascii a>w cursor_select_word outer')
map('Cursor mode: select the WORD', 'cursor_inner_word_big --mode=cursor --allow-fallback=shifted,ascii i>shift+w cursor_select_word inner big')
map(
    'Cursor mode: select the WORD and the blanks next to it',
    'cursor_outer_word_big --mode=cursor --allow-fallback=shifted,ascii a>shift+w cursor_select_word outer big',
)
map(
    'Cursor mode: copy the selection, or the text a move goes over',
    'cursor_yank --mode=cursor --allow-fallback=shifted,ascii y cursor_yank',
    long_text='Press it twice to copy the line of the cursor.',
)
map('Cursor mode: copy the line', 'cursor_yank_line --mode=cursor --allow-fallback=shifted,ascii shift+y cursor_yank_line')
map('Cursor mode: stop selecting, or leave cursor mode', 'cursor_escape --mode=cursor esc cursor_escape')
map('Cursor mode: leave cursor mode', 'cursor_leave --mode=cursor --allow-fallback=shifted,ascii q cursor_leave')
map('Cursor mode: leave cursor mode', 'cursor_leave --mode=cursor --allow-fallback=shifted,ascii ctrl+c cursor_leave')
egr()  # }}}

OPTIONS = partial(
    """\
--role
default=pager
choices=pager,scrollback,man
The role the pager is used for. The default is a standard less like pager. With
:code:`scrollback`, as the :opt:`scrollback_pager` of kitty, it also shows the
images in the scrollback. With :code:`man`, as the :code:`MANPAGER` of
:program:`man`, see :ref:`pager_man`, the name of the man page, from
:code:`MAN_PN`, is shown in the status line, the text is not highlighted as
source code, and the references to other man pages in it are links that open
them in the pager.


--title
The name of the input, shown in the status line, and as the title of the
window, instead of the name of its file, or :code:`STDIN`. As the
:opt:`scrollback_pager` of kitty, it is the title of the window of the
scrollback, followed by :code:`(history)`, for instance.


--follow
type=bool-set
Keep showing the end of the text as it grows, if the end is shown. A file is
also read for more data forever, starting again from its beginning if it is
truncated.


--quit-if-one-screen -F
type=bool-set
Write the text to the terminal as it is and quit, instead of showing it, if it
fits in the window with its lines wrapped, as :code:`less -F` does. Image files
are always shown in the pager. The input
is read until it ends, or has more than fits in the window, before anything is
shown.


--dump-on-exit -X
default=none
choices=none,full,to-current
What to write to the terminal on quitting, so that it stays on it after the
pager is gone. With :code:`full`, all of the text, as much of it as was read,
for instance, for help text, with :code:`to-current`, the text from its start
to the end of the last line shown, as with :code:`less -X`, that is, the lines
that were paged through, for the output of :program:`git`, for instance. The
text is written as it is, with its lines wrapped by the terminal, and with the
filter applied, if any.


--chop-long-lines -S
type=bool-set
Start with lines that are wider than the window cut at its right edge, rather
than wrapped, as :code:`less -S` does. Image files are shown at their full
size, rather than scaled down to fit in the window.


--line-numbers -N
type=bool-set
Show the number of each line at its left, as :code:`less -N` does.


--pattern -p
Search for this text first, going to its first match, as :code:`less -p` does.


--regex
type=bool-set
The text of :option:`--pattern` is a regular expression.


--start-in
default=normal
choices=normal,search,cursor
The mode to start in. With :code:`search`, the text to search for is typed
first. With :code:`cursor`, the cursor is moved in the text, see
:ref:`pager_cursor_mode`, starting at the cursor of :option:`--cursor-line`, if
it is shown, else at the first match of :option:`--pattern`, if any.


--line
type=int
default=0
The line of the input to show at the top first, counting from one, as the
INPUT_LINE_NUMBER of :opt:`scrollback_pager`. With :option:`--wrap-markers`,
it counts the rows of the screen the input came from, rather than its lines.
Nothing is shown until the input has the lines to fill the window from it, or
ends.


--cursor-line
type=int
default=0
The line of the cursor of the screen the input came from, counting from one
from the line of :option:`--line`, as the CURSOR_LINE of
:opt:`scrollback_pager`, in rows of the screen, as :option:`--line`. Selecting with the keyboard starts at the cursor,
while it is shown. Zero for no cursor.


--cursor-column
type=int
default=0
The column of the cursor of the screen the input came from, counting from one,
as the CURSOR_COLUMN of :opt:`scrollback_pager`.


--wrap-markers
type=bool-set
The input has the markers that kitty adds at the end of every row of the
screen, as with :option:`launch --stdin-add-line-wrap-markers`, so that the rows
that the screen wrapped are joined and wrapped again at the width of the
window.


--live-input
type=bool-set
The input is the history of a window that kitty keeps appending the lines
the window gets to, while the pager runs. The line of :option:`--line` is
then shown as soon as it is read, as the input does not have the lines to fill
the window from it until the window gets them. The tail of the input, from the
:code:`ESC P @kitty-pager-tail|start ESC \\\\` marker, is removed when a
:code:`ESC P @kitty-pager-tail|drop ESC \\\\` marker is read, as kitty replaces
the rows of the screen of the window with the text they then have.


--syntax
default=auto
Whether to highlight the syntax of a file, when it is source code that is not
too large and has no escape codes of its own. With :code:`auto`, the language
of a file is detected from its name and contents, and text that is read from
STDIN is not highlighted. The config files of kitty and its kittens, such as
:file:`kitty.conf` and :file:`.conf` files in a :file:`kitty` config directory,
are highlighted as such, the name of their language being :code:`kitty`,
except for :file:`domains.conf`, whose language is :code:`kitty-domains`, as
are session files, whose language is :code:`session`. With :code:`never`,
nothing is highlighted. Otherwise,
it is the language to highlight all of the text in, which is then highlighted
even when read from STDIN, as the name of the language, such as
:code:`python`, or the extension of the names of its files, such as
:code:`py`, and if the text cannot be highlighted, the reason is shown in
the status line. The text is shown as it is read, and highlighted once all of
it has been read. Text that is followed is never highlighted. The colors are set by :opt:`pygments_style
<kitten-pager.pygments_style>` and :opt:`dark_pygments_style
<kitten-pager.dark_pygments_style>`.


--open-link-with
The command to open hyperlinks with when they are clicked. The URL is added as
the last argument. By default, the terminal is asked to open them, as if they
were clicked on in the terminal, using the :doc:`protocol to open URLs
</open-url-protocol>`. kitty then opens them in the same way as other
hyperlinks, respecting :opt:`allow_hyperlinks` and its :doc:`open actions
</open_actions>`, on the computer it runs on, even when the pager runs on
another one over SSH. Links are not opened in terminals that do not support
this protocol, unless this option is used. It is not used in secure mode,
when :code:`LESSSECURE` or :code:`PAGERSECURE` is set, see
:ref:`pager_secure_mode`.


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
Text can come from the specified files or from STDIN. If no filename is specified
and STDIN is not a TTY, it is used. The files are shown one at a time, with
commands such as :code:`:next` to go to the next one. Folders and archives are
shown as a list of the files in them, which can be opened.

As in :program:`less`, the keys of the commands of arguments that start with
:code:`+` are pressed once all of the text was read, for instance :code:`+G` to
show the end of the text, :code:`+50g` to show its 50th line, :code:`+F` to
follow it, and :code:`+/text` to search for text.
"""
usage = '[+command ...] [filename ...]'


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
    cd['args_completion'] = CompletionSpec.from_string('type:file mime:text/*,image/* group:"Text files and images"')
elif __name__ == '__conf__':
    sys.options_definition = definition  # type: ignore
