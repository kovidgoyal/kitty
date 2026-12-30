#!/usr/bin/env python
# License: GPLv3 Copyright: 2018, Kovid Goyal <kovid at kovidgoyal.net>

import os
import string
import subprocess
import sys
from collections import defaultdict
from typing import Any, DefaultDict, Union

if __name__ == '__main__' and not __package__:
    import __main__

    __main__.__package__ = 'gen'
    sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))

KeymapType = dict[str, tuple[str, Union[frozenset[str], str]]]


def resolve_keys(keymap: KeymapType) -> DefaultDict[str, list[str]]:
    ans: DefaultDict[str, list[str]] = defaultdict(list)
    for ch, (attr, atype) in keymap.items():
        if isinstance(atype, str) and atype in ('int', 'uint'):
            q = atype
        else:
            q = 'flag'
        ans[q].append(ch)
    return ans


def enum(keymap: KeymapType) -> str:
    lines = []
    for ch, (attr, atype) in keymap.items():
        lines.append(f"{attr}='{ch}'")
    return """
    enum KEYS {{
        {}
    }};
    """.format(',\n'.join(lines))


def parse_key(keymap: KeymapType) -> str:
    lines = []
    for attr, atype in keymap.values():
        vs = atype.upper() if isinstance(atype, str) and atype in ('uint', 'int') else 'FLAG'
        lines.append(f'case {attr}: value_state = {vs}; break;')
    return '        \n'.join(lines)


def disallowed_checks(var: str, allowed_values: frozenset[str]) -> list[str]:
    # Collapse runs of consecutive characters into range checks
    runs: list[list[int]] = []
    for x in sorted(map(ord, allowed_values)):
        if runs and runs[-1][1] == x - 1:
            runs[-1][1] = x
        else:
            runs.append([x, x])
    ans = []
    for first, last in runs:
        if last - first < 2:
            ans.extend(f"{var} != '{chr(x)}'" for x in range(first, last + 1))
        else:
            ans.append(f"({var} < '{chr(first)}' || {var} > '{chr(last)}')")
    return ans


def parse_flag(keymap: KeymapType, type_map: dict[str, Any], command_class: str) -> str:
    lines = []
    for ch in type_map['flag']:
        attr, allowed_values = keymap[ch]
        if not isinstance(allowed_values, frozenset):
            raise TypeError(f'The allowed values for the flag key {ch} must be a frozenset, not: {allowed_values!r}')
        q = ' && '.join(disallowed_checks(f'g.{attr}', allowed_values))
        lines.append(f"""
            case {attr}: {{
                g.{attr} = parser_buf[pos++];
                if ({q}) {{
                    REPORT_ERROR("Malformed {command_class} control block, unknown flag value for {attr}: 0x%x", (unsigned char)g.{attr});
                    return;
                }};
            }}
            break;
        """)
    return '        \n'.join(lines)


def parse_number(keymap: KeymapType) -> tuple[str, str]:
    int_keys = [f'I({attr})' for attr, atype in keymap.values() if atype == 'int']
    uint_keys = [f'U({attr})' for attr, atype in keymap.values() if atype == 'uint']
    return '; '.join(int_keys), '; '.join(uint_keys)


def cmd_for_report(report_name: str, keymap: KeymapType, type_map: dict[str, Any], payload_allowed: bool, payload_is_base64: bool) -> str:
    def group(atype: str, conv: str) -> tuple[str, str]:
        flag_fmt, flag_attrs = [], []
        cv = {'flag': 'c', 'int': 'i', 'uint': 'I'}[atype]
        for ch in type_map[atype]:
            flag_fmt.append(f's{cv}')
            attr = keymap[ch][0]
            flag_attrs.append(f'"{attr}", {conv}g.{attr}')
        return ' '.join(flag_fmt), ', '.join(flag_attrs)

    flag_fmt, flag_attrs = group('flag', '')
    int_fmt, int_attrs = group('int', '(int)')
    uint_fmt, uint_attrs = group('uint', '(unsigned int)')

    fmt = f'{flag_fmt} {uint_fmt} {int_fmt}'
    if payload_allowed:
        ans = [f'REPORT_VA_COMMAND("K s {{{fmt} ss#}}", self->window_id, "{report_name}"']
    else:
        ans = [f'REPORT_VA_COMMAND("K s {{{fmt}}}", self->window_id, "{report_name}"']
    for attrs in (flag_attrs, uint_attrs, int_attrs):
        if attrs:
            ans.append(attrs)
    if payload_allowed:
        if payload_is_base64:
            ans.append('"", (char*)parser_buf, g.payload_sz')
        else:
            ans.append('"", (char*)parser_buf + payload_start, g.payload_sz')
    return ',\n'.join(ans) + ');'


