Persistent windows, no multiplexer needed
============================================

| Quit kitty or lose your SSH connection and your programs keep running, a keypress brings them back.
| Unlike with :program:`tmux`, they are in native kitty windows, so every kitty feature just works.

.. versionadded:: 1.0.0


.. _domain_quickstart:

Quick start
--------------

There is nothing to install or configure. Run:

.. code-block:: sh

    # On this computer
    kitty +connect local:
    # On another computer, over SSH
    kitty +connect ssh://me@example.com
    # In a container
    kitty +connect podman://my-container

A kitty window opens, with a shell in it. Run something, quit kitty, then run the
same command again: everything is back and still running.

The programs are run in a *domain*, identified by its :ref:`address
<domain_addresses>`. A small background process, the *daemon* of the domain, is
started when it is needed and exits once all the programs in it have ended. For
other computers, see :ref:`domain_ssh`, for containers, :ref:`domain_containers`.

To give domains short names, add the following to :file:`domains.conf`, in the
kitty config directory:

.. code-block:: conf

    alias work local:work
    alias server ssh://me@example.com

To connect to them and have new windows/tabs open in the current domain, add the
following to :file:`kitty.conf`:

.. code-block:: conf

    # Open the windows in a domain, or a shell if there are none
    map f1 connect_domain work
    map f2 connect_domain server
    # Open new windows and tabs in the same domain and directory as the current window
    map kitty_mod+enter new_window_with_cwd
    map kitty_mod+t new_tab_with_cwd

Instead of re-binding the shortcuts, you can set :opt:`new_windows_inherit`. Then
the default shortcuts, the new tab button, and so on, open windows in the current
domain, though not in the current directory:

.. code-block:: conf

    new_windows_inherit domain

The names work on the command line too, as in ``kitty +connect work`` or, inside a kitty
that is already running, ``kitten domain connect work``.


Why not use a terminal multiplexer?
--------------------------------------

A terminal multiplexer is a terminal running inside your terminal. Everything
your programs output is interpreted by it and then drawn again for the real
terminal, so whatever it does not understand is lost or broken. With domains,
kitty gets the output of your programs unmodified. The daemon only keeps track
of state so that it can be restored later, it does not re-interpret escape
codes for the terminal.

* **Everything works**: :doc:`images </graphics-protocol>`, :doc:`all keyboard
  shortcuts </keyboard-protocol>`, :doc:`text in different sizes
  </text-sizing-protocol>`, :doc:`notifications </desktop-notifications>`, the
  clipboard, :doc:`shell integration </shell-integration>` and whatever is added
  to kitty next.
* **Speed**: a multiplexer has to process all output and then draw it again,
  which is costly. For example, :ref:`running tmux makes alacritty more than
  five times slower <throughput_table>`. The daemon of a domain also has to
  process the output, so domains are not free, but they cost much less. In the
  :ref:`same benchmarks <throughput_table>`, with a domain on the local computer,
  kitty in a domain is a little over one and a half times slower than without
  one, and about seven times faster than kitty running tmux.
* **Nothing new to learn**: the windows are normal kitty windows. The shortcuts,
  :doc:`layouts </layouts>`, tabs, mouse, scrollback and search you already use
  work in them. There is no prefix key and no second status bar or configuration
  file.
* **Mix and match**: windows from this computer, from several servers and from
  no domain at all can be next to each other in the same tab.
* **One connection per server**: all the windows in a domain share it, you log
  in once and it is restored automatically.
* **Updates without restarts**: programs keep running when kitty, including the
  daemon, :ref:`is updated <domain_managing>`.

As with a multiplexer, programs do not survive
a restart of the computer they are running on, but :ref:`session files
<domain_session_files>` can run them again.

Coming from tmux? See :ref:`domain_tmux`.


Running programs in a domain
--------------------------------

kitty never uses domains unless you ask it to. There are several ways to do
that:

:ref:`kitty +connect <domain_connect_cli>`
    Starts kitty :ref:`connected to a domain <domain_connect_cli>`.

:ac:`connect_domain`
    Opens the windows in a domain, or a shell if nothing is running in it.

``kitten domain connect``
    The same as :ac:`connect_domain`, but typed at a shell prompt, see
    :ref:`domain_connect_command`.

:option:`launch --domain`
    Runs any program in a domain. The window can be anywhere, including next to
    windows that are not in the domain:

    .. code-block:: conf

        # Open a new window running the shell in the domain named work
        map f3 launch --domain=work
        # Run an editor in the default domain of this computer, in a new tab
        map f4 launch --domain=local: --type=tab vim

New windows that use the directory of the current window
    These are created in the same domain as the current window. The actions
    :ac:`new_window_with_cwd`, :ac:`new_tab_with_cwd` and
    :ac:`new_os_window_with_cwd` do this, as does :option:`launch --cwd` with
    :code:`current` and similar. For a window that is not in a domain, they work
    as they always have. Use ``launch --cwd=current --domain=!`` to create a
    window that does not belong to the domain, instead.

Other new windows, tabs and OS windows
    By default, the default shortcuts, such as :sc:`new_window`, do not use a
    domain. To have them open windows in the domain of the current window, add
    ``new_windows_inherit domain`` to :file:`kitty.conf`, see
    :opt:`new_windows_inherit`.

Session files
    See :ref:`domain_session_files`.


.. _domain_addresses:

Addresses
^^^^^^^^^^^^^

A domain is identified by its address, which is one of:

:code:`local:name`
    A domain on this computer. The name can be anything you like and can be left
    out, as in :code:`local:`.

:code:`ssh://[user@]host[:port][/name] [ssh options]`
    A domain on another computer, see :ref:`domain_ssh`.

