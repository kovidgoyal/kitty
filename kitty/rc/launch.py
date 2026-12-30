#!/usr/bin/env python
# License: GPLv3 Copyright: 2020, Kovid Goyal <kovid at kovidgoyal.net>


import os
from typing import TYPE_CHECKING

from kitty.cli_stub import LaunchCLIOptions
from kitty.launch import float_launch_types, launch_types, non_window_launch_types, parse_launch_args
from kitty.launch import launch as do_launch
from kitty.launch import options_spec as launch_options_spec
from kitty.types import AsyncResponse, parse_float_spec

from .base import (
    MATCH_TAB_OPTION,
    ArgsType,
    Boss,
    PayloadGetType,
    PayloadType,
    RCOptions,
    RemoteCommand,
    RemoteControlErrorWithoutTraceback,
    ResponseType,
    Window,
)

if TYPE_CHECKING:
    from kitty.cli_stub import LaunchRCOptions as CLIOptions


class Launch(RemoteCommand):
    protocol_spec = __doc__ = f"""
    args+/list.str: The command line to run in the new window, as a list, use an empty list to run the default shell
    match/str: The tab to open the new window in
    next_to/str: The window next to which to create the new window or empty string to use active window
    source_window/str: The window to use as source for data or empty string to use active window
    window_title/str: Title for the new window
    cwd/str: Working directory for the new window
    add_to_session/str: Session name to add created window/tab to
    domain/str: Name or address of the domain to run the program in
    env/list.str: List of environment variables of the form NAME=VALUE
    var/list.str: List of user variables of the form NAME=VALUE
    os_panel/list.str: List of panel settings
    tab_title/str: Title for the new tab
    type/choices.{'.'.join(launch_types)}: The type of window to open
    dock_spec/list.str: List of settings for a docked window, each of the form key=value
    dock_edge/choices.left.top.right.bottom: Deprecated, use the edge setting in dock_spec instead
    dock_size/str: Deprecated, use the size setting in dock_spec instead
    dock_skip_focus/bool: Deprecated, use the focusable setting in dock_spec instead
    float_spec/list.str: List of settings for a floating window, each of the form key=value
    keep_focus/bool: Boolean indicating whether the current window should retain focus or not
    focus_existing/str: Match expression for an existing window/tab to focus instead of launching
    copy_colors/bool: Boolean indicating whether to copy the colors from the current window
    copy_cmdline/bool: Boolean indicating whether to copy the cmdline from the current window
    copy_env/list.str=copy_local_env: List of strings representing the local env vars
    hold/bool: Boolean indicating whether to keep window open after cmd exits
    location/choices.first.after.before.neighbor.last.vsplit.hsplit.split.by-title.default: Where in the tab to open the new window
    allow_remote_control/bool: Boolean indicating whether to allow remote control from the new window
    remote_control_password/list.str: A list of remote control passwords
    stdin_source/choices.none.@selection.@screen.@screen_scrollback.@alternate.@alternate_scrollback.\
        @first_cmd_output_on_screen.@last_cmd_output.@last_visited_cmd_output: Where to get stdin for the process from
    stdin_add_formatting/bool: Boolean indicating whether to add formatting codes to stdin
    stdin_add_line_wrap_markers/bool: Boolean indicating whether to add line wrap markers to stdin
    stdin_add_image_placements/bool: Boolean indicating whether to add image placements to stdin
    spacing/list.str: A list of spacing specifications, see the docs for the set-spacing command
    marker/str: Specification for marker for new window, for example: "text 1 ERROR"
    logo/str: Path to window logo
    logo_position/str: Window logo position as string or empty string to use default
    logo_alpha/float: Window logo alpha or -1 to use default
    self/bool: Boolean, if True use tab the command was run in
    os_window_title/str: Title for OS Window
    os_window_name/str: WM_NAME for OS Window
    os_window_class/str: WM_CLASS for OS Window
    os_window_state/choices.normal.fullscreen.maximized.minimized: The initial state for OS Window
    os_window_position/str: The position for OS Window
    color/list.str: list of color specifications such as foreground=red
    watcher/list.str: list of paths to watcher files
    bias/float: The bias with which to create the new window in the current layout
    wait_for_child_to_exit/bool: Boolean indicating whether to wait and return child exit code
    capture_output/choices.none.plain.ansi: Whether to return the output of the child after its exit code, as plain text or with formatting
    hold_after_ssh/bool: Boolean indicating whether to run a local shell after exiting the ssh session cloned via cwd=current or similar
    """

    short_desc = 'Run an arbitrary process in a new window/tab'
    desc = (
        'Prints out the id of the newly opened window. Any command line arguments'
        ' are assumed to be the command line used to run in the new window, if none'
        ' are provided, the default shell is run. For example::\n\n'
        '    kitten @ launch --title=Email mutt'
    )
    options_spec = (
        MATCH_TAB_OPTION
        + '\n\n'
        + """\
--wait-for-child-to-exit
type=bool-set
Wait until the launched program exits and print out its exit code. The exit code is
printed out instead of the window id. If the program exited normally its exit code is printed, which
is always greater than or equal to zero. If the program was killed by a signal, the symbolic name
of the SIGNAL is printed, if available, otherwise the signal number with a leading minus sign is printed.
With :option:`--hold` it is the exit code of the program, not of the shell run after it. If the exit
of the program cannot be reported, such as when the window is closed before the program exits or a
launch wrapper holds the window, it is that of the process of the window, as without :option:`--hold`.
Note that on macOS, when no program is specified, the default shell is run via :file:`/usr/bin/login`,
which always exits with zero, so the exit code of the shell is not reported.


--capture-output
choices=none,plain,ansi
default=none
With :option:`--wait-for-child-to-exit`, print out the output of the program after its exit code, which is on
the first line. Either as :code:`plain` text or as :code:`ansi` text with the escape codes for formatting.
This is the text in the window, including its scrollback, when the window is closed, so that all the output
of the program is read, or with :option:`--hold`, when the program exits, before the shell is run.


--response-timeout
type=float
default=86400
The time in seconds to wait for the started process to exit, when using the :option:`--wait-for-child-to-exit`
option. Defaults to one day.


--no-response
type=bool-set
Do not print out the id of the newly created window.


--self
type=bool-set
If specified the tab containing the window this command is run in is used
instead of the active tab
    """
        + '\n\n'
        + launch_options_spec().replace(':option:`launch', ':option:`kitten @ launch')
    )
    args = RemoteCommand.Args(
        spec='[CMD ...]', json_field='args', completion=RemoteCommand.CompletionSpec.from_string('type:special group:cli.CompleteExecutableFirstArg')
    )
    is_asynchronous = True

    def message_to_kitty(self, global_opts: RCOptions, opts: 'CLIOptions', args: ArgsType) -> PayloadType:
        ans = {'args': args or []}
        for attr, val in opts.__dict__.items():
            ans[attr] = val
        # ans['wait_for_child_to_exit'] = opts.wait_for_child_to_exit
        return ans

    def response_from_kitty(self, boss: Boss, window: Window | None, payload_get: PayloadGetType) -> ResponseType:
        # responder.send_data(getattr(w, 'id', 0))
        default_opts = parse_launch_args()[0]
        opts = LaunchCLIOptions()
        for key, default_value in default_opts.__dict__.items():
            if key == 'copy_env':
                continue
            val = payload_get(key)
            if val is None:
                val = default_value
            setattr(opts, key, val)
        ceval = payload_get('copy_env')
        opts.copy_env = False
        base_env: dict[str, str] | None = None
        if ceval:
            if isinstance(ceval, list):
                base_env = {}
                for x in ceval:
                    k, v = x.partition('=')[::2]
                    base_env[k] = v
            elif isinstance(ceval, bool):
                opts.copy_env = ceval
        if opts.type in float_launch_types:
            try:
                parse_float_spec(*opts.float_spec)
            except ValueError as e:
                # Report invalid settings without a traceback, as for set-float-spec
                raise RemoteControlErrorWithoutTraceback(str(e)) from e
        if opts.domain not in ('', '.', '!', None):
            from kitty.domains import address_of_domain

            try:
                address_of_domain(opts.domain)
            except ValueError as e:
                raise RemoteControlErrorWithoutTraceback(str(e)) from e
        target_tab = None
        tabs = self.tabs_for_match_payload(boss, window, payload_get)
        if tabs and tabs[0]:
            target_tab = tabs[0]

        # Create responder before defining callback to avoid closure issue
        responder = None
        if payload_get('wait_for_child_to_exit') and not payload_get('no_response'):
            responder = self.create_async_responder(payload_get, window)
        capture = payload_get('capture_output') or 'none'
        if capture != 'none':
            if not payload_get('wait_for_child_to_exit'):
                raise RemoteControlErrorWithoutTraceback('--capture-output can only be used with --wait-for-child-to-exit')
            if opts.type in non_window_launch_types:
                raise RemoteControlErrorWithoutTraceback(f'--capture-output cannot be used with --type={opts.type}')
            if opts.focus_existing:
                raise RemoteControlErrorWithoutTraceback('--capture-output cannot be used with --focus-existing')
        w: Window | None = None
        exit_code: str | None = None
        output: str | None = None

        def respond() -> None:
            nonlocal responder
            if responder is not None and exit_code is not None and (capture == 'none' or output is not None):
                responder.send_data(exit_code if capture == 'none' else f'{exit_code}\n{output}')
                responder = None

        def capture_output(w: Window) -> None:
            nonlocal output
            if output is None:
                output = w.as_text(as_ansi=capture == 'ansi', add_history=True)
                respond()

        def on_child_death(exit_status: int, exc: Exception | None) -> None:
            nonlocal exit_code
            code = os.waitstatus_to_exitcode(exit_status)
            exit_code = str(code)
            if code < 0:
                try:
                    from signal import Signals

                    exit_code = Signals(-code).name
                except ValueError:
                    pass
            # A held program reports its exit after all its output, otherwise
            # the output is captured when the window is closed
            if opts.hold and capture != 'none' and w is not None:
                capture_output(w)
            respond()

        w = do_launch(
            boss,
            opts,
            payload_get('args') or [],
            target_tab=target_tab,
            rc_from_window=window,
            base_env=base_env,
            child_death_callback=on_child_death if payload_get('wait_for_child_to_exit') and not payload_get('no_response') else None,
        )
        if payload_get('no_response'):
            return None
        if capture != 'none' and w is not None:
            w.reporting_actions_on_close.append(capture_output)

        if not payload_get('wait_for_child_to_exit'):
            return str(0 if w is None else w.id)

        return AsyncResponse()

    def cancel_async_request(self, boss: 'Boss', window: Window | None, payload_get: PayloadGetType) -> None:
        pass


launch = Launch()
