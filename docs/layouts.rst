Arrange windows
-------------------

kitty has the ability to define its own windows that can be tiled next to each
other in arbitrary arrangements, based on *Layouts*, see below for examples:


.. figure:: screenshots/screenshot.png
    :alt: Screenshot, showing three programs in the 'Tall' layout
    :align: center
    :width: 100%

    Screenshot, showing :program:`vim`, :program:`tig` and :program:`git`
    running in |kitty| with the *Tall* layout


.. figure:: screenshots/splits.png
    :alt: Screenshot, showing windows in the 'Splits' layout
    :align: center
    :width: 100%

    Screenshot, showing windows with arbitrary arrangement in the *Splits*
    layout


There are many different layouts available. They are all enabled by default, you
can switch layouts using :ac:`next_layout` (:sc:`next_layout` by default). To
control which layouts are available use :opt:`enabled_layouts`, the first listed
layout becomes the default. Individual layouts and how to use them are described
below.


The Stack Layout
------------------

This is the simplest layout. It displays a single window using all available
space, other windows are hidden behind it. This layout has no options::

    enabled_layouts stack


The Tall Layout
------------------

Displays one (or optionally more) full-height windows on the left half of the
screen. Remaining windows are tiled vertically on the right half of the screen.
There are options to control how the screen is split horizontally ``bias``
(an integer between ``10`` and ``90``) and options to control how many
full-height windows there are ``full_size`` (a positive integer). The
``mirrored`` option when set to ``true`` will cause the full-height windows to
be on the right side of the screen instead of the left. The syntax
for the options is::

    enabled_layouts tall:bias=50;full_size=1;mirrored=false

    ┌──────────────┬───────────────┐
    │              │               │
    │              │               │
    │              │               │
    │              ├───────────────┤
    │              │               │
    │              │               │
    │              │               │
    │              ├───────────────┤
    │              │               │
    │              │               │
    │              │               │
    └──────────────┴───────────────┘

In addition, you can map keys to increase or decrease the number of full-height
windows, or toggle the mirrored setting, for example::

   map ctrl+[ layout_action decrease_num_full_size_windows
   map ctrl+] layout_action increase_num_full_size_windows
   map ctrl+/ layout_action mirror toggle
   map ctrl+y layout_action mirror true
   map ctrl+n layout_action mirror false

You can also map a key to change the bias by providing a list of percentages
and it will rotate through the list as you press the key. If you only provide
one number it'll toggle between that percentage and 50, for example::

   map ctrl+. layout_action bias 50 62 70
   map ctrl+, layout_action bias 62

The Fat Layout
----------------

Displays one (or optionally more) full-width windows on the top half of the
screen. Remaining windows are tiled horizontally on the bottom half of the
screen. There are options to control how the screen is split vertically ``bias``
(an integer between ``10`` and ``90``) and options to control how many
full-width windows there are ``full_size`` (a positive integer). The
``mirrored`` option when set to ``true`` will cause the full-width windows to be
on the bottom of the screen instead of the top. The syntax for the options is::

    enabled_layouts fat:bias=50;full_size=1;mirrored=false

    ┌──────────────────────────────┐
    │                              │
    │                              │
    │                              │
    │                              │
    ├─────────┬──────────┬─────────┤
    │         │          │         │
    │         │          │         │
    │         │          │         │
    │         │          │         │
    │         │          │         │
    └─────────┴──────────┴─────────┘


This layout also supports the same layout actions as the *Tall* layout, shown above.


The Grid Layout
--------------------

Display windows in a balanced grid with all windows the same size except the
last column if there are not enough windows to fill the grid. This layout has no
options::

    enabled_layouts grid

    ┌─────────┬──────────┬─────────┐
    │         │          │         │
    │         │          │         │
    │         │          │         │
    │         │          │         │
    ├─────────┼──────────┼─────────┤
    │         │          │         │
    │         │          │         │
    │         │          │         │
    │         │          │         │
    └─────────┴──────────┴─────────┘


.. _splits_layout:

The Splits Layout
--------------------

