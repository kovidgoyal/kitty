.. _domains:

Domains
===============

.. versionadded:: 1.0.0

Normally, when kitty quits, all the programs running in it end. Programs run in
a *domain* are instead run by a small background process, the daemon of the
domain, so they keep running when kitty quits or crashes. The windows of these
programs work just like any other kitty window, they can be used in any tab, next
to windows that do not belong to a domain, with all of kitty's features.
kitty never uses domains unless you ask it to.

To run a program in a domain, use :option:`launch --domain`, for example, in
:file:`kitty.conf`::

    # Open a new window running the shell in the default domain
    map f1 launch --domain=local:
    # Run an editor in the domain named work, in a new tab
    map f2 launch --domain=local:work --type=tab vim

Later, use :ac:`connect_domain` to get the windows back, arranged as you left them::

    # Choose what to connect to from a list
    map f3 connect_domain
    # Connect to the domain named work
    map f4 connect_domain local:work

There is nothing to setup, the domain is started when it is first used and
goes away once all the programs in it have ended. Domains can be on computers running
Linux or macOS.

New windows that use the working directory of a window in a domain are created in
the same domain. This is the case for :ac:`new_window_with_cwd`,
:ac:`new_tab_with_cwd`, :ac:`new_os_window_with_cwd` and :option:`launch --cwd`
with :code:`current` and similar. Use ``launch --cwd=current --domain=!`` to
create a window that does not belong to a domain, instead.


Addresses
-------------

A domain is identified by its address, which is one of:

:code:`local:name`
    A domain on this computer. The name can be anything you like and can be left out, as in :code:`local:`.

:code:`unix:/path/to/socket`
    A domain on this computer that uses a UNIX socket at the specified path. Useful
    if you want to control where the socket is.

:code:`unix:@name`
    The same, using an abstract UNIX socket, which has no path. Only available on Linux.

:code:`ssh://[user@]host[:port][/name] [ssh options]`
    A domain on another computer, see :ref:`domain_ssh`.

Domains can be given names in :file:`kitty.conf` with the :opt:`domain` option::

    domain work local:my-work-projects
    map f2 launch --domain=work

Only programs run by your own user account can connect to your domains.


.. _domain_ssh:

Domains on other computers
----------------------------

Programs can be run in domains on any computer you can connect to with
:program:`ssh`. They keep running when the connection is lost or your own
computer is turned off. All the windows in a domain share a single connection.
For example, in :file:`kitty.conf`::

    domain server ssh://me@example.com
    # Everything after the first space is passed to ssh
    domain project ssh://example.com:2222/project -J jumphost -o Compression=yes
    map f6 launch --domain=server
    map f7 connect_domain project

The name after the host is that of the domain on the other computer, where it is
:code:`local:name`. Characters with a special meaning in URLs have to be
percent-encoded. The host can also be an alias from :file:`~/.ssh/config`, all the
settings there are used, as are those in :file:`ssh.conf`, see :doc:`/kittens/ssh`,
except for ``forward_remote_control``, ``delegate``, ``share_connections`` and those that
change how the window looks.

If :program:`ssh` needs a password, or wants to ask you something else, it does so
over the window that is connecting, only once for all the windows in the domain. When the connection
is lost, kitty connects again automatically, as long as nothing has to be asked. Otherwise, the
windows say so and you press :kbd:`Enter` in one of them to log in. Whatever you type while
there is no connection is discarded. A connection over which nothing arrives for 45 seconds is
considered to be lost, there is no need to setup keep alive messages for :program:`ssh`.

The other computer needs :program:`kitten` with support for domains, that
is, version 1.0.0 or newer. If there is none, it is installed the same way as by the ssh kitten, or if the
ssh kitten already installed an older one, that is updated. A :program:`kitten` you installed yourself is not changed.

