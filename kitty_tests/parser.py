#!/usr/bin/env python
# License: GPL v3 Copyright: 2016, Kovid Goyal <kovid at kovidgoyal.net>

import codecs
import json
import random
from binascii import hexlify
from collections.abc import Sequence
from functools import lru_cache, partial
from typing import NamedTuple

from kitty.constants import read_kitty_resource
from kitty.fast_data_types import (
    CURSOR_BLOCK,
    VT_PARSER_BUFFER_SIZE,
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

from .base import BaseTest, parse_bytes


def cnv(x):
    if isinstance(x, memoryview):
        x = str(x, 'utf-8')
    return x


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


def unescape_bytes(x: object) -> bytes:
    if not isinstance(x, str):
        raise TypeError(f'Expected an escaped byte string, got: {x!r}')
    return codecs.escape_decode(x.encode())[0]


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

    def parse_bytes_dump(self, s, x, *cmds):
        cd = CmdDump()
        if isinstance(x, str):
            x = x.encode('utf-8')
        cmds = tuple(('draw', x) if isinstance(x, str) else tuple(map(cnv, x)) for x in cmds)
        parse_bytes(s, x, cd)
        self.ae(cmds, cd.get_result())

    def test_charsets(self):
        s = self.create_screen()
        pb = partial(self.parse_bytes_dump, s)
        pb(b'\xc3')
        pb(b'\xa1', ('draw', b'\xc3\xa1'.decode('utf-8')))
        s = self.create_screen()
        pb = partial(self.parse_bytes_dump, s)
        pb('\033)0\x0e/_', ('screen_designate_charset', 1, ord('0')), ('screen_change_charset', 1), '/_')
        self.ae(str(s.line(0)), '/\xa0')
        s = self.create_screen()
        pb = partial(self.parse_bytes_dump, s)
        pb('\033(0/_', ('screen_designate_charset', 0, ord('0')), '/_')
        self.ae(str(s.line(0)), '/\xa0')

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

    def test_simple_parsing(self):
        s = self.create_screen()
        pb = partial(self.parse_bytes_dump, s)

        pb('12', '12')
        self.ae(str(s.line(0)), '12')
        self.ae(s.cursor.x, 2)
        pb('3456', '3456')
        self.ae(str(s.line(0)), '12345')
        self.ae(str(s.line(1)), '6')
        pb(b'\n123\n\r45', ('screen_linefeed',), '123', ('screen_linefeed',), ('screen_carriage_return',), '45')
        self.ae(str(s.line(1)), '6')
        self.ae(str(s.line(2)), ' 123')
        self.ae(str(s.line(3)), '45')
        pb(b'\rabcde', ('screen_carriage_return',), 'abcde')
        self.ae(str(s.line(3)), 'abcde')
        pb('\rßxyz1', ('screen_carriage_return',), 'ßxyz1')
        self.ae(str(s.line(3)), 'ßxyz1')
        pb('ニチ ', 'ニチ ')
        self.ae(str(s.line(4)), 'ニチ ')
        s.reset()
        self.assertFalse(str(s.line(1)) + str(s.line(2)) + str(s.line(3)))
        c1_controls = '\x84\x85\x88\x8d\x8e\x8f\x90\x96\x97\x98\x9a\x9b\x9c\x9d\x9e\x9f'
        pb(c1_controls, c1_controls)
        self.assertFalse(str(s.line(1)) + str(s.line(2)) + str(s.line(3)))
        pb('😀'.encode()[:-1])
        pb('\x1b\x1b%a', '\ufffd', ('Unknown char after ESC: 0x1b',), ('draw', '%a'))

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

    def test_esc_codes(self):
        s = self.create_screen()
        pb = partial(self.parse_bytes_dump, s)
        pb('12\033Da', '12', ('screen_index',), 'a')
        self.ae(str(s.line(0)), '12')
        self.ae(str(s.line(1)), '  a')
        pb('\033xa', ('Unknown char after ESC: 0x%x' % ord('x'),), 'a')
        pb('\033c123', ('screen_reset',), '123')
        self.ae(str(s.line(0)), '123')
        pb('\033.\033a', ('Unhandled charset related escape code: 0x2e 0x1b',), 'a')

    def test_csi_codes(self):
        s = self.create_screen()
        pb = partial(self.parse_bytes_dump, s)
        pb('abcde', 'abcde')
        s.cursor_move(5)
        pb('x\033[2@y', 'x', ('screen_insert_characters', 2), 'y')
        self.ae(str(s.line(0)), 'xy bc')
        pb('x\033[2;7@y', 'x', ('CSI code @ has 2 > 1 parameters',), 'y')
        pb('x\033[2;-7@y', 'x', ('CSI code @ has 2 > 1 parameters',), 'y')
        pb('x\033[-0001234567890@y', 'x', ('CSI code @ is not allowed to have negative parameter (-1234567890)',), 'y')
        pb('x\033[2-3@y', 'x', ('Invalid character in CSI: 3 (0x33), ignoring the sequence',), '@y')
        pb('x\033[@y', 'x', ('screen_insert_characters', 1), 'y')
        pb('x\033[345@y', 'x', ('screen_insert_characters', 345), 'y')
        pb('x\033[345;@y', 'x', ('screen_insert_characters', 345), 'y')
        pb('\033[H', ('screen_cursor_position', 1, 1))
        self.ae(s.cursor.x, 0), self.ae(s.cursor.y, 0)
        pb('\033[4H', ('screen_cursor_position', 4, 1))
        pb('\033[4;0H', ('screen_cursor_position', 4, 0))
        pb('\033[3;2H', ('screen_cursor_position', 3, 2))
        pb('\033[3;2;H', ('screen_cursor_position', 3, 2))
        pb('\033[00000000003;0000000000000002H', ('screen_cursor_position', 3, 2))
        self.ae(s.cursor.x, 1), self.ae(s.cursor.y, 2)
        pb('\033[0001234567890H', ('screen_cursor_position', 1234567890, 1))
        pb('\033[J', ('screen_erase_in_display', 0, 0))
        pb('\033[?J', ('screen_erase_in_display', 0, 1))
        pb('\033[?2J', ('screen_erase_in_display', 2, 1))
        pb('\033[h')
        pb('\033[20;4h', ('screen_set_mode', 20, 0), ('screen_set_mode', 4, 0))
        pb('\033[?1000;1004h', ('screen_set_mode', 1000, 1), ('screen_set_mode', 1004, 1))
        pb('\033[20;4;20l', ('screen_reset_mode', 20, 0), ('screen_reset_mode', 4, 0), ('screen_reset_mode', 20, 0))
        pb('\033[=c', ('report_device_attributes', 0, 61))
        s.reset()

        def sgr(*params):
            return (('select_graphic_rendition', f'{x}') for x in params)

        pb('\033[1;2;3;4;7;9;34;44m', *sgr('1;2;3;4;7;9;34;44'))
        for attr in 'bold italic reverse strikethrough dim'.split():
            self.assertTrue(getattr(s.cursor, attr), attr)
        self.ae(s.cursor.decoration, 1)
        self.ae(s.cursor.fg, 4 << 8 | 1)
        self.ae(s.cursor.bg, 4 << 8 | 1)
        pb('\033[38;5;1;48;5;7m', ('select_graphic_rendition', '38:5:1'), ('select_graphic_rendition', '48:5:7'))
        self.ae(s.cursor.fg, 1 << 8 | 1)
        self.ae(s.cursor.bg, 7 << 8 | 1)
        pb('\033[38;2;1;2;3;48;2;7;8;9m', ('select_graphic_rendition', '38:2:1:2:3'), ('select_graphic_rendition', '48:2:7:8:9'))
        self.ae(s.cursor.fg, 1 << 24 | 2 << 16 | 3 << 8 | 2)
        self.ae(s.cursor.bg, 7 << 24 | 8 << 16 | 9 << 8 | 2)
        pb('\033[0;2m', *sgr('0;2'))
        pb('\033[;2m', *sgr('0;2'))
        pb('\033[m', *sgr('0'))
        pb('\033[1;;2m', *sgr('1;0;2'))
        pb('\033[38;5;1m', ('select_graphic_rendition', '38:5:1'))
        pb('\033[58;2;1;2;3m', ('select_graphic_rendition', '58:2:1:2:3'))
        pb('\033[38;2;1;2;3m', ('select_graphic_rendition', '38:2:1:2:3'))
        pb('\033[1001:2:1:2:3m', ('select_graphic_rendition', '1001:2:1:2:3'))
        pb(
            '\033[38:2:1:2:3;48:5:9;58;5;7m',
            ('select_graphic_rendition', '38:2:1:2:3'),
            ('select_graphic_rendition', '48:5:9'),
            ('select_graphic_rendition', '58:5:7'),
        )
        s.reset()
        pb('\033[1;2;3;4:5;7;9;34;44m', *sgr('1;2;3', '4:5', '7;9;34;44'))
        for attr in 'bold italic reverse strikethrough dim'.split():
            self.assertTrue(getattr(s.cursor, attr), attr)
        self.ae(s.cursor.decoration, 5)
        c = s.callbacks
        pb('\033[5n', ('report_device_status', 5, 0))
        self.ae(c.wtcbuf, b'\033[0n')
        c.clear()
        pb('\033[6n', ('report_device_status', 6, 0))
        self.ae(c.wtcbuf, b'\033[1;1R')
        pb('12345', '12345')
        c.clear()
        pb('\033[6n', ('report_device_status', 6, 0))
        self.ae(c.wtcbuf, b'\033[2;1R')
        c.clear()
        s.cursor_key_mode = True
        pb('\033[?1$p', ('report_mode_status', 1, 1))
        self.ae(c.wtcbuf, b'\033[?1;1$y')
        pb('\033[?1l', ('screen_reset_mode', 1, 1))
        self.assertFalse(s.cursor_key_mode)
        c.clear()
        pb('\033[?1$p', ('report_mode_status', 1, 1))
        self.ae(c.wtcbuf, b'\033[?1;2$y')
        pb('\033[2;4r', ('screen_set_margins', 2, 4))
        c.clear()
        pb('\033[14t', ('screen_report_size', 14, 0))
        pb('\033[14;2t', ('screen_report_size', 14, 2))
        self.ae(c.wtcbuf, b'\033[4;100;50t\033[4;100;50t')
        self.ae(s.margin_top, 1), self.ae(s.margin_bottom, 3)
        pb('\033[r', ('screen_set_margins', 0, 0))
        self.ae(s.margin_top, 0), self.ae(s.margin_bottom, 4)
        pb('\033[1 q', ('screen_set_cursor', 1, ord(' ')))
        self.assertTrue(s.cursor.blink)
        self.ae(s.cursor.shape, CURSOR_BLOCK)

        s.reset()
        pb('\033[3 @', ('Shift left escape code not implemented',))
        pb('\033[3 A', ('Shift right escape code not implemented',))
        pb('\033[3;4 S', ('Select presentation directions escape code not implemented',))
        pb('\033[1T', ('screen_reverse_scroll', 1))
        pb('\033[T', ('screen_reverse_scroll', 1))
        pb('\033[+T', ('screen_reverse_scroll_and_fill_from_scrollback', 1))

        c.clear()
        pb('\033[?2026$p', ('report_mode_status', 2026, 1))
        self.ae(c.wtcbuf, b'\x1b[?2026;2$y')
        c.clear()
        pb('\033[?2026h', ('screen_set_mode', 2026, 1))
        pb('\033[?2026$p', ('report_mode_status', 2026, 1))
        self.ae(c.wtcbuf, b'\x1b[?2026;1$y')
        pb('\033[?2026l', ('screen_reset_mode', 2026, 1))
        c.clear()
        pb('\033[?2026$p', ('report_mode_status', 2026, 1))
        self.ae(c.wtcbuf, b'\x1b[?2026;2$y')

        c.clear()
        pb('\033[?998n', ('report_device_status', 998, 1))
        self.ae(c.wtcbuf, b'\x1b[?999;1n')
        c.clear()
        pb('\033[?2033h', ('screen_set_mode', 2033, 1))
        self.ae(c.wtcbuf, b'\x1b[?999;1n')
        c.clear()
        pb('\033[?2033$p', ('report_mode_status', 2033, 1))
        self.ae(c.wtcbuf, b'\x1b[?2033;1$y')
        pb('\033[?2033l', ('screen_reset_mode', 2033, 1))

    def test_malformed_csi_subparam_does_not_corrupt_sgr(self):
        # Regression for #10434: \e[?:m sets is_sub_param[0]=true in the CSI
        # state. reset_csi must clear that flag so the next SGR isn't rejected.
        s = self.create_screen()
        parse_bytes(s, b'\033[?:m\033[31m')
        self.ae(s.cursor.fg, 1 << 8 | 1)  # red (ANSI color 1)

    def test_csi_separator_after_max_params(self):
        # A ':' or ';' immediately after the last allowed CSI parameter must
        # not write past the end of is_sub_param
        s = self.create_screen()
        pb = partial(self.parse_bytes_dump, s)
        too_many = ('CSI escape code has too many parameters, ignoring it',)
        pb('\033[' + '1;' * 255 + '1:2m\033[31m', too_many, ('select_graphic_rendition', '31'))
        pb('\033[' + '1;' * 256 + 'm\033[31m', ('select_graphic_rendition', ';'.join('1' * 256)), ('select_graphic_rendition', '31'))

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

    def test_csi_code_rep(self):
        s = self.create_screen(8)
        pb = partial(self.parse_bytes_dump, s)
        pb('\033[1b', ('screen_repeat_character', 1))
        self.ae(str(s.line(0)), '')
        pb('x\033[7b', 'x', ('screen_repeat_character', 7))
        self.ae(str(s.line(0)), 'xxxxxxxx')
        pb('\033[1;3H', ('screen_cursor_position', 1, 3))
        pb('\033[byz\033[b', ('screen_repeat_character', 1), 'yz', ('screen_repeat_character', 1))
        # repeat 'x' at 3, then 'yz' at 4-5, then repeat 'z' at 6
        self.ae(str(s.line(0)), 'xxxyzzxx')
        s.reset()
        pb(' \033[3b', ' ', ('screen_repeat_character', 3))
        self.ae(str(s.line(0)), '    ')
        s.reset()
        pb('\t\033[b', ('screen_tab',), ('screen_repeat_character', 1))
        self.ae(str(s.line(0)), '\t')
        s.reset()
        b']]]]]]]]]]]]]]]]]]]]]]]]]]]]]]]]]]]]]]]]]]]]]]]]]]]'

    def test_osc_codes(self):
        s = self.create_screen()
        pb = partial(self.parse_bytes_dump, s)
        c = s.callbacks
        pb('a\033]2;x\\ryz\033\\bcde', 'a', ('set_title', 'x\\ryz'), 'bcde')
        self.ae(str(s.line(0)), 'abcde')
        self.ae(c.titlebuf, ['x\\ryz'])
        c.clear()
        pb('\033]\x07', ('set_title', ''), ('set_icon', ''))
        self.ae(c.titlebuf, ['']), self.ae(c.iconbuf, '')
        pb('1\033]ab\x072', '1', ('set_title', 'ab'), ('set_icon', 'ab'), '2')
        self.ae(c.titlebuf, ['', 'ab']), self.ae(c.iconbuf, 'ab')
        c.clear()
        pb('\033]2;;;;\x07', ('set_title', ';;;'))
        self.ae(c.titlebuf, [';;;'])
        c.clear()
        pb('\033]2;\x07', ('set_title', ''))
        self.ae(c.titlebuf, [''])
        pb('\033]110\x07', ('set_dynamic_color', 110, ''))
        self.ae(c.colorbuf, '')
        c.clear()
        pb('\033]9;\x07', ('desktop_notify', 9, ''))
        pb('\033]9;test it with a nice long string\x07', ('desktop_notify', 9, 'test it with a nice long string'))
        pb('\033]99;moo=foo;test it\x07', ('desktop_notify', 99, 'moo=foo;test it'))
        self.ae(c.notifications, [(9, ''), (9, 'test it with a nice long string'), (99, 'moo=foo;test it')])
        c.clear()
        pb('\033]8;;\x07', ('set_active_hyperlink', None, None))
        pb('\033]8moo\x07', ('Ignoring malformed OSC 8 code',))
        pb('\033]8;moo\x07', ('Ignoring malformed OSC 8 code',))
        pb('\033]8;id=xyz;\x07', ('set_active_hyperlink', 'xyz', None))
        pb('\033]8;moo:x=z:id=xyz:id=abc;http://yay;.com\x07', ('set_active_hyperlink', 'xyz', 'http://yay;.com'))
        pb(b'\033]8;id=a\xffb;http://x/\xffa\xe4\xb8b\xe4\xb8\x07', ('set_active_hyperlink', 'a\ufffdb', 'http://x/\ufffda\ufffdb\ufffd'))
        c.clear()
        payload = '1' * 1024
        pb(f'\033]52;p;{payload}\x07', ('clipboard_control', 52, f'p;{payload}'))
        c.clear()
        pb('\033]52;p;xyz\x07', ('clipboard_control', 52, 'p;xyz'))
        c.clear()
        pb('\033]22;?__current__\x07', ('set_dynamic_color', 22, '?__current__'))
        c.clear()
        pb('\033]7501;?\033\\', ('program_status_report', '?'))
        pb('\033]7501;state=working:progress=40\x07', ('program_status_report', 'state=working:progress=40'))
        self.ae(c.program_status_reports, ['?', 'state=working:progress=40'])
        pb('\033]5524;i=x1\033\\', ('activation_token_request', 'i=x1'))
        pb('\033]5524;i=x2:p=?\x07', ('activation_token_request', 'i=x2:p=?'))
        self.ae(c.activation_token_requests, ['i=x1', 'i=x2:p=?'])

    def test_dcs_codes(self):
        s = self.create_screen()
        c = s.callbacks
        pb = partial(self.parse_bytes_dump, s)
        q = hexlify(b'kind').decode('ascii')
        pb(f'a\033P+q{q}\033\\bcde', 'a', ('screen_request_capabilities', 43, q), 'bcde')
        self.ae(str(s.line(0)), 'abcde')
        self.ae(c.wtcbuf, '1+r{}={}'.format(q, '1b5b313b3242').encode('ascii'))
        c.clear()
        pb('\033P$q q\033\\', ('screen_request_capabilities', ord('$'), ' q'))
        self.ae(c.wtcbuf, b'\033P1$r1 q\033\\')
        c.clear()
        pb('\033P$qm\033\\', ('screen_request_capabilities', ord('$'), 'm'))
        self.ae(c.wtcbuf, b'\033P1$rm\033\\')
        for sgr in '0;34;102;1;2;3;4 0;38:5:200;58:2:10:11:12'.split():
            expected = set(sgr.split(';'))
            c.clear()
            parse_bytes(s, f'\033[{sgr}m\033P$qm\033\\'.encode('ascii'))
            r = c.wtcbuf.decode('ascii').partition('r')[2].partition('m')[0]
            self.ae(expected, set(r.split(';')))
        c.clear()
        pb('\033P$qr\033\\', ('screen_request_capabilities', ord('$'), 'r'))
        self.ae(c.wtcbuf, f'\033P1$r{s.margin_top + 1};{s.margin_bottom + 1}r\033\\'.encode('ascii'))
        c.clear()
        # Invalid DECRQSS queries must not be echoed back (CVE-2008-2383)
        malicious_query = 'm\033[6n'
        pb(f'\033P$q{malicious_query}\033\\', ('screen_request_capabilities', ord('$'), malicious_query))
        self.ae(c.wtcbuf, b'\033P0$r\033\\')
        self.assertNotIn(malicious_query.encode('ascii'), c.wtcbuf)
        pb('\033P@kitty-cmd{abc\033\\', ('handle_remote_cmd', '{abc'))
        p = base64_encode('abcd').decode()
        pb(f'\033P@kitty-print|{p}\033\\', ('handle_remote_print', p))
        self.ae(['abcd'], s.callbacks.printbuf)

        c.clear()
        pb('\033[?2026$p', ('report_mode_status', 2026, 1))
        self.ae(c.wtcbuf, b'\x1b[?2026;2$y')
        pb('\033P=1s\033\\', ('screen_start_pending_mode',))
        c.clear()
        pb('\033[?2026$p', ('report_mode_status', 2026, 1))
        self.ae(c.wtcbuf, b'\x1b[?2026;1$y')
        pb('\033P=2s\033\\', ('screen_stop_pending_mode',))
        c.clear()
        pb('\033[?2026$p', ('report_mode_status', 2026, 1))
        self.ae(c.wtcbuf, b'\x1b[?2026;2$y')

    def test_oth_codes(self):
        s = self.create_screen()
        pb = partial(self.parse_bytes_dump, s)
        pb('a\033_+\\+\033\\bcde', ('draw', 'a'), ('Unrecognized APC code: 0x2b',), ('draw', 'bcde'))
        pb('a\033^+\\+\033\\bcde', ('draw', 'a'), ('Unrecognized PM code: 0x2b',), ('draw', 'bcde'))
        pb('a\033X+\\+\033\\bcde', ('draw', 'a'), ('Unrecognized SOS code: 0x2b',), ('draw', 'bcde'))

    def test_graphics_command(self):
        from base64 import standard_b64encode

        def enc(x):
            return standard_b64encode(x.encode('utf-8') if isinstance(x, str) else x).decode('ascii')

        def c(**k):
            for p, v in tuple(k.items()):
                if isinstance(v, str) and p != 'payload':
                    k[p] = v.encode('ascii')
            for f in 'action delete_action transmission_type compressed report_supported'.split():
                k.setdefault(f, b'\0')
            for f in (
                'format more id data_sz data_offset width height x_offset y_offset data_height data_width cursor_movement'
                ' num_cells num_lines cell_x_offset cell_y_offset z_index placement_id image_number quiet unicode_placement'
                ' parent_id parent_placement_id usage_hints offset_from_parent_x offset_from_parent_y'
            ).split():
                k.setdefault(f, 0)
            p = k.pop('payload', '')
            k[''] = p
            return ('graphics_command', k)

        def t(cmd, **kw):
            pb('\033_G{};{}\033\\'.format(cmd, enc(kw.get('payload', ''))), c(**kw))

        def e(cmd, err):
            pb(f'\033_G{cmd}\033\\', (err,))

        s = self.create_screen()
        pb = partial(self.parse_bytes_dump, s)
        uint32_max = 2**32 - 1
        t('i=%d' % uint32_max, id=uint32_max)
        t('i=3,p=4', id=3, placement_id=4)
        e('i=%d' % (uint32_max + 1), 'Malformed GraphicsCommand control block, number is too large')
        pb('\033_Gi=12\033\\', c(id=12))
        t('a=t,t=d,s=100,z=-9', payload='X', action='t', transmission_type='d', data_width=100, z_index=-9)
        t('a=t,t=d,s=100,z=9', payload='payload', action='t', transmission_type='d', data_width=100, z_index=9)
        t('a=t,t=d,s=100,z=9,q=2', action='t', transmission_type='d', data_width=100, z_index=9, quiet=2)
        t('N=1', usage_hints=1)
        t('a=q,e=f', action='q', report_supported='f')
        e(',s=1', 'Malformed GraphicsCommand control block, invalid key character: 0x2c')
        e('W=1', 'Malformed GraphicsCommand control block, invalid key character: 0x57')
        e('1=1', 'Malformed GraphicsCommand control block, invalid key character: 0x31')
        e('a=t,,w=2', 'Malformed GraphicsCommand control block, invalid key character: 0x2c')
        e('s', 'Malformed GraphicsCommand control block, no = after key')
        e('s=', 'Malformed GraphicsCommand control block, expecting an integer value')
        e('s==', 'Malformed GraphicsCommand control block, expecting an integer value for key: s')
        e('s=1=', 'Malformed GraphicsCommand control block, expecting a , or semi-colon after a value, found: 0x3d')

    def test_smooth_scroll_command(self):
        from kitty.fast_data_types import SMOOTH_SCROLL_CODE

        def c(**k):
            for f in ('action', 'query_action', 'orientation'):
                k[f] = k.get(f, '\0').encode('ascii')
            for f in 'id x y width height capacity private_overflow delta'.split():
                k.setdefault(f, 0)
            k.setdefault('position', -(2**31))  # not specified
            return ('smooth_scroll_command', k)

        def t(cmd, **kw):
            pb(f'\033]{SMOOTH_SCROLL_CODE};{cmd}\033\\', c(**kw))

        def e(cmd, err):
            pb(f'\033]{SMOOTH_SCROLL_CODE};{cmd}\033\\', (err,))

        s = self.create_screen()
        pb = partial(self.parse_bytes_dump, s)
        t('a=d:i=1:x=2:y=3:w=4:h=5:o=h:k=2:p=1', action='d', id=1, x=2, y=3, width=4, height=5, orientation='h', capacity=2, private_overflow=1)
        t('a=s:i=1:d=-17', action='s', id=1, delta=-17)
        t('a=s:i=1:d=17', action='s', id=1, delta=17)
        t('a=s:i=1:P=-17', action='s', id=1, position=-17)
        t('a=d:i=1:P=0', action='d', id=1, position=0)
        t('a=s:P=2147483647', action='s', position=2**31 - 1)
        t('a=s:P=-2147483648', action='s')  # out of the range of positions, same as not specified
        t('a=r', action='r')
        t('a=q:e=Z', action='q', query_action='Z')
        t('a=s:d=-2147483648', action='s', delta=-(2**31))
        t('a=s:d=2147483647', action='s', delta=2**31 - 1)
        e('a=s:d=2147483648', 'Malformed SmoothScrollCommand control block, number is too large')
        e('a=s:d=-2147483649', 'Malformed SmoothScrollCommand control block, number is too large')
        e('a=x', 'Malformed SmoothScrollCommand control block, unknown flag value for action: 0x78')
        e('a=d:o=x', 'Malformed SmoothScrollCommand control block, unknown flag value for orientation: 0x78')
        e('a=d:Z=1', 'Malformed SmoothScrollCommand control block, invalid key character: 0x5a')
        e('a=d,i=1', 'Malformed SmoothScrollCommand control block, expecting a : or semi-colon after a value, found: 0x2c')
        e('a=s:i=1;payload', 'Malformed SmoothScrollCommand control block, expecting a : or semi-colon after a value, found: 0x3b')

    def test_deccara(self):
        s = self.create_screen()
        pb = partial(self.parse_bytes_dump, s)
        pb('\033[$r', ('deccara', '0;0;0;0;0'))
        pb(
            '\033[;;;;4:3;38:5:10;48:2:1:2:3;1$r',
            ('deccara', '0;0;0;0;4:3'),
            ('deccara', '0;0;0;0;38:5:10'),
            ('deccara', '0;0;0;0;48:2:1:2:3'),
            ('deccara', '0;0;0;0;1'),
        )
        for y in range(s.lines):
            line = s.line(y)
            for x in range(s.columns):
                c = line.cursor_from(x)
                self.ae(c.bold, True)
                self.ae(c.italic, False)
                self.ae(c.decoration, 3)
                self.ae(c.fg, (10 << 8) | 1)
                self.ae(c.bg, (1 << 24 | 2 << 16 | 3 << 8 | 2))
        self.ae(s.line(0).cursor_from(0).bold, True)
        pb('\033[1;2;2;3;22;39$r', ('deccara', '1;2;2;3;22;39'))
        self.ae(s.line(0).cursor_from(0).bold, True)
        line = s.line(0)
        for x in range(1, s.columns):
            c = line.cursor_from(x)
            self.ae(c.bold, False)
            self.ae(c.fg, 0)
        line = s.line(1)
        for x in range(0, 3):
            c = line.cursor_from(x)
            self.ae(c.bold, False)
        self.ae(line.cursor_from(3).bold, True)
        pb('\033[2*x\033[3;2;4;3;34$r\033[*x', ('screen_decsace', 2), ('deccara', '3;2;4;3;34'), ('screen_decsace', 0))
        for y in range(2, 4):
            line = s.line(y)
            for x in range(s.columns):
                self.ae(line.cursor_from(x).fg, (10 << 8 | 1) if x < 1 or x > 2 else (4 << 8) | 1)
        # out of range or inverted single line regions must not touch anything
        before = [[s.line(y).cursor_from(x).bold for x in range(s.columns)] for y in range(s.lines)]
        for seq in ('\033[100;1;100;5;22$r', '\033[99999999;1;99999999;5;22$r', '\033[10;20;10;2;22$r', '\033[3;4;3;2;22$r'):
            parse_bytes(s, seq.encode())
            after = [[s.line(y).cursor_from(x).bold for x in range(s.columns)] for y in range(s.lines)]
            self.ae(before, after, seq)

    def test_cht_large_count(self):
        s = self.create_screen(cols=80)
        parse_bytes(s, b'\033[3I')
        self.ae(s.cursor.x, 24)
        parse_bytes(s, b'\033[2147483647I')
        self.ae(s.cursor.x, s.columns - 1)

    def test_bidi_controls(self):
        s = self.create_screen()
        c = s.callbacks
        pb = partial(self.parse_bytes_dump, s)
        pb('\033[2 k\033[ k', ('screen_set_bidi_direction', 2, 0), ('screen_set_bidi_direction', 0, 0))
        pb('\033[2;5 k\033[;1 k', ('screen_set_bidi_direction', 2, 5), ('screen_set_bidi_direction', 0, 1))
        pb('\033[1;2;3 k', ('CSI code k has 3 > 2 parameters',))
        pb('\033[?1 k', ("Unknown CSI k sequence with start and end modifiers: '?' ' '",))
        pb('\033[4;8h\033[?2501l', ('screen_set_mode', 4, 0), ('screen_set_mode', 8, 0), ('screen_reset_mode', 2501, 1))
        for setup, bdsm, auto in (('', 1, 2), ('\033[?2501h', 1, 1), ('\033[8l', 2, 1), ('\033[?2501l', 2, 2)):
            c.clear()
            parse_bytes(s, f'{setup}\033[8$p\033[?2501$p'.encode())
            self.ae(c.wtcbuf, f'\033[8;{bdsm}$y\033[?2501;{auto}$y'.encode(), setup)
        s = self.create_screen(options={'force_ltr': True})
        parse_bytes(s, b'\033[8h\033[?2501h\033[8$p\033[?2501$p')
        self.ae(s.callbacks.wtcbuf, b'\033[8;4$y\033[?2501;4$y')