def generate(
    function_name: str,
    callback_name: str,
    report_name: str,
    keymap: KeymapType,
    command_class: str,
    initial_key: str = 'a',
    payload_allowed: bool = True,
    payload_is_base64: bool = True,
    start_parsing_at: int = 1,
    field_sep: str = ',',
    post_init: str = '',
    ignore_unknown_keys: bool = False,
) -> str:
    type_map = resolve_keys(keymap)
    keys_enum = enum(keymap)
    handle_key = parse_key(keymap)
    flag_keys = parse_flag(keymap, type_map, command_class)
    int_keys, uint_keys = parse_number(keymap)
    report_cmd = cmd_for_report(report_name, keymap, type_map, payload_allowed, payload_is_base64)
    post_init_line = f'\n    {post_init}' if post_init else ''
    extra_init = ''
    if ignore_unknown_keys:
        # Skip the value of an unrecognized key, leaving the field separator or
        # payload separator for AFTER_VALUE to consume
        unknown_key = 'value_state = SKIP_VALUE; break;'
        skip_state = ', SKIP_VALUE'
        skip_case = f"""
            case SKIP_VALUE:
                if (parser_buf[pos] == '{field_sep}' || parser_buf[pos] == ';') state = AFTER_VALUE;
                else pos++;
                break;
        """
    else:
        unknown_key = f"""REPORT_ERROR("Malformed {command_class} control block, invalid key character: 0x%x", key);
                        return;"""
        skip_state = skip_case = ''
    if payload_allowed:
        payload_after_value = "case ';': state = PAYLOAD; break;"
        payload = ', PAYLOAD'
        if payload_is_base64:
            payload_case = f"""
                case PAYLOAD: {{
                    sz = parser_buf_pos - pos;
                    g.payload_sz = MAX(BUF_EXTRA, sz);
                    if (!base64_decode8(parser_buf + pos, sz, parser_buf, &g.payload_sz)) {{
                        g.payload_sz = MAX(BUF_EXTRA, sz);
                        REPORT_ERROR("Failed to parse {command_class} command payload with error: \
    invalid base64 data in chunk of size: %zu with output buffer size: %zu", sz, g.payload_sz); return; }}
                    pos = parser_buf_pos;
                    }} break;
            """
            callback = f'{callback_name}(self->screen, &g, parser_buf)'
        else:
            payload_case = """
                case PAYLOAD: {
                    sz = parser_buf_pos - pos;
                    payload_start = pos;
                    g.payload_sz = sz;
                    pos = parser_buf_pos;
                } break;
            """
            extra_init = 'size_t payload_start = 0;'
            callback = f'{callback_name}(self->screen, &g, parser_buf + payload_start)'

    else:
        payload_after_value = payload = payload_case = ''
        callback = f'{callback_name}(self->screen, &g)'

    return f"""
    #include "base64.h"

static inline void
{function_name}(PS *self, uint8_t *parser_buf, const size_t parser_buf_pos) {{
    unsigned int pos = {start_parsing_at};
    {extra_init}
    enum PARSER_STATES {{ KEY, EQUAL, UINT, INT, FLAG, AFTER_VALUE{skip_state} {payload} }};
    enum PARSER_STATES state = KEY, value_state = FLAG;
    {command_class} g = {{0}};{post_init_line}
    unsigned int i, code;
    uint64_t lcode;
    bool is_negative; (void)is_negative;
    size_t sz; (void)sz;
    {keys_enum}
    enum KEYS key = '{initial_key}';
    if (parser_buf[pos] == ';') state = AFTER_VALUE;

    while (pos < parser_buf_pos) {{
        switch(state) {{
            case KEY:
                key = parser_buf[pos++];
                state = EQUAL;
                switch(key) {{
                    {handle_key}
                    default:
                        {unknown_key}
                }}
                break;

            case EQUAL:
                if (parser_buf[pos++] != '=') {{
                    REPORT_ERROR("Malformed {command_class} control block, no = after key, found: 0x%x instead", parser_buf[pos-1]);
                    return;
                }}
                state = value_state;
                break;

            case FLAG:
                switch(key) {{
                    {flag_keys}
                    default:
                        break;
                }}
                state = AFTER_VALUE;
                break;

            case INT:
#define READ_UINT \\
                for (i = pos, lcode=0; i < MIN(parser_buf_pos, pos + 10); i++) {{ \\
                    uint8_t n = parser_buf[i] - '0'; if (n > 9) break; \\
                    lcode = lcode * 10 + n; \\
                }} \\
                if (i == pos) {{ REPORT_ERROR("Malformed {command_class} control block, expecting an integer value for key: %c", key & 0xFF); return; }} \\
                pos = i; \\
                if (lcode > UINT32_MAX) {{ REPORT_ERROR("Malformed {command_class} control block, number is too large"); return; }} \\
                code = lcode;

                is_negative = false;
                if(parser_buf[pos] == '-') {{ is_negative = true; pos++; }}
#define I(x) case x: g.x = is_negative ? (int32_t)(-(int64_t)code) : (int32_t)code; break
                READ_UINT;
                if (code > (is_negative ? 2147483648u : 2147483647u)) {{
                    REPORT_ERROR("Malformed {command_class} control block, number is too large"); return; }}
                switch(key) {{
                    {int_keys};
                    default: break;
                }}
                state = AFTER_VALUE;
                break;
#undef I
            case UINT:
                READ_UINT;
#define U(x) case x: g.x = code; break
                switch(key) {{
                    {uint_keys};
                    default: break;
                }}
                state = AFTER_VALUE;
                break;
#undef U
#undef READ_UINT

            case AFTER_VALUE:
                switch (parser_buf[pos++]) {{
                    default:
                        REPORT_ERROR("Malformed {command_class} control block, expecting a {field_sep} or semi-colon after a value, found: 0x%x",
                                     parser_buf[pos - 1]);
                        return;
                    case '{field_sep}':
                        state = KEY;
                        break;
                    {payload_after_value}
                }}
                break;

            {skip_case}{payload_case}

        }} // end switch
    }} // end while

    switch(state) {{
        case EQUAL:
            REPORT_ERROR("Malformed {command_class} control block, no = after key"); return;
        case INT:
        case UINT:
            REPORT_ERROR("Malformed {command_class} control block, expecting an integer value"); return;
        case FLAG:
            REPORT_ERROR("Malformed {command_class} control block, expecting a flag value"); return;
        default:
            break;
    }}

    {report_cmd}

    {callback};
}}
    """


