#!/usr/bin/env python
# License: GPL v3 Copyright: 2018, Kovid Goyal <kovid at kovidgoyal.net>


import os
from contextlib import contextmanager
from unittest.mock import patch

from kitty.utils import UnsafeURL, get_editor, open_url

from .base import BaseTest


@contextmanager
def patch_env(**kw):
    orig = os.environ.copy()
    for k, v in kw.items():
        if v is None:
            os.environ.pop(k, None)
        else:
            os.environ[k] = v
    yield
    os.environ.clear()
    os.environ.update(orig)


class TestOpenActions(BaseTest):
    def test_parsing_of_open_actions(self):
        from kitty.open_actions import KeyAction, actions_for_url

        self.set_options()
        spec = """
protocol file
mime text/*
fragment_matches .
AcTion launch $EDITOR $FILE_PATH $FRAGMENT
action

protocol file
mime text/*
action ignored

ext py,txt
action one
action two
"""

        def actions(url):
            with patch_env(FILE_PATH='notgood'):
                return tuple(actions_for_url(url, spec))

        def single(url, func, *args):
            acts = actions(url)
            self.ae(len(acts), 1)
            self.ae(acts[0].func, func)
            self.ae(acts[0].args, args)

        single('file://hostname/tmp/moo.txt#23', 'launch', *get_editor(), '/tmp/moo.txt', '23')
        single('some thing.txt', 'ignored')
        self.ae(actions('x:///a.txt'), (KeyAction('one', ()), KeyAction('two', ())))

        def matches(criterion, url):
            acts = tuple(actions_for_url(url, f'{criterion}\naction launch $FRAGMENT\n'))
            return acts[0].args if acts else None

        # regular expressions are case sensitive
        for frag, expected in (('L12', ('L12',)), ('L', None), ('l12', None), ('xL12', None), ('L12x', None)):
            self.ae(matches('fragment_matches ^L[0-9]+$', f'file:///tmp/a.py#{frag}'), expected, frag)
            self.ae(matches('url #L[0-9]+$', f'https://x.org/a.py#{frag}'), expected, frag)
        self.ae(matches(r'fragment_matches ^\D+$', 'file:///tmp/a.py#intro'), ('intro',))
        self.ae(matches(r'fragment_matches ^\D+$', 'file:///tmp/a.py#12'), None)
        self.ae(matches(r'fragment_matches \Sb', 'file:///tmp/a.py#a%20b'), None)
        self.ae(matches(r'fragment_matches \sb', 'file:///tmp/a.py#a%20b'), ('a b',))
        # the other criteria ignore case
        for criterion in ('protocol FILE', 'ext PY', 'file A.Py', 'path /TMP/*.py', 'mime TEXT/X-PYTHON'):
            self.ae(matches(criterion, 'file:///tmp/a.py#X'), ('X',), criterion)
            self.ae(matches(criterion, 'FILE:///TMP/A.PY#X'), ('X',), criterion)

    def test_url_is_not_parsed_as_option(self):
        with patch('subprocess.Popen') as popen:
            for url, expected in (
                ('-a/Applications/Utilities/Terminal.app', './-a/Applications/Utilities/Terminal.app'),
                ('--args', './--args'),
                ('+!cmd', './+!cmd'),
                ('a+b', 'a+b'),
                ('https://a.com/-b', 'https://a.com/-b'),
                ('/a/-b', '/a/-b'),
            ):
                for program in ('default', 'prog -x'):
                    open_url(url, program)
                    self.ae(popen.call_args.args[0][-1], expected)
                    open_url([url], program)
                    self.ae(popen.call_args.args[0][-1], expected)

    def test_unsafe_urls_are_not_opened(self):
        with patch('subprocess.Popen') as popen:
            for url in ('term://cmd', 'TERM://cmd'):
                for arg in (url, ['a', url]):
                    with self.assertRaises(UnsafeURL):
                        open_url(arg, 'nvim')
            popen.assert_not_called()
            open_url('./term://cmd', 'nvim')
            popen.assert_called_once()

    def test_relative_paths_in_urls(self):
        from kitty.open_actions import actions_for_url

        self.set_options()
        spec = 'url .\naction launch $FILE_PATH $UNSAFE_FILE_PATH'
        for url, safe, unsafe in (
            ('file:term%3A//cmd', './term://cmd', 'term://cmd'),
            ('term%3A//cmd', './term://cmd', 'term://cmd'),
            ('+!cmd', './+!cmd', '+!cmd'),
            ('mailto:a@b.c', './a@b.c', 'a@b.c'),
            ('file:///a/b%20c', '/a/b c', '/a/b c'),
            ('https://a.com', '', ''),
        ):
            (action,) = actions_for_url(url, spec)
            self.ae(action.args, (safe, unsafe), url)

    def test_semicolon_in_url_path(self):
        from kitty.open_actions import KeyAction, actions_for_url

        self.set_options()
        spec = 'ext pdf\naction launch $FILE $FILE_PATH $URL_PATH'
        for separator in (';', '%3B'):
            path = f'/docs/plan{separator}final%20draft.pdf?download=1#page=2'
            actions = tuple(actions_for_url(f'https://example.org{path}', spec))
            self.ae(actions, (KeyAction('launch', ('plan;final draft.pdf', '/docs/plan;final draft.pdf', path)),))

    def test_config_dir_files_ignored(self):
        import tempfile
        from unittest.mock import patch

        from kitty.colors import ThemeColors, ThemeFile
        from kitty.constants import config_dir_files_ignored, set_ignore_config_dir_files
        from kitty.guess_mime_type import clear_mime_cache, user_mime_map
        from kitty.open_actions import clear_caches, load_launch_actions, load_open_actions

        self.set_options()
        with tempfile.TemporaryDirectory() as tdir:
            for name in (ThemeFile.dark.value, ThemeFile.light.value):
                with open(os.path.join(tdir, name), 'w') as f:
                    f.write('background #123456\n')
            for name in ('open-actions.conf', 'launch-actions.conf'):
                with open(os.path.join(tdir, name), 'w') as f:
                    f.write('protocol file\naction one\n')
            with open(os.path.join(tdir, 'mime.types'), 'w') as f:
                f.write('text/x-kitty-test kittytest\n')

            def check(ignored: bool) -> None:
                clear_caches()
                clear_mime_cache()
                set_ignore_config_dir_files(ignored)
                try:
                    self.ae(config_dir_files_ignored(), ignored)
                    tc = ThemeColors()
                    self.ae(tc.refresh(), not ignored)
                    self.ae(tc.has_dark_theme, not ignored)
                    self.ae(tc.has_light_theme, not ignored)
                    self.ae(bool(load_open_actions()), not ignored)
                    self.ae(bool(load_launch_actions()), not ignored)
                    self.ae('.kittytest' in user_mime_map(), not ignored)
                finally:
                    set_ignore_config_dir_files(False)
                    clear_caches()
                    clear_mime_cache()

            with patch('kitty.colors.config_dir', tdir), patch('kitty.open_actions.config_dir', tdir), patch('kitty.constants.config_dir', tdir):
                check(False)
                check(True)

    def test_auto_theme_file_deletion(self):
        import shutil
        import tempfile
        from types import SimpleNamespace
        from unittest.mock import patch

        from kitty.colors import ThemeColors, ThemeFile, theme_file_schemes

        self.set_options()
        boss = SimpleNamespace(args=SimpleNamespace(debug_rendering=False))
        for theme in ThemeFile:
            scheme = theme_file_schemes[theme.value]
            for remove_directory in (False, True):
                with self.subTest(theme=theme.name, remove_directory=remove_directory), tempfile.TemporaryDirectory() as tdir:
                    config_dir = os.path.join(tdir, 'kitty')
                    os.mkdir(config_dir)
                    for other in ThemeFile:
                        with open(os.path.join(config_dir, other.value), 'w') as f:
                            f.write('background #123456\nbackground_image /tmp/kitty-auto-theme.png\ntransparent_background_colors #234567@0.5\n')
                    with (
                        patch('kitty.colors.config_dir', config_dir),
                        patch('kitty.colors.config_dir_files_ignored', return_value=False),
                        patch('kitty.colors.get_boss', return_value=boss),
                        patch('kitty.colors.patch_colors') as apply,
                    ):
                        tc = ThemeColors()
                        self.assertTrue(tc.refresh())
                        self.assertTrue(tc.apply_theme(scheme))
                        mtime = tc.themes[scheme].mtime
                        apply.reset_mock()
                        if remove_directory:
                            shutil.rmtree(config_dir)
                        else:
                            os.unlink(os.path.join(config_dir, theme.value))
                        changed = tc.refresh()
                        self.assertFalse(tc.apply_theme(scheme), 'Deleted automatic theme was applied again')
                        self.assertFalse(tc.has_applied_theme)
                        self.ae(tc.applied_theme, '')
                        for other in ThemeFile:
                            self.ae(getattr(tc, f'has_{other.name}_theme'), not remove_directory and other is not theme)
                        self.assertFalse(tc.refresh())
                        self.assertFalse(tc.on_system_color_scheme_change(scheme))
                        apply.assert_not_called()
                        self.assertTrue(changed)
                        os.makedirs(config_dir, exist_ok=True)
                        path = os.path.join(config_dir, theme.value)
                        with open(path, 'w') as f:
                            f.write('background #abcdef\n')
                        os.utime(path, ns=(mtime, mtime))
                        self.assertTrue(tc.refresh())
                        self.assertTrue(tc.apply_theme(scheme))
                        apply.assert_called_once()
                        self.ae(apply.call_args.args[0]['background'], 0xABCDEF)
                        self.ae(apply.call_args.args[1], ())
                        self.ae(apply.call_args.kwargs['background_image_options']['background_image'], ())
                        self.assertFalse(tc.refresh())

    def test_auto_theme_config_reload(self):
        import tempfile
        from types import SimpleNamespace
        from unittest.mock import patch

        from kitty.colors import ThemeColors, ThemeFile

        self.set_options()
        boss = SimpleNamespace(args=SimpleNamespace(debug_rendering=False))
        with tempfile.TemporaryDirectory() as config_dir:
            path = os.path.join(config_dir, ThemeFile.dark.value)
            with (
                patch('kitty.colors.config_dir', config_dir),
                patch('kitty.colors.config_dir_files_ignored', return_value=False),
                patch('kitty.colors.get_boss', return_value=boss),
                patch('kitty.colors.glfw_get_system_color_theme', return_value='dark'),
                patch('kitty.colors.patch_colors') as apply,
            ):
                tc = ThemeColors()
                # No theme file: reloading applies nothing
                tc.on_config_reload()
                apply.assert_not_called()
                self.ae(tc.applied_theme, '')
                # A theme file created after startup is applied on reload
                with open(path, 'w') as f:
                    f.write('background #111111\n')
                tc.on_config_reload()
                apply.assert_called_once()
                self.ae(apply.call_args.args[0]['background'], 0x111111)
                self.ae(tc.applied_theme, 'dark')
                # Deleting it stops it from being applied
                apply.reset_mock()
                os.unlink(path)
                tc.on_config_reload()
                apply.assert_not_called()
                self.ae(tc.applied_theme, '')
                # Re-creating it applies it again
                with open(path, 'w') as f:
                    f.write('background #222222\n')
                tc.on_config_reload()
                apply.assert_called_once()
                self.ae(apply.call_args.args[0]['background'], 0x222222)
                self.ae(tc.applied_theme, 'dark')
                # A theme only for a different color scheme is not applied
                apply.reset_mock()
                os.rename(path, os.path.join(config_dir, ThemeFile.light.value))
                tc.on_config_reload()
                apply.assert_not_called()
                self.ae(tc.applied_theme, '')
                self.assertTrue(tc.has_light_theme)
                self.assertFalse(tc.has_dark_theme)

    def test_mime_cache(self):
        import shutil
        import subprocess
        import tempfile

        from kitty.fast_data_types import clear_mime_cache_data, mime_type_aliases, mime_type_for_filename
        from kitty.guess_mime_type import guess_type, mime_types_for_matching
        from kitty.open_actions import KeyAction, actions_for_url

        if not shutil.which('update-mime-database'):
            self.skipTest('update-mime-database not available')

        def build_cache(data_dir: str, xml: str) -> None:
            pkgs = os.path.join(data_dir, 'mime', 'packages')
            os.makedirs(pkgs)
            with open(os.path.join(pkgs, 'kitty-test.xml'), 'w') as f:
                f.write(MIME_CACHE_TEST_PACKAGE.replace('MIME_TYPES', xml))
            with patch_env(PKGSYSTEM_ENABLE_FSYNC='0'):
                subprocess.run(['update-mime-database', os.path.join(data_dir, 'mime')], check=True, capture_output=True)

        with tempfile.TemporaryDirectory() as tdir:
            user, system = os.path.join(tdir, 'user'), os.path.join(tdir, 'system')
            build_cache(system, MIME_CACHE_TEST_TYPES)
            build_cache(
                user,
                (
                    '<mime-type type="text/x-kt-user"><glob pattern="*.kuser"/><glob pattern="*.kext.override"/></mime-type>'
                    '<mime-type type="text/x-kt-ext"><alias type="text/x-kt-user-alias"/></mime-type>'
                ),
            )
            build_cache(os.path.join(tdir, 'ignored'), '<mime-type type="text/x-kt-ignored"><glob pattern="*.kuser"/></mime-type>')
            try:
                with patch_env(XDG_DATA_HOME=user, XDG_DATA_DIRS=f'relative/dir:{system}/:{tdir}/missing:{tdir}/ignored'):
                    clear_mime_cache_data()
                    for name, expected in MIME_CACHE_TEST_EXPECTATIONS.items():
                        self.ae(mime_type_for_filename(name), expected, name)
                    self.ae(guess_type('/a/b.kext'), 'text/x-kt-ext')
                    self.ae(guess_type('/a/b.kjson'), 'text/json')
                    self.assertRaises(TypeError, mime_type_for_filename, b'a.kext')

                    # aliases
                    ext_names = ('text/x-kt-ext', 'text/x-kt-user-alias', 'application/x-kt-older', 'text/x-kt-old')
                    self.ae(mime_type_aliases('text/x-kt-ext'), ext_names)
                    self.ae(mime_type_aliases('text/x-kt-old'), ext_names)
                    self.ae(mime_type_aliases('unknown/x-kt'), ('unknown/x-kt',))
                    self.assertRaises(TypeError, mime_type_aliases, b'text/x-kt-ext')
                    self.ae(mime_types_for_matching('b.kjson', 'text/json'), {'text/json', 'application/json', 'application/x-kt-json'})
                    self.ae(guess_type('/a/Makefile'), 'text/x-kt-make')
                    self.ae(mime_types_for_matching('/a/Makefile', 'text/x-kt-make'), {'text/x-kt-make', 'text/makefile'})
                    self.set_options()
                    spec = """
mime text/x-kt-old
action old

mime text/MakeFile
action make

mime image/*, application/x-kt-j*
action json
"""
                    for url, action in {'/tmp/b.kext': 'old', 'file:///tmp/Makefile': 'make', 'b.kjson': 'json', 'b.kuser': ''}.items():
                        self.ae(tuple(actions_for_url(url, spec)), (KeyAction(action, ()),) if action else (), url)
                truncated = os.path.join(tdir, 'truncated')
                os.makedirs(os.path.join(truncated, 'mime'))
                with open(os.path.join(system, 'mime', 'mime.cache'), 'rb') as src, open(os.path.join(truncated, 'mime', 'mime.cache'), 'wb') as dest:
                    dest.write(src.read()[:48])
                with patch_env(XDG_DATA_HOME=truncated, XDG_DATA_DIRS=f'{tdir}/missing'):
                    clear_mime_cache_data()
                    self.assertIsNone(mime_type_for_filename('a.kext'))

                # strings in the cache that are not valid UTF-8 are ignored
                invalid = os.path.join(tdir, 'invalid')
                os.makedirs(os.path.join(invalid, 'mime'))
                with open(os.path.join(system, 'mime', 'mime.cache'), 'rb') as src, open(os.path.join(invalid, 'mime', 'mime.cache'), 'wb') as dest:
                    data = src.read()
                    self.assertIn(b'text/x-kt-ext\0', data)
                    dest.write(data.replace(b'text/x-kt-ext\0', b'text/x-kt-\xffxt\0'))
                with patch_env(XDG_DATA_HOME=invalid, XDG_DATA_DIRS=f'{tdir}/missing'):
                    clear_mime_cache_data()
                    self.assertIsNone(mime_type_for_filename('a.kext'))
                    self.ae(mime_type_for_filename('a.kjson'), 'application/json')
                    self.ae(mime_type_aliases('text/x-kt-old'), ('application/x-kt-older', 'text/x-kt-old'))
                    guess_type('/a/b.kext')

                # lone surrogates cannot be encoded and so do not match
                with patch_env(XDG_DATA_HOME=user, XDG_DATA_DIRS=system):
                    clear_mime_cache_data()
                    self.assertIsNone(mime_type_for_filename('a\ud800.kext'))
                    self.ae(mime_type_for_filename('a\udcff.kext'), 'text/x-kt-ext')
                    self.ae(mime_type_aliases('text/\ud800'), ('text/\ud800',))
                    guess_type('/a/b\ud800.kext')
            finally:
                clear_mime_cache_data()


