Opening URLs in response to user input
==============================================

.. versionadded:: 1.0.0

Programs running in the terminal, such as pagers, file managers or mail
clients, often show links that the user can activate, by clicking on them or
by choosing them with the keyboard. Traditionally, such programs open the link
themselves, by running a program such as :program:`xdg-open`. This has several
problems:

* When the program runs on a different machine, for example, over SSH, the
  link is opened on that machine, rather than on the machine the user is
  sitting at.

* The settings of the user for opening links in the terminal, such as asking
  for confirmation before opening links, or which programs to open them with,
  are not respected.

* The program has to know how to open links on every platform it runs on and
  start other programs itself.

This protocol allows programs to instead ask the terminal to open a URL,
exactly as if the user had clicked on a :term:`hyperlink <hyperlinks>` (OSC 8)
the program displayed. The terminal opens it in whatever way it normally opens
hyperlinks, and replies to the program to say whether it did.

As this lets programs open URLs, the terminal must make sure that they do so
only when the user asks for it. So every request refers to a key press or mouse
click, by the serial of the event as reported to the program by the
:ref:`keyboard protocol <report_serials>` or the :ref:`detailed reporting of
mouse events <detailed_mouse_events>`. The terminal opens the URL only if the
event is a real, recent press or release of a key or mouse button in the window
of the program and the window is the one the user is interacting with. URLs
are thus only opened in response to user input, just as when the user clicks on
a hyperlink in the terminal itself.

Note that the terminal cannot check that the user clicked on, or chose, the
URL itself, as the program decides what is at the position of a click or what
a key does. In this respect, this protocol is no different from hyperlinks,
whose URL is also chosen by the program.

Requesting a URL be opened
---------------------------------

To ask the terminal to open a URL, the program sends the escape code::

    <OSC> 5525 ; i=<id> : s=<serial> [: t=<text>] [: m=<machine id>] ; <url> <ST>

Spaces in the above are for clarity only. The metadata is a list of
``key=value`` pairs separated by colons, in any order, followed by a semi-colon
and the payload, which is the URL, :ref:`base64` encoded. Unknown keys are
ignored. The keys are:

``i``
    An :ref:`identifier <identifier>` chosen by the program, used to match the
    reply to the request. It must consist solely of characters from the set
    ``[a-zA-Z0-9_-+.]`` and be from one to 64 characters long. Requests with
    any other identifier, including an empty or missing one, are ignored, as
    the identifier is echoed in the reply.

``s``
    The serial of the key or mouse event the request is in response to, as
    a decimal number. Only the serials of the presses and releases of keys and
    mouse buttons are accepted, not of key repeats, mouse motion, scrolling,
    or the mouse entering or leaving the window. Each serial can be used only
    once, see :ref:`open_url_serials`.

``t``
    Optional, the text of the link, as shown to the user, :ref:`base64`
    encoded, at most ``1024`` bytes long, before encoding. The terminal can
    show it to the user, for instance, when asking for confirmation before
    opening the URL, as it can differ from the URL. kitty shows it when
    :opt:`allow_hyperlinks` is set to :code:`ask`.

``m``
    Optional, the :ref:`machine id <machine_id>` of the machine the program is
    running on, :ref:`base64` encoded, as its value contains colons. The
    terminal can then reliably tell whether the URL comes from a different
    machine than the one it is running on, see :ref:`open_url_remote`.

The URL must be absolute, that is, have a scheme, such as ``https:`` or
``file:``, be valid UTF-8 without any control characters and be at most
``8192`` bytes long, before encoding. The text of the link must also be valid
UTF-8 without control characters. The padding of the :ref:`base64` encoded
values is optional.

Replies
-----------

Every request that is not ignored gets exactly one reply. If the terminal opens
the URL, it replies with::

    <OSC> 5525 ; i=<id> ; ok <ST>

This means the terminal has handled the URL the way it handles a click on a
hyperlink, which can mean, depending on the settings of the user, that the URL
was opened, that the user is being asked what to do with it, or that the user
opens such URLs in some other way. The reply is sent as soon as the terminal
has taken over the URL, it does not wait for the user to answer such a
question nor say what the answer was. Otherwise, the terminal replies with::

    <OSC> 5525 ; i=<id> : e=<code> <ST>

