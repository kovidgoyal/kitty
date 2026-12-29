#!/usr/bin/env python
# License: GPLv3 Copyright: 2026, Kovid Goyal <kovid at kovidgoyal.net>

import hashlib
import hmac
from contextlib import suppress
from functools import lru_cache

from kitty.constants import is_freebsd, is_linux, is_macos


@lru_cache(maxsize=8)
def machine_id(salt: str = '') -> str:
    mid = b''
    if is_macos:
        from kitty.fast_data_types import cocoa_get_machine_id

        mid = cocoa_get_machine_id().rstrip().encode()
    else:
        with suppress(OSError), open('/etc/machine-id', 'rb') as f:
            mid = f.read().rstrip()
    if not salt:
        return mid.decode()
    hmac_obj = hmac.new(salt.encode(), mid, hashlib.sha256)
    return hmac_obj.hexdigest()


SYSTEM_ID_KEY = 'tty-graphics-protocol-machine-id'


def read_boot_id() -> str | None:
    """
    A random identifier that changes every time the system boots. None if this
    platform does not have one, empty if it could not be read.
    """
    if is_macos or is_freebsd:
        from kitty.fast_data_types import read_sysctl

        try:
            if is_macos:
                return read_sysctl('kern.bootsessionuuid').rstrip(b'\0').decode()
            return read_sysctl('kern.boot_id').hex()
        except (OSError, UnicodeDecodeError):
            return ''
    if is_linux:
        try:
            with open('/proc/sys/kernel/random/boot_id') as f:
                return f.read().rstrip()
        except (OSError, UnicodeDecodeError):
            return ''
    return None


def system_id_for(mid: str, boot_id: str | None) -> str:
    # Hashing a missing id would give a value that anyone can calculate.
    # systemd uses uninitialized before the machine id is generated.
    if mid in ('', 'uninitialized') or boot_id == '':
        return ''
    data = mid if boot_id is None else f'{mid}:{boot_id}'
    return hmac.new(SYSTEM_ID_KEY.encode(), data.encode(), hashlib.sha256).hexdigest()


@lru_cache(maxsize=2)
def system_id() -> str:
    """
    The system id of the graphics protocol, which proves that a program is
    running on this computer. Empty if it is not available, in which case
    nothing must be accepted as proof.
    """
    try:
        mid = machine_id()
    except UnicodeDecodeError:
        return ''
    return system_id_for(mid, read_boot_id())
