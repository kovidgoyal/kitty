#!/usr/bin/env python
# License: GPLv3 Copyright: 2019, Kovid Goyal <kovid at kovidgoyal.net>


import os
import shutil
from collections.abc import Callable, Container, Iterable, Iterator, Sequence
from contextlib import suppress
from copy import copy
from typing import Any, Literal, NamedTuple, TypedDict

from .boss import Boss, stdin_places_images
from .child import BaseChild
from .cli import parse_args
from .cli_stub import LaunchCLIOptions
from .clipboard import set_clipboard_string, set_primary_selection
from .constants import is_wayland
from .domains import DomainWindow, address_of_domain, is_remote_domain
from .fast_data_types import (
    COLOR_LAYER_WINDOW,
    GraphicsManager,
    add_timer,
    current_focused_os_window_id,
    get_boss,
    get_options,
    get_os_window_title,
    monotonic,
    patch_color_profiles,
)
from .launch_wrapper import LaunchRequest
from .options.utils import env as parse_env
from .program_status import PROCESS_EXIT_TOKEN_FD_ENV_VAR
from .tabs import Tab, TabManager
from .types import (
    DockSpec,
    FloatSpec,
    LayerShellConfig,
    OverlayType,
    dock_edges,
    float_anchors,
    float_border_styles,
    float_scopes,
    parse_dock_spec,
    parse_float_spec,
    run_once,
)
from .utils import get_editor, log_error, resolve_custom_file, which
from .window import CwdRequest, CwdRequestType, Watchers, Window
from .window_list import WindowGroup


class LaunchSpec(NamedTuple):
    opts: LaunchCLIOptions
    args: list[str]


# Options definition {{{
env_docs = """\
type=list
Environment variables to set in the child process. Can be specified multiple
times to set different environment variables. Syntax: :code:`name=value`. Using
:code:`name=` will set to empty string and just :code:`name` will remove the
environment variable.
"""


remote_control_password_docs = """\
type=list
Restrict the actions remote control is allowed to take. This works like
:opt:`remote_control_password`. You can specify a password and list of actions
just as for :opt:`remote_control_password`. For example::

    --remote-control-password '"my passphrase" get-* set-colors'

This password will be in effect for this window only.
Note that any passwords you have defined for :opt:`remote_control_password`
in :file:`kitty.conf` are also in effect. You can override them by using the same password here.
You can also disable all :opt:`remote_control_password` global passwords for this window, by using::

    --remote-control-password '!'

This option only takes effect if :option:`--allow-remote-control`
is also specified. Can be specified multiple times to create multiple passwords.
This option was added to kitty in version 0.26.0
"""


dock_launch_types = 'window-dock', 'tab-dock', 'os-window-dock'
float_launch_types = 'float-window', 'float-tab', 'float-os-window'
overlay_launch_types = 'overlay', 'overlay-main'
hold_after_ssh_cwd_values = 'current', 'last_reported', 'oldest'
launch_types = (
    ('window', 'window-dock', 'float-window', 'tab', 'tab-dock', 'float-tab')
    + ('os-window-dock', 'float-os-window', 'os-window', 'os-panel')
    + overlay_launch_types
    + ('background', 'clipboard', 'primary')
)