MIME_CACHE_TEST_PACKAGE = """<?xml version="1.0" encoding="UTF-8"?>
<mime-info xmlns="http://www.freedesktop.org/standards/shared-mime-info">
MIME_TYPES
</mime-info>
"""

# Keep in sync with tools/utils/mime_cache_test.go
MIME_CACHE_TEST_TYPES = """
<mime-type type="text/x-kt-literal"><glob pattern="KittyLiteral"/></mime-type>
<mime-type type="text/x-kt-cs"><glob pattern="*.KCS" case-sensitive="true"/></mime-type>
<mime-type type="text/x-kt-ext"><glob pattern="*.kext"/><alias type="text/x-kt-old"/><alias type="application/x-kt-older"/></mime-type>
<mime-type type="text/x-kt-long"><glob pattern="*.long.kext"/></mime-type>
<mime-type type="text/x-kt-light"><glob pattern="*.kw" weight="40"/></mime-type>
<mime-type type="text/x-kt-heavy"><glob pattern="*.kw" weight="80"/></mime-type>
<mime-type type="text/x-kt-glob"><glob pattern="kglob[0-9].*"/></mime-type>
<mime-type type="text/x-kt-negated-glob"><glob pattern="kneg[!0-9].*"/></mime-type>
<mime-type type="text/x-kt-unicode"><glob pattern="*.kü"/></mime-type>
<mime-type type="application/json"><glob pattern="*.kjson"/><alias type="application/x-kt-json"/></mime-type>
<mime-type type="text/x-kt-make"><glob pattern="Makefile" case-sensitive="true"/></mime-type>
<mime-type type="text/x-kt-system"><glob pattern="*.kuser"/></mime-type>
<mime-type type="application/x-kt-child"><sub-class-of type="application/x-kt-parent"/><sub-class-of type="text/x-kt-ext"/></mime-type>
<mime-type type="application/x-kt-parent"><sub-class-of type="application/x-kt-grandparent"/></mime-type>
"""

