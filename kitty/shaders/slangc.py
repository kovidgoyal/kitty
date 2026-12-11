#!/usr/bin/env python
# License: GPLv3 Copyright: 2026, Kovid Goyal <kovid at kovidgoyal.net>

"""
Run the shader-slang compiler via kitty-slangc servers, see kitty/launcher/slangc.cpp.

Starting slangc is expensive, mostly because of creating the slang global
session. A kitty-slangc server creates it once and then compiles many times,
taking the same command line arguments as slangc for each compile. Servers are
single threaded, so concurrency comes from running several of them.

The protocol, over the stdin and stdout of the server, uses little endian u32
integers and bytes prefixed by their u32 length:

    request:  op=1 (compile), cwd, stdin data, number of arguments, the arguments
              op=2 makes the server crash, for testing
    response: exit status (as from slangc), flags, stdout data, stderr data

The client always sends a cwd, its own working directory by default, as
servers are reused. When the flags have
FLAG_EXITING set the server exits after sending the response. The server
sends a response with the slang version as stdout data when it starts. Data
the server writes directly to its stderr, such as messages from a crash, is
added to the stderr data of the response.

Running kitty-slangc with the single argument --version prints the slang
version, the same string the server handshake sends, and exits without creating
a global session. This is cheap, but does not check that the compiler works.
"""

import os
import selectors
import signal
import struct
import subprocess
import threading
from collections import deque
from collections.abc import Callable, Generator, Iterable, Iterator, Sequence
from contextlib import contextmanager, suppress
from typing import NamedTuple

from kitty.constants import kitty_slangc_exe

OP_COMPILE, OP_CRASH = 1, 2
FLAG_EXITING = 1
u32 = struct.Struct('<I')
response_header = struct.Struct('<iI')


class SlangcNotAvailable(Exception):
    pass


def failed_to_run(exe: str, e: OSError) -> SlangcNotAvailable:
    return SlangcNotAvailable(f'Failed to run the slang shader compiler {exe} with error: {e}')


def failed_to_start(exe: str, output: bytes) -> SlangcNotAvailable:
    msg = output.decode('utf-8', 'replace').strip()
    return SlangcNotAvailable(f'The slang shader compiler {exe} failed to start. Is shader-slang installed? Output from it:\n{msg}')


class Request(NamedTuple):
    args: Sequence[str]
    input: bytes = b''
    cwd: str = ''

    def serialize(self) -> bytes:
        def b(x: bytes) -> bytes:
            return u32.pack(len(x)) + x

        # Use the current directory of the client, like a subprocess would, as servers are reused
        cwd = self.cwd or os.getcwd()
        parts = [u32.pack(OP_COMPILE), b(os.fsencode(cwd)), b(self.input), u32.pack(len(self.args))]
        parts.extend(b(os.fsencode(a)) for a in self.args)
        return b''.join(parts)


class Response(NamedTuple):
    status: int
    flags: int
    stdout: bytes
    stderr: bytes


class ResponseParser:
    def __init__(self) -> None:
        self.buf = bytearray()

    def feed(self, data: bytes) -> Response | None:
        self.buf += data
        hsz = response_header.size
        if len(self.buf) < hsz + u32.size:
            return None
        status, flags = response_header.unpack_from(self.buf)
        pos = hsz
        (osz,) = u32.unpack_from(self.buf, pos)
        pos += u32.size
        if len(self.buf) < pos + osz + u32.size:
            return None
        out = bytes(self.buf[pos : pos + osz])
        pos += osz
        (esz,) = u32.unpack_from(self.buf, pos)
        pos += u32.size
        if len(self.buf) < pos + esz:
            return None
        err = bytes(self.buf[pos : pos + esz])
        if len(self.buf) > pos + esz:
            raise ValueError('kitty-slangc sent unexpected data after a response')
        self.buf.clear()
        return Response(status, flags, out, err)


def available_cpus() -> int:
    with suppress(AttributeError):  # sched_getaffinity() is not available on macOS
        return len(os.sched_getaffinity(0)) or 1
    return os.cpu_count() or 1


def describe_exit(returncode: int) -> str:
    if returncode < 0:
        try:
            return f'was killed by the signal {signal.Signals(-returncode).name}'
        except ValueError:
            return f'was killed by the signal {-returncode}'
    return f'exited with status {returncode}'


