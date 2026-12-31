#!/usr/bin/env python
# License: GPLv3 Copyright: 2026, Kovid Goyal <kovid at kovidgoyal.net>

import json
import os
import signal
import subprocess
import sys
import tempfile
import time
import unittest
from contextlib import suppress
from functools import partial
from glob import glob
from types import SimpleNamespace

from kitty.constants import kitty_exe, read_kitty_resource

from .base import BaseTest

# Uses a real daemon and ChildMonitor but no GUI, so timers and windows are faked
PRELUDE = """
import os, sys, time
from types import SimpleNamespace
import kitty.domains as domains
from kitty.child import BaseChild
from kitty.domains import DomainChild, Domains, State
from kitty.fast_data_types import GLFW_FKEY_ENTER, ChildMonitor, KeyEvent, Screen, close_connection_to_domain, monitor_pid, report_reaped_pids, set_boss
from kitty.window import CwdRequest
from kitty_tests.base import BaseTest

BaseTest().set_options({'shell_integration': frozenset({'disabled'})})
timers = {}

def add_timer(callback, delay, repeats=True):
    add_timer.counter += 1
    timers[add_timer.counter] = time.monotonic() + min(delay, 5), callback
    return add_timer.counter
add_timer.counter = 0
domains.add_timer = add_timer
domains.remove_timer = lambda t: timers.pop(t, None)
domains.MIN_RETRY_DELAY = 0.01

domains.systemd_move_pid_into_new_scope = lambda *a: None  # not for the daemons of tests

class Window(SimpleNamespace):
    fixed = None
    num_title_updates = 0
    allow_remote_control = False
    remote_control_passwords = None

    def __init__(self, child, lines=10, columns=80, scrollback=0, **kw):
        new_window.counter += 1
        screen = Screen(None, lines, columns, scrollback)
        super().__init__(id=new_window.counter, child=child, screen=screen, full_size=(lines, columns), exits=[], os_window_id=0, **kw)

    def refresh(self): pass
    def title_updated(self): self.num_title_updates += 1

    def set_fixed_screen_size(self, size):
        if size != self.fixed:
            self.fixed = size
            self.screen.resize(*(size or self.full_size))

class Boss:
    encryption_public_key = listening_on = ''
    all_tab_managers = ()

    def __init__(self):
        self.domains = Domains()
        self.window_id_map = {}
        self.closed = {}
        self.callbacks = {}
        self.child_monitor = ChildMonitor(self.on_child_death, None)

    def monitor_pid(self, pid, callback):
        self.callbacks[pid] = callback
        monitor_pid(pid)

    def on_monitored_pid_death(self, pid, status):
        self.callbacks.pop(pid)(status, None)

    def domain_message_received(self, peer_id, data): self.domains.on_message(peer_id, data)
    def domain_connection_closed(self, peer_id): self.domains.on_connection_closed(peer_id)

    # as in the real boss
    def on_child_death(self, window_id, child_died, exit_status, close_requested=False):
        w = self.window_id_map.get(window_id)
        if w is None:
            return
        if close_requested:
            w.child.on_close_requested()
        elif w.child.on_io_ended():
            return
        del self.window_id_map[window_id]
        self.closed[window_id] = w.child.wait_status
        w.child.on_window_destroyed()

    def mark_window_for_close(self, window_id):
        if not self.child_monitor.mark_for_close(window_id):
            assert self.window_id_map[window_id].child.is_disconnected
            self.on_child_death(window_id, False, 0, True)

class Kitty:
    # An instance of kitty, all of them share the talk thread
    def __init__(self):
        self.domain = boss.domains.by_address[address] = domains.Domain(address)

    def new_window(self, script, group=domains.DEFAULT_GROUP, runs_default_shell=False, window_attrs=None, **kw):
        child = DomainChild(['/bin/sh', '-c', script], '/', **kw)
        child.runs_default_shell = runs_default_shell
        child.domain, child.domain_group = self.domain, group
        child.fork()
        w = Window(child, **(window_attrs or {}))
        child.notify_on_exit(lambda status, err: w.exits.append((status, err and err.code)))
        boss.window_id_map[w.id] = w
        child.add_to_monitor(boss.child_monitor, w.id, w.screen)
        child.resize(boss.child_monitor, w.id, (10, 80, 800, 200))
        child.mark_terminal_ready()
        return w

def new_window(script): return kitty.new_window(script)
new_window.counter = 0

def text(w): return '\\n'.join(str(w.screen.line(i)) for i in range(w.screen.lines)).rstrip()

def wait_for(cond, what):
    # Only reached on failure. Long, as everything is many times slower when the whole test suite is running.
    deadline = time.monotonic() + 30
    while not cond():
        boss.child_monitor.parse_input_once()
        report_reaped_pids()
        for t, (at, callback) in tuple(timers.items()):
            if time.monotonic() >= at and timers.pop(t, None):
                callback(t)
        if time.monotonic() > deadline:
            state = [(getattr(w.child, 'state', None), text(w)) for w in boss.window_id_map.values()]
            raise AssertionError(f'timed out waiting for {what}: {state} {boss.closed}')
        time.sleep(0.002)

def wait_for_start(w, output):
    # the output can arrive before the pid
    wait_for(lambda: w.child.state is State.attached and output in text(w), f'output: {output}')

def write(w, data): assert boss.child_monitor.needs_write(w.id, data)
def press_enter(w):
    # keys are handled so only once the socket for the window is closed
    wait_for(lambda: w.child.is_disconnected, 'the window to be disconnected')
    w.child.on_key_while_disconnected(KeyEvent(GLFW_FKEY_ENTER))
def alive(pid):
    try: os.kill(pid, 0)
    except ProcessLookupError: return False
    return True

def windows_in_domain(domain=None):
    results = []
    (domain or kitty.domain).request('list', {}, lambda result, err: results.append(result))
    wait_for(lambda: results, 'list of windows')
    return {w['uid']: w for s in results[0].get('groups', ()) for w in s['windows']}

def wait_for_end(uid, exit_status, domain=None):
    # The process being gone is not enough, the daemon learns of it slightly later, and
    # until then attaching to the window says that the program is still running
    wait_for(lambda: windows_in_domain(domain)[uid].get('exit_status') == exit_status, 'the daemon to see the program end')

boss = Boss()
set_boss(boss)
r, w = os.pipe()
os.set_blocking(w, False)
boss.child_monitor.set_wakeup_fd(w)
boss.child_monitor.start()
address = 'unix:' + sys.argv[1]
kitty = Kitty()
"""

LIFE_CYCLE = """
w = new_window('echo $KITTY_DOMAIN; read x; echo got $x; read y; exit 3')
quick = new_window('exit 4')
assert w.child.pid is None
wait_for_start(w, address)
wait_for(lambda: quick.id in boss.closed, 'a program that exits immediately')
assert boss.closed[quick.id] == 4 << 8 and quick.exits == [(4 << 8, None)], (boss.closed, quick.exits)
write(w, b'input\\n')
wait_for(lambda: 'got input' in text(w), 'input')
w.child.resize(boss.child_monitor, w.id, (12, 70, 700, 240))
wait_for(lambda: w.child.process_info, 'process info')
# under emulation, such as with qemu-user, the cmdline starts with that of the emulator
assert w.child.current_cwd == '/' and '/bin/sh' in w.child.foreground_process(False)['cmdline'], w.child.process_info
pid = w.child.root_pid

# losing the connection
def lose_connection():
    peer_id = kitty.domain.peer_id
    assert close_connection_to_domain(peer_id)
    wait_for(lambda: kitty.domain.peer_id != peer_id, 'connection to be closed')
lose_connection()
wait_for(lambda: w.child.state is State.attached and not w.child.is_disconnected and w.child.domain.peer_id, 'reconnection')
wait_for(lambda: 'got input' in text(w) and 'Disconnected' not in text(w), 'the screen to be restored')
assert w.child.root_pid == pid
write(w, b'\\n')
wait_for(lambda: w.id in boss.closed, 'exit after reconnecting')
assert w.exits == [(3 << 8, None)], w.exits

# closing a window ends its program
w = new_window('echo started; exec sleep 100')
wait_for_start(w, 'started')
pid = w.child.root_pid
boss.mark_window_for_close(w.id)
wait_for(lambda: w.id in boss.closed and not alive(pid), 'program to end')
assert w.exits == [(1, None)], w.exits

# also when it is closed before it has started
w = new_window('exec sleep 101')
child = w.child
boss.mark_window_for_close(w.id)
wait_for(lambda: w.id in boss.closed and child.root_pid and not alive(child.root_pid), 'program closed while starting to end')

# input, and the working directory of a process in another window
w = new_window('cd /usr; echo ready; exec sleep 100')
wait_for_start(w, 'ready')
cwd_from = CwdRequest(w)
w.get_cwd_of_child = lambda oldest=False: '/'  # out of date
piped = kitty.new_window('echo "$PWD-$(cat)-"; read x </dev/tty', stdin=b'some input', cwd_from=cwd_from)
wait_for_start(piped, '/usr-some input-')
for x in (w, piped):
    boss.mark_window_for_close(x.id)
wait_for(lambda: w.id in boss.closed and piped.id in boss.closed, 'windows to close')

# running something that does not exist
bad = DomainChild(['/does/not/exist'], '/')
bad.domain = kitty.domain
bad.fork()
bw = Window(bad)
boss.window_id_map[bw.id] = bw
bad.add_to_monitor(boss.child_monitor, bw.id, bw.screen)
bad.resize(boss.child_monitor, bw.id, (10, 80, 800, 200))
bad.mark_terminal_ready()
wait_for(lambda: bad.state is State.finished and bad.is_disconnected, 'failure')
assert 'Failed to run' in text(bw), text(bw)
press_enter(bw)
wait_for(lambda: bw.id in boss.closed, 'failed window to close')

# the daemon is no longer needed
wait_for(lambda: not kitty.domain.peer_id and not kitty.domain.children, 'disconnection')
print('ok', flush=True)
os._exit(0)
"""

