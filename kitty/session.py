#!/usr/bin/env python
# License: GPL v3 Copyright: 2016, Kovid Goyal <kovid at kovidgoyal.net>

import json
import os
import re
import shlex
import sys
from collections.abc import Callable, Generator, Iterator, Mapping, Sequence
from contextlib import suppress
from functools import partial
from gettext import gettext as _
from typing import TYPE_CHECKING, Any, Optional, Union

from .cli_stub import CLIOptions, GotoSessionOptions, SaveAsSessionOptions
from .constants import config_dir, unserialize_launch_flag
from .domains import DomainWindow, is_remote_domain, is_remote_domain_name
from .fast_data_types import get_options
from .launch_wrapper import LaunchRequest, user_launch_request
from .layout.interface import all_layouts
from .options.types import Options
from .options.utils import MapType, parse_domain_address, resize_window, to_layout_names, window_size
from .os_window_size import WindowSize, WindowSizeData, WindowSizes
from .typing_compat import BossType, SpecialWindowInstance, WindowType
from .utils import expandvars, log_error, resolve_custom_file, resolved_shell, shlex_split

if TYPE_CHECKING:
    from .launch import LaunchSpec
    from .window import CwdRequest


def get_os_window_sizing_data(opts: Options, session: Optional['Session'] = None) -> WindowSizeData:
    remember_window_size = opts.remember_window_size
    if session is None or session.os_window_size is None:
        sizes = WindowSizes(WindowSize(*opts.initial_window_width), WindowSize(*opts.initial_window_height))
    else:
        sizes = session.os_window_size
        remember_window_size = False  # a size specified in the session takes precedence over the remembered size
    return WindowSizeData(
        sizes,
        remember_window_size,
        opts.single_window_margin_width,
        opts.window_margin_width,
        opts.single_window_padding_width,
        opts.window_padding_width,
        opts.draw_window_borders_for_single_window,
        opts.window_border_width,
    )


ResizeSpec = tuple[str, int]


def resolve_session_cwd(path: str, session_base_dir: str) -> str:
    return os.path.abspath(os.path.join(session_base_dir, os.path.expanduser(path)))


class WindowSpec:
    def __init__(
        self, launch_spec: Union['LaunchSpec', 'SpecialWindowInstance'], serialized_id: int = 0, run_command_at_shell_startup: Sequence[str] | str = ()
    ):
        self.launch_spec = launch_spec
        self.resize_spec: ResizeSpec | None = None
        self.focus_matching_window_spec: str = ''
        self.is_background_process = False
        self.serialized_id = serialized_id
        self.run_command_at_shell_startup = run_command_at_shell_startup
        self.domain_window = DomainWindow()
        self.restored_scrollback = b''
        if hasattr(launch_spec, 'opts'):  # LaunchSpec
            from .launch import LaunchSpec

            assert isinstance(launch_spec, LaunchSpec)
            self.is_background_process = launch_spec.opts.type == 'background'


class Tab:
    def __init__(self, opts: Options, name: str):
        self.windows: list[WindowSpec] = []
        self.pending_resize_spec: ResizeSpec | None = None
        self.pending_focus_matching_window: str = ''
        self.name = name.strip()
        self.active_window_idx = -1
        self.enabled_layouts = opts.enabled_layouts
        self.layout = (self.enabled_layouts or ['tall'])[0]
        self.layout_state: dict[str, Any] | None = None
        # Always absolute with variables expanded, see set_cwd()
        self.cwd: str | None = None
        self.next_title: str | None = None
        # The address of the domain windows are created in and the group in it
        self.domain = self.domain_group = ''

    @property
    def has_non_background_processes(self) -> bool:
        for w in self.windows:
            if not w.is_background_process:
                return True
        return False