def go_field_type(atype: Union[frozenset[str], str]) -> str:
    if isinstance(atype, str):
        return {'int': 'int32', 'uint': 'uint32'}[atype]
    return 'byte'


GO_TEMPLATE = """
// The fields of a command, as parsed by @FUNC@()
type @CLASS@ struct {
@FIELDS@
}

func (self *Parser) @FUNC@(buf []byte) {
	// The command is kept in the parser as passing a local to the handler allocates it
	g := &self.@SCRATCH@
	*g = @CLASS@{}
	@POST_INIT@
	const (
		key_state = iota
		equal_state
		uint_state
		int_state
		flag_state
		after_value_state
		skip_value_state
		payload_state
	)
	state, value_state := key_state, flag_state
	key := byte('@INITIAL_KEY@')
	pos := @START@
	@PAYLOAD_DECL@
	if pos < len(buf) && buf[pos] == ';' {
		state = after_value_state
	}
	for pos < len(buf) {
		switch state {
		case key_state:
			key = buf[pos]
			pos++
			state = equal_state
			switch key {
			@KEY_CASES@
			default:
				@UNKNOWN_KEY@
			}
		case equal_state:
			pos++
			if buf[pos-1] != '=' {
				self.errorf("Malformed @CLASS@ control block, no = after key, found: 0x%x instead", buf[pos-1])
				return
			}
			state = value_state
		case flag_state:
			switch key {
			@FLAG_CASES@
			}
			state = after_value_state
		case int_state, uint_state:
			negative := false
			if state == int_state && buf[pos] == '-' {
				negative = true
				pos++
			}
			var lcode uint64
			i := pos
			for ; i < min(len(buf), pos+10); i++ {
				n := buf[i] - '0'
				if n > 9 {
					break
				}
				lcode = lcode*10 + uint64(n)
			}
			if i == pos {
				self.errorf("Malformed @CLASS@ control block, expecting an integer value for key: %c", key)
				return
			}
			pos = i
			if lcode > math.MaxUint32 {
				self.h.Error("Malformed @CLASS@ control block, number is too large")
				return
			}
			code := uint32(lcode)
			if state == int_state {
				limit := uint32(math.MaxInt32)
				if negative {
					limit++
				}
				if code > limit {
					self.h.Error("Malformed @CLASS@ control block, number is too large")
					return
				}
				switch key {
				@INT_CASES@
				}
			} else {
				switch key {
				@UINT_CASES@
				}
			}
			state = after_value_state
		case after_value_state:
			pos++
			switch buf[pos-1] {
			case '@FIELD_SEP@':
				state = key_state
			@PAYLOAD_AFTER_VALUE@
			default:
				self.errorf("Malformed @CLASS@ control block, expecting a @FIELD_SEP@ or semi-colon after a value, found: 0x%x", buf[pos-1])
				return
			}
		@SKIP_CASE@
		@PAYLOAD_CASE@
		}
	}
	switch state {
	case equal_state:
		self.h.Error("Malformed @CLASS@ control block, no = after key")
		return
	case int_state, uint_state:
		self.h.Error("Malformed @CLASS@ control block, expecting an integer value")
		return
	case flag_state:
		self.h.Error("Malformed @CLASS@ control block, expecting a flag value")
		return
	}
	self.h.@HANDLER@(g@PAYLOAD_ARG@)
}
"""