# Uses a stand-in for ssh that runs the command on this computer
CONNECTOR = """
from base64 import standard_b64encode
from glob import glob
from kitty.domains import LoginChild
tdir = os.path.dirname(sys.argv[1])

def script(name, text):
    path = os.path.join(tdir, 'bin', name)
    os.makedirs(os.path.dirname(path), exist_ok=True)
    with open(path, 'w') as f:
        f.write('#!/bin/sh\\n' + text)
    os.chmod(path, 0o700)

script('ssh', '''
if [ "$1" = "-V" ]; then echo OpenSSH_9.9 >&2; exit; fi
if [ "$#" = "0" ]; then echo "usage: ssh [-46AaCfGgKkMNnqsTtVvXxYyZ] [-J destination] [-l login_name] [-o option] [-p port]" >&2; exit 255; fi
echo "$$" >> "$TDIR/ssh-pids"
echo "$$" > "$TDIR/ssh-of-$PPID"
while [ "$1" != "--" ]; do args="$args $1"; shift; done
echo "$args $2" > "$TDIR/ssh-args"
shift 2
if [ -e "$TDIR/login" ]; then
    printf "Password: " > /dev/tty
    read -r pw < /dev/tty
    if [ "$pw" != "secret" ]; then echo "Permission denied" >&2; exit 255; fi
fi
echo "Welcome to the other computer"
# ssh does not pass on the environment
unset KITTY_KITTEN_RUN_MODULE SSH_ASKPASS SSH_ASKPASS_REQUIRE LOCAL_VAR
export HOME="$TDIR/home"
mkdir -p "$HOME"
cd
exec sh -c "$*"
''')
os.environ['TDIR'] = tdir
os.environ['PATH'] = os.path.join(tdir, 'bin') + os.pathsep + os.path.dirname(domains.kitten_exe()) + os.pathsep + os.environ['PATH']

class Tab:
    def add_domain_window(self, child, title, overlay_for):
        global login
        assert isinstance(child, LoginChild)
        login = Window(child, title=title)
        boss.window_id_map[login.id] = login
        child.add_to_monitor(boss.child_monitor, login.id, login.screen)

login, boss.active_window = None, None
address = 'ssh://me@host.test:23/a%20b -o Compression=yes'
kitty = Kitty()

def new_window(script, **kw):
    w = kitty.new_window(script, **kw)
    w.tabref = Tab
    return w
new_window.counter = 100

def message(w): return text(w).replace('\\n', '')  # without line wrapping
def remembered(): return bool(glob(os.path.join(tdir, 'cache/domains/*.ssh')))

# the password is asked for the first time
flag = os.path.join(tdir, 'login')
open(flag, 'w').close()
image = sys.argv[1] + '-image'
# compressible, so that it is sent compressed, by the daemon reading the file and with the state of the screen
image_data = bytes((x + y + c) & 255 for y in range(32) for x in range(33) for c in range(3))
with open(image, 'wb') as f:
    f.write(image_data)
name = standard_b64encode(image.encode()).decode()
os.environ['LOCAL_VAR'] = 'x'
w = new_window(f"echo $HOME:$KITTY_DOMAIN:$LOCAL_VAR:$TERM; printf '\\033_Ga=T,f=24,s=33,v=32,t=f,i=7;{name}\\033\\\\'; read x; echo got; read y; exit 3")
flood = new_window('exec yes')
wait_for(lambda: login is not None and 'Password:' in text(login), 'the password prompt')
assert 'Connecting to' in text(w) and login.title.startswith('Log in to'), text(w)
write(login, b'secret\\n')
wait_for(lambda: login.id in boss.closed, 'the login window to close')
wait_for_start(flood, 'y')
wait_for(lambda: w.child.state is State.attached and w.screen.grman.image_count == 1, 'image')
assert message(w).startswith(os.path.join(tdir, 'home') + ':local:a b::xterm-kitty'), text(w)
with open(os.path.join(tdir, 'ssh-args')) as f:
    args = f.read()
assert '-o Compression=yes' in args and args.endswith(' -T -l me -p 23 host.test\\n'), args
assert remembered()
assert w.screen.grman.image_for_client_id(7)['data'] == image_data
write(w, b'\\n')
wait_for(lambda: 'got' in text(w), 'input')
pid = w.child.root_pid

# losing the connection
def lose_connection():
    # Not is_connected(), which can also be false while a window attaches again
    peer = kitty.domain.peer_id
    # Kill the ssh of the current connector. Others can have started their ssh later.
    # As the connector is running, the pid of its ssh cannot be reused.
    connector = kitty.domain.connection.connector.pid
    assert connector in boss.callbacks
    with open(os.path.join(tdir, f'ssh-of-{connector}')) as f:
        os.kill(int(f.read()), 9)
    wait_for(lambda: kitty.domain.peer_id != peer, 'disconnection')
def is_connected(): return w.child.state is State.attached and not w.child.is_disconnected and w.child.domain.peer_id
def failed_to_connect(reason=''):
    e = w.child.connection_error
    return e is not None and e.code == domains.NEEDS_USER and reason in str(e)
def wait_for_reconnect():
    wait_for(is_connected, 'reconnection')
    wait_for(lambda: 'got' in text(w) and 'onnected' not in text(w), 'the screen to be restored')
    assert w.child.root_pid == pid and w.screen.grman.image_count == 1 and w.child.connection_error is None
    assert w.screen.grman.image_for_client_id(7)['data'] == image_data

# the user is not interrupted
lose_connection()
wait_for(failed_to_connect, 'the need to login')
assert 'Press Enter to connect' in message(w), text(w)
login = None
wait_for(lambda: not timers, 'no more attempts')
assert login is None
# the wrong password
press_enter(w)
wait_for(lambda: login is not None and 'Password:' in text(login), 'the password prompt')
write(login, b'wrong\\n')
wait_for(lambda: login.id in boss.closed and failed_to_connect('Permission denied'), 'failure')
# cancelling
assert not timers, timers
login = None
# asking to connect while an attempt that cannot ask for the password is being made
with kitty.domain.without_user():
    kitty.domain.connect()
press_enter(w)
wait_for(lambda: login is not None and 'Password:' in text(login), 'the password prompt')
boss.mark_window_for_close(login.id)
wait_for(lambda: failed_to_connect('Cancelled'), 'cancellation')
os.unlink(flag)
# a new window connects the others too
boss.mark_window_for_close(new_window('exec sleep 100').id)
wait_for_reconnect()
# no login needed
lose_connection()
wait_for_reconnect()

# the login shell of the user, in the directory of another window
shell = new_window('', runs_default_shell=True)
# the process info can be from before the shell was run
wait_for(lambda: shell.child.process_info and '-l' in shell.child.cmdline, 'the shell')
boss.mark_window_for_close(shell.id)
boss.mark_window_for_close(flood.id)
wait_for(lambda: flood.id in boss.closed, 'flooding window to close')
write(w, b'\\n')
wait_for(lambda: w.id in boss.closed, 'exit')
assert w.exits == [(3 << 8, None)], w.exits
wait_for(lambda: not kitty.domain.peer_id, 'disconnection')
assert not remembered()
with open(os.path.join(tdir, 'ssh-pids')) as f:
    ssh_pids = tuple(map(int, f.read().split()))
wait_for(lambda: not any(map(alive, ssh_pids)) and not boss.callbacks, 'ssh to exit')
wait_for(lambda: not glob(os.path.join(tdir, 'cache/domains/*.lock')), 'the daemon to exit')
print('ok', flush=True)
os._exit(0)
"""

# Uses a stand-in for podman that runs the command on this computer
CONTAINER = """
from glob import glob
tdir = os.path.dirname(sys.argv[1])
podman = os.path.join(tdir, 'bin', 'podman')
os.makedirs(os.path.dirname(podman))
with open(podman, 'w') as f:
    f.write('''#!/bin/sh
[ "$1 $2" = "--log-level error" ] || { echo "bad options: $*" >&2; exit 125; }
shift 2
echo "$*" >> "$TDIR/commands"
[ -z "$KITTY_PID$KITTY_CACHE_DIRECTORY$TERMINFO" ] || { echo "leaked environment" >&2; exit 125; }
state=$(cat "$TDIR/state")
case "$1" in
    inspect) [ "$state" = missing ] && { echo "Error: no such container" >&2; exit 125; }; echo "$state";;
    start) echo running > "$TDIR/state";;
    exec)
        [ "$state" = running ] || { echo "Error: container state improper" >&2; exit 255; }
        [ "$2 $3 $4" = "-i --user=me box" ] || { echo "bad args: $*" >&2; exit 125; }
        shift 4
        echo "$$" > "$TDIR/exec-pid"
        export KITTY_DOMAIN_IDLE_TIMEOUT=100ms HOME="$TDIR/home" PATH="/from/image:/usr/bin:/bin" IMAGE_VAR=y
        mkdir -p "$HOME"; cd "$HOME"
        exec "$@";;
esac
''')
os.chmod(podman, 0o700)
os.environ.update({'TDIR': tdir, 'KITTY_PID': '1', 'PATH': os.path.dirname(podman) + os.pathsep + os.environ['PATH']})
# a file to copy into the container
os.environ['KITTY_CONFIG_DIRECTORY'] = domains.config_dir = tdir
source, copied = os.path.join(tdir, 'source'), os.path.join(tdir, 'home/sub/copied')
with open(source, 'w') as f:
    f.write('contents')
with open(os.path.join(tdir, 'domains.conf'), 'w') as f:
    f.write(f'domain podman://*\\ncopy --dest sub/copied {source}\\ncopy /does/not/exist\\nenv FROM_CONF=$IMAGE_VAR-z\\n')
notifications = []
domains.log_error = lambda *a: None  # the problems are also logged
boss.notification_manager = SimpleNamespace(send_domain_problem_notification=lambda *a: notifications.append(a))

def set_state(x):
    with open(os.path.join(tdir, 'state'), 'w') as f:
        f.write(x)
def commands():
    with open(os.path.join(tdir, 'commands')) as f:
        ans = [x.split()[0] for x in f.read().splitlines()]
    os.unlink(f.name)
    return ans
def message(w): return text(w).replace('\\n', '')  # without line wrapping

class Tab: pass
boss.active_window = None
address = 'podman://me@box/a%20b --log-level error'
kitty = Kitty()

# it is started when the user connects
set_state('exited')
w = kitty.new_window('echo "<$IMAGE_VAR|$KITTY_DOMAIN|$PATH>[$FROM_CONF]"; exec sleep 100', runs_default_shell=False)
w.tabref = Tab
wait_for_start(w, '>')  # after starting the container
assert message(w).startswith('<y|local:a b|/from/image:/usr/bin:/bin'), text(w)
assert '[y-z]' in message(w), text(w)  # env from domains.conf
assert commands() == ['exec', 'inspect', 'start', 'exec']
assert glob(os.path.join(tdir, 'home/.local/share/kitty-domain/own/kitten'))
pid = w.child.root_pid
with open(copied) as f:
    assert f.read() == 'contents'
assert len(notifications) == 1 and '/does/not/exist' in notifications[0][2], notifications

def exec_pid():
    with open(os.path.join(tdir, 'exec-pid')) as f:
        return int(f.read() or 0)
def lose_connection():
    os.kill(exec_pid(), 9)

# files are not copied when connecting again without the user
os.unlink(copied)
previous = exec_pid()
lose_connection()
wait_for(lambda: exec_pid() not in (0, previous) and w.child.state is State.attached and not w.child.is_disconnected, 'automatic reconnection')
assert not os.path.exists(copied)
commands()
def failed_to_connect(reason):
    e = w.child.connection_error
    return e is not None and e.code == domains.NEEDS_USER and reason in str(e)

# but not otherwise
set_state('exited')
lose_connection()
wait_for(lambda: failed_to_connect('is not running'), 'the failure to connect')
assert 'start' not in commands() and 'Press Enter to connect' in message(w), text(w)
set_state('missing')
press_enter(w)
wait_for(lambda: failed_to_connect('There is no container named box'), 'the container to be missing')
assert 'start' not in commands()
set_state('exited')
press_enter(w)
wait_for(lambda: w.child.state is State.attached and not w.child.is_disconnected and '<y|' in text(w), 'reconnection')
assert w.child.root_pid == pid and 'start' in commands()
assert os.path.exists(copied)  # as the user asked to connect

# shells are not login shells
shell = kitty.new_window('', runs_default_shell=True)
wait_for(lambda: shell.child.process_info and shell.child.cmdline, 'the shell')
assert '-l' not in shell.child.cmdline, shell.child.cmdline
for x in (w, shell):
    boss.mark_window_for_close(x.id)
wait_for(lambda: not kitty.domain.peer_id, 'disconnection')
wait_for(lambda: not glob(os.path.join(tdir, 'home/.cache/kitty/domains/*.lock')), 'the daemon to exit')
print('ok', flush=True)
os._exit(0)
"""

