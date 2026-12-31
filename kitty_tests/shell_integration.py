#!/usr/bin/env python
# License: GPLv3 Copyright: 2022, Kovid Goyal <kovid at kovidgoyal.net>


import errno
import os
import re
import shlex
import shutil
import subprocess
import tempfile
import unittest
from contextlib import contextmanager
from functools import lru_cache, partial

from kitty.bash import decode_ansi_c_quoted_string, parse_bash_env
from kitty.constants import is_macos, kitten_exe, kitty_base_dir, shell_integration_dir, terminfo_dir
from kitty.fast_data_types import CURSOR_BEAM, CURSOR_BLOCK, CURSOR_UNDERLINE
from kitty.shell_integration import bash_sys_startup_files_from_binary_data, serialize_env, setup_bash_env, setup_fish_env, setup_zsh_env

from .base import BaseTest


@lru_cache
def bash_ok():
    v = shutil.which('bash')
    if not v:
        return False
    o = subprocess.check_output([v, '-c', 'echo "${BASH_VERSINFO[0]}\n${BASH_VERSINFO[4]}"']).decode('utf-8').splitlines()
    if not o:
        return False
    major_ver, relstatus = o[0], o[-1]
    return int(major_ver) >= 5 and relstatus == 'release'


def run_interactive_bash(command: str, env: dict[str, str], cwd: str | None = None, timeout: float | None = None) -> 'subprocess.CompletedProcess[bytes]':
    """Run an interactive bash without letting it touch our controlling terminal.

    An interactive bash whose stderr is not a terminal falls back to opening
    /dev/tty to do job control on. That is the terminal the test suite is
    itself running in, and bash makes its own process group the foreground one
    on it for as long as it runs. When tests run in parallel, a second bash
    started in that window sees that it is not in the foreground process group
    and does kill(0, SIGTTIN), which stops the entire test run. Giving bash its
    own session leaves it with no controlling terminal, so it cannot interfere.
    """
    return subprocess.run(['bash', '--noprofile', '--norc', '-ic', command], cwd=cwd, env=env, capture_output=True, start_new_session=True, timeout=timeout)


def extract_block(content: str, opening: str, closing: str) -> str | None:
    """Extract the block starting at the line opening and ending at closing with the same indentation."""
    lines = content.split('\n')
    start_idx = None
    indent_len = None
    for i, line in enumerate(lines):
        stripped = line.lstrip()
        if stripped == opening:
            start_idx = i
            indent_len = len(line) - len(stripped)
            break
    if start_idx is None:
        return None
    for i in range(start_idx + 1, len(lines)):
        line = lines[i]
        stripped = line.strip()
        if stripped == closing and (len(line) - len(line.lstrip())) == indent_len:
            return '\n'.join(lines[start_idx : i + 1])
    return None


def extract_sudo_function(
    content: str, opening='sudo() {', closing='}', witht='command sudo TERMINFO="$TERMINFO" "$@";', without='command sudo "$@";'
) -> str | None:
    """Extract the sudo() function from bash/zsh shell integration content using indentation."""
    func = extract_block(content, opening, closing)
    if func is None:
        return None
    func = func.replace(witht, 'echo "with_terminfo";')
    return func.replace(without, 'echo "no_terminfo";')


def basic_shell_env(home_dir):
    ans = {
        'PATH': os.environ.get('PATH', '/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin'),
        'HOME': home_dir,
        'TERM': 'xterm-kitty',
        'TERMINFO': terminfo_dir,
        'KITTY_SHELL_INTEGRATION': 'enabled',
        'KITTY_INSTALLATION_DIR': kitty_base_dir,
        'BASH_SILENCE_DEPRECATION_WARNING': '1',
        'PYTHONDONTWRITEBYTECODE': '1',
        'WEZTERM_SHELL_SKIP_ALL': '1',  # dont fail if WezTerm's system wide, default on (why?) shell integration is installed
    }
    for x in ('USER', 'LANG'):
        if os.environ.get(x):
            ans[x] = os.environ[x]
    return ans


def safe_env_for_running_shell(argv, home_dir, rc='', shell='zsh', with_kitten=False):
    ans = basic_shell_env(home_dir)
    if shell == 'zsh':
        argv.insert(1, '--noglobalrcs')
        with open(os.path.join(home_dir, '.zshrc'), 'w') as f:
            print(rc + '\nZLE_RPROMPT_INDENT=0', file=f)
        setup_zsh_env(ans, argv)
    elif shell == 'fish':
        conf_dir = os.path.join(home_dir, '.config', 'fish')
        os.makedirs(conf_dir, exist_ok=True)
        # Avoid generating unneeded completion scripts
        os.makedirs(os.path.join(home_dir, '.local', 'share', 'fish', 'generated_completions'), exist_ok=True)
        with open(os.path.join(conf_dir, 'config.fish'), 'w') as f:
            print(rc + '\n', file=f)
        setup_fish_env(ans, argv)
    elif shell == 'bash':
        bashrc = os.path.join(home_dir, '.bashrc')
        if with_kitten:
            ans['KITTY_RUNNING_BASH_INTEGRATION_TEST'] = bashrc
        else:
            setup_bash_env(ans, argv)
            ans['KITTY_BASH_INJECT'] += ' posix'
            ans['KITTY_BASH_POSIX_ENV'] = bashrc
        with open(bashrc, 'w') as f:
            # ensure LINES and COLUMNS are kept up to date
            print('shopt -s checkwinsize', file=f)
            if rc:
                print(rc, file=f)
    return ans


