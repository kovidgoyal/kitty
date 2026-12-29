#!/usr/bin/env python
# License: GPL v3 Copyright: 2016, Kovid Goyal <kovid at kovidgoyal.net>

import json
import random
from collections.abc import Sequence
from functools import lru_cache
from typing import NamedTuple

from kitty.constants import read_kitty_resource
from kitty.fast_data_types import (
    VT_PARSER_BUFFER_SIZE,
    VT_PARSER_MAX_ESCAPE_CODE_SIZE,
    base64_decode,
    base64_encode,
    has_avx2,
    has_avx512,
    has_sse4_2,
    test_blend_pixels,
    test_find_either_of_two_bytes,
    test_printable_ascii_run_length,
    test_utf8_decode_to_sentinel,
    test_xor64,
)

from .base import BaseTest, EventDump, as_json, cnv, load_shared_tests, parse_bytes, unescape_bytes


class CmdDump(list):
    def __call__(self, window_id, *a):
        if a and a[0] == 'bytes':
            return
        if a and a[0] == 'error':
            a = a[1:]
        self.append(tuple(map(cnv, a)))

    def get_result(self):
        current = ''
        q = []
        for args in self:
            if args[0] == 'draw':
                current += args[1]
            else:
                if current:
                    q.append(('draw', current))
                    current = ''
                q.append(args)
        if current:
            q.append(('draw', current))
        return tuple(q)


class UTF8DecodeTests(NamedTuple):
    # (input, decoded text with ESC where an ESC was found)
    expected: tuple[tuple[bytes, str], ...]
    # inputs as parts decoded by successive calls
    consistency: tuple[tuple[bytes, ...], ...]
    alphabets: dict[str, tuple[bytes, ...]]


def unescape_list(x: object) -> tuple[bytes, ...]:
    if not isinstance(x, list):
        raise TypeError(f'Expected a list of escaped byte strings, got: {x!r}')
    return tuple(map(unescape_bytes, x))


def int_list(x: object) -> tuple[int, ...]:
    if not isinstance(x, list) or not all(isinstance(i, int) for i in x):
        raise TypeError(f'Expected a list of integers, got: {x!r}')
    return tuple(x)


@lru_cache(maxsize=1)
def utf8_decode_tests() -> UTF8DecodeTests:
    # The test data shared with the Go UTF-8 decoder in tools/simdstring
    data = json.loads(read_kitty_resource('utf8_decode_tests.json', __name__.rpartition('.')[0]))
    expected: list[tuple[bytes, str]] = []
    for group in data['expected']:
        for inp, out in group['cases']:
            if not isinstance(out, str):
                raise TypeError(f'Expected a string, got: {out!r}')
            expected.append((unescape_bytes(inp), out))
    consistency: list[tuple[bytes, ...]] = []
    for group in data['consistency']:
        for case in group['cases']:
            parts = unescape_list(case['parts'])
            for n in int_list(case.get('repeat', group.get('repeat', [1]))):
                consistency.append(parts * n)
    for group in data['sliding']:
        pad = unescape_bytes(group['pad'])
        suffixes = unescape_list(group['suffixes'])
        for pos in int_list(group['positions']):
            for seq in group['seqs']:
                for suffix in suffixes:
                    seq_parts = list(unescape_list(seq))
                    seq_parts[0] = pad * pos + seq_parts[0]
                    seq_parts[-1] += suffix
                    consistency.append(tuple(seq_parts))
    alphabets = {k: unescape_list(v) for k, v in data['alphabets'].items()}
    return UTF8DecodeTests(tuple(expected), tuple(consistency), alphabets)