This is the most flexible layout. You can create any arrangement of windows
by splitting existing windows repeatedly. To best use this layout you should
define a few extra key bindings in :file:`kitty.conf`::

    # Create a new window splitting the space used by the existing one so that
    # the two windows are placed one above the other
    map f5 launch --location=hsplit

    # Create a new window splitting the space used by the existing one so that
    # the two windows are placed side by side
    map f6 launch --location=vsplit

    # Create a new window splitting the space used by the existing one so that
    # the two windows are placed side by side if the existing window is wide or
    # one above the other if the existing window is tall.
    map f4 launch --location=split

    # Rotate the current split, changing its split axis from vertical to
    # horizontal or vice versa
    map f7 layout_action rotate

    # Move the active window in the indicated direction
    map shift+up move_window up
    map shift+left move_window left
    map shift+right move_window right
    map shift+down move_window down

    # Move the active window to the indicated screen edge
    map ctrl+shift+up layout_action move_to_screen_edge top
    map ctrl+shift+left layout_action move_to_screen_edge left
    map ctrl+shift+right layout_action move_to_screen_edge right
    map ctrl+shift+down layout_action move_to_screen_edge bottom

    # Switch focus to the neighboring window in the indicated direction
    map ctrl+left neighboring_window left
    map ctrl+right neighboring_window right
    map ctrl+up neighboring_window up
    map ctrl+down neighboring_window down

    # Set the bias of the split containing the currently focused window. The
    # currently focused window will take up the specified percent of its parent
    # window's size.
    map ctrl+. layout_action bias 80

    # Maximize the active window along the horizontal axis (fill full width),
    # keeping other windows visible in their vertical positions. Press again to
    # restore the original layout.
    map ctrl+alt+right layout_action maximize horizontal

    # Maximize the active window along the vertical axis (fill full height),
    # keeping other windows visible in their horizontal positions. Press again
    # to restore the original layout.
    map ctrl+alt+up layout_action maximize vertical

    # Equalize all splits so that windows share available space proportionally.
    map ctrl+shift+e layout_action equalize


Windows can be resized using :ref:`window_resizing`. You can swap the windows
in a split using the ``rotate`` action with an argument of ``180`` and rotate
and swap with an argument of ``270``. The ``maximize`` action expands the active
window to fill the maximum available space along a single axis while keeping
the rest of the layout intact. Use ``maximize horizontal`` to fill the full
width and ``maximize vertical`` to fill the full height. Calling it again
restores the original split sizes. The ``equalize`` action redistributes space
so that all windows along each split axis receive an equal share.

This layout takes three options. ``equalize_on_window_close`` automatically equalizes
split sizes whenever a window is closed, keeping remaining windows balanced
without needing an explicit keybinding::

    enabled_layouts splits:equalize_on_window_close=true

``proportional`` preserves the relative sizes of siblings along the same split
axis when adding, removing or repositioning windows. A new window receives the
same weight as the window being split, and the siblings are scaled to fit.
For example, splitting either of two equally sized side-by-side windows makes
three equally sized windows. Manually adjusted proportions are preserved when
windows are closed. Splits along the other axis keep their relative sizes::

    enabled_layouts splits:proportional=true

This option is disabled by default. An explicit :option:`launch --bias` overrides
proportional sizing for that new window. If ``equalize_on_window_close`` is also
enabled, closing a window equalizes the layout instead of preserving its weights.
The option is saved as part of a :doc:`session <sessions>`.

Dragging a divider resizes only the two adjacent regions along its axis. Other
dividers in the same row or column stay in place, including after repositioning
windows. Nested dividers follow the mouse in character-cell steps relative to
their own region, and stop when an adjacent region reaches its minimum size.

