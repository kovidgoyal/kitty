#!/usr/bin/env python
# License: GPLv3 Copyright: 2026, Kovid Goyal <kovid at kovidgoyal.net>

import glob
import hashlib
import json
import os
import re
import runpy
import shlex
import shutil
import subprocess
import sys
import tempfile
import time
import types
from collections import OrderedDict
from contextlib import suppress
from enum import StrEnum, auto
from functools import lru_cache, partial
from itertools import chain, product
from types import MappingProxyType
from typing import Any, Callable, Iterable, Iterator, Literal, NamedTuple, Sequence, TypedDict, TypeGuard

from kitty.constants import config_dir, kitty_slangc_exe, read_kitty_resource, shaders_dir
from kitty.fast_data_types import (
    ANIMATION_SAMPLE_WAIT,
    BGIMAGE_PROGRAM,
    BLINK,
    BLIT_PROGRAM,
    BORDERS_PROGRAM,
    CELL_BG_PROGRAM,
    CELL_FG_PROGRAM,
    CELL_PROGRAM,
    COLOR_IS_INDEX,
    COLOR_IS_RGB,
    COLOR_IS_SPECIAL,
    COLOR_NOT_SET,
    CUSTOM_END_PROGRAM,
    DECORATION,
    DECORATION_MASK,
    DIM,
    FRAME_PROGRAM,
    GRAPHICS_ALPHA_MASK_PROGRAM,
    GRAPHICS_INDEXED_PROGRAM,
    GRAPHICS_INDEXED_UNSCALED_PROGRAM,
    GRAPHICS_PREMULT_PROGRAM,
    GRAPHICS_PROGRAM,
    MARK,
    MARK_MASK,
    MAX_CUSTOM_SHADER_GROUPS,
    MAX_SHADER_ANIM_USER_EVENT_NAME_LEN,
    MAX_SHADER_ANIM_USER_EVENTS,
    NUM_INDEXED_IMAGE_SPECIAL_COLORS,
    PADDING_PROGRAM,
    POINTER_MAP_SIZE,
    REVERSE,
    ROUNDED_RECT_PROGRAM,
    SCREENSHOT_PROGRAM,
    STRIKETHROUGH,
    TINT_PROGRAM,
    TRAIL_PROGRAM,
    compile_program,
    get_options,
    gpu_shader_target,
)
from kitty.options.types import Options, defaults
from kitty.options.utils import USER_ANIMATION_EVENT_PREFIX, EasingFunction, is_valid_user_animation_event_name
from kitty.shaders import slangc
from kitty.types import run_once
from kitty.utils import expandvars, lock_with_file, log_error


@lru_cache(maxsize=64)
def get_shader_src(name: str) -> str:
    return read_kitty_resource(f'{name}.slang', 'kitty.shaders').decode()


@lru_cache(maxsize=64)
def get_custom_shader_src(name: str) -> bytes:
    return read_kitty_resource(f'{name}.slang', 'kitty.shaders.custom')


@lru_cache(maxsize=32)
def get_custom_pipeline_src(name: str) -> bytes:
    return read_kitty_resource(f'{name}.pipeline', 'kitty.shaders.custom')


@run_once
def slangc_version() -> str:
    return slangc.version()


def is_dir_ok(path: str, checks: dict[str, str]) -> bool:
    for fname, expected in checks.items():
        try:
            with open(os.path.join(path, fname)) as f:
                if f.read().strip() != expected:
                    return False
        except OSError:
            return False
    return True


def ensure_cache_dir(path: str) -> None:
    "Ensure the cache dir is for the current slangc version and slang.py version"
    os.makedirs(path, exist_ok=True)
    # slang IR is version dependent and the compiler often crashes when loading .slang-module from another version
    checks = {'slangc.version': slangc_version(), 'slangpy.version': get_hash_for_self()}
    if not is_dir_ok(path, checks):
        shutil.rmtree(path)
        os.makedirs(path)
        for fname, expected in checks.items():
            with open(os.path.join(path, fname), 'w') as f:
                f.write(expected)


class Stage(StrEnum):
    vertex = 'vertex'
    fragment = 'fragment'


class EntryPoint(NamedTuple):
    stage: Stage
    name: str

    def asdict(self) -> dict[str, str]:
        return {'stage': str(self.stage), 'name': self.name}

    @classmethod
    def fromdict(self, s: dict[str, str]) -> 'EntryPoint':
        return EntryPoint(Stage(s['stage']), s['name'])


class Specialization(NamedTuple):
    name: str
    variables: MappingProxyType[str, str]

    @property
    def filename_insert(self) -> str:
        return f'.{self.name}' if self.name else '.default-specialization'


def text_contrast_is_identity(strategy: str) -> bool:
    # Same numbers as text_composition_strategy() in kitty/options/to-c.h.
    # set_cell_uniforms() turns gamma 1 and contrast 0 into pow(alpha, 1) * 1.
    if strategy == 'legacy':
        return False
    if strategy == 'platform':
        return sys.platform != 'darwin'
    parts = strategy.split()
    if not parts or len(parts) > 2:
        return False
    try:
        gamma = float(parts[0])
        contrast = float(parts[1]) if len(parts) == 2 else 0.0
    except ValueError:
        return False
    gamma = max(gamma, 0.01)
    contrast = min(max(contrast, 0.0), 100.0)
    return gamma == 1.0 and contrast == 0.0


def cell_variant(opts: Options = defaults, program: int = CELL_PROGRAM) -> dict[str, str]:
    text_fg_override_threshold: float = opts.text_fg_override_threshold[0]
    algo = '0'
    match opts.text_fg_override_threshold[1]:
        case '%':
            text_fg_override_threshold = max(0, min(text_fg_override_threshold, 100.0)) * 0.01
            algo = '1'
        case 'ratio':
            text_fg_override_threshold = max(0, min(text_fg_override_threshold, 21.0))
            algo = '2'
    if not text_fg_override_threshold:
        algo = '0'
    render_mode = (CELL_PROGRAM, CELL_BG_PROGRAM, CELL_FG_PROGRAM).index(program)
    return {
        'FG_OVERRIDE_ALGO': algo,
        'TEXT_NEW_GAMMA': 'false' if opts.text_composition_strategy == 'legacy' else 'true',
        'TEXT_CONTRAST_IDENTITY': 'true' if text_contrast_is_identity(opts.text_composition_strategy) else 'false',
        'RENDER_MODE': str(render_mode),
    }


@lru_cache(maxsize=2)
def cell_variations() -> tuple[MappingProxyType[str, str], ...]:
    variations = {'FG_OVERRIDE_ALGO': ('0', '1', '2'), 'RENDER_MODE': ('0', '1', '2')}
    bool_variations = 'false', 'true'
    # TEXT_CONTRAST_IDENTITY is only read when TEXT_NEW_GAMMA is true.
    base_keys = [k for k in cell_variant() if k != 'TEXT_CONTRAST_IDENTITY']
    variants_dict = {k: variations.get(k, bool_variations) for k in base_keys}
    ans: list[MappingProxyType[str, str]] = []
    for comb in product(*variants_dict.values()):
        variant = dict(zip(variants_dict.keys(), comb))
        if variant['TEXT_NEW_GAMMA'] == 'true':
            for identity in bool_variations:
                ans.append(MappingProxyType({**variant, 'TEXT_CONTRAST_IDENTITY': identity}))
        else:
            ans.append(MappingProxyType({**variant, 'TEXT_CONTRAST_IDENTITY': 'false'}))
    return tuple(ans)


def variant_name(variant: dict[str, str], default: dict[str, str]) -> str:
    if variant == default:
        return ''
    data = ' '.join(f'{k}={variant[k]}' for k in sorted(default)).encode()
    key = hashlib.md5(data, usedforsecurity=False)
    return key.hexdigest()[:5]


class ShaderTarget(NamedTuple):
    # The shader target consumed by a GPU driver, identified by strings of the
    # form family-version, for example glsl-140, spirv-16 (SPIR-V 1.6) or
    # msl-31 (Metal Shading Language 3.1). Built-in shaders are compiled for
    # the targets of the drivers being built, at build time, and custom
    # shaders for the target of the loaded driver, at runtime. GLSL targets
    # produce one text file per stage, SPIR-V and MSL targets a single module,
    # binary for SPIR-V and source code for MSL, containing all the entry
    # points of the program.
    family: str
    version: int

    @property
    def id(self) -> str:
        return f'{self.family}-{self.version}'

    @classmethod
    def parse(cls, spec: str) -> 'ShaderTarget':
        family, sep, version = spec.partition('-')
        if not sep or not version.isdigit():
            raise ValueError(f'Invalid shader target: {spec!r}')
        if family not in ('glsl', 'spirv', 'msl'):
            raise ValueError(f'Unsupported shader target: {spec!r}')
        return cls(family, int(version))

    @property
    def is_spirv(self) -> bool:
        return self.family == 'spirv'

    @property
    def is_msl(self) -> bool:
        return self.family == 'msl'

    @property
    def is_single_module(self) -> bool:
        # Whether a program is compiled to a single module containing the entry points of all its stages
        return self.family in ('spirv', 'msl')

    @property
    def module_extension(self) -> str:
        # The file extension of single modules, see is_single_module
        return '.spv' if self.is_spirv else '.metal'

    @property
    def slangc_args(self) -> list[str]:
        major, minor = divmod(self.version, 10)
        if self.is_spirv:
            # The GLSL 450 profile provides the shader capabilities, such as
            # texture gathering, without it slangc warns that it implicitly
            # upgrades the profile
            return ['-target', 'spirv', '-profile', 'glsl_450', '-capability', f'spirv_{major}_{minor}', '-fvk-use-entrypoint-name']
        if self.is_msl:
            return ['-target', 'metal', '-capability', f'METAL_{major}_{minor}', '-line-directive-mode', 'none']
        # slangc fails with glsl_140 https://github.com/shader-slang/slang/issues/11898
        return ['-target', 'glsl', '-profile', f'glsl_{max(150, self.version)}']


def current_shader_target() -> ShaderTarget:
    spec = gpu_shader_target()
    if not spec:
        raise RuntimeError('No GPU driver has been loaded, cannot determine the shader target')
    return ShaderTarget.parse(spec)


def builtin_program(target: ShaderTarget, name: str, variant_name: str = '') -> tuple[str | bytes, str | bytes, dict[str, Any]]:
    # Returns the vertex and fragment shaders and the metadata for a built-in program
    if variant_name:
        variant_name = '.' + variant_name
    base = os.path.join(shaders_dir, target.id, f'{name}{variant_name}')
    with open(f'{base}.json') as f:
        metadata = json.load(f)
    if target.is_spirv:
        # A single module contains the entry points for all stages
        with open(f'{base}.spv', 'rb') as b:
            spirv = b.read()
        return spirv, spirv, metadata
    if target.is_msl:
        with open(f'{base}.metal') as f:
            msl = f.read()
        return msl, msl, metadata
    with open(f'{base}.vert.glsl') as f:
        vert = f.read()
    with open(f'{base}.frag.glsl') as f:
        frag = f.read()
    return vert, frag, metadata


