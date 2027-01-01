#!/usr/bin/env python
# License: GPL v3 Copyright: 2026, Kovid Goyal <kovid at kovidgoyal.net>

from types import SimpleNamespace
from typing import TYPE_CHECKING, cast
from unittest.mock import Mock, patch

from kitty.cli_stub import LaunchCLIOptions, SaveAsSessionOptions
from kitty.launch import parse_launch_args
from kitty.layout.base import float_region, outer_region_of
from kitty.layout.base import region as make_region
from kitty.layout.interface import Stack, Tall
from kitty.tabs import DetachedGroup
from kitty.tabs import Tab as RealTab
from kitty.types import FloatEdges, FloatSpec, float_offset, parse_float_spec
from kitty.window import EdgeWidths, SerializedChild
from kitty.window import Window as RealWindow
from kitty.window_list import WindowGroup, reset_group_id_counter

from .base import BaseTest

if TYPE_CHECKING:
    from kitty.boss import Boss
from .docks import (
    CELL_HEIGHT,
    CELL_WIDTH,
    DECORATION,
    VIEWPORT,
    CountingWindow,
    OSWindowTab,
    OSWindowTabManager,
    add_dock,
    dock_spec,
    make_layout,
    make_windows,
    rect,
)


def add_float(layout, windows, win_id, size='50%x50%', anchor='center', offset='0,0', focusable=True, owner=None, title_bar=False):
    w = CountingWindow(win_id)
    spec = parse_float_spec(f'anchor={anchor} size={size} offset={offset}', f'focusable={focusable} title-bar={title_bar}')
    layout.add_window(windows, w, floating=spec, dock_owner=owner)
    return w


def region_of(w):
    return rect(outer_region_of(w.geometry))


class SessionWindow(CountingWindow):
    last_focused_at = 1.0
    child = SimpleNamespace(remote_domain='')

    def serialized_child(self, ser_opts: SaveAsSessionOptions) -> SerializedChild:
        return SerializedChild()

    def cwd_for_serialization(self, serialized: SerializedChild) -> str:
        return '/tmp'

    def as_launch_command(self, ser_opts, cwd, is_overlay=False, extra_launch_args=(), serialized=None):
        return ['launch', f'--title=w{self.id}', *extra_launch_args, 'sh']