``split_axis`` controls whether new windows
are placed into vertical or horizontal splits when a :option:`--location
<launch --location>` is not specified. A value of ``horizontal`` (same as
``--location=vsplit``) means when a new split is created the two windows will
be placed side by side and a value of ``vertical`` (same as
``--location=hsplit``) means the two windows will be placed one on top of the
other. A value of ``auto`` means the axis of the split is chosen automatically
(same as ``--location=split``). By default::

    enabled_layouts splits:split_axis=horizontal

    ┌──────────────┬───────────────┐
    │              │               │
    │              │               │
    │              │               │
    │              ├───────┬───────┤
    │              │       │       │
    │              │       │       │
    │              │       │       │
    │              ├───────┴───────┤
    │              │               │
    │              │               │
    │              │               │
    └──────────────┴───────────────┘

.. versionadded:: 0.17.0
    The Splits layout


The Horizontal Layout
------------------------

All windows are shown side by side. This layout has no options::

    enabled_layouts horizontal

    ┌─────────┬──────────┬─────────┐
    │         │          │         │
    │         │          │         │
    │         │          │         │
    │         │          │         │
    │         │          │         │
    │         │          │         │
    │         │          │         │
    │         │          │         │
    │         │          │         │
    └─────────┴──────────┴─────────┘


The Vertical Layout
-----------------------

All windows are shown one below the other. This layout has no options::

    enabled_layouts vertical

    ┌──────────────────────────────┐
    │                              │
    │                              │
    │                              │
    ├──────────────────────────────┤
    │                              │
    │                              │
    │                              │
    ├──────────────────────────────┤
    │                              │
    │                              │
    │                              │
    └──────────────────────────────┘


.. _docks:

Docked windows
------------------

.. versionadded:: 0.50.0

A kitty window can be *docked* to an edge of another kitty window, of the tab
or of the OS window. Docked windows are placed outside the layout, which arranges
the other windows in the space that remains. They are useful for things like
status bars, file trees or a shell kept next to an editor. Create them with the
:doc:`launch <launch>` action, for example::

    # A one line status bar at the bottom of the tab that never gets keyboard focus
    map f1 launch --type=tab-dock --dock-spec "edge=bottom size=1 focusable=no" my-status-bar
    # A file tree using a quarter of the width of the active window, at its left
    map f2 launch --type=window-dock --dock-spec "edge=left size=25%" yazi
    # A list of projects at the left of every tab in the OS window
    map f3 launch --type=os-window-dock --dock-spec "edge=left size=30" my-project-list

The placement of a dock is controlled by the settings in :option:`launch
--dock-spec`. The :code:`--dock-edge`, :code:`--dock-size` and
:code:`--dock-skip-focus` options of earlier versions are deprecated, but
still work. The :code:`size` of a dock is a number of rows (for docks at the top or bottom edge) or
columns (for docks at the left or right edge), or with a :code:`%` suffix, a
percentage of the window, tab or OS window being docked to. When there are several docks
at an edge, later docks are placed inside earlier ones. When there is not
enough space for all the docks, the docks created last are made smaller first.

Docks can be resized in whole cells by dragging their inner border with the
mouse, or with the :ac:`resize_window` action and :ref:`kitten @ resize-window
<at-resize-window>`, where wider or taller always means bigger, whatever the
edge of the dock. Only the size along the axis of the dock can be changed. A
size that was a percentage stays a percentage. The new size is used from then
on, including in :ref:`kitten @ ls <at-ls>` and in saved sessions. Resetting
window sizes does not change the size of docks, as they are not part of the
layout.

A tab that has docks, including the docks of its OS window, never counts as
showing a single window, so :opt:`single_window_margin_width` and
:opt:`single_window_padding_width` do not apply to it. This keeps the docks the
same size as windows are opened and closed and tabs are switched, and keeps them
aligned with the other windows.

A :code:`window-dock` belongs to the window it is docked to. It is shown
whenever that window is shown, moves with it when it is moved to another tab
and is closed when it is closed. A :code:`tab-dock` is closed when the last
window in the tab that is not docked or floating is closed.

An :code:`os-window-dock` is shown in every tab of its OS window, below the tab
bar, at the same position and size, outside the docks of the tab. It is a
single window running a single program, which stays in place when switching
tabs, and is closed when the OS window is closed. It is not closed when a tab
is closed, and does not keep a tab open. It is listed as part of the active
tab, for example in the output of :ref:`kitten @ ls <at-ls>`, where the
:code:`dock` entry of its group in :code:`groups` has a :code:`scope` of
:code:`os-window`. The :code:`scope` of the other docks is :code:`window` or
:code:`tab`. The :code:`spec` of the :code:`dock` entry holds its settings
in the syntax of :option:`launch --dock-spec`.

