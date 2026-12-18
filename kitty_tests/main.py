#!/usr/bin/env python
# License: GPLv3 Copyright: 2021, Kovid Goyal <kovid at kovidgoyal.net>

import importlib
import io
import json
import os
import re
import select
import shutil
import subprocess
import sys
import time
import unittest
from collections.abc import Callable, Generator, Iterable, Iterator, Sequence
from contextlib import contextmanager, suppress
from functools import lru_cache
from tempfile import TemporaryDirectory, mkdtemp
from typing import (
    Any,
    NoReturn,
    Optional,
)

from kitty.constants import list_kitty_resources

from . import is_ci

PARALLEL_THRESHOLD = 20
# On macOS the AddressSanitizer runtime that ships with recent Xcode uses
# os_unfair_lock for its internal mutexes and registers pthread_atfork()
# handlers that lock its stack depot before fork() and unlock it in the child.
# However, libSystem runs its own child side fork handlers, such as
# xpc_atfork_child() and _notify_fork_child(), which allocate memory, before
# the pthread_atfork() child handlers. Allocating memory records a stack trace in the stack depot and if
# that needs a new storage block, the child tries to acquire a lock held by a
# thread that does not exist in the child. os_unfair_lock detects this as lock
# corruption and aborts, which causes macOS to kill the forked child with
# SIGKILL before it gets to exec(). Using userspace mutexes makes ASAN skip
# locking in its fork handlers, avoiding the problem.
ASAN_OPTIONS = 'detect_leaks=0' + (':use_userspace_mutexes=1' if sys.platform == 'darwin' else '')


def itertests(suite: unittest.TestSuite) -> Generator[unittest.TestCase, None, None]:
    stack = [suite]
    while stack:
        suite = stack.pop()
        for test in suite:
            if isinstance(test, unittest.TestSuite):
                stack.append(test)
                continue
            if test.__class__.__name__ == 'ModuleImportFailure':
                raise Exception('Failed to import a test module: %s' % test)
            yield test


def find_all_tests(package: str = '', excludes: Sequence[str] = ('main', 'gr')) -> unittest.TestSuite:
    suits = []
    if not package:
        package = __name__.rpartition('.')[0] if '.' in __name__ else 'kitty_tests'
    for x in sorted(list_kitty_resources(package)):
        name, ext = os.path.splitext(x)
        if ext in ('.py', '.pyc') and name not in excludes:
            m = importlib.import_module(package + '.' + x.partition('.')[0])
            suits.append(unittest.defaultTestLoader.loadTestsFromModule(m))
    return unittest.TestSuite(suits)


def filter_tests(suite: unittest.TestSuite, test_ok: Callable[[unittest.TestCase], bool]) -> unittest.TestSuite:
    ans = unittest.TestSuite()
    added: set[unittest.TestCase] = set()
    for test in itertests(suite):
        if test_ok(test) and test not in added:
            ans.addTest(test)
            added.add(test)
    return ans


def filter_tests_by_name(suite: unittest.TestSuite, *names: str) -> unittest.TestSuite:
    names_ = {x if x.startswith('test_') else 'test_' + x for x in names}

    def q(test: unittest.TestCase) -> bool:
        return test._testMethodName in names_

    return filter_tests(suite, q)


def filter_tests_by_module(suite: unittest.TestSuite, *names: str) -> unittest.TestSuite:
    names_ = frozenset(names)

    def q(test: unittest.TestCase) -> bool:
        m = test.__class__.__module__.rpartition('.')[-1]
        return m in names_

    return filter_tests(suite, q)


def type_check() -> NoReturn:
    from kitty.cli_stub import generate_stub  # type:ignore

    generate_stub()
    from kittens.tui.operations_stub import generate_stub  # type: ignore

    generate_stub()
    os.execlp('ty', 'ty', 'check')


def run_cli(suite: unittest.TestSuite, verbosity: int = 4) -> bool:
    r = unittest.TextTestRunner
    r.resultclass = unittest.TextTestResult
    runner = r(verbosity=verbosity)
    runner.tb_locals = True  # type: ignore
    from .base import forwardable_stdio

    with forwardable_stdio():
        result = runner.run(suite)
    sys.stdout.flush()
    sys.stderr.flush()
    return result.wasSuccessful()


# Go tests that exercise concurrent code are marked with this directive on the
# line immediately preceding their func declaration. When the test suite is run
# with --race, the marked tests are additionally run under the Go race
# detector, which is too slow to use for the full suite.
GO_RACE_MARKER = '//kitty:race'


class GoTests:
    def __init__(self) -> None:
        self.packages: set[str] = set()
        # test name (without the Test prefix) -> packages it is defined in
        self.functions: dict[str, list[str]] = {}
        # package -> names (without the Test prefix) of tests marked for the race detector
        self.race_tests: dict[str, set[str]] = {}