class Session:
    session_name: str = ''
    num_of_windows_in_definition: int = 0

    def __init__(self, default_title: str | None = None, default_domain: tuple[str, str] = ('', '')):
        # The address of the domain and the group in it that tabs are in, unless the session file says otherwise
        self.default_domain = default_domain
        self.tabs: list[Tab] = []
        self.active_tab_idx = 0
        self.focus_tab_spec: str | None = None
        self.default_title = default_title
        self.os_window_size: WindowSizes | None = None
        self.os_window_position: tuple[int, int] | None = None
        self.os_window_class: str | None = None
        self.os_window_name: str | None = None
        self.os_window_state: str | None = None
        self.os_window_title: str | None = None
        self.focus_os_window: bool = False

    @property
    def has_non_background_processes(self) -> bool:
        for t in self.tabs:
            if t.has_non_background_processes:
                return True
        return False

    def add_tab(self, opts: Options, name: str = '') -> None:
        if self.tabs and not self.tabs[-1].windows:
            del self.tabs[-1]
        self.tabs.append(t := Tab(opts, name))
        t.domain, t.domain_group = self.default_domain

    def set_next_title(self, title: str) -> None:
        self.tabs[-1].next_title = title.strip()

    def set_layout(self, val: str) -> None:
        if val.partition(':')[0] not in all_layouts:
            raise ValueError(f'{val} is not a valid layout')
        self.tabs[-1].layout = val

    def set_layout_state(self, val: str) -> None:
        self.tabs[-1].layout_state = json.loads(val)

    def add_window(self, cmd: None | str | list[str], expand: Callable[[str], str] = lambda x: x, session_base_dir: str = '') -> None:
        from .launch import hold_after_ssh_cwd_values, non_window_launch_types, parse_launch_args

        needs_expandvars = False
        if isinstance(cmd, str):
            needs_expandvars = True
            # ANSI-C quoting is needed to read arguments containing line
            # breaks, see session_launch_line()
            cmd = list(shlex_split(cmd, True)) if cmd else []
        serialize_data: dict[str, Any] = {'id': 0, 'cmd_at_shell_startup': ()}
        if cmd and cmd[0].startswith(unserialize_launch_flag):
            serialize_data = json.loads(cmd[0][len(unserialize_launch_flag) :])
            del cmd[0]
        spec = parse_launch_args(cmd)
        if needs_expandvars:
            assert isinstance(cmd, list)
            limit = len(cmd) - len(spec.args)
            cmd = [(expand(x) if i < limit else x) for i, x in enumerate(cmd)]
            spec = parse_launch_args(cmd)

        t = self.tabs[-1]
        if t.next_title and not spec.opts.window_title:
            spec.opts.window_title = t.next_title
        # paths there are not those of this computer
        runs_on_other_computer = spec.opts.type not in non_window_launch_types and is_remote_domain_name(spec.opts.domain or t.domain)
        if spec.opts.cwd and not runs_on_other_computer:
            from .window import CwdRequestType

            # Relative paths are resolved with respect to the session file, as
            # for cd. The result is not expanded again, see Tab._startup().
            if spec.opts.cwd not in CwdRequestType.__members__:
                spec.opts.cwd = resolve_session_cwd(spec.opts.cwd, session_base_dir)
        if not runs_on_other_computer:
            spec.opts.cwd = spec.opts.cwd or t.cwd
        # Older saved sessions wrote this source-window option alongside a concrete working directory.
        if serialize_data['id'] and spec.opts.hold_after_ssh and spec.opts.cwd not in hold_after_ssh_cwd_values:
            spec.opts.hold_after_ssh = False
        t.windows.append(WindowSpec(spec, serialized_id=serialize_data['id'], run_command_at_shell_startup=serialize_data.get('cmd_at_shell_startup', ())))
        w = t.windows[-1]
        if spec.opts.domain:
            w.domain_window = DomainWindow(serialize_data.get('domain_group', ''), serialize_data.get('domain_window', ''))
        elif t.domain:
            spec.opts.domain, w.domain_window = t.domain, DomainWindow(t.domain_group)
        t.next_title = None
        if t.pending_resize_spec is not None:
            t.windows[-1].resize_spec = t.pending_resize_spec
            t.pending_resize_spec = None
        if t.pending_focus_matching_window:
            t.windows[-1].focus_matching_window_spec = t.pending_focus_matching_window
            t.pending_focus_matching_window = ''

    def resize_window(self, args: list[str]) -> None:
        s = resize_window('resize_window', shlex.join(args))[1]
        spec: ResizeSpec = s[0], s[1]
        t = self.tabs[-1]
        if t.windows:
            t.windows[-1].resize_spec = spec
        else:
            t.pending_resize_spec = spec

    def focus_matching_window(self, spec: str) -> None:
        t = self.tabs[-1]
        if t.windows:
            t.windows[-1].focus_matching_window_spec = spec
        else:
            t.pending_focus_matching_window = spec

    def add_special_window(self, sw: 'SpecialWindowInstance') -> None:
        self.tabs[-1].windows.append(WindowSpec(sw))

    def focus(self) -> None:
        self.active_tab_idx = max(0, len(self.tabs) - 1)
        self.tabs[-1].active_window_idx = max(0, len(self.tabs[-1].windows) - 1)

    def focus_tab(self, spec: str) -> None:
        self.focus_tab_spec = spec

    def set_enabled_layouts(self, raw: str) -> None:
        self.tabs[-1].enabled_layouts = to_layout_names(raw)
        if self.tabs[-1].layout not in self.tabs[-1].enabled_layouts:
            self.tabs[-1].layout = self.tabs[-1].enabled_layouts[0]

    def set_cwd(self, val: str, session_base_dir: str) -> None:
        if val or session_base_dir:
            self.tabs[-1].cwd = resolve_session_cwd(val, session_base_dir)

    def set_domain(self, val: str, opts: Options) -> None:
        t = self.tabs[-1]
        t.domain = t.domain_group = ''
        args = tuple(shlex_split(val))
        if not args or args == ('!',):
            return
        if len(args) > 2:
            raise ValueError(f'Invalid domain: {val!r}, must be a domain optionally followed by the name of a group in it, quoted if they contain spaces')
        t.domain = named.address if (named := opts.domain.get(args[0])) else parse_domain_address(args[0])
        t.domain_group = args[1] if len(args) > 1 else ''

    def add_default_windows(self, opts: Options) -> None:
        from .launch import parse_launch_args
        from .tabs import SpecialWindow

        for t in self.tabs:
            if t.windows:
                continue
            if t.domain:
                spec = parse_launch_args()
                spec.opts.domain, spec.opts.cwd = t.domain, None if is_remote_domain(t.domain) else t.cwd
                w = WindowSpec(spec)
                w.domain_window = DomainWindow(t.domain_group)
            else:
                w = WindowSpec(SpecialWindow(cmd=resolved_shell(opts), launch_request=LaunchRequest('tab')))
            t.windows.append(w)


