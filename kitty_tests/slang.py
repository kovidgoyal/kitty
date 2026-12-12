#!/usr/bin/env python
# License: GPLv3 Copyright: 2026, Kovid Goyal <kovid at kovidgoyal.net>

import hashlib
import importlib.resources as ir
import json
import os
import shutil
import signal
import subprocess
import sys
import tempfile
from collections.abc import Callable
from concurrent.futures import ThreadPoolExecutor
from unittest.mock import patch

from kitty.constants import gpu_driver_path, is_macos, kitty_slangc_exe, shaders_dir
from kitty.fast_data_types import gpu_shader_target, load_gpu_driver
from kitty.shaders import slangc
from kitty.shaders.slang import (
    METAL_FIXUP_MARKER,
    MSL_PUSH_CONSTANTS_NAME,
    PUSH_CONSTANTS_MAX_SIZE,
    EntryPoint,
    GLSLMetadata,
    LoadShaderPrograms,
    ShaderTarget,
    SlangFile,
    SlangShaderQuery,
    Stage,
    apply_pipeline_specializations,
    build_custom_shader_pipeline,
    build_import_graph,
    cell_variant,
    cell_variations,
    clear_caches,
    custom_shader,
    defines_pointer_map,
    fixup_metal_code,
    get_custom_pipeline_src,
    get_custom_shader_src,
    metal_compiler_available,
    msl_validation_command,
    parse_pipeline_definition,
    parse_slang_declarations,
    parse_slang_text,
    parse_var_directive,
    pipeline_definition,
    pointer_map_shaders,
    program_metadata,
    slangc_version,
    spirv_validation_command,
    text_contrast_is_identity,
    topological_layers,
    topological_sort,
    variant_name,
)

from .base import BaseTest

_SUPPORT_SHADER_NAMES = frozenset(('types', 'pipeline'))


def skip_if_no_slangc(self: BaseTest) -> None:
    if not os.access(exe := kitty_slangc_exe(), os.X_OK):
        self.skipTest(f'The slang shader compiler {exe} does not exist')


def driver_shader_target() -> ShaderTarget:
    # The shader target of the GPU driver, loading the driver does not need a window
    if not gpu_shader_target():
        load_gpu_driver(gpu_driver_path())
    return ShaderTarget.parse(gpu_shader_target())