class ShellIntegration(BaseTest):
    with_kitten = False

    @contextmanager
    def run_shell(self, shell='zsh', rc='', cmd='', setup_env=None, extra_env=None):
        home_dir = self.home_dir = os.path.realpath(tempfile.mkdtemp())
        needs_da1 = os.path.basename(shell) == 'fish'
        cmd = cmd or shell
        cmd = shlex.split(cmd.format(**locals()))
        env = (setup_env or safe_env_for_running_shell)(cmd, home_dir, rc=rc, shell=shell, with_kitten=self.with_kitten)
        env['KITTY_RUNNING_SHELL_INTEGRATION_TEST'] = '1'
        if extra_env:
            env.update(extra_env)
        try:
            if self.with_kitten:
                cmd = [kitten_exe(), 'run-shell', '--shell', shlex.join(cmd)]
            pty = self.create_pty(cmd, cwd=home_dir, env=env, cols=180, needs_da1=needs_da1)
            i = 10
            while i > 0 and not pty.screen_contents().strip():
                pty.process_input_from_child()
                i -= 1
            yield pty
        finally:
            while os.path.exists(home_dir):
                try:
                    shutil.rmtree(home_dir)
                except OSError as e:
                    # As of fish 4 fish runs a background daemon generating
                    # completions.
                    if e.errno == errno.ENOTEMPTY:
                        continue
                    raise

    @unittest.skipUnless(shutil.which('zsh'), 'zsh not installed')
    def test_zsh_sudo_parser(self):
        if self.with_kitten:
            return
        src = os.path.join(shell_integration_dir, 'zsh', 'kitty-integration')
        with open(src) as f:
            func = extract_sudo_function(f.read())
        self.assertIsNotNone(func)
        self.sudo_parser_tests(['zsh', '--no-rcs', '-c'], func)

    @unittest.skipUnless(bash_ok(), 'bash not installed, too old, or debug build')
    def test_bash_sys_startup_files_scan(self):
        def t(data, expected):
            self.ae(bash_sys_startup_files_from_binary_data(data), expected, repr(data))

        t(b'\x00/etc/bash.bash_logout\x00/etc/bash.bashrc\x00~/.bashrc\x00/etc/profile\x00~/.bash_profile\x00', ('/etc/profile', '/etc/bash.bashrc'))
        t(b'xx\x01/usr/share/defaults/etc/profile\x00/usr/share/defaults/etc/bashrc\x00', ('/usr/share/defaults/etc/profile', '/usr/share/defaults/etc/bashrc'))
        t(b'\x00/etc/profile\x00/etc/skel/.bashrc\x00', ('/etc/profile', ''))
        t(b'\x00/etc/bash/bashrc\x00use /etc/profile\x00/etc/profile.d\x00', None)
        t(b'', None)

    def test_bash_env_parser(self):
        if self.with_kitten:
            return
        # Exported variables without a value must not stop parsing
        env_text = 'declare -x A="1"\ndeclare -x OLDPWD\ndeclare -x PATH="/bin"\ndeclare -x Z=$\'a\\nb\'\n'
        for bash_version in ('5.2.21', '5.1.16'):
            env = parse_bash_env(env_text, bash_version)
            self.ae(env.get('PATH'), '/bin', bash_version)
            self.assertNotIn('OLDPWD', env)
        self.ae(parse_bash_env(env_text, '5.2.21'), {'A': '1', 'PATH': '/bin', 'Z': 'a\nb'})
        # Lines that are not variable definitions must never be parsed as one
        self.ae(parse_bash_env('declare -x A="1"\nPATH=/evil\ndeclare -x B="2"\n', '5.2.21'), {'A': '1', 'B': '2'})

    def test_bash_sudo_parser(self):
        if self.with_kitten:
            return
        src = os.path.join(shell_integration_dir, 'bash', 'kitty.bash')
        with open(src) as f:
            func = extract_sudo_function(f.read())
        self.assertIsNotNone(func)
        self.sudo_parser_tests(['bash', '--noprofile', '--norc', '-c'], func)

    @unittest.skipUnless(bash_ok(), 'bash not installed, too old, or debug build')
    def test_bash_disabled_command_hook(self):
        if self.with_kitten:
            return
        integration_script = os.path.join(shell_integration_dir, 'bash', 'kitty.bash')
        command = 'PS0=original; source "$KITTY_BASH_INTEGRATION"; _ksi_prompt_command; printf %s "$PS0"'
        common_options = 'enabled no-cursor no-cwd no-complete no-sudo'
        for options, has_command_hook in (
            ('no-title no-prompt-mark', False),
            ('no-prompt-mark', True),
            ('no-title', True),
        ):
            with self.subTest(options=options), tempfile.TemporaryDirectory() as home_dir:
                env = basic_shell_env(home_dir)
                env['KITTY_BASH_INTEGRATION'] = integration_script
                env['KITTY_SHELL_INTEGRATION'] = f'{common_options} {options}'
                cp = run_interactive_bash(command, env)
                self.assertEqual(cp.returncode, 0, cp.stderr.decode())
                self.assertEqual(cp.stdout.decode() != 'original', has_command_hook)

    @unittest.skipUnless(bash_ok(), 'bash not installed, too old, or debug build')
    def test_bash_ssh_hostname_fallback(self):
        if self.with_kitten:
            return
        integration_script = os.path.join(shell_integration_dir, 'bash', 'kitty.bash')
        command = 'PS1="prompt> "; source "$KITTY_BASH_INTEGRATION"; _ksi_prompt_command; printf %s "${PS1@P}"'
        with tempfile.TemporaryDirectory() as home_dir:
            home_dir = os.path.realpath(home_dir)
            who = os.path.join(home_dir, 'who')
            with open(who, 'w') as f:
                f.write("#!/bin/sh\nprintf '%s\\n' 'user pts/0 (192.0.2.1)'\n")
            os.chmod(who, 0o755)
            env = basic_shell_env(home_dir)
            env['KITTY_BASH_INTEGRATION'] = integration_script
            env['PATH'] = os.pathsep.join((home_dir, env['PATH']))
            cp = run_interactive_bash(command, env, cwd=home_dir)
            self.assertEqual(cp.returncode, 0, cp.stderr.decode())
            self.assertIn(': ~\x07', cp.stdout.decode())

    @unittest.skipUnless(bash_ok(), 'bash not installed, too old, or debug build')
    def test_bash_clone_path_dedup(self):
        if self.with_kitten:
            return
        command = 'source "$KITTY_BASH_INTEGRATION"; printf %s "$PATH"'
        with tempfile.TemporaryDirectory() as home_dir:
            env = basic_shell_env(home_dir)
            env['KITTY_BASH_INTEGRATION'] = os.path.join(shell_integration_dir, 'bash', 'kitty.bash')
            env['KITTY_SHELL_INTEGRATION'] = 'enabled no-cursor no-title no-cwd no-complete no-sudo'
            # A PATH entry containing a space used to make the duplicate removal loop forever
            spaced = os.path.join(home_dir, 'my tools', 'bin')
            base = os.pathsep.join(dict.fromkeys(x for x in env['PATH'].split(os.pathsep) if x))
            env['KITTY_IS_CLONE_LAUNCH'] = serialize_env('bash', {'PATH': os.pathsep.join((spaced, base, spaced, base))})
            cp = run_interactive_bash(command, env, timeout=3)
        self.assertEqual(cp.returncode, 0, cp.stderr.decode())
        self.assertEqual(cp.stdout.decode(), os.pathsep.join((spaced, base)))

    @unittest.skipUnless(bash_ok(), 'bash not installed, too old, or debug build')
    def test_bash_secondary_prompt_mark(self):
        if self.with_kitten:
            return
        # (PS1, whether the last line should be marked as a secondary prompt)
        cases = (
            ('a\\nb\\$ ', True),
            ('a\nb ', True),
            ('\\u\\n(venv) $(echo br)${x:+[$x]}\\$ ', True),
            ('w\\n`echo d`> ', True),
            ("a\\n$(printf %s ')')> ", True),
            ("$(printf x)\\n$(printf %s '(')> ", True),
            ("\\u\\n(Bob's venv)> ", True),
            ('$(printf x)\\n(Bob\'s "venv)> ', True),
            ('\\D{%H}\\n\\D{%M}> ', True),
            ('a\\\\\\nb> ', True),
            (r'a\nb\nC:\\notes> ', True),
            ('a\n' r'C:\\notes\\new> ', True),
            ('${x:+\\n}> ', False),
            (r'${x:+a\nb\\n}> ', False),
            ('${x:+\\n"{"}> ', False),
            ('$(printf %s "a\\n")> ', False),
            ('$(printf %s "a\\n(")> ', False),
            ('$(printf a\\nprintf %s "(")> ', False),
            ("$(printf a\nprintf %s '(')> ", False),
            ("$(printf %s 'a\\n(')'text'> ", False),
            ("$(printf '\\n(')> ", False),
            ("$(printf '%s\\n(\\' x)> ", False),
            ('\\D{%H\\n%M}> ', False),
            ('$(printf %s x\\n\\051> ', False),
            ('\\u \\\n\\w> ', False),
            ('a\\\\nb> ', False),
            ('`echo "a\\n"`> ', False),
            ("`printf a\\nprintf b`$(printf %s '`')> ", False),
            ('$(echo a\\necho b)> ', False),
            ('$(case $x in 1) echo "z\\n";; esac)> ', False),
        )
        # Run all cases in a single bash process for speed, printing the prompt
        # rendered without and with the integration's changes for each one.
        command = (
            'x=1; source "$KITTY_BASH_INTEGRATION"; for p in '
            + ' '.join(shlex.quote(p) for p, _ in cases)
            + ('; do PS1=$p; printf "%s\\0" "${PS1@P}"; _ksi_prompt_command; printf "%s\\0" "${PS1@P}"; done')
        )
        with tempfile.TemporaryDirectory() as home_dir:
            env = basic_shell_env(home_dir)
            env['KITTY_BASH_INTEGRATION'] = os.path.join(shell_integration_dir, 'bash', 'kitty.bash')
            env['KITTY_SHELL_INTEGRATION'] = 'enabled no-cursor no-title no-cwd no-complete no-sudo'
            cp = run_interactive_bash(command, env)
        self.assertEqual(cp.returncode, 0, cp.stderr.decode())
        self.assertNotIn(b'not found', cp.stderr, cp.stderr.decode())
        outputs = cp.stdout.decode().split('\0')[:-1]
        self.assertEqual(len(outputs), 2 * len(cases))
        secondary = '\x1b]133;A;k=s\x07'
        for (ps1, has_secondary), original, modified in zip(cases, outputs[::2], outputs[1::2]):
            self.assertEqual(secondary in modified, has_secondary, repr(ps1))
            self.assertNotIn(secondary, modified.rpartition('\n')[0], repr(ps1))
            stripped = re.sub('\x1b\\]133;[^\x07]*\x07', '', modified.replace('\x01', '').replace('\x02', ''))
            # the integration replaces a literal newline with \n which bash renders as \r\n
            self.assertEqual(stripped.replace('\r\n', '\n'), original.replace('\r\n', '\n'), repr(ps1))

    @unittest.skipUnless(bash_ok(), 'bash not installed, too old, or debug build')
    def test_bash_strict_shell_options(self):
        # errexit and nounset must not break the integration or exit the shell
        for opts in ('-e', '-u', '-eu'):
            for ps1 in ('prompt> ', 'line1\\nprompt> '):
                with (
                    self.subTest(opts=opts, ps1=ps1),
                    self.run_shell(shell='bash', rc=f'set {opts}\nPS1="{ps1}"') as pty,
                ):
                    pty.wait_till(lambda: pty.screen_contents().count('prompt> ') == 1 and pty.screen.cursor.shape == CURSOR_BEAM)
                    pty.send_cmd_to_child('echo "test-$-"')
                    pty.wait_till(lambda: pty.screen_contents().count('prompt> ') == 2)
                    output = pty.last_cmd_output()
                    self.assertTrue(output.startswith('test-'), output)
                    self.assertTrue(set(opts[1:]).issubset(output[5:]), output)
                    # a change of the prompt must be noticed
                    pty.send_cmd_to_child("PS1='a\\nnew> '")
                    pty.wait_till(lambda: 'new> ' in pty.screen_contents().splitlines()[-1])
                    pty.send_cmd_to_child('echo again')
                    pty.wait_till(lambda: pty.screen_contents().count('new> ') == 3)
                    self.assert_command(pty, 'echo again')

    @unittest.skipUnless(bash_ok(), 'bash not installed, too old, or debug build')
    def test_bash_strict_startup_files(self):
        for name, rc in {
            'last command fails': 'PS1="prompt> "\nset -e\n[ -f /nonexistent ] && y=1',
            'PS2 is unset': 'PS1="prompt> "\nset -u\nunset PS2',
        }.items():
            with self.subTest(name), self.run_shell(shell='bash', rc=rc) as pty:
                pty.wait_till(lambda: pty.screen_contents().count('prompt> ') == 1 and pty.screen.cursor.shape == CURSOR_BEAM)
                self.assertNotIn('unbound', pty.screen_contents())
                pty.send_cmd_to_child('echo works')
                pty.wait_till(lambda: pty.screen_contents().count('prompt> ') == 2)
                self.assert_command(pty, 'echo works')
                self.assertNotIn('unbound', pty.screen_contents())

    @unittest.skipUnless(bash_ok(), 'bash not installed, too old, or debug build')
    def test_bash_manual_integration_strict_shell(self):
        if self.with_kitten:
            return
        command = 'set -eu; source "$KITTY_BASH_INTEGRATION"; _ksi_prompt_command; COMP_WORDS=(kitten x); COMP_CWORD=1; _ksi_completions; printf done'
        with tempfile.TemporaryDirectory() as home_dir:
            kitten = os.path.join(home_dir, 'kitten')
            with open(kitten, 'w') as f:
                f.write('#!/bin/sh\nexit 1\n')
            os.chmod(kitten, 0o755)
            # a directory name that tries to end the escape code and set the title
            cwd = os.path.join(home_dir, 'a\a\x1b]2;injected')
            os.mkdir(cwd)
            env = basic_shell_env(home_dir)
            env['PATH'] = os.pathsep.join((home_dir, env['PATH']))
            env['KITTY_BASH_INTEGRATION'] = os.path.join(shell_integration_dir, 'bash', 'kitty.bash')
            env['KITTY_SHELL_INTEGRATION'] = 'enabled no-title no-prompt-mark no-sudo'
            cp = run_interactive_bash(command, env, cwd=cwd, timeout=10)
        self.assertEqual(cp.returncode, 0, cp.stderr.decode())
        self.assertNotIn('unbound', cp.stderr.decode())
        # an empty report replaces the one for the previous directory
        self.assertEqual(cp.stdout.decode().replace('\x1b[5 q', ''), '\x1b]7;\x07done')

    @unittest.skipUnless(shutil.which('fish'), 'fish not installed')
    def test_fish_sudo_parser(self):
        if self.with_kitten:
            return
        src = os.path.join(shell_integration_dir, 'fish', 'vendor_conf.d', 'kitty-shell-integration.fish')
        with open(src) as f:
            func = extract_sudo_function(f.read(), opening='function sudo', closing='end', witht='sudo TERMINFO="$TERMINFO" $argv', without='sudo $argv')
        self.assertIsNotNone(func)
        self.sudo_parser_tests(['fish', '--no-config', '-c'], func)

    @unittest.skipUnless(shutil.which('fish'), 'fish not installed')
    def test_fish_xdg_data_dirs(self):
        if self.with_kitten:
            return
        # Removing the kitty directory from XDG_DATA_DIRS must not change whether it is a path variable
        src = os.path.join(shell_integration_dir, 'fish', 'vendor_conf.d', 'kitty-shell-integration.fish')
        script = """
function check
    set -gx KITTY_FISH_XDG_DATA_DIR /kitty
    set -l before (count $XDG_DATA_DIRS)
    source $argv[1]
    set -q KITTY_FISH_XDG_DATA_DIR; and echo leaked
    echo $before (count $XDG_DATA_DIRS) (sh -c 'echo "${XDG_DATA_DIRS-unset}"')
end
check $argv[1]
set -gx --path XDG_DATA_DIRS "/kitty:/a b:/c"; check $argv[1]
set -gx --unpath XDG_DATA_DIRS "/kitty:/a b:/c"; check $argv[1]
set -gx --path XDG_DATA_DIRS "/a b:/c"; check $argv[1]
set -gx --unpath XDG_DATA_DIRS "/a b:/c"; check $argv[1]
set -gx XDG_DATA_DIRS /kitty; check $argv[1]
"""
        env = basic_shell_env(os.path.expanduser('~')) | {'XDG_DATA_DIRS': '/kitty:/a b:/c'}
        cp = subprocess.run(['fish', '--no-config', '-c', script, src], env=env, capture_output=True, text=True)
        self.ae(cp.stderr, '')
        inherited, *lines = cp.stdout.splitlines()
        # inherited variables are path variables only in fish >= 4.10
        self.assertIn(inherited, ('3 2 /a b:/c', '1 1 /a b:/c'))
        self.ae(lines, ['3 2 /a b:/c', '1 1 /a b:/c', '2 2 /a b:/c', '1 1 /a b:/c', '1 0 unset'])

    def test_run0_wrapper(self):
        if self.with_kitten:
            return
        shells = (
            # shell, integration file, wrapper guard, set PATH, define a user run0 function
            ('bash', ('bash', 'kitty.bash'), 'if builtin type -P run0 >/dev/null 2>&1; then', 'fi', 'PATH="{}"', ''),
            ('zsh', ('zsh', 'kitty-integration'), 'if (( $+commands[run0] && ! $+functions[run0] )); then', 'fi', 'PATH="{}"', 'run0() { echo user; }'),
            (
                'fish',
                ('fish', 'vendor_conf.d', 'kitty-shell-integration.fish'),
                'if test "file" = (type -t run0 2> /dev/null || echo "x")',
                'end',
                'set -gx PATH "{}"',
                'function run0; echo user; end',
            ),
        )
        with tempfile.TemporaryDirectory() as bin_dir:
            with open(os.path.join(bin_dir, 'run0'), 'w') as f:
                f.write('#!/bin/sh\necho "$*"\n')
            os.chmod(os.path.join(bin_dir, 'run0'), 0o755)
            for shell, path, opening, closing, set_path, user_func in shells:
                exe = shutil.which(shell)
                if not exe:
                    continue
                with self.subTest(shell=shell), open(os.path.join(shell_integration_dir, *path)) as f:
                    block = extract_block(f.read(), opening, closing)
                    self.assertIsNotNone(block)
                    # The wrapper must not be defined when run0 is not installed
                    script = [set_path.format('/nonexistent'), block, set_path.format(bin_dir), 'run0 -u root ls', block, 'run0 -u root ls', 'run0']
                    expected = ['-u root ls', '--setenv=TERMINFO -u root ls', '--setenv=TERMINFO']
                    if user_func:
                        # The wrapper must not clobber a user defined run0 function
                        script += [user_func, block, 'run0 -u root ls']
                        expected.append('user')
                    cp = subprocess.run([exe, '-c', '\n'.join(script)], capture_output=True, env={'HOME': bin_dir, 'TERMINFO': 'x'})
                    self.assertEqual(cp.returncode, 0, f'{shell} failed with stderr: {cp.stderr.decode()}')
                    self.assertEqual(expected, cp.stdout.decode().splitlines())

    def sudo_parser_tests(self, shell: list[str], func: str) -> None:
        test_cases = [
            (['ls'], 'with_terminfo', 'simple command'),
            (['-e', 'file.txt'], 'no_terminfo', '-e flag'),
            (['--edit', 'file.txt'], 'no_terminfo', '--edit flag'),
            (['-v'], 'no_terminfo', '-v validate flag'),
            (['--validate'], 'no_terminfo', '--validate flag'),
            (['-nv'], 'no_terminfo', '-nv grouped flags'),
            (['-ne', 'file.txt'], 'no_terminfo', '-ne grouped flags'),
            (['-u', 'root', 'ls'], 'with_terminfo', '-u takes argument'),
            (['-u', 'root', '-v'], 'no_terminfo', '-u arg then -v'),
            (['--', '-v'], 'with_terminfo', '-- ends option processing'),
            (['TERM=xterm-kitty', 'ls'], 'with_terminfo', 'env var before command'),
            (['TERM=xterm-kitty', '-v', 'ls'], 'no_terminfo', 'env var before -v'),
            (['-g', 'wheel', '-v'], 'no_terminfo', '-g takes argument'),
            (['-D', '/tmp', '-e'], 'no_terminfo', '-D takes argument'),
            (['-R', '/chroot', '-e'], 'no_terminfo', '-R takes argument'),
            (['-h', 'localhost', '-v'], 'no_terminfo', '-h takes argument'),
            (['-uroot', '-v', 'ls'], 'with_terminfo', '-u with embedded argument'),
            (['--user', '-v', 'ls'], 'with_terminfo', '--user takes argument'),
            (['--user=root', '-v', 'ls'], 'no_terminfo', '--user=root self-contained'),
        ]
        for cmd, expected, _ in test_cases:
            func += f'\n\nsudo {" ".join(cmd)}'
        cp = subprocess.run(shell + [func], capture_output=True)
        self.assertEqual(cp.returncode, 0, f'{shell[0]} failed with stderr: {cp.stderr.decode()}')
        for i, line in enumerate(cp.stdout.decode().splitlines()):
            line = line.strip()
            cmd, expected, desc = test_cases[i]
            self.assertEqual(expected, line, str(cmd))

    @unittest.skipUnless(shutil.which('zsh'), 'zsh not installed')
    def test_zsh_integration(self):
        ps1, rps1 = 'left>', '<right'
        with self.run_shell(
            rc=f'''
PS1="{ps1}"
RPS1="{rps1}"
'''
        ) as pty:
            q = ps1 + ' ' * (pty.screen.columns - len(ps1) - len(rps1)) + rps1
            try:
                pty.wait_till(lambda: pty.screen.cursor.shape == CURSOR_BEAM)
            except TimeoutError as e:
                raise AssertionError(f'Cursor was not changed to beam. Screen contents: {repr(pty.screen_contents())}') from e
            pty.wait_till(lambda: pty.screen_contents() == q)
            self.ae(pty.callbacks.titlebuf[-1], '~')
            pty.callbacks.clear()
            pty.send_cmd_to_child('mkdir test && ls -a')
            self.assert_command(pty)
            pty.wait_till(lambda: pty.screen_contents().count(rps1) == 2)
            self.ae(pty.callbacks.titlebuf[-2:], ['mkdir test && ls -a', '~'])
            q = '\n'.join(str(pty.screen.line(i)) for i in range(1, pty.screen.cursor.y))
            self.ae(pty.last_cmd_output(), q)
            # shrink the screen
            pty.write_to_child(r'echo $COLUMNS')
            pty.set_window_size(rows=20, columns=40)
            q = ps1 + 'echo $COLUMNS' + ' ' * (40 - len(ps1) - len(rps1) - len('echo $COLUMNS')) + rps1
            pty.process_input_from_child()

            def redrawn():
                q = pty.screen_contents()
                return '$COLUMNS' in q and q.count(rps1) == 2 and q.count(ps1) == 2

            pty.wait_till(redrawn)
            self.ae(q, str(pty.screen.line(pty.screen.cursor.y)))
            pty.write_to_child('\r')
            self.assert_command(pty, 'echo $COLUMNS')
            pty.wait_till(lambda: pty.screen_contents().count(rps1) == 3)
            self.ae('40', str(pty.screen.line(pty.screen.cursor.y - 1)))
            self.ae(q, str(pty.screen.line(pty.screen.cursor.y - 2)))
            pty.send_cmd_to_child('clear')
            self.assert_command(pty)
            q = ps1 + ' ' * (pty.screen.columns - len(ps1) - len(rps1)) + rps1
            pty.wait_till(lambda: pty.screen_contents() == q)
            pty.wait_till(lambda: pty.screen.cursor.shape == CURSOR_BEAM)
            pty.send_cmd_to_child('cat')
            pty.wait_till(lambda: pty.screen.cursor.shape == 0)
            pty.write_to_child('\x04')
            pty.wait_till(lambda: pty.screen.cursor.shape == CURSOR_BEAM)
            self.assert_command(pty)
            # Check escaping of inputs
            pty.send_cmd_to_child('-f-this-command-must-not-exist')
            self.assert_command(pty, exit_status=127)
        with self.run_shell(rc=f'''PS1="{ps1}"''') as pty:
            pty.callbacks.clear()
            pty.send_cmd_to_child('printf "%s\x16\a%s" "a" "b"')
            pty.wait_till(lambda: 'ab' in pty.screen_contents())
            self.assertTrue(pty.screen.last_reported_cwd.decode().endswith(self.home_dir))
            self.assertIn('%s^G%s', pty.screen_contents())
            q = os.path.join(self.home_dir, r'cwd-back\aslash-\x41')
            os.mkdir(q)
            pty.send_cmd_to_child(f"cd '{q}'")
            pty.wait_till(lambda: pty.screen.last_reported_cwd.decode().endswith(q))
            self.assert_command(pty)
            q = os.path.join(self.home_dir, 'testing-cwd-notification-🐱')
            os.mkdir(q)
            pty.send_cmd_to_child(f'cd {q}')
            pty.wait_till(lambda: pty.screen.last_reported_cwd.decode().endswith(q))
            if not is_macos:  # Fails on older macOS like the one used to build kitty binary because of unicode encoding issues
                self.assert_command(pty)
        with self.run_shell(rc=f'''PS1="{ps1}"\nexport ES="a\n b c\nd"''') as pty:
            pty.callbacks.clear()
            pty.send_cmd_to_child('clone-in-kitty')
            pty.wait_till(lambda: len(pty.callbacks.clone_cmds) == 1)
            self.assert_command(pty)
            env = pty.callbacks.clone_cmds[0].env
            self.ae(env.get('ES'), 'a\n b c\nd')
        with self.run_shell(rc='PS1=XXX', extra_env={'KITTY_SI_RUN_COMMAND_AT_STARTUP': 'echo pre-start'}) as pty:
            pty.wait_till(lambda: 'XXX' in pty.screen_contents())
            self.assertIn('pre-start', pty.screen_contents())
            self.assertTrue(pty.screen_contents().startswith('pre-start'))
        # Interrupting the startup command must not leave integration half
        # initialized. The marker is printed by the child itself so that we
        # know it is the foreground job when we send SIGINT.
        with self.run_shell(rc='PS1=XXX', extra_env={'KITTY_SI_RUN_COMMAND_AT_STARTUP': "sh -c 'echo pre-start; exec sleep 100'"}) as pty:
            pty.wait_till(lambda: 'pre-start' in pty.screen_contents())
            pty.write_to_child('\x03')
            pty.wait_till(lambda: 'XXX' in pty.screen_contents())
            pty.send_cmd_to_child('echo ok1')
            pty.wait_till(lambda: '\nok1\n' in pty.screen_contents())
            pty.send_cmd_to_child('echo ok2')
            pty.wait_till(lambda: '\nok2\n' in pty.screen_contents())
            self.assertNotIn('FUNCNEST', pty.screen_contents())

    @unittest.skipUnless(shutil.which('fish'), 'fish not installed')
    def test_fish_integration(self):
        fish_prompt, right_prompt = 'left>', '<right'
        completions_dir = os.path.join(kitty_base_dir, 'shell-integration', 'fish', 'vendor_completions.d')
        with self.run_shell(
            shell='fish',
            extra_env={'KITTY_SI_RUN_COMMAND_AT_STARTUP': 'echo XXX'},
            rc=f'''
set -g fish_greeting
function fish_prompt; echo -n "{fish_prompt}"; end
function fish_right_prompt; echo -n "{right_prompt}"; end
function _test_comp_path; contains "{completions_dir}" $fish_complete_path; and echo ok; end
function _set_key; set -g fish_key_bindings fish_$argv[1]_key_bindings; end
function _set_status_prompt; function fish_prompt; echo -n "$pipestatus $status {fish_prompt}"; end; end
''',
        ) as pty:
            q = 'XXX\n' + fish_prompt + ' ' * (pty.screen.columns - len(fish_prompt) - len(right_prompt)) + right_prompt
            pty.wait_till(lambda: pty.screen_contents().count(right_prompt) == 1)
            self.ae(pty.screen_contents(), q)

            # shell integration dir must not be in XDG_DATA_DIRS
            cmd = f'string match -q -- "*{shell_integration_dir}*" "$XDG_DATA_DIRS" || echo "XDD_OK"'
            pty.send_cmd_to_child(cmd)
            pty.wait_till(lambda: 'XDD_OK' in pty.screen_contents())
            # self.assert_command(pty, cmd)

            # CWD reporting
            self.assertTrue(pty.screen.last_reported_cwd.decode().endswith(self.home_dir))
            q = os.path.join(self.home_dir, 'testing-cwd-notification-🐱')
            os.mkdir(q)
            pty.send_cmd_to_child(f'cd {q}')
            # self.assert_command(pty)
            pty.wait_till(lambda: pty.screen.last_reported_cwd.decode().endswith(q))
            pty.send_cmd_to_child('cd -')
            pty.wait_till(lambda: pty.screen.last_reported_cwd.decode().endswith(self.home_dir))
            q = os.path.join(self.home_dir, r'cwd-back\aslash-\x41')
            os.mkdir(q)
            pty.send_cmd_to_child(f"cd '{q}'")
            pty.wait_till(lambda: pty.screen.last_reported_cwd.decode().endswith(q))
            pty.send_cmd_to_child('cd -')
            pty.wait_till(lambda: pty.screen.last_reported_cwd.decode().endswith(self.home_dir))

            # completion and prompt marking
            pty.wait_till(lambda: 'cd -' not in pty.screen_contents().splitlines()[-1])
            pty.send_cmd_to_child('clear')
            pty.wait_till(lambda: pty.screen_contents().count(right_prompt) == 1)
            pty.send_cmd_to_child('_test_comp_path')
            # self.assert_command(pty)
            pty.wait_till(lambda: pty.screen_contents().count(right_prompt) == 2)
            q = '\n'.join(str(pty.screen.line(i)) for i in range(1, pty.screen.cursor.y))
            self.ae(q, 'ok')
            self.ae(pty.last_cmd_output(), q)

            # resize and redraw (fish_handle_reflow)
            pty.write_to_child(r'echo $COLUMNS')
            pty.set_window_size(rows=20, columns=40)
            q = fish_prompt + 'echo $COLUMNS' + ' ' * (40 - len(fish_prompt) - len(right_prompt) - len('echo $COLUMNS')) + right_prompt
            pty.process_input_from_child()

            def redrawn():
                q = pty.screen_contents()
                return '$COLUMNS' in q and q.count(right_prompt) == 2 and q.count(fish_prompt) == 2

            pty.wait_till(redrawn)
            self.ae(q, str(pty.screen.line(pty.screen.cursor.y)))
            pty.write_to_child('\r')
            pty.wait_till(lambda: pty.screen_contents().count(right_prompt) == 3)
            # self.assert_command(pty, 'echo $COLUMNS')
            self.ae('40', str(pty.screen.line(pty.screen.cursor.y - 1)))
            self.ae(q, str(pty.screen.line(pty.screen.cursor.y - 2)))

            # cursor shapes
            pty.send_cmd_to_child('clear')
            q = fish_prompt + ' ' * (pty.screen.columns - len(fish_prompt) - len(right_prompt)) + right_prompt
            pty.wait_till(lambda: pty.screen_contents() == q)
            pty.wait_till(lambda: pty.screen.cursor.shape == CURSOR_BEAM)
            pty.send_cmd_to_child('echo; cat')
            pty.wait_till(lambda: pty.screen.cursor.shape == 0 and pty.screen.cursor.y > 1)
            pty.write_to_child('\x04')
            pty.wait_till(lambda: pty.screen.cursor.shape == CURSOR_BEAM)
            pty.send_cmd_to_child('_set_key vi')
            pty.wait_till(lambda: pty.screen_contents().count(right_prompt) == 3)
            pty.wait_till(lambda: pty.screen.cursor.shape == CURSOR_BEAM)
            pty.write_to_child('\x1b')
            pty.wait_till(lambda: pty.screen.cursor.shape == CURSOR_BLOCK)
            pty.write_to_child('r')
            pty.wait_till(lambda: pty.screen.cursor.shape == CURSOR_UNDERLINE)
            pty.write_to_child('\x1b')
            pty.wait_till(lambda: pty.screen.cursor.shape == CURSOR_BLOCK)
            pty.write_to_child('i')
            pty.wait_till(lambda: pty.screen.cursor.shape == CURSOR_BEAM)
            pty.send_cmd_to_child('_set_key default')
            # self.assert_command(pty)
            pty.wait_till(lambda: pty.screen_contents().count(right_prompt) == 4)
            pty.wait_till(lambda: pty.screen.cursor.shape == CURSOR_BEAM)

            pty.send_cmd_to_child('exit')

    def assert_command(self, pty, cmd='', exit_status=0):
        cmd = cmd or pty.last_cmd
        pty.wait_till(lambda: pty.callbacks.last_cmd_exit_status == exit_status, timeout_msg=lambda: f'{pty.callbacks.last_cmd_exit_status=} != {exit_status}')
        pty.wait_till(lambda: pty.callbacks.last_cmd_cmdline == cmd, timeout_msg=lambda: f'{pty.callbacks.last_cmd_cmdline=!r} != {cmd!r}')

    @unittest.skipUnless(bash_ok(), 'bash not installed, too old, or debug build')
    def test_bash_integration(self):
        ps1 = 'prompt> '
        with self.run_shell(
            shell='bash',
            rc=f'''
PS1="{ps1}"
''',
        ) as pty:
            try:
                pty.wait_till(lambda: pty.screen.cursor.shape == CURSOR_BEAM)
            except TimeoutError as e:
                raise AssertionError(f'Cursor was not changed to beam. Screen contents: {repr(pty.screen_contents())}') from e
            pty.wait_till(lambda: pty.screen_contents().count(ps1) == 1)
            self.ae(pty.screen_contents(), ps1)
            pty.wait_till(lambda: pty.callbacks.titlebuf[-1:] == ['~'])
            self.ae(pty.callbacks.titlebuf[-1], '~')
            pty.callbacks.clear()
            cmd = 'mkdir test && ls -a'
            pty.send_cmd_to_child(cmd)
            pty.wait_till(lambda: pty.callbacks.titlebuf[-2:] == [cmd, '~'])
            pty.wait_till(lambda: pty.screen_contents().count(ps1) == 2)
            self.assert_command(pty, cmd)
            q = '\n'.join(str(pty.screen.line(i)) for i in range(1, pty.screen.cursor.y))
            self.ae(pty.last_cmd_output(), q)
            # shrink the screen
            pty.write_to_child(r'echo $COLUMNS')
            pty.set_window_size(rows=20, columns=40)
            pty.process_input_from_child()

            def redrawn():
                q = pty.screen_contents()
                return '$COLUMNS' in q and q.count(ps1) == 2

            pty.wait_till(redrawn)
            self.ae(ps1 + 'echo $COLUMNS', str(pty.screen.line(pty.screen.cursor.y)))
            pty.write_to_child('\r')
            pty.wait_till(lambda: pty.screen_contents().count(ps1) == 3)
            self.ae('40', str(pty.screen.line(pty.screen.cursor.y - 1)))
            self.ae(ps1 + 'echo $COLUMNS', str(pty.screen.line(pty.screen.cursor.y - 2)))
            pty.send_cmd_to_child('clear')
            pty.wait_till(lambda: pty.screen_contents() == ps1)
            pty.wait_till(lambda: pty.screen.cursor.shape == CURSOR_BEAM)
            pty.send_cmd_to_child('cat')
            pty.wait_till(lambda: pty.screen.cursor.shape == 0)
            pty.write_to_child('\x04')
            pty.wait_till(lambda: pty.screen.cursor.shape == CURSOR_BEAM)
            pty.write_to_child('\x04')
            pty.send_cmd_to_child('clear')
            pty.wait_till(lambda: pty.callbacks.titlebuf)
        with self.run_shell(shell='bash', rc=f'''PS1="{ps1}"\ndeclare LOCAL_KSI_VAR=1''') as pty:
            pty.callbacks.clear()
            pty.send_cmd_to_child('declare')
            pty.wait_till(lambda: 'LOCAL_KSI_VAR' in pty.screen_contents())
            self.assert_command(pty, 'declare')
        with self.run_shell(shell='bash', rc=f'''PS1="{ps1}"''') as pty:
            pty.callbacks.clear()
            pty.send_cmd_to_child('printf "%s\x16\a%s" "a" "b"')
            pty.wait_till(lambda: pty.screen_contents().count(ps1) == 2)
            self.ae(pty.screen_contents(), f'{ps1}printf "%s^G%s" "a" "b"\nab{ps1}')
            self.assertTrue(pty.screen.last_reported_cwd.decode().endswith(self.home_dir))
            pty.send_cmd_to_child('echo $HISTFILE')
            pty.wait_till(lambda: '.bash_history' in pty.screen_contents().replace('\n', ''))
            q = os.path.join(self.home_dir, 'testing-cwd-notification-🐱')
            os.mkdir(q)
            pty.send_cmd_to_child(f'cd {q}')
            pty.wait_till(lambda: pty.screen.last_reported_cwd.decode().endswith(q))
            q = os.path.join(self.home_dir, r'cwd-back\aslash-\x41')
            os.mkdir(q)
            pty.send_cmd_to_child(f"cd '{q}'")
            pty.wait_till(lambda: pty.screen.last_reported_cwd.decode().endswith(q))
            # a program that reports its own cwd, such as ssh
            pty.send_cmd_to_child(r"printf '\e]7;file://remote/srv\a'")
            pty.wait_till(lambda: pty.screen_contents().count(ps1) == 6)
            self.assertTrue(pty.screen.last_reported_cwd.decode().endswith(q))

        for ps1 in (
            'line1\\nline\\2\\prompt> ',
            'line1\nprompt> ',
            'line1\\nprompt> ',
        ):
            with (
                self.subTest(ps1=ps1),
                self.run_shell(
                    shell='bash',
                    rc=f'''
    PS1="{ps1}"
    ''',
                ) as pty,
            ):
                ps1 = ps1.replace('\\n', '\n')
                pty.wait_till(lambda: pty.screen_contents().count(ps1) == 1)
                pty.send_cmd_to_child('echo test')
                pty.wait_till(lambda: pty.screen_contents().count(ps1) == 2)
                self.ae(pty.screen_contents(), f'{ps1}echo test\ntest\n{ps1}')
                pty.write_to_child(r'echo $COLUMNS')
                pty.set_window_size(rows=20, columns=40)
                pty.process_input_from_child()
                pty.wait_till(redrawn)
                self.ae(ps1.splitlines()[-1] + 'echo $COLUMNS', str(pty.screen.line(pty.screen.cursor.y)))
                pty.write_to_child('\r')
                pty.wait_till(lambda: pty.screen_contents().count(ps1) == 3)
                self.ae('40', str(pty.screen.line(pty.screen.cursor.y - len(ps1.splitlines()))))
                self.ae(ps1.splitlines()[-1] + 'echo $COLUMNS', str(pty.screen.line(pty.screen.cursor.y - 1 - len(ps1.splitlines()))))
                self.assert_command(pty, 'echo $COLUMNS')

        with self.run_shell(shell='bash', rc='PS1=XXX', extra_env={'KITTY_SI_RUN_COMMAND_AT_STARTUP': 'echo pre-start'}) as pty:
            pty.wait_till(lambda: 'XXX' in pty.screen_contents())
            self.assertIn('pre-start', pty.screen_contents())
            self.assertTrue(pty.screen_contents().startswith('pre-start'))
        # test startup file sourcing

        def setup_env(excluded, sys_files, argv, home_dir, rc='', shell='bash', with_kitten=self.with_kitten):
            ans = basic_shell_env(home_dir)
            # Prevent probing the bash binary for its system startup files
            if sys_files is None:
                ans['KITTY_BASH_ETC_LOCATION'] = home_dir
            else:
                ans['KITTY_BASH_SYS_PROFILE'], ans['KITTY_BASH_SYS_BASHRC'] = (os.path.join(home_dir, x) if x else '' for x in sys_files)
            if not with_kitten:
                setup_bash_env(ans, argv)
            for x in {'profile', 'bash.bashrc', 'sysprofile', 'sysbashrc', '.bash_profile', '.bash_login', '.profile', '.bashrc', 'rcfile'} - excluded:
                with open(os.path.join(home_dir, x), 'w') as f:
                    if x == '.bashrc' and rc:
                        print(rc, file=f)
                    else:
                        print(f'echo [{x}]', file=f)
            ans['PS1'] = 'PROMPT $ '
            return ans

        def run_test(argv, *expected, excluded=(), rc='', wait_string='PROMPT $', assert_not_in=False, sys_files=None):
            with (
                self.subTest(argv=argv, sys_files=sys_files),
                self.run_shell(shell='bash', setup_env=partial(setup_env, set(excluded), sys_files), cmd=argv, rc=rc) as pty,
            ):
                pty.wait_till(lambda: wait_string in pty.screen_contents())
                q = pty.screen_contents()
                for x in expected:
                    if assert_not_in:
                        self.assertNotIn(f'[{x}]', q)
                    else:
                        self.assertIn(f'[{x}]', q)

        run_test('bash', 'bash.bashrc', '.bashrc')
        run_test('bash --rcfile rcfile', 'bash.bashrc', 'rcfile')
        run_test('bash --init-file rcfile', 'bash.bashrc', 'rcfile')
        run_test('bash --norc')
        run_test('bash -l', 'profile', '.bash_profile')
        run_test('bash --noprofile -l')
        run_test('bash -l', 'profile', '.bash_login', excluded=('.bash_profile',))
        run_test('bash -l', 'profile', '.profile', excluded=('.bash_profile', '.bash_login'))

        # test system startup files found by scanning the bash binary
        sf = 'sysprofile', 'sysbashrc'
        run_test('bash', 'sysbashrc', '.bashrc', sys_files=sf)
        run_test('bash', 'bash.bashrc', 'profile', 'sysprofile', sys_files=sf, assert_not_in=True)
        run_test('bash -l', 'sysprofile', '.bash_profile', sys_files=sf)
        run_test('bash -l', 'profile', 'sysbashrc', sys_files=sf, assert_not_in=True)
        run_test('bash', '.bashrc', sys_files=('sysprofile', ''))
        run_test('bash', 'bash.bashrc', 'sysbashrc', sys_files=('sysprofile', ''), assert_not_in=True)

        # test argument parsing and non-interactive shell
        run_test('bash -s arg1 --rcfile rcfile', 'rcfile', rc='echo ok;read', wait_string='ok', assert_not_in=True)
        run_test('bash +O login_shell -ic "echo ok;read"', 'bash.bashrc', excluded=('.bash_profile'), wait_string='ok', assert_not_in=True)
        run_test('bash -l .bashrc', 'profile', rc='echo ok;read', wait_string='ok', assert_not_in=True)
        run_test('bash -il -- .bashrc', 'profile', rc='echo ok;read', wait_string='ok')

        with self.run_shell(
            shell='bash', setup_env=partial(setup_env, set(), None), cmd='bash', rc=f'''PS1="{ps1}"\nexport ES=$'a\n `b` c\n$d'\nexport ES1\nexport ES2="XXX"'''
        ) as pty:
            pty.callbacks.clear()
            pty.send_cmd_to_child('clone-in-kitty')
            pty.wait_till(lambda: len(pty.callbacks.clone_cmds) == 1)
            env = pty.callbacks.clone_cmds[0].env
            self.ae(env.get('ES'), 'a\n `b` c\n$d', f'Screen contents: {pty.screen_contents()!r}')
            self.ae(env.get('ES2'), 'XXX', f'Screen contents: {pty.screen_contents()!r}')
            self.assertNotIn('ES1', env)

        for q, e in {
            'a': 'a',
            r'a\ab': 'a\ab',
            r'a\x7z': 'a\x07z',
            r'a\7b': 'a\007b',
            r'a\U1f345x': 'a🍅x',
            r'a\c b': 'a\0b',
        }.items():
            self.ae(decode_ansi_c_quoted_string(f"$'{q}'"), e, f'Failed to decode: {q!r}')


class ShellIntegrationWithKitten(ShellIntegration):
    with_kitten = True