SESSION_FILE_EXTENSIONS = {'session', 'kitty-session', 'kitty_session'}
# Session files are parsed with str.splitlines() which treats all these as line
# boundaries. Values written into session files can come from untrusted sources,
# such as the cwd reported by programs via OSC 7, so they must never contain
# these characters, otherwise they could inject arbitrary lines, such as launch
# commands, into the session file.
session_line_break_pat = re.compile('[\n\r\v\f\x1c\x1d\x1e\x85\u2028\u2029]')
# Control characters and line breaks are escaped in ANSI-C quoted strings
ansi_c_quote_table: dict[int, str] = {c: f'\\u{c:04x}' for c in (*range(0x20), *range(0x7F, 0xA0), 0x2028, 0x2029)} | {ord('\\'): '\\\\', ord("'"): "\\'"}


def is_safe_for_session_line(text: str) -> bool:
    "Return True if text can be written as is into a single line of a session file"
    return session_line_break_pat.search(text) is None and text == text.strip()


def escape_session_value(text: str) -> str:
    """Escape literal dollar signs for one pass through expandvars()."""
    return text.replace('$', '$$')


def sanitize_for_session_line(text: str) -> str:
    return escape_session_value(session_line_break_pat.sub(' ', text).strip())


def session_launch_line(args: Sequence[str]) -> str:
    """
    Join args into a single line suitable for use in a session file. Arguments
    containing line breaks are written using ANSI-C quoting so that they cannot
    break out of the line.
    """
    ans = shlex.join(args)
    if session_line_break_pat.search(ans) is None:
        return ans
    return ' '.join("$'" + x.translate(ansi_c_quote_table) + "'" if session_line_break_pat.search(x) is not None else shlex.quote(x) for x in args)


def has_session_extension(path: str) -> bool:
    name = os.path.basename(path)
    return name.rpartition('.')[2] in SESSION_FILE_EXTENSIONS


def session_arg_to_name(session_arg: str) -> str:
    if session_arg in ('-', '/dev/stdin', 'none'):
        session_arg = ''
    session_name = os.path.basename(session_arg)
    if has_session_extension(session_name):
        session_name = session_name.rpartition('.')[0]
    return session_name


def resolve_session_arg_path(path: str) -> str:
    path = os.path.expanduser(path)
    if not os.path.isabs(path):
        path = os.path.join(config_dir, path)
    return os.path.abspath(path)