@run_once
def options_spec() -> str:
    from .rc.set_spacing import SPACING_SETTINGS_DOC

    return f"""
--source-window
A match expression to select the window from which data such as title, colors, env vars,
screen contents, etc. are copied. When not specified the currently active window is used.
See :ref:`search_syntax` for the syntax used for specifying windows.


--window-title --title
The title to set for the new window. By default, title is controlled by the
child process. The special value :code:`current` will copy the title from the
:option:`source window <launch --source-window>`.


--tab-title
The title for the new tab if launching in a new tab. By default, the title
of the active window in the tab is used as the tab title. The special value
:code:`current` will copy the title from the tab containing the
:option:`source window <launch --source-window>`.


--type
type=choices
default=window
choices={','.join(launch_types)}
Where to launch the child process:

:code:`window`
    A new :term:`kitty window <window>` in the current tab

:code:`window-dock`
    A new :term:`kitty window <window>` docked to an edge of the active window
    in the current tab. It is shown whenever that window is shown and is closed
    when that window is closed. Use :option:`launch --dock-spec` to control
    where it is placed. See :ref:`docks`.

:code:`tab-dock`
    A new :term:`kitty window <window>` docked to an edge of the current tab,
    the layout arranges the other windows in the remaining space. It is closed
    when the last non-docked window in the tab is closed. See :ref:`docks`.

:code:`os-window-dock`
    A new :term:`kitty window <window>` docked to an edge of the current
    :term:`OS window <os_window>`, below the tab bar. It is shown in every tab of the OS
    window, outside the docks of the tab, and is closed when the OS window is
    closed. See :ref:`docks`.

:code:`float-window`
    A new :term:`kitty window <window>` floating over the active window in the
    current tab. It is shown whenever that window is shown and is closed when
    that window is closed. Use :option:`launch --float-spec` to control where
    it is placed. See :ref:`floats`.

:code:`float-tab`
    A new :term:`kitty window <window>` floating over the current tab. It is
    closed when the last window in the tab that is not docked or floating is
    closed, unless it uses the :code:`on-last-window-close` setting of
    :option:`launch --float-spec`. See :ref:`floats`.

:code:`float-os-window`
    A new :term:`kitty window <window>` floating over the current
    :term:`OS window <os_window>`, below the tab bar. It is shown in every tab
    of the OS window and is closed when the OS window is closed. See :ref:`floats`.

:code:`tab`
    A new :term:`tab` in the current OS window. Not available when the
    :doc:`launch <launch>` command is used in :ref:`startup sessions <sessions>`.

:code:`os-window`
    A new :term:`operating system window <os_window>`.  Not available when the
    :doc:`launch <launch>` command is used in :ref:`startup sessions <sessions>`.

:code:`overlay`
    An :term:`overlay window <overlay>` covering the current active kitty window

:code:`overlay-main`
    An :term:`overlay window <overlay>` covering the current active kitty window.
    Unlike a plain overlay window, this window is considered as a :italic:`main`
    window which means it is used as the active window for getting the current working
    directory, the input text for kittens, launch commands, etc. Useful if this overlay is
    intended to run for a long time as a primary window.

:code:`background`
    The process will be run in the :italic:`background`, without a kitty
    window. Note that if :option:`kitten @ launch --allow-remote-control` is
    specified the :envvar:`KITTY_LISTEN_ON` environment variable will be set to
    a dedicated socket pair file descriptor that the process can use for remote
    control.

:code:`clipboard`, :code:`primary`
    These two are meant to work with :option:`--stdin-source <launch --stdin-source>` to copy
    data to the :italic:`system clipboard` or :italic:`primary selection`.

:code:`os-panel`
    Similar to :code:`os-window`, except that it creates the new OS Window as a desktop panel.
    Only works on platforms that support this, such as Wayland compositors that support the layer
    shell protocol. Use the :option:`kitten @ launch --os-panel` option to configure the panel.

#placeholder_for_formatting#


--dock-spec
type=list
The placement of a :code:`window-dock`, :code:`tab-dock` or
:code:`os-window-dock` window, as settings of the form :code:`key=value`,
separated by spaces. Can be specified multiple times, later settings override
earlier ones. For example::

    --dock-spec "edge=left size=25% focusable=no"

The available settings are:

:code:`edge`
    The edge at which to place the window, one of: {', '.join(f':code:`{e}`' for e in dock_edges)}.
    When there are multiple docks at an edge, later docks are placed inside
    earlier ones. Defaults to :code:`bottom`.

:code:`size`
    For docks at the top or bottom edge this is a number of rows, for docks at
    the left or right edge a number of columns. The space for the window's
    margin, border and padding is added to it. Alternately, add a :code:`%`
    suffix to specify the size as a percentage of the window, tab or OS window
    being docked to, including the window's decorations, for example:
    :code:`25%`. Defaults to :code:`1`.

:code:`focusable`
    Whether the window can get keyboard focus, :code:`yes` or :code:`no`. Use
    :code:`no` for docks that only display information, such as status bars.
    Defaults to :code:`yes`.


--dock-edge
type=choices
default=bottom
choices={','.join(dock_edges)}
!


--dock-size
default=1
!


--dock-skip-focus
type=bool-set
!


--float-spec
type=list
The placement and appearance of a :code:`float-window`, :code:`float-tab` or
:code:`float-os-window` window, as settings of the form :code:`key=value`,
separated by spaces. Can be specified multiple times, later settings override
earlier ones. For example::

    --float-spec "size=80x24 anchor=top-right offset=-2,1 title-bar=yes"

The available settings are:

:code:`size`
    The size of the window, of the form :code:`WIDTHxHEIGHT`. Each of the width
    and height is either a number of cells, to which the space for the
    window's margin, border and padding is added, or, with a :code:`%` suffix,
    a percentage of the window, tab or OS window being floated over, including
    the window's decorations. For example: :code:`80x24` or :code:`60%x40%`.
    The window is made smaller if there is not enough space for it. Defaults
    to :code:`50%x50%`.

:code:`anchor`
    Where to place the window within the window, tab or OS window being
    floated over, before applying the offset. One of: {', '.join(f':code:`{a}`' for a in float_anchors)}.
    Defaults to :code:`center`.

:code:`offset`
    The offset, in cells, of the window from where the anchor places it, of
    the form :code:`X,Y`. Positive values move the window right and down,
    negative values left and up. The offsets can be fractional, for example:
    :code:`2.5,-1`. The window is kept within the area it floats
    over. Defaults to :code:`0,0`.

:code:`opacity`
    The opacity of the background of the window, a number from zero to one.
    The background is blended with the windows below it.
    Defaults to :code:`1`.

:code:`focusable`
    Whether the window can get keyboard focus, :code:`yes` or :code:`no`.
    Defaults to :code:`yes`.

:code:`title-bar`
    Whether to show a :opt:`window title bar <window_title_bar>` in the window,
    regardless of :opt:`window_title_bar_min_windows`, :code:`yes` or
    :code:`no`. The window can be moved by dragging its title bar with the
    mouse. Defaults to :code:`no`.

:code:`hidden`
    Whether to create the window hidden, :code:`yes` or :code:`no`. Hidden
    windows are not shown, but the program running in them keeps running. Use
    the :ac:`toggle_floating_window` action to show them. Defaults to
    :code:`no`.

:code:`border-style`
    The style of the border, one of: {', '.join(f':code:`{x}`' for x in float_border_styles)}.
    No space is reserved for the border with :code:`none`. The :code:`double`
    style needs a border width of at least three pixels. Defaults to :code:`solid`.

:code:`border-width`
    The width of the border, in pixels (:code:`px`) or points (:code:`pt`),
    points if no unit is specified. Defaults to :opt:`window_border_width`.

:code:`border-radius`
    The radius of the corners of the border, in pixels or points, as for
    :code:`border-width`, zero for square corners. The padding of the window
    follows the curve of the border and is made large enough that the text of
    the window stays inside it. Defaults to :opt:`window_border_radius`.

:code:`border-color`
    The color of the border when the window does not have the keyboard focus.
    Defaults to :opt:`inactive_border_color`.

:code:`border-active-color`
    The color of the border when the window has the keyboard focus. Defaults to
    :opt:`active_border_color`. The border uses :opt:`bell_border_color`
    when the window needs attention.

:code:`shadow`
    The size of the blur of a shadow drawn around the window, over the windows
    below it, in pixels or points, as for :code:`border-width`, or :code:`none`
    for no shadow. Defaults to :code:`none`.

:code:`shadow-color`
    The color of the shadow, optionally followed by :code:`@` and its opacity,
    a number from zero to one, for example: :code:`#000000@0.5`. Defaults to
    :code:`#000000@0.4`.

:code:`shadow-offset`
    The offset of the shadow from the window, in pixels, of the form
    :code:`X,Y`. Positive values move it right and down. Defaults to
    :code:`0,0`.

:code:`modal`
    Whether the window is modal, :code:`yes` or :code:`no`. A modal window
    takes the keyboard focus, even with :option:`launch --keep-focus`, and
    keeps it, getting all keyboard and mouse input to its OS window while its
    tab is active, until it is closed. Only shortcuts and mouse actions that
    act on the window itself work, such as copying, pasting, scrolling,
    changing the font size and :ac:`close_window`; everything else makes its
    border flash. A hidden modal window is not modal until it is shown again.
    Modal windows must be focusable, cannot be made modal or non-modal after
    they are created and are not saved in :ref:`sessions <sessions>`.
    Defaults to :code:`no`.

:code:`cascade`
    Move the window when it would be placed exactly over another shown
    floating window that floats over the same window, tab or OS window, so that
    it does not hide it. Either :code:`yes`, to move it by steps of two cells
    across and one cell down, or the size of the step, in cells, of the form
    :code:`X,Y`, for example: :code:`3,1.5`. The steps can be fractional.
    Positive values move the window right and down, negative values left and
    up, except that windows anchored at the right or bottom move away from that
    edge, so that positive values move them left or up. The window is moved by
    as few steps as are needed for it to not be exactly over another window,
    when it is created or shown, or its size or placement is changed, other
    than by moving it, and the steps are added to its :code:`offset`. If there
    is no room left to move it, it is not moved. Defaults to :code:`no`.

:code:`on-last-window-close`
    What to do when the last window in the tab that is not docked or floating
    is closed or moved to another tab, either :code:`close`, to close this window
    too, or :code:`promote`, to have it take the place of that window,
    as a normal window in the layout, keeping the tab open. Only one
    window is promoted, the most recently focused one that is not hidden, if any,
    all other docked and floating windows in the tab are unaffected. Closing
    the tab itself closes this window regardless. Can be used only with
    :code:`float-tab` windows that are not :code:`modal`. Defaults to
    :code:`close`.


--keep-focus --dont-take-focus
type=bool-set
Keep the focus on the currently active window instead of switching to the newly
opened window.


--focus-existing
A match expression to select an existing window or tab. If a match is found,
it is focused and nothing new is launched, otherwise the launch proceeds as
normal. When :option:`--type <launch --type>` is :code:`tab` the expression
selects tabs, otherwise it selects windows, in all OS Windows. See :ref:`search_syntax` for the
syntax for specifying windows and tabs. The special value :code:`@title` matches
the tab whose title is exactly the value of :option:`--tab-title <launch --tab-title>`
or, for other types, the window whose title is exactly the value of
:option:`--window-title <launch --window-title>`. Unlike a match expression,
:code:`@title` only considers the tabs shown in the tab bar of the OS Window in
which the new tab/window would be created, so tabs hidden by :opt:`tab_bar_filter`
are ignored. For the :code:`os-window` and :code:`os-panel` types, it considers
windows in all OS Windows. If :option:`--keep-focus <launch --keep-focus>`
is also specified, the matched window/tab is not focused. Has no effect for the
:code:`background`, :code:`clipboard` and :code:`primary` types and in
:ref:`startup sessions <sessions>`. Useful for mapping a key to switch to a
window or tab, creating it if it does not exist, for example::

    map ctrl+1 launch --type=tab --tab-title=1 --location=by-title --focus-existing=@title


--cwd
completion=type:directory kwds:current,oldest,last_reported,root
The working directory for the newly launched child. Use the special value
:code:`current` to use the working directory of the :option:`source window <launch --source-window>`.
The special value :code:`last_reported` uses the last working directory reported
by the shell (needs :ref:`shell_integration` to work). The special value
:code:`oldest` works like :code:`current` but uses the working directory of the
oldest foreground process associated with the currently active window rather
than the newest foreground process. Finally, the special value :code:`root`
refers to the process that was originally started when the window was created.
If kitty itself started that process via a wrapper, such as :file:`/usr/bin/login`
on macOS, the wrapper is ignored and its first child is used instead. The
working directory reported by the shell is used only when the root process is in
the foreground.

When opening in the same working directory as the current window causes the new
window to connect to a remote host, you can use the :option:`--hold-after-ssh`
flag to prevent the new window from closing when the connection is terminated.


--add-to-session
Add the newly created window/tab to the specified session. Use :code:`.` to add
to the session of the :option:`source window <launch --source-window>`, if any. See :ref:`sessions`
for what a session is and how to use one. By default, the window is added to the
session of the :option:`source window <launch --source-window>` when :option:`launch --cwd`
is set to use the working directory from that window, otherwise the newly created window
does not belong to any session. To force adding to no session, use the value :code:`!`.
Adding a newly created window to a session is purely temporary, it does not change the actual
session file, for that you have to resave the session. Note that using this flag in a launch
command within a session file has no effect as the window is always added to the
session belonging to that file.


--domain
Run the program in the specified :doc:`domain </kittens/daemon>`, so that it keeps running when kitty
quits. Either the :ref:`alias <domain_aliases>` of a domain or an address, such as :code:`local:`.
Use :code:`.` for the domain of the :option:`source window <launch --source-window>`, if any.
By default, the program is run in the domain of the :option:`source window <launch --source-window>`
when :option:`launch --cwd` is set to use the working directory from that window, otherwise it is
run by kitty itself. To force it to be run by kitty itself, use the value :code:`!`. Has no effect for the
:code:`background`, :code:`clipboard` and :code:`primary` types.


--env
{env_docs}


--var
type=list
User variables to set in the created window. Can be specified multiple
times to set different user variables. Syntax: :code:`name=value`. Using
:code:`name=` will set to empty string.


--hold
type=bool-set
Keep the window open even after the command being executed exits, at a shell prompt.
The shell will be run after the launched command exits.


--copy-colors
type=bool-set
Set the colors of the newly created window to be the same as the colors in the
:option:`source window <launch --source-window>`.


--copy-cmdline
type=bool-set
Ignore any specified command line and instead use the command line from the
:option:`source window <launch --source-window>`.


--copy-env
type=bool-set
Copy the environment variables from the :option:`source window <launch --source-window>` into the newly
launched child process. Note that this only copies the environment when the
window was first created, as it is not possible to get updated environment variables
from arbitrary processes. In particular, this means, if you are running a shell in the
window and the shell has set env vars in its rc files, these will **not** be copied.
To copy that environment, use either the :ref:`clone-in-kitty <clone_shell>` feature
or the kitty remote control feature with :option:`kitten @ launch --copy-env`.


--location
type=choices
default=default
choices=first,after,before,neighbor,last,vsplit,hsplit,split,by-title,default
Where to place the newly created window when it is added to a tab which already
has existing windows in it. :code:`after` and :code:`before` place the new
window before or after the active window. :code:`neighbor` is a synonym for
:code:`after`. Also applies to creating a new tab, where the value of
:code:`after` will cause the new tab to be placed next to the current tab
instead of at the end. The value :code:`by-title` applies only to new tabs,
it places the new tab before the first tab whose title sorts after the title
of the new tab, as specified by :option:`--tab-title <launch --tab-title>`. This
keeps tabs in alphabetical order, if they already are. The values of :code:`vsplit`, :code:`hsplit` and
:code:`split` are only used by the :code:`splits` layout and control if the new
window is placed in a vertical, horizontal or automatic split with the currently
active window. The default is to place the window in a layout dependent manner,
typically, after the currently active window. See :option:`--next-to <launch --next-to>`
to use a window other than the currently active window.


--next-to
A match expression to select the window next to which the new window is created.
See :ref:`search_syntax` for the syntax for specifying windows. If not specified
defaults to the active window. When used via remote control
this option is ignored unless the matched window is in the target tab (default active tab).
When using :option:`--type <launch --type>` of :code:`tab`, the tab will be created
in the OS Window containing the matched window.


--bias
type=float
default=0
The bias used to alter the size of the window.
It controls what fraction of available space the window takes. The exact meaning
of bias depends on the current layout.

* Splits layout: The bias is interpreted as a percentage between 0 and 100.
When splitting a window into two, the new window will take up the specified fraction
of the space allotted to the original window and the original window will take up
the remainder of the space.

* Vertical/horizontal layout: The bias is interpreted as adding/subtracting from the
normal size of the window. It should be a number between -90 and 90. This number is
the percentage of the OS Window size that should be added to the window size.
So for example, if a window would normally have been size 50 in the layout inside an
OS Window that is size 80 high and --bias -10 is used it will become *approximately*
size 42 high. Note that sizes are approximations, you cannot use this method to
create windows of fixed sizes.

* Tall layout: If the window being created is the *first* window in a column, then
the bias is interpreted as a percentage, as for the splits layout, splitting the OS
Window width between columns. If the window is a second or subsequent window in a column
the bias is interpreted as adding/subtracting from the window size as for the vertical
layout above.

* Fat layout: Same as tall layout except it goes by rows instead of columns.

* Grid layout: The bias is interpreted the same way as for the Vertical and Horizontal
layouts, as something to be added/subtracted to the normal size. However, the
since in a grid layout there are rows *and* columns, the bias on the first window in a column
operates on the columns. Any later windows in that column operate on the row.
So, for example, if you bias the first window in a grid layout it will change the width
of the first column, the second window, the width of the second column, the third window,
the height of the second row and so on.

The bias option was introduced in kitty version 0.36.0.


--allow-remote-control
type=bool-set
Programs running in this window can control kitty (even if remote control is not
enabled in :file:`kitty.conf`). Note that any program with the right level of
permissions can still write to the pipes of any other program on the same
computer and therefore can control kitty. It can, however, be useful to block
programs running on other computers (for example, over SSH) or as other users.
See :option:`--remote-control-password` for ways to restrict actions allowed by
remote control.


--remote-control-password
{remote_control_password_docs}

--stdin-source
type=choices
default=none
choices=none,@selection,@screen,@screen_scrollback,@alternate,@alternate_scrollback,@first_cmd_output_on_screen,@last_cmd_output,@last_visited_cmd_output
Pass the screen contents as :file:`STDIN` to the child process.

:code:`@selection`
    is the currently selected text in the :option:`source window <launch --source-window>`.

:code:`@screen`
    is the contents of the :option:`source window <launch --source-window>`.

:code:`@screen_scrollback`
    is the same as :code:`@screen`, but includes the scrollback buffer as well.

:code:`@alternate`
    is the secondary screen of the :option:`source window <launch --source-window>`. For example if you run
    a full screen terminal application, the secondary screen will
    be the screen you return to when quitting the application.

:code:`@first_cmd_output_on_screen`
    is the output from the first command run in the shell on screen.

:code:`@last_cmd_output`
    is the output from the last command run in the shell.

:code:`@last_visited_cmd_output`
    is the first output below the last scrolled position via :ac:`scroll_to_prompt`,
    this needs :ref:`shell integration <shell_integration>` to work.

#placeholder_for_formatting#


--stdin-add-formatting
type=bool-set
When using :option:`--stdin-source <launch --stdin-source>` add formatting
escape codes, without this only plain text will be sent.


--stdin-add-line-wrap-markers
type=bool-set
When using :option:`--stdin-source <launch --stdin-source>` add a carriage
return at every line wrap location (where long lines are wrapped at screen
edges). This is useful if you want to pipe to program that wants to duplicate
the screen layout of the screen.


--stdin-add-image-placements
type=bool-set
When using :option:`--stdin-source <launch --stdin-source>` with
:option:`--stdin-add-formatting <launch --stdin-add-formatting>`, also add the
escape codes that place the images, and give the images to the new window, for
programs that support this, such as the :doc:`pager kitten </kittens/pager>`
with :code:`--role=scrollback`. Other programs must follow the :code:`images`
feature of :ref:`scrollback pagers <scrollback_pager_features>`. Only the text
of the main screen with its scrollback, as with :code:`@screen_scrollback`, and
the output of commands can have images, not for instance :code:`@screen`. Cannot
be used with types that do not create a window, such as :code:`background`. In
a window of a :doc:`domain </kittens/daemon>`, the images are lost when kitty
reattaches to it.


--marker
Create a marker that highlights text in the newly created window. The syntax is
the same as for the :ac:`toggle_marker` action (see :doc:`/marks`).


--os-window-class
Set the :italic:`WM_CLASS` property on X11 and the application id property on
Wayland for the newly created OS window when using :option:`--type=os-window
<launch --type>`. Defaults to whatever is used by the parent kitty process,
which in turn defaults to :code:`kitty`.


--os-window-name
Set the :italic:`WM_NAME` property on X11 for the newly created OS Window when
using :option:`--type=os-window <launch --type>`. Defaults to
:option:`--os-window-class <launch --os-window-class>`.


--os-window-title
Set the title for the newly created OS window. This title will override any
titles set by programs running in kitty. The special value :code:`current` will
copy the title from the OS Window containing the
:option:`source window <launch --source-window>`.


--os-window-state
type=choices
default=normal
choices=normal,fullscreen,maximized,minimized
The initial state for the newly created OS Window.


--os-window-position
The position, for example :code:`10x20`, on screen at which to place the newly
created OS Window. This may or may not work depending on the policies of the
desktop environment/window manager. It never works on Wayland.


--logo
completion=type:file ext:png,jpg,jpeg,webp,gif,bmp,tiff,jxl group:"Images" relative:conf
Path to an image to use as the logo for the newly created window. Must be in
PNG/JPEG/WEBP/GIF/TIFF/BMP/JXL format. See
:opt:`window_logo_path`. Relative paths are resolved from the kitty configuration directory.


--logo-position
The position for the window logo. Only takes effect if :option:`--logo` is
specified. See :opt:`window_logo_position`.


--logo-alpha
type=float
default=-1
The amount the window logo should be faded into the background. Only takes
effect if :option:`--logo` is specified. See :opt:`window_logo_alpha`.


--color
type=list
Change colors in the newly launched window. You can either specify a path to a
:file:`.conf` file with the same syntax as :file:`kitty.conf` to read the colors
from, or specify them individually, for example::

    --color background=white --color foreground=red


--spacing
type=list
Set the margin and padding for the newly created window.
{SPACING_SETTINGS_DOC}
Can be specified multiple times. Note that this is ignored for overlay windows as these use the settings
from the base window.


--watcher -w
type=list
completion=type:file ext:py relative:conf group:"Python scripts"
Path to a Python file. Appropriately named functions in this file will be called
for various events, such as when the window is resized, focused or closed. See
the section on watchers in the launch command documentation: :ref:`watchers`.
Relative paths are resolved relative to the :ref:`kitty config directory
<confloc>`. Global watchers for all windows can be specified with
:opt:`watcher` in :file:`kitty.conf`.


--os-panel
type=list
Options to control the creation of desktop panels. Takes the same settings
as the :doc:`panel kitten </kittens/panel>`, except for :option:`--override <kitty +kitten panel --override>`
and :option:`--config <kitty +kitten panel --config>`. Can be specified multiple times.
The ``app-id`` and ``name``
settings (not available on macOS), when specified, take precedence over :option:`--os-window-class <launch --os-window-class>`
and :option:`--os-window-name <launch --os-window-name>`.
For example, to create a desktop panel at the bottom of the screen two lines high::

    launch --type os-panel --os-panel lines=2 --os-panel edge=bottom sh -c "echo; echo; echo hello; sleep 5s"


--hold-after-ssh
type=bool-set
When using :option:`--cwd`:code:`=current` or similar from a window that is running the ssh kitten,
the new window will run a local shell after disconnecting from the remote host, when this option
is specified.
"""


