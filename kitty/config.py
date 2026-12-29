#!/usr/bin/env python
# License: GPL v3 Copyright: 2016, Kovid Goyal <kovid at kovidgoyal.net>

import json
import os
from collections.abc import Callable, Generator, Iterable
from contextlib import contextmanager, suppress
from functools import partial
from typing import Any

from .conf.utils import BadLine, parse_config_base
from .conf.utils import load_config as _load_config
from .constants import cache_dir, defconf
from .domains_conf import load_domains_conf
from .options.types import Options, defaults, option_names
from .options.utils import KeyboardMode, KeyboardModeMap, KeyDefinition, MapType, MouseMap, MouseMapping, build_action_aliases
from .typing_compat import TypedDict
from .utils import log_error


def option_names_for_completion() -> tuple[str, ...]:
    return option_names


def atomic_save(data: bytes, path: str) -> None:
    import shutil
    import tempfile

    path = os.path.realpath(path)
    fd, p = tempfile.mkstemp(dir=os.path.dirname(path), suffix='.tmp')
    try:
        with os.fdopen(fd, 'wb') as f:
            f.write(data)
        with suppress(FileNotFoundError):
            shutil.copystat(path, p)
        os.utime(p)
        os.replace(p, path)
    finally:
        try:
            os.remove(p)
        except FileNotFoundError:
            pass
        except Exception as err:
            log_error(f'Failed to delete temp file {p} for atomic save with error: {err}')


@contextmanager
def cached_values_for(name: str) -> Generator[dict[str, Any], None, None]:
    cached_path = os.path.join(cache_dir(), f'{name}.json')
    cached_values: dict[str, Any] = {}
    try:
        with open(cached_path, 'rb') as f:
            cached_values.update(json.loads(f.read().decode('utf-8')))
    except FileNotFoundError:
        pass
    except Exception as err:
        log_error(f'Failed to load cached in {name} values with error: {err}')

    yield cached_values

    try:
        data = json.dumps(cached_values).encode('utf-8')
        atomic_save(data, cached_path)
    except Exception as err:
        log_error(f'Failed to save cached values with error: {err}')


def commented_out_default_config() -> str:
    from .options.definition import definition

    return '\n'.join(definition.as_conf(commented=True))


def prepare_config_file_for_editing() -> str:
    if not os.path.exists(defconf):
        d = os.path.dirname(defconf)
        with suppress(FileExistsError):
            os.makedirs(d)
        with open(defconf, 'w', encoding='utf-8') as f:
            f.write(commented_out_default_config())
    return defconf


def finalize_keys(opts: Options, accumulate_bad_lines: list[BadLine] | None = None) -> None:
    defns: list[KeyDefinition] = []
    for d in opts.map:
        if d is None:  # clear_all_shortcuts
            defns = []
        else:
            try:
                defns.append(d.resolve_and_copy(opts.kitty_mod))
            except Exception as err:
                if accumulate_bad_lines is None:
                    log_error(f'Ignoring map with invalid action: {d.definition}. Error: {err}')
                else:
                    accumulate_bad_lines.append(BadLine(d.definition_location.number, d.definition_location.line, err, d.definition_location.file))

    modes: KeyboardModeMap = {'': KeyboardMode()}

    for defn in defns:
        if defn.options.new_mode:
            modes[defn.options.new_mode] = nm = KeyboardMode(defn.options.new_mode)
            nm.on_unknown = defn.options.on_unknown
            nm.on_action = defn.options.on_action
            nm.timeout = defn.options.timeout if defn.options.timeout is not None else opts.map_timeout
            defn.definition = f'push_keyboard_mode {defn.options.new_mode}'
        try:
            m = modes[defn.options.mode]
        except KeyError:
            kerr = f'The keyboard mode {defn.options.mode} is unknown, ignoring the mapping'
            if accumulate_bad_lines is None:
                log_error(kerr)
            else:
                dl = defn.definition_location
                accumulate_bad_lines.append(BadLine(dl.number, dl.line, KeyError(kerr), dl.file))
            continue
        items = m.keymap[defn.trigger]
        if defn.is_sequence:
            items = m.keymap[defn.trigger] = [kd for kd in items if defn.rest != kd.rest or defn.options.when_focus_on != kd.options.when_focus_on]
        items.append(defn)
    opts.keyboard_modes = modes