def parse_session(
    raw: str,
    opts: Options,
    environ: Mapping[str, str] | None = None,
    session_arg: str = '',
    session_path: str = '',
    default_domain: tuple[str, str] = ('', ''),
) -> Generator[Session, None, None]:
    session_name = session_arg_to_name(session_arg)
    if session_path:
        session_base_dir = os.path.dirname(os.path.abspath(session_path))
        if session_name:
            seen_session_paths[session_name] = session_path
            append_to_session_history(session_name)
    else:
        session_base_dir = os.getcwd()

    def finalize_session(ans: Session) -> Session:
        ans.session_name = session_name
        ans.num_of_windows_in_definition = sum(len(t.windows) for t in ans.tabs)
        ans.add_default_windows(opts)
        return ans

    if environ is None:
        environ = os.environ
    expand = partial(expandvars, env=environ, fallback_to_os_env=False)
    ans = Session(default_domain=default_domain)
    ans.add_tab(opts)
    for line in raw.splitlines():
        line = line.strip()
        if line and not line.startswith('#'):
            parts = line.split(maxsplit=1)
            if len(parts) == 1:
                cmd, rest = parts[0], ''
            else:
                cmd, rest = parts
            cmd, rest = cmd.strip(), rest.strip()
            if cmd not in ('launch', 'set_layout_state'):
                rest = expand(rest)
            if cmd == 'new_tab':
                ans.add_tab(opts, rest)
            elif cmd == 'new_os_window':
                yield finalize_session(ans)
                ans = Session(default_domain=default_domain)
                ans.add_tab(opts, rest)
            elif cmd == 'layout':
                ans.set_layout(rest)
            elif cmd == 'launch':
                ans.add_window(rest, expand, session_base_dir)
            elif cmd == 'focus':
                ans.focus()
            elif cmd == 'focus_tab':
                ans.focus_tab(rest)
            elif cmd == 'focus_os_window':
                ans.focus_os_window = True
            elif cmd == 'enabled_layouts':
                ans.set_enabled_layouts(rest)
            elif cmd == 'cd':
                ans.set_cwd(rest, session_base_dir)
            elif cmd == 'domain':
                ans.set_domain(rest, opts)
            elif cmd == 'title':
                ans.set_next_title(rest)
            elif cmd == 'os_window_size':
                w, h = map(window_size, rest.split(maxsplit=1))
                ans.os_window_size = WindowSizes(WindowSize(*w), WindowSize(*h))
            elif cmd == 'os_window_position':
                x, sep, y = rest.lower().partition('x')
                if not sep:
                    raise ValueError(f'Invalid os_window_position: {rest!r}, must be of the form XxY, for example: 100x50')
                ans.os_window_position = int(x), int(y)
            elif cmd == 'os_window_class':
                ans.os_window_class = rest
            elif cmd == 'os_window_name':
                ans.os_window_name = rest
            elif cmd == 'os_window_title':
                ans.os_window_title = rest
            elif cmd == 'os_window_state':
                ans.os_window_state = rest
            elif cmd == 'resize_window':
                ans.resize_window(rest.split())
            elif cmd == 'focus_matching_window':
                ans.focus_matching_window(rest)
            elif cmd == 'set_layout_state':
                ans.set_layout_state(rest)
            else:
                raise ValueError(f'Unknown command in session file: {cmd}')
    yield finalize_session(ans)


class PreReadSession(str):
    associated_environ: Mapping[str, str]
    session_arg: str
    session_path: str

    def __new__(cls, val: str, associated_environ: Mapping[str, str], session_arg: str, session_path: str) -> 'PreReadSession':
        ans: PreReadSession = str.__new__(cls, val)
        ans.associated_environ = associated_environ
        ans.session_arg = session_arg
        ans.session_path = session_path
        return ans


def launch_background_processes(boss: BossType, session: Session) -> None:
    from .launch import LaunchSpec, launch

    for tab in session.tabs:
        for window in tab.windows:
            if window.is_background_process:
                assert isinstance(window.launch_spec, LaunchSpec)
                launch(boss, window.launch_spec.opts, window.launch_spec.args)