Docks can be focused like other windows, by clicking on them, with
:ac:`neighboring_window` or :ac:`nth_window` with a negative number, unless they
were created with :code:`focusable=no` in :option:`launch --dock-spec`. Docks are not part of the
layout, so they are not affected by actions such as :ac:`move_window`,
:ac:`next_window` or :ac:`layout_action`. Docks are saved in :doc:`sessions
<sessions>`.


.. _floats:

Floating windows
------------------

.. versionadded:: 1.0.0

A kitty window can *float* over another kitty window, over the tab or over the
OS window. Floating windows are placed outside the layout, on top of the other
windows, which are not moved or resized to make room for them. They are useful
for things like pop-up shells, pickers or scratch pads. Create them with the
:doc:`launch <launch>` action, for example::

    # A shell floating in the middle of the tab, using half its width and height
    map f1 launch --type=float-tab
    # A file picker floating at the top right of the active window
    map f2 launch --type=float-window --float-spec "anchor=top-right size=40x50%" yazi
    # A scratch pad with a title bar, shown in every tab of the OS window
    map f3 launch --type=float-os-window --float-spec "size=80%x80% title-bar=yes"

The placement and appearance of a floating window is controlled by the
settings in :option:`launch --float-spec`. Its :code:`size` is of the form
:code:`WIDTHxHEIGHT`, where each of the width and height is a number of cells
or, with a :code:`%` suffix, a percentage of the window, tab or OS window being
floated over. It is placed using its :code:`anchor`, such as :code:`center` or
:code:`top-left`, and then moved by the number of cells, possibly
fractional, given by its :code:`offset`. Floating windows are always kept inside the area they float
over, being moved and made smaller as needed when the area shrinks.

Floating windows with the same size and placement hide each other, so that
only the topmost one is visible. With :code:`cascade=yes` in :option:`launch
--float-spec`, a floating window that would be placed exactly over another one
is instead moved diagonally away from it, in steps of two cells across and one
cell down, or some other step, for example, :code:`cascade=4,1.5`. The steps
are added to its :code:`offset`. For example, to create a new cascaded shell
each time F1 is pressed::

    map f1 launch --type=float-tab --float-spec "size=60%x60% cascade=yes"

A :code:`float-window` belongs to the window it floats over. It is placed
within the area of that window, including the area of the windows docked to
it, see :ref:`docks`. It is shown whenever that window is shown, moves with it when it is moved to another tab
and is closed when it is closed. A :code:`float-tab` is closed when the last
window in the tab that is not docked or floating is closed, see below for how
to keep it. A :code:`float-os-window` is shown in every tab of its OS window, at the same
position and size, and is closed when the OS window is closed, like an
:code:`os-window-dock`. Floating windows are drawn on top of all other
windows, the ones floating over a window first, then the ones floating over the
tab and then the ones floating over the OS window, each in the order they were
created, later ones on top.

Floating windows always have a full border, regardless of
:opt:`draw_minimal_borders` and :opt:`draw_window_borders_for_single_window`.
By default, it uses :opt:`window_border_width`, :opt:`window_border_radius`
and the border colors, but each floating window can have its own border
style, width, corner radius and colors, as well as a drop shadow, using the
:code:`border-*` and :code:`shadow*` settings of :option:`launch
--float-spec`, for example::

    launch --type=float-tab --float-spec "border-style=dashed border-width=3px border-radius=10px border-active-color=#ffaa00 shadow=16px shadow-offset=4,6"

Borders are always opaque. Their margin is left transparent, so that the
windows below show through, and the mouse acts on the windows below there. The :code:`opacity`
setting of :option:`launch --float-spec` controls the opacity of their
background, which is blended with the windows below, even when
:opt:`background_opacity` is one. They are drawn with their own background,
so the :opt:`background_image` does not show through them.

