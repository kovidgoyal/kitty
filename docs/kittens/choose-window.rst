Select tabs and windows
=========================

.. only:: man

    Overview
    --------------


Switch to another tab or window by choosing it from thumbnails of the others,
in a popup floating over the current tab. Use the :ac:`select_tab` and
:ac:`select_window` actions, which you can map to shortcuts in
:file:`kitty.conf`::

    # Choose from the tabs in all OS windows
    map f1 select_tab
    # Choose from the windows in all tabs of all OS windows
    map f2 select_window

The tabs or windows are shown in the order in which they were last used, those
in the current OS window first. The current one is not shown. The previously
used one is selected initially, so pressing the shortcut followed by :kbd:`Enter` switches back and forth
between two tabs or windows.

Type to search. Titles, working directories and the command lines of running
programs are searched and when choosing a tab, those of all the windows in it.

Click on a tab or window to switch to it. When choosing a tab, clicking on one
of multiple windows in its thumbnail goes directly to that window.

The thumbnails show the tabs and windows as they were when the popup was opened,
they are not updated while it is open. To keep the popup fast, if you have a very
large number of tabs or windows, those not used for the longest time have no
thumbnails.

The placement and appearance of the popup can be changed, for example::

    map f1 select_tab --float-spec "size=60%x60% anchor=top offset=0,2"

To choose from the windows visible in the current tab, without a popup, see
:ac:`focus_visible_window`.


Configuration
------------------------

The keyboard shortcuts used in the popup can be changed by creating a
:file:`choose-window.conf` in your :ref:`kitty config folder <confloc>`. For
example, to use the :kbd:`Alt` key and the :program:`vim` movement keys::

    map alt+h next -1
    map alt+j next down
    map alt+k next up
    map alt+l next 1


.. include:: /generated/conf-kitten-choose_window.rst