:code:`podman://[user@]container[/name] [podman options]`
    A domain in a container, see :ref:`domain_containers`. Use ``docker://``,
    ``distrobox://`` or ``toolbox://`` for containers managed by those.

:code:`k8s://pod[/name] [kubectl options]`
    A domain in a Kubernetes pod, see :ref:`domain_kubernetes`.

:code:`incus://[user@][remote:]instance[/name] [incus options]`
    A domain in an Incus instance, see :ref:`domain_incus`. Use ``lxd://`` for
    LXD.

:code:`exec:name command`
    A domain in any other place in which the command can run programs, see
    :ref:`domain_exec`.

:code:`unix:/path/to/socket`
    A domain on this computer that uses a UNIX socket at the specified path.
    Useful if you want to control where the socket is.

:code:`unix:@name`
    The same, using an abstract UNIX socket, which has no path. Only available
    on Linux.

.. _domain_aliases:

Aliases
^^^^^^^^^^^^^

An ``alias`` line in :ref:`domains.conf <domain_config>` gives an address a short
name, that you can then use instead of it everywhere, such as in
:option:`launch --domain` and on the command line. It is followed by the name,
which cannot contain colons or spaces, and the address:

.. code-block:: conf

    alias work local:my-work-projects
    alias shared unix:~/.shared-domain
    alias server ssh://user@example.com -o Compression=yes
    alias dev podman://my-container

Domains with different addresses are entirely separate, each with its own
daemon. Only programs run by your own user account can connect to your domains.


.. _domain_connecting:

Getting the windows back
----------------------------

From a running kitty
^^^^^^^^^^^^^^^^^^^^^^^^

The :ac:`connect_domain` action opens a window for every program in the domain
that is not already open in this kitty. The windows are created in new OS
windows and have the same tabs, layouts, sizes and titles they had when last
used. Without arguments, you choose from a list of what is running:

.. code-block:: conf

    map f5 connect_domain


.. _domain_connect_command:

From a shell prompt
^^^^^^^^^^^^^^^^^^^^^^^^

To connect to a domain from inside a running kitty, without needing a shortcut or
starting another kitty, run:

.. code-block:: sh

    kitten domain connect ssh://me@example.com
    # The group named mail in the domain named work
    kitten domain connect work mail
    # Choose from a list
    kitten domain connect

This does the same as :ac:`connect_domain`. It works only on the computer kitty is
running on, not, for example, over SSH.

As connecting to a domain can run commands, a program that uses this has to prove
that it could do so anyway, by briefly creating a file in the :ref:`kitty config
folder <confloc>`. Programs in a sandbox or a container, that cannot write there, cannot use
this to escape from it. So the command does not work if your config folder is read-only,
or if kitty was started with ``--config=NONE``, as it then does not run
anything from there. Use :ac:`connect_domain` instead.


.. _domain_connect_cli:

When starting kitty
^^^^^^^^^^^^^^^^^^^^^^

Use ``kitty +connect``, to start kitty with the windows from your domains instead
of a new window:

.. code-block:: sh

    # Whatever is running and not being used by another kitty
    kitty +connect
    # The domain named work
    kitty +connect work
    # The group named mail in it
    kitty +connect work mail

On macOS, if kitty was started with :code:`+connect`, clicking its Dock icon
after all its OS windows have been closed connects again, to get back the windows.
:code:`--take-control` is not repeated, so windows that another kitty is using by
then are not taken from it, and :code:`--type=start-only` gets back the programs it
started instead of starting more. This applies only to the command kitty was
started with, not to ones run later using :option:`kitty --single-instance`.

All the other :doc:`options of kitty </invocation>` can be used as well, before or
after the name of the domain, except :option:`kitty --hold` and
:option:`kitty --exit-code-from-first-window`. For example:

.. code-block:: sh

    kitty +connect work --single-instance --start-as=maximized

When you name a domain, this does the same as :ac:`connect_domain`: the windows
of the running programs are opened, and if there are none, a shell is started.
Windows that are being used by another kitty are opened :ref:`read-only
<domain_read_only>`, unless you use :option:`kitty +connect --take-control`. If the domain
cannot be connected to, you can choose to retry or to start kitty normally.

Without a name:

* If there is a single :ref:`group <domain_groups>` to connect to, its windows
  are opened.
* If there are more, or there are programs left running on :ref:`other computers
  <domain_ssh>` or in :ref:`containers <domain_containers>`, you choose from a list.
* If there are none, kitty starts normally. So you can always start kitty this
  way, for example, from your desktop.

Use :option:`kitty +connect --type` to change this behavior:

``auto``
    The default, described above.

``resume-only``
    Never start programs. If nothing is running in the domain you name, you can
    choose to retry or to start kitty normally.

``start-only``
    Start a new shell in the domain, without opening the windows of the programs
    already running in it. A name is required. If the group is being used by
    another kitty, you are asked before taking control of it.

.. _domain_connect_session:

To set up a project the first time and get it back afterwards, combine a domain
with a :doc:`session file </sessions>`:

.. code-block:: sh

    kitty +connect server --session project.session

If nothing is running in the domain, or in the group you name, the windows of the
session are created in it, instead of a single shell. Otherwise, the session is
ignored, even if it was changed or some of its windows have been closed since.
With ``start-only`` it is always used.

All the windows are in the domain, except those for which the file says
otherwise, with the ``domain`` keyword or :option:`launch --domain`. Use
``launch --domain=!`` for a window on this computer. For domains on other
computers or in containers, the programs and :option:`launch --cwd` are those
of that computer or container and ``cd`` has no effect.

