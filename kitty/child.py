#!/usr/bin/env python
# License: GPL v3 Copyright: 2016, Kovid Goyal <kovid at kovidgoyal.net>

import os
import sys
import termios
from collections import defaultdict
from collections.abc import Callable, Generator, Iterable, Mapping, Sequence
from contextlib import contextmanager, suppress
from itertools import count
from time import monotonic
from typing import TYPE_CHECKING, Any, DefaultDict, NamedTuple, Optional, TypedDict

import kitty.fast_data_types as fast_data_types

from .constants import handled_signals, is_freebsd, is_macos, kitten_exe, kitty_base_dir, shell_path, terminfo_dir
from .types import run_once
from .utils import cmdline_for_hold, is_same_executable, log_error, resolved_shell, which

if TYPE_CHECKING:
    from .launch_wrapper import LaunchRequest
    from .scrollback_pager import StdinStream
    from .window import CwdRequest


if is_macos:
    from kitty.fast_data_types import abspath_of_process as _abspath_of_process
    from kitty.fast_data_types import cmdline_of_process as cmdline_
    from kitty.fast_data_types import cwd_of_process as _cwd
    from kitty.fast_data_types import environ_of_process as _environ_of_process
    from kitty.fast_data_types import memory_of_process as _memory_of_process
    from kitty.fast_data_types import ppid_of_process as _ppid_of_process
    from kitty.fast_data_types import process_group_map as _process_group_map

    def cwd_of_process(pid: int) -> str:
        # The underlying code on macos returns a path with symlinks resolved
        # anyway but we use realpath for extra safety.
        return os.path.realpath(_cwd(pid), strict=True)

    def abspath_of_exe(pid: int) -> str:
        return os.path.realpath(_abspath_of_process(pid), strict=True)

    def process_group_map() -> DefaultDict[int, list[int]]:
        ans: DefaultDict[int, list[int]] = defaultdict(list)
        for pid, pgid in _process_group_map():
            ans[pgid].append(pid)
        return ans

    def cmdline_of_pid(pid: int) -> list[str]:
        return cmdline_(pid)

    def _ppid_of_live_process(pid: int) -> int:
        return _ppid_of_process(pid)

    def _get_descendants_of_macos(pid: int) -> set[int]:
        children_map: DefaultDict[int, list[int]] = defaultdict(list)
        for p in fast_data_types.get_all_processes():
            with suppress(Exception):
                children_map[_ppid_of_process(p)].append(p)
        result: set[int] = set()
        stack = list(children_map.get(pid, []))
        while stack:
            child = stack.pop()
            if child not in result:
                result.add(child)
                stack.extend(children_map.get(child, []))
        return result

    def children_of_process(pid: int) -> list[int]:
        ans = []
        for p in fast_data_types.get_all_processes():
            with suppress(Exception):
                if _ppid_of_process(p) == pid:
                    ans.append(p)
        return ans

    def memory_used_by_process_tree_rooted_at(pid: int, check_if_cgroup_root: bool = False) -> int:
        with suppress(Exception):
            pids = _get_descendants_of_macos(pid)
            total = _memory_of_process(pid)  # raises if pid doesn't exist
            for p in pids:
                with suppress(Exception):
                    total += _memory_of_process(p)
            return total
        return -1
