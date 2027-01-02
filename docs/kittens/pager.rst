Pager
=========

.. only:: man

    Overview
    --------------

.. versionadded:: 1.0.0

.. highlight:: sh

A pager for text in the terminal, like :program:`less`, with the keys of
:program:`less` and :program:`vim`. It shows text with its colors,
hyperlinks and images, and supports smooth scrolling with the mouse in
terminals that support it. It can be used anywhere :program:`less` is::

    kitten pager some-file.txt
    git log --color | kitten pager

Some of its features:

* Search forward and backward for text or regular expressions, ignoring case
  unless the text has an upper case letter, with all matches highlighted, even
  in huge files, as the search runs in the background

* Show only the lines that match a pattern, or that do not, by pressing
  :kbd:`&`, as in :program:`less`

* Select text with the mouse, as in kitty, or with the keyboard in
  :ref:`cursor mode <pager_cursor_mode>`, and copy it to the clipboard

* Click hyperlinks, or open them with the keyboard, by pressing :kbd:`o` and
  then the label of a link. As in kitty, the hyperlink under the mouse is
  underlined, following the :opt:`underline_hyperlinks` and :opt:`url_color`
  options of :file:`kitty.conf`, and the mouse pointer changes shape over it

* Show images, both those transmitted in the text and, as the
  :opt:`scrollback_pager` of kitty, those of the scrollback

* Show image files, such as PNG, JPEG, GIF, WebP, JPEG XL, TIFF and BMP, as
  :ref:`images <pager_image_files>`, playing animations, and SVG, if :program:`rsvg-convert` is installed, in terminals that support the
  :doc:`graphics protocol </graphics-protocol>`

* Show the files in :ref:`archives <pager_archives>`, such as zip and tar files,
  and in :ref:`folders <pager_folders>`, and open them by clicking them, and show compressed files decompressed

* Show other binary files as :ref:`hex dumps <pager_binary_files>`

* Highlight the syntax of source code files, of :file:`kitty.conf` and the
  other config files of kitty, and of :ref:`session files <sessions>`, with
  :program:`pygments` style color schemes, for light and dark terminals

* Follow text that grows, as :program:`tail -f` does, by pressing :kbd:`F`, or
  with :option:`--follow <kitty +kitten pager --follow>`

* Save the text, with its formatting and images, to a file

* Lines are wrapped at the width of the window, or cut at it, with sideways
  scrolling, pressing :kbd:`-` then :kbd:`S` to switch between the two

* Show more than one file, one at a time, going from one to the next with
  :ref:`commands <pager_commands>` such as :code:`:next`, with searches that
  go on to the next file with :kbd:`alt+n`

* Show the numbers of lines, pressing :kbd:`-` then :kbd:`N`, or with
  :option:`--line-numbers <kitty +kitten pager --line-numbers>`


Keyboard shortcuts
--------------------

The keys are those of :program:`less`, see the :ref:`list below
<conf-kitten-pager-shortcuts>`. Press :kbd:`F1` to see them in the pager, the
key is shown at the right of the status line. :kbd:`h` :kbd:`j` :kbd:`k`
:kbd:`l` scroll left, down, up and right, as in :program:`vim`.
As in :program:`less`:

* A number typed before a key that scrolls is the number of lines to
  scroll by, so :kbd:`5j` scrolls five lines down, or the number of columns,
  for :kbd:`h` and :kbd:`l`. For :kbd:`g` and :kbd:`G` it is the line to go
  to, and for :kbd:`p` the percentage of the text.

* A number typed before :kbd:`n`, :kbd:`N`, :kbd:`/` or :kbd:`?` is the number
  of the match to go to, so :kbd:`3n` goes to the third match from here.

* :kbd:`m` followed by a letter marks the position shown with it, :kbd:`'`
  followed by the letter goes back to it. :kbd:`''` goes back to where the
  view was before the last jump, such as to a match of a search, or a line.

* :kbd:`=` shows where in the text the view is, and :kbd:`r` redraws the
  screen.

The keys can be changed in :file:`pager.conf`, see :ref:`below
<pager_configuration>`.


.. _pager_image_files:

Image files
--------------

.. versionadded:: 1.0.0