Without the name of a domain, the session is used only when kitty starts
normally, and is not run in a domain. The :opt:`startup_session` is likewise
used only when kitty starts normally.

If :opt:`restore_session_after_logout` restores windows, that is done first, and
then whatever is still not open is connected to. With :option:`kitty
--single-instance`, the windows are opened in the already running kitty. Without
a name, groups that are already open in it are not considered. When you name
their domain, the open windows are focused.


Command line reference
^^^^^^^^^^^^^^^^^^^^^^^^^

.. program:: kitty +connect

.. include:: ../generated/cli-kitty-connect.rst

.. program:: kitty


.. _domain_closing:

What happens to a program when...
------------------------------------

.. list-table::
   :header-rows: 1
   :widths: 40 60

   * - When
     - The program
   * - You quit kitty, close an OS window, or kitty crashes
     - keeps running
   * - You use :ac:`detach_domain` or :ac:`detach_group`
     - keeps running, only the windows are closed
   * - The connection to another computer is lost
     - keeps running, kitty connects again
   * - kitty is updated
     - keeps running
   * - You close its window or tab
     - ends, just as for windows that are not in a domain
   * - You close a :ref:`read-only <domain_read_only>` window
     - keeps running
   * - You use ``kitten domain kill``
     - ends
   * - The computer it is running on is restarted
     - ends, use :ref:`session files <domain_session_files>` to run it again
   * - The container it is running in is stopped
     - ends
   * - You log out of the computer it is running on
     - depends on the system, see :ref:`below <domain_logout>`

Since they keep running, programs in domains are not counted when kitty asks for
confirmation before quitting, see :opt:`confirm_os_window_close`.

**If a program ends while kitty is not connected**, its window is kept. The next
time you connect, it shows the final output of the program and its exit code.
Press :kbd:`R` to run the program again in the same window, with the environment
and working directory it originally had, or :kbd:`Enter` to close the window.
Programs that were given input by kitty, for example with :option:`launch
--stdin-source`, cannot be run again.

**If you close a window while there is no connection**, its program is ended
when kitty connects again. If kitty does not, for example, because it was the
last window in the domain, the program keeps running. Use :ac:`connect_domain`
to get it back.


.. _domain_ssh:

Domains on other computers
----------------------------

Programs can be run in domains on any Linux or macOS computer you can connect to
with :program:`ssh`. Everything after the first space in the address is passed
to :program:`ssh`, for example:

.. code-block:: conf

    domain server ssh://me@example.com
    domain project ssh://example.com:2222/project -J jumphost -o Compression=yes

The host can also be an alias from :file:`~/.ssh/config`. All the settings there
are used, as are those in :file:`ssh.conf`, see :doc:`the ssh kitten
</kittens/ssh>`, except for ``forward_remote_control``, ``delegate``,
``share_connections`` and those that change how the window looks, for which see
:ref:`domain_config`. Files are copied with ``copy`` only when you connect, not
when kitty connects again on its own.

The name after the host is that of the domain on the other computer, where it is
:code:`local:name`. So when you are sitting at that computer, you can use the
same domain without :program:`ssh`. Characters with a special meaning in URLs
have to be percent-encoded.

Logging in
    If :program:`ssh` needs a password, or wants to ask you something else, it
    does so over the window that is connecting, only once for all the windows in
    the domain.

Losing the connection
    kitty connects again automatically, as long as nothing has to be asked. If
    you do have to log in, the windows say so and you press :kbd:`Enter` in one
    of them. Whatever you type while there is no connection is discarded. A
    connection over which nothing arrives for 45 seconds is considered to be
    lost, there is no need to setup keep alive messages for :program:`ssh`.

What is needed on the other computer
    Only :program:`kitten`, version 1.0.0 or newer. If there is none, it is
    installed the same way as by the ssh kitten. A :program:`kitten` you
    installed yourself is not changed.

Environment and working directory
    Programs are run with the environment of the other computer, as when logging
    in to it. Only the variables set with :option:`launch --env` or ``env`` in
    :file:`ssh.conf` or :ref:`domains.conf <domain_config>` are added to it. The directory to run them in,
    :option:`launch --cwd`, is also one on the other computer.

kitty remembers the domains in which it left programs running. They are in the
lists shown by :ac:`connect_domain` and ``kitty +connect``,
but are only connected to when you choose them. If one of them no longer exists,
use ``kitten domain forget``.


.. _domain_versions:

Updates and different versions
^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^

The two computers do not need to have the same version of kitty. You can update
either of them at any time, without ending the programs in your domains. On the
other computer there are two things that have a version: the :program:`kitten`
installed there and the daemon of the domain, which keeps running, using the
version it was started with, until it is replaced.

Updating kitten
    When connecting, a :program:`kitten` installed by the ssh kitten that is
    older than your kitty is updated. If that fails, the old one is used and the
    update is tried again a day later. A :program:`kitten` you installed
    yourself is never changed, update it the same way you installed it. It is
    preferred, if it is in :envvar:`PATH`, unless it is older than your kitty
    and the one installed by the ssh kitten is newer than it. Nothing is ever
    downgraded automatically.

Replacing the daemon
    The first time a newer :program:`kitten` connects to a domain that nothing
    else is connected to, the daemon is replaced with the one from that version.
    The programs in the domain keep running. If the new version cannot be used
    for some reason, the old daemon continues to run. While the domain is always
    in use, for example, by a kitty on another of your computers, the daemon is
    not replaced. To do it anyway, run ``kitten domain upgrade`` on the other
    computer, with the newer :program:`kitten`. The one installed by the ssh
    kitten is at :file:`~/.local/share/kitty-ssh-kitten/kitty/bin/kitten`. The
    windows are then briefly disconnected and connect again on their own.

