.. _domains:

Domains
===============

.. versionadded:: 1.0.0

.. note::

   This feature is under development. Currently, programs keep running when
   kitty quits, but kitty cannot yet re-connect to them afterwards.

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

There is nothing to setup, the domain is started when it is first used and
goes away once all the programs in it have ended.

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

Domains can be given names in :file:`kitty.conf` with the :opt:`domain` option::

    domain work local:my-work-projects
    map f2 launch --domain=work

Only programs run by your own user account can connect to your domains.


Closing windows
------------------

Closing a window or tab ends the programs running in it, just as it does for
windows that are not in a domain. Closing an OS window or quitting kitty,
leaves the programs in domains running. Therefore, these are not counted when kitty
asks for confirmation, see :opt:`confirm_os_window_close`.

If the connection to the daemon is lost, the window says so and is
connected again automatically. If another kitty starts using the windows of
the domain, press :kbd:`Enter` in any of them to take them back.


Managing domains
-------------------

To see what is running in your domains, use::

    kitten domain ls

This shows the domains and the windows in them, along with the id of
every window. To end programs, use::

    # End everything running in the domain
    kitten domain kill local:work
    # End only the program in a single window
    kitten domain kill --window=4J7QXK2M local:work

From within kitty, use :code:`domain:` to :ref:`match <search_syntax>` the
windows belonging to a domain, for example::

    kitten @ focus-window --match domain:work

To show the domain of the active window in the tab bar use :code:`{domain}` in
:opt:`tab_title_template`.


Things to know
-----------------

* On Linux systems using systemd, all the processes of a user can be killed when the user
  logs out, including the daemons of domains. To prevent that run: ``loginctl enable-linger``.

* The environment variables :envvar:`KITTY_PID` and :envvar:`KITTY_WINDOW_ID` are not set
  for programs run in a domain, since they can outlive the kitty instance that started them. Instead,
  :envvar:`KITTY_DOMAIN` is set to the address of the domain, :envvar:`KITTY_DOMAIN_WINDOW` to the
  id of the window in it and :envvar:`KITTY_DOMAIN_PID` to the process id of its daemon.

* :doc:`Remote control <remote-control>` and the :doc:`ssh kitten </kittens/ssh>` work in domains. When kitty
  is listening on a socket, :envvar:`KITTY_LISTEN_ON` is set to a socket of the domain, that connects to
  whichever kitty is using the domain at the time. Remote control passwords work only with the kitty instance that
  started the program.