class Server:
    def __init__(self, exe: str) -> None:
        self.exe = exe
        try:
            self.proc = subprocess.Popen([exe, '--server'], stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.PIPE, bufsize=0)
        except OSError as e:
            raise failed_to_run(exe, e) from e
        assert self.proc.stdin is not None and self.proc.stdout is not None and self.proc.stderr is not None
        self.stdin, self.stdout, self.stderr = self.proc.stdin, self.proc.stdout, self.proc.stderr
        os.set_blocking(self.stdout.fileno(), False)
        os.set_blocking(self.stderr.fileno(), False)
        self.dead = False
        self.args: list[str] = []
        self.parser = ResponseParser()
        self.stray_stderr = bytearray()
        self.result: subprocess.CompletedProcess[bytes] | None = None
        self.sel: selectors.BaseSelector | None = None
        handshake = self.wait_for_response()
        if handshake.returncode != 0 or self.dead:
            self.close()
            raise failed_to_start(exe, handshake.stdout + handshake.stderr)
        self.version = handshake.stdout.decode('utf-8', 'replace').strip()

    def wait_for_response(self) -> subprocess.CompletedProcess[bytes]:
        with selectors.DefaultSelector() as sel:
            self.register(sel)
            while self.result is None:
                for key, _ in sel.select():
                    self.on_readable(key.fileobj)
            self.unregister()
        return self.pop_result()

    def register(self, sel: selectors.BaseSelector) -> None:
        self.sel = sel
        sel.register(self.stdout, selectors.EVENT_READ, self)
        if not self.stderr.closed:
            sel.register(self.stderr, selectors.EVENT_READ, self)

    def unregister(self) -> None:
        if self.sel is not None:
            for f in (self.stdout, self.stderr):
                with suppress(KeyError, ValueError):
                    self.sel.unregister(f)
            self.sel = None

    def pop_result(self) -> subprocess.CompletedProcess[bytes]:
        assert self.result is not None
        ans, self.result = self.result, None
        return ans

    def start(self, request: Request) -> None:
        self.args = [self.exe] + list(request.args)
        self.stray_stderr.clear()
        data = memoryview(request.serialize())
        try:
            while data:
                n = self.stdin.write(data)
                if n is None:
                    raise OSError('Failed to write to kitty-slangc')
                data = data[n:]
        except OSError:
            # The server died, which is reported when its stdout reaches EOF
            self.dead = True

    def drain_stderr(self) -> None:
        "Read all currently available data from stderr"
        while not self.stderr.closed:
            try:
                data = os.read(self.stderr.fileno(), 64 * 1024)
            except BlockingIOError:
                return
            if data:
                self.stray_stderr += data
            else:
                if self.sel is not None:
                    with suppress(KeyError, ValueError):
                        self.sel.unregister(self.stderr)
                self.stderr.close()

    def on_readable(self, f: object) -> None:
        if f is self.stderr:
            self.drain_stderr()
            return
        try:
            data = os.read(self.stdout.fileno(), 64 * 1024)
        except BlockingIOError:
            return
        if not data:
            self.on_crash()
            return
        r = self.parser.feed(data)
        if r is not None:
            # Anything the server wrote to stderr is in the pipe before the response
            self.drain_stderr()
            if r.flags & FLAG_EXITING:
                self.dead = True
            self.result = subprocess.CompletedProcess(self.args, r.status, r.stdout, r.stderr + bytes(self.stray_stderr))

    def on_crash(self) -> None:
        self.dead = True
        # Get all the output from the crash
        if not self.stderr.closed:
            os.set_blocking(self.stderr.fileno(), True)
            self.drain_stderr()
        rc = self.proc.wait()
        err = bytes(self.stray_stderr) + f'\nThe slang shader compiler {describe_exit(rc)}'.encode()
        self.result = subprocess.CompletedProcess(self.args, rc if rc else 1, b'', err)

    def crash(self) -> subprocess.CompletedProcess[bytes]:
        "Make the server crash, for testing"
        self.args = [self.exe, '--crash']
        self.stdin.write(u32.pack(OP_CRASH))
        return self.wait_for_response()

    def close(self) -> None:
        self.dead = True
        for f in (self.stdin, self.stdout, self.stderr):
            with suppress(OSError):
                f.close()
        try:
            self.proc.wait(timeout=5)
        except subprocess.TimeoutExpired:
            self.proc.kill()
            self.proc.wait()