When the domain is older than your kitty
    You are notified. Everything continues to work, except for features of your
    kitty that need support from the daemon, which are not available in the
    windows of that domain. Update :program:`kitten` on the other computer, if
    that did not happen automatically, and replace the daemon, as above.

When the domain is newer than your kitty
    It continues to work with your kitty. Update kitty to use what has been
    added since.

In the rare case that the two versions are too far apart to work together at
all, connecting fails with an error that says which of the two computers to
update.

.. note::
   Until version 1.0.0 is released, the :ref:`nightly build <nightly>` of
   :program:`kitten` is installed for domains. Different nightly builds can have
   the same version number, so a newer one is not used automatically. To get
   one, run these on the other computer:

   .. code-block:: sh

       cd ~/.local/share/kitty-ssh-kitten/kitty/bin
       ./kitten update-self --fetch-version nightly
       ./kitten domain upgrade


.. _domain_containers:

Domains in containers
------------------------

Programs can be run in domains in Linux containers managed by :program:`podman`,
:program:`docker`, :program:`distrobox` or `Toolbx <https://containertoolbx.org/>`__.
They keep running for as long as the container does. For example:

.. code-block:: conf

    domain dev podman://my-container
    domain web docker://www-data@web-server
    domain box distrobox://fedora
    domain tools toolbox://fedora-toolbox-43

Everything after the first space in the address is passed as options to
:program:`podman`, :program:`docker`, :program:`distrobox enter` or
:program:`toolbox` (before its ``run`` command), for example:

.. code-block:: conf

    # A container managed by docker on another computer
    domain web docker://web-server --context production

As for :ref:`other computers <domain_ssh>`, the name after the container is that
of the domain in it, programs use the environment and directories of the
container, kitty remembers the containers in which it left programs running and
connects again automatically if the connection is lost.

Which user
    Programs are run as the default user of the container, unless you specify
    another one in the address. For :program:`distrobox` and :program:`toolbox` it
    is always your own user and shells are login shells, as with
    :program:`distrobox enter` and :program:`toolbox enter`. If your shell is
    not installed in the container, :program:`bash` is used. In other
    containers they are not, as login shells would discard the
    :envvar:`PATH` of the image.

Starting the container
    A container that is not running is started when you connect to a domain in it
    or open a window in it, but never when kitty connects again on its own.
    Containers are never created. If the main program of a container ends
    immediately when there is nothing to interact with, the container cannot be
    used.

What is needed in the container
    Only a shell, :program:`sh`, with the usual utilities, such as those from
    :program:`busybox`, and a directory from which programs can be run: the home
    directory, :file:`/var/tmp` or :file:`/tmp`. There is no need for a network
    or for :program:`kitten` in the image. kitty copies its own
    :program:`kitten` into the container. If that does not work there, for example,
    because the container uses a different C library, a statically linked one is
    downloaded, once, to this computer and copied, instead.

Containers that share your home directory
    The domains in them are separate from those on this computer, even if they
    have the same name.


.. _domain_kubernetes:

Domains in Kubernetes pods
-------------------------------

Programs can be run in domains in pods, using :program:`kubectl`. They keep
running for as long as the container in the pod does. For example:

.. code-block:: conf

    domain web k8s://web-0
    domain api k8s://api-7d4b9 --context production --namespace backend -c server

Everything after the first space in the address is passed as options to
:program:`kubectl exec`. Use ``-c`` to choose the container in a pod that has
several, otherwise its default one is used. Programs run as the user of the container and no other can be specified.

Only pods that are running can be used, they are never created. What is needed
in the container is the same as for :ref:`other containers <domain_containers>`,
which means that images without a shell cannot be used. The domain is gone when
its pod is deleted or replaced, together with the programs in it.

kitty remembers the pods in which it left programs running. It forgets one
without options in its address when there is no longer a pod with that name, which
is looked for in the current context and namespace of :program:`kubectl`. If you
switch between those, specify ``--context`` and ``--namespace`` in the address.


.. _domain_incus:

Domains in Incus and LXD instances
--------------------------------------

Programs can be run in domains in instances managed by `Incus
<https://linuxcontainers.org/incus/>`__ or `LXD <https://canonical.com/lxd>`__.
For example:

.. code-block:: conf

    domain web incus://web
    domain dev lxd://alice@dev
    domain remote incus://me@my-server:build --project ci

Everything after the first space in the address is passed as options to
:program:`incus` or :program:`lxc`, before the ``exec`` command. The instance can
be preceded by the name of the server it is on, as known to those programs.

Programs are run as root, unless the name of another user is specified, in which
case :program:`su` in the instance is used to switch to that user. Shells are
login shells. An instance that is not running is started when you connect to it,
as with :ref:`containers <domain_containers>`, and what is needed in it is the
same. Instances are never created. Virtual machines take a while to boot, so
connecting just after one was started can fail.

kitty remembers the instances in which it left programs running. It forgets one
without options or a server in its address when it is not running or there is no
longer an instance with that name, which is looked for in the current server and
project. If you switch between those, specify them in the address.


.. _domain_exec:

Anything else
^^^^^^^^^^^^^^^^^^

Use :code:`exec:` for anything that has a command to run programs in it, for example:

.. code-block:: conf

    domain root-dev exec:root-dev sudo podman exec -i dev
    domain nsenter exec:ns sudo nsenter --target 1234 --all
    domain remote-dev exec:remote-dev ssh me@example.com podman exec -i dev

