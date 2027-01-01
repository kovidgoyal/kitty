#!/usr/bin/env python
# License: GPLv3 Copyright: 2026, Kovid Goyal <kovid at kovidgoyal.net>

import json
import os
import tempfile
from base64 import standard_b64decode
from collections.abc import Callable
from itertools import count
from types import SimpleNamespace
from typing import cast
from unittest.mock import patch

from kitty.domain_connect import CONNECT_REQUEST_PREFIX, MAX_CONNECT_TOKENS, ConnectHandshake, Connector, ConnectRequest, Target, choose_domain, restore_tab
from kitty.domain_layout import (
    MAX_LAYOUT_SIZE,
    MAX_SPLITS_DEPTH,
    OSWindowLayout,
    TabLayout,
    WindowLayout,
    all_groups,
    arrange_windows,
    os_window_layout,
    read_os_window_layout,
    uids_in,
)
from kitty.domains import DomainChild, DomainError
from kitty.layout.interface import all_layouts, create_layout_object_for, evict_cached_layouts
from kitty.tabs import Tab as RealTab
from kitty.tabs import TabManager
from kitty.types import DockSpec, FloatSpec, OverlayType, parse_dock_spec, parse_float_spec
from kitty.window import Window as RealWindow
from kitty.window_list import WindowGroup, WindowList

from .base import BaseTest
from .docks import CELL_HEIGHT, CELL_WIDTH, VIEWPORT, CountingWindow


class DomainWindow(CountingWindow):
    last_focused_at = 1.0
    override_title = ''

    def __init__(self, win_id: int, uid: str) -> None:
        super().__init__(win_id)
        self.uid = uid
        self.user_vars: dict[str, str] = {}

    def update_effective_padding(self) -> None:
        pass

    def set_user_var(self, k: str, v: str) -> None:
        self.user_vars[k] = v


class LayoutTab:
    unserialize_layout_state_from_session = RealTab.unserialize_layout_state_from_session
    serialize_layout_state_for_session = RealTab.serialize_layout_state_for_session

    def __init__(self, tab_id: int, name: str, layout: str) -> None:
        self.id, self.name, self.enabled_layouts = tab_id, name, [layout, 'splits', 'grid']
        self.os_window_id = 1
        self.windows = WindowList(cast(RealTab, self))
        self._used_layouts = {}
        self._last_used_layout = ''
        self.use(layout)

    def use(self, layout: str) -> None:
        self._current_layout_name = layout
        self.current_layout = self.create_layout_object(layout)
        self._used_layouts[layout] = self.current_layout

    def create_layout_object(self, name):
        ans = create_layout_object_for(name, 1, self.id)
        ans.set_active_window_in_os_window = lambda idx: None
        return ans

    def __iter__(self):
        return iter(self.windows)

    def add(
        self,
        win_id: int,
        uid: str = '',
        dock: DockSpec | None = None,
        floating: FloatSpec | None = None,
        owner: WindowGroup | None = None,
        overlay_for: int = 0,
    ) -> DomainWindow:
        w = DomainWindow(win_id, uid)
        self.current_layout.add_window(self.windows, w, overlay_for=overlay_for or None, dock=dock, floating=floating, dock_owner=owner)
        self.relayout()
        return w

    restoring_layout = RealTab.restoring_layout
    allow_relayouts = True

    def _set_current_layout(self, layout: str) -> None:
        self.use(layout)

    def add_domain_window(self, child, title=None, overlay_for=None, dock=None, dock_owner=None, os_window_dock=False, floating=None) -> DomainWindow:
        LayoutTab.last_id += 1
        w = self.add(LayoutTab.last_id, child, dock, floating, dock_owner, overlay_for or 0)
        w.override_title = title or ''
        return w

    last_id = 1000

    def active_window_changed(self) -> None:
        pass

    def relayout(self) -> None:
        if self.allow_relayouts:
            self.current_layout(self.windows)

    def geometries(self) -> dict[str, tuple[int, int, int, int]]:
        return {w.uid: tuple(w.geometry)[:4] for w in self.windows}


