#!/usr/bin/env python
# License: GPL v3 Copyright: 2026, Kovid Goyal <kovid at kovidgoyal.net>

import os
import shutil
import subprocess
import tempfile
from typing import Any
from unittest.mock import Mock, patch

from kittens.hints.main import handle_result

from .base import BaseTest


class TestHints(BaseTest):
    def test_multiple_selection_actions(self):
        for matches in ([], [''], ['alpha', 'beta']):
            for joiner, expected in (('auto', 'alpha beta'), ('json', '[\n\t"alpha",\n\t"beta"\n]'), ('0', 'alpha'), ('-1', 'beta')):
                with self.subTest(matches=matches, joiner=joiner):
                    boss: Any = Mock()
                    window = Mock()
                    boss.window_id_map = {1: window}
                    data = {
                        'customize_processing': '',
                        'type': 'word',
                        'programs': ['@', '*', '@test', '-'],
                        'match': matches,
                        'groupdicts': [{} for _ in matches],
                        'multiple_joiner': joiner,
                    }
                    with patch('kittens.hints.main.set_clipboard_string') as clipboard, patch('kittens.hints.main.set_primary_selection') as primary:
                        handle_result([], data, 1, boss)
                        if any(matches):
                            clipboard.assert_called_once_with(expected)
                            primary.assert_called_once_with(expected)
                            boss.set_clipboard_buffer.assert_called_once_with('test', expected)
                            window.paste_text.assert_called_once_with(expected)
                        else:
                            clipboard.assert_not_called()
                            primary.assert_not_called()
                            boss.set_clipboard_buffer.assert_not_called()
                            window.paste_text.assert_not_called()

    def test_custom_handler_receives_empty_selection(self):
        boss: Any = Mock()
        custom_handler = Mock()
        data = {'customize_processing': 'custom.py', 'type': 'word', 'match': [], 'groupdicts': [], 'extra_cli_args': ['extra']}
        with patch('kittens.hints.main.load_custom_processor', return_value={'handle_result': custom_handler}):
            handle_result([], data, 1, boss)
        custom_handler.assert_called_once_with([], data, 1, boss, ['extra'])

    def test_linenum_path_is_not_interpreted_by_editor(self):
        self.set_options({'editor': 'vim'})
        for path, expected in {
            '+!cmd/a': './+!cmd/a',
            '-c!cmd/a': './-c!cmd/a',
            'term://cmd': './term://cmd',
            'src/a.c': './src/a.c',
            '/src/a.c': '/src/a.c',
        }.items():
            for extra_cli_args, cmd in (
                ([], ('vim', '+12', expected)),
                (['nvim', '+{line}', '{path}'], ('nvim', '+12', expected)),
            ):
                with self.subTest(path=path, extra_cli_args=extra_cli_args):
                    boss: Any = Mock()
                    boss.window_id_map = {}
                    data = {
                        'customize_processing': '',
                        'type': 'linenum',
                        'linenum_action': 'tab',
                        'match': [f'{path}:12'],
                        'groupdicts': [{'path': path, 'line': '12'}],
                        'extra_cli_args': extra_cli_args,
                    }
                    handle_result([], data, 1, boss)
                    boss.new_tab_with_cwd.assert_called_once_with(*cmd)

    def test_linenum_path_is_quoted_for_shell(self):
        self.set_options({'editor': 'vim'})
        path = """lib/x\\'"(id>pwned)\\"""
        boss: Any = Mock()
        window = Mock()
        boss.window_id_map = {1: window}
        data = {
            'customize_processing': '',
            'type': 'linenum',
            'linenum_action': 'self',
            'programs': None,
            'match': [f'{path}:7'],
            'groupdicts': [{'path': path, 'line': '7'}],
            'extra_cli_args': ['printf', r'%s\0', '{path}', '+{line}'],
        }
        handle_result([], data, 1, boss)
        window.paste_bytes.assert_called_once()
        pasted = window.paste_bytes.call_args.args[0]
        self.assertTrue(pasted.endswith('\r'))
        with tempfile.TemporaryDirectory() as tdir:
            for shell, args in {'sh': (), 'bash': (), 'zsh': ('-f',), 'fish': ('--no-config',)}.items():
                if exe := shutil.which(shell):
                    with self.subTest(shell=shell):
                        output = subprocess.check_output([exe, *args, '-c', pasted[:-1]], cwd=tdir)
                        self.ae(output.decode(), f'./{path}\0+7\0')
                        self.ae(os.listdir(tdir), [])

    def test_remote_files_are_not_opened_locally(self):
        boss: Any = Mock()
        window = Mock()
        boss.window_id_map = {1: window}
        self.set_options()
        data = {'customize_processing': '', 'type': 'url', 'programs': [], 'multiple_joiner': '', 'cwd': '/tmp'}
        data['match'], data['groupdicts'] = ['file:///a', 'https://b'], [{}, {}]
        window.handle_remote_file_url.side_effect = lambda url: url == 'file:///a'
        handle_result([], data, 1, boss)
        self.ae(boss.open_url.call_count, 1)
        self.ae(boss.open_url.call_args.args[0], 'https://b')
        # the window the text came from has closed
        boss.window_id_map = {}
        boss.open_url.reset_mock()
        handle_result([], data, 1, boss)
        self.ae([c.args[0] for c in boss.open_url.call_args_list], ['https://b'])

    def test_match_is_not_parsed_as_option_by_launched_program(self):
        for text, expected in {
            '+!cmd': './+!cmd',
            '-c!cmd': './-c!cmd',
            'a/b': 'a/b',
            '/a/b': '/a/b',
            'https://a.com/+b': 'https://a.com/+b',
        }.items():
            for text_type in ('hyperlink', 'path'):
                with self.subTest(text=text, text_type=text_type):
                    boss: Any = Mock()
                    boss.window_id_map = {}
                    data = {
                        'customize_processing': '',
                        'type': text_type,
                        'programs': ['launch --type=tab vim'],
                        'match': [text],
                        'groupdicts': [{}],
                        'multiple_joiner': '',
                        'cwd': '/tmp',
                    }
                    handle_result([], data, 1, boss)
                    boss.call_remote_control.assert_called_once_with(self_window=None, args=('launch', '--cwd=/tmp', '--type=tab', 'vim', expected))

    def test_unsafe_urls_are_not_launched(self):
        boss: Any = Mock()
        boss.window_id_map = {}
        data = {
            'customize_processing': '',
            'type': 'hyperlink',
            'programs': ['launch --type=tab nvim'],
            'match': ['term://cmd', 'https://a.com'],
            'groupdicts': [{}, {}],
            'multiple_joiner': '',
            'cwd': '/tmp',
        }
        handle_result([], data, 1, boss)
        boss.show_error.assert_called_once()
        # the other matches are still opened
        boss.call_remote_control.assert_called_once_with(self_window=None, args=('launch', '--cwd=/tmp', '--type=tab', 'nvim', 'https://a.com'))

    def test_named_groups_are_passed_to_program(self):
        boss: Any = Mock()
        boss.window_id_map = {}
        handle_result(
            [],
            {
                'customize_processing': '',
                'type': 'regex',
                'programs': ['echo'],
                'match': ['ignored'],
                'groupdicts': [{'name': 'value', 'empty': None}],
                'multiple_joiner': '',
                'cwd': '/tmp',
            },
            1,
            boss,
        )
        boss.open_url.assert_called_once_with(['name=value', 'empty='], 'echo', cwd='/tmp')