Floating windows can be focused like other windows, by clicking on them, with
:ac:`nth_window` with a negative number or with :ac:`toggle_float_focus`, which
switches the focus between the floating windows and the other windows, unless
they were created with :code:`focusable=no` in :option:`launch --float-spec`.
:ac:`next_float` and :ac:`previous_float` cycle the focus through the visible
floating windows in the order they were added to the tab, which makes it easy
to reach floating windows that are covered by others, for example::

    map kitty_mod+f9 next_float
    map kitty_mod+shift+f9 previous_float

Focusing a floating window, or grabbing it with the mouse, raises it above the
other floating windows floating over the same thing. As with other windows,
the title of the focused floating window becomes the title of its tab and OS
window, except for modal windows and windows floating over or docked to the
OS window, which leave the title of the tab unchanged. New windows created
with, for example, :ac:`new_window_with_cwd` or :option:`launch --copy-env`,
take their working directory, environment, etc. from the focused floating
window, except when it is a modal window, which asks something about the
window below it, so they are taken from that window instead, as for overlay
windows.

Floating windows can be moved by dragging their title bar, see
:code:`title-bar` in :option:`launch --float-spec`, and resized by dragging
their border, with the mouse. Floating windows without a border can be resized
by dragging their outer edges. The :ac:`move_window` action with a direction,
such as :code:`move_window left`, moves the active floating window by a cell.
The :ac:`resize_window` action and :ref:`kitten @ resize-window
<at-resize-window>` change its size in whole cells, keeping its anchor and
offset. Moving or resizing a floating window with the mouse or with
:ac:`move_window` makes its placement absolute, relative to the top left
corner of the area it floats over, with its size in cells. Moving it with the
mouse places it exactly where it is dropped, so its offset can be a fractional
number of cells.

Floating windows can be hidden and shown again with the
:ac:`toggle_floating_window` action, the programs running in hidden floating
windows keep running. They can be created hidden with :code:`hidden=yes` in
:option:`launch --float-spec`. Together, these are useful for scratch pads, for
example, to create a scratch pad the first time F12 is pressed and then show or
hide it with F12::

    map f12 combine | launch --type=float-os-window --float-spec "size=80%x80% hidden=yes" --var scratch --focus-existing=var:scratch --keep-focus | toggle_floating_window var:scratch

Here, :option:`launch --focus-existing` creates the scratch pad, hidden, only
if it does not already exist, and then :ac:`toggle_floating_window` shows or
hides it. The scratch pad must be created hidden and with :option:`launch
--keep-focus`, as focusing a hidden floating window shows it. Note that
:code:`|` is used to separate the actions in :ac:`combine`, as :code:`:` is
used in the match expressions. When the scratch pad is shown, but does not have
the keyboard focus, for example, after switching tabs, the key focuses it,
otherwise it hides it.

By default, a :code:`float-tab` window, even a hidden one, is closed along with
whatever is running in it when the last window in its tab that is not docked or
floating is closed or moved to another tab. With
:code:`on-last-window-close=promote` in :option:`launch --float-spec`, it
instead takes the place of that window, becoming a normal window, and the tab
stays open. If there are several such windows, only one is promoted: the most recently
focused one that is not hidden, otherwise the topmost one, preferring windows
that are not hidden. The others keep floating, or stay hidden,
until the promoted window is itself closed. Closing the tab closes all
windows in it, as usual. For example, for a scratch pad in every tab, whose
programs are not lost when the other windows in the tab are closed::

    map f12 combine | launch --type=float-tab --float-spec "size=80%x80% hidden=yes on-last-window-close=promote" --var scratch --focus-existing="var:scratch and state:parent_focused and state:floating" --keep-focus | toggle_floating_window var:scratch and state:parent_focused

Here, :code:`state:floating` is used so that once the scratch pad has been promoted, and so
no longer floats, pressing F12 creates a new one.

