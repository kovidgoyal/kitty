#!/usr/bin/env python
# License: GPLv3 Copyright: 2026, Kovid Goyal <kovid at kovidgoyal.net>

# The parts of domains.conf that kitty needs immediately: the aliases of domains
# and which of them can use remote control. The rest of the settings in it are
# read by the kitten, see kittens/ssh/domain_config.go which must match this.

import os
import re
from collections.abc import Iterable, Mapping
from types import MappingProxyType
from typing import Any, NamedTuple

from . import constants
from .conf.utils import BadLine, currently_parsing, parse_config_base
from .options.utils import parse_domain_address
from .utils import log_error


class DomainBlock(NamedTuple):
    patterns: tuple[str, ...]
    allow_remote_control: bool = False


def pattern_matches(pattern: str, x: str) -> bool:
    # Unlike with fnmatch, [ is not special, as it is used for IPv6 addresses
    return re.fullmatch(re.escape(pattern).replace(r'\*', '.*').replace(r'\?', '.'), x) is not None


class DomainsConf(NamedTuple):
    # The addresses of domains, by alias
    aliases: Mapping[str, str] = MappingProxyType({})
    # The first is for the settings before the first domain line
    blocks: tuple[DomainBlock, ...] = ()

    def names_of(self, address: str) -> tuple[str, ...]:
        return tuple(name for name, q in self.aliases.items() if q == address)

    def block_for(self, address: str) -> DomainBlock:
        """The last block that matches, on its own, as for the other settings"""
        candidates = (address, address.partition(' ')[0], *self.names_of(address))
        for b in reversed(self.blocks):
            if any(pattern_matches(p, x) for p in b.patterns for x in candidates):
                return b
        return self.blocks[0] if self.blocks else DomainBlock(())


def parse_alias(val: str) -> tuple[str, str]:
    """Must match parse_alias() in tools/cmd/domain/list.go"""
    name, _, address = val.strip().partition(' ')
    address = address.strip()
    if not address:
        raise ValueError(f'The domain {name} has no address')
    if ':' in name or name in ('.', '!'):
        raise ValueError(f'{name} cannot be used as the name of a domain')
    return name, parse_domain_address(address)


def parse_yes_no(val: str) -> bool:
    match val.lower():
        case 'y' | 'yes' | 'true':
            return True
        case 'n' | 'no' | 'false':
            return False
    raise ValueError(f'Must be yes or no, not: {val}')


class Parser:
    def __init__(self) -> None:
        self.aliases: dict[str, str] = {}
        self.blocks = [DomainBlock(('*',))]

    def __call__(self, key: str, val: str, ans: dict[str, Any]) -> bool:
        match key:
            case 'alias':
                name, address = parse_alias(val)
                self.aliases[name] = address
            case 'domain':
                self.blocks.append(DomainBlock(tuple(val.split())))
            case 'allow_remote_control':
                self.blocks[-1] = self.blocks[-1]._replace(allow_remote_control=parse_yes_no(val))
        return True  # the kitten reports unknown settings

    @property
    def result(self) -> DomainsConf:
        return DomainsConf(MappingProxyType(self.aliases), tuple(self.blocks))


def parse_domains_conf(lines: Iterable[str], accumulate_bad_lines: list[BadLine] | None = None) -> DomainsConf:
    p = Parser()
    parse_config_base(lines, p, {}, accumulate_bad_lines)
    return p.result


def load_domains_conf(accumulate_bad_lines: list[BadLine] | None = None) -> DomainsConf:
    p = Parser()
    bad_lines: list[BadLine] = []
    # must match LoadConfig() in tools/config
    for d in (f'/etc/xdg/{constants.appname}', constants.config_dir):
        path = os.path.join(d, 'domains.conf')
        try:
            with open(path, encoding='utf-8', errors='replace') as f, currently_parsing.set_file(path):
                parse_config_base(f, p, {}, bad_lines)
        except FileNotFoundError:
            pass
        except OSError as err:
            log_error(f'Failed to read {path} with error: {err}')
    if accumulate_bad_lines is None:
        for x in bad_lines:
            log_error(f'Ignoring bad line {x.number} in {x.file}: {x.line} with error: {x.exception}')
    else:
        accumulate_bad_lines.extend(bad_lines)
    return p.result