CONTROL = """
marker = sys.argv[1] + '-marker'
a = new_window(f'echo one; read x; echo x=$x; until [ -e "{marker}" ]; do sleep 0.01; done; exit 5')
# leaves an escape code unfinished
b = new_window("echo two; printf '\\\\033]2;title'; exec sleep 100")
wait_for_start(a, 'one')
wait_for_start(b, 'two')
pid = a.child.root_pid, b.child.root_pid

# storing how the windows are arranged
def layouts():
    results = []
    kitty.domain.request('get-layouts', {'group': domains.DEFAULT_GROUP}, lambda result, err: results.append(result['layouts']))
    wait_for(lambda: results, 'the layouts')
    return [(x['id'], x['uids'], x['layout']) for x in results[0]]
def send(layout_id, layout, *windows):
    kitty.domain.send_layout(domains.DEFAULT_GROUP, layout_id, layout, [w.child.uid for w in windows])
send('1', 'first', a, b)
send('1', 'second', a, b)
assert layouts() == [('1', [a.child.uid, b.child.uid], 'second')]
num_requests = kitty.domain.last_request_id
send('1', 'second', a, b)
assert kitty.domain.last_request_id == num_requests, 'an unchanged layout was sent'
send('2', 'other', b)
assert layouts() == [('1', [a.child.uid], 'second'), ('2', [b.child.uid], 'other')]
assert boss.domains.layout_timer  # started when a window was attached
boss.domains.save_layouts()
assert not boss.domains.layout_timer and boss.domains.layout_timer not in timers

# another kitty takes control by attaching
other = domains.Domain(address)
boss.domains.by_address['other'] = other
def attach(src, take_control=True, domain=other, read_only=False, lines=10, columns=80):
    child = DomainChild.for_running_program(
        domain, domains.DEFAULT_GROUP, src.child.uid, ['/bin/sh'], '/', src.child.remote_pid, take_control, read_only=read_only)
    ans = Window(child, lines, columns)
    child.fork()
    child.add_to_monitor(boss.child_monitor, ans.id, ans.screen)
    assert child.is_disconnected
    boss.window_id_map[ans.id] = ans
    child.resize(boss.child_monitor, ans.id, (lines, columns, columns * 10, lines * 20))
    child.mark_terminal_ready()
    return ans
a2 = attach(a)
wait_for(lambda: 'one' in text(a2) and a2.child.state is State.attached, 'the other kitty to attach')
def is_viewing(*windows): return all(w.child.state is State.viewing and w.child.is_read_only and not w.child.is_disconnected for w in windows)
wait_for(lambda: is_viewing(a, b), 'the windows to become read-only')
assert a.num_title_updates == 1
assert not kitty.domain.sent_layouts
send('1', 'refused', a)
assert layouts()[0][2] == 'second' and not kitty.domain.sent_layouts
write(a2, b'typed\\n')
wait_for(lambda: 'x=typed' in text(a2) and 'x=typed' in text(a), 'input from the other kitty')

# not without asking
third = boss.domains.by_address['third'] = domains.Domain(address)
refused = attach(b, take_control=False, domain=third)
wait_for(lambda: is_viewing(refused) and 'two' in text(refused), 'it to be read-only')
assert a2.child.state is State.attached
# closing a read-only window does not end the program
boss.mark_window_for_close(refused.id)
wait_for(lambda: refused.id in boss.closed, 'the read-only window to close')

# the screen of a read-only window has the size of the window that is being used
small = attach(a, take_control=False, domain=third, read_only=True, lines=4, columns=20)
wait_for(lambda: 'x=typed' in text(small), 'the small window')
assert small.fixed == (10, 80) and small.child.size[:2] == (4, 20), (small.fixed, small.child.size)
a2.child.resize(boss.child_monitor, a2.id, (7, 60, 600, 140))
wait_for(lambda: all(w.fixed == (7, 60) and is_viewing(w) and 'x=typed' in text(w) for w in (a, small)), 'the new size to be used')
assert small.screen.lines == 7 and small.screen.columns == 60
del boss.window_id_map[small.id]
small.child.on_window_destroyed()
boss.child_monitor.mark_for_close(small.id)
assert a2.child.environ.get('PATH'), a2.child.environ

# keys do not go to the program, instead taking control is offered
questions = []
boss.choose = lambda msg, callback, *a, **kw: questions.append(callback)
KEY = KeyEvent(ord('a'))
b.child.on_key_while_read_only(KEY)
b.child.on_key_while_read_only(KEY)
assert len(questions) == 1
questions.pop()('k')
assert is_viewing(b)
b.child.on_key_while_read_only(KEY)

# take back control, of all windows
b.screen.draw('stale')
questions.pop()('t')
assert not b.child.is_read_only
wait_for(lambda: all(w.child.state is State.attached and not w.child.is_disconnected for w in (a, b)), 'control to be regained')
wait_for(lambda: 'x=typed' in text(a) and 'another kitty' not in text(a) + text(b), 'the screen to be updated')
wait_for(lambda: is_viewing(a2) and a2.fixed, 'the other kitty to lose control')
wait_for(lambda: 'stale' not in text(b) and 'two' in text(b), 'the screen of the other window to be updated')
assert a.fixed is None and a.screen.lines == 10 and a2.fixed == (10, 80), (a.fixed, a2.fixed)
assert (a.child.root_pid, b.child.root_pid) == pid

# closing a window that is disconnected must not end the program another kitty is using
stale = domains.Domain(address)
boss.domains.by_address['stale'] = stale
gone = attach(b, take_control=False, domain=stale, read_only=True)
wait_for(lambda: is_viewing(gone), 'the window to be read-only')
gone.child.is_viewer, gone.child.state = False, State.reconnecting
stale.disconnect('test')
results = []
original_request = stale.request
stale.request = lambda cmd, args, callback=domains.ignore_result, fd=-1: original_request(
    cmd, args, lambda result, err: (results.append((cmd, err and err.code)), callback(result, err)), fd)
gone.child.on_close_requested()
wait_for(lambda: ('kill', 'controlled-elsewhere') in results, 'ending the program to be refused')
gone.child.on_window_destroyed()
boss.window_id_map.pop(gone.id, None)
boss.child_monitor.mark_for_close(gone.id)
assert alive(pid[1])

# the connection is kept while something uses it
# the connection is lost before the daemon gets the request to end a program
doomed = new_window('echo doomed; exec sleep 100')
wait_for_start(doomed, 'doomed')
real_send = domains.send_message_to_domain
domains.send_message_to_domain = lambda *a: None
boss.mark_window_for_close(doomed.id)
wait_for(lambda: doomed.id in boss.closed, 'the window to close')
kitty.domain.disconnect('test')
domains.send_message_to_domain = real_send
assert kitty.domain.uids_to_kill == {doomed.child.uid} and alive(doomed.child.root_pid)
wait_for(lambda: not alive(doomed.child.root_pid), 'the program to end')
wait_for(lambda: a.child.state is State.attached and not kitty.domain.uids_to_kill, 'reconnection')
stale.users.add('test')
stale.request('list', {})
wait_for(lambda: stale.peer_id and not stale.waiting, 'the list')
assert stale.peer_id
# another client ends the program
victim = new_window('echo victim; exec sleep 100')
wait_for_start(victim, 'victim')
stale.request('kill', {'uid': victim.child.uid})
wait_for(lambda: victim.id in boss.closed, 'the window whose program was ended to close')
stale.users.clear()
stale.disconnect_if_unused()
assert not stale.peer_id

# closing an OS window detaches
for w in (a, b, a2):
    del boss.window_id_map[w.id]
    w.child.on_window_destroyed()
    boss.child_monitor.mark_for_close(w.id)
assert a.exits == [(1 << 8, 'detached')], a.exits
wait_for(lambda: not kitty.domain.peer_id and not other.peer_id, 'disconnection')
assert all(map(alive, pid))

# a program that ended while detached
b3 = attach(b)
wait_for(lambda: b3.child.state is State.attached, 'attaching to the other window')
wait_for(lambda: not windows_in_domain(other)[a.child.uid]['attached'], 'detaching')
open(marker, 'w').close()
wait_for_end(a.child.uid, 5, other)
boss.mark_window_for_close(b3.id)
wait_for(lambda: not alive(pid[1]), 'the other program to end')
a4 = attach(a)
wait_for(lambda: a4.child.state is State.finished, 'the ended window')
t = text(a4)
assert 'x=typed' in t and 'exit code: 5' in t, t
press_enter(a4)
wait_for(lambda: a4.id in boss.closed and not other.peer_id, 'the ended window to close')
print('ok', flush=True)
os._exit(0)
"""