def finalize_mouse_mappings(opts: Options, accumulate_bad_lines: list[BadLine] | None = None) -> None:
    from .fast_data_types import GLFW_MOUSE_BUTTON_LAST
    from .keys import mod_mask

    defns: list[MouseMapping] = []
    for d in opts.mouse_map:
        if d is None:  # clear_all_mouse_actions
            defns = []
        else:
            try:
                defns.append(d.resolve_and_copy(opts.kitty_mod))
            except Exception as err:
                if accumulate_bad_lines is None:
                    log_error(f'Ignoring mouse_map with invalid action: {d.definition}. Error: {err}')
                else:
                    accumulate_bad_lines.append(BadLine(d.definition_location.number, d.definition_location.line, err, d.definition_location.file))
    mousemap: MouseMap = {}

    for defn in defns:
        if defn.definition:
            mousemap[defn.trigger] = defn.definition
        else:
            mousemap.pop(defn.trigger, None)
    opts.mousemap = mousemap
    opts.url_mappings = {False: 0, True: 0}
    for event, definition in mousemap.items():
        if not 0 <= event.button <= GLFW_MOUSE_BUTTON_LAST or event.mods & ~mod_mask or event.repeat_count not in (-2, -1, 1):
            continue
        try:
            actions = opts.alias_map.resolve_aliases(definition, MapType.MOUSE_MAP)
        except Exception as err:
            log_error(f'Ignoring mouse_map with invalid action: {definition}. Error: {err}')
            continue
        if any(a.func in ('mouse_click_url', 'mouse_click_url_or_select') or (a.func == 'mouse_handle_click' and 'link' in a.args) for a in actions):
            opts.url_mappings[event.grabbed] |= 1 << event.mods


def parse_config(
    lines: Iterable[str],
    accumulate_bad_lines: list[BadLine] | None = None,
    effective_config_lines: Callable[[str, str], None] | None = None,
    allow_geninclude: bool = True,
) -> dict[str, Any]:
    from .options.parse import create_result_dict, parse_conf_item

    ans: dict[str, Any] = create_result_dict()
    parse_config_base(
        lines,
        parse_conf_item,
        ans,
        accumulate_bad_lines=accumulate_bad_lines,
        effective_config_lines=effective_config_lines,
        allow_geninclude=allow_geninclude,
    )
    return ans


effective_config_lines: list[str] = []


def merge_configs(defaults: dict[str, Any], vals: dict[str, Any]) -> dict[str, Any]:
    from .options.parse import merge_result_dicts
    from .options.utils import merge_deprecated_render_options

    ans = merge_result_dicts(defaults, vals)
    merge_deprecated_render_options(defaults, vals, ans)
    # The order of these matters, see symbol_map() in options/utils.py, so ranges
    # from vals must come after all others, even those already in defaults
    for name in ('symbol_map', 'narrow_symbols'):
        new = vals.get(name, {})
        ans[name] = {k: v for k, v in defaults[name].items() if k not in new} | new
    return ans


def load_config(*paths: str, overrides: Iterable[str] | None = None, accumulate_bad_lines: list[BadLine] | None = None) -> Options:
    from .options.types import secret_options
    from .options.utils import apply_deprecated_render_options

    del effective_config_lines[:]

    def add_effective_config_line(key: str, line: str) -> None:
        if key not in secret_options:
            effective_config_lines.append(line)

    overrides = tuple(overrides) if overrides is not None else ()

    opts_dict, found_paths = _load_config(
        defaults,
        partial(parse_config, accumulate_bad_lines=accumulate_bad_lines, effective_config_lines=add_effective_config_line),
        merge_configs,
        *paths,
        overrides=overrides,
    )
    apply_deprecated_render_options(opts_dict)
    opts = Options(opts_dict)

    opts.alias_map = build_action_aliases(opts.kitten_alias, 'kitten')
    opts.alias_map.update(build_action_aliases(opts.action_alias))
    finalize_keys(opts, accumulate_bad_lines)
    finalize_mouse_mappings(opts, accumulate_bad_lines)
    # delete no longer needed definitions, replacing with empty placeholders
    opts.kitten_alias = {}
    opts.action_alias = {}
    opts.mouse_map = []
    opts.map = []
    opts.config_paths = found_paths
    opts.all_config_paths = paths
    opts.config_overrides = overrides
    opts.domains_conf = load_domains_conf(accumulate_bad_lines)
    return opts