Floating windows created with :code:`modal=yes` in :option:`launch
--float-spec` are *modal*, like the popups kitty uses for its own
confirmations and questions. A modal window keeps the keyboard focus and gets
all keyboard and mouse input to its OS window while its tab is active, until
it is closed. Only shortcuts and mouse actions that act on the modal window
itself work, such as copying, pasting, scrolling, changing the font size and
:ac:`close_window`, which can always be used to dismiss it. Anything else
makes its border flash. This is useful for dialogs run from scripts, for
example::

    kitten @ launch --type=float-window --float-spec "size=60x10 modal=yes" --cwd=current --hold sh -c 'read -p "Deploy? [y/N] " a && [ "$a" = y ] && ./deploy.sh'

Modal windows are not saved by :ac:`save_as_session`. They can be created in
session files, in which case they become modal once the whole session has been
loaded. Remote control commands are not blocked by modal windows, so scripts can still
close, hide or switch away from them.

Floating windows can be controlled from scripts with :doc:`remote control
<remote-control>`. :ref:`kitten @ set-float-spec <at-set-float-spec>` changes
the settings of floating windows, using the syntax of :option:`launch
--float-spec`, so it can move, resize, hide and show them, for example::

    kitten @ set-float-spec --match var:scratch size=100x30 anchor=top offset=0,1
    kitten @ set-float-spec --match var:scratch hidden=toggle

Focusing a hidden floating window, for example with :ref:`kitten @
focus-window <at-focus-window>` or :option:`launch --focus-existing`, shows it.
In :ref:`match expressions <search_syntax>`, :code:`state:floating` matches
floating windows and :code:`state:hidden` matches floating windows that have
been *explicitly* hidden, as described above. It does not match windows that
are merely not shown at the moment, for example, because they are covered by an
overlay or are in an inactive tab, use :code:`not state:visible` for those.

Floating windows are not part of the layout, so they are not affected by
actions such as :ac:`next_window`, :ac:`neighboring_window` or
:ac:`layout_action`. They are listed in the
:code:`groups` of their tab in the output of :ref:`kitten @ ls <at-ls>`, with
a :code:`float` entry describing their placement, whose :code:`scope` is
:code:`window`, :code:`tab` or :code:`os-window` and whose :code:`spec` holds
the settings that differ from the defaults, in the syntax of
:option:`launch --float-spec`. Floating windows are saved in
:doc:`sessions <sessions>`.


.. _window_resizing:

Resizing windows
------------------

You can resize windows inside layouts. The easiest method is to simply drag the
window borders using a mouse, controlled by the option :opt:`window_drag_tolerance`.
Note that technically this resizes layout slots not actual windows, so it
does not work exactly like resizing OS Windows on your desktop. Instead, the
layout is changed and potentially multiple windows get resized when dragging a
single border.

For keyboard friendly resizing, press :sc:`start_resizing_window` (also
:kbd:`⌘+r` on macOS) to enter resizing mode and follow the on-screen
instructions. In a given window layout only some operations may be possible for
a particular window. For example, in the *Tall* layout you can make the first
window wider/narrower, but not taller/shorter. Note that what you are resizing
is actually not a window, but a row/column in the layout, all windows in that
row/column will be resized.

By default, hold :kbd:`Alt` with :kbd:`W`, :kbd:`N`, :kbd:`T`, or :kbd:`S` to take a fraction
of the remaining resize steps in that direction. The default is one third,
rounded up: five remaining steps become two, and one remaining step becomes
one. Resizing stops at the layout's size limit. Ordinary letters (including
uppercase letters) keep their normal step size unless Shift is selected as
the fractional modifier, and :kbd:`Ctrl` doubles it.
To choose a different fraction, pass :code:`--fraction`
to the resize kitten, for example::

   map kitty_mod+r kitten resize_window --fraction=1/4
   # macOS
   map cmd+r kitten resize_window --fraction=1/3

Inside the resize page, :kbd:`1` selects the Window strategy and :kbd:`2`
selects the Edge strategy. :kbd:`M` switches the fractional modifier between
Alt and Shift, and :kbd:`F` opens fraction presets or a custom ratio/decimal.
Each strategy's modifier and fraction are saved independently, together with
the selected strategy. Explicit :code:`--strategy` and :code:`--fraction`
options override saved values for that invocation.