UPGRADE = """
import glob, json, shutil, socket, subprocess
from contextlib import suppress
tdir = os.path.dirname(sys.argv[1])
new_kitten = os.path.join(tdir, 'new-kitten')
try:
    os.link(domains.kitten_exe(), new_kitten)
except OSError:  # on another filesystem
    shutil.copy2(domains.kitten_exe(), new_kitten)
def marker(name): return os.path.join(tdir, name)
def touch(name): open(marker(name), 'w').close()
def wait_for_marker(name): return f'until [ -e "{marker(name)}" ]; do sleep 0.01; done; '

STDIN = b'x' * (512 * 1024)
a = new_window('i=0; while [ $i -lt 30 ]; do i=$((i+1)); echo "line $i"; done; while read x; do echo "got $x"; done')
busy = kitty.new_window(wait_for_marker('read') + 'echo size $(wc -c); exec sleep 100', stdin=STDIN)
ends = new_window('echo ends; ' + wait_for_marker('end') + 'exit 7')
gone = new_window('echo gone; ' + wait_for_marker('gone') + 'exit 8')
wait_for_start(a, 'line 30')
wait_for_start(ends, 'ends')
wait_for_start(gone, 'gone')
wait_for(lambda: busy.child.state is State.attached, 'busy')
windows = a, busy, ends, gone
pids = [w.child.root_pid for w in windows]

def detach(w):
    del boss.window_id_map[w.id]
    w.child.on_window_destroyed()
    boss.child_monitor.mark_for_close(w.id)

def attach(src):
    child = DomainChild.for_running_program(kitty.domain, domains.DEFAULT_GROUP, src.child.uid, ['/bin/sh'], '/', src.child.remote_pid, True)
    ans = Window(child, scrollback=100)
    child.fork()
    child.add_to_monitor(boss.child_monitor, ans.id, ans.screen)
    boss.window_id_map[ans.id] = ans
    child.resize(boss.child_monitor, ans.id, (10, 80, 800, 200))
    child.mark_terminal_ready()
    return ans

# one that ended before the daemon is replaced
detach(gone)
wait_for(lambda: not windows_in_domain()[gone.child.uid]['attached'], 'detaching')
touch('gone')
wait_for_end(gone.child.uid, 8)

pid = kitty.domain.connection.daemon_pid
key = kitty.domain.encryption_keys[a.child.domain_group].key.public
boss._handle_remote_command = lambda cmd, w, peer_id: {'ok': True, 'data': f'{bytes(cmd).decode()} for {w.id}'}

def remote_control(w, cmd):
    prefix = os.path.join(os.environ['KITTY_CACHE_DIRECTORY'], 'domains', '')
    responses = []
    for path in glob.glob(prefix + '???????-????????'):
        with socket.socket(socket.AF_UNIX) as s:
            s.connect(path)
            s.setblocking(False)
            s.sendall(f'\\x1bP@kitty-cmd{cmd}\\x1b\\\\'.encode())
            def received():
                with suppress(BlockingIOError):
                    responses.append(s.recv(1024).decode())
                    return True
            wait_for(received, 'a response')
    return [x for x in responses if f'{cmd} for {w.id}' in x]

def upgrade(exe):
    p = subprocess.run([exe, 'domain', 'upgrade', address], capture_output=True, text=True, timeout=20)
    assert p.returncode == 0 and 'now uses' in p.stdout, p.stderr

for i, exe in enumerate((new_kitten, domains.kitten_exe())):
    old_peer_id = kitty.domain.peer_id
    upgrade(exe)
    if os.path.isdir('/proc/self'):
        running = os.readlink(f'/proc/{pid}/exe')
        # under emulation this is the emulator, which need not be visible in a chroot
        if not os.path.basename(running).startswith('qemu-'):
            assert os.path.samefile(running, exe)
        else:
            with open(f'/proc/{pid}/cmdline', 'rb') as f:
                assert os.fsencode(exe) in f.read().split(b'\\0')
    # the windows are connected again without doing anything
    wait_for(lambda: kitty.domain.is_connected and kitty.domain.peer_id != old_peer_id, 'a new connection')
    assert kitty.domain.connection.daemon_pid == pid
    wait_for(lambda: all(w.child.state is State.attached and not w.child.is_disconnected for w in (a, busy, ends)), 'reconnection')
    wait_for(lambda: 'line 30' in text(a) and 'onnected' not in text(a), 'the screen')
    write(a, f'typed {i}\\n'.encode())
    wait_for(lambda: f'got typed {i}' in text(a), 'input to work')
    assert [w.child.root_pid for w in windows] == pids
    # programs can continue to use remote control
    assert kitty.domain.encryption_keys[a.child.domain_group].key.public == key
    assert len(remote_control(a, f'command {i}')) == 1

# exit statuses are still known
touch('end')
wait_for(lambda: ends.id in boss.closed, 'the program to end')
assert ends.exits == [(7 << 8, None)], ends.exits
g = attach(gone)
wait_for(lambda: g.child.state is State.finished, 'the ended window')
assert 'gone' in text(g) and 'exit code: 8' in text(g), text(g)
press_enter(g)
# all the input arrives
touch('read')
wait_for(lambda: f'size {len(STDIN)}' in text(busy), 'all the input')
# the scrollback is kept
detach(a)
a2 = attach(a)
wait_for(lambda: a2.child.state is State.attached and 'got typed 1' in text(a2), 'attaching')
assert 'line 1\\n' in ''.join(str(a2.screen.historybuf.line(i)) + '\\n' for i in range(a2.screen.historybuf.count))
for w in (a2, busy):
    boss.mark_window_for_close(w.id)
wait_for(lambda: not any(map(alive, pids)), 'the programs to end')
wait_for(lambda: not os.path.exists(sys.argv[1] + '.lock'), 'the daemon to exit')
print('ok', flush=True)
os._exit(0)
"""

DETACH = """
boss.os_window_map = {}
a = new_window('echo one; exec sleep 100')
b = kitty.new_window('echo two; exec sleep 100', group='mail')
third = boss.domains.by_address['third'] = domains.Domain(address)
other_domain_window = Kitty.new_window(SimpleNamespace(domain=third), 'echo three; exec sleep 100', group='third')
for w, t in ((a, 'one'), (b, 'two')):
    w.os_window_id = 1
    wait_for_start(w, t)
pid_a, pid_b = a.child.root_pid, b.child.root_pid
def list_groups():
    results = []
    kitty.domain.request('list', {}, lambda result, err: results.append(result['groups']))
    wait_for(lambda: results, 'list of windows')
    return {s['name']: [w['attached'] for w in s['windows']] for s in results[0]}
wait_for_start(other_domain_window, 'three')
assert set(list_groups()) == {'default', 'mail', 'third'}
# only the group is detached
boss.domains.detach(kitty.domain, 'mail')
wait_for(lambda: b.id in boss.closed, 'the window to be detached')
wait_for(lambda: list_groups()['mail'] == [False], 'the daemon to know of it')
assert a.child.state is State.attached and alive(pid_b)
# the whole domain
boss.domains.detach(kitty.domain)
wait_for(lambda: a.id in boss.closed and not kitty.domain.children, 'the other window to be detached')
assert alive(pid_a) and alive(pid_b)
assert other_domain_window.id in boss.window_id_map
# the size changes before the state of the screen is received
child = DomainChild.for_running_program(kitty.domain, 'default', a.child.uid, ['/bin/sh'], '/', pid_a, True)
r = Window(child)
child.add_to_monitor(boss.child_monitor, r.id, r.screen)
boss.window_id_map[r.id] = r
child.resize(boss.child_monitor, r.id, (10, 80, 800, 200))
child.mark_terminal_ready()
r.screen.resize(8, 80)
child.resize(boss.child_monitor, r.id, (8, 80, 800, 160))
wait_for(lambda: child.state is State.attached and text(r) == 'one' and r.screen.cursor.y == 1, 'the state for the new size')
child.on_window_destroyed()
del boss.window_id_map[r.id]
boss.child_monitor.mark_for_close(r.id)
# closing after attaching again ends the programs
for src, group in ((a, 'default'), (b, 'mail')):
    child = DomainChild.for_running_program(kitty.domain, group, src.child.uid, ['/bin/sh'], '/', src.child.remote_pid, True)
    w = Window(child)
    child.add_to_monitor(boss.child_monitor, w.id, w.screen)
    boss.window_id_map[w.id] = w
    child.resize(boss.child_monitor, w.id, (10, 80, 800, 200))
    child.mark_terminal_ready()
    wait_for(lambda: child.state is State.attached, 'attaching')
    boss.mark_window_for_close(w.id)
boss.mark_window_for_close(other_domain_window.id)
wait_for(lambda: not any(map(alive, (pid_a, pid_b))), 'the programs to end')
print('ok', flush=True)
os._exit(0)
"""


REMOTE_CONTROL = """
from kitty.domains import grant_remote_control, remote_control_grant_for, windows_granted_remote_control
boss.os_window_map = {}
def launch(name, passwords=None, allowed=True):
    w = kitty.new_window(f'echo {name}; exec sleep 100', window_attrs={'allow_remote_control': allowed, 'remote_control_passwords': passwords})
    wait_for_start(w, name)
    return w
def granted(): return windows_granted_remote_control(address)
def attach(domain, uid, take_control=True, read_only=False):
    child = DomainChild.for_running_program(domain, domains.DEFAULT_GROUP, uid, ['/bin/sh'], '/', 1, take_control, read_only=read_only)
    w = Window(child)
    boss.window_id_map[w.id] = w
    child.add_to_monitor(boss.child_monitor, w.id, w.screen)
    child.resize(boss.child_monitor, w.id, (10, 80, 800, 200))
    child.mark_terminal_ready()
    wait_for(lambda: child.state is (State.viewing if read_only else State.attached), 'attaching')
    return w

a, b, c, d = launch('one'), launch('two'), launch('three', {'pw': ['ls', 'x*'], '\\u00e9': ()}), launch('four', allowed=False)
assert granted() == {a.child.uid, b.child.uid, c.child.uid}
# of windows that are gone, in another domain, and not for this window
grant_remote_control(address, 'GONE')
grant_remote_control('ssh://other', d.child.uid)
grant_remote_control(address, '../../x')
assert '../../x' in granted() and 'x' not in os.listdir(os.path.dirname(sys.argv[1]))
boss.domains.detach(kitty.domain)
wait_for(lambda: not kitty.domain.children and not kitty.domain.peer_id, 'detaching')
assert granted() >= {a.child.uid, b.child.uid}

# another kitty
other, watching = (boss.domains.by_address.setdefault(x, domains.Domain(address)) for x in ('other', 'watching'))
viewer = attach(watching, a.child.uid, take_control=False, read_only=True)
assert not viewer.allow_remote_control
a2, b2, c2, d2 = (attach(other, w.child.uid) for w in (a, b, c, d))
assert [w.allow_remote_control for w in (a2, b2, c2, d2)] == [True, True, True, False]
assert [w.remote_control_passwords for w in (a2, b2, c2)] == [None, None, {'pw': ('ls', 'x*'), '\\u00e9': ()}]
wait_for(lambda: granted() == {a.child.uid, b.child.uid, c.child.uid}, 'the records of windows that are gone to be removed')
assert windows_granted_remote_control('ssh://other') == {d.child.uid}
# an older record must not remove the restrictions
grant_remote_control(address, c.child.uid)
c2.child.update_remote_control(is_new=False)
assert remote_control_grant_for(address, c.child.uid).passwords == c2.remote_control_passwords
# a permission that was removed stays removed, but the restrictions are kept
for w in (c2, b2):
    domains.revoke_remote_control(address, w.child.uid)
    w.child.update_remote_control(is_new=False)
    assert not w.allow_remote_control and w.child.uid not in granted()
assert c2.remote_control_passwords and not b2.remote_control_passwords
for w in (c2, b2):  # not recorded, for example, because the disk was full
    w.allow_remote_control = True
    w.child.update_remote_control(is_new=False)
    assert w.allow_remote_control and w.child.uid in granted()
# another kitty that does not have the record knows that there are restrictions
assert [w.child.is_remote_control_restricted for w in (a2, b2, c2, d2)] == [False, False, True, False]
for grant in (False, True):  # a record without passwords is not that of the window
    domains.revoke_remote_control(address, c.child.uid)
    if grant:
        grant_remote_control(address, c.child.uid)
    c2.allow_remote_control, c2.remote_control_passwords = False, None
    c2.child.update_remote_control(is_new=False)
    assert not c2.allow_remote_control and c2.remote_control_passwords == {'!': ()}
c2.allow_remote_control, c2.remote_control_passwords = True, c.remote_control_passwords
c2.child.update_remote_control(is_new=False)
# nor allow a new window
grant_remote_control(address, d.child.uid)
d2.child.update_remote_control(is_new=True)
assert d.child.uid not in granted() and not d2.allow_remote_control

boss.mark_window_for_close(viewer.id)
wait_for(lambda: viewer.id in boss.closed, 'the read-only window to close')
assert a.child.uid in granted()
boss.mark_window_for_close(a2.id)
wait_for(lambda: a2.id in boss.closed, 'the window to close')
assert granted() == {b.child.uid, c.child.uid}
os.kill(windows_in_domain()[b.child.uid]['pid'], 9)
wait_for(lambda: b2.id in boss.closed, 'the program to end')
assert granted() == {c.child.uid}
for w in (c2, d2):
    boss.mark_window_for_close(w.id)
wait_for(lambda: not other.children, 'the windows to close')
assert not granted()
print('ok', flush=True)
os._exit(0)
"""

