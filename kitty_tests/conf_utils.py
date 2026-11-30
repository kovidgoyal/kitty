#!/usr/bin/env python
# License: GPLv3 Copyright: 2026, Kovid Goyal <kovid at kovidgoyal.net>

import unittest

from kitty.conf.utils import number_with_unit


class TestNumberWithUnit(unittest.TestCase):
    def test_trailing_garbage_is_rejected(self):
        for value in ('10% garbage', '10 px junk', '0.5ratio extra'):
            with self.subTest(value=value), self.assertRaises(ValueError):
                number_with_unit(value, '%', 'ratio')

    def test_surrounding_whitespace_is_allowed(self):
        self.assertEqual(number_with_unit('  10 %  ', '%', 'ratio'), (10.0, '%'))
