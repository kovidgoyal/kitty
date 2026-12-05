#!/usr/bin/env python
# License: GPLv3 Copyright: 2024, Kovid Goyal <kovid at kovidgoyal.net>

from functools import partial

from kitty.fast_data_types import EXTEND_CELL, TEXT_SIZE_CODE, test_ch_and_idx

from .base import BaseTest, parse_bytes
from .base import draw_multicell as multicell


class TestMulticell(BaseTest):
    def test_shared_data(self):
        self.run_shared_tests('multicell_tests.json')

    def test_multicell(self):
        test_multicell(self)

    def test_ch_and_idx(self):
        self.ae(test_ch_and_idx(0), (0, 0, 0))
        self.ae(test_ch_and_idx(1), (0, 1, 1))
        self.ae(test_ch_and_idx(0x80000000), (1, 0, 0x80000000))
        self.ae(test_ch_and_idx(0x80000001), (1, 1, 0x80000001))
        self.ae(test_ch_and_idx((1, 0)), (1, 0, 0x80000000))
        self.ae(test_ch_and_idx((1, 3)), (1, 3, 0x80000003))

    def test_overlay_line_does_not_crash_on_uninit_linebuf_view(self):
        # Regression: screen_draw_overlay_line accessed self->linebuf->line->cpu_cells
        # without ever calling linebuf_init_line, so on render paths that
        # initialize a stack-local Line (render_line_for_virtual_y) the shared
        # view's cpu_cells stayed NULL and the multicell-trim loop dereferenced
        # NULL + xstart * sizeof(CPUCell). Reproduces by placing a wide cell at
        # xstart>0 and triggering the overlay draw directly.
        for xstart in (1, 2, 3):
            s = self.create_screen(cols=10, lines=5)
            s.draw('好好')  # two 2-cell wide chars covering columns 0..3
            s.test_draw_overlay_line('xy', xstart, 0)  # would SIGSEGV without fix

    def test_multicell_parts_as_ansi(self):
        # Chars of which only some cells are present are written as the parts
        # present, so that writing the ANSI text back gives the same cells
        from kitty.window import as_text

        ae = self.ae

        def cells(s, with_history=True):
            # the cells of all rows, the scrollback included, without the leading and trailing empty rows
            rows = []
            for y in range(-s.historybuf.count if with_history else 0, s.lines):
                row = []
                for x in range(s.columns):
                    c = s.cpu_cells(y, x)
                    m = c['mcd']
                    # blank cells are written as spaces
                    row.append(c['text'].strip() if m is None else (c['x'], c['y'], m['scale'], m['width'], m['subscale_n'], m['subscale_d']))
                rows.append(row)
            empty = [''] * s.columns
            while rows and rows[0] == empty:
                del rows[0]
            while rows and rows[-1] == empty:
                del rows[-1]
            return rows

        def replay(s, ansi):
            r = self.create_screen(cols=s.columns, lines=s.lines, scrollback=50)
            parse_bytes(r, ansi.replace('\n', '\r\n').encode())
            return r

        def round_trip(s, **kw):
            ansi = as_text(s, as_ansi=True, **kw)
            ae(cells(replay(s, ansi)), cells(s), repr(ansi))
            return ansi

        def draw_at(s, y, x, *a, **kw):
            s.cursor_position(y + 1, x + 1)
            multicell(s, *a, **kw)

        def setup(scrollback=0):
            s = self.create_screen(cols=8, lines=6, scrollback=scrollback)
            # the bottom row of a double sized char at the top of the screen
            draw_at(s, 0, 0, 'A', width=1, scale=2, part=(0, 1, 0, 1))
            s.draw('ab')
            # the top row of a double sized char, above other text
            draw_at(s, 2, 0, 'B', width=1, scale=2, part=(0, 0, 0, 1))
            s.cursor_position(4, 1)
            s.draw('cdefgh')
            # a complete double sized char
            draw_at(s, 2, 4, 'C', scale=2)
            # two columns of the two lower rows of a triple sized char
            draw_at(s, 3, 1, 'D', width=1, scale=3, part=(1, 1, 2, 2))
            # the halves of wide chars, at the edges of a line
            draw_at(s, 5, 0, '好', width=2, part=(1, 0, 1, 0))
            draw_at(s, 5, 7, '猫', width=2, part=(0, 0, 1, 0))
            # the top row of a double sized char at the bottom of the screen
            draw_at(s, 5, 3, 'E', width=1, scale=2, part=(0, 0, 0, 1))
            return s

        s = setup()
        ansi = round_trip(s)
        self.assertIn('\x1b]66;w=1:s=2:y=1;A\a', ansi)
        self.assertIn('\x1b]66;w=1:s=2:r=1;B\a', ansi)
        self.assertIn('\x1b]66;s=2;C\a', ansi)  # complete chars are written as before
        self.assertIn('\x1b]66;w=1:s=3:x=1:y=1;D\a', ansi)
        self.assertIn('\x1b]66;w=2:x=1;好\a', ansi)
        self.assertIn('\x1b]66;w=2:c=1;猫\a', ansi)
        # the line buffer
        lines = []
        s.linebuf.as_ansi(lines.append)
        ae(cells(replay(s, ''.join(lines))), cells(s))
        # copying the selection as ANSI
        s.start_selection(0, 0)
        s.update_selection(s.columns - 1, s.lines - 1)
        ansi = ''.join(s.text_for_selection(True, False))
        ae(cells(replay(s, ansi)), cells(s), repr(ansi))
        # starting at a lower row of a complete char, whose top row is
        # selected with it, and of a part, which is written from the first line
        s.start_selection(0, 3)
        s.update_selection(s.columns - 1, 4)
        ae(s.text_for_selection(True, False), ('\x1b]66;s=2;C\x07', '\nc\x1b]66;w=1:s=3:x=1:y=1;D\x07f', '\x1b[m'))
        # selecting the bottom row of a part selects its top row, as for complete chars
        s.start_selection(0, 4)
        s.update_selection(s.columns - 1, 4)
        ae(s.text_for_selection(True, False), ('\x1b]66;w=1:s=3:x=1:y=1;D\x07', '\x1b[m'))
        ae(s.text_for_selection(False, False), ('D',))

        # a part after the cells of the same char continuing from the rows
        # above, which are not written, is written after a space, which a
        # terminal moves past them, and moving back over it, so that it does
        # not replace them
        s = self.create_screen(cols=6, lines=3)
        draw_at(s, 0, 0, 'A', width=1, scale=3, part=(1, 0, 2, 0))
        draw_at(s, 2, 2, 'A', width=1, scale=3, part=(1, 2, 2, 1))
        ansi = round_trip(s)
        self.assertIn(' \x1b[D\x1b]66;w=1:s=3:x=1:y=2;A\a', ansi)
        # also when the cells not written start at the first column, after cells not written elsewhere in a line above
        s = self.create_screen(cols=8, lines=4)
        draw_at(s, 0, 3, 'X', scale=2)
        draw_at(s, 1, 5, 'P', width=1, scale=2, part=(0, 1, 0, 1))
        draw_at(s, 1, 0, 'Y', scale=2)
        draw_at(s, 2, 2, 'Q', width=1, scale=2, part=(0, 1, 0, 1))
        ansi = round_trip(s)
        self.assertIn(' \x1b[D\x1b]66;w=1:s=2:y=1;P\a', ansi)
        self.assertIn(' \x1b[D\x1b]66;w=1:s=2:y=1;Q\a', ansi)

        # chars split between the scrollback and the screen
        s = setup(scrollback=20)
        s.cursor_position(6, 1)
        parse_bytes(s, b'\n\n\n\n')
        ae(s.historybuf.count, 4)
        round_trip(s, add_history=True)
        # the screen alone, its rows continuing chars in the scrollback are written as parts
        ae(s.cpu_cells(0, 1)['y'], 2)
        ansi = as_text(s, as_ansi=True)
        self.assertIn('\x1b]66;w=1:s=3:x=1:y=2;D\a', ansi)
        ae(cells(replay(s, ansi)), cells(s, with_history=False), repr(ansi))
        # the scrollback alone, with the pager history
        s = setup(scrollback=2)
        parse_bytes(s, b'\x1b[6;1H' + b'\n' * 12)
        self.assertIn('\x1b]66;w=1:s=2:y=1;A\a', s.historybuf.pagerhist_as_text())
        ae(cells(s), [])  # all lines of the setup are in the pager history
        ansi = as_text(s, as_ansi=True, add_history=True)
        ae(cells(replay(s, ansi)), cells(setup()), repr(ansi))

        # a complete char whose rows are in the scrollback and on the screen
        s = self.create_screen(cols=4, lines=2, scrollback=5)
        s.draw('x')
        draw_at(s, 0, 1, 'F', scale=2)
        parse_bytes(s, b'\x1b[2;1H\n')
        ansi = round_trip(s, add_history=True)
        self.assertIn('\x1b]66;s=2;F\a', ansi)
        self.assertNotIn('y=1', ansi)
        # and whose top row is in the pager history and bottom row in the scrollback
        for i in range(20):
            if 'F' in s.historybuf.pagerhist_as_text():
                break
            parse_bytes(s, b'\n')
        ae(s.cpu_cells(-s.historybuf.count, 1)['y'], 1)
        ansi = as_text(s, as_ansi=True, add_history=True)
        ae(ansi.count('F'), 1)
        self.assertIn('\x1b]66;s=2;F\a', ansi)
        self.assertNotIn('y=1', ansi)

    def test_multicell_parts_selection_and_cursor(self):
        # Selections and the cursor cover only the cells of a multiline char
        # that are present, as it can be partial
        ae = self.ae

        def draw_at(s, y, x, *a, **kw):
            s.cursor_position(y + 1, x + 1)
            multicell(s, *a, **kw)

        s = self.create_screen(cols=6, lines=4)
        draw_at(s, 0, 0, 'A', scale=2)  # a complete char in rows 0 and 1
        draw_at(s, 2, 0, 'B', width=1, scale=2, part=(0, 1, 0, 1))  # the bottom row of a char
        draw_at(s, 3, 0, 'C', width=1, scale=2, part=(0, 0, 0, 1))  # the top row of a char
        draw_at(s, 3, 4, '好', width=2, part=(1, 0, 1, 0))  # the right half of a wide char

        def selected_rows(x0, y0, x1, y1):
            s.start_selection(x0, y0)
            s.update_selection(x1, y1)
            sel = s.current_selections()
            leading = len(sel) // s.columns - s.lines  # the selection data can have extra leading rows
            return [y for y in range(s.lines) if sel[(y + leading) * s.columns] & 1]

        ae(selected_rows(0, 0, 1, 0), [0, 1])
        ae(selected_rows(0, 1, 1, 1), [0, 1])
        ae(selected_rows(0, 2, 1, 2), [2])
        ae(selected_rows(0, 3, 1, 3), [3])
        s.clear_selection()

        ae(s.test_large_cursor_extent(0, 0), (2, 2))
        for x, y in ((1, 0), (0, 1), (1, 2), (5, 3)):
            self.assertIsNone(s.test_large_cursor_extent(x, y), (x, y))
        ae(s.test_large_cursor_extent(0, 2), (1, 2))
        ae(s.test_large_cursor_extent(0, 3), (1, 2))
        ae(s.test_large_cursor_extent(4, 3), (1, 1))

    def test_multicell_chars_in_scrollback(self):
        # Multiline chars split between the scrollback and the screen, and
        # those whose top rows were moved out of the top of the scrollback,
        # into the pager history or discarded
        from kitty.window import as_text

        ae = self.ae

        def screen(scrollback, num_lines, **opts):
            s = self.create_screen(cols=6, lines=5, scrollback=scrollback, options=opts or None)
            s.draw('top')
            s.cursor_position(2, 1)
            multicell(s, 'A', scale=3)
            s.draw('x')
            parse_bytes(s, b'\x1b[5;1H' + b'\n' * num_lines)
            return s

        def selected_rows(s, y0, y1):
            # the range lines highlighted when selecting the visual rows y0 to y1
            s.start_selection(0, y0)
            s.update_selection(3, y1)
            sel = s.current_selections()
            leading = len(sel) // s.columns - s.lines
            ans = [y - s.scrolled_by for y in range(-leading, s.lines) if sel[(y + leading) * s.columns] & 1]
            return ans

        # split between the scrollback and the screen
        s = screen(5, 2)
        ae([s.cpu_cells(y, 0)['y'] for y in (-1, 0, 1)], [0, 1, 2])
        ae(as_text(s, as_ansi=True, add_history=True).count('A'), 1)
        self.assertIn('\x1b]66;s=3;A\x07x', as_text(s, as_ansi=True, add_history=True))
        self.assertIn('\x1b]66;w=1:s=3:y=1;A\x07', as_text(s, as_ansi=True))
        s.start_selection(0, -1)
        s.update_selection(3, 1)
        ae(s.text_for_selection(False, False), ('Ax',))
        ae(s.text_for_selection(True, False), ('\x1b]66;s=3;A\x07x', '\x1b[m'))
        s.scroll(2, True)
        ae(selected_rows(s, 1, 1), [-1, 0, 1])

        # with the top row in the pager history or discarded
        for ph in (1024, 0):
            s = screen(2, 7, scrollback_pager_history_size=ph)
            top = -s.historybuf.count
            ae([s.cpu_cells(y, 0)['y'] for y in (top, top + 1)], [1, 2], ph)
            ansi = as_text(s, as_ansi=True, add_history=True)
            ae(ansi.count('A'), 1, ph)
            if ph:
                # written complete into the pager history, which the scrollback continues
                self.assertIn('\x1b]66;s=3;A\x07x', s.historybuf.pagerhist_as_text())
            else:
                self.assertIn('\x1b]66;w=1:s=3:y=1;A\x07', ansi)
            # selections are only of the scrollback and the screen
            s.start_selection(0, top)
            s.update_selection(3, top)
            ae(s.text_for_selection(False, False), ('A',), ph)
            ae(s.text_for_selection(True, False), ('\x1b]66;w=1:s=3:y=1;A\x07', '\x1b[m'), ph)
            s.scroll(s.historybuf.count, True)
            ae(selected_rows(s, 0, 0), [top, top + 1], ph)

    def test_multicell_parts_edge_cases(self):
        from kitty.window import as_text

        ae = self.ae

        def cells(s, first=0):
            ans = []
            for y in range(first, s.lines):
                row = []
                for x in range(s.columns):
                    c = s.cpu_cells(y, x)
                    row.append(c['text'].strip() if c['mcd'] is None else (c['x'], c['y'], c['mcd']['scale'], c['mcd']['width']))
                ans.append(row)
            return ans

        def round_trip(s):
            ansi = as_text(s, as_ansi=True)
            r = self.create_screen(cols=s.columns, lines=s.lines)
            parse_bytes(r, ansi.replace('\n', '\r\n').encode())
            ae(cells(r), cells(s), repr(ansi))
            return ansi

        # selecting only the bottom row of a char at least three rows tall selects its top row, with its text
        s = self.create_screen(cols=6, lines=5)
        parse_bytes(s, b'\x1b]66;s=3;A\x07x')
        s.start_selection(0, 2)
        s.update_selection(5, 2)
        ae(s.text_for_selection(False, False), ('A',))

        # parts after cells not written, at the start of a line continuing the
        # line above, or after the cells not written at the end of the line above
        for setup in (
            b'\x1b]66;s=2;A\x07bcdeZ\x1b[2;3H\x1b]66;w=2:c=1;\xe7\x8c\xab\x07',
            b'\x1b[1;5H\x1b]66;s=2;A\x07\x1b[2;1Hab\x1b[2;7H\x1b]66;w=1:s=2:y=1;B\x07',
            b'\x1b]66;s=5:w=1;A\x07Z\x1b[2;6H\x1b]66;w=2:c=1;\xe7\x8c\xab\x07',
        ):
            s = self.create_screen(cols=6, lines=6)
            parse_bytes(s, setup)
            round_trip(s)

        # the scrollback of the main screen written while the alternate screen is active
        s = self.create_screen(cols=6, lines=4, scrollback=10)
        parse_bytes(s, b'top\r\n\x1b]66;s=3;A\x07\x1b[4;1H\n\n')
        ae([s.cpu_cells(y, 0)['y'] for y in (-1, 0, 1)], [0, 1, 2])
        main = as_text(s, as_ansi=True, add_history=True)
        s.toggle_alt_screen()
        ae(as_text(s, as_ansi=True, add_history=True, alternate_screen=True), main)

        # plain text includes the text of parts
        s = self.create_screen(cols=6, lines=3)
        parse_bytes(s, b'\x1b]66;w=1:s=2:y=1;A\x07x')
        ae(as_text(s).splitlines()[0], 'Ax')
        s.start_selection(0, 0)
        s.update_selection(5, 0)
        ae(s.text_for_selection(False, False), ('Ax',))

        # chars that differ only in their alignment are different chars
        s = self.create_screen(cols=6, lines=3)
        parse_bytes(s, b'\x1b[2;1H\x1b]66;w=1:s=2:y=1:r=1;A\x07\x1b[1;1H\x1b]66;w=1:s=2:v=1:r=2;A\x07')
        ae([(s.cpu_cells(y, 0)['y'], s.cpu_cells(y, 0)['mcd']['vertical_align']) for y in (0, 1)], [(0, 1), (1, 1)])
        s = self.create_screen(cols=6, lines=3)
        parse_bytes(s, b'\x1b]66;s=2;A\x07\x1b[1;1H\x1b]66;w=1:s=2:v=1:r=1;A\x07')
        ae([s.cpu_cells(y, 0)['mcd'] is None for y in (0, 1)], [False, True])

        # the last line of the pager history is not used as the line above the
        # scrollback after its lines are rewrapped, as lines can be dropped
        s = self.create_screen(cols=6, lines=5, scrollback=2)
        parse_bytes(s, b'top\r\n\x1b]66;s=3;A\x07\x1b[5;1H' + b'\n' * 7)
        top = -s.historybuf.count
        ae([s.cpu_cells(y, 0)['y'] for y in (top, top + 1)], [1, 2])
        self.assertNotIn('y=1;A', as_text(s, as_ansi=True, add_history=True))
        s.resize(4, 6)
        self.assertIn('\x1b]66;s=3;A\x07', s.historybuf.pagerhist_as_text())
        # the lower rows of the char in the scrollback are written as a part
        self.assertRegex(as_text(s, as_ansi=True, add_history=True), '\x1b]66;w=1:s=3:y=[12](:r=1)?;A\x07')

    def test_soft_wrapped_lines_as_ansi(self):
        # Writing the ANSI text of soft wrapped lines back wraps them at the same places
        from kitty.window import as_text

        ae = self.ae

        def cells(s, with_history):
            rows = []
            for y in range(-s.historybuf.count if with_history else 0, s.lines):
                row = []
                for x in range(s.columns):
                    c = s.cpu_cells(y, x)
                    row.append(c['text'].strip() if c['mcd'] is None else (c['x'], c['y'], c['mcd']['scale'], c['mcd']['width']))
                rows.append(row)
            empty = [''] * s.columns
            while rows and rows[0] == empty:
                del rows[0]
            while rows and rows[-1] == empty:
                del rows[-1]
            return rows

        def round_trip(setup, cols=6, lines=5, scrollback=0, add_history=False):
            s = self.create_screen(cols=cols, lines=lines, scrollback=scrollback)
            parse_bytes(s, setup)
            ansi = as_text(s, as_ansi=True, add_history=add_history)
            r = self.create_screen(cols=cols, lines=lines, scrollback=50)
            parse_bytes(r, ansi.replace('\n', '\r\n').encode())
            ae(cells(r, True), cells(s, add_history), repr(ansi))
            return ansi

        # the blank cells before a char that did not fit at the end of a line are not written
        ae(round_trip(b'aaaa\xf0\x9f\x98\x9bbb', cols=5).rstrip(), '\x1b[maaaa\x1b[m\U0001f61bbb')
        # soft wrapped lines ending with blank cells or cells continuing chars
        # from the lines above, followed by lines that write no text or start
        # with parts, also across the scrollback and the screen
        for cols, lines, with_history, data in (
            (
                7,
                7,
                False,
                (
                    b'\x1b[4;6H\xe5\xa5\xbd'
                    b'\x1b[4;5H\x1b]66;w=1:s=2:n=0:d=0:v=0:h=0:x=1:y=0:c=0:r=2;\xe5\xa5\xbd\x07'
                    b'\x1b[6;7H\x1b]66;w=3:s=1:n=0:d=0:v=0:h=0:x=0:y=0:c=3:r=0;A\x07'
                    b'\x1b[5;6H\x1b]66;w=3:s=1:n=0:d=0:v=0:h=0:x=1:y=0:c=1:r=1;B\x07'
                    b'\x1b[1;2H\x1b]66;w=2:s=2:n=0:d=0:v=0:h=0:x=3:y=0:c=1:r=0;B\x07'
                    b'\x1b[5;3H\x1b]66;w=3:s=2:n=0:d=0:v=0:h=0:x=5:y=1:c=1:r=1;\xe5\xa5\xbd\x07'
                ),
            ),
            (
                10,
                7,
                False,
                (
                    b'\x1b[1;3H\x1b]66;w=3:s=3:n=0:d=0:v=0:h=0:x=8:y=0:c=0:r=1;A\x07'
                    b'\x1b[1;3H\x1b]66;w=1:s=3:n=0:d=0:v=0:h=0:x=0:y=2:c=1:r=1;B\x07'
                    b'\x1b[3;10H\xe5\xa5\xbd'
                    b'\x1b[7;1H\x1b]66;w=3:s=3:n=0:d=0:v=0:h=0:x=6:y=2:c=0:r=1;\xe5\xa5\xbd\x07'
                    b'\x1b[2;4H\x1b]66;w=3:s=1:n=0:d=0:v=0:h=0:x=0:y=0:c=0:r=0;A\x07'
                    b'\x1b[7;9H\x1b]66;w=3:s=3:n=0:d=0:v=0:h=0:x=8:y=1:c=0:r=0;A\x07'
                    b'\x1b[1;7H\x1b]66;w=1:s=3:n=0:d=0:v=0:h=0:x=0:y=1:c=1:r=0;B\x07'
                    b'\x1b[1;8H\x1b]66;w=3:s=3:n=0:d=0:v=0:h=0:x=4:y=1:c=4:r=2;\xe5\xa5\xbd\x07'
                    b'\x1b[5;7H\x1b]66;w=2:s=1:n=0:d=0:v=0:h=0:x=1:y=0:c=1:r=1;\xe5\xa5\xbd\x07'
                ),
            ),
            (
                11,
                7,
                False,
                (
                    b'\x1b[5;4H\x1b]66;w=1:s=2:n=0:d=0:v=0:h=0:x=1:y=0:c=1:r=2;\xe5\xa5\xbd\x07'
                    b'\x1b[1;8H\x1b]66;w=1:s=2:n=0:d=0:v=0:h=0:x=1:y=0:c=1:r=0;\xe5\xa5\xbd\x07'
                    b'\x1b[2;3H\x1b]66;w=3:s=1:n=0:d=0:v=0:h=0:x=1:y=0:c=1:r=0;B\x07'
                    b'\x1b[5;8H\xe5\xa5\xbd'
                    b'\x1b[2;7H\x1b]66;w=2:s=3:n=0:d=0:v=0:h=0:x=3:y=2:c=1:r=1;A\x07'
                    b'\x1b[2;7H\x1b]66;w=1:s=2:n=0:d=0:v=0:h=0:x=1:y=0:c=1:r=0;A\x07'
                    b'\x1b[6;11H\x1b]66;w=2:s=2:n=0:d=0:v=0:h=0:x=3:y=0:c=0:r=0;\xe5\xa5\xbd\x07'
                    b'\x1b[2;10H\x1b]66;w=2:s=2:n=0:d=0:v=0:h=0:x=0:y=1:c=4:r=0;\xe5\xa5\xbd\x07'
                ),
            ),
            (
                5,
                7,
                False,
                (
                    b'\x1b[3;4H\x1b]66;w=1:s=2:n=0:d=0:v=0:h=0:x=1:y=1:c=0:r=1;\xe5\xa5\xbd\x07'
                    b'\x1b[4;1Hx'
                    b'\x1b[2;5H\x1b]66;w=2:s=2:n=0:d=0:v=0:h=0:x=2:y=1:c=2:r=0;\xe5\xa5\xbd\x07'
                    b'\x1b[1;3H\x1b]66;w=1:s=1:n=0:d=0:v=0:h=0:x=0:y=0:c=1:r=0;A\x07'
                    b'\x1b[4;4H\xe5\xa5\xbd'
                    b'\x1b[4;5Hab'
                    b'\x1b[6;1H\xe5\xa5\xbd'
                    b'\x1b[3;4H\x1b]66;w=1:s=3:n=0:d=0:v=0:h=0:x=1:y=2:c=2:r=0;\xe5\xa5\xbd\x07'
                    b'\x1b[2;4H\x1b]66;w=1:s=1:n=0:d=0:v=0:h=0:x=0:y=0:c=0:r=0;A\x07'
                ),
            ),
            (
                7,
                7,
                True,
                (
                    b'\x1b[6;1Hab'
                    b'\x1b[5;2H\x1b]66;w=1:s=1:n=0:d=0:v=0:h=0:x=0:y=0:c=1:r=0;A\x07'
                    b'\x1b[3;1H\x1b]66;w=1:s=1:n=0:d=0:v=0:h=0:x=0:y=0:c=0:r=0;B\x07'
                    b'\x1b[3;3H\x1b]66;w=1:s=1:n=0:d=0:v=0:h=0:x=0:y=0:c=0:r=1;\xe5\xa5\xbd\x07'
                    b'\x1b[6;4H\x1b]66;w=1:s=1:n=0:d=0:v=0:h=0:x=0:y=0:c=1:r=0;A\x07'
                    b'\x1b[3;5H\x1b]66;w=3:s=2:n=0:d=0:v=0:h=0:x=2:y=0:c=0:r=1;\xe5\xa5\xbd\x07'
                    b'\x1b[2;7H\x1b]66;w=2:s=3:n=0:d=0:v=0:h=0:x=2:y=0:c=2:r=0;B\x07'
                    b'\x1b[6;4H\x1b]66;w=3:s=2:n=0:d=0:v=0:h=0:x=4:y=0:c=1:r=2;\xe5\xa5\xbd\x07'
                    b'\x1b[7;1H\n\n'
                ),
            ),
            (
                7,
                3,
                True,
                (
                    b'\x1b[2;4H\x1b]66;w=2:s=3:n=0:d=0:v=0:h=0:x=5:y=0:c=1:r=1;B\x07'
                    b'\x1b[1;1Hab'
                    b'\x1b[2;1H\x1b]66;w=3:s=2:n=0:d=0:v=0:h=0:x=1:y=1:c=4:r=1;B\x07'
                    b'\x1b[3;6H\x1b]66;w=2:s=1:n=0:d=0:v=0:h=0:x=1:y=0:c=1:r=1;B\x07'
                    b'\x1b[2;6H\x1b]66;w=3:s=2:n=0:d=0:v=0:h=0:x=3:y=0:c=0:r=0;A\x07'
                    b'\x1b[1;7H\x1b]66;w=1:s=2:n=0:d=0:v=0:h=0:x=0:y=0:c=1:r=2;A\x07'
                    b'\x1b[3;1H\x1b]66;w=3:s=2:n=0:d=0:v=0:h=0:x=5:y=1:c=0:r=1;\xe5\xa5\xbd\x07'
                    b'\x1b[2;6H\x1b]66;w=3:s=2:n=0:d=0:v=0:h=0:x=1:y=1:c=4:r=0;B\x07'
                    b'\x1b[3;1H\x1b]66;w=1:s=2:n=0:d=0:v=0:h=0:x=1:y=0:c=1:r=2;B\x07'
                    b'\x1b[3;1H\n'
                ),
            ),
        ):
            round_trip(data, cols=cols, lines=lines, scrollback=lines if with_history else 0, add_history=with_history)