MIME_CACHE_TEST_EXPECTATIONS = {
    'KittyLiteral': 'text/x-kt-literal',
    'kittyliteral': 'text/x-kt-literal',
    'KITTYLITERAL': 'text/x-kt-literal',
    'xKittyLiteral': None,
    'a.KCS': 'text/x-kt-cs',
    'a.kcs': None,
    'a.kext': 'text/x-kt-ext',
    'A.KEXT': 'text/x-kt-ext',
    '/some/dir/a.kext': 'text/x-kt-ext',
    'dir.kext/noext': None,
    'x.long.kext': 'text/x-kt-long',
    'x.LONG.KEXT': 'text/x-kt-long',
    'xlong.kext': 'text/x-kt-ext',
    'a.kw': 'text/x-kt-heavy',
    'kglob1.txt': 'text/x-kt-glob',
    'KGLOB1.TXT': 'text/x-kt-glob',
    'kglobx.txt': None,
    'knegx.txt': 'text/x-kt-negated-glob',
    'kneg1.txt': None,
    'a.kü': 'text/x-kt-unicode',
    'a.KÜ': 'text/x-kt-unicode',
    'a.kuser': 'text/x-kt-user',
    'a.kext.override': 'text/x-kt-user',
    '': None,
    'a\0.kext': None,
    'notmatched': None,
}