def find_testable_go_packages() -> GoTests:
    ans = GoTests()
    base = os.getcwd()
    pat = re.compile(r'^func Test([A-Z]\w+)', re.MULTILINE)
    race_pat = re.compile(r'^' + re.escape(GO_RACE_MARKER) + r'[ \t]*\nfunc Test([A-Z]\w+)', re.MULTILINE)
    for dirpath, dirnames, filenames in os.walk(base):
        if 'b' in dirnames and os.path.basename(dirpath) == 'bypy':
            dirnames.remove('b')
        for f in filenames:
            if f.endswith('_test.go'):
                q = os.path.relpath(dirpath, base)
                ans.packages.add(q)
                with open(os.path.join(dirpath, f)) as s:
                    raw = s.read()
                for m in pat.finditer(raw):
                    ans.functions.setdefault(m.group(1), []).append(q)
                if GO_RACE_MARKER in raw:
                    marked = race_pat.findall(raw)
                    if len(marked) != raw.count(GO_RACE_MARKER):
                        raise SystemExit(f'{os.path.join(q, f)}: {GO_RACE_MARKER} must be on the line immediately before a func TestXXX declaration')
                    ans.race_tests.setdefault(q, set()).update(marked)
    return ans


@lru_cache
def go_exe() -> str:
    return shutil.which('go') or ''


class GoProc:
    def __init__(self, cmd: list[str], label: str = ''):
        from kitty.constants import kitty_exe

        # prefixed to the names of tests in the output so that tests run by
        # more than one go process can be told apart
        self.label = label

        env = os.environ.copy()
        env['KITTY_PATH_TO_KITTY_EXE'] = kitty_exe()
        # The simd experiment is needed for the simd package used by tools/simdstring
        experiments = [x for x in env.get('GOEXPERIMENT', '').split(',') if x]
        if 'simd' not in experiments and 'nosimd' not in experiments:
            env['GOEXPERIMENT'] = ','.join(experiments + ['simd'])
        self.start_time = time.monotonic()
        self.end_time: float = 0.0
        self.tdir = mkdtemp(prefix='kitty-go-tests-')
        env['HOME'] = self.tdir
        if not env.get('GOCACHE') or not env.get('GOMODCACHE'):
            try:
                r = subprocess.run([cmd[0], 'env', 'GOCACHE', 'GOMODCACHE'], capture_output=True, text=True, timeout=10)
                if r.returncode == 0:
                    gop, gomodp = r.stdout.strip().splitlines()
                    if gop and not env.get('GOCACHE') and os.path.isdir(gop):
                        env['GOCACHE'] = gop
                    if gomodp and not env.get('GOMODCACHE') and os.path.isdir(gomodp):
                        env['GOMODCACHE'] = gomodp
            except (OSError, subprocess.TimeoutExpired):
                pass
        env['XDG_CONFIG_HOME'] = self.tdir + '/conf'
        os.mkdir(env['XDG_CONFIG_HOME'])
        env['XDG_CACHE_HOME'] = self.tdir + '/cache'
        os.mkdir(env['XDG_CACHE_HOME'])
        # start_new_session so that go tests cannot touch the terminal the
        # test suite is being run from, see detach_from_controlling_terminal()
        self.proc = subprocess.Popen(cmd, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, env=env, stdin=subprocess.DEVNULL, start_new_session=True)
        self.stdout_fd = self.proc.stdout.fileno()

    @property
    def runtime(self) -> float:
        return self.end_time - self.start_time

    @property
    def returncode(self) -> int:
        return self.proc.returncode

    def finish(self) -> None:
        """Reap the process after its stdout has been fully drained."""
        assert self.proc.stdout is not None
        self.proc.stdout.close()
        self.proc.wait()
        self.end_time = time.monotonic()
        shutil.rmtree(self.tdir, ignore_errors=True)


def go_run_pattern(names: Iterable[str]) -> str:
    return '^Test(?:' + '|'.join(re.escape(name) for name in sorted(names)) + ')$'


def run_go(packages: set[str], names: Iterable[str], race: bool = False) -> GoProc:
    go = go_exe()
    go_pkg_args = [f'github.com/kovidgoyal/kitty/{x}' for x in sorted(packages)]
    cmd = [go, 'test', '--tags', 'testing', '-v', '-json']
    if race:
        cmd.append('-race')
    if names:
        cmd.extend(('-run', go_run_pattern(names)))
    cmd += go_pkg_args
    return GoProc(cmd, label='[race] ' if race else '')


def reduce_go_pkgs(module: str, names: Sequence[str]) -> tuple[set[str], dict[str, set[str]]]:
    """Return the Go packages to test and the tests in them to also run under the race detector"""
    if not go_exe():
        raise SystemExit('go executable not found, current path: ' + repr(os.environ.get('PATH', '')))
    gt = find_testable_go_packages()
    go_packages = gt.packages
    if module:
        go_packages &= {module}
    if names:
        pkgs = set()
        for name in names:
            pkgs |= set(gt.functions.get(name, []))
        go_packages &= pkgs
    race_tests: dict[str, set[str]] = {}
    for pkg in go_packages:
        marked = gt.race_tests.get(pkg, set())
        if names:
            marked = marked & set(names)
        if marked:
            race_tests[pkg] = marked
    return go_packages, race_tests


@contextmanager
def env_vars(**kw: str) -> Iterator[None]:
    originals = {k: os.environ.get(k) for k in kw}
    os.environ.update(kw)
    try:
        yield
    finally:
        for k, v in originals.items():
            if v is None:
                os.environ.pop(k, None)
            else:
                os.environ[k] = v