def create_sessions(
    opts: Options,
    args: CLIOptions | None = None,
    special_window: Optional['SpecialWindowInstance'] = None,
    cwd_from: Optional['CwdRequest'] = None,
    respect_cwd: bool = False,
    default_session: str | None = None,
    env_when_no_session: dict[str, str] | None = None,
    default_domain: tuple[str, str] = ('', ''),
) -> Iterator[Session]:
    """default_domain applies only to sessions read from files, see Session"""
    if args and args.session:
        if args.session == 'none':
            default_session = 'none'
        else:
            session_arg = args.session
            session_path = ''
            environ: Mapping[str, str] | None = None
            if isinstance(args.session, PreReadSession):
                session_data = '' + str(args.session)
                environ = args.session.associated_environ
                session_arg = args.session.session_arg
                session_path = args.session.session_path
            else:
                if args.session == '-':
                    f = sys.stdin
                else:
                    f = open(resolve_custom_file(args.session))
                with f:
                    session_data = f.read()
                    session_path = f.name
            yield from parse_session(session_data, opts, environ=environ, session_arg=session_arg, session_path=session_path, default_domain=default_domain)
            return
    if default_session and default_session != 'none' and not getattr(args, 'args', None):
        session_arg = session_arg_to_name(default_session)
        try:
            with open(default_session) as f:
                session_data = f.read()
                session_path = f.name
        except OSError:
            log_error(f'Failed to read from session file, ignoring: {default_session}')
        else:
            yield from parse_session(session_data, opts, session_arg=session_arg, session_path=session_path)
            return
    ans = Session()
    current_layout = opts.enabled_layouts[0] if opts.enabled_layouts else 'tall'
    ans.add_tab(opts)
    ans.tabs[-1].layout = current_layout
    if args is not None:
        ans.os_window_class = args.cls
        ans.os_window_name = args.name
        ans.os_window_title = args.title
    if special_window is None:
        cmd = args.args if args and args.args else resolved_shell(opts)
        from kitty.tabs import SpecialWindow

        cwd: str | None = args.directory if respect_cwd and args else None
        special_window = SpecialWindow(
            cmd,
            cwd_from=cwd_from,
            cwd=cwd,
            env=env_when_no_session,
            hold=bool(args and args.hold),
            launch_request=user_launch_request('os-window', cwd_from),
        )
    ans.add_special_window(special_window)
    yield ans


def window_for_session_name(boss: BossType, session_name: str, allow_fallback: bool = True) -> WindowType | None:
    windows = [w for w in boss.all_windows if w.effective_session_name == session_name]
    if allow_fallback and not windows:
        tabs = (t for t in boss.all_tabs if t.created_in_session_name == session_name)
        windows = [t.active_window for t in tabs if t.active_window]
        if not windows:
            os_windows = (tm for tm in boss.all_tab_managers if tm.created_in_session_name == session_name)
            windows = [tm.active_window for tm in os_windows if tm.active_window]
    if windows:

        def skey(w: WindowType) -> float:
            return w.last_focused_at

        windows.sort(key=skey, reverse=True)
        return windows[0]
    return None


seen_session_paths: dict[str, str] = {}


def create_session(boss: BossType, path: str) -> tuple[str, bool]:
    boss.child_monitor.ensure_room_for_child()
    session_name = ''
    created_new_os_window = False
    for i, s in enumerate(create_sessions(get_options(), default_session=path)):
        if i == 0:
            session_name = s.session_name
            if s.num_of_windows_in_definition == 0:  # leading new_os_window
                continue
            tm = boss.active_tab_manager
            if tm is None:
                os_window_id = boss.add_os_window(s)
                created_new_os_window = True
            else:
                os_window_id = tm.os_window_id
                tm.add_tabs_from_session(s, session_name)
        else:
            os_window_id = boss.add_os_window(s)
            created_new_os_window = True
        if s.focus_os_window:
            boss.focus_os_window(os_window_id)
    return session_name, created_new_os_window


goto_session_history: list[str] = []


def append_to_session_history(name: str) -> None:
    with suppress(ValueError):
        goto_session_history.remove(name)
    goto_session_history.append(name)


def most_recent_session() -> str:
    return goto_session_history[-1] if goto_session_history else ''


def switch_to_session(boss: BossType, session_name: str, only_if_actual_windows_present: bool = False) -> bool:
    w = window_for_session_name(boss, session_name, allow_fallback=not only_if_actual_windows_present)
    if w is not None:
        append_to_session_history(session_name)
        boss.set_active_window(w, switch_os_window_if_needed=True)
        return True
    return False