where ``<code>`` is one of:

``EINVAL``
    The request is invalid, for example, the serial is missing or not a
    number, or the URL is missing, not :ref:`base64` encoded, has no scheme, is
    too long or has control characters.

``EDISABLED``
    The user has turned off the opening of hyperlinks in the terminal, in kitty,
    with :opt:`allow_hyperlinks`.

``ENOTFOCUSED``
    The window the program is running in is not the active window of the
    focused OS window, that is, not the window the user is interacting with.

``ENOINPUT``
    The serial is not that of a recent press or release of a key or mouse
    button in the window, reported at most five seconds ago in kitty, or it
    was already used.

Programs must not open the URL themselves when the terminal replies with an
error, as the terminal refuses to open it on purpose, for example, because the
user does not want hyperlinks opened. Requests with a missing or invalid
identifier, or malformed metadata, such as an item that is not of the form
``key=value``, are ignored.

To find out if the terminal supports this protocol, send::

    <OSC> 5525 ; i=<id> : p=? <ST>

The terminal replies immediately with ``<OSC> 5525 ; i=<id> : p=? ; ok <ST>``.
Programs can send the primary device attributes request (``<CSI> c``) right
after, as all terminals reply to it, if its reply arrives without a reply to the
query, the terminal does not support this protocol. Programs that also need the
serials of key events should check that the terminal supports the :ref:`flag to
report them <report_serials>`, which can be done in the same round trip.

.. _open_url_serials:

Serials
-----------

Terminals implementing this protocol must make sure that URLs are only opened
in response to user input. They must accept a request only if:

* The window of the program is the active window of the OS window that has
  keyboard focus, when the request is received.

* Its serial is that of a press or release of a key or mouse button that the
  user made in the window and that was reported to the program, recently, in
  kitty, at most five seconds before the request. Events that the terminal or
  other programs generated, such as key repeats or mouse events sent by remote
  control, do not count.

* The serial was not used before, by any request, and no later event was used.
  kitty only remembers the sixteen most recent such events of each window and
  forgets an event and all the events before it once it is used.

In addition, to prevent programs that do not read the input of the window, and
so do not see the serials, from guessing them, kitty generates serials that are
hard to guess and forgets all the remembered events of the window as soon as it
gets a request with a serial that is not that of one of them, so that a program
gets only one try for each event.

Programs that pass the events they receive on to other programs, such as
terminal multiplexers, should pass on the serials unchanged and pass on the
requests of the programs to the terminal, with their replies, so that the
terminal checks the serials. They must not use the serial of an event to open a
URL on behalf of a program the event was not sent to.

.. _open_url_remote:

URLs from other machines
---------------------------

A URL that refers to a file, such as ``file:///home/user/notes.txt``, is
meaningful only on the machine the program runs on. When the program runs on a
different machine than the terminal, for example, over SSH, the terminal must
not open the file with the same path on its own machine. kitty instead uses the
:doc:`remote file kitten <kittens/remote_file>` to fetch the file from the other
machine, over the SSH connection the program is running in.

Without the machine id, the terminal can only guess whether the URL is from
another machine, by comparing the hostname in a ``file:`` URL with its own.
This fails when the hostname is missing or is ``localhost``. When the request
has a machine id, the terminal compares it with its own: if they differ, the
``file:`` URL is from another machine, whatever its hostname. As in the
:ref:`drag and drop protocol <machine_id>`, a machine id with a version the
terminal does not understand means a different machine.

Example
-----------

A pager reports a mouse click, with the serial ``1742``, on a link whose text is
``the docs``. Once it determines that the click is not part of a double click,
it asks the terminal to open the link::

    <OSC> 5525 ; i=open-1 : s=1742 : t=dGhlIGRvY3M= ; aHR0cHM6Ly9zdy5rb3ZpZGdveWFsLm5ldC9raXR0eS8= <ST>

and the terminal replies::

    <OSC> 5525 ; i=open-1 ; ok <ST>