The name comes first, followed by the command. kitty adds :code:`sh` to the end
of the command and runs it, without using a shell. The command must connect its
STDIN and STDOUT to that :code:`sh` without changing the data, so do not use
options that allocate a terminal, such as :code:`-t`. If it asks
for a password using its terminal, as :program:`sudo` and :program:`ssh` do, that
is shown in the window that is connecting. The requirements are the same as for
containers, except that nothing is started for you.


.. _domain_config:

Settings for domains
-----------------------------------

Settings for domains, such as the files to copy to them and the colors of their
windows, are specified in :file:`domains.conf`, in the kitty config directory.
For example:

.. code-block:: conf

    alias server ssh://me@prod.example.com

    domain server ssh://*@*.corp.example.com
    color_scheme Red Alert
    copy .vimrc .config/nvim

    domain dev podman://*
    shell_integration no-cursor
    login_shell zsh
    env EDITOR=vim
    cwd ~/project
    color_scheme_dark Solarized Dark
    color_scheme_light Solarized Light
    copy --dest .bashrc dotfiles/container-bashrc

A ``domain`` line starts the settings for the domains that match it. It is
followed by one or more patterns, in which ``*`` matches anything and ``?`` any
single character. They are matched against the :ref:`aliases <domain_aliases>` of
the domain and its address, with and without what
follows the first space in it. An address without a user, such as
``ssh://prod.example.com``, does not match ``ssh://*@prod.*``, as no user is
filled in. Note that ``*`` matches dots as well, so ``ssh://*@prod.*`` also
matches ``ssh://me@prod.attacker.net``. As with :file:`ssh.conf`, only the last block
that matches is used, and the settings before the first ``domain`` line are for
domains that match none. ``alias`` lines can be anywhere, they are not part of
any block. :ref:`include <include>` can be used. After changing
the file, :sc:`reload the config <reload_config_file>`.

``allow_remote_control``
    Set to ``yes`` to allow all windows in the domain to use remote control, see
    :ref:`domain_allow_remote_control`. The default is ``no``.

``copy``
    Copy files to the computer or container of the domain, with the same syntax
    as :opt:`copy of the ssh kitten <kitten-ssh.copy>`. Files are copied when
    you connect to the domain, not when kitty connects again on its own, after
    losing the connection, nor when you open more windows in a domain that is
    already connected. They replace the files that are there. This has no effect
    for ``local:`` and ``unix:`` domains. For ssh domains, the files from
    :file:`ssh.conf` are copied as well. In containers, :program:`tar` is needed.
    Nothing is copied into a home directory that a container shares with this
    computer, as :program:`distrobox` does by default and :program:`toolbox`
    always does, since that would change
    your files here. To find out if it is shared, a temporary file is created in
    your home directory. In :program:`distrobox` containers, nothing is copied
    into your home directory, :file:`/tmp`, :file:`/run/host`,
    :file:`/run/user`, :file:`/dev` and the directories for mounts either, even when the container has a home of its own.
    The same applies to :program:`toolbox` containers, which also share some
    directories in :file:`/run` and :file:`/var` with this computer, into which
    nothing is copied either.
    Other directories of this computer that are mounted in a container are not
    detected, so do not copy into them. What cannot be copied is skipped and you
    are notified.

The following settings are about the programs run in the domain. They have no
effect for ``local:`` and ``unix:`` domains. Changes apply to the windows
opened after reloading the config, programs that are already running are not
affected. For ssh domains, the ``shell_integration``, ``login_shell``, ``env``
and ``cwd`` settings in :file:`ssh.conf` work the same way, with those in
:file:`domains.conf` taking precedence.

``shell_integration``
    The :ref:`shell integration <shell_integration>` of shells, with the same
    values as :opt:`shell_integration`. The default is ``inherited``, which
    means use the value from :file:`ssh.conf`, for ssh domains, and otherwise
    that from :file:`kitty.conf`.

``login_shell``
    The shell to run. By default, it is the login shell of the user. ``$NAME``
    and ``${NAME}`` are replaced by the values of environment variables in the
    domain.

``env``
    Set an environment variable, with the same syntax as :opt:`env of the ssh
    kitten <kitten-ssh.env>`. It can be specified multiple times. Variables set
    with :option:`launch --env` take precedence. They are set for the programs
    in windows, not for the daemon.

``cwd``
    The directory to run programs in, when none is specified, for example, with
    :option:`launch --cwd`. Environment variables in it are expanded and
    relative paths are relative to the home directory. It is ignored if there is
    no such directory.

``color_scheme``, ``color_scheme_dark``, ``color_scheme_light``, ``color_scheme_no_preference``
    The colors of the windows in the domain, with the same syntax as
    :opt:`color_scheme of the ssh kitten <kitten-ssh.color_scheme>`. They apply
    to every kind of domain. They take precedence over the colors from
    :file:`kitty.conf`, themes and :code:`kitten @ set-colors --configured`, while
    colors from :option:`launch --color`, the ssh kitten, ``set-colors`` without
    ``--configured`` and those set by programs take precedence over them.
    Overlays show the colors of the window they are over, when they copy its
    colors. Otherwise, :option:`launch --copy-colors` does not copy them into
    windows that are not in the domain. The
    ``color_scheme`` settings in :file:`ssh.conf` are not used for domains.


.. _domain_files:

Opening files
^^^^^^^^^^^^^^^^^^

Clicking on a link to a file, such as the ones output by ``ls --hyperlink=auto``,
or on a ``file://`` URL, in a domain that is in a container or on another
computer, opens the :doc:`remote file kitten </kittens/remote_file>` to edit,
open or save the file. For domains that use ssh, it connects with the options in
the address of the domain and can also open the file in an editor on the other
computer. The same is true for the history of such windows, and
for paths chosen with the :doc:`hints kitten </kittens/hints>`, where relative
paths need :ref:`shell integration <shell_integration>` to know the current
directory.