class LoadShaderPrograms:
    text_fg_override_threshold: tuple[float, Literal['%', 'ratio']] = 0, '%'
    text_old_gamma: bool = False
    text_contrast_identity: bool = text_contrast_is_identity('platform')
    custom_shaders: tuple[str, ...] = ()
    force_recompile_of_custom_shaders: bool = False

    opts: Options | None = None

    def __init__(self) -> None:
        # Per-instance because it is mutable: the sources most recently compiled
        # into each program, used to skip redundant recompiles.
        self.last_built_custom_shaders: dict[int, tuple[str | bytes, str | bytes, dict[str, Any]]] = {}
        # Errors from the most recent attempt to build the shaders named by the
        # custom_shaders option. A failure here disables the shader silently as
        # far as rendering is concerned, so the Boss displays these to the user.
        self.custom_shader_errors: list[str] = []

    def get_options(self) -> Options:
        try:
            return self.opts or get_options()
        except RuntimeError:
            return defaults

    @property
    def needs_recompile(self) -> bool:
        opts = self.get_options()
        return (
            bool(opts.text_fg_override_threshold[0]) != bool(self.text_fg_override_threshold[0])
            or opts.text_fg_override_threshold[1] != self.text_fg_override_threshold[1]
            or (opts.text_composition_strategy == 'legacy') != self.text_old_gamma
            or text_contrast_is_identity(opts.text_composition_strategy) != self.text_contrast_identity
        )

    def recompile_if_needed(self) -> None:
        if self.needs_recompile:
            self(allow_recompile=True)
        else:
            opts = self.get_options()
            if tuple(opts.custom_shaders) != self.custom_shaders or self.force_recompile_of_custom_shaders:
                self.compile_custom_shaders(allow_recompile=True)

    def __call__(self, allow_recompile: bool = False) -> None:
        default_cell_variant = cell_variant()
        opts = self.get_options()
        self.text_old_gamma = opts.text_composition_strategy == 'legacy'
        self.text_contrast_identity = text_contrast_is_identity(opts.text_composition_strategy)
        self.text_fg_override_threshold = opts.text_fg_override_threshold
        target = current_shader_target()

        def cell(prog: int) -> None:
            v = cell_variant(opts, program=prog)
            vert, frag, metadata = builtin_program(target, 'cell', variant_name(v, default_cell_variant))
            compile_program(prog, (vert,), (frag,), metadata, allow_recompile)

        cell(CELL_PROGRAM), cell(CELL_BG_PROGRAM), cell(CELL_FG_PROGRAM)
        for prog, vname in {
            GRAPHICS_PROGRAM: '',
            GRAPHICS_ALPHA_MASK_PROGRAM: 'alpha_mask',
            GRAPHICS_PREMULT_PROGRAM: 'premult',
        }.items():
            vert, frag, metadata = builtin_program(target, 'graphics', vname)
            compile_program(prog, (vert,), (frag,), metadata, allow_recompile)
        for prog, vname in {GRAPHICS_INDEXED_PROGRAM: '', GRAPHICS_INDEXED_UNSCALED_PROGRAM: 'unscaled'}.items():
            vert, frag, metadata = builtin_program(target, 'indexed_graphics', vname)
            compile_program(prog, (vert,), (frag,), metadata, allow_recompile)
        for name, prog in {
            'bgimage': BGIMAGE_PROGRAM,
            'tint': TINT_PROGRAM,
            'trail': TRAIL_PROGRAM,
            'blit': BLIT_PROGRAM,
            'screenshot': SCREENSHOT_PROGRAM,
            'rounded_rect': ROUNDED_RECT_PROGRAM,
            'border': BORDERS_PROGRAM,
            'padding': PADDING_PROGRAM,
            'frame': FRAME_PROGRAM,
        }.items():
            vert, frag, metadata = builtin_program(target, name)
            compile_program(prog, (vert,), (frag,), metadata, allow_recompile)
        compile_program(-1, (), (), {})  # initialize programs
        self.compile_custom_shaders(allow_recompile)

    def compile_custom_shaders(self, allow_recompile: bool = False) -> None:
        self.force_recompile_of_custom_shaders = False
        opts = self.get_options()
        self.custom_shaders = tuple(opts.custom_shaders)
        self.custom_shader_errors = []

        def err(msg: str) -> None:
            # Record as well as log: a failure here leaves the shader disabled
            # with no visible difference from not setting custom_shaders at all,
            # so the Boss shows these to the user.
            log_error(msg)
            self.custom_shader_errors.append(msg)

        pmap: dict[str, list[Pipeline]] = {}
        for k in self.custom_shaders:
            try:
                d = parse_pipeline(k)
            except FileNotFoundError as pe:
                try:
                    custom_shader(k)
                except CustomFileNotFound as e:
                    # Report the pipeline locations searched as well, not just the shader ones
                    tried = (pe.tried if isinstance(pe, CustomFileNotFound) else ()) + e.tried
                    err(f'Failed to find custom shader or pipeline {k} with error: {CustomFileNotFound(k, tried)}')
                    continue
                except Exception as e:
                    err(f'Failed to read custom shader pipeline definition from {k} with error: {e}')
                    continue
                try:
                    d = parse_pipeline_definition(['startgroup', f'    shaders {k}', 'endgroup'], k)
                except Exception as e:
                    err(f'Failed to build minimal shader pipeline for {k} with error: {e}')
                    continue
            except Exception as e:
                err(f'Failed to read custom shader pipeline definition from {k} with error: {e}')
                continue
            pmap.setdefault(d['slot'], []).append(d)

        def disable(prog: int) -> None:
            # Forget the cached sources as well, otherwise re-enabling the same
            # shader later is a no-op because the sources compare equal while the
            # program itself is empty.
            compile_program(prog, (), (), {}, allow_recompile)
            self.last_built_custom_shaders.pop(prog, None)

        def do(prog: int, slot: str) -> None:
            slot_pipelines = pmap.get(slot)
            if not slot_pipelines:
                disable(prog)
            else:
                try:
                    pipeline = merge_pipelines(slot_pipelines)
                    vert, frag, metadata = build_custom_shader_pipeline(pipeline, current_shader_target())
                    # print(vert, file=open('/tmp/sample.vert', 'w'))
                    # print(frag, file=open('/tmp/sample.frag', 'w'))
                except slangc.SlangcNotAvailable as e:
                    # Without the compiler no custom shader can be built at all
                    err(f'Failed to build custom shader for slot {slot}, install shader-slang to use custom shaders. {e}')
                    disable(prog)
                except Exception as e:
                    err(f'Failed to build custom shader for slot {slot} with error: {e}')
                    disable(prog)
                else:
                    try:
                        if self.last_built_custom_shaders.get(prog) != (vert, frag, metadata):
                            compile_program(prog, (vert,), (frag,), metadata, allow_recompile)
                            self.last_built_custom_shaders[prog] = vert, frag, metadata
                    except Exception as e:
                        err(f'Failed to load custom shader for slot {slot} with error: {e}')
                        disable(prog)

        do(CUSTOM_END_PROGRAM, 'end')
        compile_program(-2, (), (), {})  # initialize programs


load_shader_programs = LoadShaderPrograms()


# Querying shader source {{{
# A lexer and a parser for just the top level declarations of Slang source, so
# that questions such as "does this shader define a function" are not fooled by
# comments, strings, formatting or the contents of function bodies.


class TokenType(StrEnum):
    identifier = auto()
    number = auto()
    string = auto()
    punctuation = auto()
    directive = auto()
    comment = auto()


class Token(NamedTuple):
    type: TokenType
    text: str
    start: int  # offsets into the source
    end: int


@run_once
def slang_token_pat() -> re.Pattern[str]:
    return re.compile(
        r"""
          (?P<ws>\s+)
        | (?P<comment>//[^\n]*|/\*[\s\S]*?(?:\*/|\Z))
        | (?P<directive>\#(?:\\\r?\n|[^\n])*)
        | (?P<string>"(?:\\.|[^"\\\n])*"|'(?:\\.|[^'\\\n])*')
        | (?P<number>(?:\d+\.?\d*|\.\d+)(?:[eE][+-]?\d+)?[A-Za-z0-9_]*)
        | (?P<identifier>[A-Za-z_][A-Za-z0-9_]*)
        | (?P<punctuation>::|->|.)
        """,
        re.VERBOSE,
    )


def tokenize_slang(src: str) -> Iterator[Token]:
    for m in slang_token_pat().finditer(src):
        kind = m.lastgroup
        if kind == 'ws':
            continue
        start, end = m.span()
        if kind == 'directive' and src[src.rfind('\n', 0, start) + 1 : start].strip():
            # A # that is not the first thing on its line is not a directive
            end = start + 1
            yield Token(TokenType.punctuation, '#', start, end)
            # Lex the rest of the line normally
            for t in tokenize_slang(src[end : m.end()]):
                yield t._replace(start=t.start + end, end=t.end + end)
            continue
        yield Token(TokenType(kind), src[start:end], start, end)


# Keywords that can precede the type in a declaration
DECLARATION_MODIFIERS = frozenset(
    (
        'public',
        'private',
        'internal',
        'static',
        'const',
        'extern',
        'export',
        'inline',
        'uniform',
        'groupshared',
        'precise',
        'nointerpolation',
        'in',
        'out',
        'inout',
    )
)
# Declarations whose body is not code
NON_CODE_DECLARATIONS = frozenset(('struct', 'class', 'enum', 'interface', 'extension', 'namespace', 'cbuffer', 'typedef', 'typealias', 'using', '__generic'))
CLOSING_BRACKETS = {'(': ')', '[': ']', '{': '}'}


class SlangAttribute(NamedTuple):
    name: str  # for example: shader
    args: tuple[str, ...]  # for example: ('vertex',) with string quotes removed


class SlangFunction(NamedTuple):
    name: str
    return_type: str  # without whitespace, for example: vector<float,2>
    modifiers: frozenset[str]
    attributes: tuple[SlangAttribute, ...]
    has_body: bool

    def returns(self, *types: str) -> bool:
        return self.return_type in types


class SlangVariable(NamedTuple):
    name: str
    type: str  # without whitespace
    modifiers: frozenset[str]
    declaration: str  # the source of the whole declaration
    type_start: int  # offset of the type in the source
    end: int  # offset of the terminating semi-colon in the source, or the end of the declaration if there is none


class SlangDeclarations(NamedTuple):
    module: str = ''
    imports: tuple[str, ...] = ()
    functions: tuple[SlangFunction, ...] = ()
    variables: tuple[SlangVariable, ...] = ()
    comments: tuple[str, ...] = ()

    def function(self, name: str) -> SlangFunction | None:
        for f in self.functions:
            if f.name == name and f.has_body:
                return f
        for f in self.functions:
            if f.name == name:
                return f
        return None

    def variable(self, name: str) -> SlangVariable | None:
        for v in self.variables:
            if v.name == name:
                return v
        return None


class _Item(NamedTuple):
    # A single token or a bracketed group of tokens at the top level of a declaration
    first: Token
    last: Token

    @property
    def text(self) -> str:
        return self.first.text

    @property
    def is_group(self) -> bool:
        return self.first is not self.last


def parse_slang_declarations(src: str) -> SlangDeclarations:
    """Parse the top level declarations in Slang source. Preprocessor directives
    are ignored, use SlangShaderQuery to see the source as the compiler does."""
    tokens: list[Token] = []
    comments: list[str] = []
    for t in tokenize_slang(src):
        if t.type is TokenType.comment:
            comments.append(t.text)
        elif t.type is not TokenType.directive:
            tokens.append(t)
    module = ''
    imports: list[str] = []
    functions: list[SlangFunction] = []
    variables: list[SlangVariable] = []

    def group_end(i: int) -> int:
        # Index of the token closing the bracket at i, or of the last token if unbalanced
        stack = [CLOSING_BRACKETS[tokens[i].text]]
        for j in range(i + 1, len(tokens)):
            text = tokens[j].text
            if tokens[j].type is TokenType.punctuation:
                if text in CLOSING_BRACKETS:
                    stack.append(CLOSING_BRACKETS[text])
                elif text == stack[-1]:
                    stack.pop()
                    if not stack:
                        return j
        return len(tokens) - 1

    def joined(items: Iterable[_Item]) -> str:
        return ''.join(''.join(src[it.first.start : it.last.end].split()) for it in items)

    def parse_attribute(start: int, end: int) -> SlangAttribute:
        inner = tokens[start + 1 : end]
        name = inner[0].text if inner and inner[0].type is TokenType.identifier else ''
        args = tuple(t.text[1:-1] if t.type is TokenType.string else t.text for t in inner[1:] if t.type is not TokenType.punctuation)
        return SlangAttribute(name, args)

    def finish(items: list[_Item], attributes: list[SlangAttribute], terminator: Token | None) -> None:
        nonlocal module
        if not items:
            return
        head = items[0].text
        if head == 'module':
            module = joined(items[1:])
            return
        if head in ('import', '__import'):
            imports.append(joined(items[1:]))
            return
        if head in NON_CODE_DECLARATIONS:
            return
        eq = next((i for i, it in enumerate(items) if not it.is_group and it.text == '='), len(items))
        paren = next((i for i, it in enumerate(items[:eq]) if it.is_group and it.text == '('), -1)
        if paren > 0:
            name_idx = paren - 1
            if items[name_idx].text == '>':  # generic function: name<T>(...)
                depth = 0
                while name_idx >= 0:
                    depth += {'>': 1, '<': -1}.get(items[name_idx].text, 0)
                    if depth == 0:
                        break
                    name_idx -= 1
                name_idx -= 1
            if name_idx < 0 or items[name_idx].first.type is not TokenType.identifier:
                return
            before = items[:name_idx]
            functions.append(
                SlangFunction(
                    items[name_idx].text,
                    joined(it for it in before if it.text not in DECLARATION_MODIFIERS),
                    frozenset(it.text for it in before if it.text in DECLARATION_MODIFIERS),
                    tuple(attributes),
                    any(it.is_group and it.text == '{' for it in items[paren + 1 :]),
                )
            )
            return
        name_idx = next((i for i in range(eq - 1, -1, -1) if items[i].first.type is TokenType.identifier), -1)
        if name_idx < 0:
            return
        type_items = [it for it in items[:name_idx] if it.text not in DECLARATION_MODIFIERS]
        if not type_items:
            return
        end = terminator.start if terminator else items[-1].last.end
        variables.append(
            SlangVariable(
                items[name_idx].text,
                joined(type_items),
                frozenset(it.text for it in items[:name_idx] if it.text in DECLARATION_MODIFIERS),
                src[items[0].first.start : terminator.end if terminator else end],
                type_items[0].first.start,
                end,
            )
        )

    items: list[_Item] = []
    attributes: list[SlangAttribute] = []
    i = 0
    while i < len(tokens):
        t = tokens[i]
        if t.type is TokenType.punctuation:
            if t.text == ';':
                finish(items, attributes, t)
                items, attributes = [], []
                i += 1
                continue
            if t.text in CLOSING_BRACKETS:
                j = group_end(i)
                if t.text == '[' and not items:
                    attributes.append(parse_attribute(i, j))
                else:
                    items.append(_Item(t, tokens[j]))
                i = j + 1
                if t.text == '{' and not any(not it.is_group and it.text == '=' for it in items):
                    # The end of a function or struct definition, as opposed to an initializer list
                    finish(items, attributes, None)
                    items, attributes = [], []
                    if i < len(tokens) and tokens[i].text == ';':
                        i += 1
                continue
            if t.text in (')', ']', '}'):  # unbalanced, ignore
                i += 1
                continue
        items.append(_Item(t, t))
        i += 1
    finish(items, attributes, None)
    return SlangDeclarations(module, tuple(imports), tuple(functions), tuple(variables), tuple(comments))


class SlangShaderQuery:
    """Answers questions about the declarations in a shader as the compiler sees
    them, that is, after preprocessing. Running the preprocessor needs slangc
    and so is done only when the answer could depend on it."""

    def __init__(self, src: bytes, name: str = '', include_dirs: Iterable[str] = (), invocation_tracker: set[tuple[str, ...]] | None = None):
        self.src, self.name, self.include_dirs, self.invocation_tracker = src, name, tuple(include_dirs), invocation_tracker
        self._identifiers: frozenset[str] | None = None
        self._preprocessed: SlangDeclarations | None = None

    @property
    def identifiers(self) -> frozenset[str]:
        "All identifiers in the source outside comments, including those in preprocessor directives"
        if self._identifiers is None:
            ans: set[str] = set()
            q = [self.src.decode()]
            while q:
                for t in tokenize_slang(q.pop()):
                    if t.type is TokenType.identifier:
                        ans.add(t.text)
                    elif t.type is TokenType.directive:
                        q.append(t.text[1:])
            self._identifiers = frozenset(ans)
        return self._identifiers

    @property
    def preprocessed(self) -> SlangDeclarations:
        if self._preprocessed is None:
            cmd = ['-lang', 'slang', '-E']
            for x in self.include_dirs:
                cmd += ['-I', x]
            cmd += ['--', '-']
            if self.invocation_tracker is not None:
                self.invocation_tracker.add(tuple(cmd))
            cp = slangc.run(cmd, input=self.src)
            if cp.returncode != 0:
                raise SlangFailed(self.name or 'shader', cp)
            self._preprocessed = parse_slang_declarations(cp.stdout.decode())
        return self._preprocessed

    def function(self, name: str) -> SlangFunction | None:
        "The function with the specified name defined at the top level of the shader, if any"
        if name not in self.identifiers:  # avoid running the preprocessor
            return None
        return self.preprocessed.function(name)


# }}}


