#!/usr/bin/env python
# License: GPLv3 Copyright: 2026, Kovid Goyal <kovid at kovidgoyal.net>

# Asking the terminal to open URLs in response to user input (OSC 5525), see
# docs/open-url-protocol.rst

import binascii
import re
from base64 import b64decode
from functools import lru_cache
from typing import NamedTuple
from urllib.parse import urlparse

from .activation_token import is_valid_identifier

OSC_CODE = 5525
# The maximum length of the URL and of the text of the link, in bytes
MAX_URL_LENGTH = 8192
MAX_TEXT_LENGTH = 1024
# The key of the HMAC of the machine id, the same as for the drag and drop protocol
MACHINE_ID_KEY = 'tty-dnd-protocol-machine-id'
MAX_SERIAL = 2147483647


class InvalidRequest(ValueError):
    pass


class Request(NamedTuple):
    id: str
    is_query: bool = False
    serial: int = 0
    url: str = ''
    # The text of the link, as shown to the user by the program
    text: str = ''
    # The machine id of the program, empty if not sent
    machine_id: str = ''
    # The error to reply with, if the request is invalid
    error: str = ''


@lru_cache(maxsize=2)
def control_chars_pat() -> 're.Pattern[str]':
    return re.compile(r'[\x00-\x1f\x7f-\x9f]')


def decode_base64(val: str, max_length: int, what: str) -> str:
    # Padding is optional, as for other kitty protocols, but nothing else is
    # ignored, so that all parsers of the request agree on what it is
    try:
        raw = b64decode((val + '=' * (-len(val) % 4)).encode('ascii'), validate=True)
    except (binascii.Error, UnicodeEncodeError, ValueError):
        raise InvalidRequest(f'{what} is not valid base64')
    if len(raw) > max_length:
        raise InvalidRequest(f'{what} is too long')
    try:
        ans = raw.decode('utf-8')
    except UnicodeDecodeError:
        raise InvalidRequest(f'{what} is not valid UTF-8')
    if control_chars_pat().search(ans) is not None:
        raise InvalidRequest(f'{what} has control characters')
    return ans


def parse_request(raw: str) -> Request:
    # The metadata is a list of key=value pairs separated by colons, followed
    # by an optional semi-colon and payload, the base64 encoded URL. Unknown
    # keys are ignored for forward compatibility. Requests whose metadata cannot
    # be parsed or whose identifier is invalid are ignored, as there is no
    # identifier to reply with. Other invalid requests are replied to with
    # EINVAL, see Request.error.
    metadata, _, payload = raw.partition(';')
    ident = ''
    is_query = False
    fields: dict[str, str] = {}
    for item in metadata.split(':'):
        key, sep, val = item.partition('=')
        if not sep:
            raise InvalidRequest(f'invalid metadata: {item!r}')
        if key == 'i':
            ident = val
        elif key == 'p':
            if val != '?':
                raise InvalidRequest(f'unknown value for p: {val!r}')
            is_query = True
        else:
            fields[key] = val
    if not is_valid_identifier(ident):
        raise InvalidRequest(f'missing or invalid identifier: {ident!r}')
    if is_query:
        return Request(ident, is_query=True)
    try:
        s = fields.get('s', '')
        # the length is checked first, as Python refuses to convert very long numbers
        if not (s.isascii() and s.isdigit()) or len(s) > 10 or not 0 < int(s) <= MAX_SERIAL:
            raise InvalidRequest(f'missing or invalid serial: {s!r}')
        url = decode_base64(payload, MAX_URL_LENGTH, 'URL')
        try:
            purl = urlparse(url)
        except ValueError:
            raise InvalidRequest('URL cannot be parsed')
        if not purl.scheme:
            raise InvalidRequest('URL has no scheme')
        text = decode_base64(fields['t'], MAX_TEXT_LENGTH, 'text') if 't' in fields else ''
        mid = decode_base64(fields['m'], MAX_TEXT_LENGTH, 'machine id') if 'm' in fields else ''
    except InvalidRequest:
        return Request(ident, error='EINVAL')
    return Request(ident, serial=int(s), url=url, text=text, machine_id=mid)


def is_remote_machine(client_machine_id: str) -> bool:
    # A version of the machine id that is not understood means a different
    # machine, as for the drag and drop protocol
    from .machine_id import machine_id

    version, sep, mid = client_machine_id.partition(':')
    return not sep or version != '1' or mid != machine_id(MACHINE_ID_KEY)


def is_remote_url(req: Request, local_hostname: str) -> bool:
    # Whether a file URL is on a different machine than kitty. Without a machine
    # id, only a URL with the hostname of this machine is local, as a program
    # on another machine could otherwise get a local file opened by leaving
    # out the hostname or using localhost. A URL with the hostname of another
    # machine is remote, even if the machine id is the same, as machines cloned
    # from the same image can share it.
    host = urlparse(req.url).netloc.partition(':')[0]
    if not req.machine_id:
        return host != local_hostname
    return is_remote_machine(req.machine_id) or host not in ('', 'localhost', local_hostname)


def query_reply(req: Request) -> str:
    return f'{OSC_CODE};i={req.id}:p=?;ok'


def ok_reply(req: Request) -> str:
    return f'{OSC_CODE};i={req.id};ok'


def error_reply(req: Request, code: str) -> str:
    return f'{OSC_CODE};i={req.id}:e={code}'
