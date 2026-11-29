#!/usr/bin/env python
# License: GPLv3 Copyright: 2026, Kovid Goyal <kovid at kovidgoyal.net>

from kitty.fast_data_types import Screen

from .base import BaseTest, parse_bytes
from .base import draw_multicell as multicell

H = 20  # the cell height used by create_screen()


def fill(s: Screen) -> None:
    # Row y is filled with the letter A + y
    for y in range(s.lines):
        s.cursor_position(y + 1, 1)
        s.draw(chr(ord('A') + y) * s.columns)
    s.cursor_position(1, 1)


def lines(s: Screen) -> list[str]:
    return [str(s.line(y)) for y in range(s.lines)]


def region(s: Screen, id: int = 1) -> dict[str, int | bool]:
    for r in s.smooth_scroll_regions():
        if r['id'] == id:
            return r
    raise KeyError(id)


class TestSmoothScroll(BaseTest):
    def test_smooth_scroll_define(self):
        s = self.create_screen(cols=10, lines=5)
        ae = self.ae
        # invalid rectangles and capacities
        for args in ((0, 0, 0, 10, 5), (1, 3, 0, 3, 5), (1, 0, 2, 10, 2), (1, 0, 0, 11, 5), (1, 0, 0, 10, 6), (1, 0, 0, 10, 2, 0), (1, 0, 0, 10, 2, 3)):
            self.assertFalse(s.smooth_scroll_define(*args), args)
        self.assertTrue(s.smooth_scroll_define(1, 0, 0, 5, 2))
        # overlapping
        self.assertFalse(s.smooth_scroll_define(2, 4, 1, 6, 3))
        self.assertTrue(s.smooth_scroll_define(2, 5, 0, 10, 2))
        self.assertTrue(s.smooth_scroll_define(3, 0, 2, 10, 3))
        self.assertTrue(s.smooth_scroll_define(4, 0, 3, 10, 4))
        # at most four regions
        self.assertFalse(s.smooth_scroll_define(5, 0, 4, 10, 5))
        # redefining an existing region replaces it, even if it overlaps its old rectangle
        self.assertTrue(s.smooth_scroll_define(4, 0, 3, 10, 5, 2))
        ae(region(s, 4)['bottom'], 5)
        ae(region(s, 4)['capacity'], 2)
        ae(len(s.smooth_scroll_regions()), 4)
        self.assertTrue(s.smooth_scroll_remove(4))
        self.assertFalse(s.smooth_scroll_remove(4))
        ae(len(s.smooth_scroll_regions()), 3)
        self.assertIsNone(s.smooth_scroll(4, 10))

    def test_smooth_scroll_partial_width(self):
        s = self.create_screen(cols=10, lines=5)
        ae = self.ae
        fill(s)
        self.assertTrue(s.smooth_scroll_define(1, 2, 1, 6, 4))
        # Scrolling up by less than a row moves the cells by a full row so the
        # row entering at the bottom can be drawn and renders them shifted
        ae(s.smooth_scroll(1, 5), 1)
        ae(lines(s), ['AAAAAAAAAA', 'BBCCCCBBBB', 'CCDDDDCCCC', 'DD    DDDD', 'EEEEEEEEEE'])
        ae(region(s)['offset'], H - 5)
        ae(s.smooth_scroll_overflow(1, True), ('BBBB',))
        ae(s.smooth_scroll_overflow(1, False), ())
        ae(s.smooth_scroll(1, 10), 0)
        ae(region(s)['offset'], 5)
        ae(s.smooth_scroll(1, 5), 0)
        ae(region(s)['offset'], 0)
        ae(s.smooth_scroll(1, 1), 1)
        ae(region(s)['offset'], H - 1)
        ae(lines(s), ['AAAAAAAAAA', 'BBDDDDBBBB', 'CC    CCCC', 'DD    DDDD', 'EEEEEEEEEE'])
        ae(s.smooth_scroll_overflow(1, True), ('CCCC',))  # capacity is one row
        # Reversing the direction restores rows from the overflow buffers,
        # returning to a row boundary moves the cells back
        ae(s.smooth_scroll(1, -1), -1)
        ae(region(s)['offset'], 0)
        ae(lines(s), ['AAAAAAAAAA', 'BBCCCCBBBB', 'CCDDDDCCCC', 'DD    DDDD', 'EEEEEEEEEE'])
        ae(s.smooth_scroll_overflow(1, True), ())
        ae(s.smooth_scroll_overflow(1, False), ('',))
        # The row entering at the top is blank as there are no more rows above
        ae(s.smooth_scroll(1, -1), -1)
        ae(region(s)['offset'], -(H - 1))
        ae(lines(s), ['AAAAAAAAAA', 'BB    BBBB', 'CCCCCCCCCC', 'DDDDDDDDDD', 'EEEEEEEEEE'])
        ae(s.smooth_scroll_overflow(1, False), ('',))
        ae(s.smooth_scroll(1, -H), -1)
        ae(region(s)['offset'], -(H - 1))
        ae(lines(s), ['AAAAAAAAAA', 'BB    BBBB', 'CC    CCCC', 'DDCCCCDDDD', 'EEEEEEEEEE'])
        ae(s.smooth_scroll_overflow(1, False), ('DDDD',))
        ae(s.smooth_scroll(1, -1), 0)
        ae(region(s)['offset'], -(H - 2))

    def test_smooth_scroll_capacity(self):
        s = self.create_screen(cols=4, lines=6, scrollback=0)
        ae = self.ae
        fill(s)
        self.assertTrue(s.smooth_scroll_define(1, 0, 1, 4, 5, 3))
        ae(region(s)['uses_history'], False)
        ae(s.smooth_scroll(1, 2 * H), 2)
        ae(s.smooth_scroll_overflow(1, True), ('CCCC', 'BBBB'))
        ae(s.smooth_scroll(1, 2 * H), 2)
        ae(s.smooth_scroll_overflow(1, True), ('EEEE', 'DDDD', 'CCCC'))
        ae(lines(s), ['AAAA', '', '', '', '', 'FFFF'])
        # Huge scrolls only move as many rows as there are in the rectangle and its overflow buffer
        ae(s.smooth_scroll(1, 1000 * H), 1000)
        ae(s.smooth_scroll_overflow(1, True), ('', '', ''))
        ae(region(s)['offset'], 0)
        ae(s.smooth_scroll(1, -(2**31)), -((2**31 + H - 1) // H))

    def test_smooth_scroll_history(self):
        s = self.create_screen(cols=4, lines=5, scrollback=10)
        ae = self.ae
        fill(s)
        self.assertTrue(s.smooth_scroll_define(1, 0, 0, 4, 3))
        ae(region(s)['uses_history'], True)
        ae(s.smooth_scroll(1, H + 3), 2)
        ae(s.historybuf.count, 2)
        ae(str(s.historybuf.line(0)), 'BBBB')
        ae(str(s.historybuf.line(1)), 'AAAA')
        ae(s.smooth_scroll_overflow(1, True), ())
        ae(lines(s), ['CCCC', '', '', 'DDDD', 'EEEE'])
        ae(s.smooth_scroll(1, -(H + 3)), -2)
        ae(s.historybuf.count, 0)
        ae(lines(s), ['AAAA', 'BBBB', 'CCCC', 'DDDD', 'EEEE'])
        ae(s.smooth_scroll_overflow(1, False), ('',))
        # A scrolled back viewport stays on the same content
        ae(s.smooth_scroll(1, 2 * H), 2)
        s.scroll(1, True)
        ae(s.scrolled_by, 1)
        ae(s.smooth_scroll(1, H), 1)
        ae(s.scrolled_by, 2)
        ae(s.smooth_scroll(1, -H), -1)
        ae(s.scrolled_by, 1)
        # Huge scrolls do not fill the scrollback with blank lines
        s.scroll(10, False)
        before = s.historybuf.count
        ae(s.smooth_scroll(1, 100 * H), 100)
        ae(s.historybuf.count, before + 3)

        # Opting out of using the scrollback
        s = self.create_screen(cols=4, lines=5, scrollback=10)
        fill(s)
        self.assertTrue(s.smooth_scroll_define(1, 0, 0, 4, 3, 1, True))
        ae(region(s)['uses_history'], False)
        ae(s.smooth_scroll(1, H), 1)
        ae(s.historybuf.count, 0)
        ae(s.smooth_scroll_overflow(1, True), ('AAAA',))

        # Only full width regions at the top of the main screen use the scrollback
        s = self.create_screen(cols=4, lines=5, scrollback=10)
        self.assertTrue(s.smooth_scroll_define(1, 0, 0, 3, 3))
        ae(region(s)['uses_history'], False)
        self.assertTrue(s.smooth_scroll_define(2, 0, 3, 4, 5))
        ae(region(s, 2)['uses_history'], False)
        parse_bytes(s, b'\x1b[?1049h')
        self.assertTrue(s.smooth_scroll_define(1, 0, 0, 4, 3))
        ae(region(s)['uses_history'], False)

    def test_smooth_scroll_invalidation(self):
        ae = self.ae

        def setup(**kw):
            s = self.create_screen(cols=4, lines=6, scrollback=10)
            fill(s)
            self.assertTrue(s.smooth_scroll_define(1, 0, 1, 4, 4, **kw))
            ae(s.smooth_scroll(1, 5), 1)
            ae(s.smooth_scroll(1, -10), -2)
            ae((region(s)['num_before'], region(s)['num_after'], region(s)['offset']), (0, 1, -15))
            ae(s.smooth_scroll(1, 2), 1)
            ae((region(s)['num_before'], region(s)['num_after'], region(s)['offset']), (1, 0, 3))
            return s

        def discarded(s):
            r = region(s)
            ae((r['num_before'], r['num_after'], r['offset']), (0, 0, 0))

        # Moving the lines of the screen discards the overflow buffers
        for cmd in (b'\x1b[6H\n', b'\x1b[S', b'\x1b[T', b'\x1bM', b'\x1b[2;1H\x1b[L', b'\x1b[2;1H\x1b[M', b'\x1b[2J', b'\x1b[3J', b'\x1b[22J', b'\x1b#8'):
            s = setup()
            parse_bytes(s, cmd)
            discarded(s)
        # but not moving lines that do not intersect the region
        s = setup()
        parse_bytes(s, b'\x1b[5;6r\x1b[6H\n\x1b[r')
        ae(region(s)['num_before'], 1)
        # Erasing parts of the screen does not affect the region
        s = setup()
        parse_bytes(s, b'\x1b[2;1H\x1b[K\x1b[J\x1b[1J')
        ae(region(s)['num_before'], 1)
        # Removing all regions
        for cmd in (b'\x1bc', b'\x1b[!p', b'\x1b[?1049h'):
            s = setup()
            parse_bytes(s, cmd)
            ae(s.smooth_scroll_regions(), ())
        s = setup()
        s.resize(6, 4)
        ae(s.smooth_scroll_regions(), ())

        # When the scrollback is the overflow buffer above the region scrolling
        # the screen into it only discards the rows below the region
        s = self.create_screen(cols=4, lines=5, scrollback=10)
        fill(s)
        self.assertTrue(s.smooth_scroll_define(1, 0, 0, 4, 3))
        ae(s.smooth_scroll(1, -5), -1)
        ae((region(s)['num_after'], region(s)['offset']), (1, -15))
        parse_bytes(s, b'\x1b[5H\n')
        ae((region(s)['num_after'], region(s)['offset']), (0, 0))
        ae(s.smooth_scroll(1, 5), 1)
        parse_bytes(s, b'\x1b[5H\n')
        ae((region(s)['num_after'], region(s)['offset']), (0, 15))

    def test_smooth_scroll_selections(self):
        ae = self.ae
        s = self.create_screen(cols=10, lines=5)
        fill(s)
        self.assertTrue(s.smooth_scroll_define(1, 2, 1, 6, 5))

        def select(x1, y1, x2, y2, rectangle=False):
            s.start_selection(x1, y1, rectangle)
            s.update_selection(x2, y2)
            self.assertTrue(s.has_selection())

        # A selection inside the rectangle moves with it
        select(2, 2, 4, 2)
        ae(s.text_for_selection(False, False), ('CCC',))
        ae(s.smooth_scroll(1, 1), 1)
        ae(s.text_for_selection(False, False), ('CCC',))
        ae(s.smooth_scroll(1, -1), -1)
        ae(s.text_for_selection(False, False), ('CCC',))
        ae(s.smooth_scroll(1, -H), -1)
        ae(s.text_for_selection(False, False), ('CCC',))
        # and is cleared when it moves out of it
        ae(s.smooth_scroll(1, 3 * H), 3)
        self.assertFalse(s.has_selection())
        # A selection crossing the edges is cleared
        fill(s)
        select(0, 2, 4, 2)
        s.smooth_scroll(1, H)
        self.assertFalse(s.has_selection())
        # A multi-line selection spans the full width so it is not inside the rectangle
        fill(s)
        select(2, 2, 3, 3)
        s.smooth_scroll(1, H)
        self.assertFalse(s.has_selection())
        # unless it is a rectangle selection
        fill(s)
        select(2, 2, 3, 3, True)
        before = s.text_for_selection(False, False)
        ae(''.join(before), 'CC\nDD')
        s.smooth_scroll(1, H)
        ae(s.text_for_selection(False, False), before)
        # Selections that do not intersect the rectangle are not affected
        fill(s)
        select(7, 2, 8, 2)
        s.smooth_scroll(1, H)
        self.assertTrue(s.has_selection())

    def test_smooth_scroll_multicell(self):
        ae = self.ae

        def cell(s, x, y):
            return s.cpu_cells(y, x)

        # Wide chars that cross the left and right edges of the rectangle are removed
        s = self.create_screen(cols=10, lines=4)
        s.cursor_position(2, 2)
        s.draw('好')
        s.cursor_position(3, 6)
        s.draw('好')
        s.cursor_position(4, 4)
        s.draw('好')
        self.assertTrue(s.smooth_scroll_define(1, 2, 1, 6, 4))
        s.smooth_scroll(1, 1)
        ae(lines(s), ['', '', ' ' * 3 + '好', ''])
        ae(region(s)['offset'], H - 1)

        # Multiline chars that cross the top or bottom edge into cells outside the rectangle are removed
        s = self.create_screen(cols=10, lines=6)
        s.cursor_position(1, 3)
        multicell(s, 'A', scale=2)
        s.cursor_position(4, 3)
        multicell(s, 'B', scale=2)
        self.assertTrue(s.smooth_scroll_define(1, 0, 1, 10, 4))
        s.smooth_scroll(1, 1)
        for y in range(6):
            for x in (2, 3):
                self.assertIsNone(cell(s, x, y)['mcd'], (x, y))

        # Multiline chars split by scrolling between the rectangle and the
        # overflow buffers are kept and partially visible
        s = self.create_screen(cols=10, lines=6)
        s.cursor_position(2, 3)
        multicell(s, 'A', scale=2)
        self.assertTrue(s.smooth_scroll_define(1, 0, 1, 10, 5))
        ae(s.smooth_scroll(1, 1), 1)
        ae(cell(s, 2, 1)['y'], 1)
        ae(s.smooth_scroll_overflow(1, True)[0], '  A')
        # and restored when scrolling back
        ae(s.smooth_scroll(1, -1), -1)
        ae(cell(s, 2, 1)['y'], 0)
        ae(cell(s, 2, 2)['y'], 1)
        ae(s.smooth_scroll_overflow(1, True), ())
        # also at the bottom edge
        ae(s.smooth_scroll(1, -3 * H), -3)
        ae(cell(s, 2, 4)['y'], 0)
        ae(s.smooth_scroll_overflow(1, False)[0], '  ')
        # overwriting a split char removes its part in the overflow buffer too
        s.cursor_position(5, 3)
        s.draw('x')
        ae(str(s.line(4)), '  x')
        self.assertIsNone(cell(s, 3, 4)['mcd'])
        r = region(s)
        ae(s.smooth_scroll_overflow(1, False), ('',) * r['num_after'])
        ae(s.smooth_scroll(1, 3 * H), 3)
        for y in range(6):
            for x in (2, 3):
                self.assertIsNone(cell(s, x, y)['mcd'], (x, y))

        # A char crossing the bottom edge is removed when scrolling
        s = self.create_screen(cols=10, lines=6)
        self.assertTrue(s.smooth_scroll_define(1, 0, 1, 10, 4))
        s.cursor_position(4, 3)
        multicell(s, 'A', scale=2)  # rows 3 and 4, crossing the bottom edge
        ae(s.smooth_scroll(1, -1), -1)
        # moved into the overflow buffer below, not torn as it crossed the edge and was removed
        self.assertIsNone(cell(s, 2, 3)['mcd'])
        s = self.create_screen(cols=10, lines=6)
        self.assertTrue(s.smooth_scroll_define(1, 0, 1, 10, 5))
        s.cursor_position(2, 3)
        multicell(s, 'A', scale=2)
        ae(s.smooth_scroll(1, 1), 1)  # top row of the char in the overflow buffer
        s.smooth_scroll_remove(1)  # discarding it keeps the bottom row of the char, partially drawn
        ae([(cell(s, x, 1)['x'], cell(s, x, 1)['y'], cell(s, x, 1)['text']) for x in (2, 3)], [(0, 1, ''), (1, 1, '')])
        self.assertIsNone(cell(s, 2, 0)['mcd'])
        # as is the remaining row when a blank row enters next to it
        s = self.create_screen(cols=10, lines=6)
        self.assertTrue(s.smooth_scroll_define(1, 0, 1, 10, 5, 1))
        s.cursor_position(2, 3)
        multicell(s, 'A', scale=2)
        ae(s.smooth_scroll(1, 2 * H), 2)  # the top row of the char dropped from the overflow buffer
        ae(s.smooth_scroll(1, -H), -1)  # its bottom row restored, with a blank row above it
        ae(s.smooth_scroll(1, -H), -1)
        ae([(cell(s, x, 2)['x'], cell(s, x, 2)['y']) for x in (2, 3)], [(0, 1), (1, 1)])
        self.assertIsNone(cell(s, 2, 1)['mcd'])

        # With the scrollback as the overflow buffer chars split into it are kept
        s = self.create_screen(cols=10, lines=6, scrollback=10)
        self.assertTrue(s.smooth_scroll_define(1, 0, 0, 10, 4))
        s.cursor_position(1, 3)
        multicell(s, 'A', scale=2)
        ae(s.smooth_scroll(1, 1), 1)
        ae(cell(s, 2, 0)['y'], 1)
        ae(s.historybuf.count, 1)
        s.smooth_scroll_remove(1)
        ae(cell(s, 2, 0)['y'], 1)

    def test_smooth_scroll_draw_parts(self):
        # Programs draw only the cells of multicell chars that move into a
        # region, using the keys of the text sizing protocol for drawing part
        # of a char, see docs/smooth-scrolling-protocol.rst
        ae = self.ae
        W = 10

        def cells(s, y, xs):
            ans = []
            for x in xs:
                c = s.cpu_cells(y, x)
                ans.append(None if c['mcd'] is None else (c['x'], c['y']))
            return ans

        def draw_at(s, y, x, *a, **kw):
            s.cursor_position(y + 1, x + 1)
            multicell(s, *a, **kw)

        complete = [[(0, 0), (1, 0)], [(0, 1), (1, 1)]]

        # A double sized char scrolled into a region from below, row by row,
        # does not overwrite the status bar below the region
        s = self.create_screen(cols=6, lines=6)
        s.cursor_position(5, 1)
        s.draw('STATUS')
        self.assertTrue(s.smooth_scroll_define(1, 0, 0, 6, 4, 2, True))
        ae(s.smooth_scroll(1, H), 1)
        draw_at(s, 3, 0, 'A', width=1, scale=2, part=(0, 0, 0, 1))
        ae(s.smooth_scroll(1, H), 1)
        ae(cells(s, 2, range(2)), complete[0])  # the top row of the char is kept as it moves up
        draw_at(s, 3, 0, 'A', width=1, scale=2, part=(0, 1, 0, 1))
        ae([cells(s, y, range(2)) for y in (2, 3)], complete)
        ae(str(s.line(4)), 'STATUS')
        # the partially visible row below the region can be drawn again
        # without affecting the row of the char in the region
        ae(s.smooth_scroll(1, -5), -1)
        ae(region(s)['offset'], -15)
        ae(s.smooth_scroll(1, H - 15), 1)
        s.cursor.bold = True
        draw_at(s, 3, 0, 'A', width=1, scale=2, part=(0, 1, 0, 1))
        ae(s.smooth_scroll(1, -(H - 15)), -1)
        ae(cells(s, 3, range(2)), complete[0])
        ae(s.smooth_scroll_overflow(1, False)[0], '')
        ae(s.smooth_scroll(1, 5), 1)
        ae([cells(s, y, range(2)) for y in (2, 3)], complete)
        ae((s.line(2).cursor_from(0).bold, s.line(3).cursor_from(0).bold), (False, True))
        ae(str(s.line(4)), 'STATUS')

        # The char scrolled out of the top of the region, beyond its capacity,
        # and back into it, row by row
        for i in range(5):
            ae(s.smooth_scroll(1, H), 1)
        ae(region(s)['num_before'], 2)  # a blank row and the bottom row of the char, its top row was dropped
        ae(s.smooth_scroll(1, -2 * H), -2)
        ae(cells(s, 0, range(2)), complete[1])  # the bottom row of the char is kept alone
        ae(region(s)['num_before'], 0)
        ae(s.smooth_scroll(1, -H), -1)
        ae(cells(s, 1, range(2)), complete[1])  # and kept when a blank row moves in above it
        draw_at(s, 0, 0, 'A', width=1, scale=2, part=(0, 0, 0, 1))  # the program draws the row that moved in
        ae([cells(s, y, range(2)) for y in (0, 1)], complete)
        ae(str(s.line(4)), 'STATUS')

        # A wide char scrolled into a horizontally scrolling region, column by
        # column, does not overwrite the cells to its right
        s = self.create_screen(cols=6, lines=1)
        s.cursor_position(1, 5)
        s.draw('ZZ')
        self.assertTrue(s.smooth_scroll_define(1, 0, 0, 4, 1, 1, False, True))
        ae(s.smooth_scroll(1, W), 1)
        draw_at(s, 0, 3, '好', width=2, part=(0, 0, 1, 0))
        ae((s.cursor.x, cells(s, 0, range(6))), (4, [None, None, None, (0, 0), None, None]))
        ae(s.smooth_scroll(1, W), 1)
        draw_at(s, 0, 3, '好', width=2, part=(1, 0, 1, 0))
        ae(cells(s, 0, range(6)), [None, None, (0, 0), (1, 0), None, None])
        ae(str(s.line(0)), '  好ZZ')
        # and out of its left edge, beyond its capacity, and back into it
        ae(s.smooth_scroll(1, 4 * W), 4)
        ae(s.smooth_scroll(1, -W), -1)
        ae(cells(s, 0, range(2)), [(1, 0), None])
        ae(s.smooth_scroll(1, -W), -1)
        draw_at(s, 0, 0, '好', width=2, part=(0, 0, 1, 0))
        ae(str(s.line(0)), '好  ZZ')

    def test_smooth_scroll_gc(self):
        ae = self.ae
        s = self.create_screen(cols=10, lines=4)
        s.cursor_position(2, 1)
        parse_bytes(s, '\x1b]8;;https://x.com\x1b\\é\x1b[31mred\x1b]8;;\x1b\\'.encode())
        self.assertTrue(s.smooth_scroll_define(1, 0, 1, 10, 3, 1, True))
        ae(s.smooth_scroll(1, H), 1)
        s.erase_in_display(2)
        ae(s.smooth_scroll_overflow(1, True), ())  # erasing the screen discarded the overflow buffer
        s.cursor_position(2, 1)
        parse_bytes(s, '\x1b]8;;https://x.com\x1b\\é\x1b[31mred\x1b]8;;\x1b\\'.encode())
        ae(s.smooth_scroll(1, H), 1)
        for i in range(200):
            s.cursor_position(4, 1)
            parse_bytes(s, f'\x1b]8;;https://{i}\x1b\\{chr(0x300 + i % 50)}â\x1b[38;5;{i}mx\x1b]8;;\x1b\\'.encode())
        s.garbage_collect_text_cache()
        s.garbage_collect_hyperlink_pool()
        ae(s.smooth_scroll_overflow(1, True), ('éred',))
        ae(s.smooth_scroll(1, -H), -1)
        ae(str(s.line(1)), 'éred')
        ae(s.hyperlink_at(0, 1), 'https://x.com')
        self.assertIn('\x1b[31m', s.line(1).as_ansi())

    def test_smooth_scroll_images(self):
        from .graphics import put_helpers

        ae = self.ae
        cw, ch = 10, H
        s, dx, dy, put_image, put_ref, layers, rect_eq = put_helpers(self, cw, ch, cols=10, lines=8)

        def rows(scrolled_by=0):
            s.update_only_line_graphics_data()
            return sorted(
                (round((r['dest_rect']['top'] + 1) / dy) - scrolled_by, round((r['dest_rect']['bottom'] + 1) / dy) - scrolled_by)
                for r in layers(s, scrolled_by)
            )

        def drawn():
            # (top, bottom, region) of the images as drawn, with top and bottom in pixels
            return sorted(
                (round((r['dest_rect']['top'] + 1) / dy * H), round((r['dest_rect']['bottom'] + 1) / dy * H), r['smooth_scroll_region'])
                for r in s.update_graphics_layers()
            )

        def put(x, y, num_cols=2, num_lines=2, **kw):
            s.cursor_position(y + 1, x + 1)
            return put_image(s, cw * num_cols, ch * num_lines, num_cols=num_cols, num_lines=num_lines, cursor_movement=1, **kw)[0]

        def fresh():
            nonlocal s, dx, dy, put_image, put_ref, layers, rect_eq
            s, dx, dy, put_image, put_ref, layers, rect_eq = put_helpers(self, cw, ch, cols=10, lines=8)

        # Images inside the rectangle or crossing its edges in the direction of
        # scrolling move with it, images outside it or crossing its edges
        # across the direction of scrolling do not
        put(2, 2)  # inside
        put(6, 1)  # crossing the top edge
        put(0, 4, num_cols=1)  # outside
        put(1, 4)  # crossing the left edge
        self.assertTrue(s.smooth_scroll_define(1, 2, 2, 8, 6, 2))
        ae(rows(), [(1, 3), (2, 4), (4, 6), (4, 6)])
        ae([d[2] for d in drawn()], [1, 1, 0, 0])
        ae(s.smooth_scroll(1, 1), 1)
        ae(rows(), [(0, 2), (1, 3), (4, 6), (4, 6)])
        ae(s.smooth_scroll(1, -1), -1)
        ae(rows(), [(1, 3), (2, 4), (4, 6), (4, 6)])
        ae(s.smooth_scroll(1, -2 * H), -2)
        ae(rows(), [(3, 5), (4, 6), (4, 6), (4, 6)])
        # Images in the overflow buffers are kept as long as part of them is in them
        ae(s.smooth_scroll(1, -3 * H), -3)
        ae(rows(), [(4, 6), (4, 6), (6, 8), (7, 9)])
        ae(s.smooth_scroll(1, -H), -1)
        ae(rows(), [(4, 6), (4, 6), (7, 9)])  # moved out of the two rows of the overflow buffer

        # Images placed while the region is shifted are drawn shifted with it
        fresh()
        self.assertTrue(s.smooth_scroll_define(1, 0, 2, 10, 6, 2))
        ae(s.smooth_scroll(1, 7), 1)
        ae(region(s)['offset'], 13)
        put(2, 3)  # inside
        put(4, 0, num_lines=1)  # outside
        ae(drawn(), [(0, H, 0), (3 * H + 13, 5 * H + 13, 1)])
        ae(s.smooth_scroll(1, 1), 0)
        ae(drawn(), [(0, H, 0), (3 * H + 12, 5 * H + 12, 1)])

        # Images extending out of the region in the direction of scrolling are
        # kept whole, clipped to it, and revealed by scrolling
        fresh()
        put(2, 4, num_lines=4)
        self.assertTrue(s.smooth_scroll_define(1, 0, 2, 10, 6, 1))
        ae(drawn(), [(4 * H, 8 * H, 1)])
        ae(s.smooth_scroll(1, 2 * H), 2)
        ae(rows(), [(2, 6)])
        ae(s.smooth_scroll(1, 4 * H), 4)
        ae(rows(), [(-2, 2)])  # kept whole while part of it is in the overflow buffer
        ae(s.smooth_scroll(1, -2 * H), -2)
        ae(rows(), [(0, 4)])  # and brought back whole
        ae(s.smooth_scroll(1, 3 * H), 3)
        ae(rows(), [])  # deleted once it moved out of the overflow buffer
        ae(s.smooth_scroll(1, -5 * H), -5)
        ae(rows(), [])

        # When the region is removed images are clipped to its rectangle,
        # including images extending out of it that never moved
        fresh()
        put(2, 2)
        put(6, 4, num_lines=4)
        self.assertTrue(s.smooth_scroll_define(1, 2, 2, 8, 6, 2))
        ae(s.smooth_scroll(1, 1), 1)
        ae(rows(), [(1, 3), (3, 7)])
        s.smooth_scroll_remove(1)
        ae(rows(), [(2, 3), (3, 6)])
        ae([d[2] for d in drawn()], [0, 0])
        # and no longer move with it
        self.assertTrue(s.smooth_scroll_define(1, 2, 3, 8, 6, 2))
        ae(s.smooth_scroll(1, -1), -1)
        ae(rows(), [(2, 3), (4, 7)])

        # Images placed relative to another image move with the region when
        # the root of their chain of parents does
        fresh()
        inside = put(2, 2, num_lines=1, placement_id=1)
        outside = put(2, 0, num_lines=1, placement_id=1)
        put(0, 0, num_lines=1, parent_id=inside, parent_placement_id=1, offset_from_parent_y=-2)  # outside the rectangle
        put(0, 0, num_lines=1, parent_id=outside, parent_placement_id=1, offset_from_parent_y=3)  # inside the rectangle
        self.assertTrue(s.smooth_scroll_define(1, 0, 2, 10, 6, 2))
        ae(s.smooth_scroll(1, -H // 2), -1)
        ae(drawn(), [(0, H, 0), (H // 2, 3 * H // 2, 1), (5 * H // 2, 7 * H // 2, 1), (3 * H, 4 * H, 0)])

        # With the scrollback as the overflow buffer, images move into it and stay there
        s, dx, dy, put_image, put_ref, layers, rect_eq = put_helpers(self, cw, ch, cols=10, lines=8)
        put(2, 1)
        put(2, 6)  # below the rectangle
        self.assertTrue(s.smooth_scroll_define(1, 0, 0, 10, 4))
        ae(s.smooth_scroll(1, 3 * H), 3)
        ae(rows(), [(6, 8)])  # the other image is in the scrollback
        ae(s.historybuf.count, 3)
        ae(s.smooth_scroll(1, -2 * H), -2)
        ae(rows(), [(0, 2), (6, 8)])  # taken back from the scrollback with its rows
        ae(s.smooth_scroll(1, 2 * H), 2)
        s.smooth_scroll_remove(1)
        s.scroll(3, True)
        ae(rows(3), [(-2, 0)])  # the other image is below the viewport
        s.scroll(3, False)
        # A new region does not take back rows that were in the scrollback before it was defined
        self.assertTrue(s.smooth_scroll_define(1, 0, 0, 10, 4))
        ae(s.smooth_scroll(1, -2 * H), -2)
        ae(s.historybuf.count, 3)
        ae(rows(), [(6, 8)])
        # Images crossing the bottom edge move with the region as well
        fresh()
        put(2, 3)
        self.assertTrue(s.smooth_scroll_define(1, 0, 0, 10, 4))
        ae([d[2] for d in drawn()], [1])
        ae(s.smooth_scroll(1, 2 * H), 2)
        ae(rows(), [(1, 3)])
        ae(s.smooth_scroll(1, 3 * H), 3)
        ae(rows(), [])
        ae(rows(2), [(-2, 0)])  # in the scrollback
        ae(s.smooth_scroll(1, -5 * H), -5)
        ae(rows(), [(3, 5)])

        # Images from unicode placeholders move with their cells
        s, dx, dy, put_image, put_ref, layers, rect_eq = put_helpers(self, cw, ch, cols=10, lines=8)
        put_image(s, cw, ch, num_cols=1, num_lines=1, unicode_placeholder=1, id=42)
        s.cursor_position(3, 3)
        s.apply_sgr('38;5;42')
        s.draw('\U0010eeee̅')
        s.apply_sgr('39')
        ae(rows(), [(2, 3)])
        self.assertTrue(s.smooth_scroll_define(1, 2, 2, 8, 6))
        ae(s.smooth_scroll(1, 1), 1)
        ae(rows(), [(1, 2)])  # in the overflow buffer
        ae(s.smooth_scroll(1, -1), -1)
        ae(rows(), [(2, 3)])
        ae(s.smooth_scroll(1, -H), -1)
        ae(rows(), [(3, 4)])

    def test_smooth_scroll_placeholder_edge_rows(self):
        # Images from unicode placeholders in the partially visible rows at the
        # edges of a vertically scrolling region are drawn from the cells of
        # those rows, even when they changed without being rendered on screen
        from .graphics import put_helpers, send_command

        ae = self.ae
        cw, ch = 10, H

        def setup(top=2, left=2, right=8, render=True, private=False, pixel_scroll=True):
            s, dx, dy, put_image, put_ref, layers, rect_eq = put_helpers(self, cw, ch, cols=10, lines=8, options={'pixel_scroll': pixel_scroll})
            for i in (42, 43):
                put_image(s, cw, ch, num_cols=1, num_lines=1, unicode_placeholder=1, id=i)
            put_image(s, cw, ch, id=44, a='t')  # no virtual placement yet

            def draw(img):
                s.cursor_position(top + 1, left + 1)
                s.apply_sgr(f'38;5;{img}')
                s.draw('\U0010eeee\u0305')
                s.apply_sgr('39')

            def images():
                # (row, image id, drawn with the region) of the drawn images
                s.update_only_line_graphics_data()
                client_ids = {s.grman.image_for_client_id(i)['internal_id']: i for i in (42, 43, 44)}
                offset = region(s)['offset'] / H if s.smooth_scroll_regions() else 0
                return sorted(
                    (
                        round((r['dest_rect']['top'] + 1) / dy - (offset if r['smooth_scroll_region'] else 0)),
                        client_ids[r['image_id']],
                        bool(r['smooth_scroll_region']),
                    )
                    for r in s.update_graphics_layers()
                )

            draw(42)
            if render:
                ae(images(), [(top, 42, False)])
            self.assertTrue(s.smooth_scroll_define(1, left, top, right, top + 4, 1, private))
            # the placeholder row moves out of the rectangle, into the partially visible row above it
            ae(s.smooth_scroll(1, 1), 1)
            return s, draw, images

        def redraw(img=0):
            # Scroll the row at the edge back into the rectangle, redraw it and
            # scroll it out again, without rendering, as with synchronized output
            ae(s.smooth_scroll(1, -1), -1)
            if img:
                draw(img)
            else:
                s.cursor_position(top + 1, 1)
                s.erase_in_line(2)
            ae(s.smooth_scroll(1, 1), 1)

        for kw in (
            {},
            {'render': False},
            {'left': 0, 'right': 10},
            {'top': 0, 'left': 0, 'right': 10},  # the scrollback is the overflow buffer above the rectangle
            {'top': 0, 'left': 0, 'right': 10, 'pixel_scroll': False},  # the last line of the scrollback is only drawn in the strip
            {'top': 0, 'left': 0, 'right': 10, 'private': True},
        ):
            top = kw.get('top', 2)
            edge = top - 1
            s, draw, images = setup(**kw)
            ae(images(), [(edge, 42, True)], kw)
            redraw(43)
            ae(images(), [(edge, 43, True)], kw)
            ae(s.smooth_scroll(1, -1), -1)
            ae(images(), [(top, 43, True)], kw)
            ae(s.smooth_scroll(1, 1), 1)
            ae(images(), [(edge, 43, True)], kw)
            redraw()
            ae(images(), [], kw)
            redraw(42)
            ae(images(), [(edge, 42, True)], kw)
            if top:
                # Changing the row of the screen at the same position as the
                # edge row does not affect its images
                s.cursor_position(top, 1)
                s.erase_in_line(2)
                s.draw('x')
                ae(images(), [(edge, 42, True)], kw)
            # Placeholders in the edge row for an image without a virtual
            # placement are drawn when the placement is created
            redraw(44)
            ae(images(), [], kw)
            send_command(s, 'a=p,i=44,U=1,c=1,r=1')
            ae(images(), [(edge, 44, True)], kw)
            # and changing the virtual placement of another image does not remove them
            send_command(s, 'a=p,i=42,U=1,c=1,r=1')
            ae(images(), [(edge, 44, True)], kw)

        # Images in the scrollback from before a region using it was defined do
        # not move with it, as their rows are not taken back from the scrollback
        for pixel_scroll in (True, False):
            s, draw, images = setup(top=0, left=0, right=10, pixel_scroll=pixel_scroll)
            s.smooth_scroll_remove(1)  # the placeholder row stays in the scrollback
            self.assertTrue(s.smooth_scroll_define(1, 0, 0, 10, 4))
            ae(images(), [])
            ae(s.smooth_scroll(1, -5), -1)
            ae(images(), [], pixel_scroll)
            ae(s.smooth_scroll(1, 5), 1)
            ae(s.smooth_scroll(1, 5), 1)
            ae(s.smooth_scroll(1, -10), -2)
            ae(images(), [], pixel_scroll)

    def test_smooth_scroll_pause_rendering(self):
        ae = self.ae
        for uses_history in (True, False):
            s = self.create_screen(cols=4, lines=5, scrollback=10)
            fill(s)
            self.assertTrue(s.smooth_scroll_define(1, 0, 0, 4, 3, 1, not uses_history))
            ae(s.smooth_scroll(1, 5), 1)
            ae(s.smooth_scroll(1, -10), -2)
            ae(region(s)['offset'], -15)
            self.assertTrue(s.pause_rendering(True))
            # changes while paused do not affect the captured state and do not crash
            ae(s.smooth_scroll(1, 30), 3)
            s.smooth_scroll_remove(1)
            s.garbage_collect_text_cache()
            self.assertTrue(s.pause_rendering(False))

    def test_smooth_scroll_horizontal(self):
        ae = self.ae
        W = 10  # the cell width used by create_screen()
        s = self.create_screen(cols=10, lines=4)
        # the capacity is limited by the width for horizontal scrolling
        self.assertFalse(s.smooth_scroll_define(1, 2, 1, 6, 3, 5, False, True))
        self.assertTrue(s.smooth_scroll_define(1, 2, 1, 6, 3, 4, False, True))
        ae(region(s)['uses_history'], False)
        for y in range(s.lines):
            s.cursor_position(y + 1, 1)
            s.draw('0123456789')
        self.assertTrue(s.smooth_scroll_define(1, 2, 1, 6, 3, 1, False, True))
        ae(region(s)['horizontal'], True)
        ae(s.smooth_scroll(1, 3), 1)
        ae(region(s)['offset'], W - 3)
        ae(lines(s), ['0123456789', '01345 6789', '01345 6789', '0123456789'])
        ae(s.smooth_scroll_overflow(1, True), ('2', '2'))
        ae(s.smooth_scroll_overflow(1, False), ('', ''))
        ae(s.smooth_scroll(1, 7), 0)
        ae(region(s)['offset'], 0)
        ae(s.smooth_scroll(1, 1), 1)
        ae(lines(s)[1], '0145  6789')
        ae(s.smooth_scroll_overflow(1, True), ('3', '3'))
        # Reversing the direction restores columns from the overflow buffers
        ae(s.smooth_scroll(1, -1), -1)
        ae(region(s)['offset'], 0)
        ae(lines(s)[1], '01345 6789')
        ae(s.smooth_scroll(1, -1), -1)
        ae(region(s)['offset'], -(W - 1))
        ae(lines(s)[1], '01 3456789')
        ae(s.smooth_scroll_overflow(1, True), ('', ''))
        ae(s.smooth_scroll_overflow(1, False), ('', ''))
        # Huge scrolls only move as many columns as there are in the rectangle and its overflow buffer
        ae(s.smooth_scroll(1, 1000 * W), 1001)
        ae(lines(s)[1], '01    6789')

        # Selections inside the rectangle move with it
        s = self.create_screen(cols=10, lines=4)
        for y in range(s.lines):
            s.cursor_position(y + 1, 1)
            s.draw('0123456789')
        self.assertTrue(s.smooth_scroll_define(1, 2, 1, 6, 3, 1, False, True))
        s.start_selection(3, 1)
        s.update_selection(4, 1)
        ae(s.text_for_selection(False, False), ('34',))
        ae(s.smooth_scroll(1, 1), 1)
        ae(s.text_for_selection(False, False), ('34',))
        ae(s.smooth_scroll(1, -1), -1)
        ae(s.smooth_scroll(1, -W), -1)
        ae(s.text_for_selection(False, False), ('34',))
        ae(s.smooth_scroll(1, 2 * W), 2)
        ae(s.text_for_selection(False, False), ('34',))
        ae(s.smooth_scroll(1, W), 1)
        self.assertFalse(s.has_selection())  # moved out of the rectangle

        # Moving the lines of the screen discards the overflow buffers
        s = self.create_screen(cols=10, lines=4)
        self.assertTrue(s.smooth_scroll_define(1, 2, 1, 6, 3, 1, False, True))
        ae(s.smooth_scroll(1, 1), 1)
        parse_bytes(s, b'\x1b[S')
        r = region(s)
        ae((r['num_before'], r['num_after'], r['offset']), (0, 0, 0))

    def test_smooth_scroll_horizontal_multicell(self):
        ae = self.ae
        W = 10

        def cell(s, x, y):
            return s.cpu_cells(y, x)

        def setup(k=1):
            s = self.create_screen(cols=10, lines=4)
            self.assertTrue(s.smooth_scroll_define(1, 2, 1, 6, 3, k, False, True))
            s.cursor_position(2, 3)
            s.draw('好xy')
            return s

        # Wide chars split between the rectangle and its overflow buffers are kept
        s = setup()
        ae(s.smooth_scroll(1, 1), 1)
        ae(s.smooth_scroll_overflow(1, True), ('好', ''))
        ae((cell(s, 2, 1)['x'], cell(s, 2, 1)['mcd']['width']), (1, 2))
        ae(str(s.line(1)), '  好xy')  # the text of a split char is in its first cell present
        # and restored when scrolling back
        ae(s.smooth_scroll(1, -1), -1)
        ae((cell(s, 2, 1)['x'], cell(s, 3, 1)['x']), (0, 1))
        ae(str(s.line(1)), '  好xy')
        ae(s.smooth_scroll_overflow(1, True), ('', ''))
        # overwriting a split char removes its part in the overflow buffer too
        ae(s.smooth_scroll(1, 1), 1)
        s.cursor_position(2, 3)
        s.draw('Z')
        ae(str(s.line(1)), '  Zxy')
        ae(s.smooth_scroll_overflow(1, True), (' ', ''))  # replaced by a space, as when overwriting chars on screen
        # also on the right
        s = setup()
        ae(s.smooth_scroll(1, -2 * W), -2)
        ae(str(s.line(1)), '    好')
        ae(s.smooth_scroll(1, -1), -1)
        ae(s.smooth_scroll_overflow(1, False), ('好', ''))  # the right half of the char, the nearest first
        ae(cell(s, 5, 1)['x'], 0)
        ae(s.smooth_scroll(1, 2 * W), 3)
        s = setup()
        ae(s.smooth_scroll(1, -3 * W), -3)
        ae(cell(s, 5, 1)['x'], 0)
        ae(s.smooth_scroll_overflow(1, False)[0], '好')  # the right half of the char
        s.cursor_position(2, 6)
        s.draw('Z')
        self.assertIsNone(cell(s, 5, 1)['mcd'])
        ae(s.smooth_scroll(1, 1), 1)
        self.assertIsNone(cell(s, 5, 1)['mcd'])

        # A char whose other half was dropped from the overflow buffer is kept
        # when a blank column enters next to it
        s = setup()
        ae(s.smooth_scroll(1, 2 * W), 2)  # both halves moved out, the left half dropped
        ae(s.smooth_scroll(1, -W), -1)
        ae(cell(s, 2, 1)['x'], 1)
        ae(s.smooth_scroll(1, -W), -1)
        ae(cell(s, 3, 1)['x'], 1)
        self.assertIsNone(cell(s, 2, 1)['mcd'])

        # Wide chars crossing the edges into cells outside the rectangle are removed
        s = self.create_screen(cols=10, lines=4)
        s.cursor_position(2, 2)
        s.draw('好')
        s.cursor_position(3, 6)
        s.draw('好')
        self.assertTrue(s.smooth_scroll_define(1, 2, 1, 6, 3, 1, False, True))
        s.smooth_scroll(1, 1)
        ae(lines(s), ['', '', '', ''])
        # Multiline chars crossing the top or bottom edge are removed as well
        s = self.create_screen(cols=10, lines=6)
        s.cursor_position(1, 3)
        multicell(s, 'A', scale=2)
        self.assertTrue(s.smooth_scroll_define(1, 0, 1, 10, 4, 1, False, True))
        s.smooth_scroll(1, 1)
        for y in range(6):
            for x in range(10):
                self.assertIsNone(cell(s, x, y)['mcd'], (x, y))

    def test_smooth_scroll_split_char_edits(self):
        # Chars split between a region and its overflow buffers cannot be
        # changed by combining chars or variation selectors, as that would
        # leave the cells in the overflow buffers no longer continuing them
        ae = self.ae
        W = 10

        def cell(s, x, y):
            return s.cpu_cells(y, x)

        def setup(text='abcdefg', width=3, k=2):
            s = self.create_screen(cols=10, lines=2)
            multicell(s, 'X', width=width)
            s.draw(text)
            self.assertTrue(s.smooth_scroll_define(1, 0, 0, 10, 1, k, False, True))
            return s

        # the first cell is in the overflow buffer on the left
        s = setup()
        ae(s.smooth_scroll(1, 2 * W), 2)
        s.cursor_position(1, 2)
        s.draw('́')
        ae(str(s.line(0)), 'Xabcdefg')  # the text of the split char is in its first cell present
        ae([cell(s, x, 0)['text'] for x in range(1, 3)], ['a', 'b'])
        ae(s.smooth_scroll(1, -2 * W), -2)
        ae(str(s.line(0)), 'Xabcdefg')
        ae([cell(s, x, 0)['x'] for x in range(3)], [0, 1, 2])
        s.smooth_scroll_remove(1)
        ae(str(s.line(0)), 'Xabcdefg')
        # the last cells are in the overflow buffer on the right
        s = setup(k=8)
        ae(s.smooth_scroll(1, -8 * W), -8)
        ae(cell(s, 8, 0)['x'], 0)
        s.cursor_position(1, 10)
        s.draw('́')
        ae(cell(s, 8, 0)['text'], 'X')
        ae(s.smooth_scroll(1, 8 * W), 8)
        ae(str(s.line(0)), 'Xabcdefg')
        # a complete char in a region can be changed
        s = setup()
        s.cursor_position(1, 4)
        s.draw('́')
        ae(str(s.line(0)), 'X́abcdefg')
        ae(s.smooth_scroll(1, W), 1)
        ae(s.smooth_scroll(1, -W), -1)
        ae(str(s.line(0)), 'X́abcdefg')
        # VS15 does not narrow a split wide char
        s = self.create_screen(cols=10, lines=2)
        s.draw('⌚abc')
        self.assertTrue(s.smooth_scroll_define(1, 0, 0, 10, 1, 1, False, True))
        ae(s.smooth_scroll(1, W), 1)
        s.cursor_position(1, 2)
        s.draw('︎')
        ae(str(s.line(0)), '⌚abc')
        ae((cell(s, 0, 0)['x'], cell(s, 0, 0)['mcd']['width']), (1, 2))
        ae(s.smooth_scroll(1, -W), -1)
        ae(str(s.line(0)), '⌚abc')
        # URL detection treats a split char like the complete char
        s = self.create_screen(cols=20, lines=2)
        s.draw('http://exampleabcdef⌚abc')
        self.assertTrue(s.smooth_scroll_define(1, 0, 1, 20, 2, 1, False, True))
        ae(s.smooth_scroll(1, W), 1)
        s.detect_url(3, 0)
        # the URL continues over the char, as when it is complete, whose text
        # is in its first cell present
        ae(''.join(s.text_for_marked_url()), 'http://exampleabcdef⌚abc')

        # A selection starting on a split char does not extend to the cells
        # before it, outside the region, which are not part of the char
        s = self.create_screen(cols=8, lines=1, scrollback=0)
        s.draw('xy好cd')
        self.assertTrue(s.smooth_scroll_define(1, 2, 0, 7, 1, 1, False, True))
        ae(s.smooth_scroll(1, W), 1)
        s.start_selection(2, 0)
        s.update_selection(3, 0)
        ae(s.text_for_selection(False, False), ('好c',))  # the text of the split char is in its first cell present

        # A multiline char with its lower row in the overflow buffer below a vertically scrolled region
        s = self.create_screen(cols=10, lines=4)
        s.cursor_position(2, 1)
        multicell(s, 'X', scale=2)
        self.assertTrue(s.smooth_scroll_define(1, 0, 0, 10, 3, 1, False, False))
        ae(s.smooth_scroll(1, -H), -1)
        ae((cell(s, 0, 2)['y'], cell(s, 0, 2)['text']), (0, 'X'))
        s.cursor_position(3, 3)
        s.draw('́')
        ae(cell(s, 0, 2)['text'], 'X')
        ae(s.smooth_scroll(1, H), 1)
        ae([cell(s, 0, y)['text'] for y in (1, 2)], ['X', ''])
        ae([cell(s, 0, y)['y'] for y in (1, 2)], [0, 1])

        # A multiline char cut off at the bottom of the screen in a region,
        # with nothing in the overflow buffers, can be changed
        for horizontal in (False, True):
            s = self.create_screen(cols=10, lines=3)
            s.cursor_position(2, 1)
            multicell(s, 'X', scale=2)
            s.cursor_position(1, 1)
            s.reverse_index()
            ae((cell(s, 0, 2)['y'], cell(s, 0, 2)['text']), (0, 'X'))
            self.assertTrue(s.smooth_scroll_define(1, 0, 0, 10, 3, 1, False, horizontal))
            s.cursor_position(3, 3)
            s.draw('\u0301')
            ae(cell(s, 0, 2)['text'], 'X\u0301')

        # URL detection on a lower row of a multiline char whose top row is
        # in the overflow buffer does not look at the row above the region
        s = self.create_screen(cols=20, lines=4, scrollback=0)
        s.draw('http://example.com/')
        s.cursor_position(2, 1)
        multicell(s, 'X', scale=2)
        self.assertTrue(s.smooth_scroll_define(1, 0, 1, 20, 4, 1, False, False))
        ae(s.smooth_scroll(1, H), 1)
        ae(cell(s, 0, 1)['y'], 1)
        s.detect_url(0, 1)
        ae(s.text_for_marked_url(), ())

        # Erasing the display removes the parts of erased chars in the overflow buffers
        for how, cursor_y in ((0, 1), (1, 3)):
            s = self.create_screen(cols=10, lines=3)
            s.cursor_position(2, 1)
            multicell(s, 'X', width=3)
            s.draw('abcdefg')
            self.assertTrue(s.smooth_scroll_define(1, 0, 1, 10, 2, 1, False, True))
            ae(s.smooth_scroll(1, W), 1)
            s.cursor_position(cursor_y, 1)
            parse_bytes(s, f'\x1b[{how}J'.encode())
            ae(s.smooth_scroll_overflow(1, True), ('',))
            ae(s.smooth_scroll(1, -W), -1)
            for x in range(10):
                self.assertIsNone(cell(s, x, 1)['mcd'], (how, x))
            s.smooth_scroll_remove(1)
            s.cursor_position(2, 1)
            s.draw('Z')
            ae(str(s.line(1)), 'Z')

    def test_smooth_scroll_horizontal_images(self):
        from .graphics import put_helpers

        ae = self.ae
        cw, ch = 10, H
        s, dx, dy, put_image, put_ref, layers, rect_eq = put_helpers(self, cw, ch, cols=10, lines=6)

        def cols():
            s.update_only_line_graphics_data()
            return sorted((round((r['dest_rect']['left'] + 1) / dx), round((r['dest_rect']['right'] + 1) / dx)) for r in layers(s))

        def put(x, y, num_cols=2, num_lines=1):
            s.cursor_position(y + 1, x + 1)
            put_image(s, cw * num_cols, ch * num_lines, num_cols=num_cols, num_lines=num_lines, cursor_movement=1)

        put(3, 2)  # inside
        put(1, 3)  # crossing the left edge, in the direction of scrolling
        put(4, 0, num_lines=2)  # crossing the top edge, across the direction of scrolling
        self.assertTrue(s.smooth_scroll_define(1, 2, 1, 8, 5, 2, False, True))
        ae(cols(), [(1, 3), (3, 5), (4, 6)])
        ae(s.smooth_scroll(1, 1), 1)
        ae(cols(), [(0, 2), (2, 4), (4, 6)])
        ae(s.smooth_scroll(1, 2 * cw), 2)
        ae(cols(), [(0, 2), (4, 6)])  # in the overflow buffer, the other one moved out of it
        ae(s.smooth_scroll(1, 2 * cw), 2)
        ae(cols(), [(4, 6)])  # moved out of the two columns of the overflow buffer
        ae(s.smooth_scroll(1, cw - 1), 0)
        ae(region(s)['offset'], 0)
        # When the region is removed images are clipped to its rectangle
        put(2, 2)
        ae(s.smooth_scroll(1, 1), 1)
        ae(cols(), [(1, 3), (4, 6)])
        s.smooth_scroll_remove(1)
        ae(cols(), [(2, 3), (4, 6)])

        # Images from unicode placeholders are split at the edges of the
        # rectangle, so that each part moves with its cells
        s, dx, dy, put_image, put_ref, layers, rect_eq = put_helpers(self, cw, ch, cols=10, lines=6)
        put_image(s, 4 * cw, ch, num_cols=4, num_lines=1, unicode_placeholder=1, id=42)
        s.cursor_position(3, 1)
        s.apply_sgr('38;5;42')
        s.draw(''.join('\U0010eeee\u0305' + c for c in '\u0305\u030d\u030e\u0310'))
        s.apply_sgr('39')
        ae(cols(), [(0, 4)])
        self.assertTrue(s.smooth_scroll_define(1, 2, 1, 8, 5, 2, False, True))
        ae(cols(), [(0, 2), (2, 4)])
        s.smooth_scroll_remove(1)
        ae(cols(), [(0, 4)])
        self.assertTrue(s.smooth_scroll_define(1, 2, 1, 8, 5, 2, False, True))
        ae(s.smooth_scroll(1, 1), 1)
        ae(cols(), [(0, 2), (2, 3)])  # not drawn in the partially visible column

    def test_smooth_scroll_horizontal_pause_rendering(self):
        ae = self.ae
        s = self.create_screen(cols=10, lines=4)
        for y in range(s.lines):
            s.cursor_position(y + 1, 1)
            s.draw('0123456789')
        self.assertTrue(s.smooth_scroll_define(1, 2, 1, 6, 3, 2, False, True))
        ae(s.smooth_scroll(1, 3), 1)
        self.assertTrue(s.pause_rendering(True))
        ae(s.smooth_scroll(1, -13), -2)
        s.smooth_scroll_remove(1)
        s.garbage_collect_text_cache()
        self.assertTrue(s.pause_rendering(False))

    def test_smooth_scroll_protocol(self):
        from kitty.fast_data_types import SMOOTH_SCROLL_CODE

        ae = self.ae
        s = self.create_screen(cols=10, lines=6)

        def cmd(payload):
            parse_bytes(s, f'\x1b]{SMOOTH_SCROLL_CODE};{payload}\x1b\\'.encode())

        def rect(id=1):
            r = region(s, id)
            return r['left'], r['top'], r['right'], r['bottom'], r['capacity'], r['horizontal'], r['private_overflow']

        def reply(payload):
            s.callbacks.clear()
            cmd(payload)
            return s.callbacks.wtcbuf.decode()

        # coordinates are one based, the size defaults to the rest of the screen
        cmd('a=d:i=1')
        ae(rect(), (0, 0, 10, 6, 1, False, False))
        cmd('a=d:i=1:x=3:y=2:w=4:h=3:k=2:p=1')
        ae(rect(), (2, 1, 6, 4, 2, False, True))
        cmd('a=d:i=2:x=7:o=h:k=100')
        ae(rect(2), (6, 0, 10, 6, 4, True, False))  # the capacity is clamped to the width
        # invalid commands are ignored
        for bad in ('a=d', 'a=d:i=3:x=11', 'a=d:i=3:y=7', 'a=d:i=3:x=9:w=3', 'a=d:i=3:y=6:h=2', 'a=d:i=3:x=3:y=3', 'a=d:i=3:Q=1'):
            cmd(bad)
            ae(len(s.smooth_scroll_regions()), 2, bad)
        self.assertEqual(s.callbacks.wtcbuf, b'')  # nothing but queries reply
        # scrolling
        fill(s)
        cmd('a=s:i=1:d=5')
        ae((region(s)['offset'], region(s)['num_before']), (H - 5, 1))
        cmd('a=s:i=1:d=-5')
        ae(region(s)['offset'], 0)
        cmd('a=s:d=5')  # no id
        ae(region(s)['offset'], 0)
        # removing
        cmd('a=r:i=1')
        ae([r['id'] for r in s.smooth_scroll_regions()], [2])
        cmd('a=d:i=1:h=1')
        cmd('a=r')
        ae(s.smooth_scroll_regions(), ())

        # queries
        prefix = f'\x1b]{SMOOTH_SCROLL_CODE};a=q'
        ae(reply('a=q'), f'{prefix}:n=4\x1b\\')
        ae(reply('a=q:e=d:o=h:k=3:p=1:x=2:d=4'), f'{prefix}:e=d:x=2:k=3:o=h:p=1\x1b\\')
        ae(reply('a=q:e=s:d=-4:x=2'), f'{prefix}:e=s:d=-4\x1b\\')
        ae(reply('a=q:e=r:i=3'), f'{prefix}:e=r\x1b\\')
        ae(reply('a=q:e=Z:d=1'), f'{prefix}\x1b\\')  # unknown action
        ae(reply('a=q:Z=1'), '')  # unknown keys make the command malformed
        ae(s.smooth_scroll_regions(), ())  # queries have no effect

    def test_smooth_scroll_review_fixes(self):
        from kitty.fast_data_types import SMOOTH_SCROLL_CODE

        ae = self.ae

        # Selections in the scrollback move with it when a region using it scrolls
        s = self.create_screen(cols=4, lines=5, scrollback=10)
        fill(s)
        self.assertTrue(s.smooth_scroll_define(1, 0, 0, 4, 3))
        s.start_selection(0, 0)
        s.update_selection(1, 0)
        ae(s.text_for_selection(False, False), ('AA',))
        for _ in range(2):
            ae(s.smooth_scroll(1, H), 1)
            ae(s.text_for_selection(False, False), ('AA',))
        ae(s.smooth_scroll(1, -H), -1)
        ae(s.text_for_selection(False, False), ('AA',))

        # Only rows that moved into the scrollback from the region are taken back
        s = self.create_screen(cols=4, lines=5, scrollback=10)
        s.draw('old')
        parse_bytes(s, b'\r\n' * 5)  # push a line of earlier output into the scrollback
        ae(s.historybuf.count, 1)
        fill(s)
        self.assertTrue(s.smooth_scroll_define(1, 0, 0, 4, 3))
        ae(s.smooth_scroll(1, H), 1)
        ae(s.historybuf.count, 2)
        ae(s.smooth_scroll(1, -2 * H), -2)
        ae(s.historybuf.count, 1)
        ae(str(s.historybuf.line(0)), 'old')
        ae(lines(s)[:3], ['', 'AAAA', 'BBBB'])
        # Clearing the scrollback forgets the rows moved into it
        ae(s.smooth_scroll(1, 2 * H), 2)
        s.erase_in_display(3)
        fill(s)
        self.assertTrue(s.smooth_scroll_define(1, 0, 0, 4, 3))
        ae(s.smooth_scroll(1, H), 1)
        parse_bytes(s, b'\x1b[3J')
        ae(s.smooth_scroll(1, -H), -1)
        ae(s.historybuf.count, 0)

        # Inserting or deleting chars discards the columns kept by horizontally scrolling regions
        for cmd, x, discarded in ((b'@', 3, True), (b'P', 3, True), (b'P', 1, True), (b'@', 8, False), (b'P', 7, False)):
            s = self.create_screen(cols=10, lines=4)
            fill(s)
            self.assertTrue(s.smooth_scroll_define(1, 2, 1, 6, 3, 1, False, True))
            ae(s.smooth_scroll(1, 1), 1)
            parse_bytes(s, f'\x1b[2;{x}H\x1b[{cmd.decode()}'.encode())
            ae(region(s)['num_before'] == 0, discarded, (cmd, x))
        # but not for vertically scrolling ones
        s = self.create_screen(cols=10, lines=4)
        self.assertTrue(s.smooth_scroll_define(1, 2, 1, 6, 3))
        ae(s.smooth_scroll(1, 1), 1)
        parse_bytes(s, b'\x1b[2;3H\x1b[P')
        ae(region(s)['num_before'], 1)

        # Feature queries do not echo keys with their default values and p must be 0 or 1
        s = self.create_screen(cols=10, lines=4)

        def reply(payload):
            s.callbacks.clear()
            parse_bytes(s, f'\x1b]{SMOOTH_SCROLL_CODE};{payload}\x1b\\'.encode())
            return s.callbacks.wtcbuf.decode()

        ae(reply('a=q:e=d:x=1:y=1:k=1:o=v:p=0'), f'\x1b]{SMOOTH_SCROLL_CODE};a=q:e=d\x1b\\')
        ae(reply('a=q:e=d:p=2'), f'\x1b]{SMOOTH_SCROLL_CODE};a=q:e=d\x1b\\')
        reply('a=d:i=1:p=2')
        ae(s.smooth_scroll_regions(), ())

    def test_smooth_scroll_absolute(self):
        import random

        from kitty.fast_data_types import SMOOTH_SCROLL_CODE

        ae = self.ae

        def state(s):
            r = region(s)
            return lines(s), r['offset'], r['num_before'], r['num_after'], s.smooth_scroll_overflow(1, True), s.smooth_scroll_overflow(1, False)

        # Scrolling to absolute positions is the same as scrolling by the
        # differences between them, including for regions using the scrollback,
        # whose shifts are capped
        rng = random.Random(1234)
        for horizontal, rect, start in ((False, (1, 1, 7, 5), 0), (True, (1, 1, 7, 5), -30), (False, (0, 0, 8, 4), 3 * H)):
            rel, ab = self.create_screen(cols=8, lines=6, scrollback=20), self.create_screen(cols=8, lines=6, scrollback=20)
            for s in (rel, ab):
                fill(s)
                self.assertTrue(s.smooth_scroll_define(1, *rect, 2, False, horizontal, start))
            ae(region(ab)['uses_history'], rect[0] == 0)
            pos = start
            for i in range(200):
                d = rng.choice((rng.randint(-25, 25), rng.randint(-90, 90), 0))
                pos += d
                ae(rel.smooth_scroll(1, d), ab.smooth_scroll_to(1, pos), (horizontal, i, d))
                ae(state(rel), state(ab), (horizontal, i, d))
                ae((region(rel)['position'], region(rel)['first_row']), (region(ab)['position'], region(ab)['first_row']))
                ae(rel.historybuf.count, ab.historybuf.count)
            ae(region(ab)['position'], pos)

        # Scrolling to an absolute position restores the offset the program
        # expects after the terminal reset it
        s = self.create_screen(cols=4, lines=6)
        fill(s)
        self.assertTrue(s.smooth_scroll_define(1, 0, 1, 4, 4))
        ae(s.smooth_scroll(1, 5), 1)
        ae((region(s)['offset'], region(s)['position'], region(s)['first_row']), (H - 5, 5, 1))
        parse_bytes(s, b'\x1b[2J')
        ae(region(s)['offset'], 0)
        ae(s.smooth_scroll_to(1, 5), 0)
        ae(region(s)['offset'], H - 5)
        # and the rows move exactly as the program calculated from the offset
        # it expected, here backwards by one row to an offset of -3
        parse_bytes(s, b'\x1b[2J')
        ae(s.smooth_scroll_to(1, 3), -1)
        ae((region(s)['offset'], region(s)['first_row']), (-3, 0))
        parse_bytes(s, b'\x1b[2J')
        ae(s.smooth_scroll_to(1, H + 3), 2)
        ae((region(s)['offset'], region(s)['first_row']), (H - 3, 2))
        # The position a region is defined with sets the row of content at its top
        self.assertTrue(s.smooth_scroll_define(1, 0, 1, 4, 4, 1, False, False, 2 * H))
        ae((region(s)['position'], region(s)['first_row'], region(s)['offset']), (2 * H, 2, 0))
        ae(s.smooth_scroll_to(1, 2 * H + 5), 1)
        ae(region(s)['offset'], H - 5)
        ae(s.smooth_scroll_to(1, 2 * H), -1)
        ae(region(s)['offset'], 0)
        self.assertTrue(s.smooth_scroll_define(1, 0, 1, 4, 4, 1, False, False, -2 * H))
        ae((region(s)['first_row'], region(s)['offset']), (-2, 0))
        ae(s.smooth_scroll_to(1, -H - 5), 1)
        ae(region(s)['offset'], 5)
        # The position must be at the start of a row (column) and in range,
        # invalid definitions leave the existing region unchanged
        for bad in (-H - 5, 1, 2**31, -(2**31)):
            self.assertFalse(s.smooth_scroll_define(1, 0, 1, 4, 4, 1, False, False, bad), bad)
        ae(region(s)['position'], -H - 5)
        self.assertIsNone(s.smooth_scroll_to(2, 0))
        # Positions are clamped
        s.smooth_scroll_to(1, 2**63 - 1)
        ae(region(s)['position'], 2**31 - 1)
        ae(region(s)['offset'], (region(s)['first_row'] * H) - (2**31 - 1))
        s.smooth_scroll(1, 100)
        ae(region(s)['position'], 2**31 - 1)

        # Recovering from other resets: moving the lines of the screen does
        # not change the position, the program has to draw the region again,
        # but the offset is restored, for vertical and horizontal regions
        for horizontal, reset in ((False, b'\x1b[S'), (False, b'\x1b[3;1H\x1b[L'), (True, b'\x1b[3;3H\x1b[@'), (True, b'\x1b[2J')):
            s = self.create_screen(cols=6, lines=6)
            fill(s)
            h = 10 if horizontal else H  # the cell width and height used by create_screen()
            self.assertTrue(s.smooth_scroll_define(1, 1, 1, 5, 5, 1, False, horizontal))
            ae(s.smooth_scroll_to(1, 3 * h + 4), 4)
            before = region(s)['offset'], region(s)['first_row']
            parse_bytes(s, reset)
            ae(region(s)['offset'], 0, reset)
            ae(s.smooth_scroll_to(1, 3 * h + 4), 0)
            ae((region(s)['offset'], region(s)['first_row']), before, reset)
            ae(s.smooth_scroll_to(1, 3 * h + 1), -1)
            ae(region(s)['offset'], -1)

        # Scrolling the screen into the scrollback moves the top row of a
        # region using it into the scrollback, as if it was scrolled by a row
        s = self.create_screen(cols=4, lines=5, scrollback=10)
        fill(s)
        self.assertTrue(s.smooth_scroll_define(1, 0, 0, 4, 3))
        ae(s.smooth_scroll(1, 5), 1)
        parse_bytes(s, b'\x1b[5H\n')
        ae((region(s)['position'], region(s)['first_row'], region(s)['offset']), (H + 5, 2, H - 5))
        ae(s.smooth_scroll_to(1, H + 5), 0)
        ae(region(s)['offset'], H - 5)
        # a negative offset is reset to zero and restored by the next absolute scroll
        ae(s.smooth_scroll_to(1, H + 2), -1)
        ae(region(s)['offset'], -2)
        parse_bytes(s, b'\x1b[5H\n')
        ae((region(s)['position'], region(s)['first_row'], region(s)['offset']), (2 * H + 2, 2, 0))
        ae(s.smooth_scroll_to(1, 2 * H + 2), 0)
        ae(region(s)['offset'], -2)

        # The escape codes
        s = self.create_screen(cols=10, lines=6)
        prefix = f'\x1b]{SMOOTH_SCROLL_CODE};a=q'

        def cmd(payload):
            parse_bytes(s, f'\x1b]{SMOOTH_SCROLL_CODE};{payload}\x1b\\'.encode())

        def reply(payload):
            s.callbacks.clear()
            cmd(payload)
            return s.callbacks.wtcbuf.decode()

        fill(s)
        cmd('a=d:i=1:y=2:h=3:k=2:P=40')
        ae((region(s)['position'], region(s)['first_row']), (40, 2))
        cmd('a=d:i=1:y=2:h=3:k=2:P=41')  # not at the start of a row
        ae(region(s)['position'], 40)
        cmd('a=s:i=1:P=45')
        ae((region(s)['position'], region(s)['offset']), (45, H - 5))
        cmd('a=s:i=1:P=0:d=7')  # P takes precedence over d
        ae((region(s)['position'], region(s)['offset']), (0, 0))
        cmd('a=s:i=1:P=-3')
        ae((region(s)['position'], region(s)['offset'], region(s)['first_row']), (-3, -(H - 3), -1))
        cmd('a=s:i=1:d=3')
        ae((region(s)['position'], region(s)['offset']), (0, 0))
        ae(s.callbacks.wtcbuf, b'')
        # Querying the state of a region
        cmd('a=s:i=1:P=25')
        ae(reply('a=q:i=1'), f'{prefix}:i=1:P=25:r={H - 5}:b=2:f=0\x1b\\')
        parse_bytes(s, b'\x1b[2J')
        ae(reply('a=q:i=1'), f'{prefix}:i=1:P=25:r=0:b=0:f=0\x1b\\')
        ae(reply('a=q:i=7'), f'{prefix}:i=7\x1b\\')  # no such region
        # with the scrollback as the overflow buffer above the region
        s = self.create_screen(cols=4, lines=5, scrollback=10)
        fill(s)
        cmd('a=d:i=1:h=3')
        cmd('a=s:i=1:P=45')
        ae(reply('a=q:i=1'), f'{prefix}:i=1:P=45:r={H - 5}:b=3:f=0\x1b\\')
        # Feature queries
        ae(reply('a=q:e=s:P=0'), f'{prefix}:e=s:P=0\x1b\\')
        ae(reply('a=q:e=s:P=-5:d=2'), f'{prefix}:e=s:d=2:P=-5\x1b\\')
        ae(reply('a=q:e=d:P=40'), f'{prefix}:e=d:P=40\x1b\\')
        ae(reply('a=q:e=d:P=0'), f'{prefix}:e=d\x1b\\')
        ae(reply('a=q:e=r:i=1'), f'{prefix}:e=r\x1b\\')  # i in feature queries is not a region query