class SlangFile(NamedTuple):
    path: str = ''
    text: str = ''
    imports: frozenset[str] = frozenset()
    entry_points: frozenset[EntryPoint] = frozenset()
    module: str = ''
    specializable_variables: MappingProxyType[str, str] = MappingProxyType({})
    disable_warnings: frozenset[str] = frozenset()

    def asdict(self, skip_source: bool = False) -> dict[str, Any]:
        "Return a dict usable for serialization to JSON"
        ans = self._asdict()
        ans['imports'] = tuple(ans['imports'])
        ans['entry_points'] = tuple(ep.asdict() for ep in ans['entry_points'])
        ans['specializable_variables'] = dict(ans['specializable_variables'])
        ans['disable_warnings'] = tuple(ans['disable_warnings'])
        if skip_source:
            ans['text'] = ''
            ans['path'] = os.path.basename(ans['path'])
        return ans

    @classmethod
    def fromdict(cls, s: dict[str, Any]) -> 'SlangFile':
        return SlangFile(
            s['path'],
            s['text'],
            frozenset(s['imports']),
            frozenset(EntryPoint.fromdict(x) for x in s['entry_points']),
            s['module'],
            MappingProxyType(s['specializable_variables']),
            frozenset(s['disable_warnings']),
        )

    @property
    def should_compile_to_ir(self) -> bool:
        return bool(self.module or self.entry_points)

    @property
    def defines(self) -> MappingProxyType[str, str]:
        ans = {}
        match os.path.basename(self.path):
            case 'background.slang' | 'cell.slang':
                ans['MARK_MASK'] = str(MARK_MASK)
                ans['NUM_INDEXED_IMAGE_SPECIAL_COLORS'] = str(NUM_INDEXED_IMAGE_SPECIAL_COLORS)
                ans['REVERSE_SHIFT'] = str(REVERSE)
                ans['STRIKE_SHIFT'] = str(STRIKETHROUGH)
                ans['DIM_SHIFT'] = str(DIM)
                ans['BLINK_SHIFT'] = str(BLINK)
                ans['DECORATION_SHIFT'] = str(DECORATION)
                ans['MARK_SHIFT'] = str(MARK)
                ans['DECORATION_MASK'] = str(DECORATION_MASK)
                ans['COLOR_NOT_SET'] = str(COLOR_NOT_SET)
                ans['COLOR_IS_SPECIAL'] = str(COLOR_IS_SPECIAL)
                ans['COLOR_IS_INDEX'] = str(COLOR_IS_INDEX)
                ans['COLOR_IS_RGB'] = str(COLOR_IS_RGB)
        return MappingProxyType(ans)

    @property
    def specializations(self) -> Iterator[Specialization]:
        def s(name: str = '', **kwargs: str) -> Specialization:
            return Specialization(name, MappingProxyType(kwargs))

        match os.path.basename(self.path):
            case 'graphics.slang':
                yield s()
                yield s('alpha_mask', is_alpha_mask='true')
                yield s('premult', texture_is_not_premultiplied='false')
            case 'indexed_graphics.slang':
                yield s()
                yield s('unscaled', is_scaled='false')
            case 'cell.slang':
                d = cell_variant()
                seen = set()
                for variant in cell_variations():
                    name = variant_name(dict(variant), d)
                    if name in seen:
                        raise Exception('Variant names for cell shader not unique')
                    seen.add(name)
                    yield s(name, **variant)
            case _:
                yield s()


def parse_slang_text(src_code: str, path: str = '') -> SlangFile:
    decls = parse_slang_declarations(src_code)
    entry_points = []
    for func in decls.functions:
        for attr in func.attributes:
            if attr.name == 'shader' and attr.args:
                match attr.args[0]:
                    case 'vertex':
                        entry_points.append(EntryPoint(Stage.vertex, func.name))
                    case 'fragment' | 'pixel':
                        entry_points.append(EntryPoint(Stage.fragment, func.name))
    specializable_variables = {v.name: v.declaration for v in decls.variables if {'extern', 'static', 'const'} <= v.modifiers}
    disable_warnings = []
    for comment in decls.comments:
        if comment.startswith('// warnings-disable: '):
            for word in comment.split()[2:]:
                disable_warnings.extend(word.split(','))
    return SlangFile(
        path,
        src_code,
        frozenset(decls.imports),
        frozenset(entry_points),
        decls.module,
        MappingProxyType(specializable_variables),
        frozenset(disable_warnings),
    )


@lru_cache(4096)
def parse_slang_file(path: str) -> SlangFile:
    with open(path) as f:
        text = f.read()
    return parse_slang_text(text, path)


def build_import_graph(dirpath: str) -> dict[str, SlangFile]:
    graph: dict[str, SlangFile] = {}
    exclude = os.path.abspath(os.path.join(dirpath, 'custom'))
    for root, _, files in os.walk(os.path.abspath(dirpath)):
        if root == exclude:
            continue
        for file in files:
            if file.endswith('.slang'):
                full_path = os.path.abspath(os.path.join(root, file))
                relpath = os.path.relpath(full_path, root)
                modname = os.path.splitext(relpath.replace(os.sep, '.'))[0]
                graph[modname] = parse_slang_file(full_path)
    return graph


def topological_sort(graph: dict[str, SlangFile]) -> list[str]:
    visited = set()
    order = []

    def visit(node: str) -> None:
        if node in visited or node not in graph:
            return
        for dep in graph[node].imports:
            visit(dep)
        visited.add(node)
        order.append(node)

    for node in graph:
        visit(node)
    return order


def topological_layers(graph: dict[str, SlangFile]) -> list[list[str]]:
    layer_of: dict[str, int] = {}

    def compute_layer(node: str) -> int:
        if node in layer_of:
            return layer_of[node]
        if node not in graph:
            return -1
        layer = max((compute_layer(dep) + 1 for dep in graph[node].imports), default=0)
        layer_of[node] = layer
        return layer

    for node in graph:
        compute_layer(node)

    if not layer_of:
        return []
    max_layer = max(layer_of.values())
    layers: list[list[str]] = [[] for _ in range(max_layer + 1)]
    for node, layer in layer_of.items():
        layers[layer].append(node)
    return layers


def get_ordered_sources_in_tree(dirpath: str) -> OrderedDict[str, SlangFile]:
    g = build_import_graph(dirpath)
    return OrderedDict({k: g[k] for k in topological_sort(g)})


def future() -> float:
    return time.time() + 1000000


def safe_mtime(path: str, defval: float = 0) -> float:
    with suppress(OSError):
        return os.path.getmtime(path)
    return defval if defval >= 0 else future()


def read_deps_file(path: str) -> Iterator[str]:
    with open(path) as f:
        for line in f:
            line = line.partition(':')[2].strip()
            yield from line.split()


def get_newest_dep_time(path: str) -> float:
    with suppress(OSError):
        ans = 0.0
        for deppath in read_deps_file(path):
            mtime = os.path.getmtime(deppath)
            ans = max(mtime, ans)
        return ans
    return future()


def make_deps_files_relative(build_dir: str) -> None:
    """
    slangc writes absolute paths into dependency files. Make those inside the
    current directory, which is the root of the source tree, relative, so that
    the build remains up to date when the tree is copied elsewhere.
    """
    prefix = f' {os.getcwd()}{os.sep}'
    for path in glob.iglob(os.path.join(glob.escape(build_dir), '**', '*.deps'), recursive=True):
        with open(path) as f:
            text = f.read()
        if prefix in text:
            with open(path, 'w') as f:
                f.write(text.replace(prefix, ' '))


def sanitize_code_object(code_obj: types.CodeType) -> types.CodeType:
    """
    Recursively strips environmental metadata (like file paths and first line numbers)
    from a code object so the hash remains identical across different machines.
    """
    # Recursively process nested constants (inner functions/classes)
    new_consts = []
    for const in code_obj.co_consts:
        if isinstance(const, types.CodeType):
            new_consts.append(sanitize_code_object(const))
        else:
            new_consts.append(const)

    # Rebuild the code object with sanitized file names and line numbers
    # (Using replace() is safe and fully compatible with Python 3.8+)
    return code_obj.replace(
        co_filename='slang.py',  # Forces a uniform mock filename
        co_firstlineno=1,  # Standardizes the line number offsets
        co_consts=tuple(new_consts),
    )


@run_once
def get_hash_for_self() -> str:
    """
    Climbs to the module scope, sanitizes it, and returns a unique
    SHA-256 hash representing the entire executable structure.
    """
    import hashlib
    import importlib.util
    import marshal
    from importlib.abc import InspectLoader

    if __name__ == '__main__':
        with open(__file__, 'rb') as f:
            serialized_bytes = f.read()
    else:
        spec = importlib.util.find_spec(__name__)
        assert spec is not None and isinstance(spec.loader, InspectLoader)
        top_code_obj = spec.loader.get_code(__name__)
        assert top_code_obj is not None
        clean_code_obj = sanitize_code_object(top_code_obj)
        serialized_bytes = marshal.dumps(clean_code_obj)
    return hashlib.md5(serialized_bytes).hexdigest()


class Command(NamedTuple):
    needs_build: bool
    description: str
    cmd: list[str]  # arguments for slangc or a command line, depending on context


def commands_to_compile_dir_to_ir(sources: dict[str, SlangFile], src_dir: str, output_dirpath: str) -> Iterator[Command]:
    cmdbase = ['-warnings-as-errors', 'all']
    for name, sfile in sources.items():
        if sfile.should_compile_to_ir:
            parts = name.split('.')
            base_dest = os.path.join(output_dirpath, *parts)
            slang_module = f'{base_dest}.slang-module'
            deps_file = f'{base_dest}.deps'
            module_mtime = safe_mtime(slang_module)
            needs_build = module_mtime < get_newest_dep_time(deps_file)
            defines = [f'-D{k}={v}' for k, v in sfile.defines.items()]
            yield Command(
                needs_build,
                f'Compiling |{name}.slang| ...',
                cmdbase
                + defines
                + [
                    '-I',
                    output_dirpath,
                    '-I',
                    src_dir,
                    '-depfile',
                    deps_file,
                    '-target',
                    'none',
                    '-o',
                    slang_module,
                    '--',
                    sfile.path,
                ],
            )


def iter_entry_point_shaders(sources: dict[str, SlangFile], build_dir: str, dest_dir: str) -> Iterator[tuple[str, str, str, list[str], SlangFile]]:
    cmdbase = ['-warnings-as-errors', 'all']
    for name, sfile in sources.items():
        if not sfile.entry_points:
            continue
        parts = name.split('.')
        base_dest = os.path.join(dest_dir, *parts)
        base_build = os.path.join(build_dir, *parts)
        slang_module = f'{base_build}.slang-module'
        cmd = list(cmdbase)
        if sfile.disable_warnings:
            cmd += ['-warnings-disable', ','.join(sfile.disable_warnings)]
        cmd += ['-I', build_dir, slang_module]
        yield base_dest, base_build, slang_module, cmd, sfile


def serialize_source_metadata(sources: dict[str, SlangFile], dest_dir: str) -> None:
    for base_dest, _, _, _, sfile in iter_entry_point_shaders(sources, dest_dir, dest_dir):
        dest = f'{base_dest}.json'
        with open(dest, 'w') as f:
            f.write(json.dumps(sfile.asdict(skip_source=True), indent=2, sort_keys=True))


def commands_to_compile_to_module(
    sources: dict[str, SlangFile], build_dir: str, dest_dir: str, target: ShaderTarget, built_files: list[str]
) -> Iterator[Command]:
    # One module containing all the entry points of each program, for targets
    # where is_single_module is True
    os.makedirs(os.path.join(dest_dir, target.id), exist_ok=True)
    os.makedirs(os.path.join(build_dir, target.id), exist_ok=True)
    ext = target.module_extension
    for base_dest, base_build, slang_module, scmd, sfile in iter_entry_point_shaders(sources, build_dir, os.path.join(dest_dir, target.id)):
        for x in sfile.specializations:
            cmd = list(scmd)
            dest = f'{base_dest}{x.filename_insert}{ext}' if x.name else f'{base_dest}{ext}'
            if x.variables:
                cmd.insert(-1, f'{base_build}{x.filename_insert}.slang-module')
            cmd += target.slangc_args + ['-o', dest, '-reflection-json', reflection_path(target, build_dir, dest)]
            output_mtime = safe_mtime(dest)
            module_mtime = os.path.getmtime(slang_module)
            needs_build = output_mtime < module_mtime
            if needs_build:
                built_files.append(dest)
            yield Command(needs_build, f'Linking |{os.path.basename(dest)}| ...', cmd)


def write_module_metadata(paths: Iterable[str], target: ShaderTarget, reflection_dir: str) -> None:
    "Write the program metadata for compiled single modules, see ShaderTarget.is_single_module, fixing up MSL code as needed"
    for path in paths:
        with open(reflection_path(target, reflection_dir, path)) as f:
            reflection = json.load(f)
        try:
            metadata = program_metadata(target, [reflection], GLSLMetadata())
            if target.is_msl:
                with open(path) as f:
                    msl = f.read()
                write_if_changed(path, fixup_metal_code(msl, metadata['entry_points'], os.path.basename(path)))
        except Exception:
            os.unlink(path)
            raise
        write_if_changed(path.removesuffix(target.module_extension) + '.json', json.dumps(metadata, indent=2, sort_keys=True))


def spirv_validation_command(target: ShaderTarget, path: str) -> list[str]:
    # The Vulkan version whose environment the SPIR-V is validated against
    env = {16: 'vulkan1.3', 15: 'vulkan1.2', 13: 'vulkan1.1'}.get(target.version, 'vulkan1.3')
    return ['spirv-val', '--target-env', env, path]


# MSL {{{

# Marks MSL code that has been fixed up by fixup_metal_code()
METAL_FIXUP_MARKER = '// kitty: fixed up for the Metal GPU driver'


def _matching_close(code: str, start: int, open_char: str, close_char: str) -> int:
    # The index of the character closing the bracket at code[start]
    depth = 0
    for i in range(start, len(code)):
        c = code[i]
        if c == open_char:
            depth += 1
        elif c == close_char:
            depth -= 1
            if depth == 0:
                return i
    raise ValueError(f'Unbalanced {open_char}{close_char} in MSL code')