# }}}


def parse_launch_args(args: Sequence[str] | None = None) -> LaunchSpec:
    args = list(args or ())
    try:
        opts, args = parse_args(result_class=LaunchCLIOptions, args=args, ospec=options_spec)
    except SystemExit as e:
        raise ValueError(str(e)) from e
    return LaunchSpec(opts, args)


def remote_domain_for_launch(opts: LaunchCLIOptions, source_child: BaseChild) -> str:
    """The domain on another computer in which the program will be run, if any. Only its own environment is meaningful there."""
    if opts.type in non_window_launch_types:
        return ''  # always run on this computer
    if opts.domain == '.' or (not opts.domain and opts.cwd in CwdRequestType.__members__):
        return source_child.remote_domain
    if opts.domain in (None, '', '!'):
        return ''
    ans = address_of_domain(opts.domain or '')
    return ans if is_remote_domain(ans) else ''


def get_env(opts: LaunchCLIOptions, active_child: BaseChild | None = None, base_env: dict[str, str] | None = None) -> dict[str, str]:
    env: dict[str, str] = {}
    if opts.copy_env and active_child and active_child.remote_domain == remote_domain_for_launch(opts, active_child):
        env.update(active_child.foreground_environ)
    if base_env is not None:
        env.update(base_env)
    for x in opts.env:
        for k, v in parse_env(x, env):
            env[k] = v
    return env