def path_for_python_tests() -> str:
    """The PATH used by tests: the built launcher dir followed by all entries not under the real home dir."""
    from kitty.constants import kitty_exe

    current_home = os.path.expanduser('~') + os.sep
    paths = os.environ.get('PATH', '/usr/local/sbin:/usr/local/bin:/usr/bin').split(os.pathsep)
    path = os.pathsep.join(x for x in paths if not x.startswith(current_home))
    launcher_dir = os.path.dirname(kitty_exe())
    return f'{launcher_dir}{os.pathsep}{path}'


def report_test_env() -> None:
    """Print details of the environment tests will run in. Called once in the master process as workers have their stdout captured."""
    print('Running under CI:', is_ci)
    print('Using PATH in test environment:', path_for_python_tests())
    from kitty.fast_data_types import has_avx2, has_avx512, has_sse4_2

    print(f'Intrinsics: {has_avx512=} {has_avx2=} {has_sse4_2=}')


@contextmanager
def env_for_python_tests() -> Iterator[None]:
    gohome = os.path.expanduser('~/go')
    path = path_for_python_tests()
    with (
        TemporaryDirectory() as tdir,
        env_vars(
            HOME=tdir,
            KT_ORIGINAL_HOME=os.path.expanduser('~'),
            USERPROFILE=tdir,
            PATH=path,
            TERM='xterm-kitty',
            XDG_CONFIG_HOME=os.path.join(tdir, '.config'),
            XDG_CONFIG_DIRS=os.path.join(tdir, '.config'),
            XDG_DATA_DIRS=os.path.join(tdir, '.local', 'xdg'),
            XDG_CACHE_HOME=os.path.join(tdir, '.cache'),
            XDG_RUNTIME_DIR=os.path.join(tdir, '.cache', 'run'),
            PYTHONWARNINGS='error',
        ),
    ):
        if os.path.isdir(gohome):
            os.symlink(gohome, os.path.join(tdir, os.path.basename(gohome)))
        yield


def send_record(write_fd: int, record: dict[str, Any]) -> None:
    data = (json.dumps(record) + '\n').encode()
    while data:
        n = os.write(write_fd, data)
        data = data[n:]


class PipeTestResult(unittest.TestResult):
    """Writes test results as newline-delimited JSON records to a file descriptor."""

    def __init__(self, write_fd: int, output_fd: int = -1) -> None:
        super().__init__()
        self._wfd = write_fd
        self._output_fd = output_fd
        self._test_start: float = 0.0

    def _flush_stdio(self) -> None:
        for f in (sys.stdout, sys.stderr):
            with suppress(Exception):
                f.flush()

    def _reset_output(self) -> None:
        if self._output_fd > -1:
            self._flush_stdio()
            os.ftruncate(self._output_fd, 0)
            os.lseek(self._output_fd, 0, os.SEEK_SET)

    def _failure_msg(self, err: Any, test: unittest.TestCase) -> str:
        msg: str = self._exc_info_to_string(err, test)
        if self._output_fd > -1:
            self._flush_stdio()
            size = os.fstat(self._output_fd).st_size
            limit = 64 * 1024
            start = max(0, size - limit)
            output = os.pread(self._output_fd, size - start, start).decode('utf-8', 'replace').rstrip()
            if output:
                truncated = f' (last {limit} bytes)' if start else ''
                msg = f'{msg.rstrip()}\n\nOutput from the test process{truncated}:\n{output}\n'
        return msg

    def _send(self, record: dict[str, Any]) -> None:
        send_record(self._wfd, record)

    def _elapsed(self) -> float:
        return time.monotonic() - self._test_start

    def startTest(self, test: unittest.TestCase) -> None:
        super().startTest(test)
        self._test_start = time.monotonic()
        self._reset_output()
        self._send({'t': 'start', 'id': str(test)})

    def addSuccess(self, test: unittest.TestCase) -> None:
        self._send({'t': 'ok', 'id': str(test), 'e': self._elapsed()})

    def addError(self, test: unittest.TestCase, err: Any) -> None:
        super().addError(test, err)
        self._send({'t': 'error', 'id': str(test), 'e': self._elapsed(), 'msg': self._failure_msg(err, test)})

    def addFailure(self, test: unittest.TestCase, err: Any) -> None:
        super().addFailure(test, err)
        self._send({'t': 'fail', 'id': str(test), 'e': self._elapsed(), 'msg': self._failure_msg(err, test)})

    def addSkip(self, test: unittest.TestCase, reason: str) -> None:
        super().addSkip(test, reason)
        self._send({'t': 'skip', 'id': str(test), 'e': self._elapsed(), 'msg': reason})

    def addExpectedFailure(self, test: unittest.TestCase, err: Any) -> None:
        super().addExpectedFailure(test, err)
        self._send({'t': 'xfail', 'id': str(test), 'e': self._elapsed(), 'msg': self._exc_info_to_string(err, test)})

    def addUnexpectedSuccess(self, test: unittest.TestCase) -> None:
        super().addUnexpectedSuccess(test)
        self._send({'t': 'xpass', 'id': str(test), 'e': self._elapsed()})

    def addSubTest(self, test: unittest.TestCase, subtest: unittest.TestCase, err: Any) -> None:
        super().addSubTest(test, subtest, err)
        if err is not None:
            record_type = 'fail' if issubclass(err[0], test.failureException) else 'error'
            self._send({'t': record_type, 'id': str(subtest), 'e': self._elapsed(), 'msg': self._failure_msg(err, test)})