def generate_go(
    function_name: str,
    handler_method: str,
    keymap: KeymapType,
    command_class: str,
    scratch_field: str,
    initial_key: str = 'a',
    payload_allowed: bool = True,
    payload_is_base64: bool = False,
    start_parsing_at: int = 1,
    field_sep: str = ',',
    post_init: str = '',
    ignore_unknown_keys: bool = False,
    extra_fields: tuple[str, ...] = (),
) -> str:
    # The Go version of generate(), the result is formatted by gofmt
    fields, key_cases, flag_cases, int_cases, uint_cases = [], [], [], [], []
    for ch, (attr, atype) in keymap.items():
        field = attr.capitalize()
        fields.append(f'{field} {go_field_type(atype)}')
        value_state = atype + '_state' if isinstance(atype, str) else 'flag_state'
        key_cases.append(f"case '{ch}': value_state = {value_state}")
        if atype == 'int':
            int_cases.append(f"case '{ch}': g.{field} = signed_value(code, negative)")
        elif atype == 'uint':
            uint_cases.append(f"case '{ch}': g.{field} = code")
        elif isinstance(atype, frozenset):
            bad_value = ' && '.join(disallowed_checks(f'g.{field}', atype))
            flag_cases.append(f"""case '{ch}':
                g.{field} = buf[pos]
                pos++
                if {bad_value} {{
                    self.errorf("Malformed {command_class} control block, unknown flag value for {attr}: 0x%x", g.{field})
                    return
                }}""")
        else:
            raise ValueError(f'Unknown type for the {attr} key: {atype}')
    skip_case = ''
    if ignore_unknown_keys:
        unknown_key = 'value_state = skip_value_state'
        skip_case = f"""case skip_value_state:
            if buf[pos] == '{field_sep}' || buf[pos] == ';' {{
                state = after_value_state
            }} else {{
                pos++
            }}"""
    else:
        unknown_key = f'self.errorf("Malformed {command_class} control block, invalid key character: 0x%x", key); return'
    payload_value = 'self.decode_base64_payload(buf[pos:])' if payload_is_base64 else 'buf[pos:]'
    ans = GO_TEMPLATE
    for k, v in {
        'CLASS': command_class,
        'SCRATCH': scratch_field,
        'FIELDS': '\n'.join((*fields, *extra_fields)),
        'FUNC': function_name,
        'POST_INIT': post_init,
        'INITIAL_KEY': initial_key,
        'START': str(start_parsing_at),
        'KEY_CASES': '\n'.join(key_cases),
        'UNKNOWN_KEY': unknown_key,
        'FLAG_CASES': '\n'.join(flag_cases),
        'INT_CASES': '\n'.join(int_cases),
        'UINT_CASES': '\n'.join(uint_cases),
        'FIELD_SEP': field_sep,
        'HANDLER': handler_method,
        'PAYLOAD_AFTER_VALUE': "case ';': state = payload_state" if payload_allowed else '',
        'PAYLOAD_ARG': ', payload' if payload_allowed else '',
        'PAYLOAD_DECL': 'var payload []byte' if payload_allowed else '',
        'PAYLOAD_CASE': f'case payload_state: payload = {payload_value}; pos = len(buf)' if payload_allowed else '',
        'SKIP_CASE': skip_case,
    }.items():
        ans = ans.replace(f'@{k}@', v)
    return ans