def resolve_session_path_and_name(path: str) -> tuple[str, str]:
    path = resolve_session_arg_path(path)
    return path, session_arg_to_name(path)


def get_all_known_sessions() -> dict[str, str]:
    opts = get_options()
    all_known_sessions = seen_session_paths.copy()
    for km in opts.keyboard_modes.values():
        for kdefs in km.keymap.values():
            for kd in kdefs:
                for key_action in opts.alias_map.resolve_aliases(kd.definition, MapType.MAP):
                    if key_action.func == 'goto_session':
                        cmdline: list[str] = []
                        for arg in key_action.args:
                            assert isinstance(arg, str)
                            cmdline.append(arg)
                        try:
                            _, args = parse_goto_session_cmdline(cmdline)
                        except ValueError:
                            continue
                        if args and (path := args[0]):
                            if len(args) == 1:
                                with suppress(ValueError):
                                    if int(path) < 0:
                                        continue
                            path, session_name = resolve_session_path_and_name(path)
                            if session_name not in all_known_sessions:
                                all_known_sessions[session_name] = path
    return all_known_sessions


def close_session_with_confirm(boss: BossType, cmdline: Sequence[str]) -> None:
    if not cmdline:
        names = sorted(boss.all_loaded_session_names, key=lambda x: x.lower())
        if not names:
            boss.ring_bell_if_allowed()
            return
        if len(names) == 1:
            return close_session_with_confirm(boss, names)

        def chosen(name: str | None) -> None:
            if name:
                close_session_with_confirm(boss, (name,))

        boss.choose_entry(_('Select a session to close'), ((name, name) for name in names), chosen)
        return
    if len(cmdline) != 1:
        boss.show_error(_('Invalid close_session specification'), _('{} is not a valid argument to close_session').format(shlex.join(cmdline)))
        return
    path_or_name = cmdline[0]
    if path_or_name == '.':
        if name := boss.active_session:
            close_session_with_confirm(boss, (name,))
        else:
            boss.ring_bell_if_allowed()
        return
    if '/' in path_or_name:
        path_to_name = {os.path.abspath(v): k for k, v in get_all_known_sessions().items()}
        name = path_to_name.get(resolve_session_arg_path(path_or_name), '')
        if not name:
            boss.ring_bell_if_allowed()
            return
    else:
        name = path_or_name
    windows = tuple(w for w in boss.all_windows if w.effective_session_name == name)
    if not windows:
        return
    msg, num_active_windows = boss.close_windows_with_confirmation_msg(windows, boss.active_window)
    x = get_options().confirm_os_window_close[0]
    num = num_active_windows if x < 0 else len(windows)
    needs_confirmation = x != 0 and num >= abs(x)

    def do_close(confirmed: bool) -> None:
        if confirmed:
            boss.close_windows_no_confirm(windows)

    if needs_confirmation:
        msg = msg or _('It has {} windows?').format(num)
        msg = _('Are you sure you want to close this session?') + ' ' + msg
        boss.confirm(msg, do_close, window=boss.active_window, title=_('Close session?'))
    else:
        do_close(True)


def choose_session_from_map(boss: BossType, opts: GotoSessionOptions, session_map: Mapping[str, str], title: str) -> bool:
    if not session_map:
        return False
    hmap = {n: len(goto_session_history) - i for i, n in enumerate(goto_session_history)}
    if opts.sort_by == 'alphabetical':

        def skey(name: str) -> tuple[int, str]:
            return 0, name.lower()
    else:

        def skey(name: str) -> tuple[int, str]:
            return hmap.get(name, len(goto_session_history)), name.lower()

    names = sorted(session_map, key=skey)

    def chosen(name: str | None) -> None:
        if name:
            goto_session(boss, (session_map[name],))

    boss.choose_entry(title, ((name, name) for name in names), chosen)
    return True


def choose_session(boss: BossType, opts: GotoSessionOptions) -> None:
    all_known_sessions = get_all_known_sessions()
    if opts.active_only:
        all_active_sessions = boss.all_loaded_session_names
        all_known_sessions = {name: all_known_sessions[name] for name in all_active_sessions if name in all_known_sessions}
    choose_session_from_map(boss, opts, all_known_sessions, _('Select a session to activate'))