class TestFloats(BaseTest):
    def setUp(self):
        super().setUp()
        self.set_options({'tab_bar_style': 'hidden'})
        self.viewport_patch = patch('kitty.layout.base.viewport_for_window', return_value=(VIEWPORT, VIEWPORT, 1000, 600, CELL_WIDTH, CELL_HEIGHT))
        self.viewport_patch.start()
        serialize_patch = patch.object(CountingWindow, 'serialize_state', lambda self: {'id': self.id}, create=True)
        serialize_patch.start()
        self.addCleanup(serialize_patch.stop)

    def tearDown(self):
        self.viewport_patch.stop()
        super().tearDown()

    def patch_c_calls(self):
        c_calls = {name: Mock(return_value=True) for name in ('move_window_to_tab', 'attach_window', 'detach_window', 'set_active_window')}
        patches = [patch(f'kitty.tabs.{name}', m) for name, m in c_calls.items()]
        for p in patches:
            p.start()
        self.addCleanup(lambda: [p.stop() for p in patches])
        return c_calls

    def test_float_spec_parsing(self):
        self.ae(parse_float_spec(), FloatSpec())
        self.ae(parse_float_spec(''), FloatSpec())
        self.ae(
            parse_float_spec('anchor=top-left  size=80x24', 'offset=2,-1 focusable=no opacity=0.5 title-bar=yes'),
            FloatSpec('top-left', 80, False, 24, False, 2, -1, False, 0.5, True),
        )
        self.ae(parse_float_spec('size=80X25%').size_as_string, '80x25%')
        # Offsets can be fractional, with enough precision for an exact position in pixels
        spec = parse_float_spec('offset=1.5,-0.25')
        self.ae((spec.x_offset, spec.y_offset), (1.5, -0.25))
        self.ae(spec.as_spec_string, 'offset=1.5,-0.25')
        self.ae(parse_float_spec('offset=2.0,0.12345').offset_as_string, '2,0.123')
        # later settings override earlier ones, keys can use underscores
        expected = FloatSpec(width=2, width_is_percent=False, height=3, height_is_percent=False)
        self.ae(parse_float_spec('size=1x1 title_bar=y', 'size=2x3 title-bar=false'), expected)
        for bad in (
            'anchor=middle',
            'size=80',
            'size=0x10',
            'size=10x0%',
            'size=10x101%',
            'size=ax10',
            'size=1.5x10',
            'size=10x10x10',
            'offset=1',
            'offset=a,b',
            'offset=nan,1',
            'offset=1,inf',
            'opacity=1.5',
            'opacity=-0.1',
            'opacity=nan',
            'opacity=x',
            'focusable=maybe',
            'title-bar=1',
            'colour=red',
            'size',
            'border-style=groove',
            'border-width=-1px',
            'border-width=thick',
            'border-radius=1em',
            'border-color=nocolor',
            'border-active-color=',
            'shadow=big',
            'shadow-color=black@2',
            'shadow-color=black@x',
            'shadow-color=nocolor@0.5',
            'shadow-offset=1',
            'shadow-offset=1,2,3',
            'shadow-offset=1.5,2',
            'modal=maybe',
            'cascade=maybe',
            'cascade=2',
            'cascade=1,2,3',
            'cascade=a,1',
            'cascade=1,nan',
            # A modal window keeps the focus, so it must be able to take it
            'modal=yes focusable=no',
            'focusable=no modal=yes',
            'on-last-window-close=maybe',
            'modal=yes on-last-window-close=promote',
        ):
            with self.subTest(bad=bad), self.assertRaises(ValueError):
                parse_float_spec(bad)
        # Border and shadow settings
        spec = parse_float_spec(
            'border-style=dotted border-width=2 border-radius=6px border-color=red border-active-color=#00ff00',
            'shadow=10px shadow-color=navy@0.25 shadow-offset=3,-4',
        )
        self.ae(
            (spec.border_style, spec.border_width, spec.border_radius, spec.border_color, spec.border_active_color),
            ('dotted', (2, 'pt'), (6, 'px'), 0xFF0000, 0x00FF00),
        )
        self.ae((spec.shadow, spec.shadow_color, spec.shadow_opacity, spec.shadow_offset), ((10, 'px'), 0x000080, 0.25, (3, -4)))
        self.ae(parse_float_spec(spec.as_spec_string), spec)
        self.ae(parse_float_spec('shadow=10px', 'shadow=none').shadow, None)
        self.ae(parse_float_spec('shadow=0').shadow, None)
        self.ae(parse_float_spec('shadow-color=red').shadow_opacity, 0.4)
        self.ae(FloatSpec().as_spec_string, '')
        self.ae(parse_float_spec().as_launch_args('tab'), ['--type=float-tab'])
        spec = parse_float_spec('anchor=bottom size=40x50% offset=-3,2 focusable=no opacity=0.75 title-bar=yes')
        args = spec.as_launch_args('window')
        self.ae(args, ['--type=float-window', '--float-spec=size=40x50% anchor=bottom offset=-3,2 opacity=0.75 focusable=no title-bar=yes'])
        self.ae(
            spec.as_dict(),
            {
                'anchor': 'bottom',
                'size': '40x50%',
                'offset': '-3,2',
                'focusable': False,
                'opacity': 0.75,
                'title_bar': True,
                'hidden': False,
                'border_style': 'solid',
                'border_width': None,
                'border_radius': None,
                'border_color': None,
                'border_active_color': None,
                'shadow': None,
                'shadow_color': '#000000',
                'shadow_opacity': 0.4,
                'shadow_offset': '0,0',
                'modal': False,
                'cascade': '0,0',
                'on_last_window_close': 'close',
                'spec': 'size=40x50% anchor=bottom offset=-3,2 opacity=0.75 focusable=no title-bar=yes',
            },
        )
        # The launch arguments round trip, as is needed for sessions
        opts = parse_launch_args(args)[0]
        self.ae(opts.type, 'float-window')
        self.ae(parse_float_spec(*opts.float_spec), spec)
        opts = parse_launch_args(parse_float_spec().as_launch_args('os-window'))[0]
        self.ae(opts.type, 'float-os-window')
        self.ae(parse_float_spec(*opts.float_spec), FloatSpec())
        spec = parse_float_spec('size=10x5 on-last-window-close=promote')
        self.ae(spec.as_spec_string, 'size=10x5 on-last-window-close=promote')
        self.ae(parse_float_spec(*parse_launch_args(spec.as_launch_args('tab'))[0].float_spec), spec)
        self.ae(parse_float_spec('on-last-window-close=close', base=spec).as_spec_string, 'size=10x5')
        # Modal windows
        spec = parse_float_spec('size=10x5 modal=yes')
        self.assertTrue(spec.modal)
        self.assertFalse(FloatSpec().modal)
        self.ae(spec.as_spec_string, 'size=10x5 modal=yes')
        self.assertTrue(spec.as_dict()['modal'])
        self.ae(parse_float_spec(*parse_launch_args(spec.as_launch_args('tab'))[0].float_spec), spec)
        self.assertFalse(parse_float_spec('modal=yes', 'modal=no focusable=no').modal)
        opts = parse_launch_args(['--float-spec', 'size=10x5', '--float-spec', 'anchor=top'])[0]
        self.ae(parse_float_spec(*opts.float_spec), parse_float_spec('size=10x5 anchor=top'))

    def test_cascade_parsing(self):
        self.ae(FloatSpec().cascade, (0, 0))
        for val in ('yes', 'Y', 'true'):
            self.ae(parse_float_spec(f'cascade={val}').cascade, (2, 1))
        self.ae(parse_float_spec('cascade=yes', 'cascade=no').cascade, (0, 0))
        spec = parse_float_spec('cascade=1.5,-0.25')
        self.ae(spec.cascade, (1.5, -0.25))
        self.ae(spec.as_spec_string, 'cascade=1.5,-0.25')
        self.ae(spec.as_dict()['cascade'], '1.5,-0.25')
        self.ae(parse_float_spec(*parse_launch_args(spec.as_launch_args('tab'))[0].float_spec), spec)
        self.ae(parse_float_spec('cascade=y').as_spec_string, 'cascade=2,1')

    def test_cascade(self):
        tab, q, windows = self.make_float_tab()
        w, h = 10 * CELL_WIDTH + 2 * DECORATION, 5 * CELL_HEIGHT + 2 * DECORATION
        cx, cy = (1000 - w) // 2, (600 - h) // 2

        def add(win_id, spec='size=10x5 cascade=yes'):
            f = self.add_tab_float(tab, win_id, spec)
            return f, windows.group_for_window(f)

        def pos(f):
            return region_of(f)[:2]

        def step(n, x=2, y=1):
            return cx + n * x * CELL_WIDTH, cy + n * y * CELL_HEIGHT

        (a, ag), (b, bg), (c, cg) = add(10), add(11), add(12)
        self.ae([pos(x) for x in (a, b, c)], [step(0), step(1), step(2)])
        # The steps are part of the offset, so they are kept in sessions and seen by kitten @ ls
        self.ae([g.floating.offset_as_string for g in (ag, bg, cg)], ['0,0', '2,1', '4,2'])
        self.ae(bg.floating.as_spec_string, 'size=10x5 offset=2,1 cascade=2,1')
        # Floats that are placed elsewhere are not moved
        o, og = add(20, 'size=11x5 cascade=yes')
        self.ae(og.floating.as_spec_string, 'size=11x5 cascade=2,1')
        # Closing a float frees its place for the next one and the others stay put
        windows.remove_window(b)
        tab.relayout()
        self.ae(pos(c), step(2))
        d, dg = add(13, 'size=10x5 cascade=1.5,0.5')
        self.ae(pos(d), (cx + 15, cy + 10))
        b, bg = add(11)
        self.ae(pos(b), step(1))
        # Floats that do not cascade are avoided, but are not moved themselves
        tab.set_float_hidden(a, True)
        plain, pg = add(14, 'size=10x5')
        self.ae(pos(plain), step(0))
        # Showing a float moves it, if it is over another one
        tab.set_float_hidden(a, False)
        self.ae(pos(a), step(3))
        # Moving a float does not cascade it
        self.assertTrue(tab.set_float_box(cg, *tab.float_box(ag)))
        self.ae(pos(c), pos(a))
        # Changing its placement or size cascades it, other changes do not
        self.assertTrue(tab.set_float_spec(c, cg.floating._replace(opacity=0.5)))
        self.ae(pos(c), pos(a))
        self.assertTrue(tab.set_float_spec(c, parse_float_spec('size=10x5 cascade=yes')))
        self.ae(pos(c), step(2))
        self.ae(tab.resize_float(og, -1, True), None)
        self.ae(pos(o), step(4))

    def test_cascade_limits(self):
        tab, q, windows = self.make_float_tab()
        w, h = 10 * CELL_WIDTH + 2 * DECORATION, 5 * CELL_HEIGHT + 2 * DECORATION

        def positions(spec, n=3):
            for g in tuple(windows.tab_floats):
                for x in tuple(g):
                    windows.remove_window(x)
            return [region_of(self.add_tab_float(tab, 10 + i, spec))[:2] for i in range(n)]

        # Floats anchored at the right or bottom move away from that edge
        self.ae(positions('size=10x5 anchor=bottom-right cascade=yes', 2), [(1000 - w, 600 - h), (1000 - w - 2 * CELL_WIDTH, 600 - h - CELL_HEIGHT)])
        self.ae(positions('size=10x5 anchor=top-right cascade=yes', 2), [(1000 - w, 0), (1000 - w - 2 * CELL_WIDTH, CELL_HEIGHT)])
        # Floats that are kept inside the area along one axis still move along the other
        self.ae(positions('size=100%x5 cascade=yes'), [(0, (600 - h) // 2 + i * CELL_HEIGHT) for i in range(3)])
        self.ae(positions('size=10x5 anchor=top-left offset=-3,0 cascade=yes'), [(0, 0), (0, CELL_HEIGHT), (CELL_WIDTH, 2 * CELL_HEIGHT)])
        # Several steps may be needed to move off a clamped or rounded position
        self.ae(positions('size=10x5 anchor=top-left offset=-4,-2 cascade=yes', 2), [(0, 0), (2 * CELL_WIDTH, CELL_HEIGHT)])
        self.ae(positions('size=10x5 anchor=top-left cascade=0.06,0'), [(0, 0), (1, 0), (2, 0)])
        self.ae(windows.tab_floats[-1].floating.offset_as_string, '0.18,0')
        self.ae(positions('size=10x5 anchor=top-left offset=-1e308,0 cascade=0.06,0', 2), [(0, 0), (1, 0)])
        # With no room to move, floats are not moved
        self.ae(positions('size=10x5 anchor=top-left cascade=-2,-1', 2), [(0, 0), (0, 0)])
        self.ae(positions('size=100%x100% cascade=yes', 2), [(0, 0), (0, 0)])
        # The last step is cut short by the edge of the area, after that there is
        # no room and the float is not moved
        rows = (600 - h) // CELL_HEIGHT
        self.ae(positions('size=10x5 anchor=top-left cascade=0,1', rows + 3)[-3:], [(0, rows * CELL_HEIGHT), (0, 600 - h), (0, 0)])

    def test_cascade_in_window_floats(self):
        tab, q, windows = self.make_float_tab(2)
        owner = windows.groups[0]
        spec = parse_float_spec('size=5x2 cascade=yes')
        fs = [CountingWindow(10 + i) for i in range(3)]
        for f in fs[:2]:
            q.add_window(windows, f, floating=spec, dock_owner=owner)
        # Floats over different things do not move each other, floats added
        # together are moved in the order they were added
        q.add_window(windows, fs[2], floating=spec)
        q(windows)
        self.ae([windows.group_for_window(f).floating.offset_as_string for f in fs], ['0,0', '2,1', '0,0'])

    def test_float_region(self):
        def region(size='50%x50%', anchor='center', offset='0,0', area=VIEWPORT):
            g = WindowGroup(floating=parse_float_spec(f'anchor={anchor} size={size} offset={offset}'))
            g.add_window(CountingWindow(1))
            return rect(float_region(area, g, CELL_WIDTH, CELL_HEIGHT))

        w, h = 10 * CELL_WIDTH + 2 * DECORATION, 5 * CELL_HEIGHT + 2 * DECORATION
        self.ae(region(), (250, 150, 750, 450))
        self.ae(region('10x5', 'top-left'), (0, 0, w, h))
        self.ae(region('10x5', 'top-left', '2,1'), (2 * CELL_WIDTH, CELL_HEIGHT, 2 * CELL_WIDTH + w, CELL_HEIGHT + h))
        self.ae(region('10x5', 'bottom-right'), (1000 - w, 600 - h, 1000, 600))
        # Fractional offsets are rounded to the nearest pixel
        self.ae(region('10x5', 'top-left', '2.5,1.26'), (25, 25, 25 + w, 25 + h))
        self.ae(region('10x5', 'bottom-right', '-1,-1'), (1000 - w - CELL_WIDTH, 600 - h - CELL_HEIGHT, 1000 - CELL_WIDTH, 600 - CELL_HEIGHT))
        self.ae(region('10x5', 'top'), ((1000 - w) // 2, 0, (1000 - w) // 2 + w, h))
        self.ae(region('10x5', 'left'), (0, (600 - h) // 2, w, (600 - h) // 2 + h))
        self.ae(region('10x5', 'right'), (1000 - w, (600 - h) // 2, 1000, (600 - h) // 2 + h))
        self.ae(region('10x5', 'bottom'), ((1000 - w) // 2, 600 - h, (1000 - w) // 2 + w, 600))
        # Floats are kept inside their area
        self.ae(region('10x5', 'top-left', '-100,-100'), (0, 0, w, h))
        self.ae(region('10x5', 'bottom-right', '100,100'), (1000 - w, 600 - h, 1000, 600))
        # and shrunk to fit it
        self.ae(region('1000x1000'), (0, 0, 1000, 600))
        self.ae(region('100%x100%'), (0, 0, 1000, 600))
        # Placement is relative to the area
        area = make_region(100, 50, 400, 300)
        self.ae(region('10x5', 'top-left', '1,1', area), (100 + CELL_WIDTH, 50 + CELL_HEIGHT, 100 + CELL_WIDTH + w, 50 + CELL_HEIGHT + h))
        self.ae(region('50%x50%', 'center', '0,0', area), (200, 125, 400, 275))
        # An empty area gives an empty region
        self.ae(region(area=make_region(0, 0, 0, 0)), (0, 0, 0, 0))

    def test_tab_floats(self):
        q = make_layout(Tall)
        windows = make_windows(q, 2)
        q(windows)
        layout_geometries = [w.geometry for w in windows]
        f = add_float(q, windows, 10, '10x5', 'top-left', '1,1')
        passive = add_float(q, windows, 11, focusable=False)
        q(windows)
        # floats are not part of the layout and do not change the geometry of the windows in it
        self.ae(windows.num_groups, 2)
        self.ae(len(windows), 4)
        self.ae([w.geometry for w in windows][:2], layout_geometries)
        self.ae(region_of(f), (CELL_WIDTH, CELL_HEIGHT, CELL_WIDTH + 10 * CELL_WIDTH + 2 * DECORATION, CELL_HEIGHT + 5 * CELL_HEIGHT + 2 * DECORATION))
        self.ae((f.geometry.xnum, f.geometry.ynum), (10, 5))
        self.ae(region_of(passive), (250, 150, 750, 450))
        # the focusable float took focus, the other did not
        self.assertIs(windows.active_window, f)
        fg, pg = windows.group_for_window(f), windows.group_for_window(passive)
        self.assertIs(windows.active_float, fg)
        self.assertIsNone(windows.active_dock)
        self.assertIs(windows.active_main_group, windows.groups[0])
        self.ae(windows.tab_floats, [fg, pg])
        self.assertTrue(fg.is_attached)
        self.assertFalse(windows.groups[0].is_attached)
        self.assertFalse(pg.focusable)
        # floats are drawn after the windows of the layout, in the order they were created
        self.ae([g.id for g in windows.iter_visible_groups()], [windows.groups[0].id, windows.groups[1].id, fg.id, pg.id])
        self.ae(fg.as_simple_dict(), {'id': fg.id, 'windows': [10], 'float': {**fg.floating.as_dict(), 'scope': 'tab'}})
        self.ae(windows.serialize_state()['tab_floats'][0]['float']['scope'], 'tab')
        # floats have no neighbors, are not neighbors of other windows and are not affected by layout actions
        self.ae(q.neighbors_for_any_window(f, windows), {})
        self.assertNotIn(fg.id, [x for v in q.neighbors_for_any_window(windows.id_map[1], windows).values() for x in v])
        self.assertFalse(q.move_window(windows, 1))
        # focusable floats are numbered after the normal groups
        self.ae([(n, w.id) for n, w in windows.iter_windows_with_number()], [(0, 1), (1, 2), (2, 10)])
        windows.set_active_group_idx(1)
        self.assertIs(windows.active_window, windows.id_map[2])
        self.assertIsNone(windows.active_float)
        windows.set_active_window_group_for(passive)
        self.assertIs(windows.active_window, windows.id_map[2])
        windows.set_active_window_group_for(f)
        self.assertIs(windows.active_window, f)
        windows.make_previous_group_active()
        self.assertIs(windows.active_window, windows.id_map[2])
        # removing a focused float returns the focus to the normal group that was active
        windows.set_active_window_group_for(f)
        windows.remove_window(f)
        self.assertIs(windows.active_window, windows.id_map[2])
        self.ae(windows.tab_floats, [pg])

    def test_floats_do_not_change_single_window_layout(self):
        self.set_options({'tab_bar_style': 'hidden', 'window_border_width': '2px', 'draw_minimal_borders': False})
        q = make_layout(Tall)
        windows = make_windows(q, 1)
        q(windows)
        geometry = windows.id_map[1].geometry
        add_float(q, windows, 10)
        q(windows)
        self.assertFalse(windows.has_more_than_one_visible_group)
        self.ae(windows.id_map[1].geometry, geometry)

    def test_float_title_bar(self):
        q = make_layout(Tall)
        windows = make_windows(q, 1)
        f = add_float(q, windows, 10, '10x5', title_bar=True)
        g = add_float(q, windows, 11, '10x5')
        q(windows)
        self.assertTrue(f.show_title_bar)
        self.assertFalse(g.show_title_bar)
        self.assertFalse(windows.id_map[1].show_title_bar)

    def test_window_floats(self):
        q = make_layout(Tall)
        windows = make_windows(q, 2)
        owner = windows.groups[1]
        f = add_float(q, windows, 10, '50%x50%', owner=owner)
        q(windows)
        fg = windows.group_for_window(f)
        self.ae(owner.floats, [fg])
        self.assertIs(windows.dock_owner(fg), owner)
        self.ae(fg.float_as_dict()['scope'], 'window')
        self.ae(owner.as_simple_dict()['floats'], [fg.id])
        # The float is placed within its owner
        orect = rect(outer_region_of(owner.geometry))
        frect = region_of(f)
        self.assertTrue(orect[0] <= frect[0] and orect[1] <= frect[1] and frect[2] <= orect[2] and frect[3] <= orect[3], f'{frect} not inside {orect}')
        self.ae(frect[2] - frect[0], (orect[2] - orect[0]) // 2)
        # Focusing the float makes its owner the active normal group
        windows.set_active_group_idx(0)
        windows.set_active_window_group_for(f)
        self.assertIs(windows.active_main_group, owner)
        # New windows are never placed next to floats
        self.assertIs(windows.main_window_for(f), windows.id_map[2])
        # Floats cannot float over floats or docks
        with self.assertRaises(ValueError):
            add_float(q, windows, 11, owner=fg)
        with self.assertRaises(ValueError):
            q.add_window(windows, CountingWindow(12), dock=None, floating=parse_float_spec(), dock_owner=WindowGroup())

    def test_window_floats_hidden_with_owner(self):
        q = make_layout(Stack)
        windows = make_windows(q, 2)
        windows.set_active_group_idx(0)
        f = add_float(q, windows, 10, owner=windows.groups[1])
        t = add_float(q, windows, 11)
        windows.set_active_group_idx(0)
        q(windows)
        self.assertFalse(f.is_visible_in_layout)
        self.assertTrue(t.is_visible_in_layout)
        self.assertNotIn(windows.group_for_window(f), list(windows.iter_visible_groups()))
        windows.set_active_group_idx(1)
        q(windows)
        self.assertTrue(f.is_visible_in_layout)

    def test_closing_float_restores_previous_focus(self):
        tab, q, windows = self.make_float_tab()
        main = windows.active_window
        a = self.add_tab_float(tab, 10)
        b = self.add_tab_float(tab, 11)
        c = self.add_tab_float(tab, 12)
        overlay = CountingWindow(13)
        q.add_window(windows, overlay, overlay_for=c.id)
        for closing, previous in ((overlay, c), (c, b), (b, a), (a, main)):
            self.assertIs(windows.active_window, closing)
            with patch.object(previous, 'focus_changed') as focused:
                windows.remove_window(closing)
                focused.assert_called_once_with(True)
            self.assertIs(windows.active_window, previous)
        # The closed groups do not remain in the focus history
        self.ae(list(windows.active_group_history), [windows.active_group.id])

        # Closing a modal popup focuses the float below it
        a = self.add_tab_float(tab, 20)
        m = self.add_tab_float(tab, 21)
        m.is_modal_popup = True
        windows.remove_window(m)
        self.assertIs(windows.active_window, a)
        windows.remove_window(a)
        self.assertIs(windows.active_window, main)

        # Closing a float over a window focuses the window focused before it,
        # which need not be its owner
        tab, q, windows = self.make_float_tab(3)
        owner, other = windows.groups[0], windows.all_windows[2]
        windows.set_active_window_group_for(other)
        f = CountingWindow(10)
        q.add_window(windows, f, floating=parse_float_spec('size=10x5'), dock_owner=owner)
        self.assertIs(windows.active_window, f)
        windows.remove_window(f)
        self.assertIs(windows.active_window, other)

        # With no usable focus history, the focus goes to the owner
        f = CountingWindow(11)
        q.add_window(windows, f, floating=parse_float_spec('size=10x5'), dock_owner=owner)
        windows.active_group_history.clear()
        windows.remove_window(f)
        self.assertIs(windows.active_main_group, owner)

    def test_closing_windows_closes_floats(self):
        q = make_layout(Tall)
        windows = make_windows(q, 2)
        tab_float = add_float(q, windows, 10)
        owned = add_float(q, windows, 11, owner=windows.groups[1])
        boss = SimpleNamespace(mark_window_for_close=Mock())
        tab = SimpleNamespace(id=2, os_window_id=1, windows=windows, post_window_removal_update=Mock())
        remove = RealTab.remove_window.__get__(tab)
        with patch('kitty.tabs.remove_window'), patch('kitty.tabs.get_boss', return_value=boss):
            windows.set_active_group_idx(0)
            windows.set_active_window_group_for(owned)
            remove(windows.id_map[2])
            self.ae([c.args[0] for c in boss.mark_window_for_close.call_args_list], [owned])
            # The float was orphaned, so the focus moves to the previously active group
            self.assertIsNone(windows.active_float)
            self.assertIs(windows.active_window, windows.id_map[1])
            boss.mark_window_for_close.reset_mock()
            remove(owned)
            self.ae(windows.orphaned_docks, [])
            boss.mark_window_for_close.assert_not_called()
            remove(windows.id_map[1])
            self.ae([c.args[0] for c in boss.mark_window_for_close.call_args_list], [tab_float])

    def test_promoting_floats(self):
        promote = 'size=10x5 on-last-window-close=promote'

        def setup(*specs, num_windows=1):
            tab, q, windows = self.make_float_tab(num_windows)
            tab.post_window_removal_update = tab.relayout
            for name in ('remove_window', 'detach_window'):
                setattr(tab, name, getattr(RealTab, name).__get__(tab))
            return tab, windows, [self.add_tab_float(tab, 10 + i, spec) for i, spec in enumerate(specs)]

        def remove(tab, *removed):
            boss = SimpleNamespace(mark_window_for_close=Mock())
            with patch('kitty.tabs.remove_window'), patch('kitty.tabs.get_boss', return_value=boss):
                for w in removed:
                    tab.remove_window(w)
            return [c.args[0] for c in boss.mark_window_for_close.call_args_list]

        def state(windows):
            return [w.id for g in windows.groups for w in g], [w.id for g in windows.tab_floats for w in g]

        # Only one float is promoted, everything else in the tab remains
        tab, windows, (a, b, c) = setup(promote, 'size=10x5', promote, num_windows=2)
        dock = add_dock(tab.current_layout, windows, 20)
        first, second = windows.id_map[1], windows.id_map[2]
        tab.set_active_window(first)
        self.ae(remove(tab, second), [])
        self.ae(state(windows), ([1], [10, 11, 12]))
        tab.set_active_window(a)
        tab.set_active_window(first)
        self.ae(remove(tab, first), [])
        self.ae(state(windows), ([10], [11, 12]))  # the most recently focused one
        group = windows.groups[0]
        self.assertFalse(group.is_attached)
        self.assertIsNone(group.floating)
        self.assertIs(windows.active_window, a)
        self.assertTrue(a.focused)
        # It uses all the space apart from the dock
        self.ae(region_of(a)[:3], (0, 0, 1000))
        self.assertTrue(dock.is_visible_in_layout)
        # Now it is the last normal window
        self.ae(remove(tab, a), [])
        self.ae(state(windows), ([12], [11]))
        self.ae({w.id for w in remove(tab, c)}, {11, 20})

        # A float that has the focus keeps it, along with its overlays
        tab, windows, (a, b) = setup(promote, promote)
        overlay = CountingWindow(15)
        tab.current_layout.add_window(windows, overlay, overlay_for=a.id)
        self.assertIs(windows.active_window, overlay)
        self.ae(remove(tab, windows.id_map[1]), [])
        self.ae(state(windows), ([10, 15], [11]))
        self.assertIs(windows.active_window, overlay)
        self.assertIsNone(windows.active_attached)

        # The focus stays in a float that is not promoted
        tab, windows, (a, b) = setup(promote, 'size=10x5')
        self.ae(remove(tab, windows.id_map[1]), [])
        self.ae(state(windows), ([10], [11]))
        self.assertIs(windows.active_window, b)

        # Hidden floats are promoted only if there are no others, and are then shown
        tab, windows, (a, b) = setup(promote, promote + ' hidden=yes')
        self.ae(remove(tab, windows.id_map[1]), [])
        self.ae(state(windows), ([10], [11]))
        self.assertFalse(b.is_visible_in_layout)
        self.ae(remove(tab, a), [])
        self.ae(state(windows), ([11], []))
        self.assertTrue(b.is_visible_in_layout)
        self.assertIs(windows.active_window, b)

        # When the whole tab is being closed nothing is promoted
        tab, windows, (a, b) = setup(promote, promote)
        for w in windows:
            w.marked_for_close = True
        b.marked_for_close = False
        self.assertIs(windows.float_to_promote(), windows.group_for_window(b))
        b.marked_for_close = True
        self.ae({w.id for w in remove(tab, windows.id_map[1])}, {10, 11})
        self.ae(state(windows), ([], [10, 11]))

        # Moving the last window to another tab takes only the floats over it along
        tab, windows, (a,) = setup(promote)
        owned = add_float(tab.current_layout, windows, 16, owner=windows.groups[0])
        main = windows.id_map[1]
        with patch('kitty.tabs.detach_window'), patch('kitty.tabs.get_boss') as boss:
            detached = tab.detach_window(main)
            boss.return_value.mark_window_for_close.assert_not_called()
        self.ae(detached.windows, (main,))
        self.ae([ws for _, ws in detached.floats], [(owned,)])
        self.ae(state(windows), ([10], []))

    def test_mark_window_for_close_sets_flag(self):
        from kitty.boss import Boss

        boss = SimpleNamespace(child_monitor=Mock(), active_window=None, window_id_map={})
        w = CountingWindow(1)
        Boss.mark_window_for_close.__get__(boss)(w)
        self.assertTrue(w.marked_for_close)
        boss.child_monitor.mark_for_close.assert_called_once_with(1)

    def test_close_other_windows_keeps_active_attached_window(self):
        self.patch_c_calls()
        for scope in ('float-window', 'float-tab', 'float-os-window', 'dock-window', 'dock-tab'):
            with self.subTest(scope=scope):
                window_owned = scope in ('float-window', 'dock-window')
                tab = OSWindowTab(OSWindowTabManager(), 2, 1, 2)
                windows, layout = tab.windows, tab.current_layout
                windows.hosts_os_window_docks = True
                attached = CountingWindow(10)
                owner = windows.groups[0] if window_owned else None
                spec = {'dock': dock_spec('bottom', '1')} if scope.startswith('dock-') else {'floating': parse_float_spec()}
                layout.add_window(windows, attached, dock_owner=owner, os_window_dock=scope == 'float-os-window', **spec)
                active = attached
                if window_owned:
                    active = CountingWindow(11)
                    layout.add_window(windows, active, overlay_for=attached.id)
                # Docks and floats remain attached, along with the normal window they need
                host = windows.id_map[1 if window_owned else 2]
                self.assertIs(tab.active_window, active)
                tab.title_changed = Mock()
                for name in ('remove_window', 'post_window_removal_update'):
                    setattr(tab, name, getattr(RealTab, name).__get__(tab))
                boss = SimpleNamespace(mark_window_for_close=Mock())
                with patch('kitty.tabs.remove_window'), patch('kitty.tabs.get_boss', return_value=boss):
                    RealTab.close_other_windows_in_tab(tab)

                boss.mark_window_for_close.assert_not_called()
                self.assertIs(tab.active_window, active)
                if scope == 'float-os-window':
                    self.ae(list(windows), [active])
                    self.assertTrue(windows.is_in_os_window_scope(active))
                    self.ae(len(windows.groups), 0)
                    continue
                self.ae(set(windows), {active, host})
                self.ae(windows.groups[0].windows, [host])
                group = windows.active_attached
                self.assertIs(group, windows.group_for_window(active))
                self.ae(group.dock is not None, scope.startswith('dock-'))
                self.ae(group.floating is not None, not scope.startswith('dock-'))
                self.assertIs(windows.dock_owner(group), windows.groups[0] if window_owned else None)

    def test_detach_and_attach_carry_floats(self):
        q = make_layout(Tall)
        windows = make_windows(q, 2)
        owner = windows.groups[0]
        f = add_float(q, windows, 10, '10x5', 'top-right', owner=owner)
        f_overlay = CountingWindow(11)
        q.add_window(windows, f_overlay, overlay_for=f.id)
        boss = SimpleNamespace(mark_window_for_close=Mock())

        def make_tab(windows):
            tab = SimpleNamespace(id=2, os_window_id=1, current_layout=q, windows=windows, mark_tab_bar_dirty=Mock(), relayout=Mock())
            tab.post_window_removal_update = Mock()
            for name in ('remove_window', 'detach_window', '_add_window', '_take_ownership_of_window', 'attach_window', 'attach_windows', 'set_active_window'):
                setattr(tab, name, getattr(RealTab, name).__get__(tab))
            return tab

        src = make_tab(windows)
        for w in windows:
            w.change_tab = Mock()
        with patch('kitty.tabs.detach_window'), patch('kitty.tabs.get_boss', return_value=boss):
            detached = src.detach_window(windows.id_map[1])
        self.assertIsInstance(detached, DetachedGroup)
        self.ae([w.id for w in detached.windows], [1])
        self.ae(detached.docks, ())
        self.ae([(spec.anchor, [w.id for w in ws]) for spec, ws in detached.floats], [('top-right', [10, 11])])
        self.ae([w.id for w in windows], [2])
        boss.mark_window_for_close.assert_not_called()

        dest_windows = make_windows(q, 0)
        dest_windows.add_window(CountingWindow(5))
        dest = make_tab(dest_windows)
        with patch('kitty.tabs.attach_window'):
            dest.attach_windows(detached)
        new_owner = dest_windows.group_for_window(detached.windows[0])
        self.ae([[w.id for w in d] for d in new_owner.floats], [[10, 11]])
        self.ae(new_owner.floats[0].floating, parse_float_spec('anchor=top-right size=10x5'))
        self.assertIs(dest_windows.active_window, detached.windows[0])

    def test_os_window_floats(self):
        reset_group_id_counter()
        tm = OSWindowTabManager()
        t1, t2 = OSWindowTab(tm, 101, 1, 2), OSWindowTab(tm, 102, 3)
        c_calls = self.patch_c_calls()

        def switch_to(tab):
            tm.active_tab = tab
            tm.sync_os_window_docks()

        switch_to(t1)
        with self.assertRaises(ValueError):
            t2.current_layout.add_window(t2.windows, CountingWindow(99), floating=parse_float_spec(), os_window_dock=True)
        f = CountingWindow(10)
        t1.current_layout.add_window(t1.windows, f, floating=parse_float_spec('anchor=top-left size=10x5'), os_window_dock=True)
        tab_float = add_float(t1.current_layout, t1.windows, 11)
        group = t1.windows.group_for_window(f)
        self.ae(tm.os_window_floats, [group])
        self.ae(tm.os_window_docks, [])
        self.ae(group.float_as_dict()['scope'], 'os-window')
        self.assertTrue(t1.windows.is_os_window_float(group))
        self.assertTrue(t1.windows.is_in_os_window_scope(f))
        self.assertFalse(t1.windows.is_in_os_window_scope(tab_float))
        self.assertFalse(t1.windows.is_in_os_window_dock(f))
        self.ae([w.id for w in t1.windows.iter_tab_windows()], [1, 2, 11])
        self.ae(t1.windows.serialize_state()['os_window_floats'][0]['float']['scope'], 'os-window')
        t1.relayout()
        geometry = f.geometry
        self.ae(region_of(f), (0, 0, 10 * CELL_WIDTH + 2 * DECORATION, 5 * CELL_HEIGHT + 2 * DECORATION))
        # OS window floats do not reserve space in the tabs
        t2.relayout()
        self.ae(region_of(t2.windows.id_map[3]), (0, 0, 1000, 600))

        # Focus the float and switch tabs, it moves to the new tab
        t1.windows.set_active_window_group_for(f)
        self.assertIs(t1.active_window, f)
        switch_to(t2)
        c_calls['move_window_to_tab'].assert_called_once_with(1, 101, 102, 10)
        self.assertIs(f.tab, t2)
        self.assertNotIn(f, t1.windows)
        self.assertIn(f, t2.windows)
        self.assertIsNone(t1.windows.active_float)
        self.assertIs(t1.active_window, t1.windows.id_map[2])
        self.assertIs(t2.active_window, t2.windows.id_map[3])
        self.ae(f.geometry, geometry)
        self.assertTrue(f.is_visible_in_layout)
        self.ae(list(t2.windows.hosted_os_window_floats()), tm.os_window_floats)
        self.ae(list(t1.windows.hosted_os_window_floats()), [])
        self.assertIn(tab_float, t1.windows)
        self.ae([w.id for w in t2.windows.iter_tab_windows()], [3])

        # Parking and syncing
        tm.park_os_window_docks(t2)
        c_calls['detach_window'].assert_called_once_with(1, 102, 10)
        self.assertNotIn(f, t2.windows)
        switch_to(t1)
        c_calls['attach_window'].assert_called_once_with(1, 101, 10)
        self.assertIn(f, t1.windows)

        # Closing the float removes it from the OS window
        t1.windows.remove_window(f)
        self.ae(tm.os_window_floats, [])

    def test_floats_do_not_use_single_window_spacing(self):
        self.set_options(
            {
                'tab_bar_style': 'hidden',
                'window_margin_width': FloatEdges(1, 1, 1, 1),
                'single_window_margin_width': FloatEdges(7, 7, 7, 7),
                'window_padding_width': FloatEdges(2, 2, 2, 2),
                'single_window_padding_width': FloatEdges(9, 9, 9, 9),
            }
        )
        reset_group_id_counter()
        tm = OSWindowTabManager()
        self.patch_c_calls()
        tab = OSWindowTab(tm, 101)
        tm.active_tab = tab
        tm.sync_os_window_docks()

        class SpacingWindow(CountingWindow):
            "Uses the spacing logic of real windows"

            os_window_id = 1
            uses_single_window_spacing = RealWindow.uses_single_window_spacing
            default_margin = RealWindow.default_margin
            effective_padding = RealWindow.effective_padding
            configured_padding = RealWindow.configured_padding

            def tabref(self):
                return tab

            def spacing(self):
                return self.default_margin('left'), self.effective_padding('left')

        main, tab_float, os_float = SpacingWindow(1), SpacingWindow(10), SpacingWindow(11)
        tab.current_layout.add_window(tab.windows, main)
        tab.current_layout.add_window(tab.windows, tab_float, floating=parse_float_spec())
        tab.current_layout.add_window(tab.windows, os_float, floating=parse_float_spec(), os_window_dock=True)
        with patch('kitty.window.pt_to_px', side_effect=lambda val, os_window_id: round(val)):
            self.assertTrue(tab.has_single_window_visible())
            self.ae(main.spacing(), (7, 9))
            self.ae(tab_float.spacing(), (1, 2))
            self.ae(os_float.spacing(), (1, 2))

    def test_title_bar_is_added_to_size(self):
        q = make_layout(Tall)
        windows = make_windows(q, 1)
        f = add_float(q, windows, 10, '10x5', 'top-left', title_bar=True)
        g = add_float(q, windows, 11, '10x5', 'top-left')
        q(windows)
        # The geometry includes the title bar row, so the content has the requested five rows
        self.ae((f.geometry.xnum, f.geometry.ynum), (10, 6))
        self.ae((g.geometry.xnum, g.geometry.ynum), (10, 5))

    def test_floats_are_not_drop_targets(self):
        from kitty.tabs import TabManager as RealTabManager

        q = make_layout(Tall)
        windows = make_windows(q, 3)
        f = add_float(q, windows, 10, focusable=False)
        tab = SimpleNamespace(windows=windows, current_layout=q)
        for w in windows:
            w.tabref = lambda: tab
        tm = SimpleNamespace(_pointer_in_title_bar_of=lambda w, y: True)
        boss = SimpleNamespace(window_id_map=windows.id_map)
        target = RealTabManager._window_drop_target.__get__(tm)
        with patch('kitty.tabs.get_boss', return_value=boss):
            self.assertIsNotNone(target(tab, 1, windows.id_map[3], 0, 0))
            self.assertIsNone(target(tab, f.id, windows.id_map[3], 0, 0))
            self.assertIsNone(target(tab, 1, f, 0, 0))

    def test_session_round_trip(self):
        from kitty.launch import dock_spec_from_opts
        from kitty.session import parse_session
        from kitty.types import parse_dock_spec

        q = make_layout(Tall)
        windows = make_windows(q, 0)
        windows.add_window(SessionWindow(1))
        windows.add_window(SessionWindow(2))
        owner = windows.groups[1]
        specs = {
            10: parse_float_spec('anchor=top-right size=40x50% title-bar=yes'),
            11: parse_float_spec('focusable=no opacity=0.5'),
        }
        dock = parse_dock_spec('edge=left size=20% focusable=no')
        q.add_window(windows, SessionWindow(10), floating=specs[10], dock_owner=owner)
        q.add_window(windows, SessionWindow(11), floating=specs[11])
        q.add_window(windows, SessionWindow(12), dock=dock)
        # Modal windows are not saved, nor are overlays over them
        q.add_window(windows, SessionWindow(13), floating=parse_float_spec('modal=yes'), dock_owner=owner)
        q.add_window(windows, SessionWindow(14), overlay_for=13)
        self.assertIs(windows.group_for_window(14), windows.group_for_window(13))
        q.add_window(windows, SessionWindow(15), floating=parse_float_spec('modal=yes'))
        tab = SimpleNamespace(windows=windows, enabled_layouts=['tall'], _current_layout_name='tall', name='t', serialize_layout_state_for_session=dict)
        lines = RealTab.serialize_state_as_session(cast(RealTab, tab), '', None, SaveAsSessionOptions())
        text = '\n'.join(lines)
        # The window float is written right after its owner
        titles = [line.split()[1] for line in lines if line.startswith('launch')]
        self.ae(titles, ['--title=w1', '--title=w2', '--title=w10', '--title=w12', '--title=w11'])

        def focused_title(lines):
            i = lines.index('focus')
            return lines[i - 1].split()[1]

        # When a modal window has the focus, the window that had it before is focused
        windows.set_active_window_group_for(1)
        windows.set_active_window_group_for(15)
        self.ae(windows.active_window.id, 15)
        self.ae(focused_title(RealTab.serialize_state_as_session(cast(RealTab, tab), '', None, SaveAsSessionOptions())), '--title=w1')
        windows.set_active_window_group_for(2)
        self.ae(focused_title(RealTab.serialize_state_as_session(cast(RealTab, tab), '', None, SaveAsSessionOptions())), '--title=w2')
        (session,) = parse_session(text, self.set_options({'tab_bar_style': 'hidden'}))
        opts = {w.launch_spec.opts.window_title: w.launch_spec.opts for w in session.tabs[-1].windows}
        self.ae(opts['w10'].type, 'float-window')
        self.ae(parse_float_spec(*opts['w10'].float_spec), specs[10])
        self.ae(opts['w11'].type, 'float-tab')
        self.ae(parse_float_spec(*opts['w11'].float_spec), specs[11])
        self.ae(opts['w12'].type, 'tab-dock')
        self.ae(dock_spec_from_opts(opts['w12']), dock)
        # Session files written by older versions of kitty can still be read
        (session,) = parse_session('launch --type=window-dock --dock-edge=top --dock-size=3 --dock-skip-focus sh', self.set_options({}))
        self.ae(dock_spec_from_opts(session.tabs[-1].windows[-1].launch_spec.opts), parse_dock_spec('edge=top size=3 focusable=no'))

    def test_restore_session_overlay_on_hidden_float(self):
        from itertools import count

        from kitty.constants import unserialize_launch_flag
        from kitty.launch import launch as real_launch
        from kitty.session import parse_session, session_launch_line

        window_ids = count(10)

        class RestoreTab(OSWindowTab):
            __contains__ = RealTab.__contains__

            def new_window(
                self,
                override_title: str | None = None,
                overlay_for: int | None = None,
                floating: FloatSpec | None = None,
                os_window_dock: bool = False,
                **kwargs: object,
            ) -> CountingWindow:
                window = CountingWindow(next(window_ids))
                window.title = override_title
                window.tabref = lambda: self
                window.child = window.creation_spec = None
                self.current_layout.add_window(self.windows, window, overlay_for=overlay_for, floating=floating, os_window_dock=os_window_dock)
                return window

        def saved(wid: int, *opts: str) -> str:
            return session_launch_line(['launch', f'{unserialize_launch_flag}{{"id": {wid}}}', *opts])

        for float_type in ('float-tab', 'float-os-window'):
            # what happens to the float window the overlays belong to
            for float_fate in ('launched', 'failed', 'closed'):
                with self.subTest(float_type=float_type, float_fate=float_fate):
                    tm = OSWindowTabManager()
                    tab = RestoreTab(tm, 2)
                    host = tab if float_type == 'float-tab' else RestoreTab(tm, 1, 1)
                    tm.active_tab = host

                    class RestoreBoss:
                        active_window_for_cwd = None
                        ensure_room_for_child = Mock()

                        @property
                        def active_window(self) -> RealWindow | None:
                            return host.active_window

                    def launch(boss: RestoreBoss, opts: LaunchCLIOptions, *args: object, **kwargs: object) -> RealWindow | None:
                        if opts.window_title == 'float' and float_fate == 'failed':
                            return None
                        window = real_launch(boss, opts, *args, **kwargs)
                        if opts.window_title == 'float' and float_fate == 'closed':
                            host.windows.remove_window(window)
                        return window

                    lines = [
                        saved(1, '--title=normal'),
                        'focus',
                        saved(2, f'--type={float_type}', '--float-spec=hidden=yes', '--title=float'),
                        saved(3, '--type=overlay', '--title=overlay'),
                        saved(4, '--type=overlay-main', '--title=top'),
                    ]
                    opts = self.set_options({'tab_bar_style': 'hidden'})
                    (session,) = parse_session('\n'.join(lines), opts)
                    with (
                        patch('kitty.tabs.get_boss', return_value=RestoreBoss()),
                        patch('kitty.launch.launch', side_effect=launch),
                        patch('kitty.tabs.log_error') as log_error,
                    ):
                        RealTab._startup(tab, session.tabs[0])
                    groups = host.windows.tab_floats if host is tab else host.windows.os_window_floats
                    if float_fate == 'launched':
                        (group,) = groups
                        self.ae([w.title for w in group], ['float', 'overlay', 'top'])
                        self.assertTrue(group.floating.hidden)
                        log_error.assert_not_called()
                    else:
                        # The overlays must not end up on top of the normal window
                        self.ae(list(groups), [])
                        self.ae(log_error.call_count, 2)
                    self.ae([[w.title for w in g] for g in tab.windows.iter_all_layoutable_groups()], [['normal']])
                    self.ae(tab.active_window.title, 'normal')

    def test_save_session_focus_in_os_window_groups(self):
        from kitty.session import parse_session
        from kitty.tabs import TabManager as RealTabManager
        from kitty.types import parse_dock_spec

        class SessionTab(OSWindowTab):
            serialize_state_as_session = RealTab.serialize_state_as_session
            serialize_layout_state_for_session = dict
            _current_layout_name = 'tall'

        self.patch_c_calls()
        ser_opts = SaveAsSessionOptions()
        ser_opts.os_window_geometry = False
        opts = self.set_options({'tab_bar_style': 'hidden'})
        for kind in ('float', 'dock'):
            tm = OSWindowTabManager()
            tm.wm_class = tm.wm_name = ''
            first, second = SessionTab(tm, 101), SessionTab(tm, 102)
            first_window, second_window = SessionWindow(1), SessionWindow(2)
            first.current_layout.add_window(first.windows, first_window)
            second.current_layout.add_window(second.windows, second_window)
            tm.active_tab = second
            tm.sync_os_window_docks()
            focused, other = SessionWindow(10), SessionWindow(11)
            for w, edge in ((focused, 'top'), (other, 'bottom')):
                if kind == 'float':
                    second.current_layout.add_window(second.windows, w, floating=FloatSpec(), os_window_dock=True)
                else:
                    second.current_layout.add_window(second.windows, w, dock=parse_dock_spec(f'edge={edge} size=3'), os_window_dock=True)
            second.windows.set_active_window_group_for(focused)
            self.assertIs(second.active_window, focused)
            os_titles = ['w11', 'w10'] if kind == 'float' else ['w10', 'w11']
            for match, titles, tab_idx, title in (
                # The OS window groups are written in the active tab, so that the focus is restored to them
                (None, [['w1'], ['w2', *os_titles]], '1', 'w10'),
                # The active tab is not saved, the focused OS window group keeps the focus in the tab it is written in
                (frozenset((first_window, focused)), [['w1', 'w10']], '0', 'w10'),
                # The focused OS window group is not saved, the group focused before it gets the focus
                (frozenset((first_window, second_window, other)), [['w1'], ['w2', 'w11']], '1', 'w11'),
                # The active tab has no windows of its own to save, so the OS window groups go into the first tab
                (frozenset((first_window, other)), [['w1', 'w11']], '0', 'w1'),
            ):
                with self.subTest(kind=kind, titles=titles):
                    lines = RealTabManager.serialize_state_as_session(cast(RealTabManager, tm), '', match, ser_opts, is_first=True)
                    (session,) = parse_session('\n'.join(lines), opts)
                    self.ae([[w.launch_spec.opts.window_title for w in t.windows] for t in session.tabs], titles)
                    self.ae(session.focus_tab_spec, tab_idx)
                    restored_tab = session.tabs[int(tab_idx)]
                    self.assertGreaterEqual(restored_tab.active_window_idx, 0)
                    self.ae(restored_tab.windows[restored_tab.active_window_idx].launch_spec.opts.window_title, title)

    def test_save_session_focus_fallbacks(self):
        from kitty.session import parse_session
        from kitty.tabs import TabManager as RealTabManager

        class SessionTab(OSWindowTab):
            serialize_state_as_session = RealTab.serialize_state_as_session
            serialize_layout_state_for_session = dict
            _current_layout_name = 'tall'

        self.patch_c_calls()
        ser_opts = SaveAsSessionOptions()
        ser_opts.os_window_geometry = False
        opts = self.set_options({'tab_bar_style': 'hidden'})

        def focused_windows(match):
            lines = RealTabManager.serialize_state_as_session(cast(RealTabManager, tm), '', match, ser_opts, is_first=True)
            (session,) = parse_session('\n'.join(lines), opts)
            return session.focus_tab_spec, [
                t.windows[t.active_window_idx].launch_spec.opts.window_title if t.active_window_idx >= 0 else '' for t in session.tabs
            ]

        tm = OSWindowTabManager()
        tm.wm_class = tm.wm_name = ''
        tabs = [SessionTab(tm, 101 + i) for i in range(3)]
        w1, w3, w2, w4 = SessionWindow(1), SessionWindow(3), SessionWindow(2), SessionWindow(4)
        tabs[0].current_layout.add_window(tabs[0].windows, w1)
        tabs[1].current_layout.add_window(tabs[1].windows, w3)
        tabs[2].current_layout.add_window(tabs[2].windows, w2)
        tm.active_tab = tabs[2]
        tm.sync_os_window_docks()
        scratch, focused = SessionWindow(10), SessionWindow(11)
        for w in (scratch, focused):
            tabs[2].current_layout.add_window(tabs[2].windows, w, floating=FloatSpec(), os_window_dock=True)
        tabs[2].current_layout.add_window(tabs[2].windows, w4)
        # Hiding a focused float puts it at the top of the focus history, it
        # does not get the focus when the focused window is not saved
        tabs[2].windows.set_active_window_group_for(w2)
        tabs[2].windows.set_active_window_group_for(scratch)
        tabs[2].windows.set_float_hidden(tabs[2].windows.group_for_window(scratch), True)
        self.assertIs(tabs[2].active_window, w2)
        self.ae(focused_windows(frozenset((w4, scratch))), ('0', ['w4']))
        # The OS window floats saved in a tab that is not the active tab do not
        # take the focus from its own windows, unless it becomes the focused tab
        tabs[2].windows.set_active_window_group_for(focused)
        self.assertIs(tabs[2].active_window, focused)
        w1.last_focused_at, w3.last_focused_at, focused.last_focused_at = 1, 3, 2
        self.ae(focused_windows(frozenset((w1, w3, focused))), ('1', ['w1', 'w3']))
        w3.last_focused_at = 1
        self.ae(focused_windows(frozenset((w1, w3, focused))), ('0', ['w11', 'w3']))

    def test_apply_session_os_window_focus(self):
        from kitty.tabs import TabManager as RealTabManager

        class FocusTab(OSWindowTab):
            set_active_window = RealTab.set_active_window
            raise_float = RealTab.raise_float
            session_os_window_focus_id = 0

        class FocusTabManager(OSWindowTabManager):
            apply_session_os_window_focus = RealTabManager.apply_session_os_window_focus

        self.patch_c_calls()
        tm = FocusTabManager()
        old, t1, t2 = FocusTab(tm, 100, 9), FocusTab(tm, 101, 1), FocusTab(tm, 102, 2)
        tm.active_tab = t1
        tm.sync_os_window_docks()
        # While a session is loaded the OS window floats are in the active tab, not the tab being loaded
        f, hidden = CountingWindow(10), CountingWindow(11)
        t1.current_layout.add_window(t1.windows, f, floating=FloatSpec(), os_window_dock=True)
        t1.current_layout.add_window(t1.windows, hidden, floating=parse_float_spec('hidden=yes'), os_window_dock=True)
        t1.windows.set_active_window_group_for(t1.windows.id_map[1])
        t2.session_os_window_focus_id = f.id
        old.session_os_window_focus_id = hidden.id
        tm.active_tab = t2
        tm.sync_os_window_docks()
        self.assertEqual(t2.active_window.id, 2)
        tm.apply_session_os_window_focus((t1, t2))
        self.assertIs(t2.active_window, f)
        self.ae((t1.session_os_window_focus_id, t2.session_os_window_focus_id), (0, 0))
        # Only the tabs added by the session are considered, and hidden floats are not focused
        tm.active_tab = old
        tm.sync_os_window_docks()
        tm.apply_session_os_window_focus((t1, t2))
        self.ae(old.active_window.id, 9)
        t2.session_os_window_focus_id = hidden.id
        tm.active_tab = t2
        tm.sync_os_window_docks()
        tm.apply_session_os_window_focus((t2,))
        self.ae(t2.active_window.id, 2)
        self.assertTrue(t2.windows.group_for_window(hidden).floating.hidden)

    def test_stacking_order(self):
        from kitty.fast_data_types import test_sort_windows_by_stacking_order as sort

        # Floating windows come after all other windows, in stacking order, the active window is tracked by id
        self.ae(sort([(1, 0), (10, 1), (2, 0), (11, 2)], 2), ((1, 2, 10, 11), 1))
        self.ae(sort([(1, 0), (10, 2), (11, 1)], 1), ((1, 11, 10), 2))
        self.ae(sort([(1, 0), (2, 0), (3, 0)], 1), ((1, 2, 3), 1))
        self.ae(sort([(10, 1), (1, 0), (2, 0)], 0), ((1, 2, 10), 2))
        self.ae(sort([], 0), ((), 0))

    def test_window_under_mouse(self):
        from kitty.fast_data_types import BOTTOM_EDGE, LEFT_EDGE, RIGHT_EDGE, TOP_EDGE, test_window_under_mouse

        screen = self.create_screen()
        left, right = (1, 0, 0, 0, 495, 600, 0, 0, 5, 0), (2, 0, 505, 0, 1000, 600, 5, 0, 0, 0)
        border = (498, 0, 502, 600, 2, False, 0, False)
        lower = (10, 1, 400, 200, 600, 400, 5, 5, 5, 5)
        upper = (11, 2, 450, 250, 650, 450, 5, 5, 5, 5)
        # The border of lower, inside its margin of one pixel
        lower_border = (
            (396, 196, 398, 404, -10, False, 10, False),
            (602, 196, 604, 404, 10, False, 10, False),
            (396, 196, 604, 198, -10, True, 10, False),
            (396, 402, 604, 404, 10, True, 10, False),
        )

        def under(x, y, *floats, rects=()):
            return test_window_under_mouse(screen, (left, right) + floats, (border,) + rects, 1000, 600, x, y)[:2]

        self.ae(under(300, 300), (1, 0))
        self.ae(under(700, 300), (2, 0))
        self.ae(under(500, 100), (2, RIGHT_EDGE))
        self.ae(under(450, 300, lower), (10, 0))
        # The float hides the border and windows below it, including at its decorations
        self.ae(under(500, 300, lower), (10, 0))
        self.ae(under(397, 300, lower), (0, 0))
        self.ae(under(390, 300, lower), (1, 0))
        # The topmost float wins
        self.ae(under(500, 300, lower, upper), (11, 0))
        self.ae(under(420, 220, lower, upper), (10, 0))
        # The borders of a float can be grabbed, also from just outside it
        self.ae(under(397, 300, lower, rects=lower_border), (10, LEFT_EDGE))
        self.ae(under(394, 300, lower, rects=lower_border), (10, LEFT_EDGE))
        self.ae(under(603, 403, lower, rects=lower_border), (10, RIGHT_EDGE | BOTTOM_EDGE))
        self.ae(under(397, 197, lower, rects=lower_border), (10, LEFT_EDGE | TOP_EDGE))
        self.ae(under(500, 300, lower, rects=lower_border), (10, 0))
        # The margin of a float is transparent, the mouse is over the window below there.
        # The frame of the float is its area, up to the outer edge of its border.
        frame = (396, 196, 604, 404, 0, False, 10, True)
        self.ae(under(395, 300, lower, rects=(frame,)), (1, 0))
        self.ae(under(396, 300, lower, rects=(frame,)), (0, 0))
        self.ae(under(450, 405, lower, rects=(frame,)), (1, 0))
        self.ae(under(500, 300, lower, rects=(frame,)), (10, 0))
        # but not where a float above it hides them
        self.ae(under(603, 300, lower, upper, rects=lower_border), (11, 0))
        # The borders of a float and of another window are never combined, the nearer one wins
        self.ae(under(503, 405, lower, rects=lower_border), (10, BOTTOM_EDGE))
        self.ae(under(501, 406, lower, rects=lower_border), (2, RIGHT_EDGE))

        # Only a modal popup gets input, the mouse is blocked everywhere else
        def blocked(x, y, modal_window_id, *floats, rects=()):
            return test_window_under_mouse(screen, (left, right) + floats, (border,) + rects, 1000, 600, x, y, modal_window_id)[2]

        self.assertFalse(blocked(500, 300, 10, lower, rects=lower_border))
        # including its border
        self.assertFalse(blocked(397, 300, 10, lower, rects=lower_border))
        self.assertTrue(blocked(300, 100, 10, lower, rects=lower_border))
        self.assertTrue(blocked(700, 100, 10, lower, rects=lower_border))
        # and the borders of other windows
        self.assertTrue(blocked(500, 100, 10, lower))
        self.assertTrue(blocked(500, 300, 10, lower, upper))
        # Nothing is blocked without a modal popup, or when it is not in the tab
        self.assertFalse(blocked(300, 100, 0, lower))
        self.assertFalse(blocked(300, 100, 99, lower))

    def test_float_borders(self):
        from kitty.borders import BorderColor, Borders
        from kitty.layout.base import lgd

        # The test windows have a margin, border and padding of one pixel
        q = make_layout(Tall)
        windows = make_windows(q, 2)
        q(windows)
        blank_rects_without_floats = list(q.blank_rects)
        f = add_float(q, windows, 10, '10x5')
        g = add_float(q, windows, 11, '10x5', 'top-left')
        styled = CountingWindow(12)
        q.add_window(
            windows,
            styled,
            floating=parse_float_spec(
                'size=10x5 anchor=bottom-right border-style=dashed border-width=3px border-radius=8px border-color=#ff0000',
                'border-active-color=#00ff00 shadow=12px shadow-color=#0000ff@0.5 shadow-offset=2,-3 focusable=no',
            ),
        )
        for w in windows:
            w.screen = SimpleNamespace(color_profile=SimpleNamespace(default_bg=None))
            w.needs_attention = False
            w.os_window_id = 1
        q(windows)

        def borders():
            captured = []
            with (
                patch('kitty.borders.set_borders_rects', side_effect=lambda os_window_id, tab_id, rects: captured.extend(rects)),
                patch('kitty.borders.current_focused_os_window_id', return_value=1),
                patch('kitty.borders.pt_to_px', side_effect=lambda val, os_window_id: round(val)),
            ):
                Borders(1, 1)(windows, q, ())
            return captured

        captured = borders()
        owners = [r.owner for r in captured]
        # The rects of each float come after all other rects, in stacking order
        first = owners.index(f.id)
        self.assertTrue(all(o == 0 for o in owners[:first]))
        self.ae(owners[first:], sorted(owners[first:], key=[f.id, g.id, styled.id].index))
        self.ae(set(owners[first:]), {f.id, g.id, styled.id})
        float_rects = [r for r in captured if r.owner]
        # Nothing is drawn by the border program for floats, their frame draws their shadow, padding and border
        self.assertFalse(any(r.render for r in float_rects))
        frames = {r.owner: r for r in float_rects if r.is_frame}
        self.ae(set(frames), {f.id, g.id, styled.id})
        # The edges of the borders of floats can be dragged to resize them
        self.ae({abs(r.border_type) for r in float_rects if r.owner == f.id and not r.is_frame}, {f.id})
        # The active float has the active border color
        self.ae((frames[g.id].color, frames[f.id].color), (BorderColor.active, BorderColor.inactive))
        # The frame covers the window, except its margin, and does not draw its cells
        margin = 1  # the test windows have a margin of one pixel
        for w in (f, g):
            fr, outer, geom = frames[w.id], outer_region_of(w.geometry), w.geometry
            self.ae((fr.left, fr.top, fr.right, fr.bottom), (outer.left + margin, outer.top + margin, outer.right + 1 - margin, outer.bottom + 1 - margin))
            hole = (geom.left, geom.top, geom.right, geom.bottom)
            if lgd.fill_padding_with_neighboring_cell:
                c = geom.compensatory
                hole = (hole[0] - c.left, hole[1] - c.top, hole[2] + c.right, hole[3] + c.bottom)
            self.ae((fr.hole_left, fr.hole_top, fr.hole_right, fr.hole_bottom), hole)
            self.ae((fr.thickness, fr.style, fr.shadow_blur, fr.radius), (1, 0, 0, 0))
        # Styled floats use their own settings, including for the space reserved for their border
        sf = frames[styled.id]
        self.ae((sf.thickness, sf.style, sf.radius, sf.color), (3, 2, 8, (0xFF0000 << 8) | BorderColor.window_bg))
        self.ae((sf.shadow_blur, sf.shadow_dx, sf.shadow_dy, sf.shadow_color, sf.shadow_opacity), (12, 2, -3, 0x0000FF, 0.5))
        self.ae(region_of(styled)[2] - region_of(styled)[0], 10 * CELL_WIDTH + 2 * (DECORATION + 2))
        # When focused, the active border color is used
        styled_group = windows.group_for_window(styled)
        styled_group.floating = styled_group.floating._replace(focusable=True)
        windows.set_active_window_group_for(styled)
        self.ae(next(r for r in borders() if r.is_frame and r.owner == styled.id).color, (0x00FF00 << 8) | BorderColor.window_bg)
        # A float that needs attention has the bell border color
        styled.needs_attention = True
        self.ae(next(r for r in borders() if r.is_frame and r.owner == styled.id).color, BorderColor.bell)
        # border-style=none reserves no space for the border
        styled_group.floating = styled_group.floating._replace(border_style='none')
        q(windows)
        self.ae(region_of(styled)[2] - region_of(styled)[0], 10 * CELL_WIDTH + 2 * (DECORATION - 1))
        self.ae(next(r for r in borders() if r.is_frame and r.owner == styled.id).thickness, 0)
        # but has invisible edges, one pixel wide, inside its outer edges, that can be dragged to resize it
        frame = next(r for r in borders() if r.is_frame and r.owner == styled.id)
        edges = sorted((r.left, r.top, r.right, r.bottom, r.border_type) for r in borders() if r.owner == styled.id and not r.is_frame)
        self.assertFalse(any(r.render for r in borders() if r.owner == styled.id))
        self.ae(
            edges,
            sorted(
                [
                    (frame.left, frame.top, frame.right, frame.top + 1, -styled.id),
                    (frame.left, frame.bottom - 1, frame.right, frame.bottom, styled.id),
                    (frame.left, frame.top, frame.left + 1, frame.bottom, -styled.id),
                    (frame.right - 1, frame.top, frame.right, frame.bottom, styled.id),
                ]
            ),
        )
        # The blank areas of the layout do not include the floats
        self.ae(q.blank_rects, blank_rects_without_floats)

    def test_update_floating_windows(self):
        q = make_layout(Tall)
        windows = make_windows(q, 1)
        owner_float = add_float(q, windows, 10, owner=windows.groups[0])
        tab_float = CountingWindow(11)
        q.add_window(windows, tab_float, floating=parse_float_spec('opacity=0.5'))
        overlay = CountingWindow(12)
        q.add_window(windows, overlay, overlay_for=tab_float.id)
        tab = SimpleNamespace(os_window_id=1, id=2, windows=windows)
        with patch('kitty.tabs.set_floating_windows') as sfw:
            RealTab.update_floating_windows(cast(RealTab, tab))
        sfw.assert_called_once_with(1, 2, ((owner_float.id, 1), (tab_float.id, 0.5), (overlay.id, 0.5)), 0)

    def make_float_tab(self, num_windows=1):
        class FakeTab(SimpleNamespace):
            title_window = RealTab.title_window
            active_window_for_cwd = RealTab.active_window_for_cwd
            get_cwd_of_active_window = RealTab.get_cwd_of_active_window
            get_exe_of_active_window = RealTab.get_exe_of_active_window

            def __iter__(self):
                return iter(self.windows)

            @property
            def active_window(self):
                return self.windows.active_window

        q = make_layout(Tall)
        windows = make_windows(q, num_windows)
        tab = FakeTab(os_window_id=1, id=2, windows=windows, current_layout=q, update_floating_windows=Mock(), relayout_borders=Mock(), title_changed=Mock())
        tab.relayout = lambda: q(windows)
        for name in (
            'set_active_window',
            'sync_active_window',
            'title_window_changed',
            'raise_float',
            'float_box',
            'clamped_float_box',
            'set_float_box',
            'resize_float',
            'drag_float',
            'move_float_by_pixels',
            'end_float_move',
            'drag_resize_target_windows',
            'move_window',
            'toggle_float_focus',
            'focus_nth_next_float',
            'next_float',
            'previous_float',
            'set_float_hidden',
            'set_float_spec',
            'resize_window_by',
        ):
            setattr(tab, name, getattr(RealTab, name).__get__(tab))
        cell_size_patch = patch('kitty.tabs.cell_size_for_window', return_value=(CELL_WIDTH, CELL_HEIGHT))
        cell_size_patch.start()
        self.addCleanup(cell_size_patch.stop)
        for w in windows:
            w.tabref = lambda: tab
        return tab, q, windows

    def add_tab_float(self, tab, win_id, spec='size=10x5'):
        w = CountingWindow(win_id)
        w.tabref = lambda: tab
        tab.current_layout.add_window(tab.windows, w, floating=parse_float_spec(spec))
        tab.relayout()
        return w

    def test_float_box(self):
        tab, q, windows = self.make_float_tab()
        f = self.add_tab_float(tab, 10)
        fg = windows.group_for_window(f)
        w, h = 10 * CELL_WIDTH + 2 * DECORATION, 5 * CELL_HEIGHT + 2 * DECORATION
        # The position is exact, in fractions of a cell
        self.ae(tab.float_box(fg), (float_offset((1000 - w) // 2 / CELL_WIDTH), float_offset((600 - h) // 2 / CELL_HEIGHT), 10, 5))
        # Setting the box makes the placement absolute
        self.assertTrue(tab.set_float_box(fg, 2, 3, 20, 4))
        self.ae(fg.floating, parse_float_spec('anchor=top-left size=20x4 offset=2,3'))
        self.ae(region_of(f), (2 * CELL_WIDTH, 3 * CELL_HEIGHT, 2 * CELL_WIDTH + 206, 3 * CELL_HEIGHT + 86))
        self.ae(tab.float_box(fg), (2, 3, 20, 4))
        self.assertFalse(tab.set_float_box(fg, 2, 3, 20, 4))
        # The float is kept inside its area, flush with its edges
        tab.set_float_box(fg, 1000, 1000, 10, 5)
        self.ae(tab.float_box(fg), (float_offset((1000 - w) / CELL_WIDTH), float_offset((600 - h) / CELL_HEIGHT), 10, 5))
        self.ae(region_of(f)[2:], (1000, 600))
        tab.set_float_box(fg, -5, -5, 1000, 1000)
        self.ae(tab.float_box(fg), (0, 0, (1000 - 2 * DECORATION) // CELL_WIDTH, (600 - 2 * DECORATION) // CELL_HEIGHT))
        # The title bar is not part of the height
        t = self.add_tab_float(tab, 11, 'size=10x5 title-bar=yes anchor=top-left')
        tg = windows.group_for_window(t)
        self.ae(tab.float_box(tg), (0, 0, 10, 5))
        tab.set_float_box(tg, 0, 0, 10, 1000)
        self.ae(tab.float_box(tg), (0, 0, 10, (600 - 2 * DECORATION - CELL_HEIGHT) // CELL_HEIGHT))

    def test_drag_float(self):
        from kitty.fast_data_types import BOTTOM_EDGE, LEFT_EDGE, RIGHT_EDGE, TOP_EDGE

        tab, q, windows = self.make_float_tab()
        f = self.add_tab_float(tab, 10, 'size=20x10 anchor=top-left offset=10,10')
        other = self.add_tab_float(tab, 11)
        fg = windows.group_for_window(f)
        start = (10, 10, 20, 10)

        def drag(edges, dx, dy):
            tab.drag_float(f.id, edges, start, dx, dy)
            return tab.float_box(fg)

        self.ae(drag(0, 3, -2), (13, 8, 20, 10))
        self.ae(drag(RIGHT_EDGE, 5, 0), (10, 10, 25, 10))
        self.ae(drag(BOTTOM_EDGE, 0, -3), (10, 10, 20, 7))
        # Dragging the left or top edge keeps the opposite edge in place
        self.ae(drag(LEFT_EDGE, 5, 0), (15, 10, 15, 10))
        self.ae(drag(LEFT_EDGE, -15, 0), (0, 10, 30, 10))
        self.ae(drag(LEFT_EDGE, 100, 0), (29, 10, 1, 10))
        self.ae(drag(TOP_EDGE | LEFT_EDGE, -2, -3), (8, 7, 22, 13))
        self.ae(drag(TOP_EDGE, 0, -100), (10, 0, 20, 20))
        # Dragging the right or bottom edge out of the area keeps the opposite edge in place
        self.ae(drag(RIGHT_EDGE, 500, 0), (10, 10, (1000 - 2 * DECORATION - 10 * CELL_WIDTH) // CELL_WIDTH, 10))
        self.ae(drag(BOTTOM_EDGE, 0, 500), (10, 10, 20, (600 - 2 * DECORATION - 10 * CELL_HEIGHT) // CELL_HEIGHT))
        self.ae(drag(RIGHT_EDGE | BOTTOM_EDGE, 500, 500)[:2], (10, 10))
        # Moving is limited to the area
        self.ae(drag(0, -100, 1000), (0, (600 - 10 * CELL_HEIGHT - 2 * DECORATION) / CELL_HEIGHT, 20, 10))
        # Grabbing a float focuses and raises it and records where it was
        windows.set_active_window_group_for(other)
        self.ae(windows.tab_floats[-1].id, windows.group_for_window(other).id)
        tab.set_float_box(fg, *start)
        data = tab.drag_resize_target_windows(f, 0, 0, RIGHT_EDGE)
        self.ae((data.is_float, data.float_edges, data.float_start, data.horizontal_id), (True, RIGHT_EDGE, start, f.id))
        self.assertIs(windows.active_window, f)
        self.assertIs(windows.tab_floats[-1], fg)
        # A float that has the focus is raised when grabbed, for instance, above a float that cannot be focused
        passive = self.add_tab_float(tab, 12, 'focusable=no')
        self.assertIs(windows.active_window, f)
        self.assertIs(windows.tab_floats[-1], windows.group_for_window(passive))
        tab.update_floating_windows.reset_mock()
        tab.drag_resize_target_windows(f, 0, 0, 0)
        self.assertIs(windows.tab_floats[-1], fg)
        tab.update_floating_windows.assert_called()
        # as it is when clicked
        tab.drag_resize_target_windows(passive, 0, 0, 0)
        self.assertIs(windows.tab_floats[-1], windows.group_for_window(passive))
        self.assertIs(windows.active_window, f)
        tab.set_active_window(f)
        self.assertIs(windows.tab_floats[-1], fg)

    def test_modal_popups(self):
        from kitty.borders import BorderColor, float_rects

        tab, q, windows = self.make_float_tab(2)
        first, second = windows.all_windows[:2]
        tab.set_active_window(second)
        other_float = self.add_tab_float(tab, 9)
        tab.set_active_window(second)

        def add_popup(win_id, owner=None):
            w = CountingWindow(win_id)
            w.tabref = lambda: tab
            w.is_modal_popup = True
            q.add_window(windows, w, floating=parse_float_spec('size=10x5'), dock_owner=owner)
            tab.relayout()
            return w

        popup = add_popup(10, windows.group_for_window(second))
        self.assertIs(windows.active_window, popup)
        self.assertIs(windows.modal_window, popup)
        # The popup keeps the focus, nothing else can be focused or raised over it
        for w in (first, second, other_float):
            tab.set_active_window(w)
            self.assertIs(windows.active_window, popup)
        self.assertFalse(windows.set_active_group_idx(0))
        windows.make_previous_group_active()
        self.assertIs(windows.active_window, popup)
        self.assertIs(windows.tab_floats[-1], windows.group_for_window(other_float))
        # The rendering code is told which window is modal
        with patch('kitty.tabs.set_floating_windows') as sfw:
            RealTab.update_floating_windows(cast(RealTab, tab))
        self.ae(sfw.call_args.args[3], popup.id)
        # A hidden popup is not modal, it cannot be seen, until it is shown again
        pg = windows.group_for_window(popup)
        self.assertTrue(windows.set_float_hidden(pg, True))
        self.assertIsNone(windows.modal_window)
        tab.set_active_window(first)
        self.assertIs(windows.active_window, first)
        self.assertTrue(windows.set_float_hidden(pg, False))
        self.assertIs(windows.modal_window, popup)
        self.assertIs(windows.active_window, popup)
        # A popup over a popup takes the focus and gives it back when it is closed
        nested = add_popup(11)
        self.assertIs(windows.active_window, nested)
        self.assertIs(windows.modal_window, nested)
        tab.set_active_window(popup)
        self.assertIs(windows.active_window, nested)
        windows.remove_window(nested)
        self.assertIs(windows.active_window, popup)
        self.assertIs(windows.modal_window, popup)
        # When the popup is closed, the focus returns to the window that had it
        # before the popup was shown, which need not be its owner
        windows.remove_window(popup)
        self.assertIsNone(windows.modal_window)
        self.assertIs(windows.active_window, first)
        # A popup is no longer modal once the window it floats over is closed, the tab closes it
        popup = add_popup(12, windows.group_for_window(first))
        self.assertIs(windows.modal_window, popup)
        windows.remove_window(first)
        self.assertIsNone(windows.modal_window)
        windows.remove_window(popup)
        tab.set_active_window(second)
        self.assertIs(windows.active_window, second)
        # A modal popup does not supply the title of the tab, its owner does, other floats do
        popup = add_popup(14, windows.group_for_window(second))
        self.assertIs(windows.active_window, popup)
        self.assertIs(tab.title_window, second)
        # New windows copy the working directory, etc. from the owner of a modal popup,
        # and the tab bar shows its working directory and program, matching the title
        self.assertIs(tab.active_window_for_cwd, second)
        with (
            patch.object(CountingWindow, 'get_cwd_of_child', lambda self, oldest=False: f'/cwd{self.id}', create=True),
            patch.object(CountingWindow, 'get_exe_of_child', lambda self, oldest=False: f'exe{self.id}', create=True),
        ):
            self.ae((tab.get_cwd_of_active_window(), tab.get_exe_of_active_window()), (f'/cwd{second.id}', f'exe{second.id}'))
        # An overlay over the owner of a popup supplies the title, the tab is told without the focus changing
        overlay = CountingWindow(15)
        overlay.tabref = lambda: tab
        notified = Mock()
        with patch.object(windows, 'tabref', return_value=notified):
            q.add_window(windows, overlay, overlay_for=second.id)
        notified.title_window_changed.assert_called_once_with()
        notified.active_window_changed.assert_not_called()
        self.assertIs(windows.active_window, popup)
        self.assertIs(tab.title_window, overlay)
        # and it tells the C code, which window has the focus and which supplies the title
        with patch('kitty.tabs.set_active_window') as saw:
            tab.title_window_changed()
        saw.assert_called_once_with(1, 2, popup.id, overlay.id)
        windows.remove_window(overlay)
        windows.remove_window(popup)
        tab.set_active_window(other_float)
        self.assertIs(tab.title_window, other_float)
        # Other floats are used like other windows
        self.assertIs(tab.active_window_for_cwd, other_float)
        # The border of a popup is drawn in the bell color while it flashes
        popup = add_popup(13)
        popup.os_window_id, popup.needs_attention = 1, False
        pg = windows.group_for_window(popup)
        frame = next(r for r in float_rects(pg, True, True, 0) if r.is_frame)
        self.assertNotEqual(frame.color, BorderColor.bell)
        popup.border_flash_on = True
        frame = next(r for r in float_rects(pg, True, True, 0) if r.is_frame)
        self.ae(frame.color, BorderColor.bell)

    def test_modal_windows_in_sessions(self):
        from kitty.tabs import TabManager as RealTabManager

        tab, q, windows = self.make_float_tab(2)
        first, second = windows.all_windows[:2]
        tm = SimpleNamespace(deferred_modal_window_ids=None)
        tm.make_windows_modal = RealTabManager.make_windows_modal.__get__(tm)
        tab.tab_manager_ref = lambda: tm
        for name in ('startup', 'init_modal_state'):
            setattr(tab, name, getattr(RealTab, name).__get__(tab))
        relayout = Mock(side_effect=tab.relayout)
        tab.relayout = relayout
        boss = SimpleNamespace(window_id_map=windows.id_map)
        boss_patch = patch('kitty.tabs.get_boss', return_value=boss)
        boss_patch.start()
        self.addCleanup(boss_patch.stop)
        added = []

        def add(win_id, spec=None, overlay_for=None):
            w = CountingWindow(win_id)
            w.tabref = lambda: tab
            tab.init_modal_state(w, spec, overlay_for)
            q.add_window(windows, w, floating=spec, overlay_for=overlay_for)
            added.append(w)
            return w

        def fake_startup(session_tab):
            # A modal window followed by another window and focusing a window, as in a session file
            add(10, parse_float_spec('size=10x5 modal=yes'))
            self.assertFalse(added[0].is_modal_popup)
            self.assertIsNone(windows.modal_window)
            add(11, parse_float_spec('size=10x5'))
            self.assertIs(windows.active_window, added[1])
            tab.set_active_window(first)
            self.assertIs(windows.active_window, first)

        tab._startup = fake_startup
        tab.startup(SimpleNamespace())
        # Once the session is loaded the modal window takes the focus and keeps it
        popup = added[0]
        self.assertTrue(popup.is_modal_popup)
        self.assertIsNone(tm.deferred_modal_window_ids)
        self.assertIs(windows.modal_window, popup)
        self.assertIs(windows.active_window, popup)
        relayout.assert_called()
        tab.set_active_window(second)
        self.assertIs(windows.active_window, popup)
        # Outside of loading a session, modal windows are modal immediately
        nested = add(12, parse_float_spec('size=10x5 modal=yes'))
        self.assertTrue(nested.is_modal_popup)
        self.assertIs(windows.active_window, nested)
        self.assertFalse(add(13, parse_float_spec('size=10x5')).is_modal_popup)
        self.assertIs(windows.active_window, nested)
        # Overlays over a modal window are modal, as they get the input of the modal group
        overlay = add(14, overlay_for=nested.id)
        self.assertTrue(overlay.is_modal_popup)
        self.assertIs(windows.modal_window, overlay)
        self.assertFalse(add(15, overlay_for=first.id).is_modal_popup)
        # Modal windows closed while the session is loaded are ignored
        for w in (overlay, nested, popup):
            windows.remove_window(w)
        self.assertIsNone(windows.modal_window)

        def startup_closing_modal(session_tab):
            w = add(16, parse_float_spec('size=10x5 modal=yes'))
            windows.remove_window(w)

        tab._startup = startup_closing_modal
        tab.startup(SimpleNamespace())
        self.assertIsNone(windows.modal_window)
        self.assertFalse(added[-1].is_modal_popup)

        # Overlays over modal windows created while the session is loaded are modal too
        def startup_with_overlay(session_tab):
            add(17, overlay_for=add(16, parse_float_spec('size=10x5 modal=yes')).id)

        tab._startup = startup_with_overlay
        tab.startup(SimpleNamespace())
        self.assertTrue(added[-1].is_modal_popup)
        self.assertIs(windows.modal_window, added[-1])
        for w in reversed(added[-2:]):
            windows.remove_window(w)
        self.assertIsNone(windows.modal_window)
        # The deferral is done even if loading the session fails, and the tab is laid out
        relayout.reset_mock()

        def failing_startup(session_tab):
            add(18, parse_float_spec('size=10x5 modal=yes'))
            raise ValueError('failed')

        tab._startup = failing_startup
        with self.assertRaises(ValueError):
            tab.startup(SimpleNamespace())
        self.assertIsNone(tm.deferred_modal_window_ids)
        self.assertIs(windows.modal_window, added[-1])
        relayout.assert_called()

    def test_modal_os_window_float_keeps_focus_in_every_tab(self):
        reset_group_id_counter()
        tm = OSWindowTabManager()
        t1, t2 = OSWindowTab(tm, 101, 1, 2), OSWindowTab(tm, 102, 3)
        c_calls = self.patch_c_calls()

        def switch_to(tab):
            tm.active_tab = tab
            tm.sync_os_window_docks()

        switch_to(t1)
        f = CountingWindow(10)
        f.is_modal_popup = True
        t1.current_layout.add_window(t1.windows, f, floating=parse_float_spec('size=10x5 modal=yes'), os_window_dock=True)
        self.assertIs(t1.active_window, f)
        switch_to(t2)
        self.assertIs(t2.windows.modal_window, f)
        self.assertIs(t2.active_window, f)
        # The modal popup has the focus, but the title is that of the active window of the tab
        c_calls['set_active_window'].assert_called_with(1, 102, 10, 3)
        self.assertIs(t2.title_window, t2.windows.id_map[3])
        t2.windows.set_active_window_group_for(3)
        self.assertIs(t2.active_window, f)
        switch_to(t1)
        self.assertIs(t1.active_window, f)

    def test_detached_modal_float_is_not_modal(self):
        tab, q, windows = self.make_float_tab()
        tab.post_window_removal_update = Mock()
        for name in ('remove_window', 'detach_window'):
            setattr(tab, name, getattr(RealTab, name).__get__(tab))
        m = self.add_tab_float(tab, 10, 'size=10x5 modal=yes')
        m.is_modal_popup = True
        self.assertIs(windows.modal_window, m)
        with patch('kitty.tabs.detach_window'), patch('kitty.tabs.get_boss'):
            detached = tab.detach_window(m)
        # It becomes a normal window when attached again
        self.ae(detached.windows, (m,))
        self.assertFalse(m.is_modal_popup)

    def test_modal_launch_takes_focus(self):
        from kitty.launch import is_modal_launch

        def modal(*args):
            return is_modal_launch(parse_launch_args(list(args))[0])

        self.assertTrue(modal('--type=float-tab', '--float-spec=modal=yes'))
        self.assertTrue(modal('--type=float-os-window', '--float-spec', 'size=10x5', '--float-spec', 'modal=y'))
        self.assertFalse(modal('--type=float-tab'))
        self.assertFalse(modal('--type=window', '--float-spec=modal=yes'))
        # Invalid settings are reported when the window is created
        self.assertFalse(modal('--type=float-tab', '--float-spec=modal=yes focusable=no'))

    def test_close_confirmation_counts_modal_windows(self):
        from kitty.boss import Boss

        def window(cmd, is_kitty_popup=False):
            return SimpleNamespace(
                is_modal_popup=True, is_kitty_popup=is_kitty_popup, has_running_program=True, child=SimpleNamespace(foreground_cmdline=[cmd])
            )

        boss = SimpleNamespace()
        msg = Boss.close_windows_with_confirmation_msg.__get__(boss)
        # kitty's own popups ask questions, they are not programs whose work would be lost
        self.ae(msg([window('kitten', True)]), ('', 0))
        # Programs in modal windows created by launch are
        self.ae(msg([window('kitten', True), window('vim')])[1], 1)

    def test_close_confirmation_counts_attached_windows(self):
        from kitty.boss import Boss

        tab, q, windows = self.make_float_tab(2)
        tabs = [tab, None]
        tab.tab_manager_ref = lambda: tabs
        first, second = windows
        tab_float = self.add_tab_float(tab, 10, 'hidden=yes')
        owned = add_float(q, windows, 11, owner=windows.groups[0])
        dock = add_dock(q, windows, 12, owner=windows.groups[0])
        for w in windows:
            w.tabref = lambda: tab
            w.is_kitty_popup = w.close_confirmed = w.has_running_program = False
            w.child = SimpleNamespace(foreground_cmdline=[f'prog{w.id}'], background_processes=[])
        boss = SimpleNamespace(window_for_dispatch=None, confirm=Mock(), mark_window_for_close=Mock(), window_id_map=windows.id_map)
        for name in (
            '_windows_closed_with_window',
            '_windows_closed_with_tab',
            'close_windows_with_confirmation_msg',
            'close_window_with_confirmation',
            'handle_close_window_confirmation',
        ):
            setattr(boss, name, getattr(Boss, name).__get__(boss))

        def closed_with(w):
            return {x.id for x in boss._windows_closed_with_window(w)}

        self.ae(closed_with(first), {1, 11, 12})
        self.ae(closed_with(second), {2})
        self.ae(closed_with(tab_float), {10})
        # A window with an overlay does not take anything with it
        overlay = CountingWindow(13)
        q.add_window(windows, overlay, overlay_for=first.id)
        overlay.tabref = lambda: tab
        self.ae((closed_with(first), closed_with(overlay)), ({1}, {13}))
        windows.remove_window(overlay)

        def confirm(w):
            boss.confirm.reset_mock()
            boss.mark_window_for_close.reset_mock()
            boss.window_for_dispatch = w
            boss.close_window_with_confirmation(ignore_shell=True)
            return boss.confirm.call_args.args[0] if boss.confirm.called else ''

        self.ae(confirm(first), '')
        boss.mark_window_for_close.assert_called_once_with(first)
        owned.has_running_program = True
        msg = confirm(first)
        self.assertIn('prog11', msg)
        self.assertIn('the 2 docked or floating windows', msg)
        boss.mark_window_for_close.assert_not_called()
        self.ae(confirm(second), '')
        boss.handle_close_window_confirmation(True, first.id)
        self.ae({w.id for w in windows if w.close_confirmed}, {1, 11, 12})
        # The last normal window takes the docks and floats of the tab with it
        for w in (owned, dock, first):
            windows.remove_window(w)
        self.ae(closed_with(second), {2, 10})
        self.ae(confirm(second), '')
        tab_float.has_running_program = True
        msg = confirm(second)
        self.assertIn('prog10', msg)
        self.assertIn('the docked or floating window that', msg)
        # unless one of the floats is promoted
        promoted = self.add_tab_float(tab, 14, 'on-last-window-close=promote')
        self.ae(closed_with(second), {2})
        windows.remove_window(promoted)

    def test_close_confirmation_counts_background_windows(self):
        from kitty.boss import Boss

        def window(*commands):
            child = SimpleNamespace(background_processes=[{'cmdline': [cmd]} for cmd in commands])
            return SimpleNamespace(is_kitty_popup=False, has_running_program=False, child=child)

        self.set_options({'confirm_os_window_close': (-2, True)})
        msg = Boss.close_windows_with_confirmation_msg.__get__(SimpleNamespace())
        # Each window with background processes counts once towards the threshold,
        # while the message still counts the processes
        text, count = msg([window('cat', 'sleep')])
        self.ae(count, 1)
        self.ae(msg([window('cat'), window('sleep')]), (text, 2))

    def test_modal_popup_quit_and_menu_actions(self):
        from kitty.boss import Boss
        from kitty.fast_data_types import IMPERATIVE_CLOSE_REQUESTED, NO_CLOSE_REQUESTED, QUIT_CAUSE_NONE, QUIT_CAUSE_OS_REQUEST

        tab, q, windows = self.make_float_tab()
        popup = CountingWindow(10)
        popup.tabref = lambda: tab
        popup.is_modal_popup = True
        q.add_window(windows, popup, floating=parse_float_spec('size=10x5'))
        tab.relayout()
        self.assertIs(windows.modal_window, popup)
        for w in tab:
            w.child = SimpleNamespace(domain_address='')

        class TM(SimpleNamespace):
            def __iter__(self):
                return iter((self.active_tab,))

        tm = TM(active_tab=tab)
        boss = SimpleNamespace(
            os_window_map={1: tm},
            active_tab_manager=tm,
            active_window=popup,
            quit_confirmed=False,
            _call_on_quit_watchers=lambda data: True,
            save_session_if_logging_out=lambda: None,
            handle_quit_confirmation=lambda confirmed: None,
        )
        blocked, combined, confirms, requests = [], [], [], []
        boss.modal_input_blocked = blocked.append
        boss.combine = combined.append

        def confirm(*a, **kw):
            confirms.append(a)
            return SimpleNamespace(id=99)

        boss.confirm = confirm
        boss.modal_popup_in = Boss.modal_popup_in.__get__(boss)
        quit = Boss.quit.__get__(boss)
        menu_action = Boss.user_menu_action.__get__(boss)

        def run_quit(num_running, cause=QUIT_CAUSE_NONE):
            boss.close_windows_with_confirmation_msg = lambda windows, active_window: ('', num_running)
            with (
                patch('kitty.boss.current_application_quit_cause', return_value=cause),
                patch('kitty.boss.current_application_quit_request', return_value=NO_CLOSE_REQUESTED),
                patch('kitty.boss.set_application_quit_request', side_effect=lambda *a: requests.append(a[0])),
            ):
                quit()

        self.addCleanup(self.set_options)
        self.set_options({'confirm_os_window_close': (-1, False)})
        # Quitting needs no confirmation, it is done
        run_quit(0)
        self.ae(requests, [IMPERATIVE_CLOSE_REQUESTED])
        self.ae(blocked, [])
        # A confirmation cannot be shown over the popup, quitting is refused and the popup flashes
        requests.clear()
        run_quit(1)
        self.ae(requests, [NO_CLOSE_REQUESTED])
        self.ae(blocked, [popup.id])
        self.ae(confirms, [])
        # A quit requested by the OS, as for logging out, is not refused, its confirmation is shown
        requests.clear()
        blocked.clear()
        run_quit(1, QUIT_CAUSE_OS_REQUEST)
        self.ae(len(confirms), 1)
        self.ae(blocked, [])
        self.assertNotIn(NO_CLOSE_REQUESTED, requests)
        # The actions of the macOS global menu that act on the popup are done, others are blocked
        with patch('kitty.boss.current_focused_os_window_id', return_value=1):
            menu_action('copy_to_clipboard')
            menu_action('new_tab')
            menu_action('combine : copy_to_clipboard : new_window')
        self.ae(combined, ['copy_to_clipboard'])
        self.ae(blocked, [popup.id, popup.id])
        # When no OS window has the focus, as with the about panel, menu actions are not blocked
        with patch('kitty.boss.current_focused_os_window_id', return_value=0):
            menu_action('new_tab')
        self.ae(combined, ['copy_to_clipboard', 'new_tab'])
        windows.remove_window(popup)
        with patch('kitty.boss.current_focused_os_window_id', return_value=1):
            menu_action('new_window')
        self.ae(combined, ['copy_to_clipboard', 'new_tab', 'new_window'])

    def test_float_title_bar_drag_threshold(self):
        from kitty.boss import Boss
        from kitty.types import WindowResizeDrag, WindowResizeDragData

        tab, q, windows = self.make_float_tab()
        f = self.add_tab_float(tab, 10, 'size=20x10 anchor=top-left offset=10,10')
        fg = windows.group_for_window(f)
        start = tab.float_box(fg)
        left, top = region_of(f)[:2]
        boss = SimpleNamespace(tab_for_id=lambda tab_id: tab)
        boss.drag_resize_of_window = WindowResizeDrag(
            is_active=True, initial_x=100, initial_y=100, data=WindowResizeDragData(horizontal_id=f.id, vertical_id=f.id, is_float=True, float_start=start)
        )
        update = Boss.drag_resize_update.__get__(boss)
        # The jitter of a click does not move the window
        update(102, 103)
        self.ae(region_of(f)[:2], (left, top))
        self.assertFalse(boss.drag_resize_of_window.float_move_started)
        # Once the pointer has moved far enough, the window follows it exactly, also back to small offsets
        update(110, 100)
        self.ae(region_of(f)[:2], (left + 10, top))
        update(101, 102)
        self.ae(region_of(f)[:2], (left + 1, top + 2))

    def test_float_border_press_keeps_relative_placement(self):
        from kitty.boss import Boss
        from kitty.fast_data_types import BOTTOM_EDGE, RIGHT_EDGE
        from kitty.types import WindowResizeDrag, WindowResizeDragData

        tab, q, windows = self.make_float_tab()
        boss = SimpleNamespace(tab_for_id=lambda tab_id: tab)
        update = Boss.drag_resize_update.__get__(boss)

        def start_drag(f, edges):
            fg = windows.group_for_window(f)
            spec, start = fg.floating, tab.float_box(fg)
            boss.drag_resize_of_window = WindowResizeDrag(
                is_active=True,
                initial_x=100,
                initial_y=100,
                cell_width=CELL_WIDTH,
                cell_height=CELL_HEIGHT,
                data=WindowResizeDragData(horizontal_id=f.id, vertical_id=f.id, is_float=True, float_edges=edges, float_start=start),
            )
            return fg, spec, start

        # Dragging an edge out of the area does not change the size, so the placement stays relative
        edge = self.add_tab_float(tab, 11, 'size=50%x50% anchor=bottom')
        fg, spec, start = start_drag(edge, BOTTOM_EDGE)
        update(100, 100 + 3 * CELL_HEIGHT)
        self.ae(fg.floating, spec)
        self.assertFalse(boss.drag_resize_of_window.float_move_started)

        f = self.add_tab_float(tab, 10, 'size=50%x50%')
        fg, spec, start = start_drag(f, RIGHT_EDGE)
        # Pressing on the border, with less than a cell of jitter, leaves the placement relative
        update(100, 100)
        update(101 + CELL_WIDTH // 2, 99)
        self.ae(fg.floating, spec)
        # as does moving along the axis that the edge being dragged does not resize
        update(100, 100 + 3 * CELL_HEIGHT)
        self.ae(fg.floating, spec)
        # Resizing by a cell makes it absolute, coming back restores the original size
        update(100 + CELL_WIDTH, 100)
        self.ae(tab.float_box(fg)[2], start[2] + 1)
        update(100, 100)
        self.ae(tab.float_box(fg), start)
        self.assertFalse(fg.floating.width_is_percent)

    def test_move_float_by_pixels(self):
        tab, q, windows = self.make_float_tab()
        f = self.add_tab_float(tab, 10, 'size=20x10 anchor=top-left offset=10,10')
        fg = windows.group_for_window(f)
        start = (10, 10, 20, 10)
        left, top = region_of(f)[:2]
        # Moving follows the pointer to the pixel, without changing the spec
        tab.move_float_by_pixels(f.id, start, 3, -2)
        self.ae(region_of(f)[:2], (left + 3, top - 2))
        self.ae(fg.floating, parse_float_spec('size=20x10 anchor=top-left offset=10,10'))
        tab.move_float_by_pixels(f.id, start, 2 * CELL_WIDTH + 1, CELL_HEIGHT - 1)
        self.ae(region_of(f)[:2], (left + 2 * CELL_WIDTH + 1, top + CELL_HEIGHT - 1))
        # When the move ends the float stays where it was dropped, its offset is fractional
        tab.end_float_move(f.id)
        self.ae(fg.float_drag_offset, (0, 0))
        self.ae(tab.float_box(fg), (12.1, 10.95, 20, 10))
        self.ae(fg.floating, parse_float_spec('size=20x10 anchor=top-left offset=12.1,10.95'))
        self.ae(region_of(f)[:2], (left + 2 * CELL_WIDTH + 1, top + CELL_HEIGHT - 1))
        # Moving is limited to the area, the float can be moved flush with its edges
        start = tab.float_box(fg)
        tab.move_float_by_pixels(f.id, start, -10000, 10000)
        self.ae(region_of(f)[0], 0)
        tab.end_float_move(f.id)
        self.ae(tab.float_box(fg), (0, (600 - 10 * CELL_HEIGHT - 2 * DECORATION) / CELL_HEIGHT, 20, 10))
        self.ae(region_of(f)[3], 600)
        # Moving by a cell with the keyboard keeps the fractional part
        tab.set_float_box(fg, 3.5, 4.25, 20, 10)
        tab.windows.set_active_window_group_for(f)
        tab.move_window('right')
        self.ae(tab.float_box(fg), (4.5, 4.25, 20, 10))
        # A move that ends where it started leaves the float unchanged
        start = tab.float_box(fg)
        tab.move_float_by_pixels(f.id, start, 1, 1)
        tab.move_float_by_pixels(f.id, start, 0, 0)
        tab.end_float_move(f.id)
        self.ae(tab.float_box(fg), start)

    def test_resize_and_move_floats(self):
        tab, q, windows = self.make_float_tab()
        f = self.add_tab_float(tab, 10)
        fg = windows.group_for_window(f)
        # The anchor and offset are kept when resizing
        self.assertIsNone(tab.resize_window_by(f.id, 2, True))
        self.ae(fg.floating, parse_float_spec('size=12x5'))
        self.assertIsNone(tab.resize_window_by(f.id, -2, False))
        self.ae(fg.floating, parse_float_spec('size=12x3'))
        self.ae(tab.resize_window_by(f.id, 1000, True), None)
        self.ae(fg.floating.width, (1000 - 2 * DECORATION) // CELL_WIDTH)
        self.ae(tab.resize_window_by(f.id, 1, True), 'Could not resize')
        self.ae(tab.resize_window_by(f.id, -1000, False), None)
        self.ae(fg.floating.height, 1)
        # Fractions are of the current size, small increments change the size by at least a cell
        tab.set_float_box(fg, 5, 5, 10, 5)
        self.assertIsNone(tab.resize_window_by(f.id, 1, True, fraction=0.5))
        self.ae(tab.float_box(fg)[2], 15)
        self.assertIsNone(tab.resize_window_by(f.id, -0.4, True))
        self.ae(tab.float_box(fg)[2], 14)
        # Percentages become a number of cells along the resized axis only
        p = self.add_tab_float(tab, 11, 'size=50%x50%')
        pg = windows.group_for_window(p)
        _, _, width, height = tab.float_box(pg)
        tab.resize_window_by(p.id, 1, False)
        self.ae((pg.floating.width, pg.floating.width_is_percent, pg.floating.height, pg.floating.height_is_percent), (50, True, height + 1, False))
        # The active float is moved a cell at a time
        tab.set_float_box(fg, 5, 5, 10, 5)
        windows.set_active_window_group_for(f)
        x, y, width, height = tab.float_box(fg)
        tab.move_window('right')
        self.ae(tab.float_box(fg), (x + 1, y, width, height))
        tab.move_window('top')
        self.ae(tab.float_box(fg), (x + 1, y - 1, width, height))
        tab.move_window(1)
        self.ae(tab.float_box(fg), (x + 1, y - 1, width, height))

    def test_raise_on_focus(self):
        tab, q, windows = self.make_float_tab()
        a, b = self.add_tab_float(tab, 10), self.add_tab_float(tab, 11)
        owned = CountingWindow(12)
        q.add_window(windows, owned, floating=parse_float_spec(), dock_owner=windows.groups[0])
        ag, bg, og = (windows.group_for_window(x) for x in (a, b, owned))
        self.ae(windows.tab_floats, [ag, bg])
        windows.set_active_window_group_for(a)
        self.ae(windows.tab_floats, [bg, ag])
        # Floats over windows are always below floats over the tab
        windows.set_active_window_group_for(owned)
        self.ae(list(windows.iter_float_groups()), [og, bg, ag])
        self.assertFalse(windows.raise_float(ag))
        self.assertTrue(windows.raise_float(bg))
        self.ae(windows.tab_floats, [ag, bg])

    def test_hidden_floats(self):
        tab, q, windows = self.make_float_tab()
        h = self.add_tab_float(tab, 10, 'hidden=yes')
        v = self.add_tab_float(tab, 11)
        hg, vg = windows.group_for_window(h), windows.group_for_window(v)
        # A float created hidden is not shown and does not take the focus
        self.assertFalse(h.is_visible_in_layout)
        self.assertFalse(hg.focusable)
        self.assertIs(windows.active_window, v)
        self.ae(list(windows.iter_float_groups(only_visible=True)), [vg])
        self.ae(hg.as_simple_dict()['float']['hidden'], True)
        self.ae([n for n, w in windows.iter_windows_with_number(only_visible=False)], [0, 1])
        # Hiding the focused float returns the focus to the previous window
        self.assertTrue(tab.set_float_hidden(v, True))
        self.assertFalse(v.is_visible_in_layout)
        self.assertIs(windows.active_window, windows.id_map[1])
        self.assertFalse(tab.set_float_hidden(v, True))
        self.ae(vg.floating.as_spec_string, 'size=10x5 hidden=yes')
        # Showing a float raises and focuses it
        self.assertTrue(tab.set_float_hidden(h, False))
        self.assertTrue(h.is_visible_in_layout)
        self.assertIs(windows.active_window, h)
        self.ae(windows.tab_floats[-1], hg)

    def test_toggle_float_focus(self):
        tab, q, windows = self.make_float_tab(2)
        windows.set_active_group_idx(1)
        tab.toggle_float_focus()
        self.assertIs(windows.active_window, windows.id_map[2])
        a = self.add_tab_float(tab, 10)
        self.add_tab_float(tab, 11, 'focusable=no')
        self.add_tab_float(tab, 12, 'hidden=yes')
        self.assertIs(windows.active_window, a)
        tab.toggle_float_focus()
        self.assertIs(windows.active_window, windows.id_map[2])
        # The topmost visible float that can be focused gets the focus
        tab.toggle_float_focus()
        self.assertIs(windows.active_window, a)

    def test_next_and_previous_float(self):
        tab, q, windows = self.make_float_tab(2)
        normal = windows.id_map[1]
        # Nothing happens without floats
        self.assertFalse(tab.focus_nth_next_float(1))
        self.assertIs(windows.active_window, normal)
        a, b, c = (self.add_tab_float(tab, 10 + i) for i in range(3))
        self.add_tab_float(tab, 13, 'focusable=no')
        hidden = self.add_tab_float(tab, 14, 'hidden=yes')
        owned = CountingWindow(15)
        q.add_window(windows, owned, floating=parse_float_spec(), dock_owner=windows.groups[1])
        q(windows)
        windows.set_active_group_idx(0)
        # With no float focused, the first or last one is focused
        tab.next_float()
        self.assertIs(windows.active_window, a)
        windows.set_active_group_idx(0)
        tab.previous_float()
        self.assertIs(windows.active_window, owned)
        # The order is the order of creation, regardless of the stacking order
        # and of what the floats float over, wrapping around. Floats that cannot be
        # focused or are hidden are skipped.
        seen = []
        for _ in range(5):
            tab.next_float()
            seen.append(windows.active_window)
        self.ae(seen, [a, b, c, owned, a])
        self.ae(windows.tab_floats[-1], windows.group_for_window(a))
        for _ in range(2):
            tab.previous_float()
        self.assertIs(windows.active_window, c)
        # Shown floats are included again, in their place in the order
        tab.set_float_hidden(hidden, False)
        self.assertIs(windows.active_window, hidden)
        tab.next_float()
        self.assertIs(windows.active_window, owned)
        tab.previous_float()
        tab.previous_float()
        self.assertIs(windows.active_window, c)
        # A modal float keeps the focus
        m = self.add_tab_float(tab, 16, 'modal=yes')
        m.is_modal_popup = True
        self.assertFalse(tab.focus_nth_next_float(1))
        self.assertIs(windows.active_window, m)

    def test_next_float_details(self):
        tab, q, windows = self.make_float_tab(2)
        windows.set_active_group_idx(1)
        a = self.add_tab_float(tab, 10)
        b = self.add_tab_float(tab, 11, 'focusable=no hidden=yes')
        ag, bg = windows.group_for_window(a), windows.group_for_window(b)
        # A float that cannot be focused is shown over the focused float, which
        # is the only one to cycle to, so it is raised without changing the focus
        windows.set_float_hidden(bg, False)
        self.ae(windows.tab_floats, [ag, bg])
        self.assertIs(windows.active_window, a)
        self.assertTrue(tab.focus_nth_next_float(1))
        self.ae(windows.tab_floats, [bg, ag])
        self.assertFalse(tab.focus_nth_next_float(1))
        # An overlay in a float gets the focus along with its float
        c = self.add_tab_float(tab, 12)
        overlay = CountingWindow(13)
        q.add_window(windows, overlay, overlay_for=c.id)
        q(windows)
        tab.next_float()
        self.assertIs(windows.active_window, a)
        tab.next_float()
        self.assertIs(windows.active_window, overlay)
        # toggle_float_focus still returns to the window that had the focus before
        tab.toggle_float_focus()
        self.assertIs(windows.active_window, windows.id_map[2])

    def test_visual_select_char_rect(self):
        from kitty.types import WindowGeometry
        from kitty.window_list import visual_select_char_rect

        def rect(left, top, right, bottom):
            return visual_select_char_rect(WindowGeometry(left, top, right, bottom, 0, 0), CELL_WIDTH, CELL_HEIGHT)

        # The character is centered and at most twelve cells tall, the area
        # includes where it is with a title bar of up to two cells above it, and
        # characters up to a quarter wider than they are tall
        self.ae(rect(100, 50, 600, 650), (200, 230, 500, 490))
        # It is limited by the size of the window
        self.ae(rect(0, 0, 110, 600), (0, 250, 110, 370))
        # No title bar is shown in short windows
        self.ae(rect(0, 0, 500, 40), (237, 10, 262, 30))
        self.assertIsNone(rect(0, 0, 12, 600))

    def test_visual_select_chars_covered(self):
        from kitty.window_list import visual_select_char_rect

        tab, q, windows = self.make_float_tab(2)
        normal = [windows.id_map[1], windows.id_map[2]]

        def add(win_id, spec):
            return self.add_tab_float(tab, win_id, spec)

        def covered(ws):
            return windows.visual_select_chars_covered(ws, CELL_WIDTH, CELL_HEIGHT)

        self.assertFalse(covered(normal))
        # A float that is away from the characters does not cover them
        corner = add(10, 'size=5x2 anchor=top-left')
        self.assertFalse(covered(normal))
        self.assertFalse(covered([corner]))
        # A float that touches the area of a character does not cover it, one that overlaps it does
        r = visual_select_char_rect(normal[0].render_geometry, CELL_WIDTH, CELL_HEIGHT)
        cg = windows.group_for_window(corner)
        for dx, expected in ((0, False), (-1, True)):
            margin = corner.effective_margin('left')
            tab.set_float_box(cg, (r[2] - margin + dx) / CELL_WIDTH, r[1] / CELL_HEIGHT, 5, 2)
            self.ae(cg.frame_edges()[0], r[2] + dx)
            self.ae(covered([normal[0]]), expected)
        tab.set_float_box(cg, 0, 0, 5, 2)
        # The area in which the screen is drawn is used, without any title bar
        render_geometry = normal[0].geometry._replace(top=normal[0].geometry.top + 300)
        with patch.object(type(normal[0]), 'render_geometry', property(lambda w: render_geometry if w is normal[0] else w.geometry)):
            rr = visual_select_char_rect(render_geometry, CELL_WIDTH, CELL_HEIGHT)
            # The float placed at the top of the character without the change is clear of it
            self.assertLess(r[1] + 3 * CELL_HEIGHT, rr[1])
            tab.set_float_box(cg, r[0] / CELL_WIDTH, r[1] / CELL_HEIGHT, 5, 2)
            self.assertFalse(covered([normal[0]]))
            tab.set_float_box(cg, rr[0] / CELL_WIDTH, rr[1] / CELL_HEIGHT, 5, 2)
            self.assertTrue(covered([normal[0]]))
        tab.set_float_box(cg, 0, 0, 5, 2)
        # A large float covers the characters of the windows below it, but not its own
        big = add(11, 'size=50%x50%')
        self.assertTrue(covered(normal))
        self.assertTrue(covered([normal[0]]))
        self.assertFalse(covered([big]))
        # A float covers the character of a float below it, exactly or partly
        top = add(12, 'size=50%x50% offset=1,1')
        self.assertTrue(covered([big]))
        self.assertFalse(covered([top]))
        # Hidden floats cover nothing
        tab.set_float_hidden(top, True)
        tab.set_float_hidden(big, True)
        self.assertFalse(covered(normal))
        # Raising a float changes what it covers
        a, b = add(13, 'size=40%x40%'), add(14, 'size=40%x40%')
        self.assertTrue(covered([a]))
        self.assertFalse(covered([b]))
        tab.set_active_window(a)
        self.assertFalse(covered([a]))
        self.assertTrue(covered([b]))
        # Floats over a window are below the floats over the tab
        owned = CountingWindow(15)
        q.add_window(windows, owned, floating=parse_float_spec('size=40%x40%'), dock_owner=windows.groups[0])
        q(windows)
        self.assertTrue(covered([owned]))

    def test_float_border_when_overlay_behind_is_raised(self):
        # Kittens that report when they are ready, such as hints, start as an
        # overlay behind the window and are raised when ready. The borders must be
        # computed after the raised overlay is visible, as a floating window is
        # only drawn when the top window in its group is visible.
        tab, q, windows = self.make_float_tab()
        f = self.add_tab_float(tab, 10)
        fg = windows.group_for_window(f)
        overlay = CountingWindow(11)
        q.add_window(windows, overlay, overlay_for=f.id, put_overlay_behind=True)
        q(windows)
        self.assertIs(fg.windows[-1], f)
        float_visible_when_borders_computed = []
        tab.relayout_borders = lambda: float_visible_when_borders_computed.append(fg.is_visible_in_layout)
        tab.mark_tab_bar_dirty = Mock()
        tab.active_window_changed = RealTab.active_window_changed.__get__(tab)
        windows.tabref = lambda: tab
        windows.move_window_to_top_of_group(overlay)
        self.assertTrue(overlay.is_visible_in_layout)
        self.ae(float_visible_when_borders_computed, [True])

    def test_toggle_float_focus_restores_previous_window(self):
        tab, q, windows = self.make_float_tab(2)
        owner, other = windows.groups
        window_float = add_float(q, windows, 10, owner=owner)
        tab.relayout()
        windows.set_active_group(other.id)
        tab.toggle_float_focus()
        self.assertIs(windows.active_window, window_float)
        tab.toggle_float_focus()
        self.assertIs(windows.active_group, other)
        # A focused dock is restored too, skipping the floats focused after it
        dock = CountingWindow(11)
        q.add_window(windows, dock, dock=dock_spec('bottom', '1'))
        self.assertIs(windows.active_window, dock)
        tab_float = self.add_tab_float(tab, 12)
        windows.set_active_window_group_for(window_float)
        windows.set_active_window_group_for(tab_float)
        tab.toggle_float_focus()
        self.assertIs(windows.active_window, dock)

    def test_toggle_floating_window(self):
        from kitty.boss import Boss

        tab, q, windows = self.make_float_tab()
        a = self.add_tab_float(tab, 10, 'hidden=yes')
        b = self.add_tab_float(tab, 11, 'hidden=yes')
        for w in (a, b):
            w.user_vars = {'scratch': '1'} if w is a else {}

        def match_windows(expr, self_window=None):
            if expr == 'bad':
                raise ValueError('bad expression')
            return [w for w in windows if expr == 'var:scratch' and getattr(w, 'user_vars', {}).get('scratch')]

        boss = SimpleNamespace(
            active_tab=tab, window_for_dispatch=None, active_window=None, match_windows=match_windows, set_active_window=Mock(), show_error=Mock()
        )
        toggle = Boss.toggle_floating_window.__get__(boss)
        hidden = lambda w: windows.group_for_window(w).floating.hidden  # noqa: E731
        toggle('var:scratch')
        self.ae((hidden(a), hidden(b)), (False, True))
        boss.set_active_window.assert_called_once_with(a, switch_os_window_if_needed=True)
        # A shown match that does not have the focus is focused rather than hidden
        boss.set_active_window.reset_mock()
        toggle('var:scratch')
        self.ae((hidden(a), hidden(b)), (False, True))
        boss.set_active_window.assert_called_once_with(a, switch_os_window_if_needed=True)
        # A focused match is hidden
        boss.active_window = a
        toggle('var:scratch')
        self.ae((hidden(a), hidden(b)), (True, True))
        boss.active_window = None
        # With no match expression, the topmost hidden float is shown, or the
        # focused float is hidden. Showing a float raised it, so it is topmost.
        toggle()
        self.ae((hidden(a), hidden(b)), (False, True))
        windows.set_active_window_group_for(a)
        toggle()
        self.ae((hidden(a), hidden(b)), (True, True))
        windows.raise_float(windows.group_for_window(b))
        toggle()
        self.ae((hidden(a), hidden(b)), (True, False))
        toggle('bad')
        boss.show_error.assert_called_once()

    def test_float_title_bar_double_click(self):
        from kitty.boss import Boss
        from kitty.fast_data_types import GLFW_MOUSE_BUTTON_LEFT, GLFW_PRESS
        from kitty.tabs import MouseEvents

        tab, q, windows = self.make_float_tab()
        f = self.add_tab_float(tab, 10, 'title-bar=yes')
        f.set_window_title = Mock()
        tm = SimpleNamespace(recent_title_bar_mouse_events=MouseEvents())
        tab.tab_manager_ref = lambda: tm
        start = tab.float_box(windows.group_for_window(f))
        boss = SimpleNamespace(window_id_map={f.id: f})
        released = Boss.float_title_bar_released.__get__(boss)

        def click(start=start):
            tm.recent_title_bar_mouse_events.add(GLFW_MOUSE_BUTTON_LEFT, 0, GLFW_PRESS, 5, 5, f.id)
            released(tab, f.id, start)

        click()
        f.set_window_title.assert_not_called()
        click()
        f.set_window_title.assert_called_once()
        # A click that moved the window does not count
        f.set_window_title.reset_mock()
        click((0, 0, 1, 1))
        click()
        f.set_window_title.assert_not_called()

    def test_drop_target_under_float(self):
        from kitty.tabs import TabManager as RealTabManager

        tab, q, windows = self.make_float_tab(2)
        f = self.add_tab_float(tab, 10, 'size=10x5 anchor=top-left offset=1,1')
        self.add_tab_float(tab, 11, 'size=10x5 anchor=top-left hidden=yes offset=20,0')
        tm = SimpleNamespace(os_window_id=1, active_tab=tab)
        find = RealTabManager._find_window_at.__get__(tm)
        with patch('kitty.fast_data_types.viewport_for_window', return_value=(SimpleNamespace(left=0, top=0, right=1000, bottom=600),)):
            # The float is at (10, 20) with a margin of one pixel
            self.assertIs(find(50, 50), f)
            self.assertIs(find(11, 21), f)
            # its margin is transparent
            self.assertIs(find(10, 20), windows.id_map[1])
            self.assertIs(find(50, 300), windows.id_map[1])
            # hidden floats do not hide the windows below them
            self.assertIs(find(205, 50), windows.id_map[1])

    def test_set_float_spec(self):
        from kitty.rc.base import PayloadGetter, RemoteControlErrorWithoutTraceback
        from kitty.rc.set_float_spec import set_float_spec, split_hidden_toggle

        self.ae(split_hidden_toggle(['size=10x5 hidden=toggle']), (['size=10x5'], True))
        self.ae(split_hidden_toggle(['hidden=toggle', 'hidden=no']), (['hidden=no'], False))
        self.ae(split_hidden_toggle(['hidden=no hidden=Toggle'])[1], True)
        for bad in ('opacity=0.5', 'modal=yes', 'modal=no'):
            with self.subTest(bad=bad), self.assertRaises(ValueError):
                split_hidden_toggle([bad])
        with self.assertRaises(ValueError):
            split_hidden_toggle(['size'])

        tab, q, windows = self.make_float_tab()
        f = self.add_tab_float(tab, 10, 'size=10x5 title-bar=yes')
        g = self.add_tab_float(tab, 11, 'hidden=yes')
        fg, gg = windows.group_for_window(f), windows.group_for_window(g)
        normal = windows.id_map[1]

        def run(settings, *matched):
            payload = PayloadGetter(set_float_spec, {'settings': settings})
            with patch.object(type(set_float_spec), 'windows_for_match_payload', return_value=list(matched)):
                return set_float_spec.response_from_kitty(cast('Boss', None), None, payload)

        # Settings are applied on top of the current settings
        run(['anchor=top offset=0,1', 'size=20x6'], f)
        self.ae(fg.floating, parse_float_spec('anchor=top offset=0,1 size=20x6 title-bar=yes'))
        self.ae(region_of(f)[1], CELL_HEIGHT)
        # Windows that are not floating are ignored, but at least one floating window must match
        run(['size=21x6'], normal, f)
        self.ae(fg.floating.width, 21)
        with self.assertRaises(RemoteControlErrorWithoutTraceback):
            run(['size=21x6'], normal)
        # Invalid settings change nothing
        for bad in (['size=bad'], ['opacity=0.5'], ['colour=red']):
            with self.subTest(bad=bad), self.assertRaises(RemoteControlErrorWithoutTraceback):
                run(bad, f, g)
        self.ae(fg.floating.width, 21)
        # hidden=toggle toggles each window, shown windows are focused
        run(['hidden=toggle'], f, g)
        self.ae((fg.floating.hidden, gg.floating.hidden), (True, False))
        self.assertFalse(f.is_visible_in_layout)
        self.assertTrue(g.is_visible_in_layout)
        self.assertIs(windows.active_window, g)
        run(['hidden=no'], f)
        self.assertIs(windows.active_window, f)
        self.ae(windows.tab_floats[-1], fg)
        # Whether a window is modal cannot be changed, and a modal window must stay focusable
        m = self.add_tab_float(tab, 12, 'size=10x5 modal=yes')
        mg = windows.group_for_window(m)
        for bad in (['modal=no'], ['focusable=no'], ['on-last-window-close=promote']):
            with self.subTest(bad=bad), self.assertRaises(RemoteControlErrorWithoutTraceback):
                run(bad, m)
        self.assertTrue(tab.set_float_spec(m, parse_float_spec('size=12x5')))
        self.ae(mg.floating, parse_float_spec('size=12x5 modal=yes'))
        # Only windows floating over a tab can be promoted
        run(['on-last-window-close=promote'], f)
        self.ae(fg.floating.on_last_window_close, 'promote')
        owned = add_float(q, windows, 13, owner=windows.groups[0])
        owned.tabref = lambda: tab
        with self.assertRaises(RemoteControlErrorWithoutTraceback):
            run(['on-last-window-close=promote'], owned)

    def test_launch_with_invalid_float_spec(self):
        from kitty.rc.base import PayloadGetter, RemoteControlErrorWithoutTraceback
        from kitty.rc.launch import launch

        for window_type, spec in (
            ('float-tab', 'size=bad'),
            ('float-window', 'on-last-window-close=promote'),
            ('float-os-window', 'on-last-window-close=promote'),
        ):
            payload = PayloadGetter(launch, {'type': window_type, 'float_spec': [spec]})
            with (
                self.subTest(window_type=window_type, spec=spec),
                patch('kitty.rc.launch.do_launch') as do_launch,
                self.assertRaises(RemoteControlErrorWithoutTraceback),
            ):
                launch.response_from_kitty(cast('Boss', None), None, payload)
            do_launch.assert_not_called()

    def test_float_match_states(self):
        tab, q, windows = self.make_float_tab()
        f = self.add_tab_float(tab, 10)
        h = self.add_tab_float(tab, 11, 'hidden=yes')
        normal = windows.id_map[1]

        def matches(w, state):
            return RealWindow.matches_query(cast(RealWindow, w), 'state', state)

        self.ae([matches(w, 'floating') for w in (normal, f, h)], [False, True, True])
        self.ae([matches(w, 'hidden') for w in (normal, f, h)], [False, False, True])

    def test_focusing_hidden_float_shows_it(self):
        tab, q, windows = self.make_float_tab()
        h = self.add_tab_float(tab, 10, 'hidden=yes')
        self.assertFalse(h.is_visible_in_layout)
        tab.set_active_window(h)
        self.assertTrue(h.is_visible_in_layout)
        self.assertFalse(windows.group_for_window(h).floating.hidden)
        self.assertIs(windows.active_window, h)

    def test_visible_state(self):
        q = make_layout(Stack)
        windows = make_windows(q, 2)
        tab = SimpleNamespace(windows=windows)
        tm = SimpleNamespace(active_tab=tab)
        tab.tab_manager_ref = lambda: tm
        h = CountingWindow(10)
        q.add_window(windows, h, floating=parse_float_spec('hidden=yes'))
        overlay = CountingWindow(11)
        q.add_window(windows, overlay, overlay_for=1)
        windows.set_active_group_idx(0)
        q(windows)
        for w in windows:
            w.tabref = lambda: tab

        def matches(w, state):
            return RealWindow.matches_query(cast(RealWindow, w), 'state', state)

        base, inactive = windows.id_map[1], windows.id_map[2]
        # Only the overlay is shown: its base window is covered, the other window is hidden by the
        # Stack layout and the float is explicitly hidden
        self.ae([matches(w, 'visible') for w in (overlay, base, inactive, h)], [True, False, False, False])
        # Only the explicitly hidden float is hidden
        self.ae([matches(w, 'hidden') for w in (overlay, base, inactive, h)], [False, False, False, True])
        # Windows in inactive tabs are not visible
        tm.active_tab = None
        self.assertFalse(matches(overlay, 'visible'))

    def test_rounded_floats_keep_cells_inside_their_border(self):
        from math import ceil, sqrt

        self.set_options({'tab_bar_style': 'hidden', 'window_padding_width': FloatEdges(0, 0, 0, 0), 'window_border_radius': (0, 'px')})
        reset_group_id_counter()
        tm = OSWindowTabManager()
        self.patch_c_calls()
        tab = OSWindowTab(tm, 101)

        class PaddingWindow(CountingWindow):
            "Uses the padding logic of real windows"

            os_window_id = 1
            uses_single_window_spacing = RealWindow.uses_single_window_spacing
            effective_padding = RealWindow.effective_padding
            configured_padding = RealWindow.configured_padding

            def tabref(self):
                return tab

        main, square, rounded = PaddingWindow(1), PaddingWindow(10), PaddingWindow(11)
        tab.current_layout.add_window(tab.windows, main)
        tab.current_layout.add_window(tab.windows, square, floating=parse_float_spec())
        tab.current_layout.add_window(tab.windows, rounded, floating=parse_float_spec('border-radius=21px'))
        rg = tab.windows.group_for_window(rounded)
        with patch('kitty.window.pt_to_px', side_effect=lambda val, os_window_id: round(val)):
            self.ae((main.effective_padding('left'), square.effective_padding('left')), (0, 0))
            # The border of the test windows is one pixel wide
            expected = ceil((21 - 1) * (1 - 1 / sqrt(2)))
            self.ae(rg.float_corner_padding(), expected)
            self.ae([rounded.effective_padding(e) for e in ('left', 'top', 'right', 'bottom')], [expected] * 4)
            # More padding than needed is kept
            rounded.padding = EdgeWidths({'left': 30, 'top': 30, 'right': 30, 'bottom': 30})
            self.ae(rounded.effective_padding('left'), 30)
            # The global corner radius is used when the float does not set one
            self.set_options({'tab_bar_style': 'hidden', 'window_padding_width': FloatEdges(0, 0, 0, 0), 'window_border_radius': (11, 'px')})
            self.ae(tab.windows.group_for_window(square).float_corner_padding(), ceil(10 * (1 - 1 / sqrt(2))))

    def test_floats_do_not_collapse_margins(self):
        self.set_options({'tab_bar_style': 'hidden', 'collapse_window_margins': True})
        q = make_layout(Tall)
        windows = make_windows(q, 1)
        f = add_float(q, windows, 10)
        # The test windows have a margin, border and padding of one pixel, a collapsed margin of one pixel is zero or one pixel
        self.ae([windows.group_for_window(f).decoration(e) for e in ('left', 'right')], [DECORATION, DECORATION])
        self.ae([windows.groups[0].decoration(e) for e in ('left', 'right')], [DECORATION, DECORATION - 1])

    def test_unfocusable_float_gives_back_focus(self):
        tab, q, windows = self.make_float_tab()
        f = self.add_tab_float(tab, 10)
        self.assertIs(windows.active_window, f)
        fg = windows.group_for_window(f)
        self.assertTrue(tab.set_float_spec(f, fg.floating._replace(focusable=False)))
        self.assertIs(windows.active_window, windows.id_map[1])
        self.assertTrue(f.is_visible_in_layout)

    def test_spec_numbers_round_trip(self):
        from kitty.types import parse_dock_spec

        spec = parse_float_spec('size=33.33333333%x50% opacity=0.123456789 shadow-color=red@0.333333 border-width=1.5px')
        self.ae(parse_float_spec(spec.as_spec_string), spec)
        self.assertIn('size=33.33333333%x50%', spec.as_spec_string)
        dock = parse_dock_spec('size=12.3456789%')
        self.ae(parse_dock_spec(dock.as_spec_string), dock)

    def test_popup_target(self):
        from kitty.types import parse_dock_spec

        q = make_layout(Tall)
        windows = make_windows(q, 2)
        w1 = windows.id_map[1]
        g0, g1 = windows.groups
        self.ae(windows.popup_target_for(w1), (g0, False))
        # Popups for floats and docks float over what they are attached to, so that they are above them
        wf = add_float(q, windows, 10, owner=g1)
        self.ae(windows.popup_target_for(wf), (g1, False))
        tf = add_float(q, windows, 11)
        self.ae(windows.popup_target_for(tf), (None, False))
        d = CountingWindow(12)
        q.add_window(windows, d, dock=parse_dock_spec('edge=left size=10'), dock_owner=g0)
        self.ae(windows.popup_target_for(d), (g0, False))
        windows.hosts_os_window_docks = True
        of = CountingWindow(13)
        q.add_window(windows, of, floating=parse_float_spec(), os_window_dock=True)
        self.ae(windows.popup_target_for(of), (None, True))
        # Popups over the tab float over the tab, unless they need to be above an OS window float
        for w in (w1, wf, tf, d):
            self.ae(windows.popup_target_for(w, over_tab=True), (None, False))
        self.ae(windows.popup_target_for(of, over_tab=True), (None, True))

    def test_popup_sizes(self):
        from kitty.popups import MAX_WIDTH, MIN_WIDTH, POPUP_STYLE, popup_for_choices, popup_for_line, rows_for_line

        self.ae(rows_for_line('', 10), 1)
        self.ae(rows_for_line('aaaa bbbb', 6), 2)
        self.ae(rows_for_line('aaaa bbbb', 9), 1)
        # Words longer than the width are broken
        self.ae(rows_for_line('a' * 25, 10), 3)
        # Only short trailing words are moved to the next row
        self.ae(rows_for_line('a ' + 'b' * 30, 10), 4)
        self.ae(rows_for_line('a ' + 'b' * 30, 20), 2)

        def check(spec, width, height, title_bar=False):
            self.ae((spec.width, spec.width_is_percent, spec.height, spec.height_is_percent), (width, False, height, False))
            self.ae(spec.title_bar, title_bar)
            self.ae(spec.opacity, POPUP_STYLE.opacity)
            self.assertIsNotNone(spec.shadow)
            self.ae(spec.border_color, spec.border_active_color)

        # An empty row above and below the message, a row between the message and the boxes and one below the boxes
        check(popup_for_choices('Are you sure?'), MIN_WIDTH, 7)
        check(popup_for_choices('Are you sure?', title='Close'), MIN_WIDTH, 7, True)
        # Formatting does not take up space
        check(popup_for_choices('\x1b[31m' + 'x' * 50 + '\x1b[m'), 56, 7)
        check(popup_for_choices('\x1b]66;w=1;a\a' + 'x' * 49 + '\x1b]8;;http://a.b\x1b\\x\x1b]8;;\x1b\\'), 57, 7)
        check(popup_for_choices('line one\nline two\n\nline four'), MIN_WIDTH, 10)
        long = ' '.join(['word'] * 40)
        check(popup_for_choices(long), MAX_WIDTH, 9)
        # Choices that do not fit in one row of boxes are wrapped onto more rows
        choices = [f'{c}:{c} choice with a long name' for c in 'abcde']
        spec = popup_for_choices('Choose', choices)
        self.ae(spec.width, MAX_WIDTH)
        self.assertGreaterEqual(spec.height, 1 + 1 + 1 + 3 * 3 + 1)
        # The message, the prompt and an empty row
        check(popup_for_line('Enter a name:'), MIN_WIDTH + 20, 3)
        check(popup_for_line('Enter a name:', title='Name', extra_rows=10), MIN_WIDTH + 20, 13, True)

    def test_kitten_popups(self):
        from kitty.options.utils import parse_key_action
        from kitty.popups import POPUP_STYLE, parse_kitten_popup_args, popup_for_kitten

        p = parse_kitten_popup_args
        self.ae(p(['hints', '--float-spec', 'x']), (None, ['hints', '--float-spec', 'x']))
        self.ae(p(['--float-spec', '', 'themes', '--x']), ([''], ['themes', '--x']))
        self.ae(p(['--float-spec=size=10x10', '--float-spec', 'anchor=top', 'a']), (['size=10x10', 'anchor=top'], ['a']))
        self.ae(p(['--float-spec=a=b']), (['a=b'], []))
        self.assertRaises(ValueError, p, ['--float-spec'])
        spec = popup_for_kitten()
        self.ae((spec.width, spec.width_is_percent, spec.height, spec.height_is_percent), (80, True, 80, True))
        self.ae((spec.opacity, spec.shadow, spec.title_bar), (POPUP_STYLE.opacity, POPUP_STYLE.shadow, False))
        self.ae(spec.border_color, spec.border_active_color)
        spec = popup_for_kitten('size=20x10 opacity=1', 'anchor=top title-bar=yes')
        self.ae((spec.width, spec.width_is_percent, spec.height, spec.anchor, spec.opacity, spec.title_bar), (20, False, 10, 'top', 1, True))
        self.assertRaises(ValueError, popup_for_kitten, 'nonsense')
        ka = parse_key_action('kitten --float-spec "size=10x10 anchor=top" unicode_input --tab x')
        self.ae((ka.func, ka.args), ('kitten', ('--float-spec', 'size=10x10 anchor=top', 'unicode_input', '--tab', 'x')))
        ka = parse_key_action('command_palette --float-spec "size=10x10"')
        self.ae((ka.func, ka.args), ('command_palette', ('--float-spec', 'size=10x10')))
        self.ae(parse_key_action('command_palette').args, ())