.. note::
   Until version 1.0.0 is released, the :ref:`nightly build <nightly>` of :program:`kitten` is installed for domains.
   To get a newer nightly build later, run ``~/.local/share/kitty-ssh-kitten/kitty/bin/kitten update-self
   --fetch-version nightly`` on the other computer, followed by ``kitten domain upgrade`` with the same :program:`kitten`.

Programs are run with the environment of the other computer, as when logging in to it. Only the
variables set with :option:`launch --env` or ``env`` in :file:`ssh.conf` are added to it. The directory
to run them in, :option:`launch --cwd`, is also one on the other computer.

kitty remembers the domains in which it left programs running. They are in the list shown by
:ac:`connect_domain` and :ref:`kitty --resume <domain_resume>`, but are only connected to when you choose
them. If one of them no longer exists, use ``kitten domain forget``.


.. _domain_connecting:

Connecting to domains
-----------------------

The :ac:`connect_domain` action opens a window for every program running in the
domain, that is not already open in this kitty. The OS windows, tabs, layouts,
titles, etc. are the same as they were when the windows were last used.
The windows are always created in new OS windows. If nothing is
running in the domain, a shell is started in it.

The windows in a domain can be divided into groups, which can be connected to
separately. New windows are created in the group of the window their working
directory is taken from, otherwise in the default group. To create a group, connect to it::

    map f5 connect_domain work mail

Groups are unrelated to :doc:`sessions </sessions>`, which are files describing windows to
create. A group consists of windows that are running at present and exists for as long as there are any. See
:ref:`domain_session_files` for how to use domains and groups in session files.

To stop using a domain without quitting kitty, use :ac:`detach_domain`
or :ac:`detach_group`. These close the windows, leaving the programs in them running.

The windows of a group can only be used by a single kitty instance at a
time. When you connect to a group that is being used by another instance, you are asked if you
want to take control of it or only view it. Use ``connect_domain --take-control`` or
``connect_domain --read-only`` to not be asked.


.. _domain_read_only:

Read-only windows
-------------------

Any number of kitty instances can view a group, while one of them uses it. When an instance takes
control, the windows in the one that had it become read-only. Read-only windows show everything that
happens in the programs, but what you type is not sent to them. When you press a key in such a window, you are asked if you want
to take control. You can also use :ac:`take_control`. Closing a read-only window does not end its program.

The size of the screen is that of the window being used. If the read-only window is larger, the rest of it is blank. If it is
smaller, it shows only a part of the screen, following the cursor. Scrolling, selecting text, etc. work as usual, except that requests of the
programs, such as to change the clipboard or to show notifications, only have an effect in the kitty that has control.
A slow connection to a read-only window does not slow down the programs, some of the output is skipped instead.


.. _domain_resume:

Resuming when starting kitty
------------------------------

To start kitty with the windows from your domains instead of a new window, use :option:`kitty --resume`::

    # Whatever is running and not being used by another kitty
    kitty --resume
    # Only the domain named work
    kitty --resume work
    # Only the group named mail in it
    kitty --resume work mail

Any other options must come before the name of the domain.

Without a name, if there is a single group to resume, its windows are opened. If there are more, or there
are programs left running on :ref:`other computers <domain_ssh>`, you choose from a list. If there are none, kitty starts normally, so you can always start kitty this way. When you name
a domain that has nothing running in it, you can choose to retry or to start kitty normally. If
the only group it has is being used by another kitty instance, you are asked if you want to take control of it.
To not be asked, use :option:`kitty --take-control` or :option:`kitty --read-only`::

    kitty --resume --read-only work

Unlike :ac:`connect_domain`, this never starts programs in a domain. The :opt:`startup_session` and
:option:`kitty --directory` are used only when kitty starts normally. If :opt:`restore_session_after_logout` restores windows, that is done
first, and then whatever is still not open is resumed.

With :option:`kitty --single-instance`, the windows are opened in the already running kitty instance. Groups that
are already open in it are not considered, unless you name their domain, in which case the open windows are focused.


Closing windows
------------------