else:

    def cmdline_of_pid(pid: int) -> list[str]:
        with open(f'/proc/{pid}/cmdline', 'rb') as f:
            return list(filter(None, f.read().decode('utf-8').split('\0')))

    if is_freebsd:

        def cwd_of_process(pid: int) -> str:
            import subprocess

            cp = subprocess.run(['pwdx', str(pid)], capture_output=True)
            if cp.returncode != 0:
                raise ValueError(f'Failed to find cwd of process with pid: {pid}')
            ans = cp.stdout.decode('utf-8', 'replace').split()[1]
            return os.path.realpath(ans, strict=True)
    else:

        def cwd_of_process(pid: int) -> str:
            # We use realpath instead of readlink to match macOS behavior where
            # the underlying OS API returns real paths.
            ans = f'/proc/{pid}/cwd'
            return os.path.realpath(ans, strict=True)

    def _environ_of_process(pid: int) -> str:
        with open(f'/proc/{pid}/environ', 'rb') as f:
            return f.read().decode('utf-8')

    def process_group_map() -> DefaultDict[int, list[int]]:
        ans: DefaultDict[int, list[int]] = defaultdict(list)
        for x in os.listdir('/proc'):
            try:
                pid = int(x)
            except Exception:
                continue
            try:
                with open(f'/proc/{x}/stat', 'rb') as f:
                    raw = f.read().decode('utf-8')
            except OSError:
                continue
            try:
                q = int(raw.split(' ', 5)[4])
            except Exception:
                continue
            ans[q].append(pid)
        return ans

    def abspath_of_exe(pid: int) -> str:
        return os.path.realpath(f'/proc/{pid}/exe', strict=True)

    @run_once
    def proc_children_supported() -> bool:
        # Needs a kernel built with CONFIG_PROC_CHILDREN
        pid = os.getpid()
        return os.path.exists(f'/proc/{pid}/task/{pid}/children')

    def _children_from_task_files(pid: int) -> list[int]:
        # Each thread has its own list of children, and multi-threaded programs
        # such as kitten can create children from any thread
        ans: list[int] = []
        for tid in os.listdir(f'/proc/{pid}/task'):
            with suppress(FileNotFoundError):  # thread exited
                with open(f'/proc/{pid}/task/{tid}/children', 'rb') as f:
                    ans.extend(map(int, f.read().split()))
        return ans

    def _state_and_ppid_of_process(pid: int) -> tuple[bytes, int]:
        with open(f'/proc/{pid}/stat', 'rb') as f:
            raw = f.read()
        # The process name can contain spaces and parentheses
        state, ppid = raw[raw.rindex(b')') + 2 :].split()[:2]
        return state, int(ppid)

    def _ppid_of_process(pid: int) -> int:
        return _state_and_ppid_of_process(pid)[1]

    def _ppid_of_live_process(pid: int) -> int:
        state, ppid = _state_and_ppid_of_process(pid)
        if state == b'Z':
            raise ProcessLookupError(f'The process {pid} has exited')
        return ppid

    def _children_map() -> DefaultDict[int, list[int]]:
        ans: DefaultDict[int, list[int]] = defaultdict(list)
        try:
            entries = os.listdir('/proc')
        except OSError:  # no procfs, for example on FreeBSD
            return ans
        for x in entries:
            if not x.isdigit():
                continue
            with suppress(OSError, ValueError, IndexError):
                pid = int(x)
                ans[_ppid_of_process(pid)].append(pid)
        return ans

    def children_of_process(pid: int) -> list[int]:
        if proc_children_supported():
            try:
                return _children_from_task_files(pid)
            except FileNotFoundError:  # process exited
                return []
        return _children_map().get(pid, [])

    def _get_descendants_of(pid: int) -> set[int]:
        result: set[int] = set()
        # Without per thread children files, build the full map only once
        get_children: Callable[[int], list[int]] = children_of_process if proc_children_supported() else _children_map().__getitem__
        stack = [pid]
        while stack:
            for child in get_children(stack.pop()):
                if child not in result:
                    result.add(child)
                    stack.append(child)
        return result

    def _memory_from_smaps_rollup(pid: int) -> int:
        with open(f'/proc/{pid}/smaps_rollup') as f:
            for line in f:
                if line.startswith('Pss:'):
                    return int(line.split()[1]) * 1024
        return 0

    def memory_used_by_process_tree_rooted_at(pid: int, check_if_cgroup_root: bool = False) -> int:
        with suppress(Exception):
            with open(f'/proc/{pid}/cgroup') as f:
                cgroup_line = f.readline().strip()
            cgroup_path = cgroup_line.split(':')[2].lstrip('/')
            cgroup_dir = os.path.join('/sys/fs/cgroup', cgroup_path)

            use_cgroup = True
            descendants: set[int] | None = None
            if check_if_cgroup_root:
                with suppress(OSError):
                    with open(os.path.join(cgroup_dir, 'cgroup.procs')) as f:
                        cgroup_pids = {int(x) for x in f.read().split() if x}
                    descendants = _get_descendants_of(pid)
                    descendants.add(pid)
                    use_cgroup = cgroup_pids <= descendants

            if use_cgroup:
                target_keys = {'anon', 'shmem', 'kernel', 'sock', 'zswap'}
                mem_bytes = 0
                with open(os.path.join(cgroup_dir, 'memory.stat')) as f:
                    for line in f:
                        parts = line.split()
                        if parts[0] in target_keys:
                            mem_bytes += int(parts[1])
                return mem_bytes

            # cgroup contains processes outside our tree; sum PSS per process
            if descendants is None:
                descendants = _get_descendants_of(pid)
                descendants.add(pid)
            mem_bytes = 0
            for p in descendants:
                with suppress(OSError):
                    mem_bytes += _memory_from_smaps_rollup(p)
            return mem_bytes
        return -1


@run_once
def checked_terminfo_dir() -> str | None:
    return terminfo_dir if os.path.isdir(terminfo_dir) else None


class CachedProcessData:
    cached_result: DefaultDict[int, list[int]] | None = None
    cache_active: bool = False
    cache_at: float = 0
    ttl: float = 1

    def process_group_map(self) -> DefaultDict[int, list[int]]:
        use_cache = self.cache_active
        if not use_cache and fast_data_types.is_render_in_progress():
            # Code called while rendering, such as for the tab bar, shares the map
            # between renders for ttl seconds
            use_cache = monotonic() - self.cache_at <= self.ttl
        if self.cached_result is None or not use_cache:
            try:
                self.cached_result = process_group_map()
            except Exception:
                self.cached_result = defaultdict(list)
            self.cache_at = monotonic()
        return self.cached_result

    def processes_in_group(self, grp: int) -> list[int]:
        return self.process_group_map()[grp]

    def clear_cache(self) -> None:
        self.cached_result = None
        self.cache_at = 0

    def start_caching(self, refresh: bool = False) -> bool:
        prev, self.cache_active = self.cache_active, True
        if refresh or monotonic() - self.cache_at > self.ttl:
            self.clear_cache()
        return prev

    def stop_caching(self, prev: bool) -> None:
        self.cache_active = prev


process_data_cache = CachedProcessData()
processes_in_group = process_data_cache.processes_in_group


@contextmanager
def cached_process_data() -> Generator[None, None, None]:
    orig = process_data_cache.start_caching(refresh=True)
    try:
        yield
    finally:
        process_data_cache.stop_caching(orig)


def session_id(pids: Iterable[int]) -> int:
    for pid in pids:
        with suppress(OSError):
            if (sid := os.getsid(pid)) > -1:
                return sid
    return -1


def parse_environ_block(data: str) -> dict[str, str]:
    """Parse a C environ block of environment variables into a dictionary."""
    # The block is usually raw data from the target process.  It might contain
    # trailing garbage and lines that do not look like assignments.
    ret: dict[str, str] = {}
    pos = 0

    while True:
        next_pos = data.find('\0', pos)
        # nul byte at the beginning or double nul byte means finish
        if next_pos <= pos:
            break
        # there might not be an equals sign
        equal_pos = data.find('=', pos, next_pos)
        if equal_pos > pos:
            key = data[pos:equal_pos]
            value = data[equal_pos + 1 : next_pos]
            ret[key] = value
        pos = next_pos + 1

    return ret