class OSPanelSettings(NamedTuple):
    layer_shell_config: LayerShellConfig
    # Only set when explicitly specified in the panel settings
    wclass: str | None
    wname: str | None


def os_panel_settings_from_panel_opts(panel_opts: Iterable[str]) -> OSPanelSettings:
    from kittens.panel.main import layer_shell_config, parse_panel_args

    args = [('' if x.startswith('--') else '--') + x for x in panel_opts]
    seen: dict[str, object] = {}
    try:
        opts, _ = parse_panel_args(args, track_seen_options=seen)
    except SystemExit as e:
        raise ValueError(str(e))
    return OSPanelSettings(layer_shell_config(opts), opts.cls if 'cls' in seen else None, opts.name if 'name' in seen else None)


def layer_shell_config_from_panel_opts(panel_opts: Iterable[str]) -> LayerShellConfig:
    return os_panel_settings_from_panel_opts(panel_opts).layer_shell_config


def parse_os_window_position(position: str | None) -> tuple[int | None, int | None]:
    if not position:
        return None, None
    x, _, y = position.lower().partition('x')
    return int(x), int(y)


def tab_for_window(boss: Boss, opts: LaunchCLIOptions, target_tab: Tab | None, next_to: Window | None, add_to_session: str) -> Tab:

    def create_tab(tm: TabManager | None = None) -> Tab:
        if tm is None:
            # Showing a focused OS window activates kitty on macOS, raising it
            # above the application in use. When there is no active window,
            # nothing is focused after the launch, so focus the new OS window.
            focus_on_show = not opts.keep_focus or boss.active_window is None
            if opts.type == 'os-panel':
                ps = os_panel_settings_from_panel_opts(opts.os_panel)
                oswid = boss.add_os_panel(
                    ps.layer_shell_config, ps.wclass or opts.os_window_class, ps.wname or opts.os_window_name, focus_on_show=focus_on_show
                )
            else:
                x, y = (None, None) if is_wayland() else parse_os_window_position(opts.os_window_position)
                oswid = boss.add_os_window(
                    wclass=opts.os_window_class,
                    wname=opts.os_window_name,
                    window_state=opts.os_window_state,
                    override_title=opts.os_window_title or None,
                    x=x,
                    y=y,
                    focus_on_show=focus_on_show,
                )
            tm = boss.os_window_map[oswid]
            tm.created_in_session_name = add_to_session
        tab = tm.new_tab(empty_tab=True, location=opts.location, title=opts.tab_title or '')
        tab.created_in_session_name = add_to_session
        return tab

    if opts.type == 'tab':
        tm = boss.active_tab_manager
        if next_to is not None and (tab := next_to.tabref()) is not None and (qtm := tab.tab_manager_ref()) is not None:
            tm = qtm
        if target_tab is not None:
            tm = target_tab.tab_manager_ref() or tm
        tab = create_tab(tm)
    elif opts.type in ('os-window', 'os-panel'):
        tab = create_tab()
    else:
        if target_tab is not None:
            tab = target_tab
        else:
            tab = boss.active_tab
            if next_to is not None and (qtab := next_to.tabref()) is not None:
                tab = qtab
            tab = tab or create_tab()
    return tab


watcher_modules: dict[str, Any] = {}


def load_watch_modules(watchers: Iterable[str]) -> Watchers | None:
    watchers = tuple(watchers)
    if not watchers:
        return None
    import runpy

    ans = Watchers()
    boss = get_boss()
    for path in watchers:
        path = resolve_custom_file(path)
        m = watcher_modules.get(path, None)
        if m is None:
            try:
                m = runpy.run_path(path, run_name='__kitty_watcher__')
            except Exception as err:
                import traceback

                log_error(traceback.format_exc())
                log_error(f'Failed to load watcher from {path} with error: {err}')
                watcher_modules[path] = False
                continue
            watcher_modules[path] = m
            w = m.get('on_load')
            if callable(w):
                try:
                    w(boss, {})
                except Exception as err:
                    import traceback

                    log_error(traceback.format_exc())
                    log_error(f'Failed to call on_load() in watcher from {path} with error: {err}')
        if m is False:
            continue
        w = m.get('on_close')
        if callable(w):
            ans.on_close.append(w)
        w = m.get('on_resize')
        if callable(w):
            ans.on_resize.append(w)
        w = m.get('on_focus_change')
        if callable(w):
            ans.on_focus_change.append(w)
        w = m.get('on_set_user_var')
        if callable(w):
            ans.on_set_user_var.append(w)
        w = m.get('on_title_change')
        if callable(w):
            ans.on_title_change.append(w)
        w = m.get('on_cwd_change')
        if callable(w):
            ans.on_cwd_change.append(w)
        w = m.get('on_cmd_startstop')
        if callable(w):
            ans.on_cmd_startstop.append(w)
        w = m.get('on_program_status_change')
        if callable(w):
            ans.on_program_status_change.append(w)
        w = m.get('on_color_scheme_preference_change')
        if callable(w):
            ans.on_color_scheme_preference_change.append(w)
        w = m.get('on_tab_bar_dirty')
        if callable(w):
            ans.on_tab_bar_dirty.append(w)
        w = m.get('on_quit')
        if callable(w):
            ans.on_quit.append(w)
    return ans


class LaunchKwds(TypedDict):
    allow_remote_control: bool
    remote_control_passwords: dict[str, Sequence[str]] | None
    cwd_from: CwdRequest | None
    cwd: str | None
    location: str | None
    override_title: str | None
    copy_colors_from: Window | None
    marker: str | None
    cmd: list[str] | None
    overlay_for: int | None
    dock: DockSpec | None
    os_window_dock: bool
    floating: FloatSpec | None
    stdin: bytes | None
    hold: bool
    bias: float | None
    hold_after_ssh: bool
    expand_cwd: bool


def apply_colors(window: Window, spec: Sequence[str]) -> None:
    from .colors import parse_colors

    colors, transparent_background_colors = parse_colors(spec)
    profiles = (window.screen.color_profile,)
    patch_color_profiles(colors, transparent_background_colors, profiles, COLOR_LAYER_WINDOW)


def parse_var(defn: Iterable[str]) -> Iterator[tuple[str, str]]:
    for item in defn:
        a, sep, b = item.partition('=')
        yield a, b


class ForceWindowLaunch:
    def __init__(self) -> None:
        self.force = False

    def __bool__(self) -> bool:
        return self.force

    def __call__(self, force: bool) -> 'ForceWindowLaunch':
        self.force = force
        return self

    def __enter__(self) -> None:
        pass

    def __exit__(self, *a: object) -> None:
        self.force = False


force_window_launch = ForceWindowLaunch()
non_window_launch_types = 'background', 'clipboard', 'primary'


def dock_spec_from_opts(opts: LaunchCLIOptions) -> DockSpec:
    # --dock-edge, --dock-size and --dock-skip-focus are deprecated aliases for settings in --dock-spec
    legacy = [f'edge={opts.dock_edge}', f'size={"".join(opts.dock_size.split())}'] + (['focusable=no'] if opts.dock_skip_focus else [])
    return parse_dock_spec(*legacy, *opts.dock_spec)


def float_spec_from_opts(opts: LaunchCLIOptions) -> FloatSpec:
    "Raises ValueError for settings that are invalid or cannot be used with the type of window being launched"
    ans = parse_float_spec(*opts.float_spec)
    for scope in float_scopes:
        if opts.type == f'float-{scope}':
            ans.check_scope(scope)
    return ans


def parse_remote_control_passwords(allow_remote_control: bool, passwords: Sequence[str]) -> dict[str, Sequence[str]] | None:
    remote_control_restrictions: dict[str, Sequence[str]] | None = None
    if allow_remote_control and passwords:
        from kitty.options.utils import remote_control_password

        remote_control_restrictions = {}
        for rcp in passwords:
            for pw, rcp_items in remote_control_password(rcp, {}):
                remote_control_restrictions[pw] = rcp_items
    return remote_control_restrictions


def find_existing(boss: Boss, opts: LaunchCLIOptions, rc_from_window: Window | None = None, tm: TabManager | None = None) -> Window | Tab | None:
    # @title only considers the tabs visible in the tab bar of tm, the OS Window the
    # new tab/window would be created in, so that it respects tab_bar_filter
    q = opts.focus_existing
    if not q:
        return None
    visible_tabs: tuple[Tab, ...] = tuple(tm.tabs_to_be_shown_in_tab_bar) if tm is not None else ()
    if opts.type == 'tab':
        if q == '@title':
            if not opts.tab_title:
                raise ValueError('--focus-existing=@title requires --tab-title to also be specified')
            return next((t for t in visible_tabs if t.effective_title == opts.tab_title), None)
        return next(boss.match_tabs(q), None)
    if q == '@title':
        if not opts.window_title:
            raise ValueError('--focus-existing=@title requires --window-title to also be specified')
        candidates: Iterable[Window] = boss.all_windows if opts.type in ('os-window', 'os-panel') else (w for t in visible_tabs for w in t)
        return next((w for w in candidates if w.title == opts.window_title), None)
    return next(boss.match_windows(q, rc_from_window), None)