Closing a window or tab ends the programs running in it, just as it does for
windows that are not in a domain. Closing an OS window or quitting kitty,
leaves the programs in domains running. Therefore, these are not counted when kitty
asks for confirmation, see :opt:`confirm_os_window_close`.

If the connection to the daemon is lost, the window says so and is
connected again automatically, unless you have to log in for that. If you close
a window while there is no connection, its program is ended when kitty connects again. If kitty does not, for example because it
was the last window in the domain, the program keeps running, use :ac:`connect_domain` to get it back.

If a program ends while kitty is not connected, its window is kept. The next time you connect,
it shows the final output of the program and its exit code. Press :kbd:`R` to run the program again, in the same
window with the same environment and working directory it originally had, or :kbd:`Enter` to close the window.
Programs that were given input by kitty, for example with :option:`launch --stdin-source`, cannot be run again.


.. _domain_session_files:

Domains in session files
--------------------------

When you save a :doc:`session file </sessions>` with :ac:`save_as_session`, it records which windows are in domains.
When you load it, for example with :ac:`goto_session` or :option:`kitty --session`, every such window

* is connected to its program, if that is still running,
* shows how the program ended, if it ended while kitty was not connected,
* otherwise, runs the program in the domain, for example, because the computer was restarted or because the
  original window is already open in this kitty.

If the windows are being used by another kitty, they are :ref:`read-only <domain_read_only>` here, until you take control.

In session files you write yourself, use the ``domain`` keyword to run the programs in a tab in a domain::

    new_tab mail
    domain local:work mail
    launch mutt
    launch

This always runs new programs. To get back the windows of a domain, use :ac:`connect_domain` or :ref:`kitty --resume <domain_resume>`.


Managing domains
-------------------

To see what is running in your domains, use::

    kitten domain ls

For :ref:`domains on other computers <domain_ssh>`, specify the domain, as in ``kitten domain
ls server``, as otherwise they are not connected to. This shows the domains and the windows in them, along with the id of
every window. To end programs, use::

    # End everything running in the domain
    kitten domain kill local:work
    # End only the program in a single window
    kitten domain kill --window=4J7QXK2M local:work

Domains keep running when you update kitty. The first time a newer version of kitty connects to a domain
that nothing else is connected to, the daemon of the domain is replaced with the one from the new version. The programs
in it keep running and are not affected in any way. This also works for :ref:`domains on other computers <domain_ssh>`,
when the :program:`kitten` there is updated. To do it yourself, for example, when the domain is always
in use, run::

    # All domains running on this computer
    kitten domain upgrade
    # Only the domain named work
    kitten domain upgrade local:work

The windows in kitty are then briefly disconnected and connect again on their own. If the new version cannot
be used for some reason, the domain continues to use the old one.

From within kitty, use :code:`domain:` to :ref:`match <search_syntax>` the
windows belonging to a domain, for example::

    kitten @ focus-window --match domain:work

To show the domain of the active window in the tab bar use :code:`{domain}` in
:opt:`tab_title_template`.


Things to know
-----------------

* On Linux systems using systemd, all the processes of a user can be killed when the user
  logs out, including the daemons of domains. To prevent that run: ``loginctl enable-linger``. For domains on other
  computers, run it there.

* The environment variables :envvar:`KITTY_PID` and :envvar:`KITTY_WINDOW_ID` are not set
  for programs run in a domain, since they can outlive the kitty instance that started them. Instead,
  :envvar:`KITTY_DOMAIN` is set to the address of the domain, :envvar:`KITTY_DOMAIN_WINDOW` to the
  id of the window in it and :envvar:`KITTY_DOMAIN_PID` to the process id of its daemon.

* :doc:`Remote control <remote-control>` and the :doc:`ssh kitten </kittens/ssh>` work in domains. When kitty
  is listening on a socket, :envvar:`KITTY_LISTEN_ON` is set to a socket of the domain, that connects to
  whichever kitty is using the domain at the time. This is not available in domains on other computers. Remote control passwords work only with the kitty instance that
  started the program.
