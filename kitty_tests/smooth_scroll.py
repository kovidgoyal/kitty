#!/usr/bin/env python
# License: GPLv3 Copyright: 2026, Kovid Goyal <kovid at kovidgoyal.net>

from kitty.fast_data_types import Screen

from .base import BaseTest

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

    def test_smooth_scroll_absolute(self):
        import random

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

    def test_shared_data(self):
        self.run_shared_tests('smooth_scroll_tests.json')

    def test_shared_data_pixel_scroll(self):
        # The shared tests run without pixel scrolling, which the Go screen does
        # not have, the C screen gives the same results with it
        self.run_shared_tests('smooth_scroll_tests.json', screen_options={'pixel_scroll': True})
