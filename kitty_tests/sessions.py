#!/usr/bin/env python
# License: GPL v3 Copyright: 2026, Kovid Goyal <kovid at kovidgoyal.net>

import os
from collections.abc import Callable, Iterator
from pathlib import Path
from tempfile import TemporaryDirectory
from types import MethodType, SimpleNamespace
from typing import Any, cast
from unittest.mock import Mock, patch

from kitty.domains_conf import DomainsConf
from kitty.fast_data_types import Screen
from kitty.os_window_size import WindowSize, WindowSizes, initial_window_size_func
from kitty.session import close_session_with_confirm, get_os_window_sizing_data, parse_session, save_as_session

from .base import BaseTest, parse_bytes


def fake_window_list(groups, **kw):
    from kitty.window_list import WindowList

    ans = SimpleNamespace(active_group=groups[0], groups=groups, tab_docks=(), tab_floats=(), dock_owner=lambda g: None)
    ans.__dict__.update(kw)
    ans.groups_to_save = MethodType(WindowList.groups_to_save, ans)
    return ans


class TestSessions(BaseTest):
    def test_session_size_overrides_remembered_size(self) -> None:
        opts = self.set_options({'remember_window_size': True})
        with_size, without_size = parse_session('os_window_size 1180 760\nlaunch\nnew_os_window\nlaunch', opts)
        remembered = {'window-size': (900, 600)}
        sd = get_os_window_sizing_data(opts, with_size)
        self.ae((sd.remember_window_size, sd.initial_window_sizes), (False, WindowSizes(WindowSize(1180, 'px'), WindowSize(760, 'px'))))
        for session in (without_size, None):
            sd = get_os_window_sizing_data(opts, session)
            self.assertTrue(sd.remember_window_size)
            self.ae(initial_window_size_func(sd, remembered)(10, 20, 72, 72, 1, 1), (900, 600))

    def test_remembered_window_position(self) -> None:
        from kitty.boss import Boss
        from kitty.fast_data_types import WINDOW_FULLSCREEN, WINDOW_MAXIMIZED, WINDOW_NORMAL

        geometry = ((0, 0, 1920, 1080),)
        # lists, as the cached values are loaded from JSON
        cached = {'window-pos': [120, 340], 'monitor-geometry': [list(x) for x in geometry]}
        with_pos, without_pos = parse_session('os_window_position 5x6\nlaunch\nnew_os_window\nlaunch', self.set_options())

        def os_window(*is_placeholder: bool) -> list[list[Any]]:
            return [[SimpleNamespace(is_connect_placeholder=x) for x in is_placeholder]]

        def create_args(
            session: Any = None,
            enabled: bool = True,
            others: Any = None,
            wayland: bool = False,
            current: Any = geometry,
            cached: Any = cached,
            work_areas: Any = geometry,
            **kw: Any,
        ) -> Any:
            self.set_options({'remember_window_position': enabled, 'remember_window_size': True})
            with (
                patch('kitty.boss.create_os_window', return_value=2) as create,
                patch('kitty.boss.TabManager'),
                patch('kitty.boss.is_wayland', return_value=wayland),
                patch('kitty.os_window_size.is_wayland', return_value=wayland),
                patch('kitty.os_window_size.glfw_get_monitor_geometry', return_value=current),
                patch('kitty.os_window_size.glfw_get_monitor_workarea', return_value=work_areas),
            ):
                os_window_map = {} if others is None else {1: others}
                boss = SimpleNamespace(args=SimpleNamespace(cls='', name='', title=''), cached_values=cached, os_window_map=os_window_map)
                Boss.add_os_window(cast(Any, boss), session, **kw)
                return create.call_args

        def position(*a: Any, **kw: Any) -> tuple[int | None, int | None]:
            ca = create_args(*a, **kw)
            return ca.kwargs['x'], ca.kwargs['y']

        def state(*a: Any, **kw: Any) -> int | None:
            return cast(int | None, create_args(*a, **kw).args[5])

        self.ae(position(), (120, 340))
        self.ae(position(without_pos), (120, 340))
        # explicit positions win
        self.ae(position(with_pos), (5, 6))
        self.ae(position(x=7, y=8), (7, 8))
        # otherwise the OS window is placed as usual
        self.ae(position(others=os_window(False)), (None, None))
        self.ae(position(others=os_window(True, False)), (None, None))
        # the placeholder shown while resuming is replaced by the real windows
        self.ae(position(others=os_window(True)), (120, 340))
        self.ae(position(enabled=False), (None, None))
        self.ae(position(wayland=True), (None, None))
        self.ae(position(current=((0, 0, 800, 600),)), (None, None))
        self.ae(position(cached={}), (None, None))
        # a dock or panel now covers the position
        covered = ((200, 0, 1720, 1080),)
        both = cached | {'monitor-workarea': [list(x) for x in geometry]}
        self.ae(position(cached=both, work_areas=covered), (None, None))
        self.ae(position(cached=both), (120, 340))
        # the OS window was deliberately placed outside the work area
        self.ae(position(cached=both | {'monitor-workarea': [list(x) for x in covered]}, work_areas=covered), (120, 340))
        # saved by an older version of kitty
        old = {'window-pos': [120, 340], 'monitor-workarea': [list(x) for x in geometry]}
        self.ae(position(cached=old), (120, 340))
        self.ae(position(cached=old, work_areas=covered), (None, None))

        maximized = cached | {'window-state': 'maximized'}
        self.ae(state(cached=maximized), WINDOW_MAXIMIZED)
        self.ae(state(cached=cached | {'window-state': 'fullscreen'}), WINDOW_FULLSCREEN)
        self.ae(state(cached=maximized, window_state='normal'), WINDOW_NORMAL)
        self.assertIsNone(state(cached=maximized, others=os_window(False)))
        self.assertIsNone(state(next(parse_session('os_window_size 80c 24c\nlaunch', self.set_options())), cached=maximized))

    def test_remembering_window_position(self) -> None:
        from kitty.boss import Boss

        geometry = ((0, 0, 1920, 1080),)

        def remembered(enabled: bool = True, others: bool = False, wayland: bool = False, is_layer_shell: bool = False) -> tuple[Any, Any]:
            self.set_options({'remember_window_position': enabled})
            boss = SimpleNamespace(cached_values={}, os_window_map={1: None, 2: None} if others else {1: None}, window_id_map={}, os_window_death_actions={})
            with (
                patch('kitty.boss.is_wayland', return_value=wayland),
                patch('kitty.boss.glfw_get_monitor_geometry', return_value=geometry),
                patch('kitty.boss.glfw_get_monitor_workarea', return_value=geometry),
                patch('kitty.boss.cocoa_set_menubar_title'),
            ):
                Boss.on_os_window_closed(cast(Any, boss), 1, 120, 340, 640, 400, False, False, is_layer_shell)
            return boss.cached_values.get('window-pos'), boss.cached_values.get('monitor-geometry')

        self.ae(remembered(), ((120, 340), geometry))
        # only the position of the last OS window to be closed is remembered
        self.ae(remembered(others=True), (None, None))
        self.ae(remembered(enabled=False), (None, None))
        self.ae(remembered(wayland=True), (None, None))
        self.ae(remembered(is_layer_shell=True), (None, None))

    def test_remembering_window_state(self) -> None:
        from kitty.boss import Boss

        def remembered(was_maximized: bool = False, was_fullscreen: bool = False, is_layer_shell: bool = False) -> Any:
            self.set_options()
            boss = SimpleNamespace(cached_values={}, os_window_map={1: None}, window_id_map={}, os_window_death_actions={})
            with patch('kitty.boss.cocoa_set_menubar_title'):
                Boss.on_os_window_closed(cast(Any, boss), 1, 120, 340, 640, 400, was_maximized, was_fullscreen, is_layer_shell)
            return boss.cached_values.get('window-state')

        self.ae(remembered(), 'normal')
        self.ae(remembered(was_maximized=True), 'maximized')
        self.ae(remembered(was_fullscreen=True), 'fullscreen')
        # maximized before being made fullscreen
        self.ae(remembered(was_maximized=True, was_fullscreen=True), 'fullscreen')
        self.assertIsNone(remembered(was_fullscreen=True, is_layer_shell=True))

    def test_start_as_window_state(self) -> None:
        from kitty.cli import parse_args
        from kitty.cli_stub import CLIOptions
        from kitty.os_window_size import window_state_from_cli

        def state(*args: str) -> str | None:
            return window_state_from_cli(parse_args(args=list(args), result_class=CLIOptions)[0].start_as)

        self.assertIsNone(state())
        # an explicit normal must override the remembered and session states
        self.ae(state('--start-as=normal'), 'normal')
        self.ae(state('--start-as=fullscreen'), 'fullscreen')

    def test_session_os_window_geometry(self) -> None:
        from kitty.fast_data_types import WINDOW_FULLSCREEN, WINDOW_MAXIMIZED, WINDOW_NORMAL
        from kitty.tabs import os_window_geometry_as_session

        opts = self.set_options()
        first, second = parse_session('os_window_position -1200x80\nlaunch\nnew_os_window\nlaunch', opts)
        self.ae((first.os_window_position, second.os_window_position), ((-1200, 80), None))
        with self.assertRaises(ValueError):
            tuple(parse_session('os_window_position 100\nlaunch', opts))

        g = {'x': -1200, 'y': 80, 'width': 1180, 'height': 760, 'state': WINDOW_MAXIMIZED}
        lines = os_window_geometry_as_session(g)
        self.ae(lines, ['os_window_size 1180 760', 'os_window_position -1200x80', 'os_window_state maximized'])
        self.ae(os_window_geometry_as_session(g, include_position=False), [lines[0], lines[2]])
        (s,) = parse_session('\n'.join(lines + ['launch']), opts)
        size = WindowSizes(WindowSize(1180, 'px'), WindowSize(760, 'px'))
        self.ae((s.os_window_size, s.os_window_position, s.os_window_state), (size, (-1200, 80), 'maximized'))
        for state, name in ((WINDOW_FULLSCREEN, 'fullscreen'), (WINDOW_NORMAL, 'normal')):
            self.ae(os_window_geometry_as_session({**g, 'state': state})[-1], f'os_window_state {name}')

    def test_save_as_session_first_os_window(self) -> None:
        # Only the first OS window that has something to save is loaded into the
        # current OS window, the rest go into new OS windows
        from kitty.boss import Boss
        from kitty.session import default_save_as_session_opts

        def serialize(focused_os_window_id: int, *os_windows: list[str]) -> list[str]:
            def tab_manager(lines: list[str]) -> SimpleNamespace:
                def serialize_state_as_session(session_path: str, matched_windows: frozenset[object] | None, is_first: bool, ser_opts: object) -> list[str]:
                    return (lines if is_first else ['', '', 'new_os_window'] + lines) if lines else []

                return SimpleNamespace(serialize_state_as_session=serialize_state_as_session)

            boss = SimpleNamespace(os_window_map={i: tab_manager(lines) for i, lines in enumerate(os_windows, start=1)})
            with (
                patch('kitty.boss.current_focused_os_window_id', return_value=focused_os_window_id),
                patch('kitty.boss.last_focused_os_window_id', return_value=focused_os_window_id),
            ):
                return list(Boss.serialize_state_as_session(cast(Boss, boss), '', default_save_as_session_opts()))

        tab = ['', 'new_tab', 'launch']
        # The focused OS window is serialized last
        lines = serialize(2, [], tab)
        self.ae(lines, tab)
        self.ae(len(list(parse_session('\n'.join(lines), self.set_options()))), 1)
        self.ae(serialize(3, [], tab, tab), tab + ['', '', 'new_os_window'] + tab)
        self.ae(serialize(1, tab, []), tab)

    def test_save_as_session_focus_tab(self) -> None:
        from kitty.tabs import index_of_tab_to_focus_in_session as f

        # The active tab, as an index among the saved tabs, when it is saved
        self.ae(f(1, [5, 1, 2]), 1)
        # Otherwise the saved tab with the most recently focused saved window
        self.ae(f(-1, [1, 5, 2]), 1)
        self.ae(f(-1, [1, 5, 7]), 2)
        self.ae(f(-1, [0, 0]), 0)
        lines = ['', 'new_tab a', 'launch', '', 'new_tab b', 'launch', '', 'focus_tab 1']
        (s,) = parse_session('\n'.join(lines), self.set_options())
        self.ae((len(s.tabs), s.focus_tab_spec), (2, '1'))

    def test_save_as_session_nothing_to_save(self) -> None:
        boss = Mock(active_session='work')
        serialized: tuple[str, ...] = ('launch',)
        matched: tuple[str, ...] = ()
        boss.serialize_state_as_session.side_effect = lambda *a: iter(serialized)
        boss.match_windows.side_effect = lambda *a: iter(matched)

        def save(*args: str) -> None:
            for m in (boss.show_error, boss.match_windows, boss.get_save_filepath):
                m.reset_mock()
            save_as_session(boss, args)

        def assert_error(*fragments: str) -> None:
            self.ae(boss.show_error.call_count, 1)
            title, msg = boss.show_error.call_args.args
            self.ae(title, 'No windows to save')
            for frag in fragments:
                self.assertIn(frag, msg)

        match = '--match=title:^editor$'
        with TemporaryDirectory() as tmp:
            existing = Path(tmp, 'work.kitty-session')
            new = Path(tmp, 'new', 'work.kitty-session')
            with patch.dict('kitty.session.seen_session_paths', work=str(existing)):
                with self.subTest(destination='active session'):
                    save('--save-only', match, '.')
                    self.ae(existing.read_bytes(), b'launch')
                    boss.show_error.assert_not_called()
                with self.subTest(destination='prompt for path, windows closed before answer'):
                    save(match)
                    boss.get_save_filepath.assert_called_once()
                    callback = boss.get_save_filepath.call_args.args[1]
                    serialized = ()
                    callback(str(new))
                    self.assertFalse(new.parent.exists())
                    assert_error('No windows match: title:^editor$')
                with self.subTest(destination='active session, no windows match'):
                    save(match, '.')
                    self.ae(existing.read_bytes(), b'launch')
                    assert_error('No windows match: title:^editor$')
                    boss.match_windows.assert_called_with('title:^editor$')
                matched = ('window',)
                with self.subTest(destination='active session, matched windows not saveable'):
                    save(match, '.')
                    self.ae(existing.read_bytes(), b'launch')
                    assert_error('None of the matching windows')
                with self.subTest(destination='active session, no --match'):
                    save('--save-only', '.')
                    self.ae(existing.read_bytes(), b'launch')
                    assert_error('None of the windows')
                    boss.match_windows.assert_not_called()
                with self.subTest(destination='new file'):
                    save('--save-only', match, str(new))
                    self.assertFalse(new.parent.exists())
                    assert_error('None of the matching windows')
                with self.subTest(destination='prompt for path, nothing to save'):
                    save(match)
                    boss.get_save_filepath.assert_not_called()
                    assert_error('None of the matching windows')
        boss.edit_file.assert_not_called()

    def test_save_as_session_base_dir(self) -> None:
        boss = Mock()
        boss.serialize_state_as_session.side_effect = lambda *a: iter(('launch',))
        with TemporaryDirectory() as tmp:
            home, base = Path(tmp, 'home'), Path(tmp, 'base')
            with patch.dict(os.environ, HOME=str(home)):
                for path, expected in {
                    'a.kitty-session': base / 'a.kitty-session',
                    '~/b.kitty-session': home / 'b.kitty-session',
                    str(home / 'c.kitty-session'): home / 'c.kitty-session',
                }.items():
                    with self.subTest(path=path):
                        save_as_session(boss, ('--save-only', f'--base-dir={base}', path))
                        self.assertTrue(expected.is_file())
        boss.show_error.assert_not_called()

    def test_close_session_by_path(self) -> None:
        self.set_options({'confirm_os_window_close': (0, False)})
        window = SimpleNamespace(effective_session_name='work')
        boss = Mock(all_windows=(window,))
        boss.close_windows_with_confirmation_msg.return_value = '', 0
        with TemporaryDirectory() as tmp, patch.dict(os.environ, HOME=tmp), patch('kitty.session.config_dir', os.path.join(tmp, 'config')):
            for session_path, spec in (
                (os.path.join(tmp, 'work.kitty-session'), os.path.join(tmp, 'work.kitty-session')),
                (os.path.join(tmp, 'work.kitty-session'), '~/work.kitty-session'),
                (os.path.join(tmp, 'config', 'sessions', 'work.kitty-session'), 'sessions/work.kitty-session'),
            ):
                with self.subTest(spec=spec), patch.dict('kitty.session.seen_session_paths', {'work': session_path}, clear=True):
                    boss.close_windows_no_confirm.reset_mock()
                    close_session_with_confirm(boss, (spec,))
                    boss.close_windows_no_confirm.assert_called_once_with((window,))
            with patch.dict('kitty.session.seen_session_paths', clear=True):
                boss.close_windows_no_confirm.reset_mock()
                close_session_with_confirm(boss, ('~/other.kitty-session',))
                boss.close_windows_no_confirm.assert_not_called()
                boss.ring_bell_if_allowed.assert_called_once()

    def test_close_tab_with_session_filter(self) -> None:
        from weakref import WeakValueDictionary

        from kitty.boss import Boss
        from kitty.cli_stub import CLIOptions
        from kitty.layout.interface import create_layout_object_for
        from kitty.tabs import TabManager

        self.set_options({'tab_bar_filter': 'session:.', 'tab_switch_strategy': 'previous'})
        args = CLIOptions()
        args.directory = ''
        tm = TabManager(1, args, '', '')
        boss = Boss.__new__(Boss)
        boss.os_window_map = {1: tm}
        boss.window_id_map = WeakValueDictionary()
        with (
            patch('kitty.boss.current_os_window', return_value=1),
            patch('kitty.tabs.get_boss', return_value=boss),
            patch('kitty.tabs.add_tab', side_effect=(1, 2, 3)),
            patch.object(tm, 'mark_tab_bar_dirty'),
            patch.dict(create_layout_object_for.cache, clear=True),
        ):
            sibling = tm.new_tab(empty_tab=True)
            sibling.created_in_session_name = 'work'
            other = tm.new_tab(empty_tab=True)
            other.created_in_session_name = 'elsewhere'
            closing = tm.new_tab(empty_tab=True)
            closing.created_in_session_name = 'work'
            self.ae(tm.active_tab_history[-1], other.id)
            tm.remove(closing)
            self.assertIs(tm.active_tab, sibling)

    def test_session_matching_includes_inherited_windows(self) -> None:
        # Windows created in no session belong to the session of their tab, except
        # for OS window docks, both when matching session: queries and when
        # saving with --match=session:.
        from functools import partial

        from kitty.boss import Boss
        from kitty.launch import LaunchSpec
        from kitty.tabs import Tab, TabManager
        from kitty.window import SerializedChild, Window

        class SessionWindow(SimpleNamespace):
            __hash__ = object.__hash__
            __eq__ = object.__eq__
            effective_session_name = Window.effective_session_name
            matches = Window.matches
            matches_query = Window.matches_query

        class Group(list[SessionWindow]):
            docks = floats = ()

            def __init__(self, window: SessionWindow) -> None:
                super().__init__([window])
                self.id = window.id

        class SessionBoss(SimpleNamespace):
            active_session = Boss.active_session
            match_windows = Boss.match_windows
            serialize_state_as_session = Boss.serialize_state_as_session

        opts = self.set_options()
        with TemporaryDirectory() as tmp:
            tab = SimpleNamespace(
                name='work',
                created_in_session_name='work',
                enabled_layouts=['tall'],
                _current_layout_name='tall',
                serialize_layout_state_for_session=dict,
            )
            windows = [
                SessionWindow(
                    id=wid,
                    created_in_session_name=session_name,
                    tabref=lambda: tab,
                    serialized_child=lambda ser_opts: SerializedChild(),
                    cwd_for_serialization=lambda serialized: tmp,
                    child=SimpleNamespace(remote_domain='', is_temporary=False),
                    last_focused_at=wid,
                    as_launch_command=Mock(return_value=['launch', '/bin/true', label]),
                )
                for wid, (label, session_name) in enumerate((('explicit', 'work'), ('inherited', ''), ('other', 'elsewhere'), ('os window dock', '')), 1)
            ]
            os_window_dock = windows[3]
            groups = [Group(w) for w in windows[:3]]
            tab.windows = fake_window_list(groups, active_group=groups[1], is_in_os_window_scope=lambda w: w is os_window_dock, has_tab_windows=True)
            tab.active_window = windows[1]
            tab.current_session_name = cast(property, Tab.current_session_name).__get__(tab)
            tab.serialize_state_as_session = partial(Tab.serialize_state_as_session, cast(Tab, tab))
            tm = SimpleNamespace(tabs=[tab], active_tab=tab, wm_class='', wm_name='', os_window_docks=(), os_window_floats=())
            tm.serialize_state_as_session = partial(TabManager.serialize_state_as_session, cast(TabManager, tm))
            boss = SessionBoss(
                active_tab=tab,
                os_window_map={1: tm},
                all_windows=windows,
                window_id_map={w.id: w for w in windows},
                show_error=Mock(),
            )
            self.ae(boss.active_session, 'work')
            self.ae([w.effective_session_name for w in windows], ['work', 'work', 'elsewhere', ''])

            def matched_ids(query: str) -> list[int]:
                return sorted(w.id for w in boss.match_windows(query))

            with patch('kitty.boss.most_recent_session', return_value='elsewhere'):
                for query, expected in (
                    ('session:.', [1, 2]),
                    ('session:~', [1, 2, 3]),
                    ('session:^work$', [1, 2]),
                    ('session:^$', [4]),
                    ('not session:.', [3, 4]),
                    ('session:. and id:2', [2]),
                ):
                    with self.subTest(query=query):
                        self.ae(matched_ids(query), expected)

            path = Path(tmp, 'work.kitty-session')
            with patch.dict('kitty.session.seen_session_paths', work=str(path)):
                for match, expected_labels in (
                    ('all', ['explicit', 'inherited', 'other']),
                    ('session:.', ['explicit', 'inherited']),
                    ('session:. and id:2', ['inherited']),
                ):
                    with self.subTest(match=match):
                        boss.show_error.reset_mock()
                        save_as_session(cast(Boss, boss), ('--save-only', f'--match={match}', '.'))
                        boss.show_error.assert_not_called()
                        (saved,) = parse_session(path.read_text(), opts, session_path=str(path))
                        self.ae([cast(LaunchSpec, w.launch_spec).args[-1] for w in saved.tabs[0].windows], expected_labels)

            # Windows that are already matched, as by kitten @ ls, are the only ones saved
            lines = boss.serialize_state_as_session(matched_windows=frozenset({windows[1]}))
            (saved,) = parse_session('\n'.join(lines), opts)
            self.ae([cast(LaunchSpec, w.launch_spec).args[-1] for w in saved.tabs[0].windows], ['inherited'])

    def test_save_as_session_preserves_literal_dollars(self) -> None:
        from functools import partial

        from kitty.boss import Boss
        from kitty.child import Child
        from kitty.launch import LaunchSpec, get_env
        from kitty.options.utils import DELETE_ENV_VAR
        from kitty.session import default_save_as_session_opts, save_as_session_part2
        from kitty.tabs import Tab, TabManager
        from kitty.utils import resolve_custom_file
        from kitty.window import EdgeWidths, Window, WindowCreationSpec

        opts = self.set_options()
        literal = 'literal $KITTY_SESSION_TEST ${KITTY_SESSION_TEST} $$'
        cmd = ['/bin/true', literal]
        # Watchers are stored as specified by the user, so $$ is a literal $
        watcher = '/watchers/w $$KITTY_SESSION_TEST.py'
        creation_spec = WindowCreationSpec(cmd=cmd, env=(('SESSION_VALUE', literal), ('SESSION_REMOVED', DELETE_ENV_VAR)), watchers=(watcher,))
        save_opts = default_save_as_session_opts()
        save_opts.save_only = True

        class Group(list[SimpleNamespace]):
            docks = floats = ()

            def __init__(self, window: SimpleNamespace) -> None:
                super().__init__([window])
                self.id = window.id

        def make_group(wid: int, path: Path) -> Group:
            w = SimpleNamespace(
                id=wid,
                os_window_id=0,
                tab_id=0,
                cwd_for_serialization=lambda serialized: str(path),
                child=SimpleNamespace(remote_domain='', is_temporary=False),
                last_focused_at=0,
                creation_spec=creation_spec,
                actions_on_close=(),
                actions_on_focus_change=(),
                actions_on_removal=(),
                allow_remote_control=False,
                remote_control_passwords=None,
                user_vars={'name': literal},
                override_title=literal,
                padding=EdgeWidths(),
                margin=EdgeWidths(),
            )
            w.serialized_child = partial(Window.serialized_child, cast(Window, w))
            w.as_launch_command = partial(Window.as_launch_command, cast(Window, w))
            return Group(w)

        with TemporaryDirectory() as tmp, patch.dict('os.environ', KITTY_SESSION_TEST='expanded'):
            base = Path(tmp).resolve()
            original = base / 'original'
            names = ('common ' + literal, 'override ' + literal, 'current', '~root')
            for name in names:
                (original / name).mkdir(parents=True)
            groups = [make_group(i, original / name) for i, name in enumerate(names, 1)]
            tab = SimpleNamespace(
                windows=fake_window_list(groups),
                enabled_layouts=['tall'],
                _current_layout_name='tall',
                name=literal,
                serialize_layout_state_for_session=dict,
            )
            tab.serialize_state_as_session = partial(Tab.serialize_state_as_session, cast(Tab, tab))
            tm = SimpleNamespace(tabs=[tab], active_tab=tab, wm_class=literal, wm_name=literal, os_window_docks=(), os_window_floats=())
            tm.serialize_state_as_session = partial(TabManager.serialize_state_as_session, cast(TabManager, tm))
            boss = SimpleNamespace(os_window_map={1: tm})
            boss.serialize_state_as_session = partial(Boss.serialize_state_as_session, cast(Boss, boss))
            logo_path = str(base / (literal + '.png'))
            filename = 'test.kitty-session'
            for relocatable in (False, True):
                with self.subTest(relocatable=relocatable):
                    save_opts.relocatable = relocatable
                    with patch('kitty.window.get_window_logo_settings_if_not_default', return_value=(logo_path, 1.0, (0.5,) * 4)):
                        save_as_session_part2(boss, save_opts, str(original / filename))
                    root = original
                    if relocatable:
                        root = original.rename(base / ('relocated ' + literal))
                    path = root / filename
                    (session,) = parse_session(path.read_text(), opts, session_path=str(path))
                    (saved_tab,) = session.tabs
                    self.ae((saved_tab.name, session.os_window_class, session.os_window_name), (literal, literal, literal))
                    self.ae(len(saved_tab.windows), len(names))
                    self.ae(saved_tab.cwd, str(root / names[0]))
                    for window, name in zip(saved_tab.windows, names):
                        spec = window.launch_spec
                        assert isinstance(spec, LaunchSpec)
                        self.ae(spec.args, cmd)
                        self.ae(spec.opts.window_title, literal)
                        self.ae(spec.opts.var, ['name=' + literal])
                        self.ae(resolve_custom_file(spec.opts.logo), logo_path)
                        self.ae([resolve_custom_file(x) for x in spec.opts.watcher], ['/watchers/w $KITTY_SESSION_TEST.py'])
                        # Tab._startup() launches session windows without expanding the cwd again
                        child = Child(spec.args, spec.opts.cwd, env=get_env(spec.opts), expand_cwd=False)
                        self.ae((child.cwd, child.env['SESSION_VALUE']), (str(root / name), literal))
                        # --env=NAME removes the variable
                        self.assertIs(child.env['SESSION_REMOVED'], DELETE_ENV_VAR)

    def test_saved_session_hold_after_ssh(self) -> None:
        from kitty.launch import LaunchSpec, launch
        from kitty.session import default_save_as_session_opts, session_launch_line
        from kitty.window import EdgeWidths, SerializedChild, Window, WindowCreationSpec

        opts = self.set_options()
        window = SimpleNamespace(
            id=1,
            os_window_id=0,
            tab_id=0,
            creation_spec=WindowCreationSpec(hold=True, hold_after_ssh=True),
            child=SimpleNamespace(remote_domain='', is_temporary=False),
            actions_on_close=(),
            actions_on_focus_change=(),
            actions_on_removal=(),
            allow_remote_control=False,
            remote_control_passwords=None,
            user_vars={},
            override_title='',
            padding=EdgeWidths(),
            margin=EdgeWidths(),
        )
        boss = SimpleNamespace(active_window_for_cwd=None, active_window=None, ensure_room_for_child=Mock())
        child_window = SimpleNamespace(creation_spec=None)
        tab = SimpleNamespace(active_window=None, new_window=Mock(return_value=child_window))

        def load(args: list[str]) -> None:
            (session,) = parse_session('cd /tmp\n' + session_launch_line(args), opts)
            spec = cast(LaunchSpec, session.tabs[0].windows[0].launch_spec)
            tab.new_window.reset_mock()
            q = session.tabs[0].windows[0].domain_window
            self.assertIs(launch(boss, spec.opts, spec.args, target_tab=tab, force_target_tab=True, domain_window=q), child_window)

        for cwd in ('', '/var/tmp'):
            with self.subTest(cwd=cwd):
                saved = Window.as_launch_command(cast(Window, window), default_save_as_session_opts(), cwd, serialized=SerializedChild(cmd=('/bin/true',)))
                self.assertNotIn('--hold-after-ssh', saved)
                for args in (saved, [*saved[:2], '--hold-after-ssh', *saved[2:]]):
                    load(args)
                    kw = tab.new_window.call_args.kwargs
                    self.ae((kw['cwd'], kw['hold'], kw['hold_after_ssh']), (cwd or '/tmp', True, False))
        load(['launch', '--cwd=current', '--hold-after-ssh', '/bin/true'])
        self.assertTrue(tab.new_window.call_args.kwargs['hold_after_ssh'])
        with self.assertRaisesRegex(ValueError, '--hold-after-ssh can only be supplied'):
            load(['launch', '--cwd=/tmp', '--hold-after-ssh', '/bin/true'])

        # domains
        def domain_for(*args: str) -> str:
            load(['launch', *args])
            return cast(str, tab.new_window.call_args.kwargs['domain'])

        def domain_window() -> tuple[str, str]:
            return tuple(tab.new_window.call_args.kwargs['domain_window'])

        window.creation_spec = WindowCreationSpec(domain='local:a')
        window.child = SimpleNamespace(remote_domain='', is_temporary=False, domain_address='local:a', domain_group='mail', uid_in_domain='ABC')
        saved = Window.as_launch_command(cast(Window, window), default_save_as_session_opts(), '', serialized=SerializedChild())[1:]
        self.ae(domain_for(*saved), 'local:a')
        self.ae(domain_window(), ('mail', 'ABC'))
        opts.domains_conf = DomainsConf({'name': 'local:b'})
        self.ae(domain_for('--domain=name'), 'local:b')
        self.ae(domain_for('--domain=.'), '')
        source = SimpleNamespace(id=1, effective_session_name='', child=SimpleNamespace(remote_domain='', domain_address='local:src', domain_group='mail'))
        boss.active_window_for_cwd = source
        self.ae(domain_for('--domain=.'), 'local:src')
        self.ae(domain_window(), ('mail', ''))
        self.ae(domain_for('--domain=name'), 'local:b')
        self.ae(domain_window(), ('', ''))
        self.ae(domain_for('--cwd=current'), 'local:src')
        self.ae(domain_for('--cwd=current', '--domain=!'), '')
        self.ae(domain_for('--cwd=/'), '')
        with self.assertRaises(ValueError):
            load(['launch', '--domain=unknown'])

        def domains_in(text: str) -> list[tuple[str, str]]:
            return [
                (getattr(w.launch_spec, 'opts', SimpleNamespace(domain='')).domain or '', w.domain_window.group)
                for s in parse_session(text, opts)
                for t in s.tabs
                for w in t.windows
            ]

        self.ae(
            domains_in('launch\ndomain name\nlaunch\nlaunch --domain=!\ndomain "local:a b" "my mail"\nlaunch\ndomain !\nlaunch\nnew_tab\nlaunch'),
            [('', ''), ('local:b', ''), ('!', ''), ('local:a b', 'my mail'), ('', ''), ('', '')],
        )
        # the window that is created when there are none
        self.ae(domains_in('new_tab x\ndomain local: mail'), [('local:', 'mail')])
        # the domain given to +connect applies to everything for which the file does not say otherwise
        text = 'launch\nlaunch --domain=!\ndomain !\nlaunch\nnew_tab\nlaunch\nnew_os_window\nlaunch\nnew_tab empty'
        found = [
            [(getattr(w.launch_spec, 'opts', SimpleNamespace(domain='')).domain or '', w.domain_window.group) for t in s.tabs for w in t.windows]
            for s in parse_session(text, opts, default_domain=('local:d', 'g'))
        ]
        self.ae(found, [[('local:d', 'g'), ('!', ''), ('', ''), ('local:d', 'g')], [('local:d', 'g'), ('local:d', 'g')]])
        self.ae(domains_in('domain local: mail\nnew_os_window\nlayout tall'), [('local:', 'mail'), ('', '')])
        (session,) = parse_session('cd /tmp\ndomain local:', opts)
        self.ae(cast(LaunchSpec, session.tabs[0].windows[0].launch_spec).opts.cwd, '/tmp')
        # paths are not those of the other computer
        (session,) = parse_session('cd /tmp\ndomain "ssh://h/x -p 1"\nlaunch\nlaunch --cwd=dir', opts)
        specs = [cast(LaunchSpec, w.launch_spec).opts for w in session.tabs[0].windows]
        self.ae([(s.domain, s.cwd) for s in specs], [('ssh://h/x -p 1', None), ('ssh://h/x -p 1', 'dir')])
        # these are run on this computer
        (session,) = parse_session('cd /tmp\ndomain ssh://h\nlaunch --type=background', opts)
        self.ae(session.tabs[0].windows[0].launch_spec.opts.cwd, '/tmp')
        for bad in ('unknown', '.', 'local: a b', 'ssh:'):
            with self.assertRaises(ValueError, msg=bad):
                domains_in(f'domain {bad}\nlaunch')

    def test_session_cwd_resolution(self) -> None:
        from kitty.child import Child
        from kitty.launch import LaunchSpec

        opts = self.set_options()
        with TemporaryDirectory() as tmp, patch.dict('os.environ', KITTY_SESSION_TEST='expanded'):
            base = Path(tmp).resolve()
            path = base / 'test.kitty-session'
            text = (
                'cd tab$$KITTY_SESSION_TEST\nlaunch\nlaunch --cwd=win$KITTY_SESSION_TEST\nlaunch --cwd=~\nlaunch --cwd=current\n'
                'launch --cwd=/abs$$KITTY_SESSION_TEST\n'
            )
            (session,) = parse_session(text, opts, session_path=str(path))
            (tab,) = session.tabs
            self.ae(tab.cwd, str(base / 'tab$KITTY_SESSION_TEST'))
            cwds = []
            for w in tab.windows:
                assert isinstance(w.launch_spec, LaunchSpec)
                cwds.append(w.launch_spec.opts.cwd)
            self.ae(cwds, [tab.cwd, str(base / 'winexpanded'), os.path.expanduser('~'), 'current', '/abs$KITTY_SESSION_TEST'])
            # Other callers still get their cwd expanded by Child
            self.ae(Child(['/bin/true'], str(base / '$KITTY_SESSION_TEST')).cwd, str(base / 'expanded'))
            self.ae(Child(['/bin/true'], str(base / '$KITTY_SESSION_TEST'), expand_cwd=False).cwd, str(base / '$KITTY_SESSION_TEST'))

    def test_session_cwd_is_not_expanded_again(self) -> None:
        from kitty.launch import launch, parse_launch_args
        from kitty.session import Tab as SessionTab
        from kitty.session import WindowSpec
        from kitty.tabs import Tab

        self.set_options()
        # Tab._startup() launches session windows without expanding the cwd
        session_tab = SimpleNamespace(windows=[WindowSpec(parse_launch_args([]))], active_window_idx=0, layout_state=None)
        stub = SimpleNamespace(created_in_session_name='')
        with patch('kitty.tabs.get_boss'), patch('kitty.launch.launch', return_value=None) as launch_mock:
            Tab._startup(cast(Tab, stub), cast(SessionTab, session_tab))
        self.ae(launch_mock.call_args.kwargs['expand_cwd'], False)
        # launch() passes it on
        boss = SimpleNamespace(active_window=None)
        with patch('kitty.launch._launch', return_value=None) as _launch_mock:
            launch(cast(Any, boss), cast(Any, SimpleNamespace(keep_focus=False)), [], expand_cwd=False)
        self.ae(_launch_mock.call_args.args[-1], False)

        # Tab.launch_child() decides whether Child expands the cwd
        def child_kwargs(tab_cwd_is_expanded: bool, **kw: Any) -> tuple[str, bool]:
            stub = SimpleNamespace(cwd='/tab$X', cwd_is_expanded=tab_cwd_is_expanded, os_window_id=0, args=SimpleNamespace(args=()))
            with patch('kitty.tabs.Child') as child_mock, patch('kitty.tabs.platform_window_id', return_value=None):
                Tab.launch_child(cast(Tab, stub), cmd=kw.pop('cmd', ['/bin/true']), **kw)
            return child_mock.call_args.args[1], child_mock.call_args.kwargs['expand_cwd']

        self.ae(child_kwargs(False, cwd='/w$X'), ('/w$X', True))
        self.ae(child_kwargs(True, cwd='/w$X', expand_cwd=False), ('/w$X', False))
        self.ae(child_kwargs(True), ('/tab$X', False))
        self.ae(child_kwargs(False), ('/tab$X', True))
        with TemporaryDirectory() as tmp:
            d = os.path.join(tmp, 'd$X')
            os.mkdir(d)
            self.ae(child_kwargs(False, cmd=[d]), (d, False))

    def test_save_as_session_cwd(self) -> None:
        # The saved cwd must be that of the program the session restarts: the
        # process the window was created with, unless the foreground process
        # itself is restarted
        from functools import partial

        from kitty.session import default_save_as_session_opts
        from kitty.window import SerializedChild, Window, WindowCreationSpec

        self.set_options()
        root_cwd, reported_cwd, fg_cwd = '/root/cwd', '/reported/cwd', '/fg/cwd'
        root_pid, fg_pid = 1, 2
        typed_cmd = '(cd /tmp && sleep 600)'

        def make_window(
            at_prompt: bool = False,
            root_in_fg: bool = False,
            last_cmd_cmdline: str = '',
            cmd: list[str] | None = None,
            remote: bool = False,
            has_root_cwd: bool = True,
        ) -> SimpleNamespace:
            pid_for_cwd = root_pid if root_in_fg else fg_pid
            child = SimpleNamespace(
                root_pid=root_pid,
                pid_for_cwd=pid_for_cwd,
                cwd='/initial/cwd',
                current_cwd=root_cwd if has_root_cwd else None,
                cmdline_of_pid=lambda pid: ['/bin/sleep', '600'],
                get_foreground_cwd=lambda oldest=False: root_cwd if root_in_fg else fg_cwd,
            )
            w = SimpleNamespace(
                id=1,
                child=child,
                at_prompt=at_prompt,
                last_cmd_cmdline=last_cmd_cmdline,
                creation_spec=WindowCreationSpec(cmd=cmd),
                # programs run by the shell can report a cwd different from the shell's
                screen=SimpleNamespace(last_reported_cwd=b'file://' + reported_cwd.encode()),
                child_is_remote=remote,
                root_in_foreground_processes=root_in_fg,
                ssh_kitten_cmdline=list,
            )
            for name in ('serialized_child', 'cwd_for_serialization', 'get_cwd_of_child', 'get_cwd_of_root_child'):
                setattr(w, name, partial(getattr(Window, name), cast(Window, w)))
            return w

        for use_foreground_process in (False, True):
            ser_opts = default_save_as_session_opts()
            ser_opts.use_foreground_process = use_foreground_process
            fg_cmd: list[str] | str = ['/bin/sleep', '600'] if use_foreground_process else ''
            for window_kw, expected_cwd, expected_startup_cmd in (
                # shell at its prompt
                ({'at_prompt': True, 'root_in_fg': True}, reported_cwd, ''),
                # nested shell at its prompt
                ({'at_prompt': True}, reported_cwd, ''),
                # shell without shell integration
                ({'root_in_fg': True}, reported_cwd, ''),
                # shell running a command, only re-run as typed with use_foreground_process
                ({'last_cmd_cmdline': typed_cmd}, root_cwd, typed_cmd if use_foreground_process else ''),
                # shell running a command it did not report, re-run as the foreground process
                ({}, fg_cwd if use_foreground_process else root_cwd, fg_cmd),
                ({'has_root_cwd': False}, fg_cwd, fg_cmd),
                # remote shells report remote cwds
                ({'at_prompt': True, 'remote': True}, root_cwd, ''),
                # windows created with a command other than the default shell restart that command
                ({'cmd': ['/bin/other-shell'], 'last_cmd_cmdline': typed_cmd}, root_cwd, ''),
                ({'cmd': ['/bin/other-shell'], 'at_prompt': True}, reported_cwd, ''),
            ):
                with self.subTest(use_foreground_process=use_foreground_process, **window_kw):
                    w = make_window(**window_kw)
                    sc = w.serialized_child(ser_opts)
                    self.assertIsInstance(sc, SerializedChild)
                    self.ae(sc.cmd_at_shell_startup, expected_startup_cmd)
                    self.ae(w.cwd_for_serialization(sc), expected_cwd)

    def test_save_as_session_line_injection(self) -> None:
        # Values such as the cwd reported via OSC 7 or user vars are under the
        # control of programs running in the window and must not be able to
        # inject lines into the session file
        from urllib.parse import quote

        from kitty.session import default_save_as_session_opts, session_launch_line, session_line_break_pat
        from kitty.tabs import Tab
        from kitty.utils import path_from_osc7_url
        from kitty.window import SerializedChild

        breaks = {chr(c) for c in range(0x110000) if len(f'a{chr(c)}b'.splitlines()) > 1}
        self.ae(breaks, {chr(c) for c in range(0x110000) if session_line_break_pat.search(chr(c))})
        opts = self.set_options()
        for args in (['launch', 'a b', "it's"], ['launch', "a\nb'c\\d e\x85f\x1b", '$HOME']):
            line = session_launch_line(args)
            self.ae(line.splitlines(), [line])
            (s,) = parse_session(line, opts)
            self.ae(s.tabs[-1].windows[-1].launch_spec.args, args[1:])

        injected = '\nlaunch --type=background touch /tmp/pwned\n#'
        evil_cwd = path_from_osc7_url('file://host/tmp/x' + quote(injected))
        evil_var = 'k=a launch --type=background touch /tmp/pwned'

        class Group(list[SimpleNamespace]):
            def __init__(self, gid: int, *cwds: str):
                super().__init__(
                    SimpleNamespace(
                        id=gid * 10 + i,
                        serialized_child=lambda ser_opts: SerializedChild(),
                        cwd_for_serialization=lambda serialized, cwd=cwd: cwd,
                        child=SimpleNamespace(remote_domain='', is_temporary=False),
                        as_launch_command=lambda ser_opts, cwd, **kw: ['launch'] + ([f'--cwd={cwd}'] if cwd else []) + [f'--var={evil_var}'],
                    )
                    for i, cwd in enumerate(cwds)
                )
                self.id, self.docks, self.floats = gid, (), ()

        groups = [Group(1, evil_cwd, evil_cwd), Group(2, '/home')]
        tab = SimpleNamespace(
            windows=fake_window_list(groups),
            enabled_layouts=['tall'],
            _current_layout_name='tall',
            name='name' + injected,
            serialize_layout_state_for_session=dict,
        )
        lines = Tab.serialize_state_as_session(cast(Tab, tab), '', None, default_save_as_session_opts())
        text = '\n'.join(lines)
        self.ae(text.splitlines(), lines)
        self.ae(sum(1 for x in lines if x.startswith('launch')), 3)
        (s,) = parse_session(text, opts)
        (t,) = s.tabs
        self.ae(t.cwd, '/home')
        self.ae([w.launch_spec.opts.cwd for w in t.windows], [evil_cwd, evil_cwd, '/home'])
        self.ae({tuple(w.launch_spec.opts.var) for w in t.windows}, {(evil_var,)})
        self.ae({w.launch_spec.opts.type for w in t.windows}, {'window'})
        # directories on other computers are never those of the tab
        remote = Group(3, '/r', '/r', '/home')
        for w in remote:
            w.child.remote_domain = 'ssh://h'
        groups.append(remote)
        lines = Tab.serialize_state_as_session(cast(Tab, tab), '/', None, default_save_as_session_opts())
        self.assertIn('cd /home', lines)
        self.ae([x.split()[1] for x in lines if x.startswith('launch')][-3:], ['--cwd=/r', '--cwd=/r', '--cwd=/home'])

    def test_scrollback_for_restore(self) -> None:
        from kitty.logout_session import sanitize_restored_output, scrollback_for_restore
        from kitty.window import as_text

        def restore(data: bytes, cols: int = 10, lines: int = 4, scrollback: int = 20) -> Screen:
            s = self.create_screen(cols=cols, lines=lines, scrollback=scrollback)
            s.restore_scrollback(sanitize_restored_output(data.decode()).encode())
            return s

        def text(s: Screen) -> list[str]:
            return as_text(s, add_history=True).rstrip('\n').splitlines()

        src = self.create_screen(cols=10, lines=4, scrollback=20)
        parse_bytes(
            src, b''.join(b'line %d\r\n' % i for i in range(8)) + b'\x1b[31mred\x1b[m 0123456789abcdef\r\n\x1b]8;;https://x.org\x1b\\link\x1b]8;;\x1b\\'
        )
        expected, expected_ansi = text(src), as_text(src, as_ansi=True, add_history=True).rstrip('\n')
        # Output on the alternate screen, such as from a full screen program, is not restored
        parse_bytes(src, b'\x1b[?1049hfull screen program')
        data = scrollback_for_restore(src)
        self.assertNotIn(b'full screen program', data)
        self.assertFalse(data.endswith(b'\r\n'))
        same_width = restore(data)
        self.ae(text(same_width), expected)
        self.ae(as_text(same_width, as_ansi=True, add_history=True).rstrip('\n'), expected_ansi)
        # Wrapped lines are re-wrapped to the width of the new screen
        wider = restore(data, cols=30)
        self.ae(text(wider)[-2:], ['red 0123456789abcdef', 'link'])
        self.assertTrue(any(url.endswith('https://x.org') for url, hyperlink_id in wider.hyperlinks_as_set()))

        # The scrollback pager history is not saved, so at most scrollback + lines lines are restored
        src = self.create_screen(cols=10, lines=4, scrollback=5)
        parse_bytes(src, b'\r\n'.join(b'%d' % i for i in range(30)))
        self.ae(text(restore(scrollback_for_restore(src), scrollback=50)), [str(i) for i in range(21, 30)])

        # The shell prompt the cursor is at is not restored, since the restored shell shows a new one
        def restored_lines(data: bytes, lines: int = 6) -> list[str]:
            src = self.create_screen(cols=20, lines=lines, scrollback=50)
            parse_bytes(src, data)
            return text(restore(scrollback_for_restore(src), cols=20, lines=lines, scrollback=50))

        prompt, output = b'\x1b]133;A\x07', b'\x1b]133;C\x07'
        self.ae(restored_lines(prompt + b'$ ls\r\n' + output + b'a\r\nb\r\n' + prompt + b'$ partial'), ['$ ls', 'a', 'b'])
        two_line_prompt = prompt + b'~/project on main\r\n$ '
        self.ae(restored_lines(two_line_prompt + b'ls\r\n' + output + b'a\r\n' + two_line_prompt), ['~/project on main', '$ ls', 'a'])
        many = b''.join(b'%d\r\n' % i for i in range(10))
        self.ae(restored_lines(prompt + b'$ seq\r\n' + output + many + prompt + b'$ ', lines=4), ['$ seq'] + [str(i) for i in range(10)])
        # A running command is restored with all its output
        self.ae(restored_lines(prompt + b'$ tail -f log\r\n' + output + b'a\r\nb'), ['$ tail -f log', 'a', 'b'])

        # Lines with only sized text are not blank
        self.ae(restored_lines(b'a\r\n\x1b]66;w=2;b\a\x1b]8;;http://a.b\x1b\\\x1b]66;w=2;c\a\x1b]8;;\x1b\\\r\n'), ['a', 'bc'])
        # Shell integration marks are not restored, so restored output is not treated as the output of a command
        src = self.create_screen(cols=20, lines=6, scrollback=50)
        parse_bytes(src, prompt + b'$ ls\r\n' + output + b'a\r\n' + prompt + b'$ ')
        data = scrollback_for_restore(src)
        self.assertIn(b'\x1b]133;C', data)
        self.assertNotIn('\x1b]133;', sanitize_restored_output(data.decode()))

        # Bidi text is restored with the controls it was written under, which are left at their defaults
        src = self.create_screen(cols=10, lines=4, scrollback=20)
        parse_bytes(src, '\x1b[8h\x1b[?2501h\x1b[2 kabc אבג 12 abcdefgh\r\n\x1b[8lplain\r\n'.encode())
        data = scrollback_for_restore(src)
        restored = restore(data)
        self.ae(as_text(restored, as_ansi=True, add_history=True), as_text(src, as_ansi=True, add_history=True))
        self.ae([restored.test_bidi_line_record(y) for y in range(4)], [src.test_bidi_line_record(y) for y in range(4)])
        # a paragraph cut by the removal of the prompt it ends in
        src = self.create_screen(cols=10, lines=6, scrollback=20)
        parse_bytes(src, ('\x1b[8h\x1b[?2501h\x1b[2 k' + 'אבג' * 3 + 'ab\x1b]133;A\x07$ \x1b[8l').encode())
        data = scrollback_for_restore(src)
        self.ae(data.decode(), '\x1b[m\x1b[m\x1b[8h\x1b[?2501h\x1b[2 k' + 'אבג' * 3 + 'a\x1b[8l\x1b[?2501l\x1b[0 k')
        restored = restore(data)
        self.ae(restored.test_bidi_line_record(0), (1, True, True))
        parse_bytes(restored, b'\r\nx')
        self.ae(restored.test_bidi_line_record(1), (0, False, False))

        # Output larger than the parser buffer
        big = self.create_screen(cols=80, lines=4, scrollback=20)
        big.restore_scrollback(b''.join(b'%05d %s\r\n' % (i, b'x' * 70) for i in range(16000)))
        self.ae(text(big)[-1], '15999 ' + 'x' * 70)

        # Restoring scrollback while the child is writing to the screen raises instead of crashing
        s = self.create_screen()
        s.test_create_write_buffer()
        with self.assertRaises(RuntimeError):
            s.restore_scrollback(b'x')

    def test_sanitize_restored_output(self) -> None:
        from kitty.logout_session import sanitize_restored_output as s

        sgr, link, link_end, sized = '\x1b[1;38:2:1:2:3m', '\x1b]8;id=1;https://x.org\x1b\\', '\x1b]8;;\x07', '\x1b]66;s=2;big\x1b\\'
        text = f'{sgr}bold\x1b[m {link}link{link_end} {sized}\ttab\r\n'
        self.ae(s(text), text)
        for unsafe, expected in (
            ('\x1b]52;c;aGVsbG8=\x07', 'ab'),
            ('\x1b]133;A\x1b\\', 'ab'),
            ('\x1b]99;;notification\x1b\\', 'ab'),
            ('\x1bP@kitty-cmd{"cmd":"ls"}\x1b\\', 'ab'),
            ('\x1b_Gf=100;AAAA\x1b\\', 'ab'),
            ('\x1b[2J', 'ab'),
            ('\x1b[?1049h', 'ab'),
            ('\x1bc', 'ab'),
            ('\x07\x08\x0c', 'ab'),
            ('\x1b', 'a'),  # ESC followed by a character is an escape code
            ('\x9b2J', 'a2Jb'),  # C1 control codes are removed, leaving harmless text
            ('\x1b]0;title', 'a'),  # an unterminated OSC consumes the rest of the text
        ):
            with self.subTest(unsafe=unsafe):
                self.ae(s(f'a{unsafe}b'), expected)

    def test_logout_snapshots(self) -> None:
        from .crypto import is_rlimit_memlock_too_low

        if is_rlimit_memlock_too_low():
            self.skipTest('RLIMIT_MEMLOCK is too low')
        import json
        import os
        import shlex
        import shutil
        import stat
        import tempfile
        import time
        from unittest.mock import patch

        from kitty.constants import unserialize_launch_flag
        from kitty.fast_data_types import Secret
        from kitty.logout_session import (
            LOGOUT_CONFIRMATION_TIMEOUT,
            ProcessState,
            claim_snapshots,
            delete_snapshot,
            finish_restore,
            is_logout_in_progress,
            load_snapshot,
            lock_snapshot_for_saver,
            new_key_id,
            read_key_id,
            release_saver_lock,
            remove_all_snapshots,
            remove_orphaned_keys,
            remove_stale_snapshots,
            restore_snapshots,
            save_snapshot,
        )
        from kitty.utils import log_error

        class FakeKeyStore:
            def __init__(self) -> None:
                self.keys: dict[str, Secret] = {}
                self.fail = False

            def store(self, key_id: str, key: Secret) -> None:
                if self.fail:
                    raise OSError('User interaction is not allowed')
                self.keys[key_id] = key

            def read(self, key_id: str) -> Secret | None:
                if self.fail:
                    raise OSError('User interaction is not allowed')
                return self.keys.get(key_id)

            def delete(self, key_id: str) -> None:
                self.keys.pop(key_id, None)

            def list_ids(self) -> list[str]:
                if self.fail:
                    raise OSError('User interaction is not allowed')
                return list(self.keys)

        errors: list[str] = []
        log_error.redirect = errors.append
        self.addCleanup(delattr, log_error, 'redirect')
        opts = self.set_options()
        tdir = tempfile.mkdtemp()
        self.addCleanup(shutil.rmtree, tdir, True)
        base = os.path.join(tdir, 'saved-at-logout')
        state = ProcessState(('--config', 'other.conf'), tdir, {'SECRET_VAR': 'value'}, 0)
        session = shlex.join(['launch', unserialize_launch_flag + json.dumps({'id': 7})])
        ks = FakeKeyStore()

        def save(pid: int, argv: tuple[str, ...] = state.argv) -> str:
            return save_snapshot(base, pid, session, {7: b'\x1b]52;c;eA==\x07seven', 8: b'eight'}, state._replace(argv=argv), ks)

        def mode(path: str) -> int:
            return stat.S_IMODE(os.stat(path).st_mode)

        def raw(path: str, name: str) -> bytes:
            with open(os.path.join(path, name), 'rb') as f:
                return f.read()

        # The saved state is readable only by the user and is encrypted with a key in the key store
        path = save(11)
        self.ae((mode(base), mode(path), mode(os.path.join(path, 'scrollback', '7')), mode(os.path.join(path, 'process.json'))), (0o700, 0o700, 0o600, 0o600))
        self.ae(list(ks.keys), [read_key_id(path)])
        for name, plaintext in (('process.json', b'SECRET_VAR'), ('session.kitty-session', b'launch'), ('scrollback/7', b'seven')):
            self.assertNotIn(plaintext, raw(path, name))
        # Snapshots from before this instance was started are from an earlier logout and were never restored, their keys are deleted
        stale = save(10)
        day_ago = time.time() - 86400
        os.utime(stale, (day_ago, day_ago))
        remove_stale_snapshots(base, time.time() - 3600, ks)
        self.ae((os.listdir(base), list(ks.keys)), (['11'], [read_key_id(path)]))
        # Nothing is saved if the key cannot be stored, for example because the keychain needs user interaction
        ks.fail = True
        with self.assertRaises(OSError):
            save(12)
        ks.fail = False
        self.ae(os.listdir(base), ['11'])

        # Snapshots claimed by a running kitty instance are not claimed again, but those claimed by an instance that died are
        alive = {99}
        os.rename(path, os.path.join(base, '11.claimed-by-99'))
        self.ae(claim_snapshots(base, 1, ks, alive.__contains__), [])
        alive.clear()
        (snapshot,) = claim_snapshots(base, 1, ks, alive.__contains__)
        self.ae((snapshot.path, snapshot.process_state[:3]), (os.path.join(base, '11.claimed-by-1'), state[:3]))
        (s,) = load_snapshot(snapshot.path, opts, ks)
        # The scrollback is restored, without unsafe escape codes, followed by a line showing when it was saved
        restored = s.tabs[0].windows[0].restored_scrollback
        self.assertTrue(restored.startswith(b'seven\r\n'), restored)
        self.assertIn(b'Restored from', restored)
        # A snapshot that repeatedly fails to be restored, for example, because kitty crashes, is deleted, with its key
        self.ae(len(claim_snapshots(base, 2, ks, alive.__contains__)), 1)
        self.ae(claim_snapshots(base, 3, ks, alive.__contains__), [])
        self.ae((os.listdir(base), ks.keys), ([], {}))
        self.assertTrue(errors)

        # Snapshots that cannot be decrypted are deleted: key not in the keychain, keychain needs user interaction, modified or
        # swapped files
        def modify(path: str) -> None:
            data = bytearray(raw(path, 'process.json'))
            data[-1] ^= 1
            with open(os.path.join(path, 'process.json'), 'wb') as f:
                f.write(data)

        def swap(path: str) -> None:
            os.replace(os.path.join(path, 'session.kitty-session'), os.path.join(path, 'process.json'))

        for name, damage, num_errors in (
            ('missing key', lambda path: ks.keys.clear(), 1),
            # both reading the key and listing keys to remove orphans fail
            ('keychain needs interaction', lambda path: setattr(ks, 'fail', True), 2),
            ('modified', modify, 1),
            ('swapped', swap, 1),
        ):
            with self.subTest(name):
                errors.clear()
                damage(save(13))
                self.ae(claim_snapshots(base, 1, ks, alive.__contains__), [])
                ks.fail = False
                self.ae((os.listdir(base), len(errors)), ([], num_errors))

        # Keys of snapshots deleted by something other than kitty are deleted, but not the keys of existing snapshots or keys
        # not created by kitty
        path = save(15)
        orphan, foreign = new_key_id(), 'some-other-item'
        ks.keys[orphan] = ks.keys[foreign] = ks.keys[read_key_id(path)]
        remove_orphaned_keys(base, ks)
        self.ae(sorted(ks.keys), sorted((read_key_id(path), foreign)))
        # Orphans are removed when saving and claiming, and all keys when all snapshots are removed
        ks.keys[orphan] = ks.keys[foreign]
        remove_stale_snapshots(base, 0, ks)
        self.assertNotIn(orphan, ks.keys)
        ks.keys[orphan] = ks.keys[foreign]
        self.ae(len(claim_snapshots(base, 1, ks, alive.__contains__)), 1)
        self.assertNotIn(orphan, ks.keys)
        # Failing to list the keys is logged, not raised
        errors.clear()
        ks.fail = True
        remove_orphaned_keys(base, ks)
        ks.fail = False
        self.ae(len(errors), 1)
        shutil.rmtree(base)
        ks.keys.clear()

        # Files are bound to their names, so swapping the scrollback of two windows is detected
        path = save(14)
        os.rename(os.path.join(path, 'scrollback', '7'), os.path.join(path, 'scrollback', 'x'))
        os.rename(os.path.join(path, 'scrollback', '8'), os.path.join(path, 'scrollback', '7'))
        with self.assertRaises(Exception):
            load_snapshot(path, opts, ks)
        shutil.rmtree(base)
        ks.keys.clear()

        # The snapshot of a kitty instance that is still running, for example, because the logout was cancelled, is not claimed,
        # even if a process with its pid is running, since pids are reused
        import kitty.logout_session as ls

        path = save(16)
        lock_snapshot_for_saver(path)
        alive.add(16)
        self.ae(claim_snapshots(base, 1, ks, alive.__contains__), [])
        release_saver_lock(os.path.join(base, 'other'))
        self.ae(claim_snapshots(base, 1, ks, alive.__contains__), [])
        release_saver_lock(path)
        self.ae(len(claim_snapshots(base, 1, ks, alive.__contains__)), 1)
        alive.clear()
        # Deleting the snapshot of this instance, as when the logout is cancelled, releases its lock
        path = save(17)
        lock_snapshot_for_saver(path)
        delete_snapshot(path)
        self.assertIsNone(ls.saver_lock)
        shutil.rmtree(base)
        ks.keys.clear()

        # Without a key store, as on Linux, snapshots are not encrypted and are readable only by the user
        path = save_snapshot(base, 31, session, {7: b'seven'}, state, None)
        self.ae((read_key_id(path), mode(path), mode(os.path.join(path, 'process.json'))), ('', 0o700, 0o600))
        self.assertIn(b'SECRET_VAR', raw(path, 'process.json'))
        (snapshot,) = claim_snapshots(base, 1, None, alive.__contains__)
        self.ae(snapshot.process_state[:3], state[:3])
        (s,) = load_snapshot(snapshot.path, opts, None)
        self.assertTrue(s.tabs[0].windows[0].restored_scrollback.startswith(b'seven\r\n'))
        finish_restore(snapshot.path)
        # An encrypted snapshot cannot be read without a key store and an unencrypted one is not accepted when there is a key store
        errors.clear()
        save_snapshot(base, 32, session, {}, state, None)
        self.ae(claim_snapshots(base, 1, ks, alive.__contains__), [])
        save(33)
        self.ae(claim_snapshots(base, 1, None, alive.__contains__), [])
        self.ae((os.listdir(base), len(errors)), ([], 2))
        remove_orphaned_keys(base, ks)
        self.ae(ks.keys, {})
        shutil.rmtree(base)
        ks.keys.clear()

        # The snapshot of the kitty instance with the same command line is restored in this instance, others in new instances
        save(21, ('a',)), save(22, ('b',))
        started: list[str] = []
        with (
            patch('kitty.logout_session.snapshots_dir', return_value=base),
            patch('kitty.logout_session.get_key_store', return_value=ks),
            patch('kitty.logout_session.start_instance_for_snapshot', side_effect=lambda s: started.append(s.path)),
        ):
            r = restore_snapshots(opts, ('b',))
            assert r is not None
            self.ae((os.path.basename(r.path), len(r.sessions)), (f'22.claimed-by-{os.getpid()}', 1))
            self.ae([os.path.basename(x) for x in started], [f'21.claimed-by-{os.getpid()}'])
            # Snapshots and their keys are deleted only once they have been restored
            self.assertTrue(os.path.exists(r.path))
            self.ae(len(ks.keys), 2)
            finish_restore(r.path)
            self.ae((os.listdir(base), list(ks.keys)), ([os.path.basename(started[0])], [read_key_id(started[0])]))
            self.assertIsNone(restore_snapshots(opts, ('b',)))
            remove_all_snapshots()
            self.assertFalse(os.path.exists(base))
            self.ae(ks.keys, {})
            self.assertIsNone(restore_snapshots(opts, ('b',)))

        # On Linux, the snapshot is saved when the desktop portal says the session is about to end and is deleted if the logout is
        # cancelled
        from types import SimpleNamespace

        from kitty.boss import Boss
        from kitty.logout_session import DESKTOP_SESSION_ENDING, DESKTOP_SESSION_QUERY_END, DESKTOP_SESSION_RUNNING

        boss = SimpleNamespace(snapshot_saved_for_logout='', save_session_at_logout=lambda: save_snapshot(base, 41, session, {}, state, None))
        for new_state, expected in (
            (DESKTOP_SESSION_QUERY_END, ['41']),
            (DESKTOP_SESSION_RUNNING, []),
            (DESKTOP_SESSION_QUERY_END, ['41']),
            (DESKTOP_SESSION_ENDING, ['41']),
        ):
            Boss.on_desktop_session_state_changed(boss, new_state)  # type: ignore[arg-type]
            self.ae(os.listdir(base), expected)
        shutil.rmtree(base)

        # Restored instances get variables that refer to the login session, such as the display, from the current login session and
        # never get single use startup tokens
        from kitty.logout_session import environment_for_snapshot

        self.ae(
            environment_for_snapshot(
                {'HOME': '/h', 'WAYLAND_DISPLAY': 'wayland-1', 'XAUTHORITY': '/old', 'DISPLAY': ':1', 'XDG_ACTIVATION_TOKEN': 'x'},
                {'HOME': '/other', 'DISPLAY': ':0', 'XAUTHORITY': '/new', 'XDG_ACTIVATION_TOKEN': 'y'},
            ),
            {'HOME': '/h', 'DISPLAY': ':0', 'XAUTHORITY': '/new'},
        )

        # A quit confirmed long after the OS asked kitty to quit for a logout is an ordinary quit
        for requested_at, now, expected in ((-1, 10, False), (5, 10, True), (5, 6 + LOGOUT_CONFIRMATION_TIMEOUT, False)):
            with (
                patch('kitty.logout_session.application_logout_requested_at', return_value=requested_at),
                patch('kitty.logout_session.monotonic', return_value=now),
            ):
                self.ae(is_logout_in_progress(), expected)

    def test_moved_windows_and_tabs_keep_session(self) -> None:
        # Drives the real Boss move methods and Tab detach/attach/take over code over fake OS Windows
        from contextlib import nullcontext
        from itertools import count

        from kitty.boss import Boss
        from kitty.layout.interface import Tall
        from kitty.tabs import Tab
        from kitty.types import DockSpec
        from kitty.window import Window as RealWindow
        from kitty.window_list import WindowGroup, WindowList, reset_group_id_counter

        from .layout import Window as LayoutWindow
        from .layout import create_layout

        ids = count(1)

        class FakeWindow(LayoutWindow):
            effective_session_name = RealWindow.effective_session_name

            def __init__(self, session: str) -> None:
                super().__init__(next(ids))
                self.created_in_session_name = session
                self.tabref: Callable[[], FakeTab | None] = lambda: None

            def change_tab(self, tab: 'FakeTab') -> None:
                self.tabref = lambda: tab

        class FakeTab:
            name = cwd = ''
            cwd_is_expanded = False
            enabled_layouts, _last_used_layout, _current_layout_name = ['tall'], None, ''
            emptied_session_name, current_session_name = '', Tab.current_session_name

            def __init__(self, tm: 'FakeTabManager', session: str, *windows: FakeWindow) -> None:
                self.id, self.os_window_id, self.created_in_session_name = next(ids), tm.os_window_id, session
                self.tab_manager_ref = lambda: tm
                self.current_layout = create_layout(Tall)
                self.windows = WindowList(cast(Tab, self))
                real = 'remove_window detach_window _add_window _take_ownership_of_window attach_window attach_window_at_edge attach_windows set_active_window'
                for name in real.split():
                    setattr(self, name, getattr(Tab, name).__get__(self))
                for w in windows:
                    w.change_tab(self)
                    self._add_window(w)
                tm.tabs.append(self)

            def __len__(self) -> int:
                return len(self.windows)

            @property
            def active_window(self) -> FakeWindow | None:
                return cast('FakeWindow | None', self.windows.active_window)

            def __iter__(self) -> Iterator[FakeWindow]:
                return iter(cast(Iterator[FakeWindow], self.windows))

            def _add_window(self, w: FakeWindow) -> None:  # replaced by the real method
                pass

            def take_over_from(self, other: 'FakeTab') -> None:
                Tab.take_over_from(cast(Tab, self), cast(Tab, other))

            def mark_tab_bar_dirty(self) -> None:
                pass

            relayout = post_window_removal_update = active_window_changed = make_active = destroy = mark_tab_bar_dirty

        class FakeTabManager:
            def __init__(self, os_window_id: int, session: str = '') -> None:
                self.os_window_id, self.created_in_session_name = os_window_id, session
                self.tabs: list[FakeTab] = []

            def __len__(self) -> int:
                return len(self.tabs)

            def new_tab(self, empty_tab: bool = False, location: str = 'last', title: str = '') -> FakeTab:
                return FakeTab(self, '')

            def tab_at_location(self, location: str) -> FakeTab | None:
                return next((t for t in self.tabs if t.name == location), None)

            def remove(self, tab: FakeTab) -> None:
                self.tabs.remove(tab)

            def park_os_window_docks(self, tab: FakeTab) -> None:
                pass

            def sync_os_window_docks(self) -> None:
                pass

            def __iter__(self) -> Iterator[FakeTab]:
                return iter(self.tabs)

            update_tab_bar_data = mark_tab_bar_dirty = sync_os_window_docks

        class FakeBoss:
            shutting_down = False
            suppress_focus_change_events = nullcontext

            def __init__(self) -> None:
                self.os_window_map: dict[int, FakeTabManager] = {}
                real = '_move_window_to _move_tab_to _insert_window_in_direction _new_os_window_for_session _cleanup_tab_after_window_removal _set_session_of'
                for name in real.split():
                    setattr(self, name, getattr(Boss, name).__get__(self))

            def add_os_window(self) -> int:
                os_window_id = len(self.os_window_map) + 1
                self.os_window_map[os_window_id] = FakeTabManager(os_window_id)
                return os_window_id

            @property
            def all_tabs(self) -> Iterator[FakeTab]:
                for tm in self.os_window_map.values():
                    yield from tm.tabs

            @property
            def all_tab_managers(self) -> Iterator[FakeTabManager]:
                return iter(self.os_window_map.values())

            def mark_os_window_for_close(self, os_window_id: int) -> None:
                pass

        def world() -> tuple[FakeBoss, FakeWindow, FakeWindow, FakeTab, FakeTab]:
            # Tab a of session a has a window of no session and one of session b, next to it is tab other of session c,
            # tab b of session b is in another OS Window
            boss = FakeBoss()
            reset_group_id_counter()
            for os_window_id, session in ((1, 'a'), (2, 'b')):
                boss.os_window_map[os_window_id] = FakeTabManager(os_window_id, session)
            unnamed, from_b = FakeWindow(''), FakeWindow('b')
            tab_a = FakeTab(boss.os_window_map[1], 'a', unnamed, from_b, FakeWindow(''))
            FakeTab(boss.os_window_map[1], 'c', FakeWindow('')).name = 'other'
            tab_b = FakeTab(boss.os_window_map[2], 'b', FakeWindow('b'))
            return boss, unnamed, from_b, tab_a, tab_b

        def sessions(w: FakeWindow) -> tuple[str, str, str]:
            tab = w.tabref()
            assert tab is not None
            tm = tab.tab_manager_ref()
            return w.effective_session_name, tab.created_in_session_name, tm.created_in_session_name

        patches = (patch('kitty.tabs.detach_window'), patch('kitty.tabs.attach_window'), patch('kitty.boss.current_os_window', return_value=1))
        with patches[0], patches[1], patches[2], patch('kitty.tabs.remove_window'):
            # A tab emptied by its last window being closed or moved away, or by being moved itself, is still in the
            # session of that window while it is removed, even when the tab is in another session
            for how in ('close', 'move window', 'move tab'):
                boss = world()[0]
                last = FakeWindow('b')
                tab = FakeTab(boss.os_window_map[1], '', last)
                self.ae(tab.current_session_name, 'b', how)
                match how:
                    case 'close':
                        cast(Tab, tab).remove_window(cast(RealWindow, last))
                    case 'move window':
                        cast(Boss, boss)._move_window_to(cast(RealWindow, last), 'new')
                    case 'move tab':
                        cast(Boss, boss)._move_tab_to(cast(Tab, tab), 2)
                self.assertFalse(tab, how)
                self.ae(tab.current_session_name, 'b', how)

            # A window keeps its own session, which may be none, wherever it goes. New tabs and OS Windows made for it
            # belong to its effective session, a window of no session in an existing tab belongs to that tab's session.
            # (window, target_tab_id, target_os_window_id) -> (window session, its tab's session, its OS Window's session)
            for which, target_tab_id, target_os_window_id, expected in (
                ('unnamed', 'new', None, ('a', 'a', 'a')),
                ('from_b', 'new', None, ('b', 'b', 'a')),
                ('unnamed', 'left', None, ('a', 'a', 'a')),  # no tab there, so a new one
                ('unnamed', 'other', None, ('c', 'c', 'a')),  # the existing tab there
                ('from_b', 'other', None, ('b', 'c', 'a')),
                ('unnamed', None, 'new', ('a', 'a', 'a')),
                ('from_b', None, 'new', ('b', 'b', 'b')),
                ('unnamed', 'tab_b', None, ('b', 'b', 'b')),
            ):
                boss, unnamed, from_b, tab_a, tab_b = world()
                w = unnamed if which == 'unnamed' else from_b
                own_session = w.created_in_session_name
                tid = tab_b.id if target_tab_id == 'tab_b' else target_tab_id
                cast(Boss, boss)._move_window_to(cast(RealWindow, w), tid, target_os_window_id)
                self.ae(sessions(w), expected, f'{which} {target_tab_id} {target_os_window_id}')
                self.ae(w.created_in_session_name, own_session)

            # Dropped next to a window in a tab of another session, the same as moving into that tab
            boss, unnamed, from_b, tab_a, tab_b = world()
            cast(Boss, boss)._insert_window_in_direction(cast(RealWindow, unnamed), cast(RealWindow, next(iter(tab_b))), 'left')
            self.ae((sessions(unnamed), unnamed.created_in_session_name), (('b', 'b', 'b'), ''))

            # A tab moved to a new OS Window, or an existing one, keeps its session and that of its windows
            for target_os_window_id, expected in ((None, ('a', 'a', 'a')), (2, ('a', 'a', 'b'))):
                boss, unnamed, from_b, tab_a, tab_b = world()
                cast(Boss, boss)._move_tab_to(cast(Tab, tab_a), target_os_window_id)
                self.ae(sessions(unnamed), expected)
                self.ae(sessions(from_b)[0], 'b')
                self.assertNotIn(tab_a, boss.os_window_map[1].tabs)

            # A window of no session in a tab of no session stays in no session
            boss, unnamed, from_b, tab_a, tab_b = world()
            tab_a.created_in_session_name = boss.os_window_map[1].created_in_session_name = ''
            cast(Boss, boss)._move_window_to(cast(RealWindow, unnamed), 'new')
            self.ae(sessions(unnamed), ('', '', ''))

            # set-session: changing the session of existing windows and tabs in place
            def set_session(boss: FakeBoss, name: str, windows: tuple[FakeWindow, ...] = (), tabs: tuple[FakeTab, ...] = ()) -> None:
                cast(Boss, boss)._set_session_of(name, cast(tuple[RealWindow, ...], windows), cast(tuple[Tab, ...], tabs))

            # A window sharing its tab with windows of another session stays in its tab, which keeps its session
            boss, unnamed, from_b, tab_a, tab_b = world()
            last = list(tab_a)[-1]
            set_session(boss, 'x', (unnamed,))
            self.ae(sessions(unnamed), ('x', 'a', 'a'))
            self.ae([w.effective_session_name for w in tab_a], ['x', 'b', 'a'])
            self.ae(last.created_in_session_name, '')
            # Removing it from its session leaves it in the session of its tab
            set_session(boss, '', (unnamed,))
            self.ae(sessions(unnamed), ('a', 'a', 'a'))

            # Moving all windows of a tab moves the tab, and the OS Window when all its tabs are moved
            boss, unnamed, from_b, tab_a, tab_b = world()
            set_session(boss, 'x', tuple(tab_a))
            self.ae(sessions(unnamed), ('x', 'x', 'a'))
            set_session(boss, 'x', tuple(boss.os_window_map[1].tabs[1]))
            self.ae(sessions(unnamed), ('x', 'x', 'x'))

            # A window alone in its tab takes the tab and OS Window with it, also when moved to no session
            boss, unnamed, from_b, tab_a, tab_b = world()
            (only,) = tuple(tab_b)
            set_session(boss, 'x', (only,))
            self.ae(sessions(only), ('x', 'x', 'x'))
            set_session(boss, '', (only,))
            self.ae((sessions(only), only.created_in_session_name), (('', '', ''), ''))

            # The tab is moved when the other windows in it are already in the target session,
            # without changing the session of windows that belong to it through their tab
            boss, unnamed, from_b, tab_a, tab_b = world()
            set_session(boss, 'a', (from_b,))
            self.ae((sessions(from_b), tab_a.created_in_session_name), (('a', 'a', 'a'), 'a'))
            set_session(boss, 'b', (from_b,))
            self.ae(sessions(from_b), ('b', 'a', 'a'))
            set_session(boss, '', (from_b,))
            self.ae((sessions(from_b), from_b.created_in_session_name), (('a', 'a', 'a'), ''))
            self.ae([w.created_in_session_name for w in tab_a], ['', '', ''])

            # A whole tab is moved with all its windows, whatever their session
            boss, unnamed, from_b, tab_a, tab_b = world()
            set_session(boss, 'x', tabs=(tab_a,))
            self.ae([w.created_in_session_name for w in tab_a], ['x'] * 3)
            self.ae(sessions(unnamed), ('x', 'x', 'a'))
            # Windows in a matched tab are not considered separately
            boss, unnamed, from_b, tab_a, tab_b = world()
            set_session(boss, 'x', (unnamed,), (tab_b,))
            self.ae((sessions(unnamed), sessions(next(iter(tab_b)))), (('x', 'a', 'a'), ('x', 'x', 'x')))

            # Overlays and the docks of a window go with it, the docks of a tab go with the tab
            def add(
                tab: FakeTab, session: str, group_of: FakeWindow | None = None, dock: DockSpec | None = None, dock_owner: WindowGroup | None = None
            ) -> FakeWindow:
                w = FakeWindow(session)
                w.change_tab(tab)
                tab.windows.add_window(cast(RealWindow, w), group_of=cast(RealWindow | None, group_of), dock=dock, dock_owner=dock_owner)
                return w

            boss, unnamed, from_b, tab_a, tab_b = world()
            (only,) = tuple(tab_b)
            overlay = add(tab_b, 'b', group_of=only)
            group = tab_b.windows.group_for_window(only)
            window_dock = add(tab_b, '', dock=DockSpec(), dock_owner=group)
            tab_dock, tab_dock_of_no_session = add(tab_b, 'b', dock=DockSpec()), add(tab_b, '', dock=DockSpec())
            set_session(boss, 'x', (only,))
            self.ae(sessions(only), ('x', 'x', 'x'))
            self.ae([w.effective_session_name for w in (overlay, window_dock, tab_dock, tab_dock_of_no_session)], ['x'] * 4)
            # A tab dock is not moved with a window that does not take its tab along
            boss, unnamed, from_b, tab_a, tab_b = world()
            tab_dock = add(tab_a, '', dock=DockSpec())
            set_session(boss, 'x', (unnamed,))
            self.ae((sessions(unnamed), tab_dock.effective_session_name), (('x', 'a', 'a'), 'a'))

    def test_set_session_command(self) -> None:
        from kitty.boss import Boss
        from kitty.options.utils import KeyAction, parse_key_action
        from kitty.rc.base import MatchError, PayloadGetter, RemoteControlErrorWithoutTraceback
        from kitty.rc.set_session import set_session
        from kitty.window import Window

        # The action accepts the arguments of the remote control command
        self.ae(parse_key_action('set_session --match-tab=state:active "my work"'), KeyAction('set_session', ('--match-tab=state:active', 'my work')))
        self.ae(parse_key_action('set_session !'), KeyAction('set_session', ('!',)))

        calls: list[tuple[str, list[object], list[object]]] = []
        own, active = SimpleNamespace(effective_session_name='mine'), SimpleNamespace(effective_session_name='act')

        class FakeBoss:
            active_window: object = active

            def match_windows(self, match: str, self_window: object = None) -> list[object]:
                return [match] if match != 'none' else []

            def match_tabs(self, match: str) -> list[object]:
                return [f'tab:{match}'] if match != 'none' else []

            def _set_session_of(self, name: str, ws: list[object], tabs: list[object]) -> None:
                calls.append((name, ws, tabs))

        def run(payload: dict[str, str | bool], window: object = own, active_window: object = active) -> tuple[str, list[object], list[object]]:
            calls.clear()
            boss = FakeBoss()
            boss.active_window = active_window
            set_session.response_from_kitty(cast(Boss, boss), cast(Window, window), PayloadGetter(set_session, dict(payload)))
            return calls[0]

        # By default the active window, with --self the window the command is run in
        self.ae(run({'session': 'work'}), ('work', [active], []))
        self.ae(run({'session': 'work', 'self': True}), ('work', [own], []))
        self.ae(run({'session': 'work', 'self': True}, None), ('work', [active], []))
        # . is the session of the window the command is run in, else of the active window
        self.ae(run({'session': '.'}), ('mine', [active], []))
        self.ae(run({'session': '.'}, None), ('act', [active], []))
        self.ae(run({'session': '!'}), ('', [active], []))
        self.ae(run({'session': 'w', 'match': 'id:1'}), ('w', ['id:1'], []))
        self.ae(run({'session': 'w', 'match_tab': 'id:2'}), ('w', [], ['tab:id:2']))
        self.ae(run({'session': 'w', 'match': 'id:1', 'match_tab': 'id:2'}), ('w', ['id:1'], ['tab:id:2']))
        for payload in ({'session': 'w', 'match': 'none'}, {'session': 'w', 'match_tab': 'none'}):
            with self.assertRaises(MatchError):
                run(payload)
        for payload in ({}, {'session': ''}):
            with self.assertRaises(RemoteControlErrorWithoutTraceback):
                run(payload)
        with self.assertRaises(RemoteControlErrorWithoutTraceback):
            run({'session': '.'}, None, None)