A file that is an image is shown as the image, if the terminal supports
the :doc:`graphics protocol </graphics-protocol>`, otherwise it is shown as a
:ref:`hex dump <pager_binary_files>`::

    kitten pager photo.jpg notes.txt screenshot.png

The type of a file is detected from its data, not its name. Images larger than
the window are scaled down to fit in it. Press :kbd:`-` then :kbd:`S`, which for
text switches between wrapping and cutting lines, to see the image at its full
size, scrolling it as text is scrolled, and again to go back. Use
:option:`--chop-long-lines <kitty +kitten pager --chop-long-lines>` to start at
full size. Saving, with :kbd:`s`, saves a copy of the image file. Animations are
played, in a loop. Images can also be piped to the pager, they are shown once all of their data
is read::

    git show HEAD:logo.png | kitten pager

SVG images are shown as images if the :program:`rsvg-convert` program, from
`librsvg <https://gitlab.gnome.org/GNOME/librsvg>`__, is installed, otherwise, or
with :option:`--syntax=xml <kitty +kitten pager --syntax>`, as text, with its
syntax highlighted. Other files that an SVG image refers to are not loaded.
Compressed, SVGZ, images are shown in the same way, decompressed.

Use :opt:`kitten-pager.show_as` to
show some, or all, image formats as hex dumps or text instead.


.. _pager_archives:

Archives and compressed files
---------------------------------

.. versionadded:: 1.0.0

An archive is shown as a list of the files in it, as in :program:`vim`. Click a
file to open it, or press :kbd:`o` and then its label, or press :kbd:`Enter`, or
:kbd:`K`, on it in :ref:`cursor mode <pager_cursor_mode>`. It is opened as the
file after the archive, so :code:`:n` and :code:`:N`, see :ref:`pager_commands`,
go to it and back, as does :kbd:`ctrl+t`, which goes back to the archive from any of its
files. Files in archives are shown as any other file is, highlighted, as images, as
hex dumps, or, if they are archives themselves, as a list::

    kitten pager source.tar.gz
    curl -L https://example.com/some.zip | kitten pager

Zip, RAR and tar archives are supported, tar archives also when they are compressed with
:program:`gzip`, :program:`bzip2`, :program:`xz` or :program:`zstd`. They are
detected from their data, not their names, so files such as :file:`.docx`,
:file:`.jar` and :file:`.epub`, which are zip archives, are shown as lists too.
Clicking a folder in an archive shows a list of only what is in that folder.
Nothing is extracted to disk. To get to a file in a compressed tar archive, all that is before it
must be decompressed, which can take a while for large :program:`xz` and
:program:`bzip2` ones. Encrypted files cannot be opened. An archive that is piped
to the pager is shown once all of it is read.

Other files compressed with these programs, such as :file:`some.log.gz`, are
shown decompressed. No more than 1 GiB is unpacked from a file, and no more than
about a million files are listed. Going back with :kbd:`ctrl+t` from a file that is
still being unpacked stops that.

Use :opt:`kitten-pager.show_as` to show archives or compressed files as hex dumps instead.


.. _pager_folders:

Folders
----------

.. versionadded:: 1.0.0

A folder is shown as a list of the files and folders directly in it, which are
opened in the same way as the files in :ref:`archives <pager_archives>`, with
:kbd:`ctrl+t` going back to the folder. Use :code:`:e` to read it again::

    kitten pager some-folder

Only files and folders, and symbolic links to them, can be opened from the list,
not things such as named pipes and devices. No more than about a million of the
files in a folder are listed. In :ref:`secure mode
<pager_secure_mode>` the list is shown, but nothing in it can be opened, unless
:code:`examine` is allowed.


.. _pager_binary_files:

Binary files
---------------

.. versionadded:: 1.0.0

A file that is neither text, an image nor an :ref:`archive <pager_archives>` is shown as a hex dump, in the format
of :code:`hexdump -C`: the offset of each row of bytes, the bytes, and the
ASCII characters they are. A dump is text, so it can be searched, such as for
:code:`7f 45`, copied and saved. Text that continues in the next row is not found by
searches. Only the first 128 MiB of a file are shown. A file is binary if it has
NUL bytes, or many control codes, near its start. To show such files as text, use
:opt:`kitten-pager.show_as`. Data piped to the pager is
shown as a hex dump too, if what comes first is binary. It can have some NUL bytes,
so the output of commands such as :code:`find -print0` is shown as text.