GO_PREAMBLE = """
func signed_value(code uint32, negative bool) int32 {
	if negative {
		return int32(-int64(code))
	}
	return int32(code)
}
"""


def go_source(text: str) -> str:
    # The Go file, without the generated code header, formatted by gofmt
    src = f'package vt\n\nimport (\n\t"math"\n)\n\n{GO_PREAMBLE}{text}'
    return subprocess.run(['gofmt', '-s'], input=src, capture_output=True, text=True, check=True).stdout


def write_header(text: str, path: str) -> None:
    with open(path, 'w') as f:
        print(f'// This file is generated by {os.path.basename(__file__)} do not edit!', file=f, end='\n\n')
        print('#pragma once', file=f)
        text = '\n'.join(x.rstrip() for x in text.splitlines())
        print(text, file=f)
    subprocess.check_call([os.path.abspath('autoformat')])


def parsers(go_only: bool = False) -> str:
    # The C headers are checked in, the Go code, which is returned for
    # go_source(), is generated when building by gen/go_code.py
    flag = frozenset
    go_text: list[str] = []
    keymap: KeymapType = {
        'a': ('action', flag('tTqpdfacr')),
        'd': ('delete_action', flag('aAiIcCfFnNpPqQrRxXyYzZ')),
        't': ('transmission_type', flag('dfFtTsS')),
        'o': ('compressed', flag('zsp')),
        'f': ('format', 'uint'),
        'm': ('more', 'uint'),
        'i': ('id', 'uint'),
        'I': ('image_number', 'uint'),
        'p': ('placement_id', 'uint'),
        'q': ('quiet', 'uint'),
        'w': ('width', 'uint'),
        'h': ('height', 'uint'),
        'x': ('x_offset', 'uint'),
        'y': ('y_offset', 'uint'),
        'v': ('data_height', 'uint'),
        's': ('data_width', 'uint'),
        'S': ('data_sz', 'uint'),
        'O': ('data_offset', 'uint'),
        'c': ('num_cells', 'uint'),
        'r': ('num_lines', 'uint'),
        'X': ('cell_x_offset', 'uint'),
        'Y': ('cell_y_offset', 'uint'),
        'z': ('z_index', 'int'),
        'C': ('cursor_movement', 'uint'),
        'U': ('unicode_placement', 'uint'),
        'k': ('sampling_mode', 'uint'),
        'P': ('parent_id', 'uint'),
        'Q': ('parent_placement_id', 'uint'),
        'N': ('usage_hints', 'uint'),
        'H': ('offset_from_parent_x', 'int'),
        'V': ('offset_from_parent_y', 'int'),
        # any letter is accepted so that queries for unknown actions get a reply
        'e': ('report_supported', flag(string.ascii_letters)),
    }
    text = generate(
        'parse_graphics_code',
        'screen_handle_graphics_command',
        'graphics_command',
        keymap,
        'GraphicsCommand',
        # set for the private commands that are in DCS codes, see parse_kitty_image_dcs()
        post_init='g.handle_verb = self->handle_verb;\n    g.image_handle = self->image_handle;',
    )
    if not go_only:
        write_header(text, 'kitty/parse-graphics-command.h')
    go_text.append(
        generate_go(
            'parse_graphics_code',
            'HandleGraphicsCommand',
            keymap,
            'GraphicsCommand',
            'graphics',
            payload_is_base64=True,
            post_init='g.Handle_verb, g.Image_handle = self.handle_verb, self.image_handle',
            extra_fields=(
                '// Set for the private commands that are in DCS codes, see parse_kitty_image_dcs()',
                'Handle_verb byte',
                'Image_handle uint64',
                '// The transmission medium the program used, when the daemon of a domain sends the data instead',
                'Original_medium byte',
            ),
        )
    )

    keymap = {
        'w': ('width', 'uint'),
        's': ('scale', 'uint'),
        'n': ('subscale_n', 'uint'),
        'd': ('subscale_d', 'uint'),
        'v': ('vertical_align', 'uint'),
        'h': ('horizontal_align', 'uint'),
        'x': ('part_x', 'uint'),
        'y': ('part_y', 'uint'),
        'c': ('part_columns', 'uint'),
        'r': ('part_rows', 'uint'),
    }
    text = generate(
        'parse_multicell_code',
        'screen_handle_multicell_command',
        'multicell_command',
        keymap,
        'MultiCellCommand',
        payload_is_base64=False,
        start_parsing_at=0,
        field_sep=':',
    )
    if not go_only:
        write_header(text, 'kitty/parse-multicell-command.h')
    go_text.append(generate_go('parse_multicell_code', 'HandleMultiCellCommand', keymap, 'MultiCellCommand', 'multicell', start_parsing_at=0, field_sep=':'))

    keymap = {
        't': ('type', flag('aAmMrRopPqeEk')),
        'm': ('more', 'uint'),
        'i': ('client_id', 'uint'),
        'o': ('operation', 'uint'),
        'x': ('cell_x', 'int'),
        'y': ('cell_y', 'int'),
        'X': ('pixel_x', 'int'),
        'Y': ('pixel_y', 'int'),
    }
    text = generate(
        'parse_dnd_code',
        'screen_handle_dnd_command',
        'dnd_command',
        keymap,
        'DnDCommand',
        payload_is_base64=False,
        start_parsing_at=0,
        field_sep=':',
        # The DnD protocol requires unknown keys to be ignored
        ignore_unknown_keys=True,
    )
    if not go_only:
        write_header(text, 'kitty/parse-dnd-command.h')
    go_text.append(generate_go('parse_dnd_code', 'HandleDnDCommand', keymap, 'DnDCommand', 'dnd', start_parsing_at=0, field_sep=':', ignore_unknown_keys=True))

    keymap = {
        'a': ('action', flag('dsrq')),
        # any letter is accepted so that feature queries for unknown actions get a reply
        'e': ('query_action', flag(string.ascii_letters)),
        'i': ('id', 'uint'),
        'x': ('x', 'uint'),
        'y': ('y', 'uint'),
        'w': ('width', 'uint'),
        'h': ('height', 'uint'),
        'o': ('orientation', flag('vh')),
        'k': ('capacity', 'uint'),
        'p': ('private_overflow', 'uint'),
        'd': ('delta', 'int'),
        'P': ('position', 'int'),
    }
    text = generate(
        'parse_smooth_scroll_code',
        'screen_handle_smooth_scroll_command',
        'smooth_scroll_command',
        keymap,
        'SmoothScrollCommand',
        payload_allowed=False,
        start_parsing_at=0,
        field_sep=':',
        post_init='g.position = SMOOTH_SCROLL_NO_POSITION;',
    )
    if not go_only:
        write_header(text, 'kitty/parse-smooth-scroll-command.h')
    go_text.append(
        generate_go(
            'parse_smooth_scroll_code',
            'HandleSmoothScrollCommand',
            keymap,
            'SmoothScrollCommand',
            'smooth_scroll',
            payload_allowed=False,
            start_parsing_at=0,
            field_sep=':',
            post_init='g.Position = SmoothScrollNoPosition',
        )
    )
    return '\n'.join(go_text)


def main(args: list[str] = sys.argv) -> None:
    parsers()


if __name__ == '__main__':
    import runpy

    m = runpy.run_path(os.path.dirname(os.path.abspath(__file__)))
    m['main']([sys.executable, 'apc-parsers'])