def tab_containing(window: Window) -> Tab | None:
    """The tab the window is in, None if it has been closed or detached from its tab"""
    tab = window.tabref()
    return tab if tab is not None and window in tab else None


def process_exit_token_pipe(token: str) -> int:
    # The read end of a pipe with only the token in it, the run-shell kitten
    # reads it from there, as it would be in /proc if it were in its environment
    r, w = os.pipe()
    try:
        os.write(w, token.encode())  # atomic, as it is shorter than PIPE_BUF
        # the child only keeps the passed file descriptors that are inheritable
        os.set_inheritable(r, True)
    except BaseException:
        os.close(r)
        raise
    finally:
        os.close(w)
    return r


def watch_for_held_program_exit(window: Window, token: str, child_death_callback: Callable[[int, Exception | None], None]) -> None:
    # The program run with --hold is run by the run-shell kitten, which then
    # runs the shell, so it tells kitty when the program exits, with the token.
    # If it does not, because the window is closed before the program exits or
    # a launch wrapper holds the window, the exit of the process of the window
    # is reported, as without --hold.
    def report(exit_status: int, exc: Exception | None = None) -> None:
        nonlocal reported
        window.on_held_program_exit = None
        if not reported:
            reported = True
            child_death_callback(exit_status, exc)

    reported = False
    window.on_held_program_exit = token.encode(), report
    window.child.notify_on_exit(report)


def _launch(
    boss: Boss,
    opts: LaunchCLIOptions,
    args: list[str],
    target_tab: Tab | None = None,
    force_target_tab: bool = False,
    is_clone_launch: str = '',
    rc_from_window: Window | None = None,
    base_env: dict[str, str] | None = None,
    child_death_callback: Callable[[int, Exception | None], None] | None = None,
    startup_command_via_shell_integration: Sequence[str] | str = (),
    restored_scrollback: bytes = b'',
    use_launch_wrapper: bool = True,
    expand_cwd: bool = True,
    *,
    overlay_target: Window | None = None,
    domain_window: DomainWindow | None = None,
) -> Window | None:
    source_window = boss.active_window_for_cwd
    if opts.source_window:
        for qw in boss.match_windows(opts.source_window, rc_from_window):
            source_window = qw
            break
    source_child = source_window.child if source_window else None
    next_to = boss.active_window
    if opts.next_to:
        for qw in boss.match_windows(opts.next_to, rc_from_window):
            next_to = qw
            break
    if target_tab and next_to and next_to not in target_tab:
        next_to = None
    if opts.window_title == 'current':
        opts.window_title = source_window.title if source_window else None
    if opts.tab_title == 'current':
        atab = boss.active_tab
        if source_window and (qt := source_window.tabref()):
            atab = qt
        opts.tab_title = atab.effective_title if atab else None
    if opts.os_window_title == 'current':
        tm = boss.active_tab_manager
        if source_window and (qt := source_window.tabref()) and (qr := qt.tab_manager_ref()):
            tm = qr
        opts.os_window_title = get_os_window_title(tm.os_window_id) if tm else None
    if opts.focus_existing and not force_target_tab and opts.type not in non_window_launch_types:
        scope_tm = boss.active_tab_manager
        if target_tab is not None:
            scope_tm = target_tab.tab_manager_ref() or scope_tm
        elif next_to is not None and (nt := next_to.tabref()) is not None:
            scope_tm = nt.tab_manager_ref() or scope_tm
        if (existing := find_existing(boss, opts, rc_from_window, scope_tm)) is not None:
            if not opts.keep_focus:
                if isinstance(existing, Window):
                    boss.set_active_window(existing, switch_os_window_if_needed=True)
                elif (aw := existing.active_window) is not None:
                    boss.set_active_window(aw, switch_os_window_if_needed=True)
                elif (etm := existing.tab_manager_ref()) is not None:
                    etm.set_active_tab(existing)
            return existing if isinstance(existing, Window) else existing.active_window
    env = get_env(opts, source_child, base_env)
    process_exit_token = ''
    if child_death_callback is not None and opts.hold and opts.type not in non_window_launch_types:
        # the run-shell kitten reports the exit of the program with this token
        import secrets

        process_exit_token = secrets.token_hex(16)
    kw: LaunchKwds = {
        'allow_remote_control': opts.allow_remote_control,
        'remote_control_passwords': parse_remote_control_passwords(opts.allow_remote_control, opts.remote_control_password),
        'cwd_from': None,
        'cwd': None,
        'location': None,
        'override_title': opts.window_title or None,
        'copy_colors_from': None,
        'marker': opts.marker or None,
        'cmd': None,
        'overlay_for': None,
        'dock': None,
        'os_window_dock': False,
        'floating': None,
        'stdin': None,
        'hold': False,
        'bias': None,
        'hold_after_ssh': False,
        'expand_cwd': expand_cwd,
    }
    spacing = {}
    if opts.spacing:
        from .rc.set_spacing import parse_spacing_settings, patch_window_edges

        spacing = parse_spacing_settings(opts.spacing)
    if opts.bias:
        kw['bias'] = max(-100, min(opts.bias, 100))
    if opts.cwd:
        if opts.cwd == 'current':
            if source_window:
                kw['cwd_from'] = CwdRequest(source_window)
        elif opts.cwd == 'last_reported':
            if source_window:
                kw['cwd_from'] = CwdRequest(source_window, CwdRequestType.last_reported)
        elif opts.cwd == 'oldest':
            if source_window:
                kw['cwd_from'] = CwdRequest(source_window, CwdRequestType.oldest)
        elif opts.cwd == 'root':
            if source_window:
                kw['cwd_from'] = CwdRequest(source_window, CwdRequestType.root)
        else:
            kw['cwd'] = opts.cwd
    if opts.hold_after_ssh:
        if opts.cwd not in hold_after_ssh_cwd_values:
            raise ValueError('--hold-after-ssh can only be supplied if --cwd=current or similar is also supplied')
        kw['hold_after_ssh'] = True

    if opts.location not in ('default', 'by-title'):
        kw['location'] = opts.location
    if opts.copy_colors and source_window:
        kw['copy_colors_from'] = source_window
    pipe_data: dict[str, Any] = {}
    # the images placed by the text given to the new window
    images: GraphicsManager | None = None
    if opts.stdin_add_image_placements:
        if not opts.stdin_add_formatting:
            raise ValueError('--stdin-add-image-placements requires --stdin-add-formatting')
        if opts.type in non_window_launch_types:
            raise ValueError(f'--stdin-add-image-placements cannot be used with --type={opts.type}')
    if opts.stdin_source != 'none':
        q = str(opts.stdin_source)
        if opts.stdin_add_formatting:
            if q in (
                '@screen',
                '@screen_scrollback',
                '@alternate',
                '@alternate_scrollback',
                '@first_cmd_output_on_screen',
                '@last_cmd_output',
                '@last_visited_cmd_output',
            ):
                q = f'@ansi_{q[1:]}'
        images_from: Window | None = None
        if opts.stdin_add_image_placements:
            # the active window changes when the new window is created
            w = source_window or boss.active_window
            if w is not None and stdin_places_images(w, q):
                images_from = w
        if opts.stdin_add_line_wrap_markers:
            q += '_wrap'
        penv, stdin = boss.process_stdin_source(window=source_window, stdin=q, copy_pipe_data=pipe_data, add_image_placements=images_from is not None)
        if stdin:
            kw['stdin'] = stdin
            if images_from is not None:
                # copied now, as creating the new window can resize the source window, losing images from it
                images = images_from.screen.images_for_pager()
            if penv:
                env.update(penv)

    cmd = args or None
    if opts.copy_cmdline and source_child:
        # what another computer says is running there must not be run on this one
        if not source_child.remote_domain or source_child.remote_domain == remote_domain_for_launch(opts, source_child):
            cmd = source_child.foreground_cmdline
    active = boss.active_window
    # Checked before creating the new window, as a new OS window can take the focus
    kitty_was_focused = current_focused_os_window_id() > 0
    if cmd:
        final_cmd: list[str] = []
        for x in cmd:
            if source_window and not opts.copy_cmdline:
                if x == '@selection':
                    s = boss.data_for_at(which=x, window=source_window)
                    if s:
                        x = s
                elif x == '@active-kitty-window-id':
                    if active:
                        x = str(active.id)
                elif x == '@input-line-number':
                    if 'input_line_number' in pipe_data:
                        x = str(pipe_data['input_line_number'])
                elif x == '@line-count':
                    if 'lines' in pipe_data:
                        x = str(pipe_data['lines'])
                elif x in ('@cursor-x', '@cursor-y', '@scrolled-by', '@first-line-on-screen', '@last-line-on-screen'):
                    if source_window is not None:
                        screen = source_window.screen
                        if x == '@scrolled-by':
                            x = str(screen.scrolled_by)
                        elif x == '@cursor-x':
                            x = str(screen.cursor.x + 1)
                        elif x == '@cursor-y':
                            x = str(screen.cursor.y + 1)
                        elif x == '@first-line-on-screen':
                            x = str(screen.visual_line(0) or '')
                        elif x == '@last-line-on-screen':
                            x = str(screen.visual_line(screen.lines - 1) or '')
            final_cmd.append(x)
        kw['cmd'] = final_cmd
    if force_window_launch and opts.type not in non_window_launch_types and opts.type not in dock_launch_types and opts.type not in float_launch_types:
        opts.type = 'window'
    if next_to and opts.type in non_window_launch_types:
        next_to = None
    if opts.type in overlay_launch_types:
        if overlay_target is not None and (overlay_tab := tab_containing(overlay_target)) is not None:
            base_for_overlay: Window | None = overlay_target
            target_tab = overlay_tab
        else:
            base_for_overlay = next_to
            if target_tab and (not base_for_overlay or base_for_overlay not in target_tab):
                base_for_overlay = target_tab.active_window
        if base_for_overlay:
            kw['overlay_for'] = base_for_overlay.id
    if opts.type == 'background':
        cmd = kw['cmd']
        if not cmd:
            raise ValueError('The cmd to run must be specified when running a background process')
        if rc_from_window is None:
            # Background processes are not run via Child, which handles
            # programs that are not in PATH, such as via exe_search_path
            cmd = [which(cmd[0]) or cmd[0]] + cmd[1:]
        if (cwd := kw['cwd']) and kw['expand_cwd']:
            # As is done for windows by Child
            cwd = os.path.expandvars(os.path.expanduser(cwd))
        boss.run_background_process(
            cmd,
            cwd=cwd,
            cwd_from=kw['cwd_from'],
            env=env or None,
            stdin=kw['stdin'],
            allow_remote_control=kw['allow_remote_control'],
            remote_control_passwords=kw['remote_control_passwords'],
            notify_on_death=child_death_callback,
        )
    elif opts.type in ('clipboard', 'primary'):
        stdin = kw.get('stdin')
        if stdin is not None:
            if opts.type == 'clipboard':
                set_clipboard_string(stdin)
                boss.handle_clipboard_loss('clipboard')
            else:
                set_primary_selection(stdin)
                boss.handle_clipboard_loss('primary')
        if child_death_callback is not None:
            child_death_callback(0, None)
    else:
        add_to_session = opts.add_to_session or ''
        match add_to_session:
            case '.':
                add_to_session = source_window.effective_session_name if source_window else ''
            case '!':
                add_to_session = ''
            case '':
                if kw['cwd_from'] is not None and source_window:
                    add_to_session = source_window.effective_session_name
        match opts.domain or '':
            case '' | '.' as q:
                # anything using the working directory of a window has to run on the same computer
                if source_child and (q == '.' or kw['cwd_from'] is not None):
                    domain, domain_window = source_child.domain_address, DomainWindow(source_child.domain_group)
                else:
                    domain, domain_window = '', DomainWindow()
            case '!':
                domain, domain_window = '', DomainWindow()
            case _:
                domain, domain_window = address_of_domain(opts.domain or ''), domain_window or DomainWindow()
        kw['hold'] = opts.hold
        dock_owner: WindowGroup | None = None
        if opts.type in dock_launch_types:
            kw['dock'] = dock_spec_from_opts(opts)
        elif opts.type in float_launch_types:
            kw['floating'] = float_spec_from_opts(opts)
        boss.ensure_room_for_child()
        if force_target_tab and target_tab is not None:
            tab = target_tab
        else:
            tab = tab_for_window(boss, opts, target_tab, next_to, add_to_session)
        if opts.type in ('window-dock', 'float-window'):
            owner_window = tab.windows.main_window_for(next_to) if next_to is not None and next_to in tab else None
            owner_window = owner_window or tab.windows.active_main_window
            if owner_window is None or (dock_owner := tab.windows.group_for_window(owner_window)) is None:
                raise ValueError(f'A {opts.type} can only be created in a tab that has a window to attach it to')
        elif opts.type in ('os-window-dock', 'float-os-window'):
            if (tm := tab.tab_manager_ref()) is None:
                raise ValueError(f'An {opts.type} can only be created in a tab that belongs to an OS window')
            # The OS window docks and floats are in the active tab, the tab is None only
            # while the first tab of a session is being created
            tab = tm.active_tab or tab
            tm.host_os_window_docks_in(tab)
            kw['os_window_dock'] = True
        watchers = load_watch_modules(opts.watcher)
        launch_request = LaunchRequest(opts.type, source_window.id if source_window else None, tuple(parse_var(opts.var))) if use_launch_wrapper else None
        token_fd = process_exit_token_pipe(process_exit_token) if process_exit_token else -1
        with Window.set_ignore_focus_changes_for_new_windows(opts.keep_focus):
            try:
                new_window: Window = tab.new_window(
                    env=env or None,
                    watchers=watchers or None,
                    is_clone_launch=is_clone_launch,
                    next_to=next_to,
                    startup_command_via_shell_integration=startup_command_via_shell_integration,
                    restored_scrollback=restored_scrollback,
                    dock_owner=dock_owner,
                    launch_request=launch_request,
                    process_exit_token_fd=token_fd,
                    domain=domain,
                    domain_window=domain_window,
                    **kw,
                )
            finally:
                # the child has its own copy, if it was given one
                if token_fd > -1:
                    os.close(token_fd)
            new_window.created_in_session_name = add_to_session
            if opts.stdin_source != 'none' and source_window:
                new_window.set_text_source(source_window)
            if images is not None:
                # given to the program when it is ready, see Window.handle_overlay_ready()
                new_window.screen.use_pager_images(images)
            if child_death_callback is not None:
                if process_exit_token:
                    watch_for_held_program_exit(new_window, process_exit_token, child_death_callback)
                else:
                    new_window.child.notify_on_exit(child_death_callback)
            if new_window.creation_spec:
                if opts.watcher:
                    new_window.creation_spec = new_window.creation_spec._replace(watchers=tuple(opts.watcher))
                if opts.spacing:
                    new_window.creation_spec = new_window.creation_spec._replace(spacing=tuple(opts.spacing))
                if opts.color:
                    new_window.creation_spec = new_window.creation_spec._replace(colors=tuple(opts.color))
        if spacing:
            patch_window_edges(new_window, spacing)
            tab.relayout()
        if opts.copy_colors and opts.type not in ('overlay', 'overlay-main'):
            new_window.forget_inherited_domain_colors()
        if opts.color:
            apply_colors(new_window, opts.color)
        if opts.keep_focus:
            if active:
                # A new OS window might not be focused yet, as the window
                # manager can focus it after it is created, for instance, on
                # X11, so always switch back to the OS window of the active
                # window, rather than only when it is not focused. When kitty
                # did not have the focus, only restore the active window inside
                # kitty, as focusing an OS window would raise kitty above the
                # application the user is working in, unless the window manager
                # focused the new OS window anyway.
                kitty_was_focused = kitty_was_focused or current_focused_os_window_id() > 0
                boss.set_active_window(
                    active,
                    switch_os_window_if_needed=kitty_was_focused,
                    for_keep_focus=True,
                    force_os_window_switch=kitty_was_focused and new_window.os_window_id != active.os_window_id,
                )
            if not Window.initial_ignore_focus_changes_context_manager_in_operation:
                new_window.ignore_focus_changes = False
        if opts.logo:
            new_window.set_logo(opts.logo, opts.logo_position or '', opts.logo_alpha)
        if opts.type == 'overlay-main':
            new_window.overlay_type = OverlayType.main
        if opts.var:
            vars = tuple(parse_var(opts.var))
            if new_window.creation_spec:
                new_window.creation_spec = new_window.creation_spec._replace(user_vars=vars)
            for key, val in vars:
                new_window.set_user_var(key, val)
        return new_window
    return None