def fixup_metal_code(msl: str, entry_points: dict[str, str], shader_name: str) -> str:
    """
    Make the MSL output of slangc follow the coordinate conventions of the
    GPU API, see gpu/api.h. Shaders produce positions with NDC y=-1 at the
    top of the viewport, as in Vulkan, while in Metal y=1 is the top, so the
    y coordinate of the position output by the vertex entry point is negated.
    Everything else, viewports, scissor rectangles and texture coordinates,
    already has its origin at the top left in Metal.
    """
    if METAL_FIXUP_MARKER in msl:
        return msl
    for stage, attr in (('vertex', '[[vertex]]'), ('fragment', '[[fragment]]')):
        name = entry_points.get(stage, '')
        if not re.search(r'^' + re.escape(attr) + r'\s+[^(]*?\b' + re.escape(name) + r'\s*\(', msl, flags=re.MULTILINE):
            raise ValueError(f'Could not find the {stage} entry point {name!r} in the MSL shader: {shader_name}')
    vertex = entry_points['vertex']
    m = re.search(r'^\[\[vertex\]\]\s+(\w+)\s+' + re.escape(vertex) + r'\s*\(', msl, flags=re.MULTILINE)
    assert m is not None
    result_type = m.group(1)
    if result_type == 'float4':
        flip = 'r.y = -r.y;'
    else:
        sm = re.search(r'^struct ' + re.escape(result_type) + r'\s*\{(.*?)^\};', msl, flags=re.MULTILINE | re.DOTALL)
        if sm is None:
            raise ValueError(f'Could not find the definition of the result type {result_type} of the vertex entry point in the MSL shader: {shader_name}')
        fm = re.search(r'(\w+)\s*\[\[position\]\]', sm.group(1))
        if fm is None:
            raise ValueError(f'The result type of the vertex entry point in the MSL shader: {shader_name} has no position')
        flip = f'r.{fm.group(1)}.y = -r.{fm.group(1)}.y;'
    params_end = _matching_close(msl, m.end() - 1, '(', ')')
    body_start = msl.index('{', params_end)
    body_end = _matching_close(msl, body_start, '{', '}')
    body, n = re.subn(r'\breturn\s+([^;]+);', r'return kitty_flip_y(\1);', msl[body_start : body_end + 1])
    if not n:
        raise ValueError(f'The vertex entry point in the MSL shader: {shader_name} has no return statement')
    helper = f'{METAL_FIXUP_MARKER}\nstatic inline {result_type} kitty_flip_y({result_type} r) {{ {flip} return r; }}\n\n'
    return msl[: m.start()] + helper + msl[m.start() : body_start] + body + msl[body_end + 1 :]


@lru_cache(maxsize=2)
def metal_compiler_available() -> bool:
    # The Metal compiler is part of Xcode, it is not available on other
    # platforms. Recent versions of Xcode ship it as a separate component,
    # without which xcrun finds a stub that fails, so actually run it.
    if sys.platform != 'darwin' or not shutil.which('xcrun'):
        return False
    return subprocess.run(['xcrun', '-sdk', 'macosx', 'metal', '--version'], capture_output=True).returncode == 0


def msl_validation_command(target: ShaderTarget, path: str) -> list[str]:
    # Compile the MSL with the Metal compiler, discarding the output. From
    # Metal 3.0 the language standard is shared by all platforms and so has no
    # platform prefix.
    major, minor = divmod(target.version, 10)
    std = f'metal{major}.{minor}' if major >= 3 else f'macos-metal{major}.{minor}'
    return ['xcrun', '-sdk', 'macosx', 'metal', f'-std={std}', '-c', path, '-o', os.devnull]


# }}}


# GLSL {{{


def reflection_path(target: ShaderTarget, reflection_dir: str, shader_path: str) -> str:
    # The reflection data produced by slangc for a compiled shader. It is used
    # only at build time to generate the program metadata, so it lives in the
    # build directory and is not installed.
    return os.path.join(reflection_dir, target.id, os.path.basename(shader_path) + '.reflection.json')


def commands_to_compile_to_glsl(
    sources: dict[str, SlangFile], build_dir: str, dest_dir: str, target: ShaderTarget, built_glsl_files: list[str]
) -> Iterator[Command]:
    os.makedirs(os.path.join(dest_dir, target.id), exist_ok=True)
    os.makedirs(os.path.join(build_dir, target.id), exist_ok=True)
    for base_dest, base_build, slang_module, cmd, sfile in iter_entry_point_shaders(sources, build_dir, os.path.join(dest_dir, target.id)):
        module_mtime = os.path.getmtime(slang_module)
        extra_cmd = ['-line-directive-mode', 'none'] + target.slangc_args
        for ep in sfile.entry_points:
            for sp in sfile.specializations:
                v = {Stage.vertex: 'vert', Stage.fragment: 'frag'}[ep.stage]
                c = list(cmd)
                dest = f'{base_dest}{sp.filename_insert}.{v}.glsl' if sp.name else f'{base_dest}.{v}.glsl'
                if sp.variables:
                    c.insert(-1, f'{base_build}{sp.filename_insert}.slang-module')
                c += extra_cmd + ['-entry', ep.name, '-stage', ep.stage.name, '-o', dest, '-reflection-json', reflection_path(target, build_dir, dest)]
                output_mtime = safe_mtime(dest)
                needs_build = output_mtime < module_mtime
                if needs_build:
                    built_glsl_files.append(dest)
                yield Command(needs_build, f'Linking |{os.path.basename(slang_module)}| to GLSL {ep.stage.value} shader ...', c)


class GLSLMetadata:
    loose_uniforms: dict[str, str]
    uniform_structs: dict[str, dict[str, str]]
    input_locations: dict[str, int]
    uniform_struct_names: dict[str, str]
    fragment_inputs: dict[int, str]
    native_inputs: dict[str, str]

    def __init__(self) -> None:
        self.loose_uniforms = {}
        self.uniform_structs = {}
        self.input_locations = {}
        self.uniform_struct_names = {}
        self.fragment_inputs = {}
        self.native_inputs = {}

    def merge(self, other: 'GLSLMetadata') -> None:
        self.loose_uniforms.update(other.loose_uniforms)
        self.uniform_structs.update(other.uniform_structs)
        self.uniform_struct_names.update(other.uniform_struct_names)
        self.input_locations.update(other.input_locations)
        self.native_inputs.update(other.native_inputs)

    def asdict(self) -> dict[str, Any]:
        return {
            'loose_uniforms': self.loose_uniforms,
            'uniform_structs': self.uniform_structs,
            'input_locations': self.input_locations,
            'uniform_struct_names': self.uniform_struct_names,
            'fragment_inputs': self.fragment_inputs,
            'native_inputs': self.native_inputs,
        }

    @classmethod
    def fromdict(cls, d: dict[str, Any]) -> 'GLSLMetadata':
        ans = GLSLMetadata()
        ans.loose_uniforms = d['loose_uniforms']
        ans.uniform_structs = d['uniform_structs']
        ans.input_locations = d['input_locations']
        ans.uniform_struct_names = d['uniform_struct_names']
        ans.fragment_inputs = d['fragment_inputs']
        ans.native_inputs = d['native_inputs']
        return ans


# Uniform blocks whose contents are constant for the lifetime of a pipeline.
# kitty sets them once, as parameter blocks, see program_metadata(), and the
# GPU driver is responsible for retaining their contents, rather than kitty
# keeping them in uniform buffers it owns. For OpenGL they are emitted as loose
# uniforms in the default uniform block. Uniform values are part of program
# object state, which the GL implementation is responsible for maintaining,
# whereas the data store of a buffer object belongs to us and some drivers,
# notably the macOS OpenGL on Metal layer waking from sleep, silently discard
# it. Anything we upload to a buffer once and never again then stays corrupt
# forever. See https://github.com/kovidgoyal/kitty/issues/10571
PIPELINE_CONSTANT_BLOCKS = frozenset({'GammaLUT'})


def fixup_opengl_code(glsl_code: str, shader_name: str, existing_metadata: GLSLMetadata | None, glsl_version: int) -> tuple[str, GLSLMetadata]:
    is_fragment_shader = existing_metadata is None
    shader_name += '.frag.glsl' if is_fragment_shader else '.vert.glsl'
    lines: list[str] = []
    in_uniform_block = False
    in_uniform_block_contents = False
    uniform_block_is_struct = False
    current_uniform_struct_members: dict[str, str] = {}
    current_uniform_struct_name: str = ''
    uniform_blocks = {}
    current_uniform_names: list[str] = []
    uniform_names: dict[str, str] = {}
    uniform_structs = {}
    uniform_struct_names = {}
    input_locations = {}
    native_inputs = {}
    named_interface_blocks = set()
    pipeline_io_vars: dict[int, str] = {}
    replacements = {
        'gl_VertexIndex': 'gl_VertexID',
        'gl_BaseVertex': '0',
        'gl_InstanceIndex': 'gl_InstanceID',
        'gl_BaseInstance': '0',
    }
    fragment_inputs = {} if existing_metadata is None else existing_metadata.fragment_inputs.copy()

    def register_pipeline_boundary_io(line: str, next_line: str) -> None:
        m = re.search(r'location = (\d+)', line)
        assert m is not None
        name = next_line.split()[-1].rstrip(';')
        location = int(m.group(1))
        if existing_metadata is None:
            if not next_line.startswith('out '):
                pipeline_io_vars[location] = name
        else:
            with suppress(KeyError):
                replacements[name] = fragment_inputs.pop(location)

    def add_uniform_name(name: str, uniform_names: dict[str, str] = uniform_names) -> str:
        name = name.rstrip(';')
        uniform_name = name.rpartition('_')[0]
        if uniform_name in uniform_names:
            raise KeyError(f'The uniform name {uniform_name} is used with multiple suffixes in {shader_name}')
        if '[' in name:
            name = name.partition('[')[0] + '[0]'
        uniform_names[uniform_name] = name
        return name

    src_lines = glsl_code.splitlines()

    for i, line in enumerate(src_lines):
        next_line = src_lines[i + 1] if i + 1 < len(src_lines) else ''
        if in_uniform_block:
            if in_uniform_block_contents:
                if line.startswith('}'):
                    in_uniform_block = in_uniform_block_contents = False
                    block_name = line.lstrip('}').rstrip(';').strip()
                    if uniform_block_is_struct:
                        uniform_structs[current_uniform_struct_name] = current_uniform_struct_members
                        named_interface_blocks.add(block_name)
                        line = '};'
                    else:
                        uniform_blocks[block_name] = current_uniform_names
                        line = '// ' + line
                    current_uniform_names = []
                else:
                    if uniform_block_is_struct:
                        current_uniform_names.append(add_uniform_name(line.split()[-1], current_uniform_struct_members))
                    else:
                        line = line.strip()
                        current_uniform_names.append(add_uniform_name(line.split()[-1]))
                        line = 'uniform ' + line
            elif line.startswith('{'):  # }}
                if not uniform_block_is_struct:
                    line = '// ' + line
                in_uniform_block_contents = True
                current_uniform_names = []
        else:
            if line.startswith('#version '):
                line = f'#version {glsl_version}'
                if not is_fragment_shader:
                    line += '\n#extension GL_ARB_explicit_attrib_location : require'
            elif line.startswith('#extension ') or line in ('layout(row_major) buffer;', 'layout(push_constant)'):
                line = '// ' + line
            elif line.startswith('layout(binding ='):
                line = '// ' + line
            elif line.startswith('layout(location =') and (is_fragment_shader or next_line.startswith('out ')):  # ))
                register_pipeline_boundary_io(line, next_line)
                line = '// ' + line
            elif line.startswith('flat layout(location ='):
                register_pipeline_boundary_io(line[len('flat ') :], next_line)
                line = 'flat'
            elif line:  # ))))
                words = line.split()
                if 'uniform' in words and line.startswith('layout('):  # )
                    in_uniform_block = True
                    in_uniform_block_contents = False
                    block_name = words[-1]
                    slang_block_name = block_name[len('block_') :].rpartition('_')[0] if block_name.startswith('block_') else ''
                    uniform_block_is_struct = line.startswith('layout(std140') and slang_block_name not in PIPELINE_CONSTANT_BLOCKS  # )
                    if uniform_block_is_struct:
                        current_uniform_struct_name = slang_block_name
                        assert block_name.startswith('block_')
                        current_uniform_struct_members = {}
                        uniform_struct_names[current_uniform_struct_name] = block_name
                    else:
                        line = '// ' + line
                elif words[0] == 'uniform' and len(words) > 2 and words[1].removeprefix('u').removeprefix('i').startswith('sampler'):
                    add_uniform_name(words[2])
                elif not is_fragment_shader and words[0] == 'in':
                    name = words[-1].rstrip(';')
                    input_locations[name.rpartition('_')[0]] = int(lines[-1].split()[-1].rstrip(')'))
                    native_inputs[name.rpartition('_')[0]] = name
        lines.append(line)
    if fragment_inputs:
        raise ValueError(
            f'Could not match vertex outputs to fragment inputs for shader: {shader_name}. Leftover fragment inputs: {", ".join(fragment_inputs.values())}'
        )
    ans = '\n'.join(lines)
    for block_name, names in uniform_blocks.items():
        for u in names:
            u = u.partition('[')[0]  # ]
            replacements[f'{block_name}.{u}'] = u

    for x in named_interface_blocks:
        replacements[f'{x}.'] = ''

    def sub(m: re.Match[str]) -> str:
        return replacements[m.group(1)]

    ans = re.sub(r'\b(' + '|'.join(re.escape(word) for word in replacements) + r')\b', sub, ans)
    if not is_fragment_shader:
        # Shaders produce positions for a render target with its origin at
        # the top left, so NDC y=-1 is the top. OpenGL window framebuffers
        # have their origin at the bottom left, the OpenGL driver sets
        # kitty_flip_y to -1 when rendering to them, see Surface in
        # gpu/opengl/driver.c
        ans, n = re.subn(r'^void main\(\)$', 'void kitty_vertex_main()', ans, flags=re.MULTILINE)
        if n != 1:
            raise ValueError(f'Could not find the main() function in the vertex shader: {shader_name}')
        ans += '\n\nuniform float kitty_flip_y;\n\nvoid main()\n{\n    kitty_vertex_main();\n    gl_Position.y *= kitty_flip_y;\n}\n'

    # Slang emits `{ }` style struct initializers which aren't valid in GLSL 140;
    # convert them to GLSL constructor call syntax.
    ans = re.sub(
        r'\b([A-Za-z_]\w*)\s+(\w+)\s*=\s*\{([^}]*)\}',
        lambda m: f'{m.group(1)} {m.group(2)} = {m.group(1)}({m.group(3)})',
        ans,
    )
    m = GLSLMetadata()
    m.loose_uniforms = uniform_names
    m.uniform_structs = uniform_structs
    m.input_locations = input_locations
    m.uniform_struct_names = uniform_struct_names
    m.native_inputs = native_inputs
    if is_fragment_shader:
        m.fragment_inputs = pipeline_io_vars
    return ans, m


