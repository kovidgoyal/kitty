#!/usr/bin/env python
# License: GPLv3 Copyright: 2026, Kovid Goyal <kovid at kovidgoyal.net>

from itertools import count
from types import SimpleNamespace
from typing import Any
from unittest.mock import patch
from weakref import WeakValueDictionary

from kitty.boss import Boss
from kitty.cli_stub import CLIOptions
from kitty.domains import DomainWindow
from kitty.layout.interface import create_layout_object_for
from kitty.options.utils import new_windows_inherit
from kitty.session import Session
from kitty.tabs import Tab, TabManager

from .base import BaseTest

REMOTE = 'ssh://me@server'


class TestNewWindowsInherit(BaseTest):
    def test_new_windows_inherit_option(self) -> None:
        self.ae(new_windows_inherit('none'), frozenset())
        self.ae(new_windows_inherit('Session, domain'), {'session', 'domain'})
        with self.assertRaises(ValueError):
            new_windows_inherit('session cwd')

    def test_new_windows_inherit(self) -> None:
        self.set_options()
        args = CLIOptions()
        args.directory, args.args = '', []
        boss = Boss.__new__(Boss)
        boss.args = args
        boss.window_id_map = WeakValueDictionary()
        boss.window_for_dispatch = None
        boss.domains = SimpleNamespace(on_layout_change=lambda: None)
        boss.os_window_map = {}
        boss.ensure_room_for_child = lambda: None
        created: list[tuple[dict[str, Any], SimpleNamespace]] = []
        ids = count(1)

        def new_window(tab: Tab, **kw: Any) -> SimpleNamespace:
            w = SimpleNamespace(id=next(ids), created_in_session_name='', focus_changed=lambda focused: None)
            created.append((kw, w))
            tab.__dict__.setdefault('fake_windows', []).append(w)
            return w

        def add_os_window(session: Session | None = None) -> int:
            os_window_id = next(ids)
            boss.os_window_map[os_window_id] = TabManager(os_window_id, args, '', '', startup_session=session)
            return os_window_id

        def set_source(address: str) -> None:
            child = SimpleNamespace(domain_address=address, remote_domain=address if address == REMOTE else '', domain_group='g' if address else '')
            source.child, source.effective_session_name = child, 'work'

        source = SimpleNamespace(id=1)

        def opened(action: Any, *a: Any) -> tuple[str | None, str, str, bool]:
            created.clear()
            action(*a)
            self.ae(len(created), 1)
            kw, w = created[0]
            return kw.get('domain'), kw.get('domain_window', DomainWindow()).group, w.created_in_session_name, kw.get('use_shell', True)

        with (
            patch('kitty.boss.current_os_window', return_value=1),
            patch('kitty.tabs.get_boss', return_value=boss),
            patch('kitty.launch_wrapper.get_boss', return_value=boss),
            patch('kitty.tabs.add_tab', side_effect=count(1)),
            patch.object(Tab, 'new_window', new_window),
            patch.object(Tab, '__iter__', lambda tab: iter(tab.__dict__.get('fake_windows', ()))),
            patch.object(Tab, '__len__', lambda tab: 1),
            patch.object(TabManager, 'mark_tab_bar_dirty'),
            patch.object(Boss, 'active_window_for_cwd', source),
            patch.object(Boss, 'add_os_window', side_effect=add_os_window),
            patch.object(TabManager, 'active_tab', property(lambda tm: tm.tabs[0] if tm.tabs else None)),
            patch.object(Tab, 'active_window_for_cwd', source),
            patch.dict(create_layout_object_for.cache, clear=True),
        ):
            add_os_window()
            tm = boss.os_window_map[1]
            tm.new_tab(empty_tab=True)
            actions = (boss.new_window, boss.new_tab, boss.new_os_window, tm.new_tab_from_tab_bar)

            for address in (REMOTE, 'local:'):
                set_source(address)
                for val, domain, group, session in (
                    ('none', None, '', ''),
                    ('session', None, '', 'work'),
                    ('domain', address, 'g', ''),
                    ('session,domain', address, 'g', 'work'),
                ):
                    self.set_options({'new_windows_inherit': new_windows_inherit(val)})
                    for action in actions:
                        self.ae(opened(action)[:3], (domain, group, session), f'{action.__name__} with {val} from {address}')

            # windows that run a command
            set_source(REMOTE)
            for action in (boss.new_window, boss.new_tab, boss.new_os_window):
                self.ae(opened(action, 'htop')[:3], (REMOTE, 'g', 'work'), action.__name__)

            # the shell of a remote domain, not the path to the one on this computer
            self.assertTrue(opened(boss.new_os_window)[3])

            # a directory on this computer cannot be used in a domain on another one
            for action in (boss.new_tab_with_wd, boss.new_os_window_with_wd):
                set_source(REMOTE)
                self.ae(opened(action, '/tmp')[:3], (None, '', 'work'), action.__name__)
                set_source('local:')
                self.ae(opened(action, '/tmp')[:3], ('local:', 'g', 'work'), action.__name__)

            # the config file is on this computer
            set_source(REMOTE)
            with patch('kitty.boss.get_editor', return_value=['/bin/sh']):
                self.ae(opened(boss.edit_file, '/tmp/kitty.conf')[:3], (None, '', ''))