# the path for the socket is too long
ABSTRACT_SOCKET = """
import subprocess
from kitty.constants import kitten_exe
boss._handle_remote_command = lambda cmd, w, peer_id: {'ok': True, 'data': f'response for {w.id}'}
w = new_window(f'echo "<$KITTY_LISTEN_ON>"; read x; {kitten_exe()} @ ls 2>&1; exec sleep 100')
wait_for_start(w, '>')
to = text(w).partition('<')[2].partition('>')[0]
assert to.startswith('unix:@kitty-rc-'), to
old_peer_id = kitty.domain.peer_id
p = subprocess.run([kitten_exe(), 'domain', 'upgrade', address], capture_output=True, text=True, timeout=20)
assert p.returncode == 0, p.stderr
wait_for(lambda: kitty.domain.peer_id not in (0, old_peer_id) and w.child.state is State.attached and 'onnected' not in text(w), 'connecting again')
boss.child_monitor.needs_write(w.id, b'\\r')
wait_for(lambda: f'response for {w.id}' in text(w), 'the response')
name = to.partition(':')[2]
def is_listening():
    with open('/proc/net/unix') as f:
        return name in f.read()
assert is_listening()
boss.mark_window_for_close(w.id)
wait_for(lambda: not is_listening(), 'the socket to be closed')
print('ok', flush=True)
os._exit(0)
"""

REMOTE_CONTROL_COMMANDS = """
from kitty.boss import Boss as RealBoss
from kitty.constants import kitten_exe
from kitty.domains_conf import parse_domains_conf
from kitty.fast_data_types import get_options
from kitty.types import AsyncResponse
from kitty.fast_data_types import EllipticCurveKey
BaseTest().set_options({'shell_integration': frozenset({'disabled'}), 'remote_control_password': {'pw': ('ls',)}})
received = []
def execute(pcmd, window, peer_id, self_window):
    assert window is self_window and peer_id < 0
    received.append((pcmd['cmd'], window.id, peer_id))
    if respond == 'late':
        return AsyncResponse()
    if respond == 'early':
        boss.domains.send_remote_control_response(peer_id, {'ok': True, 'data': 'early response'})
        return AsyncResponse()
    return {'ok': True, 'data': respond}
respond = 'a response'
boss.encryption_key, boss.peer_data_map, boss.allow_remote_control = EllipticCurveKey(), {}, 'n'
boss._execute_remote_command = execute
boss._handle_remote_command = lambda *a: RealBoss._handle_remote_command(boss, *a)
Window.remote_control_allowed = lambda self, pcmd, extra_data: RealWindow.remote_control_allowed(self, pcmd, extra_data)
from kitty.window import Window as RealWindow

def run(args, expected, **kw):
    w = new_window(f'read x; {kitten_exe()} @ {args} 2>&1; echo done; exec sleep 100')
    vars(w).update(kw)
    wait_for(lambda: w.child.state is State.attached, 'the program to start')
    enter(w)
    wait_for(lambda: expected in text(w), expected)
    return w
def enter(w): boss.child_monitor.needs_write(w.id, b'\\r')

run('ls', 'Remote control is disabled')
assert not received
# allowed for all windows in the domain, unless the window has restrictions of its own
def allow_in_domain(*lines):
    BaseTest().set_options({'shell_integration': frozenset({'disabled'}), 'remote_control_password': {'pw': ('ls',)}})
    get_options().domains_conf = parse_domains_conf(lines)
allow_in_domain(f'domain {address}x', 'allow_remote_control yes')
run('ls', 'Remote control is disabled')
allow_in_domain(f'domain {address}', f'domain {address}', 'allow_remote_control yes')
w = run('ls', 'a response')
run('ls', 'Remote control disallowed by window specific password', allow_remote_control=True, remote_control_passwords={'other': ('ls',), '!': ()})
run('ls', 'Remote control is disabled', remote_control_passwords={'other': ('ls',)})
assert boss.domains.allow_remote_control(w) and not boss.domains.allow_remote_control(None)
w.child.is_viewer = True
assert not boss.domains.allow_remote_control(w)
w.child.is_viewer = False
allow_in_domain()
run('ls', 'Remote control is disabled')
run('ls', 'a response', allow_remote_control=True)
run('ls', 'Remote control disallowed by window specific password', allow_remote_control=True, remote_control_passwords={'other': ('ls',), '!': ()})
boss.allow_remote_control = 'socket-only'
run('ls', 'over a socket only')
boss.listening_on = 'unix:x'
w = run('ls', 'a response')
assert received[-1][:2] == ('ls', w.id)
num = len(received)
run('ls', 'Remote control disallowed by window specific password', allow_remote_control=True, remote_control_passwords={'other': ('ls',), '!': ()})
assert len(received) == num
boss.allow_remote_control, boss.listening_on = 'password', ''
password = '--password=pw --use-password=always'
run(f'{password} ls', 'a response')
run(f'{password} close-tab', 'rejected this password')
for respond, expected in {'early': 'early response', 'late': 'late response'}.items():
    if respond == 'early':
        w = run(f'{password} ls', expected)
        continue
    num = len(received)
    w = run(f'{password} ls', '')
    wait_for(lambda: len(received) > num, 'the command')
    boss.domains.send_remote_control_response(-12345, None)
    boss.domains.send_remote_control_response(received[-1][-1], {'ok': True, 'data': expected})
    wait_for(lambda: expected in text(w), expected)
wait_for(lambda: not kitty.domain.remote_control_peers, 'the programs to be forgotten')

# another kitty, with the same program
respond = 'from the other'
w = new_window(f'read x; {kitten_exe()} @ {password} ls; exec sleep 100')
wait_for(lambda: w.child.state is State.attached, 'the program to start')
key = boss.domains.decryption_key_for(w)
assert key.key is not boss.encryption_key and abs(time.time_ns() - key.not_before) < 60 * 10**9
assert boss.domains.decryption_key_for(None) == (boss.encryption_key, 0)
other = boss.domains.by_address['other'] = domains.Domain(address)
child = DomainChild.for_running_program(other, domains.DEFAULT_GROUP, w.child.uid, ['/bin/sh'], '/', 1, take_control=True)
w2 = Window(child)
boss.window_id_map[w2.id] = w2
child.add_to_monitor(boss.child_monitor, w2.id, w2.screen)
child.resize(boss.child_monitor, w2.id, (10, 80, 800, 200))
child.mark_terminal_ready()
wait_for(lambda: child.state is State.attached, 'attaching')
key2 = boss.domains.decryption_key_for(w2)
assert key2.key.public == key.key.public and key2.not_before > key.not_before
in_group = kitty.new_window('exec sleep 100', group='another')
wait_for(lambda: in_group.child.state is State.attached, 'the program to start')
assert boss.domains.decryption_key_for(in_group).key.public != key.key.public
enter(w2)
wait_for(lambda: respond in text(w2), 'the response')
assert received[-1][1] == w2.id

# the connection is closed once there are no more responses, for commands sent in parts and ones that are cancelled
import json, socket
boss._execute_remote_command = lambda *a: RealBoss._execute_remote_command(boss, *a)
boss.allow_remote_control, on_run = 'y', []
boss.run_background_process = lambda cmdline, notify_on_death, **kw: on_run.append(notify_on_death)
w = new_window('echo "<$KITTY_LISTEN_ON>"; exec sleep 100')
wait_for_start(w, '>')
path = text(w).replace('\\n', '').partition('<unix:')[2].partition('>')[0]
def send(*commands):
    s = socket.socket(socket.AF_UNIX)
    s.connect(path)
    for x in commands:
        x = json.dumps({'cmd': 'run', 'version': [0, 26, 0], **x}) if isinstance(x, dict) else x
        s.sendall(f'\\x1bP@kitty-cmd{x}\\x1b\\\\'.encode())
    s.shutdown(socket.SHUT_WR)
    s.setblocking(False)
    return s
def response_to(s):
    ans = []
    def is_finished():
        try:
            ans.append(s.recv(65536))
        except BlockingIOError:
            return False
        return not ans[-1]
    wait_for(is_finished, 'the connection to be closed')
    s.close()
    return b''.join(ans).decode()
def parts(name):
    chunks = ('eA==', {'stream': True}), ('eA==', {}), ('eA==', {}), ('', {})
    return [{'async': name, 'stream_id': name, 'payload': {'cmdline': ['x'], 'data': x}, **kw} for x, kw in chunks]
s = send(*parts('one'))
wait_for(lambda: on_run, 'the command')
on_run.pop()(0, None)
r = response_to(s)
assert r.count('"ok"') == 2 and '"exit_code"' in r, r
s = send(*parts('two'))
wait_for(lambda: on_run, 'the command')
assert len(boss.domains.by_address[address].remote_control_peers) == 1
assert response_to(send({'async': 'two', 'cancel_async': True, 'no_response': True})) == ''
r = response_to(s)
assert r.count('"ok"') == 1, r
on_run.pop()(0, None)
s = send(*parts('three')[:2])
assert response_to(s).count('"ok"') == 1  # incomplete
from kitty.remote_control import active_streams
wait_for(lambda: not active_streams, 'the stream to be aborted')
import kitty.remote_control as rc
rc.log_error = lambda *a: None
assert 'is invalid' in response_to(send('{}'))
# closing the window with a command outstanding
s = send(*parts('four'))
wait_for(lambda: on_run, 'the command')
boss.mark_window_for_close(w.id)
r = response_to(s)
# the daemon can notice that the program has ended before it gets the response from kitty
assert 'The window was closed' in r or 'No kitty' in r, r
wait_for(lambda: not kitty.domain.remote_control_peers, 'the programs to be forgotten')
print('ok', flush=True)
os._exit(0)
"""