def environ_of_process(pid: int) -> dict[str, str]:
    return parse_environ_block(_environ_of_process(pid))


def process_env(env: Mapping[str, str] | None = None) -> dict[str, str]:
    ans = dict(os.environ if env is None else env)
    ssl_env_var = getattr(sys, 'kitty_ssl_env_var', None)
    if ssl_env_var is not None:
        ans.pop(ssl_env_var, None)
    ans.pop('XDG_ACTIVATION_TOKEN', None)
    ans.pop('VTE_VERSION', None)  # Used by the stupid VTE shell integration script that is installed system wide, sigh
    ans.pop('KITTY_SI_RUN_COMMAND_AT_STARTUP', None)
    return ans


def default_env() -> dict[str, str]:
    ans: dict[str, str] | None = getattr(default_env, 'env', None)
    if ans is None:
        return process_env()
    return ans


def set_default_env(val: dict[str, str] | None = None) -> None:
    env = process_env().copy()
    has_lctype = False
    if val:
        has_lctype = 'LC_CTYPE' in val
        env.update(val)
    setattr(default_env, 'env', env)
    setattr(default_env, 'lc_ctype_set_by_user', has_lctype)


def set_LANG_in_default_env(val: str) -> None:
    default_env().setdefault('LANG', val)


def openpty() -> tuple[int, int]:
    master, slave = os.openpty()  # Note that master and slave are in blocking mode
    os.set_inheritable(slave, True)
    os.set_inheritable(master, False)
    fast_data_types.set_iutf8_fd(master, True)
    return master, slave


@run_once
def getpid() -> str:
    return str(os.getpid())


@run_once
def base64_terminfo_data() -> str:
    return (b'b64:' + fast_data_types.base64_encode(fast_data_types.terminfo_data(), True)).decode('ascii')


class ProcessDesc(TypedDict):
    cwd: str | None
    pid: int
    cmdline: Sequence[str] | None


def _as_in_cmdline(args: Sequence[str]) -> tuple[str, ...]:
    # cmdline_of_pid() drops empty arguments on Linux
    return tuple(args) if is_macos else tuple(filter(None, args))


def _is_program(arg0: str, name: str) -> bool:
    # Whether arg0 is that of the program run as name. Programs run by name
    # can have the path they were found at as argv[0], for example, when run
    # by the hold kitten, or when they are scripts.
    return arg0 == name or (os.sep not in name and os.path.basename(arg0) == name)


def _runs_as_script(cmdline: tuple[str, ...], name: str, args: tuple[str, ...]) -> bool:
    # Scripts are run by their interpreter as: interpreter [interpreter args]
    # script_path args
    i = len(cmdline) - len(args) - 1
    return i > 0 and cmdline[i + 1 :] == args and _is_program(cmdline[i], name)


class KittyWrapper(NamedTuple):
    # The argv the wrapper process was started with
    argv: tuple[str, ...]
    # True if the wrapper might replace itself (via exec) with something
    # else, at which point it is no longer a wrapper
    replaces_itself: bool
    # For wrappers that might be scripts, all the arguments the wrapper is run
    # with, including the wrapped command, after its own argv[0]
    script_args: tuple[str, ...] | None = None

    def matches_cmdline(self, cmdline: Sequence[str]) -> bool:
        """True if cmdline, from cmdline_of_pid(), is that of the wrapper"""
        argv, cmdline = _as_in_cmdline(self.argv), tuple(cmdline)
        if not argv or not cmdline:
            return False
        if _is_program(cmdline[0], argv[0]) and cmdline[1 : len(argv)] == argv[1:]:
            return True
        # Since script_args includes the wrapped command, the command cannot
        # match after the wrapper has exec-ed it.
        return self.script_args is not None and _runs_as_script(cmdline, argv[0], _as_in_cmdline(self.script_args))

    def runs_command(self, cmdline: Sequence[str]) -> bool:
        """True if cmdline, from cmdline_of_pid(), is that of the command
        the wrapper runs, as long as the command has not exec-ed something else"""
        if self.script_args is None:
            return False
        command, cmdline = _as_in_cmdline(self.script_args[len(self.argv) - 1 :]), tuple(cmdline)
        if not command or not cmdline:
            return False
        if _is_program(cmdline[0], command[0]) and cmdline[1:] == command[1:]:
            return True
        # The cmdline of the wrapper itself also ends with the command
        return _runs_as_script(cmdline, command[0], command[1:]) and not self.matches_cmdline(cmdline)


child_counter = count()


class PreparedCommand(NamedTuple):
    """What to actually run for the command of a window"""

    exe: str
    argv: tuple[str, ...]
    env: tuple[str, ...]
    cwd: str
    pass_fds: tuple[int, ...]
    # An environment variable to which the pid of the process must be appended
    env_with_pid: str | None