def shader_name_from_path(path: str) -> str:
    parts = os.path.basename(path).split('.')
    if parts[1] in ('vert', 'frag', 'glsl'):
        return parts[0]
    return '.'.join(parts[:2])


# The binding slots of every texture and uniform block in kitty's shaders,
# declared in the shaders with [[vk::binding(N)]]. Slots are unique across all
# shaders and kinds of resource, which is required by Vulkan where textures and
# uniform blocks share a single namespace of bindings. Unique slots also mean
# that resources bound once and used by many programs, such as the sprite
# textures, which are bound once per frame while drawing both cells and
# images, are never displaced by binding the resources of another program.
# The C code never hard codes slots, it gets them from the program metadata, so
# drivers for targets that assign slots differently, such as Metal, work too.
SHADER_BINDING_SLOTS = MappingProxyType(
    {
        # textures
        'sprites': 0,
        'image': 1,
        'backbuffer': 1,  # the custom shader equivalent of image, both are bound before every draw
        'sprite_decorations_map': 2,
        'a': 3,
        'b': 4,
        'persist': 5,
        # uniform blocks, identified by the name of their type
        'CellRenderData': 6,
        'ColorTable': 7,
        'GammaLUT': 8,
        'Colors': 9,
        'KittyCustomShaderData': 10,
        # textures added after the uniform blocks
        'cell_styles': 11,
        'kitty_windows': 12,
    }
)


def check_binding_slot(name: str, slot: int | None) -> int:
    # Pass slot as None for targets that ignore [[vk::binding]], such as MSL
    expected = SHADER_BINDING_SLOTS.get(name)
    if expected is None:
        raise ValueError(f'The shader resource {name} has no binding slot in SHADER_BINDING_SLOTS')
    if slot is not None and slot != expected:
        raise ValueError(f'The shader resource {name} uses binding slot {slot} instead of {expected}, declare it with [[vk::binding({expected})]]')
    return expected


# The uniform parameters of every program are declared as a single struct,
# shared by all the stages of the program, in a push constant block:
#
#   struct Params { float4 src_rect; float extra_alpha; ... };
#   [[vk::push_constant]] ConstantBuffer<Params> uniforms;
#
# rather than as uniform parameters of the entry points. Slang lays out the
# uniform parameters of each entry point starting at offset zero, so the
# vertex and fragment parameters would overlap, which Vulkan does not allow in
# push constants. A single block shared by all stages is also what Metal wants,
# where it is passed with set{Vertex,Fragment}Bytes(), and it is emitted as
# loose uniforms for OpenGL. Vulkan guarantees only this many bytes of push
# constants.
PUSH_CONSTANTS_MAX_SIZE = 128
# The name of the type of the push constant block in the Slang source. Targets
# without push constants, such as MSL, emit the block as an ordinary constant
# buffer, which is recognized by the name of its type.
PUSH_CONSTANTS_TYPE_NAME = 'Params'

# For MSL, Slang assigns indices in the buffer, texture and sampler argument
# tables of Metal itself, ignoring [[vk::binding]]. They are passed to the
# driver as native names, see GPUNativeName in gpu/api.h, of the forms
# "buffer(N)" for uniform and parameter blocks and "texture(N) sampler(M)" for
# textures, the attributes of the parameters in the MSL code. The native name
# of the push constant block is stored under this name, which must match
# MSL_PUSH_CONSTANTS_NAME in gpu/metal/internal.h.
MSL_PUSH_CONSTANTS_NAME = 'push_constants'


_PARAM_SCALARS = MappingProxyType({'float32': 'float', 'int32': 'int', 'uint32': 'uint', 'bool': 'bool'})


def param_field(name: str, offset: int, t: dict[str, Any]) -> dict[str, Any]:
    # A field of a parameter block, described by its scalar type, the number
    # of components in each element and the number and stride of elements
    count, stride = 1, 0
    if t['kind'] == 'array':
        count, stride = t['elementCount'], t['uniformStride']
        t = t['elementType']
    components = 1
    if t['kind'] == 'vector':
        components = t['elementCount']
        t = t['elementType']
    if t['kind'] != 'scalar' or t['scalarType'] not in _PARAM_SCALARS:
        raise ValueError(f'The shader parameter {name} has unsupported type: {t}')
    return {
        'name': name,
        'offset': offset,
        'scalar': _PARAM_SCALARS[t['scalarType']],
        'components': components,
        'count': count,
        'stride': stride or 4 * components,
    }


def check_msl_bools(fields: Sequence[dict[str, Any]]) -> None:
    # kitty writes bool parameters as 32 bit values, see GPU_PARAM_BOOL, but
    # in MSL bool is a single byte. Since all parameters are 32 bit scalars,
    # a lone bool works on the little endian machines Metal runs on, its byte
    # is the first one of the 32 bit value and the next field is aligned to
    # four bytes either way. Vectors and arrays of bool and consecutive bools
    # would be laid out differently, so are not allowed.
    for i, f in enumerate(fields):
        if f['scalar'] != 'bool':
            continue
        if f['components'] != 1 or f['count'] != 1:
            raise ValueError(f'The shader parameter {f["name"]} is a vector or array of bool, which is not supported by Metal, use uint instead')
        if i + 1 < len(fields) and fields[i + 1]['scalar'] == 'bool':
            raise ValueError(
                f'The shader parameters {f["name"]} and {fields[i + 1]["name"]} are consecutive bools, which are not supported by Metal,'
                ' use uint instead, or separate them with other parameters'
            )


def program_metadata(target: ShaderTarget, reflections: Sequence[dict[str, Any]], native: GLSLMetadata) -> dict[str, Any]:
    """
    The metadata about a program passed to the C code. It is generated from the
    slangc reflection data for every stage of the program and is backend
    neutral, using only names from the Slang source. The only target specific
    part is native_names, which maps those names to the identifiers in the
    compiled code, for targets that look up parameters by identifier.
    """
    inputs: dict[str, int] = {}
    textures: dict[str, int] = {}
    blocks: dict[str, dict[str, Any]] = {}
    # Parameter blocks are the push constant block holding the uniform
    # parameters of the program and the pipeline constant blocks. kitty sets their contents with set_params()
    # rather than via uniform buffers.
    param_blocks: dict[str, dict[str, Any]] = {}
    # Uniform blocks that are emitted as uniform blocks rather than as loose
    # uniforms by the target. For SPIR-V all of them, other than the pipeline
    # constant blocks, and the reflection data lists only those present in the
    # compiled code.
    real_blocks = set(native.uniform_struct_names)
    entry_points: dict[str, str] = {}
    # The argument table indices assigned by Slang for MSL, see MSL_PUSH_CONSTANTS_NAME
    msl_names: dict[str, str] = {}

    def msl_bindings(p: dict[str, Any]) -> dict[str, int]:
        bindings = p['bindings'] if 'bindings' in p else [p['binding']]
        return {b['kind']: b['index'] for b in bindings}

    def is_push_constants(p: dict[str, Any]) -> bool:
        if target.is_msl:
            return p['type']['elementVarLayout']['type'].get('name') == PUSH_CONSTANTS_TYPE_NAME
        return bool(p['binding']['kind'] == 'pushConstantBuffer')

    for refl in reflections:
        for p in refl['parameters']:
            t = p['type']
            match t['kind']:
                case 'constantBuffer' if is_push_constants(p):
                    if target.is_msl:
                        msl_names[MSL_PUSH_CONSTANTS_NAME] = f'buffer({msl_bindings(p)["constantBuffer"]})'
                    evl = t['elementVarLayout']
                    size = evl['binding']['size']
                    if size > PUSH_CONSTANTS_MAX_SIZE:
                        raise ValueError(f'The uniform parameters of the shader are {size} bytes, more than the maximum of {PUSH_CONSTANTS_MAX_SIZE}')
                    param_blocks['push_constants'] = {
                        'name': '',
                        'slot': -1,
                        'size': size,
                        'fields': [param_field(f['name'], f['binding']['offset'], f['type']) for f in evl['type']['fields']],
                    }
                case 'constantBuffer':
                    evl = t['elementVarLayout']
                    et = evl['type']
                    tname = et['name']
                    if target.is_msl:
                        slot = check_binding_slot(tname, None)
                        msl_names[tname] = f'buffer({msl_bindings(p)["constantBuffer"]})'
                    else:
                        slot = check_binding_slot(tname, p['binding']['index'])
                    if tname in PIPELINE_CONSTANT_BLOCKS:
                        param_blocks[tname] = {
                            'name': tname,
                            'slot': slot,
                            'size': evl['binding']['size'],
                            'fields': [param_field(f['name'], f['binding']['offset'], f['type']) for f in et['fields']],
                        }
                    elif tname in real_blocks or target.is_single_module:
                        arrays = {}
                        for f in et['fields']:
                            ft = f['type']
                            if ft['kind'] == 'array':
                                arrays[f['name']] = {'offset': f['binding']['offset'], 'stride': ft['uniformStride'], 'count': ft['elementCount']}
                        blocks[tname] = {'size': evl['binding']['size'], 'arrays': arrays, 'slot': slot}
                    # Otherwise the block is declared in an imported module but not
                    # used by this program, so it is not present in the compiled code
                case 'resource':
                    if target.is_msl:
                        textures[p['name']] = check_binding_slot(p['name'], None)
                        b = msl_bindings(p)
                        if 'shaderResource' not in b or 'samplerState' not in b:
                            raise ValueError(f'The texture {p["name"]} must be a combined texture and sampler, such as Sampler2D')
                        msl_names[p['name']] = f'texture({b["shaderResource"]}) sampler({b["samplerState"]})'
                    else:
                        textures[p['name']] = check_binding_slot(p['name'], p['binding']['index'])
                case _:
                    raise ValueError(f'Unsupported shader parameter: {p["name"]} of kind: {t["kind"]}')
        for ep in refl['entryPoints']:
            stage = ep['stage']
            # GLSL shaders always use main(), so the name is needed only for other targets
            entry_points[stage] = 'main' if target.family == 'glsl' else ep['name']
            for p in ep.get('parameters', ()):
                b = p.get('binding') or {}
                match b.get('kind'):
                    case 'varyingInput':
                        if stage == 'vertex':
                            inputs[p['name']] = b['index']
                    case 'uniform':
                        raise ValueError(
                            f'The {stage} entry point has the uniform parameter: {p["name"]}, uniform parameters must be declared'
                            ' in a push constant block, see PUSH_CONSTANTS_MAX_SIZE'
                        )
    if target.is_msl:
        for pb in param_blocks.values():
            check_msl_bools(pb['fields'])
    native_names = {k: v.partition('[')[0] for k, v in native.loose_uniforms.items()}  # ]
    native_names.update(native.uniform_struct_names)
    native_names.update(native.native_inputs)
    native_names.update(msl_names)
    return {
        'target': target.id,
        'entry_points': entry_points,
        'inputs': inputs,
        'textures': textures,
        'blocks': blocks,
        'param_blocks': [param_blocks[k] for k in sorted(param_blocks)],
        'native_names': native_names,
    }


def fixup_opengl_files(paths: Iterable[str], target: ShaderTarget, reflection_dir: str) -> None:
    "Convert the GLSL output of slangc to something that will work with OpenGL 3.1 and write the program metadata"
    metadata_map: dict[str, GLSLMetadata] = {}
    reflections: dict[str, list[dict[str, Any]]] = {}
    dest_dir = ''
    # The fragment shader must be processed before the vertex shader, which sorting ensures
    for path in sorted(paths):
        dest_dir = os.path.dirname(path)
        with open(path, 'r') as f:
            glsl_code = f.read()
        shader_name = shader_name_from_path(path)
        try:
            fixed, metadata = fixup_opengl_code(glsl_code, shader_name, metadata_map.get(shader_name), target.version)
        except Exception:
            os.unlink(path)
            raise
        write_if_changed(path, fixed)
        if shader_name in metadata_map:
            metadata_map[shader_name].merge(metadata)
        else:
            metadata_map[shader_name] = metadata
        with open(reflection_path(target, reflection_dir, path)) as f:
            reflections.setdefault(shader_name, []).append(json.load(f))
    for name, gm in metadata_map.items():
        write_if_changed(os.path.join(dest_dir, f'{name}.json'), json.dumps(program_metadata(target, reflections[name], gm), indent=2, sort_keys=True))


def write_if_changed(dest: str, text: str) -> None:
    with suppress(FileNotFoundError), open(dest) as f:
        existing = f.read()
        if existing == text:
            return
    with open(dest, 'w') as f:
        f.write(text)


# }}}


ParallelRun = Callable[[Iterable[tuple[bool, str, list[str]]]], None]


def create_specialisations(sources: dict[str, SlangFile], build_dir: str) -> Iterator[Command]:
    for _, base_build, _, _, sfile in iter_entry_point_shaders(sources, build_dir, build_dir):
        if sfile.entry_points:
            for sp in sfile.specializations:
                if not sp.variables:
                    continue
                dest = f'{base_build}{sp.filename_insert}.slang'
                payload = existing = ''
                if sp.variables:
                    lines = []
                    for key, val in sp.variables.items():
                        declaration = sfile.specializable_variables[key].rpartition('=')[0]
                        if not declaration:
                            declaration = sfile.specializable_variables[key].rstrip(';')
                        declaration = declaration.replace('extern ', 'export ', 1)
                        lines.append(f'{declaration} = {val};')
                    payload = '\n'.join(lines)
                with suppress(FileNotFoundError), open(dest) as f:
                    existing = f.read()
                if needs_build := payload != existing:
                    if payload:
                        with open(dest, 'w') as fw:
                            fw.write(payload)
                    else:
                        os.remove(dest)
                yield Command(needs_build, f'Compiling specialisation |{os.path.basename(dest)}| ...', [dest, '-o', dest + '-module'])