def is_modal_launch(opts: LaunchCLIOptions) -> bool:
    "True if opts create a modal floating window. Invalid float settings are reported when the window is created."
    if opts.type not in float_launch_types:
        return False
    try:
        return parse_float_spec(*opts.float_spec).modal
    except ValueError:
        return False


def launch(
    boss: Boss,
    opts: LaunchCLIOptions,
    args: list[str],
    target_tab: Tab | None = None,
    force_target_tab: bool = False,
    is_clone_launch: str = '',
    rc_from_window: Window | None = None,
    base_env: dict[str, str] | None = None,
    child_death_callback: Callable[[int, Exception | None], None] | None = None,
    startup_command_via_shell_integration: Sequence[str] | str = (),
    restored_scrollback: bytes = b'',
    use_launch_wrapper: bool = True,
    expand_cwd: bool = True,
    *,
    overlay_target: Window | None = None,
    domain_window: DomainWindow | None = None,
) -> Window | None:
    if opts.keep_focus and is_modal_launch(opts):
        # A modal window always takes the focus, it keeps it until it is closed
        opts = copy(opts)
        opts.keep_focus = False
    active = boss.active_window
    if opts.keep_focus and active:
        orig, active.ignore_focus_changes = active.ignore_focus_changes, True
    try:
        return _launch(
            boss,
            opts,
            args,
            target_tab,
            force_target_tab,
            is_clone_launch,
            rc_from_window,
            base_env,
            child_death_callback,
            startup_command_via_shell_integration,
            restored_scrollback,
            use_launch_wrapper,
            expand_cwd,
            overlay_target=overlay_target,
            domain_window=domain_window,
        )
    finally:
        if opts.keep_focus and active:
            active.ignore_focus_changes = orig


@run_once
def clone_safe_opts() -> frozenset[str]:
    return frozenset(
        (
            'window_title',
            'tab_title',
            'type',
            'keep_focus',
            'cwd',
            'var',
            'hold',
            'location',
            'os_window_class',
            'os_window_name',
            'os_window_title',
            'os_window_state',
            'os_window_position',
            'logo',
            'logo_position',
            'logo_alpha',
            'spacing',
            'next_to',
            'hold_after_ssh',
        )
    )


