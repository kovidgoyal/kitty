#!/usr/bin/env python
# License: GPLv3 Copyright: 2026, kitty contributors

import json
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path


@unittest.skipUnless(sys.platform == 'darwin', 'Requires the Cocoa backend')
class CocoaIMETest(unittest.TestCase):
    def test_cancellation_and_keyboard_ime_escape(self) -> None:
        from kitty.constants import glfw_path

        root = Path(__file__).resolve().parent.parent
        with tempfile.TemporaryDirectory(prefix='kitty-cocoa-ime-') as directory:
            library = Path(directory) / 'probe.dylib'
            compile_result = subprocess.run(
                [
                    '/usr/bin/xcrun',
                    'clang',
                    '-dynamiclib',
                    '-D_GLFW_COCOA',
                    '-Wall',
                    '-Wextra',
                    '-Werror',
                    '-Wno-unused-parameter',
                    '-framework',
                    'AppKit',
                    '-I',
                    str(root),
                    str(root / 'kitty_tests/cocoa_ime.m'),
                    '-o',
                    str(library),
                ],
                capture_output=True,
                text=True,
            )
            self.assertEqual(compile_result.returncode, 0, compile_result.stdout + compile_result.stderr)
            loader = (
                'import ctypes,sys; p=ctypes.CDLL(sys.argv[1]); p.run_ime_tests.argtypes=[ctypes.c_char_p]; sys.exit(p.run_ime_tests(sys.argv[2].encode()))'
            )
            run = subprocess.run(
                [
                    '/usr/bin/python3',
                    '-c',
                    loader,
                    str(library),
                    glfw_path('cocoa'),
                ],
                capture_output=True,
                text=True,
            )
            self.assertEqual(run.returncode, 0, run.stdout + run.stderr)
            result = json.loads(run.stdout)
            self.assertGreaterEqual(result['checks'], 25)
            self.assertEqual(result['failures'], 0)
            print(run.stdout.strip(), flush=True)