class Pool:
    """
    A pool of servers. Servers are reused only within keep_alive() so that idle
    servers do not keep using memory.
    """

    def __init__(self, exe: str = '') -> None:
        self.exe = exe
        self.lock = threading.Lock()
        self.idle: list[Server] = []
        self.keep_alive_count = 0
        self._version = ''

    @contextmanager
    def keep_alive(self) -> Generator[None, None, None]:
        with self.lock:
            self.keep_alive_count += 1
        try:
            yield
        finally:
            with self.lock:
                self.keep_alive_count -= 1
                to_close = [] if self.keep_alive_count else self.idle
                if to_close:
                    self.idle = []
            for s in to_close:
                s.close()

    def checkout(self) -> Server:
        while True:
            with self.lock:
                if not self.idle:
                    break
                s = self.idle.pop()
            if s.proc.poll() is None:
                return s
            # The server died while idle, for example, killed by the OOM killer
            s.close()
        s = Server(self.exe or kitty_slangc_exe())
        self._version = self._version or s.version
        return s

    def checkin(self, s: Server) -> None:
        if not s.dead:
            with self.lock:
                if self.keep_alive_count:
                    self.idle.append(s)
                    return
        s.close()

    def version(self) -> str:
        if not self._version:
            exe = self.exe or kitty_slangc_exe()
            try:
                cp = subprocess.run([exe, '--version'], stdin=subprocess.DEVNULL, capture_output=True, timeout=60)
            except OSError as e:
                raise failed_to_run(exe, e) from e
            except subprocess.TimeoutExpired as e:
                raise failed_to_start(exe, (e.stdout or b'') + (e.stderr or b'') + b'\nTimed out') from e
            if cp.returncode != 0:
                raise failed_to_start(exe, cp.stdout + cp.stderr)
            # Use a placeholder for an empty build tag, as the server handshake
            # accepts it and _version being empty means not yet queried
            self._version = cp.stdout.decode('utf-8', 'replace').strip() or 'unknown'
        return self._version

    def run_many(
        self, requests: Iterable[Request], max_workers: int = 0, on_start: Callable[[int], None] | None = None
    ) -> Generator[tuple[int, subprocess.CompletedProcess[bytes]], None, None]:
        """
        Run the requests on up to max_workers servers, yielding (index of request, result)
        in the order the requests complete. If the caller stops iterating, requests that
        have started are allowed to complete, so that no partially written outputs are left
        behind, and requests that have not started are not run.
        """
        pending = deque(enumerate(requests))
        max_workers = min(max_workers or available_cpus(), len(pending))
        busy: dict[Server, int] = {}
        with selectors.DefaultSelector() as sel:

            def finish(s: Server) -> tuple[int, subprocess.CompletedProcess[bytes]]:
                s.unregister()
                idx = busy.pop(s)
                result = s.pop_result()
                self.checkin(s)
                return idx, result

            def wait() -> Iterator[Server]:
                for key, _ in sel.select():
                    s: Server = key.data
                    if s in busy and s.result is None:
                        s.on_readable(key.fileobj)
                        if s.result is not None:
                            yield s

            try:
                while pending or busy:
                    while pending and len(busy) < max_workers:
                        idx, req = pending.popleft()
                        s = self.checkout()
                        busy[s] = idx
                        if on_start is not None:
                            on_start(idx)
                        s.start(req)
                        s.register(sel)
                    for s in tuple(wait()):
                        yield finish(s)
            except GeneratorExit:
                # Servers that completed in the same select() as the last one yielded
                for s in [s for s in busy if s.result is not None]:
                    finish(s)
                while busy:
                    for s in tuple(wait()):
                        finish(s)
                raise
            except BaseException:
                for s in busy:
                    s.unregister()
                    s.proc.kill()
                    s.close()
                raise

    def run(self, args: Sequence[str], input: bytes = b'', cwd: str = '') -> subprocess.CompletedProcess[bytes]:
        for _, result in self.run_many((Request(args, input, cwd),), 1):
            return result
        raise AssertionError('run_many() did not return a result')

    def close(self) -> None:
        with self.lock:
            idle, self.idle = self.idle, []
        for s in idle:
            s.close()


pool = Pool()
run = pool.run
run_many = pool.run_many
keep_alive = pool.keep_alive
version = pool.version