class BaseChild:
    """The program running in a window. This class works out what to run,
    sub-classes run it and provide information about the running program."""

    # Only ever the pid of a child process of this kitty process, as it is
    # waited for. The other pids below are for information, they can be from
    # another computer, so do not send signals to them or read their data.
    pid: int | None = None
    # The session of the domain the program is in, if any
    domain_session: str = ''
    # Set if the program is known to have ended before its window is closed
    wait_status: int | None = None
    # Wrapper processes kitty itself inserted around the command, outermost first
    kitty_wrappers: tuple[KittyWrapper, ...] = ()
    # Whether the window is of no use once kitty quits, so that it is not saved in session files
    is_temporary: bool = False

    def __init__(
        self,
        argv: Sequence[str],
        cwd: str,
        stdin: 'bytes | StdinStream | None' = None,
        env: dict[str, str] | None = None,
        cwd_from: Optional['CwdRequest'] = None,
        is_clone_launch: str = '',
        add_listen_on_env_var: bool = True,
        hold: bool = False,
        pass_fds: tuple[int, ...] = (),
        remote_control_fd: int = -1,
        process_exit_token_fd: int = -1,
        hold_after_ssh: bool = False,
        startup_command_via_shell_integration: Sequence[str] | str = (),
        launch_request: Optional['LaunchRequest'] = None,
        expand_cwd: bool = True,
    ):
        self.is_clone_launch = is_clone_launch
        self.launch_request = launch_request
        self.id = next(child_counter)
        # Used to cache the root pid, see Child.root_pid
        self.wrapper_children: dict[int, int] = {}
        self.wrappers_seen: set[int] = set()
        self.add_listen_on_env_var = add_listen_on_env_var
        self.argv = list(argv)
        self.pass_fds = pass_fds
        self.remote_control_fd = remote_control_fd
        # The pipe with the token for launch --hold --wait-for-child-to-exit, see launch()
        self.process_exit_token_fd = process_exit_token_fd
        self.cwd_from = cwd_from
        if cwd_from:
            try:
                cwd = cwd_from.modify_argv_for_launch_with_cwd(self.argv, env, hold_after_ssh=hold_after_ssh) or cwd
            except Exception as err:
                log_error(f'Failed to read cwd of {cwd_from} with error: {err}')
        elif not cwd:
            cwd = os.getcwd()
        elif expand_cwd:
            # cwd values from sessions are already expanded, see Tab.launch_child()
            cwd = os.path.expandvars(os.path.expanduser(cwd))
        self.cwd = os.path.abspath(cwd)
        self.stdin = stdin
        self.env = env or {}
        self.startup_command_via_shell_integration = startup_command_via_shell_integration
        self.final_env: dict[str, str] = {}
        # The command is kept as requested, the executable it resolves to
        # is used to identify it
        self.resolved_exe = (which(self.argv[0]) or self.argv[0]) if self.argv else ''
        self.is_default_shell = bool(self.argv and is_same_executable(self.resolved_exe, shell_path))
        self.should_run_via_run_shell_kitten = is_macos and self.is_default_shell
        self.hold = hold

    def use_resolved_exe_if_not_in_path(self, path: str | None) -> None:
        # The command is run as requested, so that it is looked up in PATH
        # by any wrapper that runs it and sees itself as invoked, the way a
        # shell would run it. Unless PATH would not find the executable kitty
        # found, for example, via exe_search_path, in which case the full path
        # to the executable is used. A path of None means the lookup cannot be
        # predicted, so the full path is always used.
        if not self.argv:
            return
        name = self.argv[0]
        if os.sep in name or self.resolved_exe == name:
            return
        if path is None:
            self.argv[0] = self.resolved_exe
            return
        import shutil

        if path:
            # Resolve relative PATH entries from the child's working directory.
            path = os.pathsep.join(os.path.join(self.cwd, x) for x in path.split(os.pathsep))
            found = shutil.which(name, path=path)
        else:
            # An empty PATH searches the child's working directory.
            found = shutil.which(os.path.join(self.cwd, name))
        if found is not None:
            try:
                if os.path.samefile(found, self.resolved_exe):
                    return
            except OSError as err:
                log_error(f'Failed to compare {found} with {self.resolved_exe} with error: {err}')
        self.argv[0] = self.resolved_exe

    def get_final_env(self) -> tuple[dict[str, str], bool]:
        from kitty.options.utils import DELETE_ENV_VAR

        env = default_env().copy()
        opts = fast_data_types.get_options()
        boss = fast_data_types.get_boss()
        if (
            is_macos
            and env.get('LC_CTYPE') == 'UTF-8'
            and not getattr(sys, 'kitty_run_data').get('lc_ctype_before_python')
            and not getattr(default_env, 'lc_ctype_set_by_user', False)
        ):
            del env['LC_CTYPE']
        env.update(self.env)
        env['TERM'] = opts.term
        env['COLORTERM'] = 'truecolor'
        env['KITTY_PID'] = getpid()
        env['KITTY_PUBLIC_KEY'] = boss.encryption_public_key
        if self.remote_control_fd > -1:
            env['KITTY_LISTEN_ON'] = f'fd:{self.remote_control_fd}'
        elif self.add_listen_on_env_var and boss.listening_on:
            env['KITTY_LISTEN_ON'] = boss.listening_on
        else:
            env.pop('KITTY_LISTEN_ON', None)
        env.pop('KITTY_STDIO_FORWARDED', None)
        # Set when kitty itself is run in a window belonging to a domain
        for k in ('KITTY_DOMAIN', 'KITTY_DOMAIN_WINDOW', 'KITTY_DOMAIN_PID'):
            env.pop(k, None)
        if self.cwd:
            # needed in case cwd is a symlink, in which case shells
            # can use it to display the current directory name rather
            # than the resolved path
            env['PWD'] = self.cwd
        if opts.terminfo_type == 'path':
            tdir = checked_terminfo_dir()
            if tdir:
                env['TERMINFO'] = tdir
        elif opts.terminfo_type == 'direct':
            env['TERMINFO'] = base64_terminfo_data()
        env['KITTY_INSTALLATION_DIR'] = kitty_base_dir
        path: str | None = env.get('PATH', DELETE_ENV_VAR)
        if self.hold and (not path or path is DELETE_ENV_VAR):
            # The hold kitten looks up the program in Go, which does not search
            # the working directory for an empty PATH and uses its own default
            # search path for an unset PATH
            path = None
        elif path is DELETE_ENV_VAR:
            path = os.defpath
        self.use_resolved_exe_if_not_in_path(path)
        self.unmodified_argv = list(self.argv)
        if not self.should_run_via_run_shell_kitten and 'disabled' not in opts.shell_integration:
            from .shell_integration import modify_shell_environ

            modify_shell_environ(opts, env, self.argv)
        env = {k: v for k, v in env.items() if v is not DELETE_ENV_VAR}
        if self.is_clone_launch:
            env['KITTY_IS_CLONE_LAUNCH'] = self.is_clone_launch
            self.is_clone_launch = '1'  # free memory
        else:
            env.pop('KITTY_IS_CLONE_LAUNCH', None)
        must_run_startup_command_via_kitten = False
        if self.startup_command_via_shell_integration:
            if isinstance(self.startup_command_via_shell_integration, str):
                env['KITTY_SI_RUN_COMMAND_AT_STARTUP'] = self.startup_command_via_shell_integration
            else:
                from .shell_integration import join

                scmd = self.argv or resolved_shell(fast_data_types.get_options())
                try:
                    env['KITTY_SI_RUN_COMMAND_AT_STARTUP'] = join(scmd[0], self.startup_command_via_shell_integration)
                except Exception:
                    must_run_startup_command_via_kitten = True  # unknown shell
        return env, must_run_startup_command_via_kitten

    def prepare_command(self) -> PreparedCommand:
        """Must be called only once, as it modifies this object and runs the launch wrapper of the user"""
        opts = fast_data_types.get_options()
        self.final_env, must_run_startup_command_via_kitten = self.get_final_env()
        argv = list(self.argv)
        kitty_wrappers: list[KittyWrapper] = []
        login_argv: list[str] = []
        cwd = self.cwd
        pass_fds = self.pass_fds
        if self.remote_control_fd > -1:
            pass_fds += (self.remote_control_fd,)
        if self.should_run_via_run_shell_kitten or must_run_startup_command_via_kitten:
            # bash will only source ~/.bash_profile if it detects it is a login
            # shell (see the invocation section of the bash man page), which it
            # does if argv[0] is prefixed by a hyphen see
            # https://github.com/kovidgoyal/kitty/issues/247
            # it is apparently common to use ~/.bash_profile instead of the
            # more correct ~/.bashrc on macOS to setup env vars, so if
            # the default shell is used prefix argv[0] by '-'
            #
            # it is arguable whether graphical terminals should start shells
            # in login mode in general, there are at least a few Linux users
            # that also make this incorrect assumption, see for example
            # https://github.com/kovidgoyal/kitty/issues/1870
            # xterm, urxvt, konsole and gnome-terminal do not do it in my
            # testing.
            import shlex

            ksi = ' '.join(opts.shell_integration)
            if ksi == 'invalid':
                ksi = 'enabled'
            argv = [kitten_exe(), 'run-shell', '--shell', shlex.join(argv), '--shell-integration', ksi]
            if must_run_startup_command_via_kitten:
                argv.extend(self.startup_command_via_shell_integration)
            if is_macos and not pass_fds and not opts.forward_stdio:
                # In addition for getlogin() to work we need to run the shell
                # via the /usr/bin/login wrapper, sigh.
                # And login on macOS looks for .hushlogin in CWD instead of
                # HOME, bloody idiotic so we cant cwd when running it.
                # https://github.com/kovidgoyal/kitty/issues/6511
                # login closes inherited file descriptors so dont use it when
                # forward_stdio or pass_fds are used.
                import pwd

                user = pwd.getpwuid(os.geteuid()).pw_name
                if cwd:
                    argv.append('--cwd=' + cwd)
                    cwd = os.path.expanduser('~')
                login_argv = ['/usr/bin/login', '-f', '-l', '-p', user]
                argv = login_argv + argv
                kitty_wrappers.insert(0, KittyWrapper(tuple(login_argv), False))
        # Use the executable the command was resolved to, if it is still
        # what is run, so that the wrapper and kitty agree on what it is
        self.final_exe = final_exe = self.resolved_exe if self.argv and argv[0] == self.argv[0] else (which(argv[0]) or argv[0])
        self.final_argv0 = argv[0]
        hold = self.hold
        if self.launch_request is not None:
            from .launch_wrapper import prefix_for_launch

            lp = prefix_for_launch(self.launch_request, self.argv, self.cwd, self.final_env, unmodified_argv=self.unmodified_argv, hold=hold)
            if user_prefix := tuple(lp.argv):
                # The wrapper can choose to hold the window itself, for
                # example, so that the shell runs inside it
                hold = hold and not lp.handles_hold
                # The user's wrapper goes inside /usr/bin/login, if present,
                # but outside everything else, so that kitty's own helpers
                # such as the run-shell kitten see the actual command.
                pos = len(login_argv) if login_argv else 0
                argv[pos:pos] = user_prefix
                if pos == 0:
                    final_exe = which(argv[0]) or argv[0]
                # The wrapper either replaces itself with the command or runs
                # it as a child, either way it is not the root process
                wrapper_argv, inner_hold_argv = user_prefix, ()
                if self.hold and lp.handles_hold:
                    # The wrapper holds the window via hold_prefix() at the
                    # end of its prefix, which is a kitty helper to skip over
                    held = tuple(cmdline_for_hold())
                    if user_prefix[-len(held) :] == held:
                        wrapper_argv, inner_hold_argv = user_prefix[: -len(held)], held
                if wrapper_argv:
                    kitty_wrappers.append(KittyWrapper(wrapper_argv, True, tuple(argv[pos + 1 :])))
                if inner_hold_argv:
                    kitty_wrappers.append(KittyWrapper(inner_hold_argv, True))
        from .program_status import PROCESS_EXIT_TOKEN_FD_ENV_VAR

        # Any value of this in the environment is stale, copied from another process
        self.final_env.pop(PROCESS_EXIT_TOKEN_FD_ENV_VAR, None)
        env_items = [f'{k}={v}' for k, v in self.final_env.items()]
        env_with_pid: str | None = None
        if hold:
            hold_argv = cmdline_for_hold()
            argv = hold_argv + argv
            final_exe = argv[0]
            # run-shell runs the command as a child and then execs the shell
            kitty_wrappers.insert(0, KittyWrapper(tuple(hold_argv), True))
            if self.process_exit_token_fd > -1:
                # Only for this run-shell, which is run first, so that it takes
                # the token before anything else runs. It is not given to a
                # launch wrapper that holds the window, as it may not pass it
                # to the run-shell it runs, but to the command. The identity of
                # the pipe and the pid of the child, which run-shell is exec()ed
                # as, are included, so that run-shell does not use some other
                # file that has the same number when the variable is stale.
                st = os.fstat(self.process_exit_token_fd)
                pass_fds += (self.process_exit_token_fd,)
                env_with_pid = f'{PROCESS_EXIT_TOKEN_FD_ENV_VAR}={self.process_exit_token_fd}:{st.st_dev}:{st.st_ino}:'
        self.kitty_wrappers = tuple(kitty_wrappers)
        return PreparedCommand(final_exe, tuple(argv), tuple(env_items), cwd, pass_fds, env_with_pid)

    @property
    def domain_address(self) -> str:
        """The domain whose daemon runs the program, so that it keeps running when the OS window is closed or kitty quits"""
        return ''

    @property
    def remote_domain(self) -> str:
        """The domain, if it is on another computer. Paths, pids, etc. are then those of that computer."""
        return ''

    @property
    def uid_in_domain(self) -> str:
        """The uid of the window in the domain, if the domain has it"""
        return ''

    @property
    def ssh_request_id(self) -> str:
        """Identifies this window to the ssh kitten running in it, if it cannot be identified by its window id"""
        return ''

    @property
    def has_ended(self) -> bool:
        """Whether the window is only showing the output of a program that has ended"""
        return False

    # The methods below are implemented by sub-classes

    def fork(self) -> int | None:
        raise NotImplementedError('Sub-classes must implement this')

    def add_to_monitor(self, monitor: fast_data_types.ChildMonitor, window_id: int, screen: fast_data_types.Screen) -> None:
        raise NotImplementedError('Sub-classes must implement this')

    def resize(self, monitor: fast_data_types.ChildMonitor, window_id: int, size: tuple[int, int, int, int]) -> None:
        """size is: lines, columns, width in pixels, height in pixels"""
        raise NotImplementedError('Sub-classes must implement this')

    def mark_terminal_ready(self) -> None:
        raise NotImplementedError('Sub-classes must implement this')

    def notify_on_exit(self, callback: Callable[[int, Exception | None], None]) -> None:
        """Call callback with the wait status when the program exits. Must be called after fork()."""
        raise NotImplementedError('Sub-classes must implement this')

    @property
    def is_read_only(self) -> bool:
        """Whether the window only shows what a program does in another kitty"""
        return False

    def on_key_while_read_only(self, ev: fast_data_types.KeyEvent) -> None:
        """Keys are not sent to the program when is_read_only is set"""

    @property
    def is_disconnected(self) -> bool:
        """Whether the window currently has no connection to a program that is not run by this process"""
        return False

    def on_io_ended(self) -> bool:
        """Called when nothing more can be read from the program. Return True to keep the window."""
        return False

    def on_key_while_disconnected(self, ev: fast_data_types.KeyEvent) -> None:
        pass

    def on_close_requested(self) -> None:
        """Called when the window was closed, but not when its OS window was closed or kitty is quitting"""

    def on_window_destroyed(self) -> None:
        pass

    def signal_foreground_process(self, *signals: int) -> None:
        raise NotImplementedError('Sub-classes must implement this')

    def cmdline_of_pid(self, pid: int) -> list[str]:
        raise NotImplementedError('Sub-classes must implement this')

    @property
    def root_pid(self) -> int | None:
        raise NotImplementedError('Sub-classes must implement this')

    @property
    def pid_for_cwd(self) -> int | None:
        raise NotImplementedError('Sub-classes must implement this')

    @property
    def cmdline(self) -> list[str]:
        raise NotImplementedError('Sub-classes must implement this')

    @property
    def current_cwd(self) -> str | None:
        raise NotImplementedError('Sub-classes must implement this')

    @property
    def environ(self) -> dict[str, str]:
        raise NotImplementedError('Sub-classes must implement this')

    @property
    def foreground_processes(self) -> list[ProcessDesc]:
        raise NotImplementedError('Sub-classes must implement this')

    @property
    def background_processes(self) -> list[ProcessDesc]:
        raise NotImplementedError('Sub-classes must implement this')

    @property
    def foreground_cmdline(self) -> list[str]:
        raise NotImplementedError('Sub-classes must implement this')

    @property
    def foreground_environ(self) -> dict[str, str]:
        raise NotImplementedError('Sub-classes must implement this')

    def get_foreground_cwd(self, oldest: bool = False) -> str | None:
        raise NotImplementedError('Sub-classes must implement this')

    def get_foreground_exe(self, oldest: bool = False) -> str | None:
        raise NotImplementedError('Sub-classes must implement this')

    @property
    def foreground_cwd(self) -> str | None:
        return self.get_foreground_cwd()

    def send_signal_for_key(self, key_num: bytes) -> bool:
        raise NotImplementedError('Sub-classes must implement this')

    def reset_termios_state(self) -> None:
        raise NotImplementedError('Sub-classes must implement this')

    def get_memory_used_by_child(self) -> int:
        """In bytes, negative if unknown"""
        raise NotImplementedError('Sub-classes must implement this')


