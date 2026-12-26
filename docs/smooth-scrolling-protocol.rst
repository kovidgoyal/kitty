The smooth scrolling protocol
==============================================

.. versionadded:: 1.0.0

Terminal programs scroll their content by whole lines. With high resolution
scroll wheels and touchpads, which report scrolling in pixels, this looks
jerky: the content jumps by a full line, after the fingers have moved some
distance, instead of following them. This protocol allows programs to scroll
rectangular regions of the screen smoothly, by any number of pixels,
vertically or horizontally.

The program designates a rectangle of the screen as a *smooth scroll region*
and then tells the terminal to scroll it by some number of pixels. The terminal
moves the cells in the rectangle by whole rows (or columns) and draws the
rectangle shifted by the remaining fraction of a row. The program draws only
the rows that move into the rectangle, exactly as it would when scrolling by
whole lines. Everything else, including keeping the rows that move out of the
rectangle so that they can be drawn partially and restored when the user
scrolls back, is done by the terminal.

This protocol is designed to be used together with :ref:`detailed reporting of
scroll events <detailed_wheel_events>`, which reports scrolling in pixels, in
the same units as used by this protocol.

Quickstart
--------------

In the examples below, ``<OSC>`` is the bytes ``ESC ]``, ``<ST>`` is the bytes
``ESC \`` (``BEL`` is also accepted) and ``<CSI>`` is the bytes ``ESC [``.

Define a region covering rows 2 to 21, spanning the full width of the screen,
using the id ``1``, then scroll it, wrapping every scroll and the drawing of
the rows that move into the region in `synchronized output
<https://gitlab.com/gnachman/iterm2/-/wikis/synchronized-updates-spec>`__::

    <OSC>2254;a=d:i=1:y=2:h=20<ST>
    ...
    <CSI>?2026h<OSC>2254;a=s:i=1:d=7<ST>... draw the rows that moved in ...<CSI>?2026l

Here, ``d=7`` scrolls the region by seven pixels
towards the end of the content, that is, the content moves up. When the region
is no longer needed, remove it::

    <OSC>2254;a=r:i=1<ST>

To see smooth scrolling in action, run the following command inside kitty and
scroll the box of text with a touchpad or a high resolution mouse wheel::

    kitten mouse-demo

A program can also animate scrolling on its own, without any scroll events, by
scrolling a few pixels at a time, for example, sixty times a second. Press
:kbd:`s` in the demo to see this and :kbd:`x` to stop. As this needs nothing
besides the escape codes, the demo can also be run over SSH.

Its source code, in :file:`tools/cmd/mouse_demo/text_area.go`, together with
:file:`tools/tui/scrolling/scroller.go`, which implements scrolling lines of
content in a region and is also used by the diff and choose-app kittens, is a
complete example of using this protocol.

The escape code
-----------------

All commands are of the form::

    <OSC>2254;key=value:key=value:...<ST>

Keys are single characters, which are case sensitive, and values are either
single characters or integers, as described below. The keys can be in any order. Keys that are not
specified have their default values. Commands that are malformed, for example,
with an unknown key or an invalid value, are ignored in their entirety. There
is no payload.

The terminal never replies to commands, except to :ref:`queries
<smooth_scroll_queries>`. Commands that cannot be performed, for example,
defining a region that does not fit on the screen, are silently ignored.
Programs that need to know whether a feature is supported should use a
:ref:`feature query <smooth_scroll_queries>`.

.. list-table:: The keys
   :header-rows: 1
   :widths: 6 12 10 72

   * - Key
     - Value
     - Default
     - Meaning
   * - ``a``
     - ``d``, ``s``, ``r`` or ``q``
     - none
     - The action: define a region, scroll a region, remove regions or query
       the terminal. Commands without an action are ignored.
   * - ``i``
     - Integer, positive
     - none
     - The id of the region, chosen by the program. Required for defining and
       scrolling regions. When removing regions without an id, all regions are
       removed. For queries, see :ref:`region queries <smooth_scroll_region_query>`.
   * - ``x``, ``y``
     - Integer, positive
     - ``1``
     - The column and row of the top left cell of the region, starting from
       ``1``, as for the cursor position escape code (CUP).
   * - ``w``, ``h``
     - Integer, non-negative
     - ``0``
     - The width and height of the region, in cells. Zero means the region
       extends to the right or bottom edge of the screen.
   * - ``o``
     - ``v`` or ``h``
     - ``v``
     - The direction in which the region scrolls, vertically or horizontally.
   * - ``k``
     - Integer, positive
     - ``1``
     - The *capacity* of the region, the number of rows (columns for
       horizontally scrolling regions) that the terminal keeps on each side of
       the region, after they move out of it. See :ref:`smooth_scroll_overflow`.
   * - ``p``
     - ``0`` or ``1``
     - ``0``
     - When ``1``, a region spanning the full width of the main screen and
       starting at its top does not push the rows that move out of it into
       the scrollback. See :ref:`smooth_scroll_scrollback`.
   * - ``d``
     - Integer
     - ``0``
     - The amount to scroll by, in pixels. Positive values scroll towards the
       end of the content: the content moves up (or left).
   * - ``P``
     - Integer, from ``-2147483647`` to ``2147483647``
     - ``0`` when defining, none when scrolling
     - The :ref:`position <smooth_scroll_absolute>` of the region, in pixels.
       When defining a region, its initial position, which must be a
       multiple of the height (width) of a cell. When scrolling, the position
       to scroll to, ``d`` is ignored if ``P`` is specified. Also used in
       replies to :ref:`region queries <smooth_scroll_region_query>`.
   * - ``e``
     - Any letter
     - none
     - Only for :ref:`feature queries <smooth_scroll_queries>`, the action
       being queried.
   * - ``n``
     - Integer, positive
     - none
     - Only in replies to :ref:`queries <smooth_scroll_queries>`, the maximum
       number of regions that can be defined at a time.
   * - ``r``, ``b``, ``f``
     - Integer
     - none
     - Only in replies to :ref:`region queries <smooth_scroll_region_query>`,
       the offset of the region and the number of rows (columns) kept before
       and after it. Note that the key ``r`` is unrelated to the action
       ``a=r``.

All amounts in pixels are in the same pixel coordinate system as used for the
``CSI 14 t`` query, SGR pixel mouse reporting and :ref:`detailed scroll events
<detailed_wheel_events>`. The size of a cell in this coordinate system can be
queried with ``CSI 16 t``.

Defining regions
--------------------

Defining a region, with ``a=d``, designates a rectangle of the screen for
smooth scrolling::

    <OSC>2254;a=d:i=1:x=3:y=2:w=40:h=20:k=3<ST>

A region must be inside the screen and must not overlap other regions. The
number of regions that can be defined at a time is limited by the terminal
(four in kitty), use a :ref:`query <smooth_scroll_queries>` to find it out.
The direction in which a region scrolls is fixed when it is defined.

Defining a region with the id of an existing region replaces it, exactly as if
the existing region was :ref:`removed <smooth_scroll_remove>` first: its
offset is reset to zero and the rows kept on its sides are discarded. The new
rectangle may overlap the rectangle of the region it replaces. If the new
definition is invalid, the existing region is left unchanged. The
:ref:`position <smooth_scroll_absolute>` of the new region is the one it is
defined with.

Defining a region does not change the contents of the screen and while it is
not scrolled, it is drawn exactly as before, except for images extending out
of it in the direction of scrolling, which are :ref:`clipped to it
<smooth_scroll_images>`. The rectangle of a region is in
screen coordinates and does not move with the contents of the screen, so a
program normally defines its regions once, after drawing its user interface,
and redefines them when the layout of its user interface changes, for example,
when the terminal is resized.

.. _smooth_scroll_scrolling:

Scrolling regions
--------------------

Scrolling a region, with ``a=s``, moves its contents by the specified number
of pixels::

    <OSC>2254;a=s:i=1:d=-12<ST>

The terminal keeps track of the *offset* of the region, the position of its
first row (or column) relative to its top (or left) edge, in pixels. The cells
of the region are drawn shifted by the offset: down (right) when it is
positive and up (left) when it is negative. Its magnitude is always less than
the height (or width) of a cell. When the
content has moved by a full row, the terminal moves the cells in the rectangle
by one row and adjusts the offset. The row that moves *into* the region, in
the direction of scrolling, is always moved into the rectangle before any part
of it becomes visible, so that the program can draw it. The partially visible
row at the other edge is drawn by the terminal from the rows it kept when they
moved out of the region.

A row that moves into the region is blank, unless the terminal kept it from
when it moved out of the region earlier, in which case it is restored. The
program must draw the rows that moved into the region. Restored rows can be
drawn again, if their contents might have changed.

To know which rows moved into the region, programs perform the same
calculation as the terminal. Let ``h`` be the height of a cell (the width, for
horizontally scrolling regions) and ``r`` be the offset, which is zero when
the region is defined. To scroll by ``d`` pixels:

.. code-block:: python

    m = r - d
    if d > 0:
        n = ceil(-m / h) if m < 0 else 0
    else:
        n = -ceil(m / h) if m > 0 else 0
    r = m + n * h

The cells in the rectangle are moved by ``n`` rows (columns), towards the top
(left) when ``n`` is positive and towards the bottom (right) when it is
negative. The ``|n|`` rows at the bottom (right) of the rectangle, when ``n``
is positive, or at its top (left), when ``n`` is negative, are the ones that
moved into the region. When ``|n|`` is larger than the number of rows in the
rectangle, all its rows moved into it.

Note that because the row moving into the region is moved into the rectangle
before it becomes visible, changing the direction of scrolling can move the
cells back by one row even when scrolling by a single pixel. For example,
after scrolling a region with a cell height of ``20`` by ``1``, its offset is
``19`` and scrolling it by ``-1`` moves its cells back down by one row,
leaving it with an offset of ``0``.

.. warning::
   Always send a scroll command together with the drawing of the rows that
   moved into the region, inside a single `synchronized output
   <https://gitlab.com/gnachman/iterm2/-/wikis/synchronized-updates-spec>`__ block, mode ``2026``::

        <CSI>?2026h<OSC>2254;a=s:i=1:d=7<ST>... draw the rows ...<CSI>?2026l

   Otherwise, the terminal can render a frame after moving the cells of the
   region but before the new rows are drawn, showing a blank or stale row at
   the edge of the region.

Programs can write to the cells of a region at any time, in the usual way.
This only changes its contents and does not affect its offset.

The partially visible row at the edge of a region is not on the screen, so it
cannot be written to directly. To update it, for example, when the line of
text it shows changes, scroll it back into the rectangle, draw it and scroll
it out again, in a single synchronized output block, so that only the result
is shown. Scrolling by the amount that brings the offset back to zero moves it
into the row at the edge of the rectangle, and scrolling by the opposite
amount restores the offset. With ``h`` and ``r`` as in the calculation above,
when ``r`` is positive, the row above the rectangle is partially visible::

    <CSI>?2026h<OSC>2254;a=s:i=1:d=-(h-r)<ST>... draw the top row of the rectangle ...<OSC>2254;a=s:i=1:d=h-r<ST><CSI>?2026l

and when ``r`` is negative, the row below it is::

    <CSI>?2026h<OSC>2254;a=s:i=1:d=h+r<ST>... draw the bottom row of the rectangle ...<OSC>2254;a=s:i=1:d=-(h+r)<ST><CSI>?2026l

with the expressions for ``d`` replaced by their values. The rows at the other
edge of the rectangle move out of it and back in, unchanged. Images in the
redrawn row, including ones displayed using Unicode placeholders, are drawn in
the partially visible row, as for any other row.

When the scroll amounts come from :ref:`detailed scroll events
<detailed_wheel_events>` in pixels, programs can use the deltas directly, as
positive deltas scroll towards the end of the content in both protocols. A
program can scroll a region by any amount, but should stop scrolling at the
beginning and end of its content.

.. _smooth_scroll_absolute:

Scrolling to absolute positions
-----------------------------------

The terminal keeps track of the *position* of every region, in pixels: the
position it was defined with, the ``P`` key, ``0`` by default, plus the sum of
the amounts it was scrolled by. Positions increase towards the end of the
content, as the content moves up (left). A region can be scrolled to an
absolute position, instead of by an amount, with the ``P`` key::

    <OSC>2254;a=s:i=1:P=1207<ST>

Scrolling to a position ``p`` from the position ``q`` is the same as scrolling
by ``p - q``, with one difference: the terminal can reset the offset of a
region by itself, when it discards the rows kept on its sides, see
:ref:`smooth_scroll_overflow`. A program scrolling by amounts that does not
notice this computes the wrong rows moving into the region and corrupts the
screen, until it draws all of the region again. Scrolling to an absolute
position instead computes the rows and the offset from the position alone, as
if the offset had not been reset. Every absolute scroll therefore restores
the offset the program expects, along with the rows it draws. Programs that
scroll to absolute positions should do so for all their scrolls, including
the ones for redrawing the partially visible row, see below.

In detail, let ``h`` be the height (width) of a cell and row (column) ``n`` of
the content be the one starting at position ``n * h``. Along with the
position ``p``, the terminal keeps track of the row ``s`` of the content in
the first row of the rectangle, so that, normally, the offset of the region is
``s * h - p``:

* Defining a region with position ``P`` sets ``p = P`` and ``s = P / h``.
  ``P`` must be a multiple of ``h``, otherwise the definition is invalid, as
  the offset of a new region is zero.

* Scrolling by ``d`` adds ``d`` to ``p`` and the number of rows the cells moved
  by, ``n`` in the calculation in :ref:`smooth_scroll_scrolling`, to ``s``.

* Scrolling to the position ``P`` sets ``s`` to ``ceil(P / h)`` when scrolling
  forward (``P > p``) and to ``floor(P / h)`` when scrolling backward (``P <
  p``). When ``P == p``, it sets ``s`` to ``ceil(P / h)`` if ``s`` is at least
  that and to ``floor(P / h)`` otherwise, which normally leaves it unchanged.
  The cells move by the
  difference between the new and the old value of ``s``, the offset becomes
  ``s * h - P`` and ``p`` becomes ``P``. When the offset is ``s * h - p``
  before scrolling, the cells move and the offset changes exactly as when
  scrolling by ``P - p``. When ``P == p``, scrolling only changes the offset,
  if the terminal reset it.

* When the terminal resets the offset of a region to zero, ``p`` and ``s`` are
  unchanged. When the screen moves the top row of a region using the
  scrollback into it, see :ref:`smooth_scroll_scrollback`, the region is
  treated as having been scrolled by a row: ``h`` is added to ``p`` and ``1``
  to ``s``. Its offset is unchanged, except when it is negative, in which case
  it is reset to zero. When the lines of the screen move under a region in
  other ways, for example, with SU, SD, IL or DL, ``p`` and ``s`` are unchanged,
  even though the rows of the region moved, so the program has to draw the
  region again.

* Positions are limited to the range of values of ``P``. Scrolling beyond it
  leaves the position at its end, ``2147483647`` or ``-2147483647``.

Rows that the terminal discarded when it reset the offset are blank when they
move back into the region. In particular, the partially visible row at the
edge of the region can be blank after an absolute scroll restores the offset.
To draw it again, with ``p`` the position and ``r`` the offset, scroll to
``p - (h - r)`` when ``r`` is positive and to ``p + h + r`` when it is
negative, which moves it into the rectangle, draw it and scroll back to ``p``,
in a single synchronized output block, as described in
:ref:`smooth_scroll_scrolling`.

.. _smooth_scroll_region_query:

Querying the state of a region
-----------------------------------

A query, ``a=q``, with the ``i`` key and without the ``e`` key, asks for the
state of the region with that id::

    <OSC>2254;a=q:i=1<ST>

The terminal replies with::

    <OSC>2254;a=q:i=1:P=1207:r=13:b=2:f=0<ST>

where ``P`` is the position of the region, ``r`` its offset, as described in
:ref:`smooth_scroll_scrolling`, and ``b`` and ``f`` are the number of rows
(columns) the terminal keeps before (above or left of) and after (below or
right of) the region. For regions that use the :ref:`scrollback
<smooth_scroll_scrollback>`, ``b`` is the number of rows that can be taken back
from it, which decreases when rows are removed from the scrollback, for
example, when it is cleared. If there is no region with that id, the reply
has only the ``a`` and ``i`` keys. A query with ``i=0`` is a plain query, as
ids are positive. A terminal that does not support region queries replies to them
as to a plain query, without the ``i`` key.

Programs can use this to detect that the terminal reset or removed a region,
for example, after the screen was erased, and to draw it again or define it
again. As the terminal processes commands in order, a reply reflects all the
commands sent before the query.

.. _smooth_scroll_overflow:

Rows moving out of regions
------------------------------

The terminal keeps the rows (columns) that move out of a region, on each side
of it, up to the capacity of the region, specified with the ``k`` key. The
nearest one is drawn in the partially visible row at the edge of the region,
and they are restored when they move back into the region, so that programs
do not have to redraw them when the user changes the direction of scrolling.
Rows that move further away from the region than its capacity are discarded.
The capacity is at most the height (width) of the region, larger values are
reduced to it.

The terminal also discards these rows, and draws the region unshifted, when
the rows of the screen move under the region, as they no longer adjoin it:

* when the lines of the screen it intersects are scrolled, for example, by a
  line feed at the bottom of the screen or by the SU and SD escape codes,
  or when lines are inserted or deleted in them (IL and DL)
* when the screen is erased with ED 2, ED 3 or ED 22, or filled with the
  alignment test pattern (DECALN)
* for horizontally scrolling regions, when characters are inserted or
  deleted in their rows (ICH, DCH or insert mode), moving the cells of their
  rows sideways

.. _smooth_scroll_scrollback:

Regions and the scrollback
------------------------------

Smooth scroll regions can be used in both the main and the alternate screens.
When a vertically scrolling region spans the full width of the main screen and
starts at its top, the rows that move out of its top go into the scrollback,
exactly as when scrolling with the SU escape code, and are taken back from the
scrollback when scrolling in the other direction. Only the rows that moved
into the scrollback from the region are taken back, rows that were in the
scrollback before, for example, the output of commands run before the
program, are never taken. When there are no more rows to take back, blank
rows move into the region, for the program to draw. In this case, the
capacity only applies to the rows below the region.

For such a region, scrolling the screen into the scrollback, for example,
with a line feed at the bottom of the screen, moves the top row of the region
into the scrollback, as if the region was scrolled by a whole row. This row
can be taken back from the scrollback like the others, only the rows kept
below the region are discarded, as described :ref:`above
<smooth_scroll_overflow>`. To keep the rows that move out of
such a region private instead, define it with ``p=1``. This is useful, for
example, for a list at the top of the screen, whose rows should not be added
to the scrollback.

While the user views the scrollback, regions are drawn unshifted, as their
rectangles are in screen coordinates.

.. _smooth_scroll_remove:

Removing regions
--------------------

To remove a region, use ``a=r`` with its id. Without an id, all regions are
removed::

    <OSC>2254;a=r:i=1<ST>
    <OSC>2254;a=r<ST>

Removing a region discards the rows kept on its sides and it is drawn
unshifted. All regions are removed when the terminal is reset (RIS or DECSTR),
when switching between the main and alternate screens, when the terminal is
resized and when the font size changes, as the offsets of the regions are in
pixels.

Switching screens removes the regions even when it is done by another
program. For example, a program that uses regions in the main screen and
runs a child program, such as an editor, that uses the alternate screen,
finds its regions removed when the child program exits, even though the
contents of the main screen are unchanged. Such a program should
:ref:`query <smooth_scroll_region_query>` its regions when it resumes and
define them again if they were removed.

Interactions with other features
------------------------------------

Images
   See :ref:`smooth_scroll_images`.

Characters occupying multiple cells
   Wide characters and characters drawn using the :doc:`text sizing protocol
   <text-sizing-protocol>` that cross the edges of the rectangle into cells
   outside it are removed when the region is scrolled, as moving the cells of
   the rectangle would tear them apart. Note that this is different from
   images, which are never removed because they cross the edges of the
   rectangle. Otherwise, the terminal never removes characters because only
   some of their cells are present: characters that are split by scrolling,
   with some of their cells inside the rectangle and the others in the rows
   kept by the terminal, or with the others discarded, are kept and drawn
   partially.

   A row (column) moving into the region often contains only some of the
   cells of such a character, for example, the bottom row of a double sized
   heading, when scrolling towards the beginning of the content, or the left
   cell of a wide character, when scrolling a horizontally scrolling region
   towards the end of the content. Draw only those cells, using the keys for
   :ref:`drawing part of a character <text_sizing_parts>` of the text sizing
   protocol, which also works for wide characters. Cells drawn next to the
   cells of the same character kept by the terminal form a single character
   with them. Never draw a complete character that extends out of the
   rectangle, it would overwrite the cells outside it. Drawing the cells of a
   character again, in the same positions, does not affect its other cells,
   so rows containing parts of characters can be drawn again individually,
   for example, the partially visible row at the edge of the region, as long
   as the cells of the parts are not erased first, which would erase the
   whole character.

Selections
   Selections inside the rectangle of a region move with its cells.
   Selections crossing its edges, or moving out of it, are cleared.

The mouse
   Mouse events are reported for the cell drawn under the mouse pointer,
   taking the offset of the region into account. In the partially visible row
   at the edge of a region, events are reported for the row at the edge of
   the rectangle.

The cursor
   The cursor is not moved when a region is scrolled. When it is in the
   rectangle of a region, it is drawn shifted with the cells of the region.

Bidirectional text
   See :ref:`bidi_support` for how text laid out by the terminal is drawn in
   regions.

.. _smooth_scroll_images:

Images
----------

The rules below are for vertically scrolling regions. For horizontally
scrolling regions, swap rows and columns, top and left, and bottom and right.
They apply to images displayed using the :doc:`graphics protocol
<graphics-protocol>`. Images displayed using Unicode placeholders are drawn
from their placeholder cells, which move like all other cells, see below.

An image *moves with* a region when it is entirely within the columns of the
rectangle of the region and either:

* it intersects the rows of the rectangle, or
* it moved with the region before and at least part of it is still in the
  rectangle or in the rows kept on its sides.

This is determined continuously, not only when the region is scrolled, so
images placed at any time, including while the region is shifted by a
non-zero offset, are immediately drawn correctly. Images that move with a
region move with its cells, are drawn shifted by its offset and are clipped to
its rectangle. Parts of them outside the rectangle, above or below it, are
treated as being in the rows beyond the rectangle: they are not drawn and
become visible when the region is scrolled to bring them into it. This means
that an image placed near the bottom of a region and extending below it is
clipped to the region and the rest of it is revealed by scrolling, without
the program having to draw it again. It also means that defining a region
clips the images extending out of it, above or below.

An image that moves with a region is kept whole, while any part of it is in
the rectangle or in the rows kept on its sides. When it moves entirely beyond
the rows kept on a side, it is deleted. As a result, scrolling back can bring
back an image whole, even though the text in the rows beyond the capacity of
the region was discarded and is blank, for the program to draw again. Programs
that draw images again with the rows that move into the region should use a
placement id (the ``p`` key of the graphics protocol), so that drawing an image
that is still there replaces it, instead of creating a second copy.

When the rows kept on the sides of a region are discarded, as described in
:ref:`smooth_scroll_overflow`, or the region is removed or redefined, images
moving with it are clipped to its rectangle, the parts outside it are deleted.
For a region that uses the :ref:`scrollback <smooth_scroll_scrollback>`, images
move into the scrollback with the rows they are in and are taken back with
them, and the parts of images in the scrollback are never clipped.

Images that extend out of the columns of the rectangle never move with it and
are drawn unshifted and unclipped, on top of or below the moving cells.

Images placed relative to another image, using the ``P`` key of the graphics
protocol, move with the region if the image at the root of their chain of
parents does, regardless of their own position. When the root is an image
displayed using Unicode placeholders, they move with the region if the
placeholder cell they are placed relative to is in its rectangle.

Images displayed using Unicode placeholders are drawn from the placeholder
cells on the screen, so they always follow their cells. The part of such an
image whose placeholder cells are inside the rectangle moves with it, while
the part whose cells are outside it does not. In kitty, these images are not
drawn in the partially visible column at the edge of a horizontally scrolling
region, only in its rectangle, as they are created from the placeholder cells
on the screen. They are drawn normally again once they move back into the
rectangle.

.. _smooth_scroll_queries:

Detecting support and features
-----------------------------------

To detect whether the terminal supports this protocol, send a query, with
``a=q``, followed by a request for the primary device attributes::

    <OSC>2254;a=q<ST><CSI>c

A terminal that supports the protocol replies with::

    <OSC>2254;a=q:n=4<ST>

before replying to the device attributes request. Here ``n`` is the maximum
number of regions that can be defined at a time. If the reply to the device
attributes request is received without a reply to the query, the protocol is
not supported. Queries have no other effect.

Queries with the ``i`` key and without the ``e`` key are :ref:`region queries
<smooth_scroll_region_query>`.
To find out whether a particular feature is supported, send a *feature query*:
a query with the ``e`` key set to the action you are interested in and the
other keys set to the values you intend to use with that action. The terminal
replies with ``e`` and every key from the query with a non-default value that
it supports for that action, with that value. For example, to check whether
horizontally scrolling regions with a capacity of three columns are
supported::

    <OSC>2254;a=q:e=d:o=h:k=3<ST>

to which a terminal that supports them replies::

    <OSC>2254;a=q:e=d:o=h:k=3<ST>

The reply always starts with ``a=q``. It contains ``e``, with the queried
action, when the action is supported, followed by every other key from the
query that has a non-default value and is supported with that value. Keys can
appear in the reply in any order. A key that is missing from the reply is not
supported, at least not with the specified value. If ``e`` is missing from
the reply, the action is not supported. The ``i`` key and keys with default
values are never included in the reply. ``P`` has no default value when
scrolling, so, for example, support for scrolling to absolute positions is
detected with::

    <OSC>2254;a=q:e=s:P=0<ST>

to which a terminal that supports it replies::

    <OSC>2254;a=q:e=s:P=0<ST>

Future versions of this protocol may add new actions and new keys, for
example, to have the terminal animate scrolling by itself. As commands with
unknown keys are ignored entirely, programs must use a feature query to check
for support before using them.

Terminal multiplexers
------------------------

Terminal multiplexers can support this protocol by translating the rectangles
of regions, and the positions in queries and replies, between the coordinates
of their panes and those of the terminal they are running in, and by keeping
track of the rows (columns) the terminal adds to and removes from each region
when it is scrolled, so that their own copy of the screen contents stays in
sync with what the terminal displays. Multiplexers that do not wish to
implement this can simply not respond to the query for :ref:`detecting support
<smooth_scroll_queries>`, so that programs fall back to scrolling normally.