.. _pager_continuous_scrolling:

Continuous scrolling
-----------------------

To read without pressing keys, press :kbd:`ctrl+j` to have the text scroll down
on its own, or :kbd:`ctrl+k` to scroll up. Pressing the same key again speeds
up, the other one slows down. :kbd:`space` pauses and resumes and :kbd:`esc`
stops. Moving in the text and searching keep it going, most other actions stop
it. At the end of text that is still being read, it waits for more. The initial
speed is set by :opt:`kitten-pager.auto_scroll_speed`.


.. _pager_cursor_mode:

Cursor mode
--------------

Press :kbd:`c` to move a cursor in the text with the keys of :program:`vim`,
to select text with it. It starts where the cursor was in the window whose
scrollback is shown, or at the match of the search that was gone to, if
either is shown. :kbd:`v` starts selecting from the cursor directly.

=========================================  =========================================
Keys                                        Action
=========================================  =========================================
:kbd:`h` :kbd:`j` :kbd:`k` :kbd:`l`         Move the cursor, as the arrow keys do
:kbd:`w` :kbd:`b` :kbd:`e`                  Move to the next word, the previous word, or the end of a word
:kbd:`W` :kbd:`B` :kbd:`E`                  The same, for WORDs, which are separated by blanks
:kbd:`0` :kbd:`^` :kbd:`$`                  Move to the start of the line, its first char that is not blank, or its end
:kbd:`g_`                                   Move to the last char of the line that is not blank
:kbd:`f` :kbd:`F` :kbd:`t` :kbd:`T`         Move to the next char typed in the line, or the previous one, or next to it
:kbd:`;` :kbd:`,`                           Repeat the last of those moves, or in the other direction
:kbd:`*` :kbd:`#`                           Search for the word of the cursor, forward or backward
:kbd:`K` :kbd:`ctrl+]`                      Open the link at the cursor, or the man page of the word at the cursor, see :ref:`pager_man`
:kbd:`{` :kbd:`}`                           Move to the empty line before or after the paragraph
:kbd:`[[` :kbd:`]]`                         Move to the heading of the section before or after, in man pages, see :ref:`pager_man`
:kbd:`%`                                    Move to the bracket that matches the next one in the line, or to the percentage of the text typed before
:kbd:`gg` :kbd:`G`                          Move to the first or last line, or the line of the number typed before
:kbd:`H` :kbd:`M` :kbd:`L`                  Move to the top, middle or bottom of the window
:kbd:`ctrl+e` :kbd:`ctrl+y`                 Scroll by a line, the cursor staying on its text
:kbd:`ctrl+d` :kbd:`ctrl+u`                 Scroll by half a page, with the cursor
:kbd:`ctrl+f` :kbd:`ctrl+b`                 Scroll by a page, with the cursor
:kbd:`v` :kbd:`V`                           Select chars or lines from the cursor, or stop selecting
:kbd:`ctrl+v`                               Select a block, of the columns from the cursor, or stop selecting
:kbd:`o`                                    Move the cursor to the other end of the selection
:kbd:`iw` :kbd:`aw` :kbd:`iW` :kbd:`aW`     Select the word of the cursor, or with the blanks next to it, or the WORD
:kbd:`y`                                    Copy the selection to the clipboard
:kbd:`Enter`                                Copy the selection, or open the file of an :ref:`archive <pager_archives>` or :ref:`folder <pager_folders>` at the cursor, or move down
:kbd:`yy` :kbd:`Y`                          Copy the line of the cursor to the clipboard
:kbd:`y` and a move                         Copy the text the move goes over, such as :kbd:`yw`, :kbd:`y$` or :kbd:`yiw`
:kbd:`Esc`                                  Stop selecting, or leave cursor mode
:kbd:`q`                                    Leave cursor mode
=========================================  =========================================