.. _domain_remote_control:

Remote control
-----------------

Programs in a domain can use :doc:`remote control </remote-control>`, wherever
the domain is. :envvar:`KITTY_LISTEN_ON` is set to a socket of the domain, which
passes on the commands to whichever kitty is using the window at the time, over
the existing connection. So it works even for programs that have no access to the
terminal, such as editor plugins, and it does not matter if kitty itself is
listening on a socket. When no kitty is using the window, commands fail with an
error.

It is kitty that decides which commands to allow, the domain has no say in it:

* Commands are treated as if they had been sent via the terminal of the window, even
  when the socket is used. So they need :opt:`allow_remote_control`, a
  :opt:`remote_control_password` or a window created with
  :option:`launch --allow-remote-control`.
* For domains on this computer, commands sent using the socket are also allowed
  if they would be on the socket kitty listens on, see :opt:`listen_on`, as programs could
  use that as well.
* Windows created using :option:`launch --allow-remote-control`, and its
  passwords, can still use remote control when kitty, on the same computer,
  connects to them again. This lasts until the window is closed or its program
  ends. ``kitten domain ls`` shows which windows can do this and ``kitten domain
  forget`` removes the permission, for all windows in a domain, once kitty next connects to them.
* Remote control passwords work with whichever kitty is using the window, no
  matter which one started the program, as :envvar:`KITTY_PUBLIC_KEY` is that of
  its group in the domain. This includes programs run inside :doc:`the ssh kitten
  </kittens/ssh>`, in a container or as another user.
* Read-only windows cannot control the kitty they are in.

The socket is removed when the window is closed. Programs that keep running in the
background after that cannot use it. It is in the cache directory of kitty. On Linux, if the path to that is too
long for a socket, an abstract socket is used instead, which :opt:`cannot be forwarded
<kitten-ssh.forward_remote_control>` by the ssh kitten.

.. _domain_allow_remote_control:

Allowing it for all windows in a domain
^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^

To allow all windows in a domain to use remote control, no matter what
:opt:`allow_remote_control` is, set ``allow_remote_control`` in
:ref:`domains.conf <domain_config>`:

.. code-block:: conf

    alias server ssh://me@example.com

    domain server
    allow_remote_control yes

It is as if every window in the domain had been created with :option:`launch
--allow-remote-control`, except that nothing is remembered: after changing it and
:sc:`reloading the config <reload_config_file>` it applies to, or no longer
applies to, existing windows as well. Windows created with
:option:`launch --remote-control-password` keep their restrictions. When kitty does not
know their passwords, for example, because the window was created by a kitty on another
computer, it is as if the window had no permission of its own and was not in such a domain.

Which domains it applies to is decided by the patterns of the ``domain`` line,
like the other settings, so also when you connect using the address of a domain
that the pattern names by its alias. As only the last matching block is used, a later
block that matches the domain, for example, to set its colors, has to set
``allow_remote_control`` as well. As patterns are also matched against addresses
without their options, a pattern that is an address allows it with any options,
including ones that make :program:`ssh` connect to a different computer. For
``exec:`` domains it similarly allows any command with that name. To allow only one
exact address, give it an alias and use only the alias in patterns.

.. warning::

   Remote control can be used to run any program on the computer kitty is running
   on. If you use this, everything running as the same user in the domain can do so,
   as can the administrator of that computer and all programs you run in the windows,
   including on other computers you connect to from them with :program:`ssh`. A
   container is then no longer isolated from this computer. Prefer
   :option:`launch --allow-remote-control`, for single windows, or
   :opt:`remote_control_password`.


.. _domain_read_only:

Using several kitty instances
--------------------------------

The windows in a domain can be open in any number of kitty instances, for
example, on your desktop and your laptop. One of them has control, the others
can watch. When you connect to windows that are being used by another kitty, they
are read-only. Press any key in one of them, or use :ac:`take_control`, to take
control. To choose when connecting, use:

.. code-block:: conf

    # Take control, even if another kitty is using the windows
    map f6 connect_domain --take-control work
    # Only look, even if no other kitty is using them
    map f7 connect_domain --read-only work

When another kitty takes control, your windows become read-only. To take it
back, use :ac:`take_control` or press any key in one of them, and you will be
asked.

Read-only windows show everything that happens in the programs, but what you
type is not sent to them.

* The size of the screen is that of the window being used. If the read-only
  window is larger, the rest of it is blank. If it is smaller, it shows only a
  part of the screen, following the cursor.
* Scrolling, selecting text, etc. work as usual. Requests of the programs, such
  as to change the clipboard or to show notifications, only have an effect in
  the kitty that has control.
* A slow connection to a read-only window does not slow down the programs, some
  of the output is skipped instead.
* Closing a read-only window does not end its program.


.. _domain_groups:

Groups
---------

The windows in a domain can be divided into groups. You can connect to, detach
from and take control of every group separately, for example, to use one for
mail and another for a project. Compared to using several domains, they share
the same daemon and, for other computers, the same connection.

To create a group, connect to it:

.. code-block:: conf

    map f8 connect_domain work mail
    map f9 connect_domain work project

New windows are created in the group of the window their working directory is
taken from, otherwise in the default group. When you connect to a domain that
has several groups, without specifying one, you choose from a list.

Groups are unrelated to :doc:`sessions </sessions>`, which are files describing
windows to create. A group consists of windows that are running at present and
exists for as long as there are any.


.. _domain_session_files:

Domains in session files
--------------------------