class Child(BaseChild):
    """A program run by this kitty process in a pty"""

    child_fd: int | None = None
    initial_termios_state: list[Any] | None = None
    forked = False
    resolved_root_pid: int | None = None
    terminal_ready_fd: int = -1

    def fork(self) -> int | None:
        if self.forked:
            return None
        opts = fast_data_types.get_options()
        self.forked = True
        cmd = self.prepare_command()
        stdin, self.stdin = self.stdin, None
        fds: list[int] = []
        try:
            fds.extend(openpty())
            fds.extend(os.pipe())
            if stdin is not None:
                fds.extend(os.pipe())
            master, slave, ready_read_fd, ready_write_fd = fds[:4]
            os.set_inheritable(ready_write_fd, False)
            os.set_inheritable(ready_read_fd, True)
            if stdin is not None:
                stdin_read_fd, stdin_write_fd = fds[4:]
                os.set_inheritable(stdin_write_fd, False)
                os.set_inheritable(stdin_read_fd, True)
            else:
                stdin_read_fd = stdin_write_fd = -1
            self.initial_termios_state = termios.tcgetattr(master)
            pid = fast_data_types.spawn(
                cmd.exe,
                cmd.cwd,
                cmd.argv,
                cmd.env,
                master,
                slave,
                stdin_read_fd,
                stdin_write_fd,
                ready_read_fd,
                ready_write_fd,
                tuple(handled_signals),
                kitten_exe(),
                opts.forward_stdio,
                cmd.pass_fds,
                cmd.env_with_pid,
            )
        except BaseException:
            for fd in fds:
                os.close(fd)
            raise
        os.close(slave)
        self.pid = pid
        self.child_fd = master
        if stdin is not None:
            os.close(stdin_read_fd)
            if isinstance(stdin, bytes):
                fast_data_types.thread_write(stdin_write_fd, stdin)
            else:
                stdin.start(stdin_write_fd)
        os.close(ready_read_fd)
        self.terminal_ready_fd = ready_write_fd
        if self.child_fd is not None:
            os.set_blocking(self.child_fd, False)
        if not is_macos:
            ppid = getpid()
            try:
                fast_data_types.systemd_move_pid_into_new_scope(pid, f'kitty-{ppid}-{self.id}.scope', f'kitty child process: {pid} launched by: {ppid}')
            except NotImplementedError:
                pass
            except OSError as err:
                log_error('Could not move child process into a systemd scope: ' + str(err))
        return pid

    def __del__(self) -> None:
        if self.terminal_ready_fd > -1:
            os.close(self.terminal_ready_fd)
        self.terminal_ready_fd = -1

    def notify_on_exit(self, callback: Callable[[int, Exception | None], None]) -> None:
        if self.pid is None:
            raise RuntimeError('Cannot wait for a program that has not been started')
        fast_data_types.get_boss().monitor_pid(self.pid, callback)

    def signal_foreground_process(self, *signals: int) -> None:
        pid = self.pid_for_cwd
        if pid is not None:
            for sig in signals:
                os.kill(pid, sig)

    def add_to_monitor(self, monitor: fast_data_types.ChildMonitor, window_id: int, screen: fast_data_types.Screen) -> None:
        assert self.pid is not None and self.child_fd is not None
        monitor.add_child(window_id, self.pid, self.child_fd, screen)

    def resize(self, monitor: fast_data_types.ChildMonitor, window_id: int, size: tuple[int, int, int, int]) -> None:
        monitor.resize_pty(window_id, *size)

    def mark_terminal_ready(self) -> None:
        os.close(self.terminal_ready_fd)
        self.terminal_ready_fd = -1

    def cmdline_of_pid(self, pid: int) -> list[str]:
        try:
            ans = cmdline_of_pid(pid)
        except Exception:
            ans = []
        if not ans and pid in (self.pid, self.root_pid):
            ans = list(self.argv)
        return ans

    def process_desc(self, pid: int) -> ProcessDesc:
        ans: ProcessDesc = {'pid': pid, 'cmdline': None, 'cwd': None}
        with suppress(Exception):
            ans['cmdline'] = self.cmdline_of_pid(pid)
        with suppress(Exception):
            ans['cwd'] = cwd_of_process(pid) or None
        return ans

    @property
    def foreground_processes(self) -> list[ProcessDesc]:
        if self.child_fd is None:
            return []
        try:
            pgrp = os.tcgetpgrp(self.child_fd)
            foreground_processes = processes_in_group(pgrp) if pgrp >= 0 else []
            return [self.process_desc(x) for x in foreground_processes]
        except Exception:
            return []

    @property
    def background_processes(self) -> list[ProcessDesc]:
        if self.child_fd is None:
            return []
        try:
            foreground_process_group_id = os.tcgetpgrp(self.child_fd)
            if foreground_process_group_id < 0:
                return []
            gmap = process_group_map()

            sid = session_id(gmap.get(foreground_process_group_id, ()))
            if sid < 0:
                return []
            ans: list[ProcessDesc] = []
            for grp_id, pids in gmap.items():
                if grp_id != foreground_process_group_id and session_id(pids) == sid:
                    ans.extend(map(self.process_desc, pids))
            return ans
        except Exception:
            return []

    @property
    def cmdline(self) -> list[str]:
        try:
            pid = self.root_pid
            assert pid is not None
            return self.cmdline_of_pid(pid) or list(self.argv)
        except Exception:
            return list(self.argv)

    @property
    def foreground_cmdline(self) -> list[str]:
        try:
            assert self.pid_for_cwd is not None
            return self.cmdline_of_pid(self.pid_for_cwd) or self.cmdline
        except Exception:
            return self.cmdline

    @property
    def environ(self) -> dict[str, str]:
        try:
            pid = self.root_pid
            assert pid is not None
            return environ_of_process(pid) or self.final_env.copy()
        except Exception:
            return self.final_env.copy()

    @property
    def current_cwd(self) -> str | None:
        with suppress(Exception):
            pid = self.root_pid
            assert pid is not None
            return cwd_of_process(pid)
        return None

    @staticmethod
    def _is_child_of(pid: int, ppid: int) -> bool:
        try:
            return _ppid_of_live_process(pid) == ppid
        except Exception:  # pid has exited
            return False

    @staticmethod
    def _wrapped_child(w: KittyWrapper, children: list[int]) -> tuple[int, bool]:
        # The child of the wrapper that is running the command and whether
        # it is certain to be the one
        if w.script_args is None:
            return min(children), len(children) == 1
        # A sole child can be a helper that stays alive after the wrapped
        # command starts. Cache it only if its command line matches.
        running_command = []
        for c in children:
            with suppress(Exception):  # child has exited
                if w.runs_command(cmdline_of_pid(c)):
                    running_command.append(c)
        return min(running_command or children), bool(running_command)

    @property
    def root_pid(self) -> int | None:
        """
        The pid of the process originally started when the window was created,
        skipping over any wrapper processes kitty itself inserted, such as
        /usr/bin/login on macOS. A wrapper is replaced by its child.
        """
        if self.resolved_root_pid is not None:
            return self.resolved_root_pid
        pid = self.pid
        if pid is None or not self.kitty_wrappers:
            return pid
        # Whether the result can never change and so can be cached
        final = True
        for i, w in enumerate(self.kitty_wrappers):
            if w.replaces_itself:
                try:
                    cmdline = tuple(cmdline_of_pid(pid))
                except Exception:
                    final = False
                    break
                if not w.matches_cmdline(cmdline):
                    # Either the wrapper has replaced itself, which is
                    # permanent, or it has not been exec-ed yet and the forked
                    # process is still running kitty code
                    final = final and i in self.wrappers_seen
                    break
                self.wrappers_seen.add(i)
                final = False  # it might replace itself later
            # A wrapper runs the command as its child, so cache it. However,
            # wrappers that run it as a child, rather than exec-ing it, can
            # run other children before, after or alongside it, such as a
            # script that runs some setup commands first, so check the cached
            # child is still running.
            child = self.wrapper_children.get(pid)
            if child is not None and not self._is_child_of(child, pid):
                del self.wrapper_children[pid]
                child = None
            if child is None:
                try:
                    children = children_of_process(pid)
                except Exception as err:
                    log_error(f'Failed to get children of process {pid} with error: {err}')
                    final = False
                    break
                if not children:
                    # The wrapper has not started its child yet, or it has exited
                    final = False
                    break
                child, certain = self._wrapped_child(w, children)
                if certain:
                    self.wrapper_children[pid] = child
                else:
                    final = False
            pid = child
        if final:
            self.resolved_root_pid = pid
            self.wrapper_children.clear()
        return pid

    def get_pid_for_cwd(self, oldest: bool = False) -> int | None:
        with suppress(Exception):
            assert self.child_fd is not None
            pgrp = os.tcgetpgrp(self.child_fd)
            foreground_processes = processes_in_group(pgrp) if pgrp >= 0 else []
            if foreground_processes:
                # there is no easy way that I know of to know which process is the
                # foreground process in this group from the users perspective,
                # so we assume the one with the highest PID is as that is most
                # likely to be the newest process. This situation can happen
                # for example with a shell script such as:
                # #!/bin/bash
                # cd /tmp
                # vim
                # With this script , the foreground process group will contain
                # both the bash instance running the script and vim.
                return min(foreground_processes) if oldest else max(foreground_processes)
        return self.root_pid

    @property
    def pid_for_cwd(self) -> int | None:
        return self.get_pid_for_cwd()

    def get_foreground_cwd(self, oldest: bool = False) -> str | None:
        with suppress(Exception):
            pid = self.get_pid_for_cwd(oldest)
            if pid is not None:
                return cwd_of_process(pid) or None
        return None

    def get_foreground_exe(self, oldest: bool = False) -> str | None:
        with suppress(Exception):
            pid = self.get_pid_for_cwd(oldest)
            if pid is not None:
                c = cmdline_of_pid(pid)
                if c:
                    return c[0]
        return None

    @property
    def foreground_environ(self) -> dict[str, str]:
        pid = self.pid_for_cwd
        if pid is not None:
            with suppress(Exception):
                return environ_of_process(pid)
        pid = self.root_pid
        if pid is not None:
            with suppress(Exception):
                return environ_of_process(pid)
        return {}

    def send_signal_for_key(self, key_num: bytes) -> bool:
        import signal

        if self.child_fd is None:
            return False
        t = termios.tcgetattr(self.child_fd)
        if not t[3] & termios.ISIG:
            return False
        cc = t[-1]
        if key_num == cc[termios.VINTR]:
            s: signal.Signals = signal.SIGINT
        elif key_num == cc[termios.VSUSP]:
            s = signal.SIGTSTP
        elif key_num == cc[termios.VQUIT]:
            s = signal.SIGQUIT
        else:
            return False
        pgrp = os.tcgetpgrp(self.child_fd)
        os.killpg(pgrp, s)
        return True

    def reset_termios_state(self, when: int = termios.TCSANOW) -> None:
        if self.initial_termios_state is not None and self.child_fd is not None:
            try:
                termios.tcsetattr(self.child_fd, when, self.initial_termios_state)
            except OSError:
                pass

    def get_memory_used_by_child(self) -> int:
        if self.pid is None:
            return -1
        return memory_used_by_process_tree_rooted_at(self.pid, check_if_cgroup_root=False)