The cursor stays on the text of lines, moving up and down it keeps its
column, or goes to the end of shorter lines, or of all lines after
:kbd:`$`, as in :program:`vim`. A number typed before a key that moves the
cursor repeats the move. Other
keys are those of the pager, a search, for example, moves the cursor to the
match it goes to. Start the pager in cursor mode with :option:`--start-in
<kitty +kitten pager --start-in>`.

The keys above are the default ones, they can be changed in :file:`pager.conf`
with :code:`map --mode=cursor`, using the actions listed in the :ref:`keyboard
shortcuts <conf-kitten-pager-shortcuts>`. For example::

    # also move to the next word with z
    map --mode=cursor z cursor_word next
    # make j scroll, as it does outside cursor mode
    map --mode=cursor j no_op

The actions of shortcuts outside cursor mode can be mapped in cursor mode too.
A number typed before the key applies to whatever action it is mapped to.


.. _pager_commands:

Commands
-----------

Press :kbd:`:` to type a command, as in :program:`vim`. A command can be
shortened as in :program:`vim`, :kbd:`Tab` completes its name, and
:kbd:`Up` and :kbd:`Down` go through the commands typed before.

=====================================  =====================================
Command                                What it does
=====================================  =====================================
:code:`:number`                        Go to the line, or the percentage of the text with :code:`%`, such as :code:`:50%`
:code:`:$`                             Go to the last line
:code:`:h[elp]`                        Show the keyboard shortcuts and commands
:code:`:q[uit]`                        Quit
:code:`:w[rite] path`                  Save the text to the file, which must not exist, as :kbd:`s` does
:code:`:sa[ve] path`                   The same as :code:`:write`
:code:`:wq [path]`, :code:`:x[it]`     Quit, after saving to the file, if :code:`:wq` is given one, as the text cannot be changed
:code:`:p[age] number`                 Go to the page, counting from one
:code:`:sus[pend]`, :code:`:st[op]`    Suspend the pager, as :kbd:`ctrl+z` does
:code:`:se[t] wrap`                    Wrap lines, or with :code:`nowrap` cut them at the edge of the window, :code:`wrap!` switches between the two
:code:`:se[t] number`                  Show the numbers of lines, :code:`nonumber` and :code:`number!` as for :code:`wrap`, :code:`nu` for short
:code:`:n[ext]`                        Show the next file
:code:`:N[ext]`, :code:`:prev[ious]`   Show the previous file
:code:`:fir[st]`, :code:`:la[st]`      Show the first or last file
:code:`:e[dit] path`                   Show the file, after the file shown, or read the file shown again, without a path
:code:`:ar[gs]`                        List the files, with the one shown in brackets
:code:`:noh[lsearch]`                  Stop highlighting the matches of the search, until :kbd:`n` or :kbd:`N`
=====================================  =====================================


Using it instead of less
---------------------------

It has the functionality of :program:`less` that kitty needs, with options of
its own, which are not those of :program:`less`, though some have the same
letters. :option:`-F <kitty +kitten pager --quit-if-one-screen>` writes text
that fits in the window to the terminal as it is, rather than showing it,
:option:`--dump-on-exit=to-current <kitty +kitten pager --dump-on-exit>`
leaves the text paged through on the terminal after quitting, and :option:`-S <kitty +kitten pager
--chop-long-lines>` cuts long lines. So, for the output of git, for instance,
which is often short, use::

    git config --global core.pager 'kitten pager -F --dump-on-exit=to-current'

The major differences from :program:`less`:

* :kbd:`h` and :kbd:`l` scroll sideways, the help is on :kbd:`F1`
* :kbd:`y` copies the selection, rather than scrolling up, and :kbd:`v` starts
  selecting with the keyboard, rather than opening an editor
* :kbd:`Esc` clears the selection or the search, or quits
* :kbd:`:` types a command as in :program:`vim`, the commands of
  :program:`less` that start with :kbd:`:`, such as :code:`:n`, work, followed by
  :kbd:`Enter`
* The text of a search is found as it is, :kbd:`ctrl+r` makes it a regular
  expression, the other way round from :program:`less`
* A number typed before :kbd:`d`, :kbd:`u`, :kbd:`z` or :kbd:`w` is used
  once, it is not remembered
* The options are its own, :code:`LESS` in the environment is not read, and :option:`--dump-on-exit
  <kitty +kitten pager --dump-on-exit>` writes the text to the terminal after
  quitting, rather than not using the alternate screen