def parse_opts_for_clone(args: list[str], allow_env: bool = False) -> tuple[LaunchCLIOptions, list[str]]:
    unsafe, unsafe_args = parse_launch_args(args)
    default_opts, default_args = parse_launch_args()
    # only copy safe options, those that dont lead to local code exec
    for x in clone_safe_opts():
        setattr(default_opts, x, getattr(unsafe, x))
    if allow_env:
        # Env is not safe in general because some programs may execute code
        # based on the value of env vars, such as VIMINIT for vim.
        default_opts.env = unsafe.env
    # color specs that dont have = will be parsed as a conf file. That is unsafe because of geninclude.
    default_opts.color = [x for x in unsafe.color if '=' in x]
    return default_opts, unsafe_args


def parse_null_env(text: str) -> dict[str, str]:
    ans = {}
    for line in text.split('\0'):
        if line:
            try:
                k, v = line.split('=', 1)
            except ValueError:
                continue
            ans[k] = v
    return ans


def parse_message(msg: str, simple: Container[str]) -> Iterator[tuple[str, str]]:
    from base64 import standard_b64decode

    for x in msg.split(','):
        try:
            k, v = x.split('=', 1)
        except ValueError:
            continue
        if k not in simple:
            v = standard_b64decode(v).decode('utf-8', 'replace')
        yield k, v


AbortSignal = Literal['closed', 'replaced', 'disconnected', 'interrupt', '']


class EditRequest(NamedTuple):
    args: list[str]
    cwd: str
    file_inode: tuple[int, int]
    file_size: int
    file_data: bytes
    version: int


def parse_edit_message(msg: str) -> EditRequest:
    # Only keys that are part of the edit protocol are recognized, all others
    # are ignored. In particular, values from the message must never be used to
    # set attributes on the EditCmd object directly, as that would allow any
    # program that can write to the terminal to overwrite internal state, such
    # as the temporary directory that is deleted once editing is finished.
    args: list[str] = []
    cwd = ''
    file_inode = -1, -1
    file_size = -1
    file_data = b''
    version = 0
    simple = 'file_inode', 'file_data', 'version'
    for k, v in parse_message(msg, simple):
        if k == 'file_inode':
            parts = v.split(':')
            if len(parts) > 2:
                with suppress(ValueError):
                    dev, inode, sz = int(parts[0]), int(parts[1]), int(parts[2])
                    file_inode, file_size = (dev, inode), sz
        elif k == 'a':
            args.append(v)
        elif k == 'file_data':
            import base64

            file_data = base64.standard_b64decode(v)
        elif k == 'version':
            version = int(v)
        elif k == 'cwd':
            cwd = v
    return EditRequest(args, cwd, file_inode, file_size, file_data, version)


class EditCmd:
    # Using __slots__ means an attribute that is not listed here cannot be
    # created on this object, not even accidentally, which keeps internal state
    # such as tdir safe from data received over the edit protocol.
    __slots__ = (
        'abort_signaled',
        'args',
        'child_is_remote',
        'cwd',
        'editor_exit_code',
        'editor_window_id',
        'file_data',
        'file_inode',
        'file_localpath',
        'file_name',
        'file_size',
        'file_spec',
        'is_local_file',
        'last_mod_time',
        'line_number',
        'opts',
        'source_window_id',
        'tdir',
        'token',
        'version',
    )
    abort_signaled: AbortSignal
    opts: LaunchCLIOptions

    def __init__(self, msg: str, child_is_remote: bool) -> None:
        # set up the internal state that __del__ needs first, so that it works
        # even if parsing the message below fails
        self.child_is_remote = child_is_remote
        self.tdir = ''
        # needed to abort the edit
        self.token = -1
        self.abort_signaled = ''
        self.file_name = self.file_localpath = ''
        self.source_window_id = self.editor_window_id = -1
        self.editor_exit_code: int | None = None
        req = parse_edit_message(msg)
        self.args = req.args
        self.cwd = req.cwd
        self.file_inode = req.file_inode
        self.file_size = req.file_size
        self.file_data = req.file_data
        self.version = req.version
        if self.version > 0:
            raise ValueError(f'Unsupported version received in edit protocol: {self.version}')
        self.opts, extra_args = parse_opts_for_clone(['--type=overlay'] + self.args)
        self.file_spec = extra_args.pop()
        self.line_number = 0
        import re

        pat = re.compile(r'\+(-?\d+)')
        for x in extra_args:
            m = pat.match(x)
            if m is not None:
                self.line_number = int(m.group(1))
        self.file_name = os.path.basename(self.file_spec)
        self.file_localpath = os.path.normpath(os.path.join(self.cwd, self.file_spec))
        self.is_local_file = False
        with suppress(OSError):
            st = os.stat(self.file_localpath)
            self.is_local_file = (st.st_dev, st.st_ino) == self.file_inode and os.access(self.file_localpath, os.W_OK | os.R_OK)
        if not self.is_local_file:
            import tempfile

            self.tdir = tempfile.mkdtemp()
            self.file_localpath = os.path.join(self.tdir, self.file_name)
            with open(self.file_localpath, 'wb') as f:
                f.write(self.file_data)
        self.file_data = b''
        self.last_mod_time = self.file_mod_time
        if not self.opts.cwd:
            self.opts.cwd = os.path.dirname(self.file_localpath)

    def __del__(self) -> None:
        # tdir is only ever set to a directory created by us in __init__, never
        # to a value coming from the edit protocol message.
        if self.tdir:
            if not self.abort_signaled == 'disconnected':
                with suppress(OSError):
                    shutil.rmtree(self.tdir)
            self.tdir = ''

    def read_data(self) -> bytes:
        with open(self.file_localpath, 'rb') as f:
            return f.read()

    @property
    def file_mod_time(self) -> int:
        return os.stat(self.file_localpath).st_mtime_ns

    def schedule_check(self) -> None:
        if not self.abort_signaled:
            add_timer(self.check_status, 1.0, False)

    def on_edit_window_close(self, window: Window) -> None:
        self.check_status()
        if self.editor_exit_code is None:
            # The PID death callback fires in the same main-loop tick as the
            # window-close callback (report_reaped_pids runs after parse_input).
            # Schedule a short-interval fallback timer in case the PID was not
            # registered in time (e.g., editor crashed before monitor_pid ran).
            add_timer(self._fallback_done, 0.1, False)

    def _fallback_done(self, timer_id: int | None = None) -> None:
        if self.editor_exit_code is None:
            self.editor_exit_code = 0
        self.check_status()

    def check_status(self, timer_id: int | None = None) -> None:
        if self.abort_signaled:
            return
        boss = get_boss()
        source_window = boss.window_id_map.get(self.source_window_id)
        if source_window is not None and not self.is_local_file:
            mtime = self.file_mod_time
            if mtime != self.last_mod_time:
                if not self.send_data(source_window, 'UPDATE', self.read_data()):
                    self.schedule_check()  # try again
                    return
                self.last_mod_time = mtime
        editor_window = boss.window_id_map.get(self.editor_window_id)
        if editor_window is None:
            if self.editor_exit_code is None:
                # Wait for the PID death callback to provide the editor's exit code.
                # It will call check_status() again once the exit code is known.
                return
            edits_in_flight.pop(self.source_window_id, None)
            if source_window is not None:
                self.send_data(source_window, 'DONE', str(self.editor_exit_code).encode())
            self.abort_signaled = self.abort_signaled or 'closed'
        else:
            self.schedule_check()

    def send_data(self, window: Window, data_type: str, data: bytes = b'') -> bool:
        if not self.is_local_file and self.child_is_remote and not window.child_is_remote:
            self.abort_signaled = 'disconnected'
            get_boss().show_error(
                'edit-in-kitty', f'Failed to sync file due to the SSH connection dropping. Your local changes can still be found at {self.file_localpath}'
            )
            return True
        return write_edit2_data(window, data_type, data)


@run_once
def excluded_env_vars() -> frozenset[str]:
    return frozenset(
        {
            'HOME',
            'LOGNAME',
            'USER',
            'PWD',
            # some people export these. We want the shell rc files to recreate them
            'PS0',
            'PS1',
            'PS2',
            'PS3',
            'PS4',
            'RPS1',
            'PROMPT_COMMAND',
            'SHLVL',
            # only valid for the window it was created for
            PROCESS_EXIT_TOKEN_FD_ENV_VAR,
            # conda state env vars
            'CONDA_SHLVL',
            'CONDA_PREFIX',
            'CONDA_PROMPT_MODIFIER',
            'CONDA_EXE',
            'CONDA_PYTHON_EXE',
            '_CE_CONDA',
            '_CE_M',
            # skip SSH environment variables
            'SSH_CLIENT',
            'SSH_CONNECTION',
            'SSH_ORIGINAL_COMMAND',
            'SSH_TTY',
            'SSH2_TTY',
            'SSH_TUNNEL',
            'SSH_USER_AUTH',
            'SSH_AUTH_SOCK',
            # Dont clone KITTY_WINDOW_ID
            'KITTY_WINDOW_ID',
            # Bash variables from "bind -x" and "complete -C" (needed not to confuse bash-preexec)
            'READLINE_ARGUMENT',
            'READLINE_LINE',
            'READLINE_MARK',
            'READLINE_POINT',
            'COMP_LINE',
            'COMP_POINT',
            'COMP_TYPE',
            # GPG gpg-agent
            'GPG_TTY',
            # Session variables of XDG
            'XDG_SESSION_CLASS',
            'XDG_SESSION_ID',
            'XDG_SESSION_TYPE',
            # Session variables of GNU Screen
            'STY',
            'WINDOW',
            # Session variables of interactive shell plugins
            'ATUIN_SESSION',
            'ATUIN_HISTORY_ID',
            'BLE_SESSION_ID',
            '_ble_util_fdlist_cloexec',
            '_ble_util_fdvars_export',
            '_GITSTATUS_CLIENT_PID',
            '_GITSTATUS_REQ_FD',
            '_GITSTATUS_RESP_FD',
            'GITSTATUS_DAEMON_PID',
            'MCFLY_SESSION_ID',
            'STARSHIP_SESSION_KEY',
        }
    )