def test_multicell(self: TestMulticell) -> None:
    # The other multicell tests are in multicell_tests.json
    # selections
    s = self.create_screen(lines=5, cols=8)

    def p(x=0, y=0, in_left_half_of_cell=True):
        return (x, y, in_left_half_of_cell)

    def ss(start, end, rectangle_select=False, extend_mode=EXTEND_CELL):
        s.start_selection(start[0], start[1], rectangle_select, extend_mode, start[2])
        s.update_selection(end[0], end[1], end[2])

    def asl(*ranges, bp=1):
        actual = s.current_selections()

        def as_lists(x):
            a = []
            for y in range(s.lines):
                a.append(x[y * s.columns : (y + 1) * s.columns])
            return a

        expected = bytearray(s.lines * s.columns)
        for y, x1, x2 in ranges:
            pos = y * s.columns
            for x in range(x1, x2 + 1):
                expected[pos + x] = bp
        for i, (e, a) in enumerate(zip(as_lists(bytes(expected)), as_lists(actual)[1:])):
            self.ae(e, a, f'Row: {i}')

    def ast(*expected, strip_trailing_whitespace=False, as_ansi=False):
        actual = s.text_for_selection(as_ansi, strip_trailing_whitespace)
        self.ae(expected, actual)

    def asa(*expected, strip_trailing_whitespace=False):
        ast(*expected, as_ansi=True, strip_trailing_whitespace=strip_trailing_whitespace)

    s.reset()
    s.draw('a'), multicell(s, 'b', width=2), s.draw('c')
    ss(p(), p(x=1, in_left_half_of_cell=False))
    asl((0, 0, 2))
    ast('ab')
    asa(f'a\x1b]{TEXT_SIZE_CODE};w=2;b\x07', '\x1b[m')
    ss(p(x=2), p(x=3, in_left_half_of_cell=False))
    asl((0, 1, 3))
    ast('bc')
    asa(f'\x1b]{TEXT_SIZE_CODE};w=2;b\x07c', '\x1b[m')

    s.reset()
    s.draw('a'), multicell(s, 'b', scale=2), s.draw('c'), multicell(s, 'd', scale=2)
    ss(p(), p(x=4, in_left_half_of_cell=False))
    asl((0, 0, 5), (1, 1, 2), (1, 4, 5))
    ast('abcd')
    asa(f'a\x1b]{TEXT_SIZE_CODE};s=2;b\x07c\x1b]{TEXT_SIZE_CODE};s=2;d\x07', '\x1b[m')
    ss(p(y=1, x=1), p(y=1, x=1, in_left_half_of_cell=False))
    asl((0, 1, 2), (1, 1, 2))
    ast('b')
    asa(f'\x1b]{TEXT_SIZE_CODE};s=2;b\x07', '\x1b[m')
    ss(p(y=1, x=0), p(y=1, x=1, in_left_half_of_cell=False))  # empty leading cell before multiline on y=1
    asl((0, 1, 2), (1, 0, 2))
    ast('b')
    asa(f'\x1b]{TEXT_SIZE_CODE};s=2;b\x07', '\x1b[m')

    s.reset()
    multicell(s, 'X', scale=2), s.draw('123456abcd')
    for x in (0, 1, 2):
        ss(p(x=x), p(x=3, y=1, in_left_half_of_cell=False))
        asl((0, 0, 7), (1, 0, 3))
        ast('X123456', 'ab')
        asa(f'\x1b]{TEXT_SIZE_CODE};s=2;X\x07123456', 'ab', '\x1b[m')
    ss(p(y=1), p(y=1, x=3, in_left_half_of_cell=False))
    asl((0, 0, 1), (1, 0, 3))
    ast('X', 'ab')
    asa(f'\x1b]{TEXT_SIZE_CODE};s=2;X\x07', 'ab', '\x1b[m')

    s = self.create_screen(lines=5, cols=24)

    s.reset()
    multicell(s, 'ab cd ef', scale=2)
    ss(p(6, 1), p(9, 0, in_left_half_of_cell=False))
    ast('cd')
    asa(f'\x1b]{TEXT_SIZE_CODE};s=2;cd\x07', '\x1b[m')

    s.reset()
    multicell(s, 'ab', scale=2), s.draw('  '), multicell(s, 'cd', scale=2), s.draw('  '), multicell(s, 'ef', scale=2)
    ss(p(6, 1), p(9, 0, in_left_half_of_cell=False))
    ast('cd')

    # Hyperlinks
    s = self.create_screen(lines=5, cols=8)
    asu = partial(asl, bp=2)

    def set_link(url=None, id=None):
        parse_bytes(s, '\x1b]8;id={};{}\x1b\\'.format(id or '', url or '').encode('utf-8'))

    s.reset()
    set_link('url-a', 'a')
    multicell(s, 'ab', scale=2)
    for y in (0, 1):
        self.ae(s.line(y).hyperlink_ids(), (1, 1, 1, 1, 0, 0, 0, 0))
    for y in (0, 1):
        for x in (0, 3):
            self.ae('url-a', s.hyperlink_at(x, y))
    asu((0, 0, 3), (1, 0, 3))
    self.ae(s.current_url_text(), 'ab')

    # URL detection
    s = self.create_screen(cols=60)

    s.reset()
    url = 'http://moo.com'
    multicell(s, url, scale=2)
    s.detect_url(0, 0)
    self.ae(s.current_url_text(), url)
    asu((0, 0, len(url) * 2 - 1), (1, 0, len(url) * 2 - 1))
    # More tests for URL detection are in screen.py in detect_url()
