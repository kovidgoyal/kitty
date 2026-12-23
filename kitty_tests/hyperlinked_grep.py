#!/usr/bin/env python
# License: GPLv3

import shutil
import subprocess
from pathlib import Path
from tempfile import TemporaryDirectory
from urllib.parse import unquote, urlsplit

from kitty.constants import kitten_exe

from .base import BaseTest


class TestHyperlinkedGrep(BaseTest):
    def test_count_hyperlinks(self) -> None:
        if not shutil.which('rg'):
            self.skipTest('rg not found in PATH')
        with TemporaryDirectory() as tdir:
            for name in ('app-12:34:56.log', 'report:2026'):
                path = Path(tdir) / name
                path.write_text('log log\nlog\n', encoding='utf-8')
                for flag, count in (('--count', 2), ('--count-matches', 3)):
                    with self.subTest(name=name, flag=flag):
                        output = subprocess.check_output(
                            [kitten_exe(), 'hyperlinked-grep', '--no-config', '--color=never', flag, 'log', name],
                            cwd=tdir,
                            timeout=10,
                            text=True,
                        )
                        link, _, text = output.partition('\x1b\\')
                        self.ae(unquote(urlsplit(link.removeprefix('\x1b]8;;')).path), str(path.resolve()))
                        self.ae(text.splitlines()[0], f'{name}:{count}')