.. _pager_man:

Reading man pages
--------------------

To read man pages with the pager, set :code:`MANPAGER` in your shell's
startup file::

    export MANPAGER='kitten pager --role=man -o dark_man_bold_color=2 -o man_bold_color=2 -o dark_man_underline_color=3 -o man_underline_color=3'

The pager shows the bold and underlined text of man pages, both when
:program:`man` formats it with escape codes and, as on many systems, with the
backspaces of the printers of old, where a char typed over itself is bold and
over an underscore is underlined. The name of the page, such as
:code:`ls(1)`, is shown in the status line when :program:`man` gives it, as
:program:`man-db` does.

The references to other man pages, such as :code:`ls(1)`, are links, that are
opened in the pager, by clicking them or with :kbd:`o`, as other links are,
or with :kbd:`K` or :kbd:`ctrl+]` in :ref:`cursor mode <pager_cursor_mode>`,
which also open the page of the word at the cursor, when it is not a link.
The page is formatted by :program:`man` for the width of the window, and
:kbd:`ctrl+t` goes back to the page shown before, as in :program:`vim`.
Opening pages runs :program:`man`, so it is disabled in :ref:`secure mode
<pager_secure_mode>`, unless :code:`examine` is allowed.

When the window is resized, the pages are formatted again for the new width,
keeping the text at the top of the window in view. The page read from
:program:`man` is formatted again only when :program:`man` gives its name,
as :program:`man-db` does. Pages are not formatted again when :code:`MANWIDTH`
is set, as then :program:`man` uses that width.

:kbd:`alt+down` and :kbd:`alt+up` scroll to the next or previous section of
the page, showing its heading at the top of the window, and :kbd:`]]` and
:kbd:`[[` move to them in :ref:`cursor mode <pager_cursor_mode>`, as in
:program:`vim`. The headings of sections are the lines that start in the first
column, and those of subsections the lines indented by three spaces. In cursor
mode, :kbd:`[` and :kbd:`]` start those keys, rather than going to the
matching bracket, when showing man pages.

To show the bold and underlined text, such as the headings and the arguments of
commands, in colors, use the :opt:`man_bold_color
<kitten-pager.man_bold_color>` and :opt:`man_underline_color
<kitten-pager.man_bold_color>` options.


.. _pager_secure_mode:

Secure mode
--------------

As in :program:`less`, when :code:`LESSSECURE` is set in the environment, to
any value, such as :code:`LESSSECURE=1` as :program:`systemd` sets when it runs
the pager as root, the features that could be used to escape from the pager are
disabled. :code:`PAGERSECURE`, which is not specific to :program:`less`, can be
set instead, or as well, to the same effect. Their keys and commands show a
message instead, and are not listed in the help. The features, with the names :program:`less` gives them, are:

``shell``
    Running shell commands with :kbd:`!`

``pipe``
    Piping the text to a shell command with :kbd:`|`

``examine``
    Showing other files, or reading the file shown again, with :code:`:edit`,
    and opening the man pages of links to them, see :ref:`pager_man`.
    The files given on the command line can still be shown with :code:`:next`
    and the other commands that go through them.

``logfile``
    Saving the text to a file, with :kbd:`s`, :code:`:write`, :code:`:save` and
    :code:`:wq path`

``stop``
    Suspending the pager to the shell, with :kbd:`ctrl+z`, :code:`:suspend` and
    the :code:`SIGTSTP` signal

``osc8``
    Opening hyperlinks with the program of :option:`--open-link-with <kitty
    +kitten pager --open-link-with>`, they are opened by asking the terminal to
    open them instead

``lessopen``
    Running :program:`rsvg-convert` to show SVG images, they are shown as text
    instead, see :ref:`pager_image_files`

``lesskey``
    Running programs with :code:`geninclude` in :file:`pager.conf`,
    :file:`kitty.conf` and :option:`--override <kitty +kitten pager
    --override>`, the rest of their options are still used

:code:`LESSSECURE_ALLOW` can be set to a comma separated list of the names of
features, or abbreviations of them, that are not disabled, as in
:program:`less`. Names of features of :program:`less` that the pager does not
have are accepted, and names that are not known, or are the abbreviations of
more than one, are told of in the status line.