:doc:`Session files </sessions>` and domains complement each other. The session
file describes what to run and the domain keeps it running. Together, they get
everything back, even after the computer is restarted.

When you save a session file with :ac:`save_as_session`, it records which
windows are in domains. When you load it, for example with :ac:`goto_session` or
:option:`kitty --session`, every such window

* is connected to its program, if that is still running,
* shows how the program ended, if it ended while kitty was not connected,
* otherwise, runs the program in the domain, for example, because the computer
  was restarted or because the original window is already open in this kitty.

If the windows are being used by another kitty, they are :ref:`read-only
<domain_read_only>` here, until you take control.

In session files you write yourself, use the ``domain`` keyword to run the
programs in a tab in a domain, optionally followed by the name of a :ref:`group
<domain_groups>`:

.. code-block:: session

    new_tab mail
    domain work mail
    launch mutt
    launch

This always runs new programs. To get back the windows of a domain, use
:ac:`connect_domain` or ``kitty +connect``.


.. _domain_recipes:

Recipes
----------

Always use a domain
^^^^^^^^^^^^^^^^^^^^^^

To never lose anything when kitty quits, start kitty with ``kitty +connect
local:`` and in :file:`kitty.conf` add:

.. code-block:: conf

    map kitty_mod+enter new_window_with_cwd
    map kitty_mod+t new_tab_with_cwd
    map kitty_mod+n new_os_window_with_cwd


Run something long, then go home
^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^

This runs a command on the server and, because of :option:`launch --hold`, keeps
the window open with a shell in it once the command is done, so that you can see
its output:

.. code-block:: conf

    map f10 launch --domain=server --cwd=~/project --hold make release

Quit kitty whenever you like. Connect to the domain later, to see how it went.


Tell which windows are in a domain
^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^

Show the domain of the active window in the tab bar, using
:opt:`tab_title_template`:

.. code-block:: conf

    tab_title_template "{title}{' @' + (domain or '')}"

To :ref:`match <search_syntax>` the windows belonging to a domain, use
:code:`domain:`, for example:

.. code-block:: sh

    kitten @ focus-window --match domain:work


.. _domain_tmux:

Migrating from tmux
----------------------

The main difference is that there is nothing inside your terminal: tabs, panes
and scrollback are those of kitty itself, and a domain only keeps the programs
in them running. Roughly, the concepts correspond as follows:

.. list-table::
   :header-rows: 1
   :widths: 40 60

   * - tmux
     - kitty
   * - server
     - a :ref:`domain <domain_addresses>`
   * - session
     - a :ref:`group <domain_groups>` in a domain, or a separate domain
   * - window
     - a :term:`tab`
   * - pane
     - a :term:`kitty window <window>`
   * - :file:`.tmux.conf`
     - :file:`kitty.conf` and :ref:`domains.conf <domain_config>`
   * - status bar
     - the tab bar, see :opt:`tab_title_template`

Before switching, note that you can only get at the programs using kitty, not
from another terminal, such as an SSH client on a phone. If you need that, keep
using tmux for those programs.


``ssh``, then ``tmux`` or ``tmux attach``
^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^

One command does all of it, whether or not anything is already running there:

.. code-block:: sh

    kitten domain connect ssh://me@example.com

The windows of the running programs are opened in the kitty you run it in, and if
there are none, you get a new shell. Run it at a shell prompt on your own computer,
instead of ``ssh``, not after logging in to the server, see
:ref:`domain_connect_command`.

If you do this often, use a shortcut in :file:`kitty.conf` instead::

    map f2 connect_domain ssh://me@example.com
    # Choose from a list of domains or enter any address
    map f3 connect_domain

To start kitty already connected, for example, from your desktop, use:

.. code-block:: sh

    kitty +connect ssh://me@example.com --single-instance

With :option:`kitty --single-instance`, this uses the kitty that is already
running, if it was also started with that option, instead of starting another
one. ``+connect`` has to come first.

Addresses need no configuration, but :ref:`aliases <domain_aliases>` are shorter
to type. If the connection is lost, or the laptop sleeps, kitty connects again
by itself. After the server is restarted, the same command gives you a new shell.


Named sessions
^^^^^^^^^^^^^^^^^^

Use a :ref:`group <domain_groups>` where you would use ``tmux new -s mail``:

.. list-table::
   :header-rows: 1
   :widths: 40 60

   * - tmux
     - kitty
   * - ``tmux new -A -s mail``
     - ``kitten domain connect work mail``
   * - ``tmux ls``
     - ``kitten domain ls``
   * - ``tmux attach -d -t mail``
     - ``kitten domain connect --take-control work mail``
   * - ``tmux attach -r -t mail``
     - ``kitten domain connect --read-only work mail``
   * - :kbd:`prefix d`
     - :ac:`detach_group`, or just close the OS window or quit kitty
   * - :kbd:`prefix s`
     - :ac:`connect_domain`, or ``kitten domain connect``
   * - ``tmux kill-server``
     - ``kitten domain kill work``

Here ``work`` is an alias, for example, for ``local:work``. To end a single
group, close its windows. To start kitty with the windows of a group, use
``kitty +connect work mail``.


Switching between sessions
^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^

tmux replaces what is shown in the terminal when you switch sessions. kitty
instead opens every group in its own OS window, and switching means focusing
that window. :ac:`connect_domain` with the name of a group opens it if it is not
open and focuses it if it is, so one shortcut per project is enough::

    map f7>m connect_domain work mail
    map f7>p connect_domain work project
    # Choose from a list of everything that is running
    map f7>s connect_domain
    # Go back to the previously used OS window
    map f7>f7 nth_os_window -1

If you prefer to have everything in one OS window, use a single group with one
or more tabs per project.