.. figure:: screenshots/resize-fraction-settings.png
    :alt: Fraction presets and a custom fraction option for the Edge resize strategy
    :align: center
    :width: 100%

    F opens fraction settings for the active strategy; C accepts a custom
    ratio or decimal. The other strategy's saved settings are kept separately.

To move a specific divider in the *Splits* layout, select the edge strategy::

   map kitty_mod+r kitten resize_window --strategy=edge --fraction=1/3
   # macOS, with a different fractional step
   map cmd+r kitten resize_window --strategy=edge --fraction=1/4

First press :kbd:`H`, :kbd:`J`, :kbd:`K`, or :kbd:`L` to select the left,
bottom, top, or right edge of the current pane. Arrow keys also work.
This first key only selects the edge. Outside edges have no internal divider
and cannot be selected. If there is exactly one internal edge, it is selected
automatically on entering this strategy.

.. figure:: screenshots/resize-edge-select.png
    :alt: Resize mode showing a middle pane's selectable left and right edges
    :align: center
    :width: 100%

    Press H to select the middle pane's left edge. Gray edges are outside
    the layout and cannot be selected.

Then use :kbd:`H`/:kbd:`L` for a left or right edge,
or :kbd:`J`/:kbd:`K` for a top or bottom edge, to move the selected divider
in the direction of the key. Neighboring parallel dividers stay in place;
perpendicular subtrees resize as units.

.. figure:: screenshots/resize-edge-move.png
    :alt: The selected left divider moved left while the right divider stays in place
    :align: center
    :width: 100%

    After selecting H, Alt+H moves the left divider by one third of the
    remaining resize steps. The right divider stays in place.

The chosen Alt/Shift modifier takes the configured fraction of the remaining
steps; :kbd:`Ctrl` doubles the normal step. The other modifier retains the
normal step size. :kbd:`Esc` returns to edge selection; press it again to exit.
:kbd:`Enter` or :kbd:`Q` exits immediately.

In Splits, either strategy uses :kbd:`R` to restore the divider proportions saved when
resize mode opened, rather than equalizing the layout. If the split structure
has changed since then, restoration is refused. The initial default
:code:`--strategy=window` retains the usual width/height controls. Other layouts,
and Splits when resize mode was opened in a different layout, keep Window's
default-size reset behavior. Starting the resize kitten again while its page is
open replaces the page, applying the new options and keeping the saved sizes.

You can also define shortcuts in :file:`kitty.conf` to make the active window
wider, narrower, taller, or shorter by mapping to the :ac:`resize_window`
action, for example::

   map ctrl+left resize_window narrower
   map ctrl+right resize_window wider
   map ctrl+up resize_window taller
   map ctrl+down resize_window shorter 3

In the :ref:`Splits layout <splits_layout>`, you can also move a window border in a fixed
direction, for example::

   map ctrl+alt+left resize_window towards_left
   map ctrl+alt+right resize_window towards_right
   map ctrl+alt+up resize_window towards_top
   map ctrl+alt+down resize_window towards_bottom

These actions move the right or bottom internal border when available.
At the far edge they move the left or top internal border on that axis.

To reset all windows in the tab to default sizes, use::

   map ctrl+home resize_window reset

The :ac:`resize_window` action has a second optional argument to control
the resizing increment (a positive integer that defaults to 1).

Some layouts take options to control their behavior. For example, the *Fat*
and *Tall* layouts accept the ``bias`` and ``full_size`` options to control
how the available space is split up. To specify the option, in :opt:`kitty.conf
<enabled_layouts>` use::

    enabled_layouts tall:bias=70;full_size=2

This will have ``2`` instead of a single tall window, that occupy ``70%``
instead of ``50%`` of available width. ``bias`` can be any number between ``10``
and ``90``.

Writing a new layout only requires about two hundred lines of code, so if there
is some layout you want, take a look at one of the existing layouts in the
:repo_folder:`layout <kitty/layout>` package and submit a pull request!