def uid_of(w: RealWindow) -> str:
    return cast(DomainWindow, w).uid


def layout_of(*tabs: LayoutTab, active: int = 0, docks: tuple[WindowGroup, ...] = (), floats: tuple[WindowGroup, ...] = ()) -> OSWindowLayout | None:
    class TM(SimpleNamespace):
        def __iter__(self):
            return iter(tabs)

    tm = TM(active_tab=tabs[active], os_window_docks=docks, os_window_floats=floats, wm_class='c', wm_name='n')
    return os_window_layout(cast(TabManager, tm), uid_of, {'width': 800, 'height': 600, 'state': 'maximized', 'x': -5, 'y': 7})


def windows_in(doc: OSWindowLayout) -> list[WindowLayout]:
    return [w for g in all_groups(doc) for w in g['windows']]


def simple(num: int = 2) -> OSWindowLayout:
    tab = LayoutTab(900, 'simple', 'tall')
    for i in range(num):
        tab.add(i + 1, f'u{i + 1}')
    ans = layout_of(tab)
    evict_cached_layouts(900)
    assert ans is not None
    return ans


class TestDomainLayout(BaseTest):
    def setUp(self):
        super().setUp()
        self.set_options({'tab_bar_style': 'hidden'})
        p = patch('kitty.layout.base.viewport_for_window', return_value=(VIEWPORT, VIEWPORT, 1000, 600, CELL_WIDTH, CELL_HEIGHT))
        p.start()
        self.addCleanup(p.stop)
        self.errors: list[str] = []
        p = patch('kitty.domain_layout.log_error', self.errors.append)
        p.start()
        self.addCleanup(p.stop)
        self.addCleanup(lambda: [evict_cached_layouts(i) for i in range(10)])

    def round_trip(self, doc: OSWindowLayout | None) -> OSWindowLayout:
        assert doc is not None
        data = json.dumps(doc)
        ans = read_os_window_layout(data)
        self.ae(self.errors, [])
        # nothing is lost
        self.ae(ans, json.loads(data))
        assert ans is not None
        return ans

    def test_domain_layout_of_all_layouts(self):
        for name in (*all_layouts, 'tall:bias=70;full_size=2;mirrored=true'):
            with self.subTest(layout=name):
                evict_cached_layouts(1)
                evict_cached_layouts(2)
                tab = LayoutTab(1, 'a tab', name)
                for i in range(1, 6):
                    tab.add(i, f'u{i}')
                if name == 'splits':
                    tab.current_layout.layout_action('maximize', ('horizontal',), tab.windows)
                    self.assertIn('maximized', tab.current_layout.layout_state())
                for horizontal in (True, False):
                    tab.current_layout.modify_size_of_window(tab.windows, 2, 0.1, horizontal)
                other = 'grid' if name == 'splits' else 'splits'
                tab.use(other)
                tab.relayout()
                self.assertTrue(tab.current_layout.modify_size_of_window(tab.windows, 5, 0.1, True))
                tab.relayout()
                expected_other = tab.geometries()
                tab._last_used_layout = other
                tab.use(name)
                tab.windows.set_active_window_group_for(3)
                tab.relayout()
                (t,) = self.round_trip(layout_of(tab))['tabs']
                self.ae((t['name'], t['layout'], t['active_window']), ('a tab', name, 3))
                # create the same windows, in another order and with other ids
                new = LayoutTab(2, t['name'], t['layout'])
                for g in reversed(t['groups']):
                    (w,) = g['windows']
                    new.add(w['id'] + 100, w['uid']).serialized_id = w['id']
                new.unserialize_layout_state_from_session(t['layout_state'])
                new.windows.set_active_window_group_for(t['active_window'] + 100)
                new.relayout()
                self.ae(new.geometries(), tab.geometries())
                self.ae(new._last_used_layout, other)
                new.use(other)
                new.relayout()
                self.ae(new.geometries(), expected_other)

    def test_domain_layout_of_docks_floats_and_overlays(self):
        tab = LayoutTab(1, '', 'tall')
        tab.add(1, 'u1')
        w = tab.add(2, 'u2')
        w.override_title, w.user_vars = 'title', {'a': 'b'}
        w.padding.left, w.margin.top = 3, 0
        tab.add(3, 'u3', overlay_for=2).overlay_type = OverlayType.main
        tab.add(4, 'u4', overlay_for=2)
        local = tab.add(5)
        owner, local_owner = tab.windows.group_for_window(w), tab.windows.group_for_window(local)
        dock, floating = parse_dock_spec('edge=left size=20% focusable=no'), parse_float_spec('anchor=top-right size=40x50% hidden=yes')
        tab.add(6, 'u6', dock=dock, owner=owner)
        tab.add(7, 'u7', floating=floating, owner=local_owner)
        tab.add(8, 'u8', dock=dock)
        tab.add(9, 'u9', floating=parse_float_spec('modal=yes'))
        only_local = LayoutTab(2, '', 'tall')
        only_local.add(20)
        g = WindowGroup(dock, 'os-window')
        g.add_window(DomainWindow(30, 'u30'))
        doc = self.round_trip(layout_of(only_local, tab, docks=(g,)))
        (t,) = doc['tabs']
        self.ae(doc['active_tab'], 0)
        self.ae(uids_in(doc), ['u1', 'u2', 'u3', 'u4', 'u6', 'u7', 'u8', 'u30'])
        self.ae([[w['id'] for w in g['windows']] for g in t['groups']], [[1], [2, 3, 4], [6], [7], [8]])
        base, main, overlay = t['groups'][1]['windows']
        self.ae(base, {'id': 2, 'uid': 'u2', 'title': 'title', 'vars': {'a': 'b'}, 'padding': {'left': 3}, 'margin': {'top': 0}})
        self.ae((main.get('is_main_overlay'), overlay.get('is_main_overlay')), (True, None))
        self.ae([g.get('scope') for g in t['groups']], [None, None, 'window', 'tab', 'tab'])
        self.ae(parse_dock_spec(t['groups'][2]['dock']), dock)
        self.ae(parse_float_spec(t['groups'][3]['float']), floating)
        self.ae(doc['groups'], [{'windows': [{'id': 30, 'uid': 'u30'}], 'dock': dock.as_spec_string, 'scope': 'os-window'}])
        # the modal window is active and the one active before it is local, so it is the one before that
        self.ae(tab.windows.active_window.id, 9)
        self.ae(t['active_window'], 4)
        self.assertIsNone(layout_of(only_local))
        # create the windows again
        new = LayoutTab(3, '', 'grid')
        restore_tab(cast(RealTab, new), t, cast(Callable[[str], DomainChild], lambda uid: uid))
        doc2 = layout_of(new)
        assert doc2 is not None
        ids = {w['uid']: w['id'] for w in windows_in(doc)}

        def comparable(t: TabLayout) -> list[object]:
            groups = [{**g, 'windows': [w | {'id': ids[w['uid']]} for w in g['windows']]} for g in t['groups']]
            groups.sort(key=lambda g: g['windows'][0]['id'])  # docks are before floats
            return [t['layout'], t['enabled_layouts'], groups]

        self.ae(comparable(doc2['tabs'][0]), comparable(t))
        self.ae(new.windows.active_window.uid, 'u4')

    def test_domain_connecting(self):
        requests: list[str] = []
        prompts: list[tuple[str, Callable[[str], None]]] = []
        choices: list[Callable[[object], None]] = []
        opened: list[tuple[str, bool]] = []
        windows = [{'uid': 'u1', 'argv': ['sh'], 'cwd': '/', 'pid': 1, 'title': 'a\x1btitle'}]
        ours, other = os.getpid(), os.getpid() + 1
        groups: list[dict[str, object]] = []
        fail = ''

        def assert_released(users):
            self.ae(users, set())

        class FakeDomain:
            features = frozenset({'layouts'})
            children = ()

            def __init__(self):
                self.users = set()

            def disconnect_if_unused(self):
                assert_released(self.users)

            def request(self, cmd, args, callback):
                requests.append(cmd)
                callback({'groups': groups, 'layouts': []}, DomainError('failed', fail) if fail else None)

        class TestConnector(Connector):
            def open(self, group, documents):
                opened.append((group['name'], self.take_control))
                return []

            def start_shell(self, group_name):
                opened.append((f'new:{group_name}', self.take_control))

        errors = []
        domain = FakeDomain()
        boss = SimpleNamespace(
            domains=SimpleNamespace(get=lambda address: domain),
            choose=lambda msg, callback, *a, **kw: prompts.append((msg, callback)),
            add_os_window=lambda session: 1,
            choose_entry=lambda title, entries, callback, window=None: choices.append((list(entries), callback)),
            show_error=lambda *a, window=None: errors.append(a),
        )

        def connect(*s, group=None, take_control=False, start_only=False, read_only=False):
            groups[:] = [{'name': name, 'controlled_by': by, 'windows': windows} for name, by in s]
            del requests[:], prompts[:], choices[:], opened[:], errors[:]
            c = TestConnector(boss, Target('local:x', group), take_control, read_only)
            c.start_only = start_only
            c.start()
            return opened

        self.ae(connect(), [('new:default', False)])
        self.ae(connect(('a', 0)), [('a', False)])
        self.ae(requests, ['list', 'get-layouts'])
        self.ae(connect(('a', 0), group='b'), [('new:b', False)])
        self.ae(connect(('a', ours)), [('a', True)])
        # controlled by another kitty
        self.ae(connect(('a', other), take_control=True), [('a', True)])
        # daemons that cannot show read-only windows
        self.ae(connect(('a', other)), [])
        prompts[0][1]('c')
        self.ae(opened, [])
        prompts[0][1]('t')
        self.ae(opened, [('a', True)])
        # a new shell, asking before it takes control of a group
        self.ae(connect(('a', 0), ('b', 0), start_only=True), [('new:default', False)])
        self.ae(connect(('a', 0), group='a', start_only=True), [('new:a', False)])
        self.ae(connect(('a', other), group='a', start_only=True), [])
        prompts[0][1]('t')
        self.ae(opened, [('new:a', True)])
        # otherwise the windows are only viewed
        FakeDomain.features = frozenset({'layouts', 'read-only'})
        self.ae(connect(('a', other)), [('a', False)])
        self.ae(prompts, [])
        self.ae(connect(('a', 0), read_only=True), [('a', False)])
        self.ae(connect(read_only=True), [])
        # several groups
        self.ae(connect(('a', 0), ('b', other)), [])
        entries, chosen = choices[0]
        self.ae([text for _, text in entries], ['local:x a — one window: atitle', 'local:x b — one window: atitle [used by another kitty]'])
        chosen(None)
        self.ae(opened, [])
        chosen(entries[0][0])
        self.ae(opened, [('a', False)])
        fail = 'some problem\x1b]2;x\a'
        self.ae(connect(('a', 0)), [])
        self.ae(errors, [('Failed to connect to the domain: local:x', 'some problem]2;x')])

    def test_domain_entering_address(self):
        started: list[tuple[Target, bool, bool]] = []
        choices: list[tuple[list[tuple[object, str]], Callable[[object], None]]] = []
        questions: list[tuple[str, str, Callable[[str], None]]] = []

        class FakeListing:
            def when_finished(self, boss, callback):
                callback([], '')

        class FakeConnector:
            def __init__(self, boss, target, take_control, read_only):
                self.args = target, take_control, read_only

            def start(self):
                started.append(self.args)

        boss = SimpleNamespace(
            choose_entry=lambda title, entries, callback, window=None: choices.append((list(entries), callback)),
            get_line=lambda msg, callback, window=None, initial_value='', window_title='': questions.append((msg, initial_value, callback)),
        )
        with patch('kitty.domain_connect.Listing', FakeListing), patch('kitty.domain_connect.Connector', FakeConnector):
            choose_domain(boss, False, True)
            entries, chosen = choices[0]
            self.ae(entries[0][0], Target('local:'))
            chosen(entries[-1][0])
            self.ae((len(questions), started), (1, []))
            questions[0][2]('')  # cancelled
            self.ae((len(questions), started), (1, []))
            # asked again, keeping what was typed
            questions[0][2]('nothing')
            self.assertIn('nothing is neither', questions[1][0])
            self.ae(questions[1][1], 'nothing')
            questions[1][2](' ssh://me@host -p 22 ')
            self.ae(started, [(Target('ssh://me@host -p 22'), False, True)])

    def test_domain_connect_handshake(self):
        written: list[str] = []
        started: list[ConnectRequest] = []
        timers: dict[int, Callable[[int | None], None]] = {}
        window = cast(RealWindow, SimpleNamespace(write_to_child=written.append, destroyed=False, is_connect_placeholder=False))
        handshake = ConnectHandshake()
        timer_ids = count(1)

        def add_timer(callback, delay, repeats):
            timers[ans := next(timer_ids)] = callback
            return ans

        def send(msg: str) -> str:
            written.clear()
            handshake.handle(msg, window)
            return ''.join(written).removeprefix('\x1bP@kitty-domain-connect|').removesuffix('\x1b\\')

        def error_for(token: str) -> str:
            kind, _, payload = send(f'connect:{token}').partition(';')
            self.ae(kind, 'DONE')
            self.ae(os.listdir(tdir), [])
            self.ae(timers, {})
            return standard_b64decode(payload).decode()

        def new_token() -> tuple[str, str]:
            kind, _, token = send('hello').partition(';')
            self.ae(kind, 'TOKEN')
            self.assertRegex(token, '^[0-9a-f]{32}$')
            return token, os.path.join(tdir, CONNECT_REQUEST_PREFIX + token)

        def create(path: str, args: object = (), take_control: object = False, read_only: object = False, mode: int = 0o600) -> None:
            with open(path, 'w') as f:
                json.dump({'args': args, 'take_control': take_control, 'read_only': read_only}, f)
            os.chmod(path, mode)

        with (
            tempfile.TemporaryDirectory() as tdir,
            tempfile.TemporaryDirectory() as other,
            patch('kitty.domain_connect.config_dir', tdir),
            patch('kitty.domain_connect.add_timer', add_timer),
            patch('kitty.domain_connect.remove_timer', timers.pop),
            patch('kitty.domain_connect.get_boss'),
            patch('kitty.domain_connect.log_error'),
            patch.object(ConnectRequest, 'start', lambda self, boss, window: started.append(self)),
        ):
            for msg in ('', 'junk', 'connect', 'connect:', 'connect:x'):
                self.ae(send(msg), '', msg)
            token, path = new_token()
            create(path, ['ssh://h -p 22', 'g'], True)
            other_token, other_path = new_token()  # by another program
            self.assertNotEqual(other_token, token)
            for bad in ('', token[1:], '../' + token):
                self.ae(send(f'connect:{bad}'), '')
            self.ae(started, [])
            self.ae(send(f'connect:{token}'), 'DONE;')
            self.ae(started.pop(), (Target('ssh://h -p 22', 'g'), True, False))
            create(other_path)
            self.ae(error_for(other_token), '')
            self.ae(started.pop(), (None, False, False))
            # it can be used only once
            create(path)
            self.ae(send(f'connect:{token}'), '')
            os.unlink(path)
            token, path = new_token()
            create(path)
            self.ae(error_for(token), '')
            self.ae(started.pop(), (None, False, False))

            # Requests that cannot be used
            token, path = new_token()
            self.assertIn('did not find', error_for(token))
            for kw in ({'args': 1}, {'args': [1]}, {'read_only': 1}, {'args': ['nothing']}, {'take_control': True, 'read_only': True}, {'mode': 0o622}):
                token, path = new_token()
                create(path, **kw)
                self.assertTrue(error_for(token), kw)
            token, path = new_token()
            with open(path, 'wb') as f:
                f.write(b'[' * 70000)
            self.assertIn('too large', error_for(token))
            token, path = new_token()
            with open(path, 'wb') as f:
                f.write(b'[' * 60000)
            self.assertTrue(error_for(token))
            # something the program could not create in the config directory
            token, path = new_token()
            create(target := os.path.join(other, 'x'))
            os.symlink(target, path)
            self.assertTrue(error_for(token))
            self.assertTrue(os.path.exists(target))
            token, path = new_token()
            os.mkfifo(path)
            self.assertTrue(error_for(token))
            self.ae(started, [])

            # Requests that are abandoned
            for abandon in (handshake.close, lambda: timers.popitem()[1](None)):
                token, path = new_token()
                create(path)
                abandon()
                self.ae((os.listdir(tdir), timers), ([], {}))
                self.ae(send(f'connect:{token}'), '')
            # too many
            token, path = new_token()
            create(path)
            for i in range(MAX_CONNECT_TOKENS):
                new_token()
            self.ae((os.listdir(tdir), len(timers)), ([], MAX_CONNECT_TOKENS))
            self.ae(send(f'connect:{token}'), '')
            handshake.close()
            self.ae(timers, {})
            self.ae(started, [])

            # Creating a file proves nothing
            for q, val in (('config_dir_is_temporary', True), ('config_dir_files_ignored', lambda: True)):
                with patch(f'kitty.domain_connect.{q}', val):
                    kind, _, payload = send('hello').partition(';')
                self.ae(kind, 'DONE')
                self.assertIn(b'not using a config directory', standard_b64decode(payload))
                self.ae(timers, {})

            # Failure to connect
            token, path = new_token()
            create(path)
            with patch.object(ConnectRequest, 'start', side_effect=OSError('failed')), patch('kitty.domain_connect.get_boss') as gb:
                self.ae(error_for(token), '')
                self.ae(gb.return_value.show_error.call_args.args[1], 'failed')

    def test_domain_layout_arrange_windows(self):
        def arrange(*docs, uids):
            r = arrange_windows(map(json.dumps, docs), uids)
            self.ae(self.errors, [])
            return [[[[w['uid'] for w in g['windows']] for g in t['groups']] for t in d['tabs']] for d in r.os_windows], r.others, r.os_windows

        def group(*uids, **kw):
            return {'windows': [{'id': int(u[1:]), 'uid': u} for u in uids], **kw}

        doc = simple()
        self.ae(arrange(doc, uids=['u1', 'u2'])[:2], ([[[['u1'], ['u2']]]], []))
        # missing and extra
        self.ae(arrange(doc, uids=['x', 'u2', 'y'])[:2], ([[[['u2']]]], ['x', 'y']))
        self.ae(arrange(doc, uids=['x'])[:2], ([], ['x']))
        self.ae(arrange(doc, uids=[])[:2], ([], []))
        # present twice
        self.ae(arrange(doc, doc, uids=['u1', 'u2'])[:2], ([[[['u1'], ['u2']]]], []))
        # the active tab when tabs are gone
        doc = simple()
        t = doc['tabs'][0]
        doc['tabs'] = [t | {'groups': [group(u)]} for u in ('u1', 'u2', 'u3')]
        doc['active_tab'] = 2
        tabs, others, docs = arrange(doc, uids=['u2', 'u3'])
        self.ae((tabs, docs[0]['active_tab']), ([[[['u2']], [['u3']]]], 1))
        # the window that something is attached to is gone
        doc['tabs'] = [
            t | {'groups': [group('u1'), group('u2'), group('u3', dock='edge=top size=1', scope='window'), group('u4', 'u5', float='size=1x1', scope='tab')]}
        ]
        g = arrange(doc, uids=['u1', 'u3', 'u5'])[2][0]['tabs'][0]['groups']
        self.ae([x.get('scope') for x in g], [None, 'tab', 'tab'])
        g = arrange(doc, uids=['u3', 'u5'])[2][0]['tabs'][0]['groups']
        self.ae([(x['windows'][0]['uid'], x.get('scope'), 'dock' in x) for x in g], [('u3', None, False), ('u5', 'tab', False)])
        # only windows docked to the OS window
        doc['tabs'], doc['groups'] = [], [group('u1', dock='edge=top size=1', scope='os-window'), group('u2', dock='edge=top size=1', scope='os-window')]
        tabs, others, docs = arrange(doc, uids=['u1', 'u2'])
        self.ae((tabs, [w['uid'] for g in docs[0]['groups'] for w in g['windows']]), ([[[['u1']]]], ['u2']))

    def test_domain_layout_hostile_input(self):
        def nested(depth: int) -> dict[str, object]:
            ans: dict[str, object] = {'one': 1}
            for _ in range(depth):
                ans = {'one': ans}
            return ans

        for bad in ('', '[]', '1', 'null', '{}', '{"version": 2}', '[' * 100000, '"' + 'x' * MAX_LAYOUT_SIZE + '"'):
            self.assertIsNone(read_os_window_layout(bad), bad[:20])
        self.ae(len(self.errors), 8)
        good = simple()
        splits_tab = LayoutTab(3, '', 'splits')
        splits_tab.add(1, 'u1')
        splits = layout_of(splits_tab)
        assert splits is not None

        def modified(modify: Callable[..., object], base: OSWindowLayout = good) -> OSWindowLayout | None:
            doc = json.loads(json.dumps(base))
            modify(doc, doc['tabs'][0], doc['tabs'][0]['groups'][0], doc['tabs'][0]['layout_state'])
            self.errors.clear()
            return read_os_window_layout(json.dumps(doc))

        # unknown fields are left out
        doc = modified(lambda d, t, g, s: [x.update(cmd='rm', watcher='x', env={'a': 'b'}) for x in (d, t, g, g['windows'][0], s, s['all_windows'], s['opts'])])
        self.ae(doc, json.loads(json.dumps(good)))
        # invalid parts for which there is no good default
        for f in (
            lambda d, t, g, s: d.update(tabs={}),
            lambda d, t, g, s: d.update(active_tab=-1),
            lambda d, t, g, s: d.update(active_tab=True),
            lambda d, t, g, s: d.pop('groups'),
            lambda d, t, g, s: d.update(geometry={'width': 1e9, 'height': 1, 'state': 'normal'}),
            lambda d, t, g, s: d.update(geometry={'width': 1, 'height': 1, 'state': 'weird'}),
            lambda d, t, g, s: t.update(layout='nope'),
            lambda d, t, g, s: t.update(layout='tall:bias=\n'),
            lambda d, t, g, s: t.update(enabled_layouts=['tall', 'nope']),
            lambda d, t, g, s: t.update(name=1),
            lambda d, t, g, s: g.update(windows=[1]),
            lambda d, t, g, s: g['windows'][0].update(id='1'),
            lambda d, t, g, s: g['windows'][0].update(uid=[]),
            lambda d, t, g, s: g['windows'][0].update(padding={'left': float('nan')}),
            lambda d, t, g, s: g.update(dock=1, scope='tab'),
            lambda d, t, g, s: g.update(dock='edge=top size=1', scope='nope'),
            lambda d, t, g, s: g.update(float=1, scope='tab'),
            lambda d, t, g, s: g.update(float='size=1x1', scope='nope'),
        ):
            self.assertIsNone(modified(f))
            self.ae(len(self.errors), 1)
        # settings of docked and floating windows from newer versions of kitty are ignored, the rest are used
        for spec, expected, num_errors in (
            ('edge=top new-setting=1 size=3', 'edge=top size=3', 1),
            ('edge=middle size=20% flag focusable=no', 'size=20% focusable=no', 1),
            ('edge=top size=x', 'edge=top', 1),
            ('edge=left size=2', 'edge=left size=2', 0),
        ):
            with self.subTest(dock=spec):
                doc = modified(lambda d, t, g, s: g.update(dock=spec, scope='tab'))
                assert doc is not None
                self.ae((doc['tabs'][0]['groups'][0]['dock'], len(self.errors)), (parse_dock_spec(expected).as_spec_string, num_errors))
                self.ae(uids_in(doc), uids_in(good))
        for spec, expected, num_errors in (
            ('size=10x5 new-setting=1 anchor=top', 'size=10x5 anchor=top', 1),
            ('border-style=new size=10x5 flag other=2', 'size=10x5', 1),
            ('cmd=rm', '', 1),
            ('focusable=no modal=yes', 'focusable=no', 1),
            ('size=10x5 modal=yes', 'size=10x5', 0),
        ):
            with self.subTest(spec=spec):
                doc = modified(lambda d, t, g, s: g.update(float=spec, scope='tab'))
                assert doc is not None
                self.ae((doc['tabs'][0]['groups'][0]['float'], len(self.errors)), (expected, num_errors))
                self.ae(uids_in(doc), uids_in(good))
        # the state of the layout is not needed
        for f, base in (
            (lambda d, t, g, s: s.update({'class': 'Fat'}), good),
            (lambda d, t, g, s: s.pop('biased_map'), good),
            (lambda d, t, g, s: s.update(main_bias=[0, 0]), good),
            (lambda d, t, g, s: s.update(main_bias=['1']), good),
            (lambda d, t, g, s: s.update(biased_map={'x': 1}), good),
            (lambda d, t, g, s: s.update(biased_map={'1': float('inf')}), good),
            (lambda d, t, g, s: s.update(biased_map={'1': 10**400}), good),
            (lambda d, t, g, s: s.update(other_layouts={'nope': {}}), good),
            (lambda d, t, g, s: s['all_windows'].update(window_groups=[{'id': 1}]), good),
            (lambda d, t, g, s: s.update(pairs=nested(MAX_SPLITS_DEPTH + 1)), splits),
            (lambda d, t, g, s: s.update(pairs={'one': 1, 'two': {'one': 1}}), splits),
            (lambda d, t, g, s: s.update(pairs={'one': 1, 'bias': 2}), splits),
            (lambda d, t, g, s: s.update(maximized=[{'window_id': 1, 'is_horizontal': True, 'saved_biases': [{'path': ['three'], 'bias': 1}]}]), splits),
        ):
            doc = modified(f, base)
            assert doc is not None
            self.ae((doc['tabs'][0]['layout_state'], len(self.errors)), ({}, 1))
            self.ae(uids_in(doc), uids_in(base))
        doc = modified(lambda d, t, g, s: s.update(pairs=nested(MAX_SPLITS_DEPTH - 1)), splits)
        assert doc is not None
        self.assertTrue(doc['tabs'][0]['layout_state'])
        # text and modal windows
        doc = modified(lambda d, t, g, s: (t.update(name='a\x1b]2;x\x07\nb\ud800'), g.update(float='modal=yes', scope='tab')))
        assert doc is not None
        self.ae(doc['tabs'][0]['name'], 'a]2;x b?')
        self.assertFalse(parse_float_spec(doc['tabs'][0]['groups'][0]['float']).modal)