def choose_session_in_directory(boss: BossType, opts: GotoSessionOptions, directory_path: str) -> None:
    try:
        with os.scandir(directory_path) as entries:
            session_map = {session_arg_to_name(entry.path): entry.path for entry in entries if entry.is_file() and has_session_extension(entry.name)}
    except OSError as e:
        boss.show_error(_('Failed to list sessions'), _('Could not list session files in {0} with error: {1}').format(directory_path, e))
        return
    session_map = {name: path for name, path in session_map.items() if name}
    if not choose_session_from_map(boss, opts, session_map, _('Select a session to activate from {0}').format(directory_path)):
        boss.show_error(_('No session files found'), _('No session files were found inside {0}').format(directory_path))


def parse_goto_session_cmdline(args: list[str]) -> tuple[GotoSessionOptions, list[str]]:
    from kitty.cli import cached_parse_cmdline

    ans = GotoSessionOptions()
    leftover_args = cached_parse_cmdline(goto_session_options(), args, ans)
    return ans, leftover_args


def goto_session_options() -> str:
    return """
--sort-by
choices=recent,alphabetical
default=recent
When interactively choosing sessions from a list, how to sort the list.


--active-only
type=bool-set
Only consider active sessions.
"""


def goto_previous_session(boss: BossType, idx: int) -> None:
    if boss.active_session:
        nidx = max(0, len(goto_session_history) - 1 + idx)
        if nidx < len(goto_session_history):
            switch_to_session(boss, goto_session_history[nidx])
            return
    else:
        if goto_session_history:
            switch_to_session(boss, goto_session_history[-1])
            return
    boss.ring_bell_if_allowed()


def goto_session(boss: BossType, cmdline: Sequence[str]) -> None:
    if len(cmdline) == 1 and re.match(r'-\d+', cmdline[0]) is not None:
        # special case for backwards compat goto_session -1
        return goto_previous_session(boss, int(cmdline[0]))
    try:
        opts, cmdline = parse_goto_session_cmdline(list(cmdline))
    except Exception as e:
        boss.show_error(_('Invalid goto_session command'), _('The command goto_session {0} is invalid with error: {1}').format(shlex.join(cmdline), e))
        return
    if not cmdline:
        choose_session(boss, opts)
        return
    path = cmdline[0]
    if len(cmdline) == 1:  # goto_session -- -1
        try:
            idx = int(path)
        except Exception:
            idx = 0
        if idx < 0:
            return goto_previous_session(boss, idx)
    resolved_path = resolve_session_arg_path(path)
    if os.path.isdir(resolved_path):
        choose_session_in_directory(boss, opts, resolved_path)
        return
    path, session_name = resolve_session_path_and_name(resolved_path)
    if not session_name:
        boss.show_error(_('Invalid session'), _('{} is not a valid path for a session').format(path))
        return
    if switch_to_session(boss, session_name, only_if_actual_windows_present=True):
        return
    try:
        session_name, created_new_os_window = create_session(boss, path)
    except Exception:
        import traceback

        tb = traceback.format_exc()
        boss.show_error(_('Failed to create session'), _('Could not create session from {0} with error:\n{1}').format(path, tb))
    else:
        # Ensure newly created session is focused needed when it doesn't create its own OS Windows.
        if not created_new_os_window:
            switch_to_session(boss, session_name)


save_as_session_message = """\
Save the current state of kitty as a session file for easy re-use. If the path at which to save the session
file is not specified, kitty will prompt you for one. If the path is :code:`.` it will save the session
to the path of the currently active session, if there is one, otherwise prompt you for a path.
"""