def capture_worker_output() -> int:
    """Point stdout and stderr of this (detached) worker process at an
    anonymous temporary file, so that output from a failing test, including
    output from any processes it spawns, can be reported. The file is opened
    in append mode so that writes from other processes sharing it always go to
    its end, even after it is truncated at the start of a test."""
    import fcntl
    from tempfile import mkstemp

    fd, path = mkstemp(prefix='kitty-test-output-')
    os.unlink(path)
    fcntl.fcntl(fd, fcntl.F_SETFL, fcntl.fcntl(fd, fcntl.F_GETFL) | os.O_APPEND)
    for f in (sys.stdout, sys.stderr):
        f.flush()
    os.dup2(fd, sys.stdout.fileno())
    os.dup2(fd, sys.stderr.fileno())
    # keep the relative order of stdout and stderr output intact
    if isinstance(sys.stdout, io.TextIOWrapper):
        sys.stdout.reconfigure(line_buffering=True)
    return fd


def run_test_worker(tests: list[unittest.TestCase], write_fd: int, verbosity: Optional[int] = None) -> None:
    """Execute in a child process: run tests, then exit, never returning.

    With verbosity None, results are sent over write_fd as JSON records,
    otherwise they are printed to stdout. In both cases a final 'done' record
    is sent once the tests and their environment cleanup are complete, so the
    parent can detect a worker that exits early, for example because some code
    under test called os._exit(0). Such an exit cannot be detected in-process.
    """
    worker_pid = os.getpid()
    exit_code = 1
    try:
        with env_for_python_tests():
            if verbosity is not None:
                ok = run_cli(unittest.TestSuite(tests), verbosity)
            else:
                from .base import forwardable_stdio

                output_fd = capture_worker_output()
                with forwardable_stdio():
                    unittest.TestSuite(tests).run(PipeTestResult(write_fd, output_fd))
                ok = True
        exit_code = 0 if ok else 1
    except BaseException:
        if os.getpid() != worker_pid:
            # A process forked by a test escaped from it, it must not report
            # anything on behalf of the worker
            os._exit(1)
        import traceback

        with suppress(OSError):
            send_record(write_fd, {'t': 'worker_error', 'msg': traceback.format_exc()})
        exit_code = 1
    if os.getpid() == worker_pid:
        with suppress(OSError):
            send_record(write_fd, {'t': 'done'})
    with suppress(OSError):
        os.close(write_fd)
    os._exit(exit_code)


def detach_from_controlling_terminal() -> None:
    """Put the calling process into its own session, with no controlling terminal.

    Tests must never depend on the terminal the test suite happens to be run
    from, and must never be able to disturb it. Without this, any program a
    test runs can reach it via /dev/tty; a job control aware shell for instance
    will make its own process group the foreground one on it, and a second such
    shell started while that is the case stops the entire test run with SIGTTIN.
    """
    try:
        os.setsid()
    except OSError:  # already a session leader
        pass


def fork_test_workers(tests: list[unittest.TestCase]) -> tuple[list[int], list[int]]:
    """Chunk tests and fork worker processes. Returns (pids, read_fds)."""
    n = min(os.cpu_count() or 4, 8, len(tests))
    # Round-robin assignment so slow and fast tests are spread across all workers
    chunks: list[list[unittest.TestCase]] = [[] for _ in range(n)]
    for i, test in enumerate(tests):
        chunks[i % n].append(test)
    pids: list[int] = []
    read_fds: list[int] = []
    for chunk in chunks:
        r, w = os.pipe()
        pid = os.fork()
        if pid == 0:
            os.close(r)
            detach_from_controlling_terminal()
            devnull = os.open(os.devnull, os.O_RDWR)
            os.dup2(devnull, 0)
            os.dup2(devnull, 1)
            os.dup2(devnull, 2)
            os.close(devnull)
            run_test_worker(chunk, w)
            # run_test_worker calls os._exit() — never returns
        os.close(w)
        read_fds.append(r)
        pids.append(pid)
    return pids, read_fds


def worker_main(write_fd: int, ids_fd: int, verbosity: Optional[int] = None) -> None:
    import warnings

    warnings.simplefilter('error')
    # we need fonts installed in the user home directory as well, so initialize
    # fontconfig before nuking $HOME and friends
    from kitty.fonts.common import all_fonts_map

    all_fonts_map(True)

    with open(ids_fd) as f:
        test_ids = json.load(f)
    tests = [getattr(importlib.import_module(t['module']), t['cls'])(t['method']) for t in test_ids]
    run_test_worker(tests, write_fd, verbosity)


