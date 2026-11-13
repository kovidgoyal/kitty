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
        backend = glfw_path('cocoa')
        # As in test_macos_dictation_forwarding, the probe must load the
        # sanitizer runtime at startup when testing an instrumented backend.
        symbols = subprocess.check_output(['nm', '-g', backend], text=True)
        asan_flags = ['-fsanitize=address,undefined', '-fno-omit-frame-pointer'] if '__asan_init' in symbols else []
        with tempfile.TemporaryDirectory(prefix='kitty-cocoa-ime-') as directory:
            probe = Path(directory) / 'probe'
            compile_result = subprocess.run(
                [
                    'clang',
                    *asan_flags,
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
                    str(probe),
                ],
                capture_output=True,
                text=True,
            )
            self.assertEqual(compile_result.returncode, 0, compile_result.stdout + compile_result.stderr)
            run = subprocess.run([probe, backend], capture_output=True, text=True)
            self.assertEqual(run.returncode, 0, run.stdout + run.stderr)
            result = json.loads(run.stdout)
            self.assertGreaterEqual(result['checks'], 25)
            self.assertEqual(result['failures'], 0)
            print(run.stdout.strip(), flush=True)