tmuxinator and similar
^^^^^^^^^^^^^^^^^^^^^^^^^^

Describe the project in a :doc:`session file </sessions>`, say
:file:`~/project/app.session`:

.. code-block:: session

    layout tall
    cd ~/project
    launch nvim
    launch
    new_tab logs
    launch tail -f app.log

Then start it, or get it back if it is already running, with:

.. code-block:: sh

    kitty +connect local:work app --session ~/project/app.session

The session file is only used when nothing is running in the group ``app``, see
:ref:`above <domain_connect_session>`. For domains on other computers, use
:option:`launch --cwd` in the session file, as ``cd`` has no effect there.

Instead of writing the file by hand, arrange the windows the way you want and use
:ac:`save_as_session`, which can also stand in for tmux-resurrect: the saved
session connects to the programs that are still running and starts the rest,
for example, after a reboot.


Keeping the tmux shortcuts
^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^

kitty has its own :doc:`shortcuts </overview>`, but if your fingers insist on a
prefix key, add something like this to :file:`kitty.conf`:

.. code-block:: conf

    enabled_layouts splits,stack

    # Tabs, which tmux calls windows
    map ctrl+b>c new_tab_with_cwd
    map ctrl+b>n next_tab
    map ctrl+b>p previous_tab
    map ctrl+b>1 goto_tab 1
    map ctrl+b>2 goto_tab 2
    map ctrl+b>w select_tab
    map ctrl+b>, set_tab_title

    # Windows, which tmux calls panes
    map ctrl+b>shift+5 launch --location=vsplit --cwd=current
    map ctrl+b>shift+' launch --location=hsplit --cwd=current
    map ctrl+b>left neighboring_window left
    map ctrl+b>right neighboring_window right
    map ctrl+b>up neighboring_window up
    map ctrl+b>down neighboring_window down
    map ctrl+b>z toggle_layout stack
    map ctrl+b>x close_window_with_confirmation
    map ctrl+b>shift+1 detach_window new-tab

    # Scrollback and domains
    map ctrl+b>[ show_scrollback
    map ctrl+b>d detach_group
    map ctrl+b>s connect_domain

    # Press ctrl+b twice to send it to the program
    map ctrl+b>ctrl+b send_key ctrl+b

The new tabs and windows are in the domain of the current window, if it is in
one.


Other things you might be used to
^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^

Copy mode
    Scroll and select with the mouse as usual. From the keyboard, :sc:`view the
    scrollback in a pager <show_scrollback>`, :sc:`search it <search_scrollback>`
    or use the :doc:`hints kitten </kittens/hints>` to pick out URLs, paths and
    so on.

``synchronize-panes``
    Use the :doc:`broadcast kitten </kittens/broadcast>`.

``send-keys`` and ``capture-pane``
    Use :doc:`remote control </remote-control>`: ``kitten @ send-text``,
    ``kitten @ send-key`` and ``kitten @ get-text``. These work on windows that
    are open in kitty, so not on detached ones.

``tmux new -d``
    There is no way to start a program in a domain without kitty. From a running
    kitty, start it with :option:`launch --domain` and :option:`launch --hold`,
    then use :ac:`detach_group`.

Pair programming
    Several kitty instances can show the same windows, see
    :ref:`domain_read_only`. They must all connect as the same user.


.. _domain_managing:

Managing domains
-------------------

To see what is running in your domains, along with the id of every window, use:

.. code-block:: sh

    # Everything on this computer
    kitten domain ls
    # The domain named server, connecting to the computer it is on
    kitten domain ls server

To end programs, use:

.. code-block:: sh

    # End everything running in the domain
    kitten domain kill work
    # End only the program in a single window
    kitten domain kill --window=4J7QXK2M work

When you update kitty, domains are updated as well. The first time a newer
version of kitty connects to a domain that nothing else is connected to, the
daemon is replaced with the one from the new version. The programs in it keep
running and are not affected in any way. This also works for domains on other
computers, see :ref:`domain_versions`. If
the new version cannot be used for some reason, the domain continues to use the
old one. To do it yourself, for example, when the domain is always in use, run:

.. code-block:: sh

    # All domains running on this computer
    kitten domain upgrade
    # Only the domain named work
    kitten domain upgrade work

The windows in kitty are then briefly disconnected and connect again on their
own.


Things to know
-----------------

.. _domain_logout:

Logging out
    On Linux systems using systemd, all the processes of a user can be killed
    when the user logs out, including the daemons of domains. To prevent that
    run ``loginctl enable-linger``, once. For domains on other computers, run it
    there.

Scrollback
    The domain keeps as much scrollback for a window as the kitty that created it
    was configured to, see :opt:`scrollback_lines` and
    :opt:`scrollback_pager_history_size`. It is what you get back when you
    connect to the window again.

Environment variables
    :envvar:`KITTY_PID` and :envvar:`KITTY_WINDOW_ID` are not set for programs
    run in a domain, since they can outlive the kitty instance that started
    them. Instead, :envvar:`KITTY_DOMAIN` is set to the address of the domain,
    :envvar:`KITTY_DOMAIN_WINDOW` to the id of the window in it and
    :envvar:`KITTY_DOMAIN_PID` to the process id of its daemon.

Remote control
    :doc:`Remote control </remote-control>` and :doc:`the ssh kitten
    </kittens/ssh>` work in domains, see :ref:`domain_remote_control`.

Problems
    Errors are logged in files whose names end with :file:`.log`, in the
    :file:`domains` sub-directory of the kitty cache directory, usually
    :file:`~/.cache/kitty` on Linux and :file:`~/Library/Caches/kitty` on macOS,
    of the computer the domain is on.