def serialize_color_options(opts: Options) -> list[str]:
    # The lines of kitty.conf for the colors of the options, as they are now,
    # with the transparent background colors and the background image options,
    # all of which can be changed without reloading the config, by set-colors
    # --configured or by an automatic color theme. The background image is
    # left out if it is several images, from a glob, which one value cannot be.
    from .colors import BackgroundImageOptions
    from .options.types import all_colors, special_colors
    from .options.utils import (
        background_images_as_conf,
        macos_titlebar_color_as_conf,
        scrollbar_color_as_conf,
        titlebar_color_as_conf,
        transparent_background_colors_as_conf,
    )
    from .rgb import color_as_sharp
    from .utils import natsort_ints

    special = {
        'scrollbar_handle_color': scrollbar_color_as_conf,
        'scrollbar_track_color': scrollbar_color_as_conf,
        'wayland_titlebar_color': titlebar_color_as_conf,
        'macos_titlebar_color': macos_titlebar_color_as_conf,
    }
    assert set(special) == special_colors, 'a special color has no serializer'
    ans: list[str] = []
    for key in natsort_ints(all_colors):
        val = getattr(opts, key)
        if key in special:
            ans.append(f'{key} {special[key](val)}')
        else:
            ans.append(f'{key} {"none" if val is None else color_as_sharp(val)}')
    ans.append(f'transparent_background_colors {transparent_background_colors_as_conf(opts.transparent_background_colors)}')
    for key in BackgroundImageOptions.__optional_keys__:
        val = getattr(opts, key)
        match key:
            case 'background_image':
                if (images := background_images_as_conf(val)) is not None:
                    ans.append(f'{key} {images}')
            case 'background_image_linear':
                ans.append(f'{key} {"yes" if val else "no"}')
            case 'background_tint' | 'background_tint_gaps':
                ans.append(f'{key} {val!r}')
            case _:
                ans.append(f'{key} {val}')
    return ans


def effective_config_dir() -> str:
    return os.path.join(cache_dir(), 'effective-config')


def configured_background_image_path() -> str:
    # Where the configured background image set by remote control is stored,
    # as kitty gets only its data, so that the effective config can name it,
    # see Boss.set_background_image()
    return os.path.join(effective_config_dir(), f'{os.getpid()}-background.png')


def write_private_file_atomically(dest: str, data: bytes) -> None:
    # Raises OSError if it cannot be written
    import stat
    import tempfile

    dirname = os.path.dirname(dest)
    os.makedirs(dirname, exist_ok=True)
    with tempfile.NamedTemporaryFile('wb', dir=dirname, delete=False) as tf:
        try:
            os.chmod(tf.name, stat.S_IRUSR | stat.S_IWUSR)
            tf.write(data)
            tf.flush()
            os.replace(tf.name, dest)
        except BaseException:
            with suppress(FileNotFoundError):
                os.unlink(tf.name)
            raise


def store_effective_config() -> tuple[str, str]:
    # Store the lines of the config that was loaded, followed by those of the
    # colors as they are now, which override them, so that kittens reading it
    # get the colors kitty uses. Called when the config is loaded and when the
    # configured colors change, see patch_colors().
    import os
    import stat
    import tempfile

    from .fast_data_types import get_options

    path = ''
    try:
        dest = effective_config_dir()
        os.makedirs(dest, exist_ok=True)
        lines = effective_config_lines + ['', '# The colors as they are now, which can differ from those above, see store_effective_config()']
        raw = '\n'.join(lines + serialize_color_options(get_options()))
        with suppress(FileNotFoundError), tempfile.NamedTemporaryFile('w', dir=dest) as tf:
            os.chmod(tf.name, stat.S_IRUSR | stat.S_IWUSR)
            print(raw, file=tf)
            path = os.path.join(dest, f'{os.getpid()}')
            os.replace(tf.name, path)
    except OSError as err:
        # effective config is used by some kittens to read the config of the
        # current kitty instance. If missing they fallback to parsing
        # kitty.conf so ignore the error which would prevent kitty from
        # starting.
        msg = f'Failed to store effective config with error: {err}'
        log_error(msg)
        return '', msg
    return path, ''


class KittyCommonOpts(TypedDict):
    select_by_word_characters: str
    open_url_with: list[str]
    url_prefixes: tuple[str, ...]


def common_opts_as_dict(opts: Options | None = None) -> KittyCommonOpts:
    if opts is None:
        opts = defaults
    return {
        'select_by_word_characters': opts.select_by_word_characters,
        'open_url_with': opts.open_url_with,
        'url_prefixes': opts.url_prefixes,
    }