def compile_builtin_shaders(build_dir: str, dest_dir: str, run_slangc: ParallelRun, run_tools: ParallelRun, targets: Sequence[ShaderTarget]) -> None:
    """
    Compile the built-in shaders. run_slangc() runs commands that are slangc arguments
    and run_tools() runs commands that are command lines.
    """
    ensure_cache_dir(build_dir)
    ensure_cache_dir(dest_dir)
    src_dir = os.path.abspath('kitty/shaders')
    source_tree = get_ordered_sources_in_tree(src_dir)
    serialize_source_metadata(source_tree, dest_dir)

    # Compile IR layer by layer so each module's dependencies finish before it starts
    try:
        for layer in topological_layers(source_tree):
            layer_sources = {k: source_tree[k] for k in layer}
            run_slangc(commands_to_compile_dir_to_ir(layer_sources, src_dir, build_dir))
    finally:
        make_deps_files_relative(build_dir)
    # Create the specializations
    run_slangc(create_specialisations(source_tree, build_dir))
    # Now the shaders for the targets of the GPU drivers
    built_files: dict[ShaderTarget, list[str]] = {}
    target_commands: list[Iterator[Command]] = []
    for target in targets:
        built_files[target] = []
        if target.is_single_module:
            target_commands.append(commands_to_compile_to_module(source_tree, build_dir, dest_dir, target, built_files[target]))
        else:
            target_commands.append(commands_to_compile_to_glsl(source_tree, build_dir, dest_dir, target, built_files[target]))
    # Now run all commands
    run_slangc(chain(*target_commands))
    # Write the metadata of every target before validating any of them, as
    # outputs are only rebuilt when out of date, so metadata not written
    # because validation of another target failed would never be written.
    for target, built in built_files.items():
        if target.is_single_module:
            write_module_metadata(built, target, build_dir)
        else:
            fixup_opengl_files(built, target, build_dir)
    for target, built in built_files.items():
        cmds: list[tuple[bool, str, list[str]]] = []
        if target.is_spirv and shutil.which('spirv-val'):
            cmds = [(True, f'Validating |{os.path.basename(x)}| ...', spirv_validation_command(target, x)) for x in built]
        elif target.is_msl and metal_compiler_available():
            cmds = [(True, f'Validating |{os.path.basename(x)}| ...', msl_validation_command(target, x)) for x in built]
        elif not target.is_single_module and shutil.which('glslangValidator'):
            from kitty.shaders.validate_shaders import validation_command_for_file

            cmds = [(True, f'Validating |{os.path.basename(x)}| ...', validation_command_for_file(x)) for x in built]
        try:
            run_tools(cmds)
        except BaseException:
            # Remove the outputs that failed validation, so that they are
            # built, and validated, again by the next build
            for x in built:
                with suppress(FileNotFoundError):
                    os.remove(x)
            raise


def run_slangc_commands(cmds: Iterable[tuple[bool, str, list[str]]], verbose: bool, emphasis: Callable[[str], str]) -> None:
    "Run the commands that need building, with output like that of parallel_run() in setup.py"
    needed = [(desc, args) for needs_build, desc, args in cmds if needs_build]
    if not needed:
        return
    num, total = 0, len(needed)
    isatty = sys.stdout.isatty()

    def on_start(idx: int) -> None:
        nonlocal num
        num += 1
        desc, args = needed[idx]
        if verbose:
            print(shlex.join([kitty_slangc_exe()] + args), flush=True)
        else:
            desc = re.sub(r'\|(.+?)\|', lambda m: emphasis(m.group(1)), desc)
            if isatty:
                print(f'\r\x1b[K[{num}/{total}] {desc}', end='', flush=True)  # ]]
            else:
                print(f'[{num}/{total}] {desc}', flush=True)

    failed: tuple[str, subprocess.CompletedProcess[bytes]] | None = None
    results = slangc.run_many((slangc.Request(args) for _, args in needed), on_start=on_start)
    for idx, cp in results:
        if cp.returncode != 0:
            failed = needed[idx][0], cp
            results.close()  # waits for the running commands to complete
            break
    if not verbose:
        print(' done', flush=True)
    if failed is not None:
        desc, cp = failed
        print(re.sub(r'\|(.+?)\|', r'\1', desc), file=sys.stderr)
        print(shlex.join(cp.args), file=sys.stderr)
        sys.stderr.buffer.write(cp.stdout + cp.stderr)
        raise SystemExit(f'Compiling shaders failed with exit code: {cp.returncode}')


def main() -> None:
    try:
        slangc.version()
    except slangc.SlangcNotAvailable as e:
        raise SystemExit(str(e))
    setup = runpy.run_path('setup.py')
    verbose = 'verbose' in sys.argv
    targets = []
    for x in sys.argv:
        if x.startswith('--targets='):
            targets = [ShaderTarget.parse(t) for t in x.partition('=')[2].split(',') if t]
    if not targets:
        raise SystemExit('No shader targets specified, use --targets=')
    Command = setup['Command']
    parallel_run = setup['parallel_run']
    emphasis = setup['emphasis']

    def run_tools(cmds: Iterable[tuple[bool, str, list[str]]]) -> None:
        cmds = tuple(cmds)
        needed = []
        for needs_build, desc, cmd in cmds:
            if needs_build:
                desc = re.sub(r'\|(.+?)\|', lambda m: emphasis(m.group(1)), desc)
                needed.append(Command(desc, cmd, lambda: True))
        parallel_run(needed, verbose)

    # slangc.version() above does not check that the compiler works, so a
    # broken install is reported here
    try:
        with slangc.keep_alive():
            compile_builtin_shaders(sys.argv[-2], sys.argv[-1], partial(run_slangc_commands, verbose=verbose, emphasis=emphasis), run_tools, targets)
    except slangc.SlangcNotAvailable as e:
        raise SystemExit(str(e))


class SlangFailed(Exception):
    def __init__(self, fname: str, cp: subprocess.CompletedProcess):
        args = cp.args
        stderr = cp.stderr
        if isinstance(args, str):
            cmd = args
        else:
            cmd = shlex.join(args)
        super().__init__(f'Failed to compile {fname} with command line:\n{cmd}\nand stderr:\n{stderr.decode()}')


def key(*items: str | bytes) -> bytes:
    h = hashlib.md5(usedforsecurity=False)
    for data in items:
        if isinstance(data, str):
            data = data.encode()
        h.update(data)
    return h.hexdigest().encode()


def _expand_custom_path(name: str) -> str:
    opts: Options | None = None
    with suppress(RuntimeError):
        opts = get_options()
    return expandvars(os.path.expanduser(name), opts.env if opts else {})


def _custom_file_candidates(name: str, ext: str, search_dirs: Iterable[str]) -> Iterator[str]:
    # Exact name first, then with the extension added, so that names that
    # already have the extension or are absolute paths work as expected
    name = _expand_custom_path(name)
    names = (name,) if name.endswith(ext) else (name, name + ext)
    if os.path.isabs(name):
        yield from names
        return
    seen: set[str] = set()
    for d in search_dirs:
        if d:
            d = os.path.normpath(os.path.abspath(d))
            if d not in seen:
                seen.add(d)
                for n in names:
                    yield os.path.join(d, n)


def _read_first(candidates: Iterable[str], tried: list[str]) -> tuple[str, bytes]:
    for candidate in candidates:
        tried.append(candidate)
        try:
            with open(candidate, 'rb') as f:
                return os.path.abspath(candidate), f.read()
        except (FileNotFoundError, IsADirectoryError, NotADirectoryError):
            pass
    return '', b''


class CustomFileNotFound(FileNotFoundError):
    def __init__(self, name: str, tried: Sequence[str]):
        self.tried = tuple(tried)
        super().__init__(f'Could not find {name!r} amongst the builtins or at any of: {", ".join(self.tried)}')


def _builtin_src(reader: Callable[[str], bytes], name: str, tried: list[str]) -> bytes:
    try:
        return reader(name)
    except FileNotFoundError:
        raise CustomFileNotFound(name, tried) from None


@lru_cache(maxsize=64)
def custom_shader(name: str = '', pipeline_dir: str = '') -> tuple[str, str, bytes, bytes]:
    if not name:
        src = get_custom_shader_src('types')
        return name, '', src, key(src)

    tried: list[str] = []
    found_path, src = _read_first(_custom_file_candidates(name, '.slang', (pipeline_dir, os.path.join(config_dir, 'shaders'))), tried)
    if found_path:
        return found_path, os.path.dirname(found_path), src, key(src)
    src = _builtin_src(get_custom_shader_src, name.removesuffix('.slang'), tried)
    return name, '', src, key(src)


@lru_cache(maxsize=64)
def pipeline_definition(name: str) -> tuple[tuple[str, ...], str]:
    if name.endswith('.slang'):
        raise FileNotFoundError(f'{name} is a shader not a pipeline')
    tried: list[str] = []
    found_path, src = _read_first(
        (c for c in _custom_file_candidates(name, '.pipeline', (os.path.join(config_dir, 'shaders'),)) if c.endswith('.pipeline')), tried
    )
    if found_path:
        return tuple(src.decode().splitlines()), os.path.dirname(found_path)
    src = _builtin_src(get_custom_pipeline_src, name.removesuffix('.pipeline'), tried)
    return tuple(src.decode().splitlines()), ''


class NamedTexture(StrEnum):
    a = auto()
    b = auto()
    persist = auto()
    default = auto()


class Slot(StrEnum):
    end = auto()


def is_valid_named_texture(x: str) -> TypeGuard[NamedTexture]:
    return x in NamedTexture._value2member_map_


def is_valid_slot(x: str) -> TypeGuard[Slot]:
    return x in Slot._value2member_map_


VALID_VAR_TYPES: frozenset[str] = frozenset({'uint', 'int', 'float', 'double', 'bool'})
SHADER_ANIMATION_EVENTS: frozenset[str] = frozenset(
    {
        'pointer-left-button-press',
        'os-window-focus-in',
        'os-window-focus-out',
        'window-focus-in',
        'window-focus-out',
        'tab-change',
        'bell-in-window',
        'user-activity',
        'user-idle',
        'cursor-trail-move',
        'cursor-trail-stop',
        'command-start',
        'command-finish',
        'alternate-screen-enter',
        'alternate-screen-exit',
        'progress-start',
        'progress-stop',
    }
)


def is_valid_animation_event(name: str) -> bool:
    if name.startswith(USER_ANIMATION_EVENT_PREFIX):
        return is_valid_user_animation_event_name(name[len(USER_ANIMATION_EVENT_PREFIX) :])
    return name in SHADER_ANIMATION_EVENTS


def parse_animation_events(raw: str) -> tuple[str, ...]:
    events = raw.split('|')
    for e in events:
        if not is_valid_animation_event(e):
            if e.startswith(USER_ANIMATION_EVENT_PREFIX):
                raise ValueError(
                    f'{e!r} is not a valid user event name, the part after {USER_ANIMATION_EVENT_PREFIX} must be at most'
                    f' {MAX_SHADER_ANIM_USER_EVENT_NAME_LEN} letters, digits, underscores, hyphens or periods'
                )
            raise ValueError(
                f'{e!r} is not a valid animation event name; valid names: {", ".join(sorted(SHADER_ANIMATION_EVENTS))}'
                f' or {USER_ANIMATION_EVENT_PREFIX}<name> for events sent by the shader_event action'
            )
    return tuple(events)


def parse_css_animation_curve(spec: str) -> EasingFunction:
    _NAMED: dict[str, tuple[str, str]] = {
        'ease-in-out': ('cubic-bezier', '0.42, 0, 0.58, 1'),
        'linear': ('cubic-bezier', '0, 0, 1, 1'),
        'ease': ('cubic-bezier', '0.25, 0.1, 0.25, 1'),
        'ease-out': ('cubic-bezier', '0, 0, 0.58, 1'),
        'ease-in': ('cubic-bezier', '0.42, 0, 1, 1'),
        'step-start': ('steps', '1, start'),
        'step-end': ('steps', '1, end'),
    }

    def make(func_name: str, params: str) -> EasingFunction:
        if func_name == 'cubic-bezier':
            return EasingFunction.cubic_bezier(params)
        if func_name == 'linear':
            return EasingFunction.linear(params)
        if func_name == 'steps':
            return EasingFunction.steps(params)
        raise ValueError(f'{func_name!r} is not a valid easing function type')

    spec = spec.strip()
    if spec in _NAMED:
        return make(*_NAMED[spec])
    m = re.match(r'^([-a-zA-Z]+)\(([^)]+)\)$', spec)
    if m:
        return make(m.group(1), m.group(2))
    raise ValueError(f'{spec!r} is not a recognized CSS animation curve')


@run_once
def identifiers_pat() -> re.Pattern[str]:
    return re.compile(r'^[A-Za-z_][A-Za-z0-9_]*$')


def parse_var_directive(parts: list[str]) -> tuple[str, str, str]:
    if len(parts) < 4:
        raise ValueError('var directive requires: var <type> <name> [=] <value>')
    var_type = parts[1]
    q = var_type[:-1] if var_type and var_type[-1] in '234' else var_type
    if q not in VALID_VAR_TYPES:
        raise ValueError(f'var type {var_type!r} must be one of: {", ".join(sorted(VALID_VAR_TYPES))}')
    var_name = parts[2]
    if not identifiers_pat().match(var_name):
        raise ValueError(f'var name {var_name!r} is not a valid identifier')
    if parts[3] == '=':
        if len(parts) < 5:
            raise ValueError('var directive missing value after =')
        value = ' '.join(parts[4:])
    else:
        value = ' '.join(parts[3:])
    return var_type, var_name, value.rstrip(';')


def apply_pipeline_specializations(src: bytes, merged_vars: dict[str, tuple[str, str]]) -> bytes:
    if not merged_vars:
        return src
    text = src.decode()
    # Replace: static const <any_type> <name> = <default>; → static const <type> <name> = <value>;
    replacements = sorted(
        (v.type_start, v.end, f'{merged_vars[v.name][0]} {v.name} = {merged_vars[v.name][1]}')
        for v in parse_slang_declarations(text).variables
        if v.name in merged_vars and {'static', 'const'} <= v.modifiers and 'extern' not in v.modifiers
    )
    for start, end, replacement in reversed(replacements):
        text = text[:start] + replacement + text[end:]
    return text.encode()


class Group(TypedDict):
    pipeline_dir: str  # directory used to resolve shader names for this group
    viewport_pos: tuple[float, float]
    viewport_size: tuple[float, float]
    output_texture: NamedTexture
    shaders: tuple[str, ...]
    vars: dict[str, tuple[str, str]]
    animation_start: tuple[str, ...]  # empty = no animation
    animation_toggle: tuple[str, ...]  # events that start the animation if stopped and stop it if running
    animation_curve: EasingFunction  # parsed easing curve
    animation_step: int  # nanoseconds between animation samples
    animation_end_events: tuple[str, ...]  # events that stop the animation
    animation_end_duration: int  # nanoseconds; 0 = no time limit, negative = use cursor_stop_blinking_after
    animation_duration: int  # nanoseconds for animation_progress to reach one; negative = same as animation_end_duration
    animation_reverse: int  # nanoseconds to play the animation in reverse when stopped; 0 = no, negative = same as animation_duration
    animation_loops: int  # times to play the animation forwards and in reverse, only used with animation_reverse
    attached: bool  # if True, this group is always active when the previous group is active