def spawn_test_worker(tests: list[unittest.TestCase], verbosity: Optional[int] = None) -> tuple['subprocess.Popen[bytes]', int]:
    """Spawn a worker subprocess via kitty +runpy. Returns (proc, read_fd).

    Used on macOS where fork() + threading is unsafe. With verbosity None the
    worker is detached from the terminal, otherwise it shares it with us."""
    from kitty.constants import kitty_exe

    r, w = os.pipe()
    ids_r, ids_w = os.pipe()
    test_ids = [{'module': t.__class__.__module__, 'cls': t.__class__.__name__, 'method': t._testMethodName} for t in tests]
    detached = verbosity is None
    try:
        proc: subprocess.Popen[bytes] = subprocess.Popen(
            [kitty_exe(), '+runpy', f'from kitty_tests.main import *; worker_main({w}, {ids_r}, {verbosity!r})'],
            pass_fds=(w, ids_r),
            stdin=subprocess.DEVNULL if detached else None,
            stdout=subprocess.DEVNULL if detached else None,
            stderr=subprocess.DEVNULL if detached else None,
            start_new_session=detached,  # see detach_from_controlling_terminal()
        )
    except BaseException:
        os.close(r)
        os.close(ids_w)
        raise
    finally:
        os.close(w)
        os.close(ids_r)
    with open(ids_w, 'w') as f:
        json.dump(test_ids, f)
    return proc, r


def spawn_test_workers(tests: list[unittest.TestCase]) -> tuple[list[subprocess.Popen[bytes]], list[int]]:
    """Chunk tests and spawn worker subprocesses. Returns (procs, read_fds)."""
    n = min(os.cpu_count() or 4, 8, len(tests))
    chunks: list[list[unittest.TestCase]] = [[] for _ in range(n)]
    for i, test in enumerate(tests):
        chunks[i % n].append(test)

    procs: list[subprocess.Popen[bytes]] = []
    read_fds: list[int] = []

    for chunk in chunks:
        proc, r = spawn_test_worker(chunk)
        read_fds.append(r)
        procs.append(proc)

    return procs, read_fds


def run_serial_tests(tests: list[unittest.TestCase], verbosity: int) -> bool:
    """Run tests in a single child process that shares our terminal, printing
    results as they happen. The child is used so that it exiting before all
    tests have run is detected."""
    if sys.platform == 'darwin':
        proc, r = spawn_test_worker(tests, verbosity)
        pids: list[int] = []
        procs = [proc]
    else:
        r, w = os.pipe()
        pid = os.fork()
        if pid == 0:
            os.close(r)
            run_test_worker(tests, w, verbosity)
        os.close(w)
        pids, procs = [pid], []
    try:
        data = b''
        while chunk := os.read(r, 65536):
            data += chunk
        os.close(r)
        if pids:
            status = os.waitstatus_to_exitcode(os.waitpid(pids[0], 0)[1])
        else:
            status = procs[0].wait()
    except BaseException:
        terminate_workers(pids, procs, ())
        raise
    done = False
    worker_errors: list[str] = []
    for line in data.splitlines():
        if line:
            rec = json.loads(line)
            if rec['t'] == 'done':
                done = True
            elif rec['t'] == 'worker_error':
                worker_errors.append(rec['msg'])
    if not done:
        worker_errors.append(f'\nPython test process exited with status {status} before completing its tests')
    for msg in worker_errors:
        print(msg, file=sys.stderr)
    sys.stderr.flush()
    return status == 0 and not worker_errors


_RED = '\x1b[31m'
_GREEN = '\x1b[32m'
_YELLOW = '\x1b[33m'
_CYAN = '\x1b[36m'
_RESET = '\x1b[0m'
_BOLD = '\x1b[1m'
_DIM = '\x1b[2m'


class GoOutputState:
    """Parsing state for the JSON output of a single go test process"""

    def __init__(self, proc: GoProc) -> None:
        self.proc = proc
        self.active = True
        self.buffer = b''
        self.test_output: dict[str, list[str]] = {}
        self.pkg_output: dict[str, list[str]] = {}
        self.other_output: list[str] = []