class TestParser(BaseTest):
    def create_write_buffer(self, screen):
        return screen.test_create_write_buffer()

    def write_bytes(self, screen, write_buf, data):
        if isinstance(data, str):
            data = data.encode('utf-8')
        s = screen.test_commit_write_buffer(data, write_buf)
        return data[s:]

    def parse_written_data(self, screen, *cmds):
        cd = CmdDump()
        screen.test_parse_written_data(cd)
        cmds = tuple(('draw', x) if isinstance(x, str) else tuple(map(cnv, x)) for x in cmds)
        self.ae(cmds, cd.get_result())

    def test_shared_data(self):
        self.run_shared_tests('parser_tests.json')

    def test_escape_code_framing(self):
        # tools/vt runs these too, the two parsers must agree on where escape codes end
        for test in load_shared_tests('framing_tests.json'):
            # long inputs in small chunks would be slow
            long = any(len(unescape_bytes(step['input'])) > 1024 for step in test['steps'])
            for chunk_size in (0, 4093) if long else (0, 1, 2, 7):
                s = self.create_screen()
                for i, step in enumerate(test['steps']):
                    data = unescape_bytes(step['input'])
                    events = EventDump()
                    for pos in range(0, len(data), chunk_size or len(data)):
                        parse_bytes(s, data[pos : pos + (chunk_size or len(data))], events)
                    self.ae(step['events'], as_json(events), f'{test["name"]} step {i} with chunks of {chunk_size}')

    def test_parser_threading(self):
        s = self.create_screen()

        self.assertFalse(self.write_bytes(s, self.create_write_buffer(s), 'a\x1b]2;some title'))
        b = self.create_write_buffer(s)
        self.parse_written_data(s, 'a')
        self.assertFalse(self.write_bytes(s, b, ' full\x1b\\'))
        self.parse_written_data(s, ('set_title', 'some title full'))

        self.assertFalse(self.write_bytes(s, self.create_write_buffer(s), 'a\x1b]'))
        b = self.create_write_buffer(s)
        self.parse_written_data(s, 'a')
        self.assertFalse(self.write_bytes(s, b, '2;title\x1b\\'))
        self.parse_written_data(s, ('set_title', 'title'))

        self.assertFalse(self.write_bytes(s, self.create_write_buffer(s), 'a\x1b'))
        b = self.create_write_buffer(s)
        self.parse_written_data(s, 'a')
        self.assertFalse(self.write_bytes(s, b, ']2;title\x1b\\'))
        self.parse_written_data(s, ('set_title', 'title'))

        self.assertFalse(self.write_bytes(s, self.create_write_buffer(s), 'a\x1b]2;some title\x1b'))
        b = self.create_write_buffer(s)
        self.parse_written_data(s, 'a')
        self.assertFalse(self.write_bytes(s, b, '\\b'))
        self.parse_written_data(s, ('set_title', 'some title'), 'b')

        # A code of the longest allowed length whose ST is split after the ESC
        title = 'x' * (VT_PARSER_MAX_ESCAPE_CODE_SIZE - 2)
        self.assertFalse(self.write_bytes(s, self.create_write_buffer(s), f'\x1b]2;{title}\x1b'))
        self.parse_written_data(s)
        self.assertFalse(self.write_bytes(s, self.create_write_buffer(s), '\\b'))
        self.parse_written_data(s, ('set_title', title), 'b')

        self.assertFalse(self.write_bytes(s, self.create_write_buffer(s), '1\x1b'))
        self.parse_written_data(s, '1')
        self.assertFalse(self.write_bytes(s, self.create_write_buffer(s), 'E2'))
        self.parse_written_data(s, ('screen_nel',), ('draw', '2'))

        self.assertFalse(self.write_bytes(s, self.create_write_buffer(s), '1\x1b[2'))
        self.parse_written_data(s, '1')
        self.assertFalse(self.write_bytes(s, self.create_write_buffer(s), '3mx'))
        self.parse_written_data(s, ('select_graphic_rendition', '23'), 'x')

        self.assertFalse(self.write_bytes(s, self.create_write_buffer(s), '1\x1b'))
        self.parse_written_data(s, '1')
        self.assertFalse(self.write_bytes(s, self.create_write_buffer(s), '[23mx'))
        self.parse_written_data(s, ('select_graphic_rendition', '23'), 'x')

        self.assertFalse(self.write_bytes(s, self.create_write_buffer(s), '1\x1b['))
        self.parse_written_data(s, '1')
        self.assertFalse(self.write_bytes(s, self.create_write_buffer(s), '23mx'))
        self.parse_written_data(s, ('select_graphic_rendition', '23'), 'x')

        # test full write
        sz = VT_PARSER_BUFFER_SIZE // 3 + 7
        self.assertFalse(self.write_bytes(s, self.create_write_buffer(s), b'a' * sz))
        self.assertFalse(self.write_bytes(s, self.create_write_buffer(s), b'b' * sz))
        left = self.write_bytes(s, self.create_write_buffer(s), b'c' * sz)
        self.assertTrue(len(left), 3 * sz - VT_PARSER_BUFFER_SIZE)
        self.assertFalse(self.create_write_buffer(s))
        s.test_parse_written_data()
        b = self.create_write_buffer(s)
        self.assertTrue(b)
        self.write_bytes(s, b, b'')

    def test_base64(self):
        for src, expected in {
            'bGlnaHQgdw==': 'light w',
            'bGlnaHQgd28=': 'light wo',
            'bGlnaHQgd29y': 'light wor',
        }.items():
            self.ae(base64_decode(src.encode()), expected.encode(), f'Decoding of {src} failed')
            self.ae(base64_decode(src.replace('=', '').encode()), expected.encode(), f'Decoding of {src} failed')
            self.ae(base64_encode(expected.encode()), src.replace('=', '').encode(), f'Encoding of {expected} failed')
            self.ae(base64_decode(src.encode(), True), expected.encode(), f'Strict decoding of {src} failed')
        # in strict mode characters outside the base64 alphabet and missing padding are rejected
        for invalid in ('bGlnaHQgdw=', 'bGlnaHQgdw', 'bGln!!Qgdw==', 'bGlnaHQgdw==\n', '!!!!', 'bGl'):
            self.assertRaises(ValueError, base64_decode, invalid.encode(), True)
        self.ae(base64_decode(b'', True), b'')

    def utf8_decode_impls(self, with_scalar: bool = False) -> tuple[int, ...]:
        # 1 is the scalar decoder, 2 and 3 the 128 and 256 bit SIMD decoders and
        # 0 the dispatcher, which mixes the scalar and SIMD decoders
        ans = [1] if with_scalar else []
        ans.append(0)
        if has_sse4_2:
            ans.append(2)
        if has_avx2:
            ans.append(3)
        return tuple(ans)

    def utf8_decode(self, parts: Sequence[bytes], which: int) -> str:
        # Decode all of parts with successive calls, like a real consumer,
        # with ESC in the output for every ESC found
        test_utf8_decode_to_sentinel(b'', -1)
        ans = []
        for part in parts:
            while part:
                found_esc, text, consumed = test_utf8_decode_to_sentinel(part, which)
                if consumed < 1 or consumed > len(part):
                    raise AssertionError(f'Decoder {which=} consumed {consumed} of {len(part)} bytes of: {part!r}')
                ans.append(text)
                if found_esc:
                    ans.append('\x1b')
                part = part[consumed:]
        test_utf8_decode_to_sentinel(b'', -1)
        return ''.join(ans)

    def check_utf8_decode(self, *parts: bytes) -> None:
        # The SIMD decoders and the dispatcher must give the same result as the
        # scalar decoder without cuts
        expected = self.utf8_decode((b''.join(parts),), 1)
        for which in self.utf8_decode_impls(with_scalar=True):
            actual = self.utf8_decode(parts, which)
            if actual != expected:
                self.ae(expected, actual, f'Decoding failed with {which=} for: {parts!r}')

    def test_utf8_decode_expected(self):
        data = utf8_decode_tests()
        for which in self.utf8_decode_impls(with_scalar=True):
            for src, expected in data.expected:
                # the filler prefix means the SIMD decoders have to deal with
                # sequences not at the start of a vector
                src, expected = b'filler' + src, 'filler' + expected
                for cut in range(6, len(src)):
                    actual = self.utf8_decode((src[:cut], src[cut:]), which)
                    if actual != expected:
                        self.ae(expected, actual, f'Decoding failed with {which=} for: {src!r} cut at: {cut}')
        for x in data.alphabets['runs'] + data.alphabets['valid']:
            x *= 1 + 200 // len(x)
            for which in self.utf8_decode_impls(with_scalar=True):
                self.ae(x.decode(), self.utf8_decode((x,), which), f'Decoding failed with {which=} for: {x!r}')

    def test_utf8_decode_consistency(self):
        for parts in utf8_decode_tests().consistency:
            self.check_utf8_decode(*parts)

    def test_utf8_decode_long_inputs(self):
        # Long inputs exercise the decoding of blocks and vectors, put every
        # invalid sequence and an ESC at every position of an input of every
        # kind of valid text, split at every position.
        alphabets = utf8_decode_tests().alphabets
        for run in alphabets['runs'] + alphabets['long_input_bases']:
            base = run * (1 + 100 // len(run))
            self.check_utf8_decode(base)
            for bad in alphabets['invalid'] + (b'\x1b',):
                for pos in range(len(base)):
                    src = base[:pos] + bad + base[pos:]
                    self.check_utf8_decode(src)
                    self.check_utf8_decode(src[: pos + 1], src[pos + 1 :])
            for cut in range(1, len(base)):
                self.check_utf8_decode(base[:cut], base[cut:])

    def test_utf8_decode_random(self):
        # Seeded random inputs compared against the scalar decoder, split at
        # random positions to exercise the state carried between calls
        alphabets = utf8_decode_tests().alphabets
        valid, runs, invalid = alphabets['valid'], alphabets['runs'], alphabets['invalid']
        fuzz_chars, fuzz_bytes = alphabets['fuzz_chars'], alphabets['fuzz_bytes']

        def text_with_errors(rng: random.Random) -> bytes:
            out = bytearray()
            target = rng.randint(70, 700)
            bad_rate = rng.choice((0, 0, 0.01, 0.05))
            esc_rate = rng.choice((0, 0, 0.01))
            while len(out) < target:
                r = rng.random()
                if r < bad_rate:
                    out += rng.choice(invalid)
                elif r < bad_rate + esc_rate:
                    out += b'\x1b'
                elif r < 0.3:
                    out += rng.choice(runs)
                else:
                    out += rng.choice(valid)
            return bytes(out)

        def fuzz(rng: random.Random) -> bytes:
            out = bytearray()
            for _ in range(rng.randint(1, 80)):
                r = rng.random()
                if r < 0.5:
                    out += rng.choice(fuzz_chars)
                elif r < 0.8:
                    out += rng.choice(fuzz_bytes)
                else:
                    out.append(rng.randint(0, 255))
            return bytes(out)

        for seed in range(3000):
            rng = random.Random(seed)
            data = text_with_errors(rng) if seed % 2 else fuzz(rng)
            if len(data) < 2:
                self.check_utf8_decode(data)
                continue
            cuts = sorted(rng.sample(range(1, len(data)), min(len(data) - 1, rng.choice((0, 0, 1, 3, 10)))))
            self.check_utf8_decode(*(data[a:b] for a, b in zip([0] + cuts, cuts + [len(data)])))

    def test_find_either_of_two_bytes(self):
        sizes = []
        if has_sse4_2:
            sizes.append(2)
        if has_avx2:
            sizes.append(3)
        if has_avx512:
            sizes.append(4)
        sizes.append(0)

        def test(buf, a, b, align_offset=0):
            a_, b_ = ord(a), ord(b)
            expected = test_find_either_of_two_bytes(buf, a_, b_, 1, 0)
            for sz in sizes:
                actual = test_find_either_of_two_bytes(buf, a_, b_, sz, align_offset)
                self.ae(expected, actual, f'Failed for: {buf!r} {a=} {b=} at {sz=} and {align_offset=}')

        q = 'abc'
        for off in range(64):
            test(q, '<', '>', off)
            test(q, ' ', 'b', off)
            test(q, '<', 'a', off)
            test(q, '<', 'b', off)
            test(q, 'c', '>', off)

        def tests(buf, a, b):
            for sz in (0, 16, 32, 64, 79, 128, 133):
                buf = (' ' * sz) + buf
                for align_offset in range(64):
                    test(buf, a, b, align_offset)

        tests('', '<', '>')
        tests('a', '\0', '\0')
        tests('a', '<', '>')
        tests('dsdfsfa', '1', 'a')
        tests('xa', 'a', 'a')
        tests('bbb', 'a', '1')
        tests('bba', 'a', '<')
        tests('baa', '>', 'a')

    def test_printable_ascii_run_length(self):
        impls = [1]
        if has_sse4_2:
            impls.append(2)
        if has_avx2:
            impls.append(3)
        if has_avx512:
            impls.append(4)
        impls.append(0)

        def test(text):
            expected = 0
            while expected < len(text) and ' ' <= text[expected] <= '~':
                expected += 1
            for impl in impls:
                actual = test_printable_ascii_run_length(text, impl)
                self.ae(expected, actual, f'Failed for: {text!r} at {impl=}')

        for prefix_len in (0, 1, 3, 4, 7, 8, 15, 16, 17, 31, 32, 33, 63, 64, 100):
            prefix = 'a' * prefix_len
            test(prefix)
            for bad in ('\x1b', '\n', '\x00', '\x7f', '\x1f', 'ü', '中', '😀', '\U0010ffff'):
                test(prefix + bad)
                test(prefix + bad + 'xyz')
                test(prefix + bad * 3 + prefix)

    def test_xor_data64(self):
        # varying bytes in the key and data so that alignment/key rotation bugs are caught
        base_data = bytes(range(64))
        key = bytes(range(101, 165))
        sizes = []
        if has_sse4_2:
            sizes.append(2)
        if has_avx2:
            sizes.append(3)
        if has_avx512:
            sizes.append(4)
        sizes.append(0)

        def t(key, data, align_offset=0):
            expected = test_xor64(key, data, 1, 0)
            for which_function in sizes:
                actual = test_xor64(key, data, which_function, align_offset)
                self.ae(expected, actual, f'{align_offset=} {len(data)=}')

        t(key, b'')

        for base in (b'abc', base_data, base_data * 2):
            for extra in range(len(base_data)):
                for align_offset in range(64):
                    data = base + base_data[:extra]
                    t(key, data, align_offset)

    def test_blend_pixels(self):
        rng = random.Random(0x1B7F5)
        impls = []
        if has_sse4_2:
            impls.append(2)
        if has_avx2:
            impls.append(3)
        if has_avx512:
            impls.append(4)
        impls.append(0)

        def t(kind, dst, src, color=0xFFFFFF, align_offsets=(0, 1, 2, 3, 7, 13)):
            expected = test_blend_pixels(kind, dst, src, 1, color, 0)
            for which_function in impls:
                for align_offset in align_offsets:
                    actual = test_blend_pixels(kind, dst, src, which_function, color, align_offset)
                    self.ae(expected, actual, f'{kind=} {which_function=} {align_offset=} num_pixels={len(src) // 4}')

        for num_pixels in (0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 15, 16, 17, 31, 32, 33, 63, 64, 65, 255, 256, 257):
            src = bytearray(rng.getrandbits(8) for _ in range(4 * num_pixels))
            # ensure fully transparent and fully opaque source pixels are well represented
            for i in range(num_pixels):
                if i % 5 == 0:
                    src[4 * i + 3] = 0
                elif i % 5 == 1:
                    src[4 * i + 3] = 255
            src = bytes(src)
            dst4 = bytes(rng.getrandbits(8) for _ in range(4 * num_pixels))
            dst3 = bytes(rng.getrandbits(8) for _ in range(3 * num_pixels))
            mask = bytes(rng.getrandbits(8) for _ in range(num_pixels))
            t('straight', dst4, src)
            t('opaque', dst4, src)
            t('opaque3', dst3, src)
            # keep the destination pixels 4-byte aligned for the mask variant
            t('mask', dst4, mask, color=0x123456, align_offsets=(0, 4, 12, 36))

    def test_csi_parse_simple(self):
        # The fast path for simple CSI codes must give the same results as the
        # generic CSI parser, including for codes it does not handle
        import random

        from kitty.fast_data_types import test_set_csi_parse_simple

        def param(rng):
            r = rng.random()
            if r < 0.7:
                return str(rng.randint(0, 300))
            if r < 0.8:
                return ''
            if r < 0.85:
                return '9' * rng.randint(15, 20)
            if r < 0.9:
                return '-' + str(rng.randint(0, 9))
            return rng.choice(('\n', '\x08', '\r', ' ', '$', '\x07')) + str(rng.randint(0, 9))

        def csi(rng):
            ans = '\x1b['
            if rng.random() < 0.3:
                ans += rng.choice('?><=')
            n = rng.choice((0, 1, 1, 2, 3, 5, 8)) if rng.random() < 0.99 else rng.randint(250, 260)
            for i in range(n):
                if i:
                    ans += rng.choice(';;;:')
                ans += param(rng)
            if rng.random() < 0.05:
                ans += rng.choice(' $"!')
            return ans + rng.choice('mmmHJKABCDEGbrhlsun@`dXPLMSTx~q')

        def data_for(seed):
            rng = random.Random(seed)
            return ''.join(csi(rng) if rng.random() < 0.7 else 'ab日' * rng.randint(0, 3) for _ in range(rng.randint(1, 60))).encode()

        def run(data, chunk_sizes, dump):
            s = self.create_screen(cols=20, lines=10, scrollback=10)
            cd = CmdDump() if dump else None
            pos = 0
            for sz in chunk_sizes:
                parse_bytes(s, data[pos : pos + sz], cd)
                pos += sz
            parse_bytes(s, data[pos:], cd)
            lines = tuple(s.linebuf.line(i).as_ansi() for i in range(s.lines))
            return (cd.get_result() if dump else None), lines, (s.cursor.x, s.cursor.y), s.cursor.fg, s.cursor.bg

        try:
            for seed in range(500):
                data = data_for(seed)
                rng = random.Random(seed)
                chunk_sizes = [rng.randint(1, 16) for _ in range(rng.randint(0, 8))]
                for dump in (True, False):
                    test_set_csi_parse_simple(True)
                    a = run(data, chunk_sizes, dump)
                    test_set_csi_parse_simple(False)
                    b = run(data, chunk_sizes, dump)
                    self.ae(a, b, f'seed={seed} dump={dump} data={data!r}')
        finally:
            test_set_csi_parse_simple(True)