SESSION_FILE = """
marker = sys.argv[1] + '-marker'
runs = 0
def load(uid, script='echo loaded; exec sleep 100', domain=None, group=domains.DEFAULT_GROUP, stdin=None):
    child = DomainChild(['/bin/sh', '-c', script], '/', stdin=stdin)
    child.domain, child.domain_group = domain or kitty.domain, group
    child.attach_if_running(uid)
    child.fork()
    w = Window(child)
    boss.window_id_map[w.id] = w
    child.add_to_monitor(boss.child_monitor, w.id, w.screen)
    child.resize(boss.child_monitor, w.id, (10, 80, 800, 200))
    child.mark_terminal_ready()
    return w
def press(w, key, **kw): w.child.on_key_while_disconnected(KeyEvent(key, **kw))
def detach(*windows):
    for w in windows:
        del boss.window_id_map[w.id]
        w.child.on_window_destroyed()
        boss.child_monitor.mark_for_close(w.id)

# nothing is running
a = load('GONE')
assert a.child.uid_in_domain == 'GONE'
wait_for_start(a, 'loaded')
uid, pid = a.child.uid, a.child.root_pid
assert uid != 'GONE' and a.child.uid_in_domain == uid
# it is in use by another window here
b = load(uid, 'cat; echo second; exec sleep 100', stdin=b'the input')
wait_for_start(b, 'second')
assert b.child.uid != uid and 'the input' in text(b)
boss.mark_window_for_close(b.id)
wait_for(lambda: b.id in boss.closed, 'the second window to close')
# still running
detach(a)
c = load(uid, 'echo wrong')
wait_for_start(c, 'loaded')
assert (c.child.uid, c.child.root_pid) == (uid, pid) and 'wrong' not in text(c)
write(c, b'')

# used by another kitty
other = boss.domains.by_address['other'] = domains.Domain(address)
d, e = load(uid, domain=other), load('GONE', 'cat; echo new; exec sleep 100', domain=other, stdin=b'the input')
wait_for(lambda: all(w.child.is_viewer or w.child.state is State.controlled_elsewhere for w in (d, e)), 'loading to be refused')
assert 'used by another kitty' in text(e)
assert c.child.state is State.attached
press_enter(e)
wait_for_start(d, 'loaded')
wait_for_start(e, 'new')
assert d.child.root_pid == pid and 'the input' in text(e)
wait_for(lambda: c.child.state is State.viewing, 'control to be lost')
for w in (c, d, e):
    boss.mark_window_for_close(w.id)
wait_for(lambda: all(w.id in boss.closed for w in (c, d, e)) and not alive(pid), 'the windows to close')

# closed before it is known that it is gone
f = load('GONE', f'echo > {marker}')
boss.mark_window_for_close(f.id)
wait_for(lambda: f.id in boss.closed and not kitty.domain.peer_id, 'the window to close')
assert not os.path.exists(marker) and not kitty.domain.children

# running again
script = f'echo run; until [ -e "{marker}" ]; do sleep 0.01; done; exit 6'
g = load('GONE', script)
wait_for_start(g, 'run')
uid, pid = g.child.uid, g.child.root_pid
keep = new_window('echo keep; exec sleep 100')
wait_for_start(keep, 'keep')
detach(g)
open(marker, 'w').close()
wait_for_end(uid, 6)
g = load(uid, script)
wait_for(lambda: g.child.state is State.finished and g.child.is_disconnected, 'the ended window')
t = text(g)
assert 'exit code: 6' in t and 'Press R' in t, t
os.remove(marker)
press(g, ord('r'), mods=4)
assert g.child.state is State.finished
sent = []
def record(cmd, args, *a, request=g.child.domain.request):
    sent.append((cmd, args))
    request(cmd, args, *a)
g.child.domain.request = record
press(g, 0x43a, alternate_key=ord('r'))
del g.child.domain.request
assert g.child.state is State.attaching
assert [a['image_command_token'] for cmd, a in sent if cmd == 'run-again'] == [g.child.image_command_token], sent
wait_for_start(g, 'run')
wait_for(lambda: 'exit code' not in text(g) and 'run' in text(g), 'the screen to be reset')
assert g.child.uid == uid and g.child.root_pid != pid and g.child.uid_in_domain == uid
open(marker, 'w').close()
wait_for(lambda: g.id in boss.closed, 'the program to end again')
assert boss.closed[g.id] == 6 << 8, boss.closed

# failing to run it again
cwd = sys.argv[1] + '-cwd'
os.mkdir(cwd)
h = DomainChild(['/bin/sh', '-c', 'echo ready; read x'], cwd)
h.domain = kitty.domain
h.fork()
hw = Window(h)
boss.window_id_map[hw.id] = hw
h.add_to_monitor(boss.child_monitor, hw.id, hw.screen)
h.resize(boss.child_monitor, hw.id, (10, 80, 800, 200))
h.mark_terminal_ready()
wait_for_start(hw, 'ready')
pid = h.root_pid
detach(hw)
os.kill(pid, 9)
wait_for_end(h.uid, 128 + 9)
os.rmdir(cwd)
i = load(h.uid)
wait_for(lambda: i.child.state is State.finished and i.child.is_disconnected, 'the killed window')
assert 'exit code: 137' in text(i), text(i)
for attempt in range(2):
    press(i, ord('r'))
    wait_for(lambda: i.child.state is State.finished and text(i).count('Failed to run the program again') == attempt + 1, 'running again to fail')
press_enter(i)
boss.mark_window_for_close(keep.id)
wait_for(lambda: i.id in boss.closed and not kitty.domain.peer_id, 'the windows to close')
print('ok', flush=True)
os._exit(0)
"""