def collect_worker_results(
    pids: list[int],
    procs: list[subprocess.Popen[bytes]],
    read_fds: list[int],
    total_py_tests: int,
    go_procs: Sequence[GoProc] = (),
) -> tuple[bool, bool]:
    """Read JSON from worker pipes and go procs stdout, show live progress, print failures."""
    use_tty = sys.stdout.isatty()
    py_buffers: dict[int, bytes] = {fd: b'' for fd in read_fds}
    # read_fds are in the same order as the pids or procs they belong to
    worker_pid_for_fd = dict(zip(read_fds, pids + [p.pid for p in procs]))
    py_completed: set[int] = set()
    py_last_started: dict[int, str] = {}
    active_py = list(read_fds)
    go_state = {gp.stdout_fd: GoOutputState(gp) for gp in go_procs}
    start = time.monotonic()

    py_run = 0
    py_failures: list[tuple[str, str]] = []
    py_errors: list[tuple[str, str]] = []
    py_skipped = 0
    py_unexpected_successes: list[str] = []
    py_worker_errors: list[str] = []

    go_run = 0
    go_failures: list[tuple[str, str]] = []

    # (elapsed_seconds, label) for every completed test in both suites
    all_timings: list[tuple[float, str]] = []

    def c(code: str, text: str) -> str:
        return (code + text + _RESET) if use_tty else text

    def render_progress() -> str:
        elapsed = time.monotonic() - start
        parts: list[str] = []
        if total_py_tests > 0 or active_py:
            py_mark = c(_GREEN, ' ✓') if not active_py else ''
            parts.append(c(_CYAN + _BOLD, 'Py') + f' {py_run}/{total_py_tests}' + py_mark)
        if go_state:
            # Go total is omitted: t.Run() sub-tests inflate the count beyond
            # what static analysis of Test* functions can predict.
            go_mark = c(_GREEN, ' ✓') if not any(gs.active for gs in go_state.values()) else ''
            parts.append(c(_YELLOW + _BOLD, 'Go') + f' {go_run}' + go_mark)
        fail_count = len(py_failures) + len(py_errors) + len(go_failures)
        if fail_count:
            parts.append(c(_RED, f'{fail_count} failed'))
        return '  ' + '  '.join(parts) + '  ' + c(_DIM, f'[{elapsed:.1f}s]')

    def show_progress(force: bool = False) -> None:
        line = render_progress()
        if use_tty:
            print(f'\r{line}\x1b[K', end='', flush=True)
        elif force or (total_py_tests > 0 and py_run % max(1, total_py_tests // 10) == 0):
            print(line, flush=True)

    while active_py or any(gs.active for gs in go_state.values()):
        watch = list(active_py)
        watch.extend(fd for fd, gs in go_state.items() if gs.active)
        readable, _, _ = select.select(watch, [], [])

        for fd in readable:
            if (gs := go_state.get(fd)) is not None:
                try:
                    chunk = os.read(fd, 65536)
                except OSError:
                    chunk = b''
                if not chunk:
                    if gs.buffer:
                        gs.other_output.append(gs.buffer.decode('utf-8', errors='replace'))
                    gs.active = False
                    gs.proc.finish()
                    show_progress(force=True)
                    continue
                gs.buffer += chunk
                while b'\n' in gs.buffer:
                    raw, gs.buffer = gs.buffer.split(b'\n', 1)
                    if not raw:
                        continue
                    try:
                        evt: dict[str, Any] = json.loads(raw)
                    except json.JSONDecodeError:
                        gs.other_output.append(raw.decode('utf-8', errors='replace') + '\n')
                        continue
                    action = evt.get('Action', '')
                    test_name = evt.get('Test', '')
                    pkg = evt.get('Package', '')
                    if pkg:
                        pkg = gs.proc.label + pkg
                    if test_name:
                        full = f'{pkg}.{test_name}' if pkg else test_name
                        if action == 'run':
                            gs.test_output[full] = []
                        elif action == 'output':
                            gs.test_output.setdefault(full, []).append(evt.get('Output', ''))
                        elif action in ('pass', 'fail', 'skip'):
                            go_run += 1
                            elapsed_test = float(evt.get('Elapsed') or 0.0)
                            if action == 'fail':
                                output = ''.join(gs.test_output.pop(full, []))
                                go_failures.append((full, output))
                            else:
                                gs.test_output.pop(full, None)
                            all_timings.append((elapsed_test, f'[Go] {full}'))
                            show_progress()
                    else:
                        if action == 'output':
                            gs.pkg_output.setdefault(pkg, []).append(evt.get('Output', ''))
                        elif action == 'fail':
                            # Package-level failure (e.g. build error): show if no test-level failures from it
                            pkg_had_test_failure = any(f.startswith(pkg + '.') for f, _ in go_failures)
                            if not pkg_had_test_failure:
                                output = ''.join(gs.pkg_output.pop(pkg, []))
                                if output:
                                    go_failures.append((pkg, output))
                                    show_progress()
                            else:
                                gs.pkg_output.pop(pkg, None)
                        else:
                            gs.pkg_output.pop(pkg, None)
            else:
                try:
                    chunk = os.read(fd, 65536)
                except OSError:
                    chunk = b''
                if not chunk:
                    active_py.remove(fd)
                    os.close(fd)
                    show_progress(force=True)
                    continue
                py_buffers[fd] += chunk
                while b'\n' in py_buffers[fd]:
                    raw_py, py_buffers[fd] = py_buffers[fd].split(b'\n', 1)
                    if not raw_py:
                        continue
                    rec: dict[str, Any] = json.loads(raw_py)
                    t = rec['t']
                    elapsed_test = float(rec.get('e') or 0.0)
                    if t == 'start':
                        py_last_started[fd] = rec['id']
                    elif t == 'done':
                        py_completed.add(fd)
                    elif t == 'ok':
                        py_run += 1
                        all_timings.append((elapsed_test, f'[Py] {rec["id"]}'))
                        show_progress()
                    elif t == 'fail':
                        py_run += 1
                        py_failures.append((rec['id'], rec['msg']))
                        all_timings.append((elapsed_test, f'[Py] {rec["id"]}'))
                        show_progress()
                    elif t == 'error':
                        py_run += 1
                        py_errors.append((rec['id'], rec['msg']))
                        all_timings.append((elapsed_test, f'[Py] {rec["id"]}'))
                        show_progress()
                    elif t == 'skip':
                        py_run += 1
                        py_skipped += 1
                        all_timings.append((elapsed_test, f'[Py] {rec["id"]}'))
                        show_progress()
                    elif t == 'xfail':
                        py_run += 1
                        all_timings.append((elapsed_test, f'[Py] {rec["id"]}'))
                        show_progress()
                    elif t == 'xpass':
                        py_run += 1
                        py_unexpected_successes.append(rec['id'])
                        all_timings.append((elapsed_test, f'[Py] {rec["id"]}'))
                        show_progress()
                    elif t == 'worker_error':
                        py_worker_errors.append(rec['msg'])

    exit_codes: dict[int, int] = {pid: os.waitstatus_to_exitcode(os.waitpid(pid, 0)[1]) for pid in pids}
    exit_codes.update((proc.pid, proc.wait()) for proc in procs)
    for fd, pid in worker_pid_for_fd.items():
        if fd not in py_completed:
            msg = f'Python test worker {pid} exited with status {exit_codes[pid]} before completing its tests'
            if last := py_last_started.get(fd):
                msg += f', the last test it started was: {last}'
            py_worker_errors.append(msg)
        elif exit_codes[pid] != 0:
            py_worker_errors.append(f'Python test worker {pid} exited with status {exit_codes[pid]}')

    elapsed = time.monotonic() - start

    if use_tty:
        print()  # move past the progress line

    sep1 = '=' * 70
    sep2 = '-' * 70

    for msg in py_worker_errors:
        print(sep1)
        print(c(_RED + _BOLD, 'WORKER ERROR'))
        print(sep2)
        print(msg)

    for label_text, items in (('FAIL', py_failures), ('ERROR', py_errors)):
        for tid, msg in items:
            print(sep1)
            print(f'{c(_RED + _BOLD, label_text)}: {tid}')
            print(sep2)
            print(msg)

    for go_tid, go_output in go_failures:
        print(sep1)
        print(f'{c(_RED + _BOLD, "FAIL")}: {go_tid}')
        print(sep2)
        if go_output:
            print(go_output, end='' if go_output.endswith('\n') else '\n')

    for gs in go_state.values():
        if gs.proc.returncode != 0 and gs.other_output:
            print(sep1)
            print(c(_RED + _BOLD, f'{gs.proc.label}GO ERROR'))
            print(sep2)
            output = ''.join(gs.other_output)
            print(output, end='' if output.endswith('\n') else '\n')

    if py_unexpected_successes:
        print(sep1)
        print('Unexpected successes:')
        for tid in py_unexpected_successes:
            print(f'  {tid}')

    print(sep2)
    total_ran = py_run + go_run
    count_word = 'test' if total_ran == 1 else 'tests'
    print(f'Ran {total_ran} {count_word} in {elapsed:.3f}s')

    all_timings.sort(reverse=True)
    slowest = all_timings[:5]
    if slowest:
        print()
        print(c(_DIM, 'Slowest tests:'))
        for t_elapsed, t_name in slowest:
            print(f'  {c(_DIM, f"{t_elapsed:.3f}s")}  {t_name}')

    print()

    python_ok = not (py_failures or py_errors or py_unexpected_successes or py_worker_errors)
    go_ok = not go_failures and all(gs.proc.returncode == 0 for gs in go_state.values())

    if not python_ok or not go_ok:
        fail_parts: list[str] = []
        if py_failures:
            fail_parts.append(f'failures={len(py_failures)}')
        if py_errors:
            fail_parts.append(f'errors={len(py_errors)}')
        if py_unexpected_successes:
            fail_parts.append(f'unexpected successes={len(py_unexpected_successes)}')
        if py_worker_errors:
            fail_parts.append(f'worker errors={len(py_worker_errors)}')
        if go_failures:
            fail_parts.append(f'go failures={len(go_failures)}')
        elif not go_ok:
            fail_parts.append('go failed')
        result = f'FAILED ({", ".join(fail_parts)})'
        print(c(_RED + _BOLD, result))
        return False, go_ok

    ok_msg = 'OK'
    if py_skipped:
        ok_msg += f' (skipped={py_skipped})'
    print(c(_GREEN + _BOLD, ok_msg))
    return True, True


def terminate_workers(pids: list[int], procs: list['subprocess.Popen[bytes]'], go_procs: Sequence[GoProc]) -> None:
    """Kill any still running workers.

    Workers run in their own sessions, so they do not get the SIGINT/SIGQUIT
    the terminal sends to the foreground job when the user interrupts the test
    run. Without this they would be left behind as orphans.
    """
    import signal

    for pid in pids:
        # waitpid() fails with ChildProcessError if pid was already reaped, which
        # also guarantees we never signal an unrelated process that reused it
        with suppress(ChildProcessError, OSError):
            if os.waitpid(pid, os.WNOHANG)[0] == 0:
                os.kill(pid, signal.SIGKILL)
                os.waitpid(pid, 0)
    # Popen.kill() is a no-op once the process has been reaped
    for proc in procs:
        proc.kill()
        proc.wait()
    for go_proc in go_procs:
        go_proc.proc.kill()
        go_proc.proc.wait()


def run_tests(report_env: bool = False) -> None:
    report_env = report_env or is_ci
    import argparse

    parser = argparse.ArgumentParser()
    parser.add_argument(
        'name',
        nargs='*',
        default=[],
        help='The name of the test to run, for e.g. linebuf corresponds to test_linebuf. Can be specified multiple times.'
        ' For go tests Something corresponds to TestSometing.',
    )
    parser.add_argument('--verbosity', default=4, type=int, help='Test verbosity')
    parser.add_argument(
        '--module',
        default='',
        help='Name of a test module to restrict to. For example: ssh. For Go tests this is the name of a package, for example: tools/cli',
    )
    parser.add_argument(
        '--race',
        action='store_true',
        default=False,
        help=f'Additionally run the Go tests marked with {GO_RACE_MARKER} under the Go race detector.'
        ' This is slow so is off by default, it is used in CI. Requires cgo.',
    )
    args = parser.parse_args()
    if args.name and args.name[0] in ('type-check', 'type_check', 'mypy'):
        type_check()

    # Collect and filter all python tests upfront before any forking
    all_tests = find_all_tests()
    if args.module:
        all_tests = filter_tests_by_module(all_tests, args.module)
    if args.name:
        all_tests = filter_tests_by_name(all_tests, *args.name)
    tests_list = list(itertests(all_tests))

    go_pkgs, race_tests = reduce_go_pkgs(args.module, args.name)
    has_go = bool(go_pkgs)
    os.environ['ASAN_OPTIONS'] = ASAN_OPTIONS

    # Validate filters before doing any work
    if args.module and not tests_list and not has_go:
        raise SystemExit('No test module named %s found' % args.module)
    if args.name and not tests_list and not has_go:
        raise SystemExit('No test named %s found' % ' '.join(args.name))

    if report_env:
        report_test_env()

    # Start Python workers; each worker calls env_for_python_tests independently
    # for full HOME/XDG isolation, as does the serial path below.
    # On macOS fork()+threading is unsafe, so use subprocess workers there.
    use_parallel = len(tests_list) > PARALLEL_THRESHOLD
    worker_pids: list[int] = []
    worker_procs: list[subprocess.Popen[bytes]] = []
    read_fds: list[int] = []
    if use_parallel:
        if sys.platform == 'darwin':
            worker_procs, read_fds = spawn_test_workers(tests_list)
        else:
            # Pre-initialize fonts once before forking so all worker processes inherit
            # the warm C-level fontconfig state and their own all_fonts_map() calls are fast.
            from kitty.fonts.common import all_fonts_map

            all_fonts_map(True)
            worker_pids, read_fds = fork_test_workers(tests_list)

    # Launch Go immediately so it runs in parallel with Python env setup and tests.
    if has_go:
        if report_env:
            print('Go executable:', go_exe())
            print('Go packages being tested:', ' '.join(go_pkgs))
        go_procs: list[GoProc] = [run_go(go_pkgs, args.name)]
        if args.race and race_tests:
            # The race detector instruments whole test binaries, so the marked
            # tests are run a second time in a separate go process. Test names
            # are not package qualified in -run, so a name marked in one
            # package also runs under race in the other marked packages.
            race_names: set[str] = set().union(*race_tests.values())
            if report_env:
                print('Go tests run under the race detector:', ' '.join(f'{pkg}.Test{n}' for pkg in sorted(race_tests) for n in sorted(race_tests[pkg])))
            go_procs.insert(0, run_go(set(race_tests), race_names, race=True))
    else:
        go_procs = []
    sys.stdout.flush()
    try:
        # Module filter with no python tests but go tests present: run go only
        if args.module and not tests_list:
            _, go_ok = collect_worker_results([], [], [], 0, go_procs=go_procs)
            raise SystemExit(0 if go_ok else 1)

        if use_parallel:
            python_ok, go_ok = collect_worker_results(worker_pids, worker_procs, read_fds, len(tests_list), go_procs=go_procs)
        elif tests_list:
            # we need fonts installed in the user home directory as well, so initialize
            # fontconfig before nuking $HOME and friends
            from kitty.fonts.common import all_fonts_map

            all_fonts_map(True)
            # run_test_worker() runs the tests with env_for_python_tests() as
            # they must never run against the real $HOME, some of them delete
            # files/directories in it.
            python_ok = run_serial_tests(tests_list, args.verbosity)
            if go_procs:
                _, go_ok = collect_worker_results([], [], [], 0, go_procs=go_procs)
            else:
                go_ok = True
        else:
            python_ok = True
            if go_procs:
                _, go_ok = collect_worker_results([], [], [], 0, go_procs=go_procs)
            else:
                go_ok = True
    except BaseException:
        terminate_workers(worker_pids, worker_procs, go_procs)
        raise

    exit_code = 0 if (python_ok and go_ok) else 1

    if exit_code != 0:
        print('\x1b[31mError\x1b[39m: Some tests failed!')
    raise SystemExit(exit_code)


def main() -> None:
    import warnings

    warnings.simplefilter('error')
    run_tests()
