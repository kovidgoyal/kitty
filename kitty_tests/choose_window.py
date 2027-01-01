#!/usr/bin/env python
# License: GPLv3 Copyright: 2026, Kovid Goyal <kovid at kovidgoyal.net>

import json
from types import SimpleNamespace
from unittest.mock import MagicMock, patch

from .base import BaseTest


class FakeTabManager:
    def __init__(self, tabs, active, history):
        self.tabs, self.active_tab, self.active_tab_history = tabs, active, history

    def __iter__(self):
        return iter(self.tabs)

    def tab_for_id(self, tab_id):
        return next((t for t in self.tabs if t.id == tab_id), None)


class TestChooseWindow(BaseTest):
    def test_choose_window_order(self):
        from kitty.choose_window import os_windows_by_recent_use, preselected_index, tabs_by_recent_use

        class Tab(list):
            id = 0

        def tab(tab_id, *focused_at):
            ans = Tab(SimpleNamespace(last_focused_at=x) for x in focused_at)
            ans.id = tab_id
            return ans

        a, b, c, d = tab(1, 3.0), tab(2, 1.0, 9.0), tab(3, 0.0), tab(4)
        # 7 was closed
        tm = FakeTabManager([a, b, c, d], b, [3, 1, 7, 3, 2])
        self.ae([t.id for t in tabs_by_recent_use(tm)], [2, 3, 1, 4])
        self.ae(list(tabs_by_recent_use(FakeTabManager([], None, []))), [])
        older, newer = FakeTabManager([tab(5, 2.0)], None, []), FakeTabManager([tab(6, 20.0)], None, [])
        boss = SimpleNamespace(all_tab_managers=[older, tm, newer])
        self.ae(os_windows_by_recent_use(boss, tm), [tm, newer, older])
        self.ae(os_windows_by_recent_use(boss, None), [newer, tm, older])
        self.ae([preselected_index(n) for n in range(4)], [0, 0, 1, 1])

    def test_choose_window_pane_rect(self):
        from kitty.choose_window import pane_rect
        from kitty.types import Edges, WindowGeometry

        g = WindowGeometry(left=110, top=30, right=190, bottom=110, xnum=8, ynum=4, spaces=Edges(10, 10, 10, 10))
        self.ae(pane_rect(g, 0, 20, 200, 100), (0.5, 0.0, 1.0, 1.0))
        # clamped to the area
        self.ae(pane_rect(g, 150, 20, 20, 50), (0.0, 0.0, 1.0, 1.0))
        self.ae(pane_rect(g, 0, 0, 0, 0), (1.0, 1.0, 1.0, 1.0))

    def test_choose_window_thumbnails_time_limit(self):
        from kitty import choose_window as m

        def item():
            return {'id': 1, 'image_id': 0, 'width': 0, 'height': 0}

        items = [item() for _ in range(5)]
        sizes, now = [], 0.0

        def capture(window_id, max_width, max_height):
            nonlocal now
            now += 1
            sizes.append((window_id, max_width, max_height))
            # the second one has nothing to show
            return None if len(sizes) == 2 else (b'1234', 1, 1)

        tab = SimpleNamespace(os_window_id=1, capture=capture)
        with patch.object(m, 'monotonic', lambda: now), patch.object(m, 'viewport_for_window', lambda oid: (None, None, 1800, 900, 10, 20)):
            thumbnails = m.capture_thumbnails('window', items, [tab] * 5, 2.5)
        self.ae(sizes, [(1, 600, 300)] * 3)
        self.ae(list(thumbnails), [1, 2])
        self.ae([x['image_id'] for x in items], [1, 0, 2, 0, 0])

    def test_select_tab_action(self):
        from kitty.boss import Boss
        from kitty.choose_window import Thumbnail
        from kitty.options.utils import parse_key_action
        from kitty.window import Window

        self.set_options()
        for name in ('select_tab', 'select_window'):
            ka = parse_key_action(f'{name} --float-spec "size=10x10"')
            self.ae((ka.func, ka.args), (name, ('--float-spec', 'size=10x10')))
            self.ae(parse_key_action(name).args, ())

        kitten_window = MagicMock(spec=Window)
        kitten_window.screen = MagicMock()

        def run(action, result, *args):
            boss = MagicMock(spec=Boss)
            boss.window_for_dispatch = None
            boss._choose_window = lambda kind, args: Boss._choose_window(boss, kind, args)
            boss.run_kitten_with_metadata.return_value = kitten_window
            with patch('kitty.choose_window.collect_chooser_data', return_value=({'kind': 'x'}, {3: Thumbnail(b'1234', 1, 1)})):
                getattr(Boss, action)(boss, *args)
            if not boss.run_kitten_with_metadata.called:
                return boss
            kw = boss.run_kitten_with_metadata.call_args.kwargs
            self.ae(json.loads(kw['input_data']), {'kind': 'x'})
            self.assertTrue(kw['float_over_tab'])
            kitten_window.screen.add_image_for_kitten.assert_called_with(3, 1, 1, b'1234')
            if result is not None:
                kw['custom_callback'](result, 1, boss)
            # not switched while the popup is still there
            boss.set_active_window.assert_not_called()
            kw['action_on_removal'](1, boss)
            return boss

        run('select_window', {'window': 5}).set_active_window.assert_called_once_with(5, switch_os_window_if_needed=True)
        run('select_tab', {'window': 5}).set_active_window.assert_called_once_with(5, switch_os_window_if_needed=True)
        boss = run('select_tab', {'tab': 7})
        boss.tab_for_id.assert_called_once_with(7)
        boss.set_active_window.assert_called_once_with(boss.tab_for_id.return_value.active_window, switch_os_window_if_needed=True)
        for args in (('--bad',), ('--float-spec', 'size=bad')):
            boss = run('select_tab', None, *args)
            boss.show_error.assert_called_once()
            boss.run_kitten_with_metadata.assert_not_called()
