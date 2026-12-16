#!/usr/bin/env python
# License: GPL v3 Copyright: 2026, kitty contributors

import random
import re
from itertools import product

from .base import BaseTest, draw_multicell, parse_bytes

NONE, LTR, RTL = (0, False, False), (1, False, False), (1, True, False)
LRM, RLM = '\u200e', '\u200f'
IA = '\x1b[8h\x1b[?2501h'
CUP = '\x1b[{};1H'.format  # 1-based row


def pb(s, data):
    parse_bytes(s, data.encode())


class TestBidi(BaseTest):
    def test_shared_data(self):
        self.run_shared_tests('bidi_tests.json')

    def screen(self, cols=10, lines=5, **opts):
        return self.create_screen(cols=cols, lines=lines, options=opts)

    def records(self, s, *rows):
        return [s.test_bidi_line_record(y) for y in rows]

    def written(self, data, *rows, cols=10):
        s = self.screen(cols=cols)
        pb(s, data)
        return self.records(s, *rows)

    def modes(self, s):
        # BDSM and ?2501 as DECRQM reports them: 1 set, 2 reset
        s.callbacks.clear()
        pb(s, '\x1b[8$p\x1b[?2501$p')
        return tuple(int(m) for m in re.findall(rb';(\d)\$y', s.callbacks.wtcbuf))

    def test_stamp(self):
        # a row is stamped by the first char drawn into it in bidi mode, with the controls current then; explicit writes keep it
        s = self.screen()
        pb(s, 'a\x1b[8h' + CUP(2) + 'b\x1b[8l' + CUP(2) + 'c' + CUP(4) + 'd')
        self.ae(self.records(s, 0, 1, 3), [NONE, LTR, NONE])
        self.ae(self.written('\x1b[8ha\r\n\x1b[8lb', 0, 1), [LTR, NONE])  # the LF writes nothing to row 1
        self.ae(self.written('\x1b[8h\x1b[8l' + CUP(4) + 'c', 3), [NONE])
        self.ae(self.written('\x1b[8h \x1b[2 k', 0), [LTR])  # a written space is text
        self.ae(self.written('\x1b[8ha\r\n\x1b[2 kb', 0, 1), [LTR, RTL])
        self.ae(self.written('\x1b[8h\x1b[2 ka\x1b[1 k\x1b[?2501h' + CUP(1) + 'b', 0), [RTL])
        self.ae(self.written('\x1b[8h\x1b[2 k\x1b[3 ka', 0), [RTL])  # SCP 3 is ignored
        self.ae(self.written('\x1b[8h\x1b[2 k\x1b[ ka', 0), [LTR])
        self.ae(self.written('\x1b[8h\x1b[?2501ha', 0), [(1, False, True)])
        # mode changes leave records alone
        self.ae(self.written('\x1b[8h\x1b[?2501h\x1b[?s\x1b[?2501la\r\nb\r\x1b[K\x1b[?r', 0, 1), [LTR, NONE])
        self.ae(self.written('\x1b[8h\x1b[?1049h\x1b[8ha\r\nb\r\x1b[K\x1b[?1049l\x1b[?47h', 0, 1), [LTR, NONE])
        # an overlay line writes no record
        s = self.screen()
        pb(s, '\x1b[8h')
        s.test_draw_overlay_line('xy', 0, 2)
        self.ae(self.records(s, 2), [NONE])
        pb(s, CUP(3) + 'z')
        self.ae(self.records(s, 2), [LTR])
        # under force_ltr nothing is recorded or stored, a leading LRM is dropped, and DECRQM answers 4
        s = self.screen(force_ltr=True)
        pb(s, '\x1b[8h\x1b[?2501h\x1b[2 k\u200eabc')
        self.ae((self.records(s, 0), s.cpu_cells(0, 0)['text'], self.modes(s)), ([NONE], 'a', (4, 4)))
        # a multicell char stamps every row it covers, the row a later write lands on below it too
        s = self.screen()
        pb(s, '\x1b[8h' + CUP(2))
        draw_multicell(s, 'a', scale=2)
        self.ae(self.records(s, 0, 1, 2, 3), [NONE, LTR, LTR, NONE])
        s = self.screen(cols=2)
        draw_multicell(s, 'a', scale=2)
        pb(s, CUP(2) + '\x1b[8hX')
        self.ae(self.records(s, 0, 1, 2), [NONE, NONE, LTR])

    def test_writes_are_recorded_while_mode_is_on_or_a_record_is_held(self):
        s = self.screen()
        self.assertFalse(s.test_writes_are_recorded())
        pb(s, '\x1b[8h\x1b[8l')
        self.assertFalse(s.test_writes_are_recorded())
        pb(s, '\x1b[8h')
        self.assertTrue(s.test_writes_are_recorded())
        s = self.screen()
        pb(s, '\x1b[8ha\x1b[8l')
        self.assertTrue(s.test_writes_are_recorded())

    def test_controls_mark_nothing_dirty(self):
        s = self.screen()
        pb(s, '\x1b[8ha\r\nb\r\x1b[K')
        s.reset_dirty()
        dirty = s.linebuf.dirty_lines()
        for combo in product(('\x1b[8h', '\x1b[8l', '\x1b[0 k', '\x1b[1 k', '\x1b[2 k', '\x1b[?2501h', '\x1b[?2501l'), repeat=3):
            pb(s, ''.join(combo))
            self.ae(s.linebuf.dirty_lines(), dirty, combo)
        self.ae(self.records(s, 1), [NONE])

    def test_erase_to_marks_only_clears_record(self):
        # An erase that leaves nothing but a leading mark's column leaves the row blank, so the record goes as it does for the
        # same stream without the mark, and text written once the mode is off is not reordered.
        for controls in ('', '\x1b[?2501h\x1b[2 k'):
            screens = []
            for mark in (LRM, ''):
                s = self.screen()
                pb(s, '\x1b[8h' + controls + mark + '\x1b[1;3Ha\x1b[1;2H\x1b[K')
                self.ae(self.records(s, 0), [NONE], f'{controls!r} mark {mark!r}')
                pb(s, '\x1b[8l\rאב')
                screens.append(s)
            marked, plain = screens
            self.ae((str(marked.line(0)), marked.cpu_cells(0, 0)['text']), (str(plain.line(0)), plain.cpu_cells(0, 0)['text']))

    def test_writes_to_rows_without_text(self):
        # Seeded random streams of operations that remove, move and write text, with no leading mark, whose direction on a row
        # without text is kept until text comes. After each operation one writer writes to a row whose cells hold no text, and
        # the row then has the record the same write gives on a fresh screen. DECALN clears the attributes of every row. Text that
        # comes back from the kept columns of a horizontally scrolling region has no record.
        ops = (
            *('\x1b[{y};{x}H', '\x1b[{y}H', 'a', 'אב', '中', 'z ', 'b\x1b[2b', '\t', '\r', '\n', '\x1bM'),
            *(f'\x1b]66;{t}\x07' for t in ('s=2;א', 's=2;ab', 's=3;א', 's=4;z', 'w=1;z', 'w=2;中')),
            '\x1b[{y};99H\x1b]66;w=1;z\x07',
            '\x1b[{y};99H☺️',
            '☺️',
            *('\x1b[0K', '\x1b[1K', '\x1b[2K', '\x1b[{n}X', '\x1b[{y};{x}H\x1b[{n}@', '\x1b[{y};{x}H\x1b[{n}P'),
            *('\x1b[0J', '\x1b[1J', '\x1b[2J', '\x1b[3J', '\x1b[{n}L', '\x1b[{n}M', '\x1b[{n}S', '\x1b[{n}T', '\x1b[+T'),
            '\x1b[{top};{bottom}r',
            '\x1b[r',
            *('\x1b[8h', '\x1b[8l', IA, '\x1b[?2501l', '\x1b[2 k', '\x1b[1 k', '\x1b[ k'),
            *('\x1b[?1049h', '\x1b[?1049l', '\x1b]133;A\x07', 'resize', 'clear_scrollback', 'erase_last_command'),
            *('define region', 'scroll region', 'scroll region', 'remove region'),
        )
        modes = ('\x1b[8l', *(f'\x1b[8h{scp}{auto}' for scp in ('\x1b[2 k', '\x1b[1 k') for auto in ('\x1b[?2501h', '\x1b[?2501l')))

        def region(rng, s, o):
            # a vertical region using the scrollback, full width with kept rows, narrow, or a horizontal one; scrolled by whole
            # cells or fractions, either way
            rid = rng.choice((1, 2))
            if o == 'scroll region':
                return ('smooth_scroll', rid, rng.choice((-45, -25, -20, -13, -10, -5, -3, 3, 5, 10, 13, 20, 25, 45)))
            if o == 'remove region':
                return ('smooth_scroll_remove', rid)
            shape = rng.choice(('history', 'kept rows', 'narrow', 'horizontal', 'horizontal full'))
            top = 0 if shape == 'history' else rng.randrange(s.lines)
            bottom = rng.randrange(top + 1, s.lines + 1)
            left = rng.randrange(s.columns - 1) if shape in ('narrow', 'horizontal') else 0
            right = rng.randrange(left + 1, s.columns + 1) if shape in ('narrow', 'horizontal') else s.columns
            horizontal = shape.startswith('horizontal')
            capacity = rng.randrange(1, min(right - left if horizontal else bottom - top, 3) + 1)
            return ('smooth_scroll_define', rid, left, top, right, bottom, capacity, shape == 'kept rows', horizontal)

        def writer(rng, s, y):
            # data writing to row y, which stays where it is
            x = rng.randrange(s.columns - 1) + 1
            kind = rng.choice(('text', 'osc66', 'widened', 'cht', 'decaln', 'kept columns') if y else ('text', 'osc66', 'cht', 'decaln', 'kept columns'))
            if kind == 'kept columns':
                # text written to the row, moved wholly into the two kept columns of a horizontally scrolling region and back
                text = f'\x1b[{y + 1};1H' + rng.choice(('ab', 'אב', '中'))
                moves = ('smooth_scroll_remove', 1), ('smooth_scroll_remove', 2), ('smooth_scroll_define', 3, 0, y, s.columns, y + 1, 2, False, True)
                return kind, (text, *moves, ('smooth_scroll', 3, 20), ('smooth_scroll', 3, -20), ('smooth_scroll_remove', 3))
            if kind == 'text':
                text = rng.choice(('a', 'אב', '中', 'z '))
                return kind, f'\x1b[{y + 1};{min(x, s.columns + 1 - len(text) - (text == "中"))}H{text}'
            if kind == 'osc66':
                return kind, f'\x1b[{y + 1};{x}H\x1b]66;w=1;z\x07'
            if kind == 'widened':
                return kind, f'\x1b[{y};{s.columns}H☺️'
            if kind == 'cht':
                return kind, f'\x1b[{y + 1};1H\x1b[I'
            return 'decaln', '\x1b#8'

        for seed in range(250):
            rng = random.Random(seed)
            s = self.create_screen(cols=8, lines=5, scrollback=5, options={})
            self._screens_to_verify_styles.remove(s)
            done = []
            for _ in range(25):
                o = rng.choice(ops)
                if o == 'resize':
                    o = ('resize', rng.choice((4, 5, 6)), rng.choice((3, 7, 8, 9)))
                elif o in ('clear_scrollback', 'erase_last_command'):
                    o = (o,)
                elif o.endswith(' region'):
                    o = region(rng, s, o)
                else:
                    top = rng.randrange(1, 3)
                    o = o.format(y=rng.randrange(1, 7), x=rng.randrange(1, 10), n=rng.randrange(1, 4), top=top, bottom=rng.randrange(top + 1, 6))
                done.append(o)
                getattr(s, o[0])(*o[1:]) if isinstance(o, tuple) else pb(s, o)
                blank = [y for y in range(s.lines) if not has_text(s, y)]
                if not blank:
                    continue
                y, mode = rng.choice(blank), rng.choice(modes)
                kind, data = writer(rng, s, y)
                done.append((mode, data))
                if kind == 'kept columns':
                    # the text that comes back holds none of the settings it was written with
                    pb(s, '\x1b[r' + mode + data[0])
                    for o in data[1:]:
                        getattr(s, o[0])(*o[1:])
                    self.ae((has_text(s, y), s.test_bidi_line_record(y)), (True, NONE), f'seed {seed}, {kind} to row {y} after {done!r}')
                    continue
                pb(s, '\x1b[r' + mode + data)
                fresh = self.create_screen(cols=s.columns, lines=s.lines, scrollback=5, options={})
                self._screens_to_verify_styles.remove(fresh)
                pb(fresh, mode + data)
                want = {r: fresh.test_bidi_line_record(r) for r in (range(s.lines) if kind == 'decaln' else (y,))}
                self.ae({r: s.test_bidi_line_record(r) for r in want}, want, f'seed {seed}, {kind} to row {y} after {done!r}')

    def test_ansi_output(self):
        from kitty.utils import kitty_ansi_sanitizer_pat
        from kitty.window import as_text

        H = 'אבג'
        on, off = '\x1b[8h', '\x1b[8l'

        def ansi(s, **kw):
            return as_text(s, as_ansi=True, **kw)

        # Text written without bidi mode is serialized as before
        s = self.create_screen(cols=5, lines=3, scrollback=5)
        pb(s, 'abc' + H + '\r\n' + LRM + 'x')
        self.ae(ansi(s), '\x1b[mabcאב\x1b[mג\n\x1b[mx')
        # A paragraph is written under the controls of its record, reset to their defaults where it ends, so that they are
        # the defaults at every hard line break
        for modes, prefix, suffix in (
            (on, on, off),
            (IA, IA, off + '\x1b[?2501l'),
            (on + '\x1b[2 k', on + '\x1b[2 k', off + '\x1b[0 k'),
            (IA + '\x1b[2 k', IA + '\x1b[2 k', off + '\x1b[?2501l\x1b[0 k'),
            # a leading mark sets the direction of the record
            (IA + RLM, on + '\x1b[2 k', off + '\x1b[0 k'),
        ):
            s = self.create_screen(cols=5, lines=4, scrollback=5)
            pb(s, modes + 'abc' + H + '\r\n' + modes + 'x' + off + '\x1b[?2501l\x1b[0 k\r\ny')
            self.ae(ansi(s), f'\x1b[m{prefix}abcאב\x1b[mג{suffix}\n\x1b[m{prefix}x{suffix}\n\x1b[my', repr(modes))
            self.ae(kitty_ansi_sanitizer_pat().sub('', ansi(s)), 'abcאבג\nx\ny')
        # The text of the lines before the first one holding a record is written without the controls, as it was
        s = self.create_screen(cols=5, lines=3, scrollback=0)
        pb(s, 'abcde' + on + 'f' + H + off)
        self.ae(ansi(s), f'\x1b[mabcde\x1b[m{on}fאבג{off}\n')
        # Lines starting inside a paragraph are written under its controls, wherever its record is
        s = self.create_screen(cols=5, lines=2, scrollback=5)
        pb(s, on + 'abcde' + H * 2 + off)
        self.ae(ansi(s), f'\x1b[m{on}אבגאב\x1b[mג{off}')
        # ...and those ending inside one reset them
        self.ae(ansi(s, add_history=True), f'\x1b[m{on}abcde\x1b[m\x1b[mאבגאב\x1b[mג{off}')
        h = []
        s.as_text_for_history_buf(h.append, True)
        self.ae(''.join(h), f'\x1b[m{on}abcde{off}')

        # The scrollback pager history leaves a paragraph open until its last line is written to it, which the history
        # then continues
        s = self.create_screen(cols=5, lines=2, scrollback=2)
        pb(s, on + '\x1b[2 k' + 'x' * 5 + H * 3 + off + '\x1b[0 k\r\nend\r\nmore')
        rtl, ltr = on + '\x1b[2 k', off + '\x1b[0 k'
        self.ae(ansi(s, add_history=True), f'\x1b[m{rtl}xxxxx\x1b[mאבגאב\x1b[mגאבג{ltr}\n\x1b[m\x1b[mend\n\x1b[mmore')
        h = []
        s.as_text_for_history_buf(h.append, True)
        self.ae(''.join(h), f'\x1b[m{rtl}אבגאב\x1b[mגאבג{ltr}\n')
        self.ae(as_text(s, add_history=True), 'xxxxxאבגאבגאבג\nend\nmore')
        # HistoryBuf.as_ansi continues that paragraph from the oldest line, also once lines were pushed out of the buffer
        s = self.create_screen(cols=5, lines=2, scrollback=3)
        pb(s, '\r\n'.join(str(i) for i in range(4)) + '\r\n' + on + '\x1b[2 k' + 'x' * 5 + H * 4 + '\x1b[0 k' + off + '\r\nend\r\nmore')
        self.assertTrue(s.historybuf.pagerhist_as_text().endswith(f'{rtl}xxxxx\r'))
        h = []
        s.historybuf.as_ansi(h.append)
        self.ae(h, [f'{rtl}אבגאב', 'גאבגא', f'בג{ltr}\n'])

        # A paragraph the scrollback pager history ends in is closed there when the lines of the history continuing it leave it
        s = self.create_screen(cols=5, lines=2, scrollback=1, options={'scrollback_fill_enlarged_window': True})
        pb(s, IA + 'x' * 5 + H * 8 + '\x1b[?2501l' + H * 4 + 'yy' + off + '\r\nz')
        self.assertIn(IA, s.historybuf.pagerhist_as_text())
        s.resize(8, 5)
        self.ae(s.historybuf.count, 0)
        self.assertTrue(s.historybuf.pagerhist_as_text().endswith(off + '\x1b[?2501l'))
        out = ansi(s, add_history=True)
        self.ae(out.count(IA), out.count(off + '\x1b[?2501l'))
        self.ae(out.rpartition('\n\x1b[m')[2].rstrip('\n'), 'z')

    def test_ansi_output_after_pagerhist_cut_at_output_start(self):
        from kitty.window import cmd_output

        # The controls of a paragraph are written after the mark that starts its line, so output cut at the mark keeps them
        s = self.create_screen(cols=5, lines=2, scrollback=1)
        pb(s, '\x1b]133;A\x07$\r\n\x1b]133;C\x07\x1b[8h' + 'abcde' + 'אבג' * 5 + 'x\x1b[8l\r\n\x1b]133;A\x07$ ')
        self.assertIn('\x1b]133;C\x1b\\\x1b[8habcde', s.historybuf.pagerhist_as_text())
        out = cmd_output(s, as_ansi=True)
        self.ae(out.count('\x1b[8h'), 1)
        self.ae(out.count('\x1b[8l'), 1)
        self.assertLess(out.index('\x1b[8h'), out.index('abcde'))

    def test_ansi_round_trip_records(self):
        # Output written back gives every paragraph the record it was laid out with: that of its first line holding one
        from kitty.window import as_text

        rng = random.Random(1234)
        words = ('abc', 'אבג', '12', ' ', '⁧', '⁩', LRM, RLM)
        controls = ('\x1b[8h', '\x1b[8l', '\x1b[?2501h', '\x1b[?2501l', '\x1b[2 k', '\x1b[1 k', '\x1b[0 k')
        for seed in range(200):
            rng.seed(seed)
            cols, lines = rng.randrange(4, 9), rng.randrange(3, 7)
            data = []
            for _ in range(rng.randrange(5, 60)):
                r = rng.random()
                data.append(rng.choice(controls) if r < 0.2 else '\r\n' if r < 0.3 else rng.choice(words))
            data = ''.join(data)
            # all of it in the history, and with lines moved out of it into the scrollback pager history
            whole = self.create_screen(cols=cols, lines=lines, scrollback=500)
            pb(whole, data)
            for scrollback in (500, rng.randrange(1, 6)):
                src = self.create_screen(cols=cols, lines=lines, scrollback=scrollback)
                pb(src, data)
                out = as_text(src, as_ansi=True, add_history=True)
                for line in out.split('\n'):
                    # the controls are the defaults at every hard line break
                    self.assertFalse(line.count('\x1b[8h') > 1 or line.count('\x1b[8h') != line.count('\x1b[8l'), (seed, data, line))
                dest = self.create_screen(cols=cols, lines=lines, scrollback=500)
                pb(dest, out.replace('\n', '\r\n'))
                self.ae(as_text(dest, add_history=True), as_text(whole, add_history=True), (seed, data, scrollback))
                self.ae(paragraph_records(dest), paragraph_records(whole), (seed, data, scrollback, out))


def has_text(s, y):
    return any(c['text'] or c['mcd'] is not None for c in s.cpu_cells(y))


def paragraph_records(s):
    # the record of each paragraph of the screen and its history: that of its first line holding one
    ans, current, in_paragraph = [], NONE, False
    for y in range(-s.historybuf.count, s.lines):
        record, continued = s.test_bidi_range_line_record(y)
        if not continued and in_paragraph:
            ans.append(current)
            current = NONE
        in_paragraph = True
        if current == NONE:
            current = record
    return ans + [current]