def save_as_session_options() -> str:
    return """
--save-only
type=bool-set
Only save the specified session file, dont open it in an editor to review after saving.


--use-foreground-process
type=bool-set
When saving windows that were started with the default shell but are currently running some
other process inside that shell, save that process so that when the session is used
both the shell **and** the process running inside it are re-started. This is most useful
when you have opened programs like editors or similar inside windows that started out running
the shell and you want to preserve that. WARNING: Be careful when using this option, if you are
running some dangerous command like :file:`rm` or :file:`mv` or similar in a shell, it will be re-run when
the session is executed if you use this option and it is unsafe to use if you are connected to untrusted hosts.
Note that this option requires :ref:`shell_integration` to work.
The command that is saved is the one reported by shell integration using an escape code, which any output shown
in the window can also send. So a malicious running program or one that displays unsanitized untrusted data
can cause an arbitrary command to be saved. Review the saved session file before using it.


--relocatable
type=bool-set
When saving the working directory for windows, do so as paths relative to the directory in which
the session file will be saved. This allows the session file to work even when its containing
directory is moved elsewhere.


--match
If specified, only save all windows (and their parent tabs/OS Windows) that match the specified
search expression. See :ref:`search_syntax` for details on the search language. In particular if
you want to only save windows that are present in the currently active session,
use :code:`--match=session:.`.
If none of the matching windows can be saved, an error is shown and any existing session file is left unchanged.


--base-dir
When specified, relative session filenames will be saved to this directory instead of the current
working directory. This is useful when kitty is launched from locations where the working directory
is not your home directory, such as from system-wide shortcuts. Note that :code:`--relocatable` is
typically not used with :code:`--base-dir`, since relocatable is meant for session files that are
co-located with their project directories.


--os-window-geometry
type=bool-set
Save the size, position and state (maximized, fullscreen, etc.) of OS Windows, so that they
are restored as they are now when the session is loaded. Note that positions are not
saved on Wayland as it does not allow applications to position their windows.
"""


def show_nothing_to_save_error(boss: BossType, opts: SaveAsSessionOptions) -> None:
    if opts.match and next(boss.match_windows(opts.match), None) is None:
        msg = _('No windows match: {0}').format(opts.match)
    elif opts.match:
        msg = _('None of the matching windows can be saved in a session, for example, because they are running UI kittens.')
    else:
        msg = _('None of the windows can be saved in a session, for example, because they are running UI kittens.')
    boss.show_error(_('No windows to save'), msg)


def save_as_session_part2(boss: BossType, opts: SaveAsSessionOptions, path: str, path_input_by_user: bool = False) -> None:
    if not path:
        return
    from .config import atomic_save

    path = os.path.expanduser(path)
    if opts.base_dir and not os.path.isabs(path):
        base_dir = os.path.abspath(os.path.expanduser(opts.base_dir))
        path = os.path.join(base_dir, path)
    path = os.path.abspath(path)
    if os.path.isdir(path):
        boss.show_error(_('Invalid session path'), _('{} is a directory, specify a file name for the session').format(path))
        return
    if path_input_by_user and '.' not in os.path.basename(path):
        path += '.kitty-session'
    session = '\n'.join(boss.serialize_state_as_session(path, opts))
    if not session:
        # Never overwrite an existing session file with an empty one
        show_nothing_to_save_error(boss, opts)
        return
    os.makedirs(os.path.dirname(path), exist_ok=True)
    atomic_save(session.encode(), path)
    if not opts.save_only:
        boss.edit_file(path)


def parse_save_as_options_spec_args(args: list[str]) -> tuple[SaveAsSessionOptions, list[str]]:
    from kitty.cli import cached_parse_cmdline

    ans = SaveAsSessionOptions()
    leftover_args = cached_parse_cmdline(save_as_session_options(), args, ans)
    return ans, leftover_args


def default_save_as_session_opts() -> SaveAsSessionOptions:
    return parse_save_as_options_spec_args([])[0]


def save_as_session(boss: BossType, cmdline: Sequence[str]) -> None:
    opts, args = parse_save_as_options_spec_args(list(cmdline))
    if args and len(args) > 1:
        boss.show_error(
            _('Invalid save_as_session command line'),
            _('save_as_session must have no more than a single path argument. Note that any flags/options should come before the path'),
        )
        return
    path = args[0] if args else ''
    if path == '.':
        sn = boss.active_session
        path = seen_session_paths.get(sn) or ''
    if path:
        save_as_session_part2(boss, opts, path)
    elif next(boss.serialize_state_as_session('', opts), None) is None:
        # Fail before asking the user for a path that will not be used
        show_nothing_to_save_error(boss, opts)
    else:
        base_dir = os.path.abspath(os.path.expanduser(opts.base_dir)) if opts.base_dir else os.getcwd()
        msg = (
            _('Enter a name for the session file. It will be saved in: {0}').format(base_dir)
            + '\n'
            + _('You can also enter a full path. The .kitty-session extension is added if the name has no extension.')
        )
        boss.get_save_filepath(
            msg,
            partial(save_as_session_part2, boss, opts, path_input_by_user=True),
            cwd=base_dir if os.path.isdir(base_dir) else '',
        )