.. _scrollback_pager_features:

As the scrollback pager of kitty
-----------------------------------

It is the default :opt:`scrollback_pager` of kitty, which shows the scrollback,
and the output of commands, with it. kitty adds the options it needs to its
command line, those that are not in it already: :option:`--role=scrollback
<kitty +kitten pager --role>`, :option:`--wrap-markers <kitty +kitten pager
--wrap-markers>`, :option:`--live-input <kitty +kitten pager --live-input>` and
the line and cursor to start at, so options of your own can be added to it, for
instance::

    scrollback_pager kitten pager --chop-long-lines

Other pagers can tell kitty which of the features it gives the pager kitten
they support, with an argument such as
:code:`KITTY_PAGER_FEATURES=images,wrap-markers` in their command line, which
kitty removes from it. The pager kitten has all of them, unless its command
line lists them. The features are:

``images``
    The text places the images of the scrollback, with graphics commands that
    place the images by their ids, without transmitting their data, with the
    source rectangle of the image written in full. kitty copies the images to
    the screen of the window of the pager when the pager tells kitty that it
    is ready, by writing :code:`ESC P @kitty-overlay-ready| ESC \\` to the
    terminal, on the screen it then uses, so the pager must use the alternate
    screen from the start, if it uses it. kitty then also sends the pager a
    graphics command :code:`a=r` with a token as its payload, that the
    pager can use as the payload of :code:`a=r` commands, to read the data of
    the images. :option:`launch --stdin-add-image-placements` provides this
    to a program that is not run as the :opt:`scrollback_pager`.

``wrap-markers``
    Every row of the screen ends with a :code:`\\r`, followed by a :code:`\\n`
    if the row is not continued by the next one, as with :option:`launch
    --stdin-add-line-wrap-markers`, so that the pager can wrap the lines at
    the width of its window. INPUT_LINE_NUMBER and CURSOR_LINE then still count
    the rows of the screen.

``live``
    STDIN stays open while the pager runs, and kitty appends the lines the
    window gets to it, as they scroll into the scrollback, until either window
    is closed. The text then has the rows of the screen above the cursor only,
    the rows from that of the cursor are appended when they scroll into the
    scrollback, so INPUT_LINE_NUMBER can be the last line of the text, and
    there is no cursor. The text of the alternate screen is not live. kitty
    stops writing to a pager that does not read STDIN, once a lot is waiting to
    be written. With ``images``, the lines appended place their images too,
    which kitty copies to the screen of the pager before it writes them, and
    an image keeps the id the pager refers to it by.

``live-tail``
    As ``live``, but the text also has the rows of the screen, up to the
    cursor or the last row that is not blank, which change as the window gets
    output, and there is a cursor. They follow :code:`ESC P
    @kitty-pager-tail|start ESC \\`, which starts the tail of the text, that
    the pager is to remove when it reads :code:`ESC P @kitty-pager-tail|drop
    ESC \\`. kitty writes the drop, the lines that scrolled into the scrollback,
    the start and the rows of the screen, whenever they change. A row that the
    window pulls back from the scrollback to the screen, as when it gets
    taller, stays in the text as it was, and is not in the tail. The output of
    a command that is running, shown with :ac:`show_last_command_output` and
    the like, is live in the same way, until the command finishes, when kitty
    writes the drop and the rest of the output, and closes STDIN.

kitty sets :envvar:`KITTY_PAGER_PROVIDED` in the environment of the pager to
the features the text it is given has, separated by commas, as the images are
not in the text of the alternate screen, for instance.


.. _pager_configuration:

Configuration
------------------------

You can configure the colors, keyboard shortcuts and mouse actions of the
pager by creating a :file:`pager.conf` file in your :ref:`kitty config folder
<confloc>`. See below for the supported configuration directives.


.. include:: /generated/conf-kitten-pager.rst


.. include:: /generated/cli-kitten-pager.rst


Sample pager.conf
-----------------

You can download a sample :file:`pager.conf` file with all default settings and
comments describing each setting by clicking: :download:`sample pager.conf
</generated/conf/pager.conf>`.