def is_excluded_env_var(x: str) -> bool:
    # conda state env vars for multi-level virtual environments CONDA_PREFIX_*
    return x in excluded_env_vars() or x.startswith('CONDA_PREFIX_')


class CloneCmd:
    def __init__(self, msg: str) -> None:
        self.args: list[str] = []
        self.env: dict[str, str] | None = None
        self.cwd = ''
        self.shell = ''
        self.envfmt = 'default'
        self.pid = -1
        self.bash_version = ''
        self.history = ''
        self.parse_message(msg)
        self.opts = parse_opts_for_clone(self.args, allow_env=True)[0]

    def parse_message(self, msg: str) -> None:
        simple = 'pid', 'envfmt', 'shell', 'bash_version'
        for k, v in parse_message(msg, simple):
            if k in simple:
                if k == 'pid':
                    self.pid = int(v)
                else:
                    setattr(self, k, v)
            elif k == 'a':
                self.args.append(v)
            elif k == 'env':
                if self.envfmt == 'bash':
                    from .bash import parse_bash_env

                    env = parse_bash_env(v, self.bash_version)
                else:
                    env = parse_null_env(v)
                self.env = {k: v for k, v in env.items() if not is_excluded_env_var(k)}
            elif k == 'cwd':
                self.cwd = v
            elif k == 'history':
                self.history = v


edits_in_flight: dict[int, EditCmd] = {}


# The terminal replies of the edit2 protocol, see tools/cmd/edit_in_kitty. Any
# output can contain its requests, and what is sent in reply is read by whatever
# is running in the window, so replies must not contain newlines or carriage
# returns, which would submit what has been typed at a shell prompt. A shell
# reads the start of a DCS as a key binding, which can for example replace the
# line with one from history, but without a newline nothing is run.


# A token that has not been used for this long is replaced, so that one learnt by
# a program in the past cannot be used by output printed later
EDIT2_TOKEN_IDLE_TIMEOUT = 60.0


def write_edit2_data(window: Window, data_type: str, data: bytes = b'') -> bool:
    import base64

    payload = base64.standard_b64encode(data).decode('ascii')
    msg = f'\x1bP@kitty-edit2|{data_type};{payload}\x1b\\'
    if data_type == 'UPDATE':  # the whole file
        return window.write_reply_to_child(msg)
    window.write_to_child(msg)
    return True


class EditHandshake:
    """
    Receive a request of the edit2 protocol. The program is sent a random token
    which it has to send back with the request. Output that merely contains
    escape codes cannot read the token, so it gets nothing else written to the
    window and cannot open an editor.
    """

    def __init__(self) -> None:
        self.token: int | None = None
        self.chunks: list[str] = []
        self.size = 0
        self.last_used_at = 0.0

    def reset(self) -> None:
        self.token = None
        self.chunks = []
        self.size = 0

    def handle(self, msg: str, window: Window) -> None:
        action, _, rest = msg.partition(':')
        now = monotonic()
        expired = now - self.last_used_at > EDIT2_TOKEN_IDLE_TIMEOUT
        if action == 'hello':
            import secrets

            # A pending token is kept, so that a hello printed by something else
            # does not stop the program that is sending its request
            if self.token is None or expired:
                self.reset()
                self.token = secrets.randbits(63)
            self.last_used_at = now
            write_edit2_data(window, 'TOKEN', str(self.token).encode())
            return
        token_text, _, payload = rest.partition(':')
        try:
            token = int(token_text)
        except ValueError:
            return
        if action == 'abort':
            q = edits_in_flight.get(window.id)
            if q is not None and q.token == token:
                q.abort_signaled = 'interrupt'
                del edits_in_flight[window.id]
        if token != self.token or expired:
            return
        self.last_used_at = now
        if action == 'data':
            num, _, chunk = payload.partition(':')
            if num == '0':
                # the start of a request, discard any abandoned one
                self.chunks, self.size = [], 0
            elif num != str(len(self.chunks)):
                self.fail(window, 'with missing or repeated data')
                return
            self.chunks.append(chunk)
            self.size += len(chunk)
            max_size = get_options().clipboard_max_size * 1024 * 1024
            if max_size > 0 and self.size > max_size:
                self.fail(window, 'that is larger than clipboard_max_size')
            return
        data = ''.join(self.chunks)
        self.reset()
        if action == 'end':
            remote_edit(data, window, token)

    def fail(self, window: Window, why: str) -> None:
        log_error(f'edit-in-kitty: ignoring a request {why}')
        self.reset()
        write_edit2_data(window, 'DONE', b'1')


def remote_edit(msg: str, window: Window, token: int) -> None:
    try:
        start_remote_edit(msg, window, token)
    except Exception as e:
        log_error(f'edit-in-kitty: failed to start the editor: {e}')
        # The program that asked for the edit waits until it gets a reply
        write_edit2_data(window, 'DONE', b'1')
        get_boss().show_error('edit-in-kitty', f'Failed to start the editor: {e}', window=window)


def start_remote_edit(msg: str, window: Window, token: int) -> None:
    c = EditCmd(msg, window.child_is_remote)
    c.token = token
    cmdline = get_editor(path_to_edit=c.file_localpath, line_number=c.line_number)
    c.opts.source_window = c.opts.next_to = f'id:{window.id}'
    if c.opts.type in non_window_launch_types:
        c.opts.type = 'overlay'  # the editor needs a window
    if remote_domain_for_launch(c.opts, window.child):
        c.opts.domain = '!'
    # The editor edits a temporary file kitty creates locally, so it must not
    # be run via the user's launch wrapper, which might run it in a container
    w = launch(get_boss(), c.opts, cmdline, use_launch_wrapper=False)
    if w is not None:
        c.source_window_id = window.id
        c.editor_window_id = w.id
        q = edits_in_flight.pop(window.id, None)
        if q is not None:
            q.abort_signaled = 'replaced'
        edits_in_flight[window.id] = c
        w.actions_on_close.append(c.on_edit_window_close)

        def on_editor_death(wait_status: int, err: Exception | None) -> None:
            c.editor_exit_code = os.waitstatus_to_exitcode(wait_status) if err is None else 1
            c.check_status()

        try:
            w.child.notify_on_exit(on_editor_death)
        except RuntimeError as err:
            # For example, because the PID monitoring table is full. The fallback
            # timer in on_edit_window_close will set editor_exit_code to 0.
            log_error(f'edit-in-kitty: the exit code of the editor will not be tracked: {err}')
        c.schedule_check()


def clone_and_launch(msg: str, window: Window) -> None:
    from .shell_integration import serialize_env

    c = CloneCmd(msg)
    if c.cwd and not c.opts.cwd:
        c.opts.cwd = c.cwd
    c.opts.copy_colors = True
    c.opts.copy_env = False
    c.opts.domain = c.opts.domain or '.'
    if c.opts.type in non_window_launch_types:
        c.opts.type = 'window'
    env_to_serialize = c.env or {}
    if env_to_serialize.get('PATH') and env_to_serialize.get('VIRTUAL_ENV'):
        # only pass VIRTUAL_ENV if it is currently active
        if f'{env_to_serialize["VIRTUAL_ENV"]}/bin' not in env_to_serialize['PATH'].split(os.pathsep):
            del env_to_serialize['VIRTUAL_ENV']
    env_to_serialize['KITTY_CLONE_SOURCE_STRATEGIES'] = ',' + ','.join(get_options().clone_source_strategies) + ','
    is_clone_launch = serialize_env(c.shell, env_to_serialize)
    ssh_kitten_cmdline = window.ssh_kitten_cmdline()
    if ssh_kitten_cmdline:
        from kittens.ssh.utils import patch_cmdline, set_cwd_in_cmdline, set_env_in_cmdline

        cmdline = ssh_kitten_cmdline
        if c.opts.cwd:
            set_cwd_in_cmdline(c.opts.cwd, cmdline)
            c.opts.cwd = None
        if c.env:
            set_env_in_cmdline(
                {
                    'KITTY_IS_CLONE_LAUNCH': is_clone_launch,
                },
                cmdline,
            )
            c.env = None
        if c.opts.env:
            for entry in reversed(c.opts.env):
                patch_cmdline('env', entry, cmdline)
            c.opts.env = []
    else:
        try:
            cmdline = window.child.cmdline_of_pid(c.pid)
        except Exception:
            cmdline = []
        if not cmdline:
            cmdline = list(window.child.argv)
        if cmdline and cmdline[0].startswith('-'):  # on macOS, run via run-shell kitten
            if window.child.is_default_shell:
                cmdline = window.child.unmodified_argv
            else:
                cmdline[0] = cmdline[0][1:]
                cmdline[0] = which(cmdline[0]) or cmdline[0]
        if cmdline and cmdline[0] == window.child.final_argv0:
            cmdline[0] = window.child.final_exe
        if cmdline and cmdline == [window.child.final_exe] + window.child.argv[1:]:
            cmdline = window.child.unmodified_argv
    c.opts.source_window = f'id:{window.id}'
    c.opts.next_to = c.opts.next_to or c.opts.source_window
    launch(get_boss(), c.opts, cmdline, is_clone_launch=is_clone_launch)