class Pipeline(TypedDict):
    slot: Slot
    textures: tuple[NamedTexture, ...]
    groups: tuple[Group, ...]
    vars: dict[str, tuple[str, str]]
    pipeline_dir: str


@run_once
def trailing_comment_pat() -> re.Pattern[str]:
    return re.compile(r'\s#.*')


def parse_pipeline_definition(lines: Iterable[str], pipeline_name: str, pipeline_dir: str = '') -> Pipeline:
    slot = Slot.end
    textures: tuple[NamedTexture, ...] = ()
    groups: list[Group] = []
    current_group: Group | None = None
    pipeline_vars: dict[str, tuple[str, str]] = {}
    has_animation_stop = False

    def unit_float(x: str) -> float:
        return max(0, min(float(x), 1))

    def commit_group() -> None:
        nonlocal current_group
        if current_group is not None:
            if current_group['animation_toggle'] and not current_group['animation_start'] and not has_animation_stop:
                # A group turned on and off by toggling should stay on until toggled off
                current_group['animation_end_duration'] = 0
            if current_group['animation_loops'] > 1 and not current_group['animation_reverse']:
                raise ValueError('animation_loops can only be used together with animation_reverse')
            groups.append(current_group)
            current_group = None

    def init_group(*shaders: str) -> Group:
        return {
            'pipeline_dir': pipeline_dir,
            'viewport_pos': (0, 0),
            'viewport_size': (1, 1),
            'output_texture': NamedTexture.default,
            'shaders': shaders,
            'vars': {},
            'animation_start': (),
            'animation_toggle': (),
            'animation_curve': EasingFunction(),
            'animation_step': ANIMATION_SAMPLE_WAIT,
            'animation_end_events': (),
            'animation_end_duration': -1,
            'animation_duration': -1,
            'animation_reverse': 0,
            'animation_loops': 1,
            'attached': False,
        }

    for line in lines:
        # A # at the start of the line or preceded by whitespace starts a comment
        line = trailing_comment_pat().sub('', line).strip()
        if not line or line.startswith('#'):
            continue
        parts = line.split()
        if current_group is None:
            match parts[0]:
                case 'slot':
                    if not is_valid_slot(parts[1]):
                        raise ValueError(f'slot {parts[1]} is not valid')
                    slot = parts[1]
                case 'textures':
                    textures = tuple(map(NamedTexture, parts[1:]))
                case 'startgroup':
                    commit_group()
                    current_group = init_group()
                    has_animation_stop = False
                case 'var':
                    var_type, var_name, value = parse_var_directive(parts)
                    pipeline_vars[var_name] = (var_type, value)
                case _:
                    raise ValueError(f'Unknown key {parts[0]}')
        else:
            match parts[0]:
                case 'viewport_pos':
                    current_group['viewport_pos'] = unit_float(parts[1]), unit_float(parts[1 if len(parts) < 3 else 2])
                case 'viewport_size':
                    current_group['viewport_size'] = unit_float(parts[1]), unit_float(parts[1 if len(parts) < 3 else 2])
                case 'output_texture':
                    if not is_valid_named_texture(parts[1]):
                        raise ValueError(f'output_texture {parts[1]} does not appear in textures')
                    current_group['output_texture'] = parts[1]
                case 'shaders':
                    current_group['shaders'] += tuple(parts[1:])
                case 'var':
                    var_type, var_name, value = parse_var_directive(parts)
                    current_group['vars'][var_name] = (var_type, value)
                case 'animation_start':
                    val = ''.join(parts[1:]) if len(parts) > 1 else 'none'
                    current_group['animation_start'] = () if val == 'none' else parse_animation_events(val)
                case 'animation_toggle':
                    val = ''.join(parts[1:]) if len(parts) > 1 else 'none'
                    current_group['animation_toggle'] = () if val == 'none' else parse_animation_events(val)
                case 'animation_curve':
                    if len(parts) < 2:
                        raise ValueError('animation_curve requires a CSS curve name')
                    current_group['animation_curve'] = parse_css_animation_curve(' '.join(parts[1:]))
                case 'animation_step':
                    if len(parts) < 2:
                        raise ValueError('animation_step requires a millisecond value')
                    step_ms = int(parts[1])
                    if step_ms < 0:
                        raise ValueError(f'animation_step must be non-negative, not: {step_ms}')
                    current_group['animation_step'] = step_ms * 1_000_000
                case 'animation_stop':
                    has_animation_stop = True
                    val = ''.join(parts[1:]) if len(parts) > 1 else 'never'
                    if val == 'never':
                        current_group['animation_end_events'] = ()
                        current_group['animation_end_duration'] = 0
                    else:
                        end_events: list[str] = []
                        end_duration: int = 0
                        for token in val.split('|'):
                            try:
                                end_duration = int(token) * 1_000_000
                            except ValueError:
                                end_events.extend(parse_animation_events(token))
                        current_group['animation_end_events'] = tuple(end_events)
                        current_group['animation_end_duration'] = end_duration
                case 'animation_duration':
                    if len(parts) < 2:
                        raise ValueError('animation_duration requires a millisecond value')
                    duration_ms = int(parts[1])
                    if duration_ms < 0:
                        raise ValueError(f'animation_duration must be non-negative, not: {duration_ms}')
                    current_group['animation_duration'] = duration_ms * 1_000_000
                case 'animation_reverse':
                    val = parts[1] if len(parts) > 1 else 'yes'
                    match val:
                        case 'yes':
                            current_group['animation_reverse'] = -1
                        case 'no':
                            current_group['animation_reverse'] = 0
                        case _:
                            try:
                                reverse_ms = int(val)
                            except ValueError:
                                reverse_ms = -1
                            if reverse_ms < 0:
                                raise ValueError(f'animation_reverse must be yes, no or a non-negative number of milliseconds, not: {val}')
                            current_group['animation_reverse'] = reverse_ms * 1_000_000
                case 'animation_loops':
                    if len(parts) < 2:
                        raise ValueError('animation_loops requires a number')
                    loops = int(parts[1])
                    if not 1 <= loops < 2**31:
                        raise ValueError(f'animation_loops must be a positive number, not: {loops}')
                    current_group['animation_loops'] = loops
                case 'attach':
                    current_group['attached'] = True
                case 'endgroup':
                    commit_group()
                case _:
                    raise ValueError(f'Unknown key {parts[0]}')
    if current_group is not None:
        raise ValueError('Unclosed group present')
    groups = groups or [init_group(pipeline_name)]
    if len(groups) > MAX_CUSTOM_SHADER_GROUPS:
        raise ValueError(f'Pipeline {pipeline_name!r} has {len(groups)} groups but the maximum is {MAX_CUSTOM_SHADER_GROUPS}')
    if groups[0]['attached']:
        raise ValueError('The first group in a pipeline cannot use attach (no previous group to attach to)')
    if groups[-1]['output_texture'] is not NamedTexture.default:
        raise ValueError('The final group cannot output to a named texture')
    if groups[-1]['viewport_pos'] != (0, 0) or groups[-1]['viewport_size'] != (1, 1):
        raise ValueError('The final group must not specify a viewport')
    check_user_animation_events(groups, f'Pipeline {pipeline_name!r}')

    return {'slot': slot, 'textures': textures, 'groups': tuple(groups), 'vars': pipeline_vars, 'pipeline_dir': pipeline_dir}


@lru_cache(maxsize=32)
def parse_pipeline(name: str) -> Pipeline:
    lines, pipeline_dir = pipeline_definition(name)
    return parse_pipeline_definition(lines, name, pipeline_dir)


def user_animation_events(groups: Iterable[Group]) -> tuple[str, ...]:
    "The names, without the user: prefix, of all user events used by groups, in order of first use"
    ans: dict[str, None] = {}
    for g in groups:
        for e in chain(g['animation_start'], g['animation_toggle'], g['animation_end_events']):
            if e.startswith(USER_ANIMATION_EVENT_PREFIX):
                ans[e[len(USER_ANIMATION_EVENT_PREFIX) :]] = None
    return tuple(ans)


def check_user_animation_events(groups: Iterable[Group], what: str) -> None:
    if (n := len(user_animation_events(groups))) > MAX_SHADER_ANIM_USER_EVENTS:
        raise ValueError(f'{what} uses {n} user events but the maximum is {MAX_SHADER_ANIM_USER_EVENTS}')


def merge_pipelines(pipelines: list[Pipeline]) -> Pipeline:
    if len(pipelines) == 1:
        return pipelines[0]
    slot = pipelines[0]['slot']
    for p in pipelines[1:]:
        if p['slot'] != slot:
            raise ValueError(f'Cannot chain pipelines with different slots: {slot!r} vs {p["slot"]!r}')
    seen_textures: set[NamedTexture] = set()
    merged_textures: list[NamedTexture] = []
    for p in pipelines:
        for t in p['textures']:
            if t not in seen_textures:
                seen_textures.add(t)
                merged_textures.append(t)
    all_groups: list[Group] = []
    for p in pipelines:
        all_groups.extend(p['groups'])
    if len(all_groups) > MAX_CUSTOM_SHADER_GROUPS:
        raise ValueError(f'Chained pipelines have {len(all_groups)} groups combined but the maximum is {MAX_CUSTOM_SHADER_GROUPS}')
    if all_groups[-1]['output_texture'] is not NamedTexture.default:
        raise ValueError('The final group of the last pipeline cannot output to a named texture')
    if all_groups[-1]['viewport_pos'] != (0, 0) or all_groups[-1]['viewport_size'] != (1, 1):
        raise ValueError('The final group of the last pipeline must not specify a viewport')
    check_user_animation_events(all_groups, 'Chained pipelines')
    merged_vars: dict[str, tuple[str, str]] = {}
    for p in pipelines:
        merged_vars.update(p['vars'])
    return {
        'slot': slot,
        'textures': tuple(merged_textures),
        'groups': tuple(all_groups),
        'vars': merged_vars,
        'pipeline_dir': pipelines[0]['pipeline_dir'],
    }


def group_has_own_animation(group: Group) -> bool:
    "Whether the group is turned on and off by events of its own"
    return bool(group['animation_start'] or group['animation_toggle'])


def group_moves_content(group: Group) -> bool:
    """Whether whatever the shaders in a group do to the content is visible on
    the whole screen for as long as the group is active, which is either always
    or until an event turns the group off, as opposed to a transient effect that
    lasts for a fixed duration"""
    return (
        not group['attached']
        and group['output_texture'] is NamedTexture.default
        and group['viewport_pos'] == (0, 0)
        and group['viewport_size'] == (1, 1)
        and (not group_has_own_animation(group) or group['animation_end_duration'] == 0)
    )


def pointer_map_shaders(pipeline: Pipeline, defines_pointer_map: Callable[[int, int], bool]) -> tuple[tuple[int, int], ...]:
    """The (group, shader) indices of the shaders whose pointer_map() decides
    where pointer events land, in the order they must be applied. Only groups
    that draw to the whole screen and are active either always or until an
    event turns them off move content for any length of time, so only they
    count. The last shader to run decides what is
    visible at a given position, so it is applied first. defines_pointer_map()
    is called with the (group, shader) indices of the shaders that count."""
    ans: list[tuple[int, int]] = []
    for g_idx, group in enumerate(pipeline['groups']):
        if group_moves_content(group):
            ans.extend((g_idx, s_idx) for s_idx in range(len(group['shaders'])) if defines_pointer_map(g_idx, s_idx))
    return tuple(reversed(ans))


def defines_pointer_map(query: SlangShaderQuery) -> bool:
    if (func := query.function('pointer_map')) is None or not func.has_body:
        return False
    if 'public' not in func.modifiers:
        raise ValueError(f'The pointer_map() function in the shader {query.name} must be declared public')
    if not func.returns('float2', 'vector<float,2>'):
        raise ValueError(f'The pointer_map() function in the shader {query.name} must return float2 not {func.return_type}')
    return True


class PipelineIR(NamedTuple):
    import_dirs: tuple[str, ...]
    module_path: str
    pointer_map_shaders: tuple[tuple[int, int], ...]
    types_module_path: str  # the kitty_custom_shader_types module