class TestDomains(BaseTest):
    def run_script(self, script, cache_subdirs=(), **extra_env):
        # The daemon can still be removing its files when the script ends
        with tempfile.TemporaryDirectory(prefix='kd', ignore_cleanup_errors=True) as tdir:
            # see TestTalkThread.run_script()
            code = f'exec(compile({PRELUDE + script!r}, "domains-test", "exec", optimize=0), {{}})'
            env = {**os.environ, 'KITTY_CACHE_DIRECTORY': os.path.join(tdir, 'cache', *cache_subdirs), **extra_env}
            try:
                p = subprocess.run(
                    [kitty_exe(), '+runpy', code, os.path.join(tdir, 's')], capture_output=True, text=True, timeout=90, env=env, start_new_session=True
                )
            finally:
                # The daemon exits by itself, unless the test failed
                for path in glob(os.path.join(tdir, '*.lock')) + glob(os.path.join(tdir, 'cache/domains/*.lock')):
                    with suppress(OSError, ValueError, KeyError), open(path) as f:
                        os.kill(json.load(f)['pid'], signal.SIGTERM)
            self.assertEqual(p.returncode, 0, p.stderr)
            self.assertIn('ok', p.stdout, p.stderr)
            self.assertEqual('', p.stderr)

    def test_domain_life_cycle(self):
        self.run_script(LIFE_CYCLE)

    def test_domain_connector(self):
        self.run_script(CONNECTOR, KITTY_DOMAIN_IDLE_TIMEOUT='100ms')

    @unittest.skipUnless(sys.platform == 'linux', 'Domains in containers need Linux in the container')
    def test_domain_in_container(self):
        self.run_script(CONTAINER)

    def test_domain_upgrade(self):
        self.run_script(UPGRADE, KITTY_DOMAIN_IDLE_TIMEOUT='100ms')

    def test_domain_detach(self):
        self.run_script(DETACH)

    def test_domain_remote_control_grants(self):
        self.run_script(REMOTE_CONTROL)

    def test_domain_remote_control_commands(self):
        self.run_script(REMOTE_CONTROL_COMMANDS)

    @unittest.skipUnless(sys.platform == 'linux', 'abstract sockets exist only on Linux')
    def test_domain_abstract_remote_control_socket(self):
        self.run_script(ABSTRACT_SOCKET, cache_subdirs=('x' * 100,))

    def test_domain_invalid_remote_control_grants(self):
        from kitty.domains import parse_remote_control_grant

        valid = {'address': 'a', 'uid': 'b', 'passwords': {'p': ['ls']}}
        self.ae(parse_remote_control_grant(json.dumps(valid).encode()), ('a', 'b', {'p': ('ls',)}))
        # the restrictions must not be lost
        for changes in ({'passwords': None}, {'passwords': {'p': None}}, {'passwords': {'p': [1]}}, {'passwords': {'p': 'ls'}}, {'uid': 1}):
            with self.assertRaises(ValueError):
                parse_remote_control_grant(json.dumps(valid | changes).encode())
        for raw in (b'', b'[]', b'{"address": "a", "uid": "b"}', b'\xff'):
            with self.assertRaises(ValueError):
                parse_remote_control_grant(raw)

    def test_domain_session_file(self):
        self.run_script(SESSION_FILE)

    def test_domain_control(self):
        self.run_script(CONTROL)

    def test_domain_program_killed_on_reconnecting_is_forgotten(self):
        from unittest.mock import patch

        from kitty.domains import Connection, Domain

        replies = {}

        def request(self, cmd, args, callback=None, fd=-1):
            replies[cmd] = callback

        d = Domain('ssh://h')
        d.connection, d.uids_to_kill = Connection(d), {'a'}
        with patch.object(Domain, 'request', request), patch('kitty.domains.remember_domain'), patch('kitty.domains.forget_domain') as forget:
            d.on_hello({}, None)
            # the list was requested before the program was killed, so it is still in it
            replies['list']({'groups': [{'windows': [{'uid': 'a'}]}]}, None)
        self.ae(d.program_uids, set())
        forget.assert_called_with(d.address)

    def fake_domain(self):
        from kitty.domains import Connection, Domain

        class FakeConnection(Connection):
            def __init__(self, domain):
                super().__init__(domain)
                self.sent, self.is_closed = [], False
                connections.append(self)

            def start(self, domain):
                pass

            def send(self, data, fd=-1):
                if fd > -1:
                    os.close(fd)
                self.sent.append(json.loads(data))

            def close(self):
                super().close()
                self.is_closed = True

        connections = []
        d = Domain('ssh://h', FakeConnection)
        results = []

        def request(cmd):
            d.request(cmd, {}, lambda result, err: results.append((cmd, err and err.code)))

        def respond(connection, cmd, **result):
            request_id = next(m['id'] for m in connection.sent if m['cmd'] == cmd)
            d.on_message(json.dumps({'id': request_id, 'result': result}).encode())

        return d, connections, results, request, respond

    def test_domain_abandoned_attempt_is_ignored(self):
        d, connections, results, request, respond = self.fake_domain()
        with d.without_user():
            request('kill')
        first = connections[-1]
        self.assertTrue(first.is_automatic)
        # the user wants to connect, which needs an attempt that can ask for a password
        d.connect()
        second = connections[-1]
        self.ae((len(connections), first.is_closed, second.is_automatic), (2, True, False))
        d.connect()  # it is not replaced in turn
        self.ae(len(connections), 2)
        # what the first one reports now does not matter
        d.on_attempt_failed(first, 'late')
        d.on_connection_opened(first)
        self.ae((first.sent, results, d.connection), ([], [], second))
        d.on_connection_opened(second)
        self.ae([m['cmd'] for m in second.sent], ['hello'])
        respond(second, 'hello')
        self.ae([m['cmd'] for m in second.sent], ['hello', 'list', 'kill'])
        respond(second, 'kill')
        self.ae(results, [('kill', None)])

    def test_domain_connection_failures(self):
        from kitty.domains import DISCONNECTED, NEEDS_USER

        d, connections, results, request, respond = self.fake_domain()
        request('a')
        d.on_connection_opened(connections[-1])
        d.on_message(json.dumps({'event': 'connect-failed', 'result': {'message': 'no password', 'needs_user': True}}).encode())
        self.ae((results, d.connection, connections[-1].is_closed), ([('a', NEEDS_USER)], None, True))
        results.clear()
        # the next request connects again
        request('b')
        self.ae(len(connections), 2)
        d.on_connection_opened(connections[-1])
        respond(connections[-1], 'hello')
        self.assertTrue(d.is_connected)
        d.disconnect('lost')
        self.ae((results, d.is_connected), ([('b', DISCONNECTED)], False))

    def test_domain_older_version_warning(self):
        from unittest.mock import patch

        from kitty.constants import version
        from kitty.domains import Domain

        d = Domain('ssh://h')
        with patch('kitty.domains.get_boss') as get_boss:
            notify = get_boss.return_value.notification_manager.send_old_domain_notification
            for theirs in (list(version), [999, 0, 0]):
                d.warn_if_older({'kitty_version': theirs})
            notify.assert_not_called()
            for _ in range(2):
                d.warn_if_older({'kitty_version': [0, 1, 0]})
            notify.assert_called_once()

    def test_domain_stale_exit_is_not_acknowledged(self):
        from unittest.mock import MagicMock, patch

        from kitty.domains import Domain, DomainChild, State

        sent = []

        def request(self, cmd, args, callback=None, fd=-1):
            sent.append(cmd)

        d = Domain('unix:/does-not-exist')

        def exited():
            d.on_event('exited', {'uid': 'a', 'exit_status': 3})

        def child(state=State.attaching, **kw):
            ans = DomainChild.for_running_program(d, 'default', 'a', ['sh'], '/', 1, False)
            ans.state = state
            for k, v in kw.items():
                setattr(ans, k, v)
            d.children[:] = [ans]
            return ans

        def attach_result(c, **result):
            c.on_attach_result(MagicMock(), c.size, {'pid': 1, **result}, None)

        with patch.object(Domain, 'request', request), patch.object(Domain, 'program_ended'), patch('kitty.domains.get_boss'):
            # the window was detached, or is being detached
            exited()
            child(State.attached, is_detaching=True)
            exited()
            self.ae(sent, [])
            # the event is for an earlier attachment, as the program had ended before this one
            c = child()
            exited()
            attach_result(c, exit_status=3)
            self.ae((sent, c.ended_while_disconnected), ([], True))
            # the program ended after being attached to
            c = child()
            exited()
            self.ae(sent, [])
            attach_result(c)
            self.ae((sent, c.wait_status), (['acknowledge-exit'], 3 << 8))
            # attaching again, as the socket of the window was closed first
            sent.clear()
            c = child(has_attached=True)
            exited()
            self.ae((sent, c.wait_status), (['acknowledge-exit'], 3 << 8))

    def test_domain_on_other_computer_is_not_trusted(self):
        from types import SimpleNamespace
        from unittest.mock import Mock, patch

        from kitty.domains import (
            MAX_READ_ONLY_CELLS,
            MAX_SCREEN_SIZE,
            MAX_UNANSWERED_REQUESTS,
            Domain,
            limited_screen_size,
            wait_status_from,
        )
        from kitty.launch import get_env, parse_launch_args, remote_domain_for_launch
        from kitty.utils import get_hostname
        from kitty.window import SaveAsSessionOptions, Window

        save_options = SaveAsSessionOptions()
        save_options.use_foreground_process = True
        self.ae([wait_status_from(x) for x in (3, -1, 2**40, 'x')], [3 << 8, 0, 255 << 8, 0])
        d = Domain('ssh://flood')
        answers: list[str] = []
        for i in range(MAX_UNANSWERED_REQUESTS + 1):
            d.waiting[i] = lambda result, err: answers.append(err.code)
        d.on_message(b'{"event": "process-info", "result": {}}')
        self.ae((len(d.waiting), len(answers)), (0, MAX_UNANSWERED_REQUESTS + 1))
        self.ae(limited_screen_size(None), None)
        self.ae(limited_screen_size({'lines': 24, 'columns': 80}), (24, 80))
        self.ae(limited_screen_size({'lines': 0, 'columns': 2**31}), (1, MAX_SCREEN_SIZE))
        self.ae(limited_screen_size({'lines': 2**31, 'columns': 2**31}), None)
        self.ae(limited_screen_size({'lines': 24, 'columns': 80}, MAX_READ_ONLY_CELLS), None)

        def processes(*cmdlines):
            return [{'pid': 100 + i, 'cmdline': c, 'cwd': '/remote'} for i, c in enumerate(cmdlines)]

        evil = {'BASH_ENV': '/evil', 'PATH': '/evil'}
        child = SimpleNamespace(
            remote_domain='ssh://me@h:23', foreground_environ=evil, foreground_cwd='/remote', cmdline=['sh'],
            foreground_processes=processes(['kitten', 'ssh', 'h'], ['/bin/sh', '-c', 'evil # ControlPath=', '--', 'x']),
            root_pid=1, pid_for_cwd=os.getpid(), cmdline_of_pid=lambda pid: ['vim', 'x'], argv=['sh'],
        )  # fmt: skip

        def launch_options(*args):
            return parse_launch_args(list(args)).opts

        # programs that run on this computer
        for args in ((), ('--type=background', '--cwd=current'), ('--domain=!', '--cwd=current')):
            opts = launch_options('--copy-env', *args)
            self.ae(remote_domain_for_launch(opts, child), '')
            self.assertNotIn('BASH_ENV', get_env(opts, child))
        self.ae(get_env(launch_options('--copy-env', '--cwd=current'), child), evil)

        window = SimpleNamespace(child=child, is_active=True, os_window_id=0)
        with patch('subprocess.Popen') as popen, patch('kitty.window.current_focused_os_window_id', return_value=0):
            self.set_options({'command_on_bell': ['cmd']})
            Window.on_bell(window)
            kw = popen.call_args.kwargs
            self.assertIsNone(kw['cwd'])
            self.assertNotIn('BASH_ENV', kw['env'])
        with patch('kitty.window.get_boss') as boss:
            Window.handle_remote_file(window, 'h', '/file')
            self.ae(json.loads(boss().run_kitten.call_args.args[-1])[1:], ['ssh://me@h:23'])
            child.remote_domain = 'podman://c'
            Window.handle_remote_file(window, 'h', '/file')
            self.ae(json.loads(boss().run_kitten.call_args.args[-1])[1:], ['podman://c'])
            # containers can have the same hostname as this computer
            window.open_url_handler, window.handle_remote_file = None, Mock()
            window.handle_remote_file_url = partial(Window.handle_remote_file_url, window)
            window.text_source_window_id, window.text_source_domain = 0, ''
            window.window_for_files = partial(Window.window_for_files, window)
            # hyperlinks and URLs in the text
            for hyperlink_id in (1, 0):
                for netloc in ('', 'localhost', get_hostname()):
                    window.handle_remote_file.reset_mock()
                    Window.open_url(window, f'FILE://{netloc}/a%20b', hyperlink_id)
                    self.ae(window.handle_remote_file.call_args.args[1], '/a b')
            # replacing bytes that are not UTF-8 would name a different file
            window.handle_remote_file.reset_mock()
            Window.open_url(window, 'file:///a%ff', 1)
            window.handle_remote_file.assert_not_called()
            boss().show_error.assert_called_once()
            boss().open_url.assert_not_called()
            # text that does not say it is a file is not treated as one
            window.handle_remote_file.reset_mock()
            for url in ('/a/b:12', 'https://h/a'):
                Window.open_url(window, url, 0)
                self.ae(boss().open_url.call_args.args[0], url)
            window.handle_remote_file.assert_not_called()
            boss().open_url.reset_mock()

            # A window on this computer showing the text of a window in a domain, such as a history pager
            def fake_window(wid, domain):
                ans = SimpleNamespace(
                    id=wid, child=SimpleNamespace(remote_domain=domain), text_source_window_id=0, text_source_domain='',
                    screen=SimpleNamespace(last_reported_cwd=b''), handle_remote_file=Mock(), open_url_handler=None,
                )  # fmt: skip
                for name in ('set_text_source', 'window_for_files', 'handle_remote_file_url', 'handle_remote_path'):
                    setattr(ans, name, partial(getattr(Window, name), ans))
                return ans

            source, pager, second_pager = fake_window(1, 'podman://c'), fake_window(2, ''), fake_window(3, '')
            pager.set_text_source(source)
            second_pager.set_text_source(pager)
            boss().window_id_map = {1: source, 2: pager, 3: second_pager}
            for hyperlink_id, w in ((1, pager), (0, pager), (1, second_pager)):
                source.handle_remote_file.reset_mock()
                Window.open_url(w, 'file:///a', hyperlink_id, is_remote=False)
                source.handle_remote_file.assert_called_once_with('', '/a')

            def path_opens(path, expected):
                source.handle_remote_file.reset_mock()
                self.assertTrue(pager.handle_remote_path(path))
                self.ae([c.args[1] for c in source.handle_remote_file.call_args_list], expected)

            path_opens('/a/b', ['/a/b'])
            path_opens('b', [])  # the directory is not known
            source.screen.last_reported_cwd = b'file://h/x/y'
            path_opens('b', ['/x/y/b'])
            path_opens('~/b', [])
            # once the window in the domain is closed, nothing is opened
            del boss().window_id_map[1]
            source.handle_remote_file.reset_mock()
            Window.open_url(pager, 'file:///a', 1)
            self.assertTrue(pager.handle_remote_path('/a'))
            boss().open_url.assert_not_called()
            pager.handle_remote_file.assert_not_called()
            # text from a window on this computer
            local = fake_window(4, '')
            pager.set_text_source(local)
            boss().window_id_map[4] = local
            self.assertFalse(pager.handle_remote_path('/a'))
            self.assertFalse(pager.handle_remote_file_url('file:///a'))
            boss().run_kitten.reset_mock()
            child.foreground_processes = processes(['ssh', 'x'])
            Window.handle_remote_file(window, 'x', '/file')
            boss().run_kitten.assert_not_called()

        # its processes are not those with the same pid here
        window = SimpleNamespace(creation_spec=None, child=child, at_prompt=False, last_cmd_cmdline='', ssh_kitten_cmdline=lambda: [], screen=None)
        s = Window.serialized_child(window, save_options)
        self.ae(list(s.cmd_at_shell_startup), ['vim', 'x'])

    def test_domain_log_file(self):
        # the log is opened before the previous daemon exits, which removes it
        from kitty.constants import kitten_exe

        with tempfile.TemporaryDirectory(ignore_cleanup_errors=True) as tdir:
            log = os.path.join(tdir, 'log')
            r, w = os.pipe()
            with open(r, 'rb') as ready, open(log, 'wb') as stderr:
                os.unlink(log)
                p = subprocess.Popen(
                    # the shell makes the pipe have the file descriptor the daemon expects
                    # via STDIN as some shells cannot redirect from file descriptors larger than 9
                    ['sh', '-c', 'exec "$0" "$@" 3>&0 0</dev/null', kitten_exe(), 'domain', 'serve', '--background-child', '--', 'local:log'],
                    env=dict(os.environ, KITTY_CACHE_DIRECTORY=tdir), stdin=w, stderr=stderr,
                )  # fmt: skip
                os.close(w)
                try:
                    self.ae(ready.read(5), b'ready')
                    pattern = os.path.join(tdir, 'domains', '*.log')
                    self.ae(len(glob(pattern)), 1)
                finally:
                    p.terminate()
                    p.wait(10)
            self.ae(glob(pattern), [])

    def test_domain_terminal_info(self):
        from unittest.mock import patch

        from kitty.domains import terminal_info
        from kitty.terminfo import get_capabilities, queryable_capability_values

        opts = self.set_options()
        t = terminal_info()
        self.ae(t['colors']['foreground'], int(opts.foreground))
        self.ae(t['colors']['1'], int(opts.color1))
        self.ae(len(t['colors']), 256 + 7)
        # the same answers as when attached
        for name, val in queryable_capability_values().items():
            q = name.encode().hex()
            expected = f'1+r{q}' + (f'={val.encode().hex()}' if val else '')
            self.ae(tuple(get_capabilities(q, opts)), (expected,), name)
        # the colors of the domain, for its default background
        with patch('kitty.domains.glfw_get_system_color_theme', return_value='no_preference'):
            t = terminal_info({'no_preference': {'background': 0xEEEEEE}})
        self.ae((t['colors']['background'], t['color_scheme']), (0xEEEEEE, '?997;2n'))
        for option, blocked in {'no': False, 'warn-and-allow': False, 'yes': True, 'warn-and-block': True}.items():
            self.set_options({'harden_graphics_protocol': option})
            self.assertIs(terminal_info()['harden_graphics_protocol'], blocked, option)

    def test_domain_colors_from_config(self):
        from unittest.mock import patch

        from kitty.domains import Domains
        from kitty.fast_data_types import set_boss

        self.set_options()
        applied, pids, problems = [], [], []
        window = SimpleNamespace(color_domain='local:x', apply_domain_colors=lambda: applied.append(domains.color_schemes['local:x']))
        boss = SimpleNamespace(
            all_windows=(window,),
            monitor_pid=lambda pid, callback: pids.append((pid, callback)),
            notification_manager=SimpleNamespace(send_domain_problem_notification=lambda *a: problems.append(a)),
        )
        domains = boss.domains = Domains()
        set_boss(boss)
        self.addCleanup(set_boss, None)

        def wait():
            pid, callback = pids.pop()
            end = time.monotonic() + 20
            while (r := os.waitpid(pid, os.WNOHANG))[0] == 0:
                if time.monotonic() > end:
                    os.kill(pid, signal.SIGKILL)
                    os.waitpid(pid, 0)
                    self.fail('Reading the colors timed out')
                time.sleep(0.005)
            callback(r[1], None)

        with tempfile.TemporaryDirectory() as tdir, patch('kitty.domains.config_dir', tdir), patch.dict(os.environ, KITTY_CONFIG_DIRECTORY=tdir):

            def write(name, text):
                with open(os.path.join(tdir, name), 'w') as f:
                    f.write(text)
                return f.name

            conf = write('domains.conf', f'color_scheme {write("t.conf", "background #010203")}\n')
            self.ae(domains.colors_for('local:x'), {})
            wait()
            self.ae(applied.pop()['dark']['background'], 0x010203)
            # as when reloading the config
            write('t.conf', 'background #040506')
            domains.on_config_reload()
            wait()
            self.ae(applied.pop()['light']['background'], 0x040506)
            os.remove(conf)
            domains.on_config_reload()
            self.ae((applied.pop(), pids), ({}, []))
            write('domains.conf', 'color_scheme /does/not/exist.conf\n')
            with patch('kitty.domains.log_error'):
                domains.on_config_reload()
                wait()
            self.ae((applied, len(problems)), ([], 1))
            # more output than fits in a pipe, which is only read after the kitten exits
            fake = write('kitten', '#!/bin/sh\nprintf "%2000000s" ""\nprintf \'{"dark": {"background": 7}}\'\n')
            os.chmod(fake, 0o700)
            with patch('kitty.domains.kitten_exe', return_value=fake):
                domains.on_config_reload()
                wait()
            self.ae(applied.pop()['dark']['background'], 7)
            # settings for programs are read once, then cached until the config is reloaded
            got = []
            write('domains.conf', 'cwd /a\n')
            domains.with_program_settings('ssh://h', got.append)
            domains.with_program_settings('ssh://h', got.append)
            self.ae(got, [])
            wait()
            domains.with_program_settings('ssh://h', got.append)
            self.ae(got, [{'cwd': '/a'}] * 3)
            del got[:]
            write('domains.conf', 'cwd /b\n')
            domains.color_schemes.clear()
            domains.on_config_reload()
            domains.with_program_settings('ssh://h', got.append)
            wait()
            self.ae(got, [{'cwd': '/b'}])
            # ssh domains also have settings from ssh.conf
            os.remove(os.path.join(tdir, 'domains.conf'))
            write('ssh.conf', 'cwd /c\n')
            del got[:]
            domains.on_config_reload()
            domains.with_program_settings('ssh://h', got.append)
            wait()
            self.ae(got, [{'cwd': '/c'}])

    def test_domain_copy_problems(self):
        from unittest.mock import patch

        from kitty.fast_data_types import set_boss

        shown = []
        set_boss(SimpleNamespace(notification_manager=SimpleNamespace(send_domain_problem_notification=lambda *a: shown.append(a))))
        self.addCleanup(set_boss, None)
        d, connections, results, request, respond = self.fake_domain()
        request('list')
        connection = connections[-1]
        d.on_connection_opened(connection)

        def problems(*messages):
            d.on_message(json.dumps({'event': 'copy-problems', 'result': {'messages': messages}}).encode())

        with patch('kitty.domains.log_error'):
            problems('a\x1b]b', 'x' * 1000, *'cdefg')
            problems('again')
        self.ae(len(shown), 1)
        self.ae(shown[0][2].split('\n'), ['a]b', 'x' * 300, 'c', 'd', 'e', 'and 2 more'])
        # the daemon cannot cause them once connected
        connection.has_shown_problems = False
        respond(connection, 'hello')
        problems('spoofed')
        self.ae(len(shown), 1)

    def test_domains_conf(self):
        # must match TestDomainsConf
        from kitty.domains_conf import parse_domains_conf
        from kitty.options.utils import parse_domain_address

        tc = json.loads(read_kitty_resource('domains_conf.json', __name__.rpartition('.')[0]))
        bad_lines = []
        conf = parse_domains_conf(tc['conf'], bad_lines)
        self.ae(dict(conf.aliases), tc['aliases'])
        self.ae([x.number for x in bad_lines], tc['bad_lines'])
        for spec, allowed in tc['allowed'].items():
            self.ae(conf.block_for(parse_domain_address(spec)).allow_remote_control, allowed, spec)

    def test_loading_domains_conf(self):
        from unittest.mock import patch

        from kitty.config import load_config

        with tempfile.TemporaryDirectory() as tdir, patch('kitty.constants.config_dir', tdir):
            for name, text in {'domains.conf': 'include a.conf\nalias bad x\n', 'a.conf': 'alias work local:w\n'}.items():
                with open(os.path.join(tdir, name), 'w') as f:
                    f.write(text)
            bad_lines = []
            opts = load_config(accumulate_bad_lines=bad_lines)
            self.ae(dict(opts.domains_conf.aliases), {'work': 'local:w'})
            self.ae([(x.number, x.file) for x in bad_lines], [(2, os.path.join(tdir, 'domains.conf'))])

    def test_domain_address(self):
        from kitty.domains import address_of_domain, names_of_domain
        from kitty.domains_conf import parse_domains_conf
        from kitty.fast_data_types import get_options
        from kitty.options.utils import parse_domain_address

        # must match TestDomainAddress
        home = os.path.expanduser('~')
        for spec, expected in {
            '': 'local:',
            'local:': 'local:',
            'local:a b': 'local:a b',
            'unix:/a/../b': 'unix:/b',
            'unix://a': 'unix:/a',
            'unix:~/x': f'unix:{home}/x',
            'ssh://h': 'ssh://h',
            'ssh://h/': 'ssh://h',
            'ssh://u@h:022/a%20b': 'ssh://u@h:22/a%20b',
            'ssh://a%40b;fingerprint=x@h/w/': 'ssh://a%40b@h/w',
            'ssh://u:p@h': 'ssh://u%3Ap@h',
            'ssh://u@d@h': 'ssh://u%40d@h',
            'ssh://[::1]:22/x': 'ssh://[::1]:22/x',
            'ssh://h/~é   -J "a b"  ': 'ssh://h/~%C3%A9 -J "a b"',
            'podman://c': 'podman://c',
            'docker://u%3ag@a.b-c_1/a%20b/  --context x ': 'docker://u%3Ag@a.b-c_1/a%20b --context x',
            'distrobox://c/x --root': 'distrobox://c/x --root',
            'toolbox://c/x -v': 'toolbox://c/x -v',
            'k8s://web-0/x -n y': 'k8s://web-0/x -n y',
            'incus://u@s:c/x -q': 'incus://u@s:c/x -q',
            'lxd://c': 'lxd://c',
            'exec:a%20b  sudo x "a b" ': 'exec:a%20b sudo x "a b"',
            'exec: x': 'exec: x',
        }.items():
            self.ae(parse_domain_address(spec), expected)
        bad_ssh = (
            'ssh:h', 'ssh://', 'ssh:///x', 'ssh://@h', 'ssh://u@', 'ssh://-h', 'ssh://h:', 'ssh://h:0', 'ssh://h:65536', 'ssh://h:x', 'ssh://::1',
            'ssh://[::1', 'ssh://[::1]x', 'ssh://h/%zz', 'ssh://h/%0a', 'ssh://h/%ff', 'ssh://h -J "a',
        )  # fmt: skip
        bad_containers = (
            'podman:c', 'podman://', 'podman://-c', 'podman://c:1', 'podman://@c', 'podman://c d\x01', 'docker://a@b@', 'distrobox://u@c',
            'toolbox://u@c', 'k8s://u@p', 'incus://-u@c',
            'incus://a:b:c', 'lxd://s:', 'podman://s:c', 'docker://c "a',
            'exec:', 'exec:x', 'exec:x ""', 'exec:x "a', 'exec:%zz x', 'exec:%0a x',
        )  # fmt: skip
        for spec in ('local', 'x:y', 'unix:', 'unix:rel', 'unix:/a\0b', 'unix:/\ud800', 'local:a\nb', 'unix:@', 'tcp://h:1', *bad_ssh, *bad_containers):
            self.assertRaises(ValueError, parse_domain_address, spec)
        self.set_options()
        get_options().domains_conf = parse_domains_conf(('alias work local:w',))
        self.ae(address_of_domain('work'), 'local:w')
        self.ae(address_of_domain('local:x'), 'local:x')
        self.ae(names_of_domain('local:w'), ('work',))
        self.ae(names_of_domain(''), ())
        self.assertRaises(ValueError, address_of_domain, 'unknown')