class TestSlang(BaseTest):
    def test_program_params(self):
        # The uniform parameters of every built-in program are in a single
        # push constant block shared by all stages, see PUSH_CONSTANTS_MAX_SIZE
        target = driver_shader_target()
        tdir = os.path.join(shaders_dir, target.id)
        names = [x for x in os.listdir(tdir) if x.endswith('.json')]
        self.assertTrue(names, f'No compiled shaders in {tdir}')
        for name in names:
            with open(os.path.join(tdir, name)) as f:
                m = json.load(f)
            push = [b for b in m['param_blocks'] if b['slot'] < 0]
            self.assertLessEqual(len(push), 1, name)
            for b in push:
                self.assertFalse(b['name'], name)
                self.assertLessEqual(b['size'], PUSH_CONSTANTS_MAX_SIZE, name)
            for b in m['param_blocks']:
                self.assertNotIn('stage', b, name)
        if target.family == 'glsl':
            # OpenGL window framebuffers have their origin at the bottom left,
            # vertex shaders flip y when kitty_flip_y is -1, see fixup_opengl_code()
            for name in os.listdir(tdir):
                if name.endswith('.vert.glsl'):
                    with open(os.path.join(tdir, name)) as f:
                        src = f.read()
                    self.assertIn('uniform float kitty_flip_y;', src, name)
                    self.assertIn('gl_Position.y *= kitty_flip_y;', src, name)
        if 'trail.json' in names:
            with open(os.path.join(tdir, 'trail.json')) as f:
                m = json.load(f)
            (push,) = (b for b in m['param_blocks'] if b['slot'] < 0)
            self.assertEqual({'x_coords', 'y_coords', 'cursor_edge_x', 'cursor_edge_y', 'trail_color', 'trail_opacity'}, {f['name'] for f in push['fields']})

        def field(name: str, offset: int) -> dict:
            t = {'kind': 'vector', 'elementCount': 4, 'elementType': {'kind': 'scalar', 'scalarType': 'float32'}}
            return {'name': name, 'type': t, 'binding': {'kind': 'uniform', 'offset': offset, 'size': 16}}

        def push_block(size: int) -> dict:
            fields = [field(f'f{i}', 16 * i) for i in range(size // 16)]
            return {
                'name': 'uniforms',
                'binding': {'kind': 'pushConstantBuffer', 'index': 0},
                'type': {
                    'kind': 'constantBuffer',
                    'elementVarLayout': {
                        'type': {'kind': 'struct', 'name': 'Params', 'fields': fields},
                        'binding': {'kind': 'uniform', 'offset': 0, 'size': size},
                    },
                },
            }

        refl = {'parameters': [push_block(32)], 'entryPoints': [{'name': 'vertex_main', 'stage': 'vertex', 'parameters': []}]}
        m = program_metadata(target, [refl, refl], GLSLMetadata())
        self.assertEqual(1, len(m['param_blocks']))
        self.assertEqual(['f0', 'f1'], [f['name'] for f in m['param_blocks'][0]['fields']])
        # Too large for push constants
        with self.assertRaises(ValueError):
            program_metadata(target, [{'parameters': [push_block(PUSH_CONSTANTS_MAX_SIZE + 16)], 'entryPoints': []}], GLSLMetadata())
        # Uniform parameters of entry points are not allowed
        refl = {'parameters': [], 'entryPoints': [{'name': 'vertex_main', 'stage': 'vertex', 'parameters': [field('x', 0)]}]}
        with self.assertRaises(ValueError):
            program_metadata(target, [refl], GLSLMetadata())

    def test_msl_target(self):
        # Metal has y=1 at the top in NDC, the vertex entry point negates it, see fixup_metal_code()
        msl = """
struct Params_0
{
    float4 rect_0;
};

struct vertex_main_Result_0
{
    float2 texcoord_0 [[user(TEXCOORD)]];
    float4 position_0 [[position]];
};

[[vertex]] vertex_main_Result_0 vertex_main(uint vertex_id_0 [[vertex_id]], Params_0 constant* uniforms_0 [[buffer(0)]])
{
    vertex_main_Result_0 r_0;
    if (vertex_id_0 == 0U) { r_0.position_0 = float4(0); return r_0; }
    r_0.position_0 = float4(1);
    return r_0;
}

[[fragment]] float4 fragment_main(float2 texcoord_0 [[stage_in]]) { return float4(texcoord_0, 0, 1); }
"""
        eps = {'vertex': 'vertex_main', 'fragment': 'fragment_main'}
        fixed = fixup_metal_code(msl, eps, 'test')
        self.assertIn(METAL_FIXUP_MARKER, fixed)
        self.assertIn('r.position_0.y = -r.position_0.y;', fixed)
        self.assertEqual(2, fixed.count('return kitty_flip_y(r_0);'))
        self.assertIn('return float4(texcoord_0, 0, 1);', fixed)
        self.ae(fixed, fixup_metal_code(fixed, eps, 'test'))
        with self.assertRaises(ValueError):
            fixup_metal_code(msl, {'vertex': 'missing', 'fragment': 'fragment_main'}, 'test')

        # Slang assigns Metal argument table indices itself, they are passed
        # as native names, while the slots remain those of SHADER_BINDING_SLOTS
        target = ShaderTarget.parse('msl-31')
        self.assertTrue(target.is_msl and target.is_single_module)
        scalar = {'kind': 'scalar', 'scalarType': 'float32'}

        def cbuffer(var: str, tname: str, index: int, fields: list[dict]) -> dict:
            return {
                'name': var,
                'binding': {'kind': 'constantBuffer', 'index': index},
                'type': {
                    'kind': 'constantBuffer',
                    'elementVarLayout': {
                        'type': {'kind': 'struct', 'name': tname, 'fields': fields},
                        'binding': {'kind': 'uniform', 'offset': 0, 'size': 4 * len(fields)},
                    },
                },
            }

        def field(name: str, offset: int, scalar_type: str = 'float32') -> dict:
            return {'name': name, 'type': {'kind': 'scalar', 'scalarType': scalar_type}, 'binding': {'kind': 'uniform', 'offset': offset, 'size': 4}}

        texture = {
            'name': 'sprites',
            'bindings': [{'kind': 'shaderResource', 'index': 1}, {'kind': 'samplerState', 'index': 2}],
            'type': {'kind': 'resource', 'baseShape': 'texture2D', 'combined': True, 'resultType': scalar},
        }
        refl = {
            'parameters': [
                cbuffer('uniforms', 'Params', 0, [field('a', 0), field('b', 4)]),
                cbuffer('crd', 'CellRenderData', 3, [field('x', 0)]),
                cbuffer('glt', 'GammaLUT', 2, [field('gamma_lut', 0)]),
                texture,
            ],
            'entryPoints': [{'name': 'vertex_main', 'stage': 'vertex', 'parameters': []}, {'name': 'fragment_main', 'stage': 'fragment', 'parameters': []}],
        }
        m = program_metadata(target, [refl], GLSLMetadata())
        self.ae(m['target'], 'msl-31')
        self.ae(m['entry_points'], {'vertex': 'vertex_main', 'fragment': 'fragment_main'})
        self.ae(m['textures'], {'sprites': 0})
        self.ae(m['blocks']['CellRenderData']['slot'], 6)
        self.ae(
            m['native_names'],
            {MSL_PUSH_CONSTANTS_NAME: 'buffer(0)', 'CellRenderData': 'buffer(3)', 'GammaLUT': 'buffer(2)', 'sprites': 'texture(1) sampler(2)'},
        )
        self.ae([(b['name'], b['slot']) for b in m['param_blocks']], [('GammaLUT', 8), ('', -1)])
        # Metal bools are a single byte, see check_msl_bools()
        refl['parameters'][0] = cbuffer('uniforms', 'Params', 0, [field('a', 0, 'bool'), field('b', 4, 'bool')])
        with self.assertRaises(ValueError):
            program_metadata(target, [refl], GLSLMetadata())
        refl['parameters'][0] = cbuffer('uniforms', 'Params', 0, [field('a', 0, 'bool'), field('b', 4)])
        program_metadata(target, [refl], GLSLMetadata())

        # The built-in shaders compiled for MSL, if they were built
        tdir = os.path.join(shaders_dir, target.id)
        if not os.path.isdir(tdir):
            return
        names = [x for x in os.listdir(tdir) if x.endswith('.json')]
        self.assertTrue(names, f'No compiled shaders in {tdir}')
        for name in names:
            with open(os.path.join(tdir, name)) as f:
                m = json.load(f)
            with open(os.path.join(tdir, name.replace('.json', '.metal'))) as f:
                code = f.read()
            self.assertIn(METAL_FIXUP_MARKER, code, name)
            nn = m['native_names']
            if any(b['slot'] < 0 for b in m['param_blocks']):
                self.assertRegex(nn[MSL_PUSH_CONSTANTS_NAME], r'^buffer\(\d+\)$', name)
            for tex in m['textures']:
                self.assertRegex(nn[tex], r'^texture\(\d+\) sampler\(\d+\)$', name)
            for block in list(m['blocks']) + [b['name'] for b in m['param_blocks'] if b['slot'] >= 0]:
                # Vertex buffers use the highest buffer indices, see VERTEX_BUFFER_INDEX in gpu/metal/internal.h
                self.assertLess(int(nn[block][len('buffer(') : -1]), 15, name)
            for ep in m['entry_points'].values():
                self.assertIn(f' {ep}(', code, name)

    def test_animation_step_parsing(self):
        def step(val):
            return parse_pipeline_definition(['startgroup', f'animation_step {val}', 'shaders focus-highlight', 'endgroup'], 'test')['groups'][0][
                'animation_step'
            ]

        # 0 means "static effect, no periodic redraws" and must survive as 0
        self.ae(step(0), 0)
        self.ae(step(16), 16_000_000)
        self.assertRaises(ValueError, step, -1)

    def test_custom_shader_redraw_logic(self):
        from kitty.fast_data_types import custom_shader_needs_render, simulate_custom_shader_render_ticks

        NEVER = 2**63 - 1  # MONOTONIC_T_MAX, the "nothing scheduled" sentinel
        STEP = 50_000_000  # an animated group redrawing every 50ms
        NOW = 1_000_000_000

        def needs_render(before, after, events=0, now=NOW):
            return custom_shader_needs_render(before, after, events, now)

        idle = (False, NEVER, NEVER)
        static = (True, NEVER, NEVER)
        animating = (True, STEP, NEVER)

        # Nothing active and nothing pending: the shader layer must not ask for frames.
        self.assertFalse(needs_render(idle, idle))
        self.assertFalse(needs_render(idle, idle, events=1))
        # A static group only redraws when an event may have changed its output.
        self.assertFalse(needs_render(static, static))
        self.assertTrue(needs_render(static, static, events=1))
        # An animated group redraws every tick...
        self.assertTrue(needs_render(animating, animating))
        # ...and gets one final frame after it stops, so the effect is cleared.
        self.assertTrue(needs_render(animating, static))
        self.assertTrue(needs_render(animating, idle))
        # Groups turning on or off is always a visible change.
        self.assertTrue(needs_render(idle, static))
        self.assertTrue(needs_render(static, idle))
        # The tick on which a duration bounded animation expires needs a frame,
        # earlier ticks do not.
        self.assertTrue(needs_render((True, NEVER, NOW), static))
        self.assertTrue(needs_render((True, NEVER, NOW - 1), static))
        self.assertFalse(needs_render((True, NEVER, NOW + 1), static))

        # A window with no custom shaders configured must settle into asking for
        # no frames at all, otherwise an idle kitty redraws forever. Test both a
        # zero initialized window and one initialized the way add_os_window()
        # does it, since zero is not the MONOTONIC_T_MAX sentinel.
        self.ae(simulate_custom_shader_render_ticks(8, 0, True), [False] * 8)
        self.ae(simulate_custom_shader_render_ticks(8)[1:], [False] * 7)
        # Even a steady stream of shader events must not produce frames when
        # there are no shaders to draw.
        self.ae(simulate_custom_shader_render_ticks(8, 0xFF, True), [False] * 8)

    def test_custom_shader_user_events(self):
        from kitty.fast_data_types import MAX_SHADER_ANIM_USER_EVENTS, fire_custom_shader_event, simulate_custom_shader_animation
        from kitty.options.utils import KeyAction, parse_key_action

        def pipeline(*groups: str):
            lines = []
            for g in groups:
                lines.append('startgroup')
                lines.extend(g.splitlines())
                lines.append('shaders sample')
                lines.append('endgroup')
            return parse_pipeline_definition(lines, 'test')

        # Parsing
        g = pipeline('animation_start user:find-cursor|tab-change\nanimation_stop user:x.y_z')['groups'][0]
        self.ae(g['animation_start'], ('user:find-cursor', 'tab-change'))
        self.ae(g['animation_end_events'], ('user:x.y_z',))
        g = pipeline('animation_start command-start|alternate-screen-exit\nanimation_stop command-finish|alternate-screen-enter')['groups'][0]
        self.ae(g['animation_start'], ('command-start', 'alternate-screen-exit'))
        self.ae(g['animation_end_events'], ('command-finish', 'alternate-screen-enter'))
        # Trailing comments, including empty ones
        for comment in ('# ', '#', '# some comment', '\t#x'):
            g = pipeline(f'animation_toggle user:toggle-notch {comment}\nanimation_duration 600 {comment}')['groups'][0]
            self.ae(g['animation_toggle'], ('user:toggle-notch',))
            self.ae(g['animation_duration'], 600_000_000)
        for bad in ('user:', 'user:a/b', 'user:' + 'x' * 100, 'usr:a'):
            self.assertRaises(ValueError, pipeline, f'animation_start {bad}')
        # A toggled group stays on until toggled off unless told otherwise
        self.ae(pipeline('animation_toggle user:t')['groups'][0]['animation_end_duration'], 0)
        self.ae(pipeline('animation_toggle user:t\nanimation_stop 100')['groups'][0]['animation_end_duration'], 100_000_000)
        self.ae(pipeline('animation_start user:s\nanimation_toggle user:t')['groups'][0]['animation_end_duration'], -1)
        many = '|'.join(f'user:e{i}' for i in range(MAX_SHADER_ANIM_USER_EVENTS + 1))
        self.assertRaises(ValueError, pipeline, f'animation_start {many}')
        pipeline(f'animation_start {many.rpartition("|")[0]}')

        # The action
        self.ae(parse_key_action('shader_event find-cursor'), KeyAction('shader_event', ('find-cursor', 'active')))
        self.ae(parse_key_action('shader_event user:notch ALL'), KeyAction('shader_event', ('notch', 'all')))
        for bad in ('a b c', 'a sideways', 'a/b'):
            self.assertRaises(ValueError, parse_key_action, f'shader_event {bad}')
        # Events not used by the current pipeline, here no pipeline at all, are ignored
        self.assertFalse(fire_custom_shader_event('find-cursor'))

        # The animation state machine
        p = pipeline(
            'animation_toggle user:t',
            'animation_start user:s\nanimation_stop 20',
            'attach',
            'animation_start user:on\nanimation_toggle user:t\nanimation_stop user:off|0',
            '',
        )
        ticks = [(), ('user:t',), (), ('user:t',), ('user:s', 'user:unknown'), (), (), ('user:on',), ('user:t',), ('user:t', 'user:off'), ('user:on', 'user:t')]
        expected = [
            (False, False, False, False, True),
            (True, False, False, True, True),  # toggled on
            (True, False, False, True, True),  # toggles stay on
            (False, False, False, False, True),  # toggled off
            (False, True, True, False, True),  # started, with the attached group
            (False, True, True, False, True),
            (False, False, False, False, True),  # duration expired
            (False, False, False, True, True),
            (True, False, False, False, True),  # toggles flip each group's own state
            (False, False, False, True, True),  # toggle wins over a simultaneous stop
            (True, False, False, False, True),  # and over a simultaneous start
        ]
        self.ae(simulate_custom_shader_animation(p, ticks), expected)

    def test_custom_shader_progress_events_and_windows(self):
        import re

        from kitty.fast_data_types import CUSTOM_SHADER_WINDOW_TEXELS, CUSTOM_SHADER_WINDOWS_PER_ROW, simulate_custom_shader_animation

        # The layout of the windows texture must be the same in C and the shaders
        src = get_custom_shader_src('types').decode()

        def slang_constant(name: str) -> int:
            m = re.search(rf'static const uint {name} = (\d+);', src)
            assert m is not None, f'{name} not found in types.slang'
            return int(m.group(1))

        self.ae(slang_constant('KITTY_WINDOW_TEXELS'), CUSTOM_SHADER_WINDOW_TEXELS)
        self.ae(slang_constant('KITTY_WINDOWS_PER_ROW'), CUSTOM_SHADER_WINDOWS_PER_ROW)
        # The texels used by KittyWindows.get() must fit in a window's texels
        used = [int(x) for x in re.findall(r'texel\(idx, (\d+)\)', src)]
        self.assertTrue(used)
        self.assertLess(max(used), CUSTOM_SHADER_WINDOW_TEXELS)

        p = parse_pipeline_definition(
            ['startgroup', 'animation_start progress-start', 'animation_stop progress-stop', 'animation_step 0', 'shaders progress-bar', 'endgroup'], 'test'
        )
        self.ae(p['groups'][0]['animation_start'], ('progress-start',))
        self.ae(p['groups'][0]['animation_end_events'], ('progress-stop',))
        ticks: list[tuple[str, ...]] = [(), ('progress-start',), (), ('progress-stop',), ()]
        self.ae(simulate_custom_shader_animation(p, ticks), [(False,), (True,), (True,), (False,), (False,)])

    def test_custom_shader_focus_changes_between_frames(self):
        # https://github.com/kovidgoyal/kitty/issues/10871 focus changes that
        # happen before the OS window is next rendered, for instance, while it
        # is hidden, must leave groups in the state for the final focus, rather
        # than look like simultaneous focus-out and focus-in events
        from kitty.fast_data_types import simulate_custom_shader_animation

        lines = []
        for spec in (
            'animation_start os-window-focus-in\nanimation_stop os-window-focus-out',
            'animation_start os-window-focus-out\nanimation_stop os-window-focus-in',
            'animation_start window-focus-in|user-activity\nanimation_stop window-focus-out',
        ):
            lines.append('startgroup')
            lines.extend(spec.splitlines())
            lines.extend(('animation_step 0', 'shaders sample', 'endgroup'))
        p = parse_pipeline_definition(lines, 'test')
        focused, unfocused = (True, False, True), (False, True, False)
        ticks: list[tuple[str, ...]] = [
            ('focus:in',),
            ('focus:out', 'focus:in'),  # hidden and shown again
            ('focus:in', 'focus:out'),  # briefly focused while hidden
            ('focus:in', 'focus:out', 'focus:in'),
            ('focus:out', 'focus:in', 'focus:out'),
            ('focus:in',),
            # A start event in the same frame as focus out is a hard stop
            ('focus:out', 'user-activity'),
            ('user-activity',),
        ]
        expected = [focused, focused, unfocused, focused, unfocused, focused, unfocused, (False, True, True)]
        self.ae(simulate_custom_shader_animation(p, ticks), expected)

    def test_custom_shader_animation_progress(self):
        from kitty.fast_data_types import simulate_custom_shader_animation

        def pipeline(*groups: str):
            lines = []
            for g in groups:
                lines.append('startgroup')
                lines.extend(g.splitlines())
                lines.append('shaders sample')
                lines.append('endgroup')
            return parse_pipeline_definition(lines, 'test')

        def group(spec: str):
            return pipeline(spec)['groups'][0]

        def progress(spec: str, ticks: list[tuple[str, ...]]) -> list[float | None]:
            # The ticks are 10ms apart
            return [x[0] for x in simulate_custom_shader_animation(pipeline(spec, ''), ticks, True)]

        # Parsing
        self.ae(group('')['animation_duration'], -1)
        self.ae(group('animation_duration 300')['animation_duration'], 300_000_000)
        self.ae(group('')['animation_reverse'], 0)
        self.ae(group('animation_reverse yes')['animation_reverse'], -1)
        self.ae(group('animation_reverse no')['animation_reverse'], 0)
        self.ae(group('animation_reverse 200')['animation_reverse'], 200_000_000)
        self.ae(group('')['animation_loops'], 1)
        self.ae(group('animation_reverse yes\nanimation_loops 3')['animation_loops'], 3)
        for bad in (
            'animation_duration -1',
            'animation_duration x',
            'animation_reverse -1',
            'animation_reverse maybe',
            'animation_reverse yes\nanimation_loops 0',
            'animation_loops 2',
        ):
            self.assertRaises(ValueError, group, bad)

        on, off, none = ('user:t',), ('user:off',), ()
        # Without animation_duration progress follows the stop duration, and a
        # group with no stop duration has no progress
        self.ae(progress('animation_start user:t\nanimation_stop 40', [on, none, none, none, none]), [0, 0.25, 0.5, 0.75, None])
        self.ae(progress('animation_toggle user:t', [on, none, none]), [0, 0, 0])
        # animation_duration makes progress rise to one and stay there
        self.ae(progress('animation_toggle user:t\nanimation_duration 40', [on] + [none] * 5 + [on, none]), [0, 0.25, 0.5, 0.75, 1, 1, None, None])
        # Reversing on toggle off, over animation_duration with yes
        self.ae(
            progress('animation_toggle user:t\nanimation_duration 40\nanimation_reverse yes', [on] + [none] * 4 + [on] + [none] * 4),
            [0, 0.25, 0.5, 0.75, 1, 1, 0.75, 0.5, 0.25, None],
        )
        # ...or over its own duration
        self.ae(
            progress('animation_toggle user:t\nanimation_duration 40\nanimation_reverse 20', [on] + [none] * 4 + [on, none, none]),
            [0, 0.25, 0.5, 0.75, 1, 1, 0.5, None],
        )
        # Stopping part way reverses from the current progress, and restarting
        # while reversing continues rising from there
        self.ae(
            progress('animation_toggle user:t\nanimation_duration 40\nanimation_reverse yes', [on, none, on, on, none, none, none]),
            [0, 0.25, 0.5, 0.25, 0.5, 0.75, 1],
        )
        # Stop events are ignored while reversing, start events restart
        self.ae(
            progress('animation_start user:t\nanimation_stop user:off\nanimation_duration 40\nanimation_reverse yes', [on] + [none] * 4 + [off, off, on, none]),
            [0, 0.25, 0.5, 0.75, 1, 1, 0.75, 0.5, 0.75],
        )
        # The stop duration ending also reverses, with progress having reached one
        self.ae(progress('animation_start user:t\nanimation_stop 40\nanimation_reverse yes', [on] + [none] * 8), [0, 0.25, 0.5, 0.75, 1, 0.75, 0.5, 0.25, None])
        # Loops play the animation forwards and in reverse again after the
        # first reverse, without holding, for example, to blink three times
        self.ae(
            progress('animation_start user:t\nanimation_stop 20\nanimation_duration 20\nanimation_reverse yes\nanimation_loops 3', [on] + [none] * 12),
            [0, 0.5, 1, 0.5, 0, 0.5, 1, 0.5, 0, 0.5, 1, 0.5, None],
        )
        # Starting again while looping goes back to holding at one
        self.ae(
            progress(
                'animation_toggle user:t\nanimation_duration 20\nanimation_reverse yes\nanimation_loops 2', [on, none, none, on, none, none, on, none, none]
            ),
            [0, 0.5, 1, 1, 0.5, 0, 0.5, 1, 1],
        )
        # Attached groups without their own events share the progress, including
        # the easing curve and reversal, of the group they are attached to
        p = pipeline('animation_toggle user:t\nanimation_duration 40\nanimation_curve ease-in\nanimation_reverse yes', 'attach', '')
        results = simulate_custom_shader_animation(p, [on] + [none] * 4 + [on] + [none] * 4, True)
        self.ae([r[0] for r in results], [r[1] for r in results])
        eased = results[2][0]
        assert eased is not None
        self.assertLess(eased, 0.5)
        self.ae([r[1] is None for r in results], [False] * 9 + [True])

    def test_custom_shader_reenable(self):
        from kitty.fast_data_types import CUSTOM_END_PROGRAM
        from kitty.options.types import defaults

        loader = LoadShaderPrograms()
        pipeline = parse_pipeline_definition(['startgroup', 'animation_step 0', 'shaders focus-highlight', 'endgroup'], 'test')
        self.ae(pipeline['groups'][0]['animation_step'], 0)
        with (
            patch('kitty.shaders.slang.parse_pipeline', return_value=pipeline),
            patch('kitty.shaders.slang.build_custom_shader_pipeline', return_value=('vertex', 'fragment', {})),
            patch('kitty.shaders.slang.current_shader_target', return_value=driver_shader_target()),
            patch('kitty.shaders.slang.compile_program') as compile_program,
        ):
            for shaders in (('test',), (), ('test',)):
                loader.opts = defaults._replace(custom_shaders=shaders)
                loader.compile_custom_shaders(allow_recompile=True)
            operations = [c.args[1] for c in compile_program.call_args_list if c.args[0] == CUSTOM_END_PROGRAM]
            self.ae(operations, [('vertex',), (), ('vertex',)])

    def test_slang_parser(self):
        def check(src: str, expected: SlangFile) -> None:
            actual = parse_slang_text(src)
            actual = actual._replace(text='')
            self.assertEqual(expected, actual)

        # Basic vertex + fragment entry points
        check(
            """
[shader("vertex")]
void drawTriangle(float4 pos : POSITION) {
    // vertex code
}

[shader("fragment")]
[numthreads(1, 1, 1)] // Handles intermediate attributes seamlessly
float4 psMain() : SV_Target {
    return float4(1, 0, 0, 1);
}
        """,
            SlangFile('', '', frozenset(), frozenset({EntryPoint(Stage.vertex, 'drawTriangle'), EntryPoint(Stage.fragment, 'psMain')})),
        )

        # Empty source
        check('', SlangFile())

        # Only line comments and block comments, no code
        check('// just a comment\n/* block comment */', SlangFile('', '', frozenset(), frozenset()))

        # Module and import declarations
        check(
            """
module mymodule;
import utils;
import helpers;
""",
            SlangFile('', '', frozenset({'utils', 'helpers'}), frozenset(), 'mymodule'),
        )

        # pixel stage maps to Stage.fragment
        check(
            """
[shader("pixel")]
float4 pixelMain() : SV_Target { return float4(0); }
""",
            SlangFile('', '', frozenset(), frozenset({EntryPoint(Stage.fragment, 'pixelMain')})),
        )

        # Block comment stripping removes multi-line comments before parsing
        check(
            """
/* This is a block comment
   spanning multiple lines */
[shader("vertex")]
void vertMain() {}
""",
            SlangFile('', '', frozenset(), frozenset({EntryPoint(Stage.vertex, 'vertMain')})),
        )

        # Block comment containing a shader attribute must not create a false entry point
        check(
            """
/* [shader("vertex")]
void shouldNotBeDetected() {} */
[shader("fragment")]
void fragMain() {}
""",
            SlangFile('', '', frozenset(), frozenset({EntryPoint(Stage.fragment, 'fragMain')})),
        )

        # Multiple [attr] lines between [shader(...)] and the function declaration are skipped
        check(
            """
[shader("fragment")]
[numthreads(4, 4, 1)]
[SomeOtherAttribute]
float4 fragMain() : SV_Target { return float4(0); }
""",
            SlangFile('', '', frozenset(), frozenset({EntryPoint(Stage.fragment, 'fragMain')})),
        )

        # Multiple entry points: vertex, pixel, and fragment stages
        check(
            """
[shader("vertex")]
void vsMain(float4 pos : POSITION) {}

[shader("pixel")]
float4 psMain() : SV_Target { return float4(0); }

[shader("fragment")]
float4 fsMain() : SV_Target { return float4(0); }
""",
            SlangFile(
                '',
                '',
                frozenset(),
                frozenset(
                    {
                        EntryPoint(Stage.vertex, 'vsMain'),
                        EntryPoint(Stage.fragment, 'psMain'),
                        EntryPoint(Stage.fragment, 'fsMain'),
                    }
                ),
            ),
        )

        # module, imports and entry points together
        check(
            """
module myshader;
import common;

[shader("vertex")]
void vsMain() {}
""",
            SlangFile('', '', frozenset({'common'}), frozenset({EntryPoint(Stage.vertex, 'vsMain')}), 'myshader'),
        )

        # Autoformat style: return type on its own line before function name
        check(
            """
[shader("vertex")]
VertexOutput
vertex_main(uint vertex_id : SV_VertexID) {}
""",
            SlangFile('', '', frozenset(), frozenset({EntryPoint(Stage.vertex, 'vertex_main')})),
        )

        # Autoformat style: return type on own line, function name + open-paren on next, params on following lines
        check(
            """
[shader("fragment")]
float4
fragment_main(
    float2 texcoord : TEXCOORD
) : SV_Target { return float4(0); }
""",
            SlangFile('', '', frozenset(), frozenset({EntryPoint(Stage.fragment, 'fragment_main')})),
        )

        # Autoformat style: attribute lines between [shader] and split return-type/name declaration
        check(
            """
[shader("fragment")]
[numthreads(1, 1, 1)]
float4
psMain() : SV_Target { return float4(1, 0, 0, 1); }
""",
            SlangFile('', '', frozenset(), frozenset({EntryPoint(Stage.fragment, 'psMain')})),
        )

        # Autoformat style: vertex and fragment both split across lines
        check(
            """
[shader("vertex")]
VertexOutput
vsMain(uint id : SV_VertexID) {}

[shader("fragment")]
float4
fsMain(VertexOutput vo) : SV_Target { return float4(0); }
""",
            SlangFile(
                '',
                '',
                frozenset(),
                frozenset({EntryPoint(Stage.vertex, 'vsMain'), EntryPoint(Stage.fragment, 'fsMain')}),
            ),
        )

    def test_slang_ordering(self):
        # Test topological_sort with a manually constructed linear chain: a <- b <- c
        graph: dict[str, SlangFile] = {
            'a': SlangFile('', '', frozenset(), frozenset(), 'a'),
            'b': SlangFile('', '', frozenset({'a'}), frozenset(), 'b'),
            'c': SlangFile('', '', frozenset({'b'}), frozenset(), 'c'),
        }
        order = topological_sort(graph)
        self.assertLess(order.index('a'), order.index('b'))
        self.assertLess(order.index('b'), order.index('c'))

        # Diamond dependency: base <- left, base <- right, left + right <- top
        diamond: dict[str, SlangFile] = {
            'base': SlangFile('', '', frozenset(), frozenset(), 'base'),
            'left': SlangFile('', '', frozenset({'base'}), frozenset(), 'left'),
            'right': SlangFile('', '', frozenset({'base'}), frozenset(), 'right'),
            'top': SlangFile('', '', frozenset({'left', 'right'}), frozenset(), 'top'),
        }
        order2 = topological_sort(diamond)
        self.assertLess(order2.index('base'), order2.index('left'))
        self.assertLess(order2.index('base'), order2.index('right'))
        self.assertLess(order2.index('left'), order2.index('top'))
        self.assertLess(order2.index('right'), order2.index('top'))

        # Node with an import not present in the graph is silently skipped
        partial: dict[str, SlangFile] = {
            'x': SlangFile('', '', frozenset({'missing'}), frozenset(), 'x'),
        }
        self.assertEqual(topological_sort(partial), ['x'])

        # Empty graph
        self.assertEqual(topological_sort({}), [])

        # build_import_graph reads .slang files from a directory tree and parses them
        with tempfile.TemporaryDirectory() as tmpdir:
            files = {
                'a': 'module a;\n',
                'b': 'module b;\nimport a;\n',
                'c': 'module c;\nimport b;\n',
            }
            for name, content in files.items():
                with open(os.path.join(tmpdir, name + '.slang'), 'w') as f:
                    f.write(content)
            graph2 = build_import_graph(tmpdir)
            self.assertEqual(set(graph2.keys()), {'a', 'b', 'c'})
            self.assertEqual(graph2['a'].imports, frozenset())
            self.assertEqual(graph2['b'].imports, frozenset({'a'}))
            self.assertEqual(graph2['c'].imports, frozenset({'b'}))
            self.assertEqual(graph2['a'].module, 'a')

            # Topological sort of file-based graph respects import dependencies
            order3 = topological_sort(graph2)
            self.assertLess(order3.index('a'), order3.index('b'))
            self.assertLess(order3.index('b'), order3.index('c'))

            # Non-.slang files are ignored
            with open(os.path.join(tmpdir, 'ignored.txt'), 'w') as f:
                f.write('not a slang file\n')
            graph3 = build_import_graph(tmpdir)
            self.assertNotIn('ignored', graph3)

    def test_topological_layers(self):
        # Linear chain a <- b <- c produces three layers
        graph: dict[str, SlangFile] = {
            'a': SlangFile('', '', frozenset(), frozenset(), 'a'),
            'b': SlangFile('', '', frozenset({'a'}), frozenset(), 'b'),
            'c': SlangFile('', '', frozenset({'b'}), frozenset(), 'c'),
        }
        layers = topological_layers(graph)
        self.assertEqual(len(layers), 3)
        self.assertIn('a', layers[0])
        self.assertIn('b', layers[1])
        self.assertIn('c', layers[2])

        # Diamond: base <- left, base <- right, left+right <- top
        # base is layer 0, left and right are layer 1, top is layer 2
        diamond: dict[str, SlangFile] = {
            'base': SlangFile('', '', frozenset(), frozenset(), 'base'),
            'left': SlangFile('', '', frozenset({'base'}), frozenset(), 'left'),
            'right': SlangFile('', '', frozenset({'base'}), frozenset(), 'right'),
            'top': SlangFile('', '', frozenset({'left', 'right'}), frozenset(), 'top'),
        }
        layers2 = topological_layers(diamond)
        self.assertEqual(len(layers2), 3)
        self.assertIn('base', layers2[0])
        self.assertIn('left', layers2[1])
        self.assertIn('right', layers2[1])
        self.assertIn('top', layers2[2])

        # Node with import not in graph is treated as layer 0
        partial: dict[str, SlangFile] = {
            'x': SlangFile('', '', frozenset({'missing'}), frozenset(), 'x'),
        }
        layers3 = topological_layers(partial)
        self.assertEqual(len(layers3), 1)
        self.assertIn('x', layers3[0])

        # Empty graph
        self.assertEqual(topological_layers({}), [])

    def test_parse_var_directive(self):
        self.assertEqual(parse_var_directive(['var', 'uint', 'algo', '=', '1']), ('uint', 'algo', '1'))
        self.assertEqual(parse_var_directive(['var', 'float', 'intensity', '=', '0.5']), ('float', 'intensity', '0.5'))
        self.assertEqual(parse_var_directive(['var', 'bool', 'flag', 'true']), ('bool', 'flag', 'true'))
        self.assertEqual(
            parse_var_directive(['var', 'float4', 'tint', '=', 'float4(0,', '0.6,', '0.8,', '1)']),
            ('float4', 'tint', 'float4(0, 0.6, 0.8, 1)'),
        )
        self.assertRaises(ValueError, parse_var_directive, ['var', 'badtype', 'x', '=', '1'])
        self.assertRaises(ValueError, parse_var_directive, ['var', 'uint', '123bad', '=', '1'])
        self.assertRaises(ValueError, parse_var_directive, ['var', 'uint'])

    def test_pointer_map_shaders(self):
        def pms(src: str) -> tuple[tuple[int, int], ...]:
            p = parse_pipeline_definition(src.splitlines(), 'test')
            return pointer_map_shaders(p, lambda g, s: p['groups'][g]['shaders'][s] == 'crt')

        self.ae(pms('startgroup\nshaders crt\nendgroup'), ((0, 0),))
        self.ae(pms('startgroup\nshaders sample\nendgroup'), ())
        # The last shader to run is applied first
        self.ae(pms('startgroup\nshaders crt sample crt\nendgroup\nstartgroup\nshaders crt\nendgroup'), ((1, 0), (0, 2), (0, 0)))
        # Transient effects and passes that do not draw to the screen do not move pointer events
        self.ae(pms('startgroup\nanimation_start tab-change\nshaders crt\nendgroup'), ())
        self.ae(pms('startgroup\nanimation_start user:s\nanimation_stop 100\nshaders crt\nendgroup'), ())
        self.ae(pms('startgroup\nanimation_toggle user:t\nanimation_stop 100\nshaders crt\nendgroup'), ())
        # Effects that last until an event turns them off do
        self.ae(pms('startgroup\nanimation_toggle user:t\nshaders crt\nendgroup'), ((0, 0),))
        self.ae(pms('startgroup\nanimation_start user:s\nanimation_stop never\nshaders crt\nendgroup'), ((0, 0),))
        self.ae(pms('startgroup\nanimation_start user:s\nanimation_stop user:e\nshaders crt\nendgroup'), ((0, 0),))
        self.ae(pms('startgroup\nshaders sample\nendgroup\nstartgroup\nattach\nshaders crt\nendgroup'), ())
        self.ae(pms('textures a\nstartgroup\nshaders crt\noutput_texture a\nendgroup\nstartgroup\nshaders sample\nendgroup'), ())
        # Groups that draw only part of the screen do not move pointer events everywhere
        self.ae(pms('startgroup\nshaders crt\nviewport_size 0.5 1\nendgroup\nstartgroup\nshaders sample\nendgroup'), ())
        self.ae(pms('startgroup\nshaders crt\nviewport_pos 0.5 0\nendgroup\nstartgroup\nshaders sample\nendgroup'), ())

    def test_slang_declarations(self):
        d = parse_slang_declarations("""
#language slang 2026
module m;
import a.b;
// float2 commented_out(float2 pos) { return pos; }
/* float2 also_commented_out(float2 pos) */
static const float4 TINT = float4(0, 0.8, // the tint
    0.6, 1);
static const float ARR[2] = {1, 2};
extern static const bool FLAG;
struct S { float2 not_top_level(float2 p) { return p; } };
public float2
pointer_map(
    float2 pos, KittyCustomShaderData d) : SV_Target {
    static const float local = 1;
    return pos;
}
vector<float, 2> generic<T>(T x) { return float2(0); }
float2 prototype(float2 p);
[shader("fragment")] [numthreads(1, 1, 1)]
float4 frag() { string s = "float2 in_string(float2 p) {}"; return float4(0); }
""")
        self.ae(d.module, 'm')
        self.ae(d.imports, ('a.b',))
        self.ae([f.name for f in d.functions], ['pointer_map', 'generic', 'prototype', 'frag'])
        f = d.function('pointer_map')
        assert f is not None
        self.ae((f.return_type, f.modifiers, f.has_body), ('float2', frozenset({'public'}), True))
        self.ae(d.function('generic').return_type, 'vector<float,2>')
        self.assertFalse(d.function('prototype').has_body)
        self.ae(d.function('frag').attributes, (('shader', ('fragment',)), ('numthreads', ('1', '1', '1'))))
        self.ae(
            [(v.name, v.type, v.modifiers) for v in d.variables],
            [
                ('TINT', 'float4', frozenset({'static', 'const'})),
                ('ARR', 'float', frozenset({'static', 'const'})),
                ('FLAG', 'bool', frozenset({'extern', 'static', 'const'})),
            ],
        )
        self.ae(d.variable('FLAG').declaration, 'extern static const bool FLAG;')
        # # not at the start of a line is not a directive
        self.ae([f.name for f in parse_slang_declarations('float a = 1; # float2 f(float2 p) { return p; }').functions], ['f'])

    def test_cell_contrast_variants(self):
        self.assertFalse(text_contrast_is_identity('legacy'))
        self.assertTrue(text_contrast_is_identity('1'))
        self.assertTrue(text_contrast_is_identity('1.0 0'))
        self.assertFalse(text_contrast_is_identity('1.7 30'))
        self.assertFalse(text_contrast_is_identity('2 0'))
        self.ae(text_contrast_is_identity('platform'), sys.platform != 'darwin')
        variants = cell_variations()
        self.ae(len(variants), 27)
        self.ae(sum(v['TEXT_NEW_GAMMA'] == 'false' for v in variants), 9)
        self.ae(sum(v['TEXT_CONTRAST_IDENTITY'] == 'true' for v in variants), 9)
        for v in variants:
            if v['TEXT_NEW_GAMMA'] == 'false':
                self.ae(v['TEXT_CONTRAST_IDENTITY'], 'false')
        default = cell_variant()
        names = [variant_name(dict(v), default) for v in variants]
        self.ae(len(names), len(set(names)))
        self.assertIn('', names)

    def test_apply_pipeline_specializations(self):
        src = b"""static const float4 TINT = float4(0, 0.8,
    0.6, 1);  // keep me
// static const float SCAN = 0.5;
static const float SCAN = 0.5; static const float  WARP=1;
extern static const bool FLAG = false;
float f() { static const float SCAN = 2; return SCAN; }
"""
        self.ae(apply_pipeline_specializations(src, {}), src)
        merged_vars = {'TINT': ('float3', '0.1'), 'SCAN': ('float', '1'), 'WARP': ('float', '2'), 'FLAG': ('bool', 'true')}
        self.ae(
            apply_pipeline_specializations(src, merged_vars).decode(),
            """static const float3 TINT = 0.1;  // keep me
// static const float SCAN = 0.5;
static const float SCAN = 1; static const float WARP = 2;
extern static const bool FLAG = false;
float f() { static const float SCAN = 2; return SCAN; }
""",
        )

    def test_slangc_server(self):
        skip_if_no_slangc(self)
        exe = kitty_slangc_exe()
        src = b"""
#language slang 2026
[shader("vertex")]
float4 main(uint vertex_id : SV_VertexID) : SV_Position { return float4(vertex_id, 1, 0, 1); }
"""
        glsl = '-lang slang -entry main -stage vertex -target glsl -o out.glsl -- -'.split()
        pool = slangc.Pool()
        with pool.keep_alive(), tempfile.TemporaryDirectory() as tdir:
            # The output is the same as from running the compiler once, relative paths use cwd
            cp = pool.run(glsl, input=src, cwd=tdir)
            self.ae(cp.returncode, 0, cp.stderr.decode())
            with open(os.path.join(tdir, 'out.glsl'), 'rb') as f:
                server_output = f.read()
            subprocess.run([exe] + glsl, input=src, cwd=tdir, check=True)
            with open(os.path.join(tdir, 'out.glsl'), 'rb') as f:
                self.ae(server_output, f.read())
            # The input of each request is used, even when reusing a server
            self.ae(len(pool.idle), 1)
            for name in ('first', 'second'):
                cp = pool.run(['-lang', 'slang', '-E', '--', '-'], input=f'float {name}_fn() {{ return 1; }}'.encode())
                self.ae(cp.returncode, 0, cp.stderr.decode())
                self.assertIn(f'{name}_fn', cp.stdout.decode())
            cp = pool.run(['-lang', 'slang', '-E', '--', '-'])
            self.ae((cp.returncode, cp.stdout.strip()), (0, b''))
            # Errors are reported as slangc does
            cp = pool.run(glsl, input=b'garbage(', cwd=tdir)
            self.ae(cp.returncode, 255)
            self.assertIn('error', cp.stderr.decode())
            self.ae(cp.args, [exe] + glsl)
            # Requests run concurrently on several servers
            results = dict(pool.run_many([slangc.Request(['-lang', 'slang', '-E', '--', '-'], input=f'float f{i}();'.encode()) for i in range(3)], 2))
            self.ae(sorted(results), [0, 1, 2])
            for i, cp in results.items():
                self.assertIn(f'f{i}', cp.stdout.decode())
            self.ae(len(pool.idle), 2)
            # Stopping early, with other servers completing at the same time, does not hang
            gen = pool.run_many([slangc.Request(['-lang', 'slang', '-E', '--', '-'])] * 4, 3)
            next(gen)
            gen.close()
            self.ae(len(pool.idle), 3)
            # Crashes are reported and the crashed server is not reused
            s = pool.checkout()
            cp = s.crash()
            self.assertTrue(s.dead)
            self.ae(cp.returncode, -signal.SIGKILL)
            self.assertIn('SIGKILL', cp.stderr.decode())
            pool.checkin(s)
            self.ae(len(pool.idle), 2)
            self.ae(pool.run(['-lang', 'slang', '-E', '--', '-'], input=src).returncode, 0)
        # Servers are closed outside keep_alive()
        self.assertFalse(pool.idle)
        # version() gets the build tag without starting a compiler server
        vpool = slangc.Pool()
        with vpool.keep_alive():
            ver = vpool.version()
            self.assertTrue(ver)
            self.assertFalse(vpool.idle)
            s = vpool.checkout()
            self.ae(ver, s.version)
            vpool.checkin(s)
        # Missing or broken compilers are reported
        self.assertRaises(slangc.SlangcNotAvailable, slangc.Pool('/does/not/exist').run, glsl)
        self.assertRaises(slangc.SlangcNotAvailable, slangc.Pool('/does/not/exist').version)
        if false := shutil.which('false'):
            self.assertRaises(slangc.SlangcNotAvailable, slangc.Pool(false).run, glsl)
            self.assertRaises(slangc.SlangcNotAvailable, slangc.Pool(false).version)

    def test_shader_query(self):
        skip_if_no_slangc(self)

        def q(src: str) -> SlangShaderQuery:
            return SlangShaderQuery(src.encode(), 'test')

        def has_pm(src: str) -> bool:
            return defines_pointer_map(q(src))

        with slangc.keep_alive():  # use a single compiler server
            self.check_shader_query(has_pm)

    def check_shader_query(self, has_pm: Callable[[str], bool]) -> None:

        self.assertTrue(has_pm(custom_shader('crt')[2].decode()))
        self.assertFalse(has_pm(custom_shader('sample')[2].decode()))
        self.assertTrue(has_pm('public float2\npointer_map(float2 pos, KittyCustomShaderData d) { return pos; }'))
        self.assertTrue(has_pm('public vector<float, 2> pointer_map(float2 pos, KittyCustomShaderData d) { return pos; }'))
        # Comments, disabled code and strings do not count
        self.assertFalse(has_pm('// public float2 pointer_map(float2 pos, KittyCustomShaderData d) { return pos; }'))
        self.assertFalse(has_pm('#if 0\npublic float2 pointer_map(float2 pos, KittyCustomShaderData d) { return pos; }\n#endif'))
        self.assertFalse(has_pm('float2 f(float2 pos) { return pointer_map(pos); }'))
        # The preprocessor is applied
        self.assertTrue(has_pm('#define PM pointer_map\npublic float2 PM(float2 pos, KittyCustomShaderData d) { return pos; }'))
        # Mistakes are reported rather than ignored
        self.assertRaises(ValueError, has_pm, 'float2 pointer_map(float2 pos, KittyCustomShaderData d) { return pos; }')
        self.assertRaises(ValueError, has_pm, 'public float3 pointer_map(float2 pos, KittyCustomShaderData d) { return float3(pos, 0); }')
        # The preprocessor is run only when the answer could depend on it
        tracker: set[tuple[str, ...]] = set()
        self.assertIsNone(SlangShaderQuery(b'float4 f() { return float4(0); }', '', (), tracker).function('pointer_map'))
        self.assertFalse(tracker)

    def test_sample_pointer_map(self):
        import struct

        from kitty.fast_data_types import POINTER_MAP_SIZE, sample_pointer_map

        def grid(f) -> bytes:
            last = POINTER_MAP_SIZE - 1
            vals = []
            for y in range(POINTER_MAP_SIZE):
                for x in range(POINTER_MAP_SIZE):
                    vals.extend(f(x / last, y / last))
            return struct.pack(f'{len(vals)}f', *vals)

        def ae(a, b):
            for x, y in zip(a, b):
                self.assertAlmostEqual(x, y, places=5)

        identity = grid(lambda u, v: (u, v))
        for pos in ((0, 0), (1, 1), (0.5, 0.25), (0.123, 0.987), (1, 0)):
            ae(sample_pointer_map(identity, *pos), pos)
        # Positions outside the viewport are clamped to its edges
        ae(sample_pointer_map(identity, -0.5, 1.5), (0, 1))
        # Linear maps are reproduced exactly between grid points
        shrink = grid(lambda u, v: (0.1 + 0.8 * u, 1 - v))
        for u, v in ((0, 0), (0.3, 0.6), (1, 1)):
            ae(sample_pointer_map(shrink, u, v), (0.1 + 0.8 * u, 1 - v))
        self.assertRaises(ValueError, sample_pointer_map, b'', 0, 0)

    def test_parse_pipeline_definition_vars(self):
        p = parse_pipeline_definition(
            """
        var uint algo = 1
        var float intensity = 0.5
        startgroup
            shaders sample
        endgroup
        startgroup
            var uint algo = 2
            shaders sample
        endgroup
        """.splitlines(),
            'test',
        )
        self.assertEqual(p['vars'], {'algo': ('uint', '1'), 'intensity': ('float', '0.5')})
        self.assertEqual(p['groups'][0]['vars'], {})
        self.assertEqual(p['groups'][1]['vars'], {'algo': ('uint', '2')})
        # Groups still carry shaders correctly
        self.assertEqual(p['groups'][0]['shaders'], ('sample',))
        self.assertEqual(p['groups'][1]['shaders'], ('sample',))

    def test_build_custom_shader_pipeline(self):
        skip_if_no_slangc(self)

        with tempfile.TemporaryDirectory() as cache_dir:
            # Clear the lru_cache so the temp cache_dir is actually used
            clear_caches()
            p = parse_pipeline_definition(
                """
            startgroup
                shaders sample sample
            endgroup
            """.splitlines(),
                'test',
            )
            target = driver_shader_target()
            # Two-stage targets (GLSL) compile the vertex shader once and reuse it across pipelines
            glsl_target = ShaderTarget.parse('glsl-140') if target.is_single_module else target
            try:
                vert_src, frag_src, metadata = build_custom_shader_pipeline(p, target, cache_dir=cache_dir)
                invocation_tracker = set()
                build_custom_shader_pipeline(p, target, cache_dir=cache_dir, invocation_tracker=invocation_tracker)
                glsl_vert_src, glsl_frag_src, glsl_metadata = (
                    (vert_src, frag_src, metadata) if glsl_target is target else build_custom_shader_pipeline(p, glsl_target, cache_dir=cache_dir)
                )
                p2 = parse_pipeline_definition(['startgroup', 'shaders negative', 'endgroup'], 'test')
                p2_invocations: set[tuple[str, ...]] = set()
                p2_vert_src, p2_frag_src, p2_metadata = build_custom_shader_pipeline(p2, glsl_target, cache_dir=cache_dir, invocation_tracker=p2_invocations)
            finally:
                clear_caches()

        self.assertIsInstance(vert_src, str)
        self.assertIsInstance(frag_src, str)
        self.assertTrue(len(vert_src) > 0, 'vertex GLSL is empty')
        self.assertTrue(len(frag_src) > 0, 'fragment GLSL is empty')
        self.assertIsInstance(metadata, dict)
        self.assertFalse(metadata['has_pointer_map'])
        self.assertFalse(invocation_tracker)
        self.ae(p2_vert_src, glsl_vert_src)
        self.assertTrue(p2_frag_src)
        self.ae(p2_metadata['blocks'], glsl_metadata['blocks'])
        self.assertTrue(p2_invocations)
        self.assertFalse([cmd for cmd in p2_invocations if 'vmain_wrap' in cmd])

        with tempfile.TemporaryDirectory() as cache_dir:
            clear_caches()
            # pointer_map() of a group turned on and off by events applies only while it is active
            p = parse_pipeline_definition(
                [
                    'startgroup',
                    'shaders crt',
                    'endgroup',
                    'startgroup',
                    'shaders sample',
                    'endgroup',
                    'startgroup',
                    'animation_toggle user:t',
                    'shaders crt',
                    'endgroup',
                ],
                'test',
            )
            try:
                _, pm_frag_src, pm_metadata = build_custom_shader_pipeline(p, driver_shader_target(), cache_dir=cache_dir)
            finally:
                clear_caches()
        self.assertTrue(pm_metadata['has_pointer_map'])
        self.ae(pm_metadata['pointer_map_groups'], [0, 2])
        self.assertIn('active_groups', pm_frag_src)

        if not shutil.which('glslangValidator'):
            return

        for src, stage, ext in ((glsl_vert_src, 'vert', '.vert.glsl'), (glsl_frag_src, 'frag', '.frag.glsl')):
            with tempfile.NamedTemporaryFile(suffix=ext, mode='w', delete=False) as tf:
                tf.write(src)
                tf_path = tf.name
            try:
                cp = subprocess.run(
                    ['glslangValidator', '-S', stage, tf_path],
                    capture_output=True,
                )
                self.assertEqual(
                    cp.returncode,
                    0,
                    f'glslangValidator failed for {stage} shader:\n{cp.stdout.decode()}\n{cp.stderr.decode()}',
                )
            finally:
                os.unlink(tf_path)

    def test_custom_shader_pipeline_stays_cached_after_rebuild(self):
        skip_if_no_slangc(self)
        src = custom_shader('negative')[2]
        # one two-stage and one single-module target
        for t in map(ShaderTarget.parse, ('glsl-140', 'spirv-16')):
            with self.subTest(target=t.id), tempfile.TemporaryDirectory() as cache_dir, tempfile.TemporaryDirectory() as pipeline_dir:
                shader = os.path.join(pipeline_dir, 'neg.slang')

                def build(code: bytes) -> set[tuple[str, ...]]:
                    with open(shader, 'wb') as f:
                        f.write(code)
                    clear_caches()
                    p = parse_pipeline_definition(['startgroup', 'shaders neg.slang', 'endgroup'], 'test', pipeline_dir)
                    invocations: set[tuple[str, ...]] = set()
                    try:
                        build_custom_shader_pipeline(p, t, cache_dir=cache_dir, invocation_tracker=invocations)
                    finally:
                        clear_caches()
                    return invocations

                build(src)
                # an edit that leaves the program metadata as it was
                self.assertTrue(build(src + b'\n// edited\n'))
                self.assertFalse(build(src + b'\n// edited\n'))

    def _content_hash(self) -> str:
        h = hashlib.md5(usedforsecurity=False)
        pkg = ir.files('kitty.shaders.custom')
        for entry in sorted(pkg.iterdir(), key=lambda x: x.name):
            if entry.name.endswith(('.slang', '.pipeline')):
                h.update(entry.name.encode())
                h.update(entry.read_bytes())
        h.update(slangc_version().encode())
        return h.hexdigest()

    def test_all_custom_shaders_compile(self) -> None:
        if sys.platform == 'linux' and 'arm64' in os.environ.get('BYPY_ARCH', ''):
            # The Linux ARM build runs under emulation where slangc is
            # extremely slow and the generated code is architecture
            # independent, so it is already tested by the other builds
            self.skipTest('Running under emulation')
        if __file__ and os.path.isdir((local := os.path.join(os.path.dirname(os.path.dirname(os.path.abspath(__file__))), '.cache'))):
            cache_base = local
        else:
            cache_base = tempfile.gettempdir()
        cache_base = os.path.join(cache_base, 'kitty-test-cache')
        os.makedirs(cache_base, exist_ok=True)

        _CACHE_FILE = os.path.join(cache_base, 'custom-shaders-test.json')
        skip_if_no_slangc(self)

        current_hash = self._content_hash()

        try:
            with open(_CACHE_FILE) as f:
                if json.load(f).get('hash') == current_hash:
                    return
        except (OSError, json.JSONDecodeError, KeyError):
            pass

        pkg = ir.files('kitty.shaders.custom')
        shader_names = sorted(
            entry.name[: -len('.slang')]
            for entry in pkg.iterdir()
            if entry.name.endswith('.slang') and entry.name[: -len('.slang')] not in _SUPPORT_SHADER_NAMES
        )

        # Compile for the targets of the GPU drivers that matter on this
        # platform: Metal on macOS and OpenGL and Vulkan elsewhere. The
        # built-in shaders are compiled for the targets of all built drivers,
        # so use those to get the correct versions.
        families = ('msl',) if is_macos else ('glsl', 'spirv')
        targets = sorted(
            (
                ShaderTarget.parse(x)
                for x in os.listdir(shaders_dir)
                if x.partition('-')[0] in families and os.path.isfile(os.path.join(shaders_dir, x, 'cell.json'))
            ),
            key=lambda t: t.id,
        )
        if not targets:
            self.fail(f'The built-in shaders have not been compiled for any of the shader targets: {families} in {shaders_dir}')
        failures: list[str] = []

        def check(name: str, target: ShaderTarget, vert_src: str | bytes, frag_src: str | bytes, tdir: str) -> None:
            if not vert_src:
                failures.append(f'{name}: empty vertex shader for {target.id}')
            if not frag_src:
                failures.append(f'{name}: empty fragment shader for {target.id}')
            if target.is_spirv and isinstance(vert_src, bytes) and shutil.which('spirv-val'):
                path = os.path.join(tdir, 'check.spv')
                with open(path, 'wb') as f:
                    f.write(vert_src)
                cp = subprocess.run(spirv_validation_command(target, path), capture_output=True)
                if cp.returncode != 0:
                    failures.append(f'{name}: invalid SPIR-V: {cp.stderr.decode()}{cp.stdout.decode()}')
            if target.is_msl and isinstance(vert_src, str):
                if METAL_FIXUP_MARKER not in vert_src:
                    failures.append(f'{name}: the MSL code was not fixed up')
                if metal_compiler_available():
                    path = os.path.join(tdir, 'check.metal')
                    with open(path, 'w') as f:
                        f.write(vert_src)
                    cp = subprocess.run(msl_validation_command(target, path), capture_output=True)
                    if cp.returncode != 0:
                        failures.append(f'{name}: invalid MSL: {cp.stderr.decode()}{cp.stdout.decode()}')

        # Builtin pipelines can override constants with var and chain
        # shaders, so compile them as well
        pipeline_names = sorted(entry.name[: -len('.pipeline')] for entry in pkg.iterdir() if entry.name.endswith('.pipeline'))
        jobs = [(name, False) for name in shader_names] + [(name, True) for name in pipeline_names]

        def compile_job(name: str, is_pipeline: bool, cache_dir: str) -> None:
            label = f'{name}.pipeline' if is_pipeline else name
            try:
                if is_pipeline:
                    pipeline = parse_pipeline_definition(get_custom_pipeline_src(name).decode().splitlines(), name)
                else:
                    pipeline = parse_pipeline_definition(['startgroup', f'shaders {name}', 'endgroup'], name)
            except Exception as e:
                failures.append(f'{label}: {e}')
                return
            # The slang modules are target independent, so sharing the cache
            # dir between targets means they are only built once
            for target in targets:
                try:
                    vert_src, frag_src, _ = build_custom_shader_pipeline(pipeline, target, cache_dir=cache_dir)
                except Exception as e:
                    failures.append(f'{label} for {target.id}: {e}')
                    continue
                check(label, target, vert_src, frag_src, cache_dir)

        # Each job uses its own cache dir, as building is serialized per cache
        # dir. Compilation happens in kitty-slangc servers so threads are fine.
        # The first job is run alone and its cache dir used to seed the others,
        # so that the shared types module is built only once. This matters
        # when running under emulation, where slangc is very slow.
        clear_caches()
        try:
            # Reuse compiler servers across jobs
            with slangc.keep_alive(), tempfile.TemporaryDirectory() as tdir:
                seed = os.path.join(tdir, 'seed')
                compile_job(*jobs[0], seed)

                def run_job(i: int) -> None:
                    cache_dir = os.path.join(tdir, str(i))
                    shutil.copytree(seed, cache_dir)
                    compile_job(*jobs[i], cache_dir)

                # On CI, the machines are small and other tests run in
                # parallel, so limit concurrency to avoid exhausting memory,
                # which on macOS causes the kernel to SIGKILL processes
                # spawned by other tests.
                max_workers = os.cpu_count() or 1
                if self.is_ci:
                    max_workers = max(1, max_workers // 2)
                with ThreadPoolExecutor(max_workers=max_workers) as executor:
                    for future in [executor.submit(run_job, i) for i in range(1, len(jobs))]:
                        future.result()
        finally:
            clear_caches()

        if failures:
            self.fail('Custom shader compilation failures:\n' + '\n'.join(failures))

        with open(_CACHE_FILE, 'w') as f:
            json.dump({'hash': current_hash}, f)

    def test_builtin_pipelines_bundled(self) -> None:
        # Packaging code filters files by extension, ensure builtin pipelines
        # and the shaders they reference survive in all build types
        pkg = ir.files('kitty.shaders.custom')
        available = {entry.name for entry in pkg.iterdir()}
        pipelines = sorted(x[: -len('.pipeline')] for x in available if x.endswith('.pipeline'))
        self.assertIn('cursor-trail-default', pipelines)
        for name in pipelines:
            p = parse_pipeline_definition(get_custom_pipeline_src(name).decode().splitlines(), name)
            for group in p['groups']:
                for shader in group['shaders']:
                    self.assertIn(f'{shader}.slang', available, f'Shader {shader} used by pipeline {name} is missing')

    def test_pipeline_absolute_path(self) -> None:
        pipeline_content = 'startgroup\n    shaders myshader\nendgroup\n'
        slang_content = b'// shader in pipeline dir\n'

        with tempfile.TemporaryDirectory() as tmpdir:
            pipeline_path = os.path.join(tmpdir, 'my.pipeline')
            with open(pipeline_path, 'w') as f:
                f.write(pipeline_content)
            with open(os.path.join(tmpdir, 'myshader.slang'), 'wb') as f:
                f.write(slang_content)

            clear_caches()
            try:
                # Absolute path with .pipeline extension - used as-is
                lines, pipeline_dir = pipeline_definition(pipeline_path)
                self.assertEqual(pipeline_dir, tmpdir)
                self.assertIn('startgroup', lines)

                # Absolute path without .pipeline extension - .pipeline is auto-appended
                clear_caches()
                lines2, pipeline_dir2 = pipeline_definition(pipeline_path[: -len('.pipeline')])
                self.assertEqual(pipeline_dir2, tmpdir)
                self.assertEqual(lines, lines2)

                # Shader lookup finds the file in the pipeline directory first
                found_path, import_dir, src, _ = custom_shader('myshader', tmpdir)
                self.assertEqual(src, slang_content)
                self.assertEqual(import_dir, tmpdir)
            finally:
                clear_caches()

    def test_custom_shader_discovery(self) -> None:
        with tempfile.TemporaryDirectory() as tmpdir:
            pdir = os.path.join(tmpdir, 'pipelines')
            os.mkdir(pdir)

            def w(path: str, data: str) -> str:
                path = os.path.join(tmpdir, path)
                with open(path, 'w') as f:
                    f.write(data)
                return path

            effect = w('effect.slang', '// effect shader\n')
            w('effect.pipeline', 'startgroup\n    shaders effect\nendgroup\n')
            notch = w('notch.slang', '// notch shader\n')
            w('pipelines/other.slang', '// other\n')
            orig_home = os.environ.get('HOME')
            os.environ['HOME'] = tmpdir
            clear_caches()
            try:
                # absolute paths with the extension are not extended again
                self.assertEqual(custom_shader(effect)[0], effect)
                self.assertEqual(custom_shader(effect[: -len('.slang')])[0], effect)
                # ~ is expanded both at top level and inside a pipeline, even
                # when the pipeline is in the same directory as the shader
                self.assertEqual(custom_shader('~/effect.slang')[0], effect)
                self.assertEqual(custom_shader('~/notch', tmpdir)[0], notch)
                self.assertEqual(custom_shader('~/notch', pdir)[0], notch)
                self.assertEqual(custom_shader('other', pdir)[0], os.path.join(pdir, 'other.slang'))
                lines, pipeline_dir = pipeline_definition('~/effect')
                self.assertEqual(pipeline_dir, tmpdir)
                self.assertIn('    shaders effect', lines)
                # names ending with .slang never load pipelines
                with self.assertRaises(FileNotFoundError):
                    pipeline_definition('~/effect.slang')
                # builtins work with or without the extension
                self.assertEqual(custom_shader('crt.slang')[2], custom_shader('crt')[2])
                with self.assertRaises(FileNotFoundError) as cm:
                    custom_shader('~/does-not-exist')
                self.assertIn(os.path.join(tmpdir, 'does-not-exist.slang'), str(cm.exception))
            finally:
                if orig_home is None:
                    os.environ.pop('HOME', None)
                else:
                    os.environ['HOME'] = orig_home
                clear_caches()