def build_custom_shader_pipeline_ir(pipeline: Pipeline, cache_dir: str, invocation_tracker: set[tuple[str, ...]]) -> PipelineIR:
    slot = pipeline['slot']
    slot_module_name = f'{slot.replace("-", "_")}'
    cache_dir = os.path.join(cache_dir, 'c')
    ensure_cache_dir(cache_dir)
    slot_dir = os.path.join(cache_dir, slot)
    libdir = os.path.join(cache_dir, 'lib')
    import_dirs = [slot_dir, libdir]
    bc = ['-warnings-as-errors', 'all', '-lang', 'slang', '-I', libdir]
    _, _, ct_shader, ct_key = custom_shader()
    os.makedirs(libdir, exist_ok=True)
    os.makedirs(slot_dir, exist_ok=True)
    cache_ok = False
    mtime = 0
    types_rebuilt = False

    def entry_point(g_idx: int, s_idx: int, name: str = 'fragment_main') -> str:
        return f'{name}_{g_idx}_{s_idx}'

    j = partial(os.path.join, libdir)
    types_module = j('kitty-custom-shader-types.slang-module')
    with suppress(FileNotFoundError), open(j('ct.key'), 'rb') as f:
        cache_ok = f.read() == ct_key
        mtime = max(mtime, os.fstat(f.fileno()).st_mtime_ns)
    if not cache_ok:
        cmd = bc + ['-module-name', 'kitty_custom_shader_types', '-o', types_module, '--', '-']
        invocation_tracker.add(tuple(cmd))
        cp = slangc.run(cmd, input=ct_shader)
        if cp.returncode != 0:
            raise SlangFailed('custom-types.slang', cp)
        ct_key_path = j('ct.key')
        with open(ct_key_path, 'wb') as f:
            f.write(ct_key)
        mtime = max(mtime, os.stat(ct_key_path).st_mtime_ns)
        types_rebuilt = True

    slot_key_parts: list[str | bytes] = [json.dumps(pipeline, sort_keys=True), get_custom_shader_src('pipeline'), str(POINTER_MAP_SIZE)]

    for group in pipeline['groups']:
        for name in group['shaders']:
            _path, import_dir, _src, content_key = custom_shader(name, group['pipeline_dir'])
            if import_dir and import_dir not in import_dirs:
                import_dirs.append(import_dir)
            slot_key_parts.append(content_key)
    slot_key = key(*slot_key_parts)
    slot_key_file = os.path.join(slot_dir, 'inputs.key')
    # What was learned about the shaders when building, needed to use the module
    slot_info_file = os.path.join(slot_dir, 'info.json')
    ans = os.path.join(slot_dir, f'{slot}.slang-module')
    if not types_rebuilt:
        with suppress(FileNotFoundError), open(slot_key_file, 'rb') as f:
            if f.read() == slot_key:
                with suppress(OSError, ValueError, KeyError, TypeError), open(slot_info_file) as f:
                    info = json.load(f)
                    pm = tuple((int(g), int(s)) for g, s in info['pointer_map_shaders'])
                    return PipelineIR(tuple(import_dirs), ans, pm, types_module)

    j = partial(os.path.join, slot_dir)
    imports = []
    queries: dict[tuple[int, int], SlangShaderQuery] = {}
    for g_idx, group in enumerate(pipeline['groups']):
        merged_vars = pipeline['vars'].copy()
        merged_vars.update(group['vars'])
        for s_idx, name in enumerate(group['shaders']):
            _path, import_dir, src, _content_key = custom_shader(name, group['pipeline_dir'])
            if import_dir and import_dir not in import_dirs:
                import_dirs.append(import_dir)
            src = apply_pipeline_specializations(src, merged_vars)
            queries[(g_idx, s_idx)] = SlangShaderQuery(src, name, (import_dir,) if import_dir else (), invocation_tracker)
            modname = f'm_{g_idx}_{s_idx}'
            imports.append(modname)
            module_file = j(f'{modname}.slang-module')
            inc = ['-I', import_dir] if import_dir else []
            defines = [f'-D{func}={entry_point(g_idx, s_idx, func)}' for func in ('fragment_main', 'pointer_map')]
            cmd = bc + inc + defines + ['-module-name', modname, '-o', module_file, '--', '-']
            invocation_tracker.add(tuple(cmd))
            cp = slangc.run(cmd, input=src)
            if cp.returncode != 0:
                raise SlangFailed(name, cp)
            mtime = max(mtime, os.stat(module_file).st_mtime_ns)
    # Generate group-branched PIPELINE code.
    # sRGB conversion is emitted in every group's branch, gated on the convert_to_srgb
    # parameter. The C caller sets it to true only for the last active group so that
    # inactive animated groups do not cause an extra blit draw call.
    pipeline_parts: list[str] = []
    for g_idx, group in enumerate(pipeline['groups']):
        calls = '\n'.join(f'        color = {entry_point(g_idx, i)}(color, t, csd);' for i in range(len(group['shaders'])))
        calls += '\n        if (convert_to_srgb) color = float4(linear2srgb(color.rgb), color.a);'
        prefix = '} else ' if g_idx else ''
        pipeline_parts.append(f'    {prefix}if (group == {g_idx}) {{\n{calls}')
    pipeline_parts.append('    }')
    pipeline_code = '\n'.join(pipeline_parts)

    mod_src = get_custom_shader_src('pipeline').decode()
    mod_src = mod_src.replace('// IMPORTS', '\n'.join(f'import {imp};' for imp in imports), 1)
    mod_src = mod_src.replace('// PIPELINE', pipeline_code, 1)
    pm = pointer_map_shaders(pipeline, lambda g, s: defines_pointer_map(queries[(g, s)]))

    def pointer_map_call(g: int, s: int) -> str:
        call = f'pos = {entry_point(g, s, "pointer_map")}(pos, csd);'
        if group_has_own_animation(pipeline['groups'][g]):
            # Applies only while the group is active
            call = f'if ((active_groups & {1 << g}u) != 0u) {call}'
        return call

    pointer_map_code = '\n    '.join(pointer_map_call(g, s) for g, s in pm)
    mod_src = mod_src.replace('// POINTER_MAP', pointer_map_code, 1)
    # subprocess.run(['bat', '-P', '-l', 'cpp'], input=mod_src.encode())

    with tempfile.TemporaryDirectory() as tdir:
        for x in import_dirs:
            inc.extend(('-I', x))
        cmd = bc + inc + [f'-DPOINTER_MAP_SIZE={POINTER_MAP_SIZE}', '-module-name', slot_module_name, '-o', ans, '--', '-']
        invocation_tracker.add(tuple(cmd))
        cp = slangc.run(cmd, cwd=tdir, input=mod_src.encode())
        if cp.returncode != 0:
            raise SlangFailed(f'{slot}.slang', cp)

    with open(slot_info_file, 'w') as f:
        json.dump({'pointer_map_shaders': pm}, f)
    with open(slot_key_file, 'wb') as f:
        f.write(slot_key)
    return PipelineIR(tuple(import_dirs), ans, pm, types_module)


def vertex_entry_point(vertex_main: str) -> str:
    # The vertex shader entry point of custom shader pipelines. vertex_main
    # must evaluate to the output of kitty_blit_vertex() from types.slang.
    return """
struct VertexOutput {
    float2 texcoord : TEXCOORD;
    float4 position : SV_Position;
};

[shader("vertex")]
VertexOutput vmain_wrap(uint vertex_id : SV_VertexID) {
    float4 c = VERTEX_MAIN;
    return {float2(c[0], c[1]), float4(c[2], c[3], 0, 1)};
}
""".replace('VERTEX_MAIN', vertex_main)


def module_wrapper_for_slot(slot: str) -> bytes:
    return (
        """
#language slang 2026
import MODULE;
""".replace('MODULE', slot.replace('-', '_'))
        + vertex_entry_point('pipeline_vertex_main(vertex_id)')
        + """
// The uniform parameters of the program, see PUSH_CONSTANTS_MAX_SIZE in slang.py
struct Params {
    int group;
    float4 viewport;
    float animation_progress;
    bool convert_to_srgb;
    uint active_groups;
};
[[vk::push_constant]]
ConstantBuffer<Params> uniforms;

[shader("fragment")]
float4 fmain_wrap(float2 texcoord : TEXCOORD) : SV_Target {
    return pipeline_fragment_main(
        texcoord, uniforms.group, uniforms.viewport, uniforms.animation_progress, uniforms.convert_to_srgb, uniforms.active_groups);
}
"""
    ).encode()


def custom_vertex_wrapper() -> bytes:
    # Standalone vertex shader for two-stage targets (GLSL). It depends only on
    # kitty_custom_shader_types so compiling it does not load the pipeline module
    # and its custom shaders, and the compiled output can be reused across pipelines.
    # csd must be declared exactly as in pipeline.slang, its binding slot is
    # verified against SHADER_BINDING_SLOTS when generating the program metadata.
    return (
        """
#language slang 2026
import kitty_custom_shader_types;

[[vk::binding(10)]]
ConstantBuffer<KittyCustomShaderData> csd; // binding slots: see SHADER_BINDING_SLOTS in slang.py
"""
        + vertex_entry_point('kitty_blit_vertex(vertex_id, csd.src_rect, csd.dest_rect)')
    ).encode()


def rebuild_if_stale(marker: str, inputs_mtime: float, rebuild: Callable[[], None]) -> bool:
    """
    Call rebuild() if marker is older than inputs_mtime. rebuild() must (re)write
    marker, which it may do only if changed, so marker is touched afterwards,
    otherwise a rebuild that leaves it unchanged would be repeated every time.
    """
    if inputs_mtime <= safe_mtime(marker):
        return False
    rebuild()
    os.utime(marker)
    return True


def build_custom_shader_pipeline(
    pipeline: Pipeline, target: ShaderTarget, cache_dir: str = '', invocation_tracker: set[tuple[str, ...]] | None = None
) -> tuple[str | bytes, str | bytes, dict[str, Any]]:
    """
    Build the program for a custom shader pipeline, for the specified shader
    target. Returns the vertex and fragment shaders, which are the same module
    for SPIR-V and MSL, and the program metadata.
    """
    import kitty.constants as kc

    cache_dir = os.path.join(cache_dir or kc.cache_dir(), 'shaders')
    os.makedirs(cache_dir, exist_ok=True)
    if invocation_tracker is None:
        invocation_tracker = set()

    def run(cmds: Sequence[tuple[str, list[str]]], src: bytes) -> None:
        for name, cmd in cmds:
            invocation_tracker.add(tuple(cmd))
            cp = slangc.run(cmd, input=src)
            if cp.returncode != 0:
                raise SlangFailed(name, cp)

    # The several compiles needed to build a pipeline share a compiler server
    with slangc.keep_alive(), lock_with_file(os.path.join(cache_dir, 'lock')):
        pipeline_ir = build_custom_shader_pipeline_ir(pipeline, cache_dir, invocation_tracker)
        import_dirs, slang_module_path = pipeline_ir.import_dirs, pipeline_ir.module_path
        out_dir = os.path.join(os.path.dirname(os.path.dirname(slang_module_path)), target.id)
        os.makedirs(out_dir, exist_ok=True)
        os.makedirs(os.path.join(out_dir, target.id), exist_ok=True)
        module_mtime = safe_mtime(slang_module_path)
        slot = pipeline['slot']
        metadata = os.path.join(out_dir, f'{slot}.json')
        inc = []
        for x in import_dirs:
            inc.extend(('-I', x))
        base_cmd = ['-warnings-as-errors', 'all', '-line-directive-mode', 'none', '-lang', 'slang'] + target.slangc_args
        cmd = inc + base_cmd
        src = module_wrapper_for_slot(slot)
        if target.is_single_module:
            # A single module containing both entry points
            mname = f'{slot}{target.module_extension}'
            module = os.path.join(out_dir, mname)

            def build_module() -> None:
                run(((mname, cmd + ['-o', module, '-reflection-json', reflection_path(target, out_dir, module), '--', '-']),), src)
                write_module_metadata((module,), target, out_dir)

            rebuild_if_stale(metadata, module_mtime, build_module)
            vcode: str | bytes
            if target.is_msl:
                with open(module) as tf:
                    vcode = tf.read()
            else:
                with open(module, 'rb') as sf:
                    vcode = sf.read()
            fcode = vcode
        else:
            vertex = os.path.join(out_dir, f'{slot}.vert.glsl')
            fragment = os.path.join(out_dir, f'{slot}.frag.glsl')

            def build_stages() -> None:
                vrefl, frefl = reflection_path(target, out_dir, vertex), reflection_path(target, out_dir, fragment)
                # The vertex shader does not depend on the pipeline, so it is compiled once per
                # target and reused. The key file is written only after a successful compile.
                raw_vertex = os.path.join(out_dir, target.id, '_custom_vertex.vert.glsl')
                raw_vrefl = reflection_path(target, out_dir, raw_vertex)
                raw_key_file = raw_vertex + '.key'
                vsrc = custom_vertex_wrapper()
                raw_key = key(custom_shader()[3], vsrc, *base_cmd)
                existing_key = b''
                with suppress(FileNotFoundError), open(raw_key_file, 'rb') as kf:
                    existing_key = kf.read()
                if existing_key != raw_key:
                    with suppress(FileNotFoundError):
                        os.remove(raw_key_file)
                    vcmd = (
                        ['-I', os.path.dirname(pipeline_ir.types_module_path)]
                        + base_cmd
                        + ['-stage', 'vertex', '-entry', 'vmain_wrap', '-o', raw_vertex, '-reflection-json', raw_vrefl, '--', '-']
                    )
                    run((('_custom_vertex.vert.glsl', vcmd),), vsrc)
                    with open(raw_key_file, 'wb') as kf:
                        kf.write(raw_key)
                shutil.copyfile(raw_vertex, vertex)
                shutil.copyfile(raw_vrefl, vrefl)
                fcmd = cmd + ['-stage', 'fragment', '-entry', 'fmain_wrap', '-o', fragment, '-reflection-json', frefl, '--', '-']
                run(((f'{slot}.frag.glsl', fcmd),), src)
                fixup_opengl_files((fragment, vertex), target, out_dir)

            rebuild_if_stale(metadata, module_mtime, build_stages)
            with open(vertex) as vf, open(fragment) as ff:
                vcode, fcode = vf.read(), ff.read()
        with open(metadata) as mf:
            m = json.load(mf)
        m['pipeline'] = pipeline
        m['has_pointer_map'] = bool(pipeline_ir.pointer_map_shaders)
        m['pointer_map_groups'] = sorted({g for g, _ in pipeline_ir.pointer_map_shaders})
        return vcode, fcode, m


def clear_caches() -> None:
    custom_shader.cache_clear()
    pipeline_definition.cache_clear()
    parse_pipeline.cache_clear()
    load_shader_programs.force_recompile_of_custom_shaders = True


def test_slang_build() -> None:
    exe = kitty_slangc_exe()
    if not os.access(exe, os.X_OK):
        raise AssertionError(f'The shader slang compiler ({exe}) does not exist')
    # The built-in shaders are compiled for the shader target of every GPU driver in the build
    targets = [x for x in os.listdir(shaders_dir) if os.path.isfile(os.path.join(shaders_dir, x, 'graphics.json'))]
    if not targets:
        raise AssertionError(f'The compiled graphics shader does not exist for any shader target in {shaders_dir}')
    if not get_shader_src('graphics'):
        raise AssertionError('Could not load graphics.slang shader source')
    src = b"""
#language slang 2026
[shader("vertex")]
float4 main(uint vertex_id : SV_VertexID) : SV_Position { return float4(vertex_id, 1, 0, 1); }
"""
    with tempfile.TemporaryDirectory() as tdir:
        dest = os.path.join(tdir, 'main.glsl')
        cp = slangc.run('-lang slang -entry main -stage vertex -target glsl -o'.split() + [dest, '--', '-'], input=src)
        if cp.returncode != 0:
            raise AssertionError(f'Test compile of shader to GLSL failed with returncode: {cp.returncode} and stderr: {cp.stderr.decode()}')
        with open(dest) as f:
            if 'gl_Position' not in f.read():
                raise AssertionError('Test compile of shader to GLSL did not produce a vertex shader')


if __name__ == '__main__':
    main()
