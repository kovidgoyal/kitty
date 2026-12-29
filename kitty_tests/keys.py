#!/usr/bin/env python
# License: GPL v3 Copyright: 2016, Kovid Goyal <kovid at kovidgoyal.net>

import re
from functools import partial
from types import SimpleNamespace

import kitty.fast_data_types as defines
from kitty.key_encoding import EventType, KeyEvent, decode_key_event, encode_key_event
from kitty.keys import Mappings
from kitty.options.utils import KeyFallbackType

from .base import BaseTest, parse_bytes


class TestKeys(BaseTest):
    def test_encode_key_event(self):
        enc = defines.encode_key_for_tty
        ae = self.assertEqual
        shift, alt, ctrl, super, hyper, meta = (
            defines.GLFW_MOD_SHIFT,
            defines.GLFW_MOD_ALT,
            defines.GLFW_MOD_CONTROL,
            defines.GLFW_MOD_SUPER,
            defines.GLFW_MOD_HYPER,
            defines.GLFW_MOD_META,
        )
        num_lock, caps_lock = defines.GLFW_MOD_NUM_LOCK, defines.GLFW_MOD_CAPS_LOCK
        press, repeat, release = defines.GLFW_PRESS, defines.GLFW_REPEAT, defines.GLFW_RELEASE

        def csi(mods=0, num=1, action=1, shifted_key=0, alternate_key=0, text=None, trailer='u'):
            ans = '\033['
            if isinstance(num, str):
                num = ord(num)
            if num != 1 or mods or shifted_key or alternate_key or text:
                ans += f'{num}'
            if shifted_key or alternate_key:
                if isinstance(shifted_key, str):
                    shifted_key = ord(shifted_key)
                ans += ':' + (f'{shifted_key}' if shifted_key else '')
                if alternate_key:
                    if isinstance(alternate_key, str):
                        alternate_key = ord(alternate_key)
                    ans += f':{alternate_key}'
            if mods or action > 1 or text:
                m = 0
                if mods & shift:
                    m |= 1
                if mods & alt:
                    m |= 2
                if mods & ctrl:
                    m |= 4
                if mods & super:
                    m |= 8
                if mods & hyper:
                    m |= 16
                if mods & meta:
                    m |= 32
                if mods & caps_lock:
                    m |= 64
                if mods & num_lock:
                    m |= 128
                if action > 1 or m:
                    ans += f';{m + 1}'
                    if action > 1:
                        ans += f':{action}'
                elif text:
                    ans += ';'
            if text:
                ans += ';' + ':'.join(map(str, map(ord, text)))
            return ans + trailer

        def mods_test(key, plain=None, shift=None, ctrl=None, alt=None, calt=None, cshift=None, ashift=None, csi_num=None, trailer='u'):
            c = partial(csi, num=csi_num or key, trailer=trailer)
            e = partial(enc, key=key)

            def a(a, b):
                ae(a, b, f'{a.encode("ascii")} != {b.encode("ascii")}')

            def w(a, b):
                return c(b) if a is None else a

            a(e(), plain or c())
            a(e(mods=defines.GLFW_MOD_SHIFT), w(shift, defines.GLFW_MOD_SHIFT))
            a(e(mods=defines.GLFW_MOD_CONTROL), w(ctrl, defines.GLFW_MOD_CONTROL))
            a(e(mods=defines.GLFW_MOD_ALT | defines.GLFW_MOD_CONTROL), w(calt, defines.GLFW_MOD_ALT | defines.GLFW_MOD_CONTROL))
            a(e(mods=defines.GLFW_MOD_SHIFT | defines.GLFW_MOD_CONTROL), w(cshift, defines.GLFW_MOD_CONTROL | defines.GLFW_MOD_SHIFT))
            a(e(mods=defines.GLFW_MOD_SHIFT | defines.GLFW_MOD_ALT), w(ashift, defines.GLFW_MOD_ALT | defines.GLFW_MOD_SHIFT))

        def mkp(name, *a, **kw):
            for x in (f'GLFW_FKEY_{name}', f'GLFW_FKEY_KP_{name}'):
                k = getattr(defines, x)
                mods_test(k, *a, **kw)

        mkp('ENTER', '\x0d', alt='\033\x0d', ctrl='\x0d', shift='\x0d', ashift='\033\x0d', calt='\033\x0d', cshift='\x0d')
        mods_test(defines.GLFW_FKEY_ESCAPE, '\x1b', alt='\033\033', ctrl='\x1b', shift='\x1b', calt='\x1b\x1b', cshift='\x1b', ashift='\x1b\x1b')
        mods_test(defines.GLFW_FKEY_BACKSPACE, '\x7f', alt='\033\x7f', ctrl='\x08', shift='\x7f', ashift='\033\x7f', cshift='\x08', calt='\x1b\x08')
        mods_test(defines.GLFW_FKEY_TAB, '\t', alt='\033\t', shift='\x1b[Z', ctrl='\t', ashift='\x1b\x1b[Z', cshift='\x1b[Z', calt='\x1b\t')
        mkp('INSERT', csi_num=2, trailer='~')
        mkp('DELETE', csi_num=3, trailer='~')
        mkp('PAGE_UP', csi_num=5, trailer='~')
        mkp('PAGE_DOWN', csi_num=6, trailer='~')
        mkp('HOME', csi_num=1, trailer='H')
        mkp('END', csi_num=1, trailer='F')
        mods_test(defines.GLFW_FKEY_F1, '\x1bOP', csi_num=1, trailer='P')
        mods_test(defines.GLFW_FKEY_F2, '\x1bOQ', csi_num=1, trailer='Q')
        mods_test(defines.GLFW_FKEY_F3, '\x1bOR', csi_num=13, trailer='~')
        mods_test(defines.GLFW_FKEY_F4, '\x1bOS', csi_num=1, trailer='S')
        mods_test(defines.GLFW_FKEY_F5, csi_num=15, trailer='~')
        mods_test(defines.GLFW_FKEY_F6, csi_num=17, trailer='~')
        mods_test(defines.GLFW_FKEY_F7, csi_num=18, trailer='~')
        mods_test(defines.GLFW_FKEY_F8, csi_num=19, trailer='~')
        mods_test(defines.GLFW_FKEY_F9, csi_num=20, trailer='~')
        mods_test(defines.GLFW_FKEY_F10, csi_num=21, trailer='~')
        mods_test(defines.GLFW_FKEY_F11, csi_num=23, trailer='~')
        mods_test(defines.GLFW_FKEY_F12, csi_num=24, trailer='~')
        mkp('UP', csi_num=1, trailer='A')
        mkp('DOWN', csi_num=1, trailer='B')
        mkp('RIGHT', csi_num=1, trailer='C')
        mkp('LEFT', csi_num=1, trailer='D')

        # legacy key tests {{{
        # start legacy letter tests (auto generated by gen-key-constants.py do not edit)
        ae(enc(ord('`'), shifted_key=ord('~')), '`')
        ae(enc(ord('`'), shifted_key=ord('~'), mods=shift), '~')
        ae(enc(ord('`'), shifted_key=ord('~'), mods=alt), '\x1b' + '`')
        ae(enc(ord('`'), shifted_key=ord('~'), mods=shift | alt), '\x1b' + '~')
        ae(enc(ord('`'), shifted_key=ord('~'), mods=ctrl), '`')
        ae(enc(ord('`'), shifted_key=ord('~'), mods=ctrl | alt), '\x1b' + '`')
        ae(enc(ord('1'), shifted_key=ord('!')), '1')
        ae(enc(ord('1'), shifted_key=ord('!'), mods=shift), '!')
        ae(enc(ord('1'), shifted_key=ord('!'), mods=alt), '\x1b' + '1')
        ae(enc(ord('1'), shifted_key=ord('!'), mods=shift | alt), '\x1b' + '!')
        ae(enc(ord('1'), shifted_key=ord('!'), mods=ctrl), '1')
        ae(enc(ord('1'), shifted_key=ord('!'), mods=ctrl | alt), '\x1b' + '1')
        ae(enc(ord('2'), shifted_key=ord('@')), '2')
        ae(enc(ord('2'), shifted_key=ord('@'), mods=shift), '@')
        ae(enc(ord('2'), shifted_key=ord('@'), mods=alt), '\x1b' + '2')
        ae(enc(ord('2'), shifted_key=ord('@'), mods=shift | alt), '\x1b' + '@')
        ae(enc(ord('2'), shifted_key=ord('@'), mods=ctrl), '\x00')
        ae(enc(ord('2'), shifted_key=ord('@'), mods=ctrl | alt), '\x1b' + '\x00')
        ae(enc(ord('3'), shifted_key=ord('#')), '3')
        ae(enc(ord('3'), shifted_key=ord('#'), mods=shift), '#')
        ae(enc(ord('3'), shifted_key=ord('#'), mods=alt), '\x1b' + '3')
        ae(enc(ord('3'), shifted_key=ord('#'), mods=shift | alt), '\x1b' + '#')
        ae(enc(ord('3'), shifted_key=ord('#'), mods=ctrl), '\x1b')
        ae(enc(ord('3'), shifted_key=ord('#'), mods=ctrl | alt), '\x1b' + '\x1b')
        ae(enc(ord('4'), shifted_key=ord('$')), '4')
        ae(enc(ord('4'), shifted_key=ord('$'), mods=shift), '$')
        ae(enc(ord('4'), shifted_key=ord('$'), mods=alt), '\x1b' + '4')
        ae(enc(ord('4'), shifted_key=ord('$'), mods=shift | alt), '\x1b' + '$')
        ae(enc(ord('4'), shifted_key=ord('$'), mods=ctrl), '\x1c')
        ae(enc(ord('4'), shifted_key=ord('$'), mods=ctrl | alt), '\x1b' + '\x1c')
        ae(enc(ord('5'), shifted_key=ord('%')), '5')
        ae(enc(ord('5'), shifted_key=ord('%'), mods=shift), '%')
        ae(enc(ord('5'), shifted_key=ord('%'), mods=alt), '\x1b' + '5')
        ae(enc(ord('5'), shifted_key=ord('%'), mods=shift | alt), '\x1b' + '%')
        ae(enc(ord('5'), shifted_key=ord('%'), mods=ctrl), '\x1d')
        ae(enc(ord('5'), shifted_key=ord('%'), mods=ctrl | alt), '\x1b' + '\x1d')
        ae(enc(ord('6'), shifted_key=ord('^')), '6')
        ae(enc(ord('6'), shifted_key=ord('^'), mods=shift), '^')
        ae(enc(ord('6'), shifted_key=ord('^'), mods=alt), '\x1b' + '6')
        ae(enc(ord('6'), shifted_key=ord('^'), mods=shift | alt), '\x1b' + '^')
        ae(enc(ord('6'), shifted_key=ord('^'), mods=ctrl), '\x1e')
        ae(enc(ord('6'), shifted_key=ord('^'), mods=ctrl | alt), '\x1b' + '\x1e')
        ae(enc(ord('7'), shifted_key=ord('&')), '7')
        ae(enc(ord('7'), shifted_key=ord('&'), mods=shift), '&')
        ae(enc(ord('7'), shifted_key=ord('&'), mods=alt), '\x1b' + '7')
        ae(enc(ord('7'), shifted_key=ord('&'), mods=shift | alt), '\x1b' + '&')
        ae(enc(ord('7'), shifted_key=ord('&'), mods=ctrl), '\x1f')
        ae(enc(ord('7'), shifted_key=ord('&'), mods=ctrl | alt), '\x1b' + '\x1f')
        ae(enc(ord('8'), shifted_key=ord('*')), '8')
        ae(enc(ord('8'), shifted_key=ord('*'), mods=shift), '*')
        ae(enc(ord('8'), shifted_key=ord('*'), mods=alt), '\x1b' + '8')
        ae(enc(ord('8'), shifted_key=ord('*'), mods=shift | alt), '\x1b' + '*')
        ae(enc(ord('8'), shifted_key=ord('*'), mods=ctrl), '\x7f')
        ae(enc(ord('8'), shifted_key=ord('*'), mods=ctrl | alt), '\x1b' + '\x7f')
        ae(enc(ord('9'), shifted_key=ord('(')), '9')
        ae(enc(ord('9'), shifted_key=ord('('), mods=shift), '(')
        ae(enc(ord('9'), shifted_key=ord('('), mods=alt), '\x1b' + '9')
        ae(enc(ord('9'), shifted_key=ord('('), mods=shift | alt), '\x1b' + '(')
        ae(enc(ord('9'), shifted_key=ord('('), mods=ctrl), '9')
        ae(enc(ord('9'), shifted_key=ord('('), mods=ctrl | alt), '\x1b' + '9')
        ae(enc(ord('0'), shifted_key=ord(')')), '0')
        ae(enc(ord('0'), shifted_key=ord(')'), mods=shift), ')')
        ae(enc(ord('0'), shifted_key=ord(')'), mods=alt), '\x1b' + '0')
        ae(enc(ord('0'), shifted_key=ord(')'), mods=shift | alt), '\x1b' + ')')
        ae(enc(ord('0'), shifted_key=ord(')'), mods=ctrl), '0')
        ae(enc(ord('0'), shifted_key=ord(')'), mods=ctrl | alt), '\x1b' + '0')
        ae(enc(ord('-'), shifted_key=ord('_')), '-')
        ae(enc(ord('-'), shifted_key=ord('_'), mods=shift), '_')
        ae(enc(ord('-'), shifted_key=ord('_'), mods=alt), '\x1b' + '-')
        ae(enc(ord('-'), shifted_key=ord('_'), mods=shift | alt), '\x1b' + '_')
        ae(enc(ord('-'), shifted_key=ord('_'), mods=ctrl), '-')
        ae(enc(ord('-'), shifted_key=ord('_'), mods=ctrl | alt), '\x1b' + '-')
        ae(enc(ord('='), shifted_key=ord('+')), '=')
        ae(enc(ord('='), shifted_key=ord('+'), mods=shift), '+')
        ae(enc(ord('='), shifted_key=ord('+'), mods=alt), '\x1b' + '=')
        ae(enc(ord('='), shifted_key=ord('+'), mods=shift | alt), '\x1b' + '+')
        ae(enc(ord('='), shifted_key=ord('+'), mods=ctrl), '=')
        ae(enc(ord('='), shifted_key=ord('+'), mods=ctrl | alt), '\x1b' + '=')
        ae(enc(ord('['), shifted_key=ord('{')), '[')
        ae(enc(ord('['), shifted_key=ord('{'), mods=shift), '{')
        ae(enc(ord('['), shifted_key=ord('{'), mods=alt), '\x1b' + '[')
        ae(enc(ord('['), shifted_key=ord('{'), mods=shift | alt), '\x1b' + '{')
        ae(enc(ord('['), shifted_key=ord('{'), mods=ctrl), '\x1b')
        ae(enc(ord('['), shifted_key=ord('{'), mods=ctrl | alt), '\x1b' + '\x1b')
        ae(enc(ord(']'), shifted_key=ord('}')), ']')
        ae(enc(ord(']'), shifted_key=ord('}'), mods=shift), '}')
        ae(enc(ord(']'), shifted_key=ord('}'), mods=alt), '\x1b' + ']')
        ae(enc(ord(']'), shifted_key=ord('}'), mods=shift | alt), '\x1b' + '}')
        ae(enc(ord(']'), shifted_key=ord('}'), mods=ctrl), '\x1d')
        ae(enc(ord(']'), shifted_key=ord('}'), mods=ctrl | alt), '\x1b' + '\x1d')
        ae(enc(ord('\\'), shifted_key=ord('|')), '\\')
        ae(enc(ord('\\'), shifted_key=ord('|'), mods=shift), '|')
        ae(enc(ord('\\'), shifted_key=ord('|'), mods=alt), '\x1b' + '\\')
        ae(enc(ord('\\'), shifted_key=ord('|'), mods=shift | alt), '\x1b' + '|')
        ae(enc(ord('\\'), shifted_key=ord('|'), mods=ctrl), '\x1c')
        ae(enc(ord('\\'), shifted_key=ord('|'), mods=ctrl | alt), '\x1b' + '\x1c')
        ae(enc(ord(';'), shifted_key=ord(':')), ';')
        ae(enc(ord(';'), shifted_key=ord(':'), mods=shift), ':')
        ae(enc(ord(';'), shifted_key=ord(':'), mods=alt), '\x1b' + ';')
        ae(enc(ord(';'), shifted_key=ord(':'), mods=shift | alt), '\x1b' + ':')
        ae(enc(ord(';'), shifted_key=ord(':'), mods=ctrl), ';')
        ae(enc(ord(';'), shifted_key=ord(':'), mods=ctrl | alt), '\x1b' + ';')
        ae(enc(ord("'"), shifted_key=ord('"')), "'")
        ae(enc(ord("'"), shifted_key=ord('"'), mods=shift), '"')
        ae(enc(ord("'"), shifted_key=ord('"'), mods=alt), '\x1b' + "'")
        ae(enc(ord("'"), shifted_key=ord('"'), mods=shift | alt), '\x1b' + '"')
        ae(enc(ord("'"), shifted_key=ord('"'), mods=ctrl), "'")
        ae(enc(ord("'"), shifted_key=ord('"'), mods=ctrl | alt), '\x1b' + "'")
        ae(enc(ord(','), shifted_key=ord('<')), ',')
        ae(enc(ord(','), shifted_key=ord('<'), mods=shift), '<')
        ae(enc(ord(','), shifted_key=ord('<'), mods=alt), '\x1b' + ',')
        ae(enc(ord(','), shifted_key=ord('<'), mods=shift | alt), '\x1b' + '<')
        ae(enc(ord(','), shifted_key=ord('<'), mods=ctrl), ',')
        ae(enc(ord(','), shifted_key=ord('<'), mods=ctrl | alt), '\x1b' + ',')
        ae(enc(ord('.'), shifted_key=ord('>')), '.')
        ae(enc(ord('.'), shifted_key=ord('>'), mods=shift), '>')
        ae(enc(ord('.'), shifted_key=ord('>'), mods=alt), '\x1b' + '.')
        ae(enc(ord('.'), shifted_key=ord('>'), mods=shift | alt), '\x1b' + '>')
        ae(enc(ord('.'), shifted_key=ord('>'), mods=ctrl), '.')
        ae(enc(ord('.'), shifted_key=ord('>'), mods=ctrl | alt), '\x1b' + '.')
        ae(enc(ord('/'), shifted_key=ord('?')), '/')
        ae(enc(ord('/'), shifted_key=ord('?'), mods=shift), '?')
        ae(enc(ord('/'), shifted_key=ord('?'), mods=alt), '\x1b' + '/')
        ae(enc(ord('/'), shifted_key=ord('?'), mods=shift | alt), '\x1b' + '?')
        ae(enc(ord('/'), shifted_key=ord('?'), mods=ctrl), '\x1f')
        ae(enc(ord('/'), shifted_key=ord('?'), mods=ctrl | alt), '\x1b' + '\x1f')
        ae(enc(ord('a'), shifted_key=ord('A')), 'a')
        ae(enc(ord('a'), shifted_key=ord('A'), mods=shift), 'A')
        ae(enc(ord('a'), shifted_key=ord('A'), mods=alt), '\x1b' + 'a')
        ae(enc(ord('a'), shifted_key=ord('A'), mods=shift | alt), '\x1b' + 'A')
        ae(enc(ord('a'), shifted_key=ord('A'), mods=ctrl), '\x01')
        ae(enc(ord('a'), shifted_key=ord('A'), mods=ctrl | alt), '\x1b' + '\x01')
        ae(enc(ord('b'), shifted_key=ord('B')), 'b')
        ae(enc(ord('b'), shifted_key=ord('B'), mods=shift), 'B')
        ae(enc(ord('b'), shifted_key=ord('B'), mods=alt), '\x1b' + 'b')
        ae(enc(ord('b'), shifted_key=ord('B'), mods=shift | alt), '\x1b' + 'B')
        ae(enc(ord('b'), shifted_key=ord('B'), mods=ctrl), '\x02')
        ae(enc(ord('b'), shifted_key=ord('B'), mods=ctrl | alt), '\x1b' + '\x02')
        ae(enc(ord('c'), shifted_key=ord('C')), 'c')
        ae(enc(ord('c'), shifted_key=ord('C'), mods=shift), 'C')
        ae(enc(ord('c'), shifted_key=ord('C'), mods=alt), '\x1b' + 'c')
        ae(enc(ord('c'), shifted_key=ord('C'), mods=shift | alt), '\x1b' + 'C')
        ae(enc(ord('c'), shifted_key=ord('C'), mods=ctrl), '\x03')
        ae(enc(ord('c'), shifted_key=ord('C'), mods=ctrl | alt), '\x1b' + '\x03')
        ae(enc(ord('d'), shifted_key=ord('D')), 'd')
        ae(enc(ord('d'), shifted_key=ord('D'), mods=shift), 'D')
        ae(enc(ord('d'), shifted_key=ord('D'), mods=alt), '\x1b' + 'd')
        ae(enc(ord('d'), shifted_key=ord('D'), mods=shift | alt), '\x1b' + 'D')
        ae(enc(ord('d'), shifted_key=ord('D'), mods=ctrl), '\x04')
        ae(enc(ord('d'), shifted_key=ord('D'), mods=ctrl | alt), '\x1b' + '\x04')
        ae(enc(ord('e'), shifted_key=ord('E')), 'e')
        ae(enc(ord('e'), shifted_key=ord('E'), mods=shift), 'E')
        ae(enc(ord('e'), shifted_key=ord('E'), mods=alt), '\x1b' + 'e')
        ae(enc(ord('e'), shifted_key=ord('E'), mods=shift | alt), '\x1b' + 'E')
        ae(enc(ord('e'), shifted_key=ord('E'), mods=ctrl), '\x05')
        ae(enc(ord('e'), shifted_key=ord('E'), mods=ctrl | alt), '\x1b' + '\x05')
        ae(enc(ord('f'), shifted_key=ord('F')), 'f')
        ae(enc(ord('f'), shifted_key=ord('F'), mods=shift), 'F')
        ae(enc(ord('f'), shifted_key=ord('F'), mods=alt), '\x1b' + 'f')
        ae(enc(ord('f'), shifted_key=ord('F'), mods=shift | alt), '\x1b' + 'F')
        ae(enc(ord('f'), shifted_key=ord('F'), mods=ctrl), '\x06')
        ae(enc(ord('f'), shifted_key=ord('F'), mods=ctrl | alt), '\x1b' + '\x06')
        ae(enc(ord('g'), shifted_key=ord('G')), 'g')
        ae(enc(ord('g'), shifted_key=ord('G'), mods=shift), 'G')
        ae(enc(ord('g'), shifted_key=ord('G'), mods=alt), '\x1b' + 'g')
        ae(enc(ord('g'), shifted_key=ord('G'), mods=shift | alt), '\x1b' + 'G')
        ae(enc(ord('g'), shifted_key=ord('G'), mods=ctrl), '\x07')
        ae(enc(ord('g'), shifted_key=ord('G'), mods=ctrl | alt), '\x1b' + '\x07')
        ae(enc(ord('h'), shifted_key=ord('H')), 'h')
        ae(enc(ord('h'), shifted_key=ord('H'), mods=shift), 'H')
        ae(enc(ord('h'), shifted_key=ord('H'), mods=alt), '\x1b' + 'h')
        ae(enc(ord('h'), shifted_key=ord('H'), mods=shift | alt), '\x1b' + 'H')
        ae(enc(ord('h'), shifted_key=ord('H'), mods=ctrl), '\x08')
        ae(enc(ord('h'), shifted_key=ord('H'), mods=ctrl | alt), '\x1b' + '\x08')
        ae(enc(ord('i'), shifted_key=ord('I')), 'i')
        ae(enc(ord('i'), shifted_key=ord('I'), mods=shift), 'I')
        ae(enc(ord('i'), shifted_key=ord('I'), mods=alt), '\x1b' + 'i')
        ae(enc(ord('i'), shifted_key=ord('I'), mods=shift | alt), '\x1b' + 'I')
        ae(enc(ord('i'), shifted_key=ord('I'), mods=ctrl), '\t')
        ae(enc(ord('i'), shifted_key=ord('I'), mods=ctrl | alt), '\x1b' + '\t')
        ae(enc(ord('j'), shifted_key=ord('J')), 'j')
        ae(enc(ord('j'), shifted_key=ord('J'), mods=shift), 'J')
        ae(enc(ord('j'), shifted_key=ord('J'), mods=alt), '\x1b' + 'j')
        ae(enc(ord('j'), shifted_key=ord('J'), mods=shift | alt), '\x1b' + 'J')
        ae(enc(ord('j'), shifted_key=ord('J'), mods=ctrl), '\n')
        ae(enc(ord('j'), shifted_key=ord('J'), mods=ctrl | alt), '\x1b' + '\n')
        ae(enc(ord('k'), shifted_key=ord('K')), 'k')
        ae(enc(ord('k'), shifted_key=ord('K'), mods=shift), 'K')
        ae(enc(ord('k'), shifted_key=ord('K'), mods=alt), '\x1b' + 'k')
        ae(enc(ord('k'), shifted_key=ord('K'), mods=shift | alt), '\x1b' + 'K')
        ae(enc(ord('k'), shifted_key=ord('K'), mods=ctrl), '\x0b')
        ae(enc(ord('k'), shifted_key=ord('K'), mods=ctrl | alt), '\x1b' + '\x0b')
        ae(enc(ord('l'), shifted_key=ord('L')), 'l')
        ae(enc(ord('l'), shifted_key=ord('L'), mods=shift), 'L')
        ae(enc(ord('l'), shifted_key=ord('L'), mods=alt), '\x1b' + 'l')
        ae(enc(ord('l'), shifted_key=ord('L'), mods=shift | alt), '\x1b' + 'L')
        ae(enc(ord('l'), shifted_key=ord('L'), mods=ctrl), '\x0c')
        ae(enc(ord('l'), shifted_key=ord('L'), mods=ctrl | alt), '\x1b' + '\x0c')
        ae(enc(ord('m'), shifted_key=ord('M')), 'm')
        ae(enc(ord('m'), shifted_key=ord('M'), mods=shift), 'M')
        ae(enc(ord('m'), shifted_key=ord('M'), mods=alt), '\x1b' + 'm')
        ae(enc(ord('m'), shifted_key=ord('M'), mods=shift | alt), '\x1b' + 'M')
        ae(enc(ord('m'), shifted_key=ord('M'), mods=ctrl), '\r')
        ae(enc(ord('m'), shifted_key=ord('M'), mods=ctrl | alt), '\x1b' + '\r')
        ae(enc(ord('n'), shifted_key=ord('N')), 'n')
        ae(enc(ord('n'), shifted_key=ord('N'), mods=shift), 'N')
        ae(enc(ord('n'), shifted_key=ord('N'), mods=alt), '\x1b' + 'n')
        ae(enc(ord('n'), shifted_key=ord('N'), mods=shift | alt), '\x1b' + 'N')
        ae(enc(ord('n'), shifted_key=ord('N'), mods=ctrl), '\x0e')
        ae(enc(ord('n'), shifted_key=ord('N'), mods=ctrl | alt), '\x1b' + '\x0e')
        ae(enc(ord('o'), shifted_key=ord('O')), 'o')
        ae(enc(ord('o'), shifted_key=ord('O'), mods=shift), 'O')
        ae(enc(ord('o'), shifted_key=ord('O'), mods=alt), '\x1b' + 'o')
        ae(enc(ord('o'), shifted_key=ord('O'), mods=shift | alt), '\x1b' + 'O')
        ae(enc(ord('o'), shifted_key=ord('O'), mods=ctrl), '\x0f')
        ae(enc(ord('o'), shifted_key=ord('O'), mods=ctrl | alt), '\x1b' + '\x0f')
        ae(enc(ord('p'), shifted_key=ord('P')), 'p')
        ae(enc(ord('p'), shifted_key=ord('P'), mods=shift), 'P')
        ae(enc(ord('p'), shifted_key=ord('P'), mods=alt), '\x1b' + 'p')
        ae(enc(ord('p'), shifted_key=ord('P'), mods=shift | alt), '\x1b' + 'P')
        ae(enc(ord('p'), shifted_key=ord('P'), mods=ctrl), '\x10')
        ae(enc(ord('p'), shifted_key=ord('P'), mods=ctrl | alt), '\x1b' + '\x10')
        ae(enc(ord('q'), shifted_key=ord('Q')), 'q')
        ae(enc(ord('q'), shifted_key=ord('Q'), mods=shift), 'Q')
        ae(enc(ord('q'), shifted_key=ord('Q'), mods=alt), '\x1b' + 'q')
        ae(enc(ord('q'), shifted_key=ord('Q'), mods=shift | alt), '\x1b' + 'Q')
        ae(enc(ord('q'), shifted_key=ord('Q'), mods=ctrl), '\x11')
        ae(enc(ord('q'), shifted_key=ord('Q'), mods=ctrl | alt), '\x1b' + '\x11')
        ae(enc(ord('r'), shifted_key=ord('R')), 'r')
        ae(enc(ord('r'), shifted_key=ord('R'), mods=shift), 'R')
        ae(enc(ord('r'), shifted_key=ord('R'), mods=alt), '\x1b' + 'r')
        ae(enc(ord('r'), shifted_key=ord('R'), mods=shift | alt), '\x1b' + 'R')
        ae(enc(ord('r'), shifted_key=ord('R'), mods=ctrl), '\x12')
        ae(enc(ord('r'), shifted_key=ord('R'), mods=ctrl | alt), '\x1b' + '\x12')
        ae(enc(ord('s'), shifted_key=ord('S')), 's')
        ae(enc(ord('s'), shifted_key=ord('S'), mods=shift), 'S')
        ae(enc(ord('s'), shifted_key=ord('S'), mods=alt), '\x1b' + 's')
        ae(enc(ord('s'), shifted_key=ord('S'), mods=shift | alt), '\x1b' + 'S')
        ae(enc(ord('s'), shifted_key=ord('S'), mods=ctrl), '\x13')
        ae(enc(ord('s'), shifted_key=ord('S'), mods=ctrl | alt), '\x1b' + '\x13')
        ae(enc(ord('t'), shifted_key=ord('T')), 't')
        ae(enc(ord('t'), shifted_key=ord('T'), mods=shift), 'T')
        ae(enc(ord('t'), shifted_key=ord('T'), mods=alt), '\x1b' + 't')
        ae(enc(ord('t'), shifted_key=ord('T'), mods=shift | alt), '\x1b' + 'T')
        ae(enc(ord('t'), shifted_key=ord('T'), mods=ctrl), '\x14')
        ae(enc(ord('t'), shifted_key=ord('T'), mods=ctrl | alt), '\x1b' + '\x14')
        ae(enc(ord('u'), shifted_key=ord('U')), 'u')
        ae(enc(ord('u'), shifted_key=ord('U'), mods=shift), 'U')
        ae(enc(ord('u'), shifted_key=ord('U'), mods=alt), '\x1b' + 'u')
        ae(enc(ord('u'), shifted_key=ord('U'), mods=shift | alt), '\x1b' + 'U')
        ae(enc(ord('u'), shifted_key=ord('U'), mods=ctrl), '\x15')
        ae(enc(ord('u'), shifted_key=ord('U'), mods=ctrl | alt), '\x1b' + '\x15')
        ae(enc(ord('v'), shifted_key=ord('V')), 'v')
        ae(enc(ord('v'), shifted_key=ord('V'), mods=shift), 'V')
        ae(enc(ord('v'), shifted_key=ord('V'), mods=alt), '\x1b' + 'v')
        ae(enc(ord('v'), shifted_key=ord('V'), mods=shift | alt), '\x1b' + 'V')
        ae(enc(ord('v'), shifted_key=ord('V'), mods=ctrl), '\x16')
        ae(enc(ord('v'), shifted_key=ord('V'), mods=ctrl | alt), '\x1b' + '\x16')
        ae(enc(ord('w'), shifted_key=ord('W')), 'w')
        ae(enc(ord('w'), shifted_key=ord('W'), mods=shift), 'W')
        ae(enc(ord('w'), shifted_key=ord('W'), mods=alt), '\x1b' + 'w')
        ae(enc(ord('w'), shifted_key=ord('W'), mods=shift | alt), '\x1b' + 'W')
        ae(enc(ord('w'), shifted_key=ord('W'), mods=ctrl), '\x17')
        ae(enc(ord('w'), shifted_key=ord('W'), mods=ctrl | alt), '\x1b' + '\x17')
        ae(enc(ord('x'), shifted_key=ord('X')), 'x')
        ae(enc(ord('x'), shifted_key=ord('X'), mods=shift), 'X')
        ae(enc(ord('x'), shifted_key=ord('X'), mods=alt), '\x1b' + 'x')
        ae(enc(ord('x'), shifted_key=ord('X'), mods=shift | alt), '\x1b' + 'X')
        ae(enc(ord('x'), shifted_key=ord('X'), mods=ctrl), '\x18')
        ae(enc(ord('x'), shifted_key=ord('X'), mods=ctrl | alt), '\x1b' + '\x18')
        ae(enc(ord('y'), shifted_key=ord('Y')), 'y')
        ae(enc(ord('y'), shifted_key=ord('Y'), mods=shift), 'Y')
        ae(enc(ord('y'), shifted_key=ord('Y'), mods=alt), '\x1b' + 'y')
        ae(enc(ord('y'), shifted_key=ord('Y'), mods=shift | alt), '\x1b' + 'Y')
        ae(enc(ord('y'), shifted_key=ord('Y'), mods=ctrl), '\x19')
        ae(enc(ord('y'), shifted_key=ord('Y'), mods=ctrl | alt), '\x1b' + '\x19')
        ae(enc(ord('z'), shifted_key=ord('Z')), 'z')
        ae(enc(ord('z'), shifted_key=ord('Z'), mods=shift), 'Z')
        ae(enc(ord('z'), shifted_key=ord('Z'), mods=alt), '\x1b' + 'z')
        ae(enc(ord('z'), shifted_key=ord('Z'), mods=shift | alt), '\x1b' + 'Z')
        ae(enc(ord('z'), shifted_key=ord('Z'), mods=ctrl), '\x1a')
        ae(enc(ord('z'), shifted_key=ord('Z'), mods=ctrl | alt), '\x1b' + '\x1a')
        # end legacy letter tests
        # }}}

        ae(enc(key=ord(':'), shifted_key=ord('/'), mods=shift | alt), '\x1b/')
        for key in '~!@#$%^&*()_+{}|:"<>?':
            ae(enc(key=ord(key), mods=alt), '\x1b' + key)
        ae(enc(key=ord(' ')), ' ')
        ae(enc(key=ord(' '), mods=ctrl | num_lock | caps_lock), '\0')
        ae(enc(key=ord(' '), mods=ctrl), '\0')
        ae(enc(key=ord(' '), mods=alt), '\x1b ')
        ae(enc(key=ord(' '), mods=shift), ' ')
        ae(enc(key=ord(' '), mods=ctrl | alt), '\x1b\0')
        ae(enc(key=ord(' '), mods=ctrl | shift), '\0')
        ae(enc(key=ord(' '), mods=alt | shift), '\x1b ')
        ae(enc(key=ord('i'), mods=ctrl | shift), csi(ctrl | shift, ord('i')))
        ae(enc(key=defines.GLFW_FKEY_LEFT_SHIFT), '')
        ae(enc(key=defines.GLFW_FKEY_CAPS_LOCK), '')

        q = partial(enc, key=ord('a'))
        ae(q(), 'a')
        ae(q(text='a'), 'a')
        ae(q(action=repeat), 'a')
        ae(q(action=release), '')

        # in legacy mode keypad keys are encoded as their non-keypad equivalents,
        # whatever the modifiers, unless they are disambiguated
        kp_keys = {f'KP_{i}': str(i) for i in range(10)}
        kp_keys.update(KP_DECIMAL='.', KP_DIVIDE='/', KP_MULTIPLY='*', KP_SUBTRACT='-', KP_ADD='+', KP_EQUAL='=')
        for name, ch in kp_keys.items():
            k = getattr(defines, f'GLFW_FKEY_{name}')
            for mods in (0, shift, ctrl, alt, ctrl | alt, ctrl | shift, alt | shift, num_lock, ctrl | num_lock, alt | num_lock):
                ae(enc(k, mods=mods), enc(ord(ch), mods=mods), f'{name} {mods=}')
            for mods in (0, shift, ctrl, alt, ctrl | alt, num_lock, ctrl | num_lock):
                for flags in (0b1, 0b1000, 0b11000):
                    ae(enc(k, mods=mods, key_encoding_flags=flags), csi(mods, num=k), f'{name} {mods=} {flags=}')
        # keypad digits with modifiers behave exactly like the main row digits
        ae(enc(defines.GLFW_FKEY_KP_5, mods=alt), '\x1b5')
        ae(enc(defines.GLFW_FKEY_KP_3, mods=ctrl), '\x1b')
        ae(enc(defines.GLFW_FKEY_KP_8, mods=ctrl), '\x7f')

        # test disambiguate
        dq = partial(enc, key_encoding_flags=0b1)
        ae(dq(ord('a')), 'a')
        ae(dq(defines.GLFW_FKEY_ESCAPE), csi(num=27))
        ae(dq(defines.GLFW_FKEY_ENTER), '\r')
        ae(dq(defines.GLFW_FKEY_ENTER, mods=shift), csi(shift, 13))
        ae(dq(defines.GLFW_FKEY_TAB), '\t')
        ae(dq(defines.GLFW_FKEY_BACKSPACE), '\x7f')
        ae(dq(defines.GLFW_FKEY_TAB, mods=shift), csi(shift, 9))
        for mods in (ctrl, alt, ctrl | shift, alt | shift):
            ae(dq(ord('a'), mods=mods), csi(mods, ord('a')))
        ae(dq(ord(' '), mods=ctrl), csi(ctrl, ord(' ')))
        for k in (defines.GLFW_FKEY_KP_PAGE_UP, defines.GLFW_FKEY_KP_0):
            ae(dq(k), csi(num=k))
            ae(dq(k, mods=ctrl), csi(ctrl, num=k))
        ae(dq(defines.GLFW_FKEY_UP), '\x1b[A')
        ae(dq(defines.GLFW_FKEY_UP, mods=ctrl), csi(ctrl, 1, trailer='A'))

        # test event type reporting
        tq = partial(enc, key_encoding_flags=0b10)
        ae(tq(ord('a')), 'a')
        ae(tq(ord('a'), action=defines.GLFW_REPEAT), csi(num='a', action=2))
        ae(tq(ord('a'), action=defines.GLFW_RELEASE), csi(num='a', action=3))
        ae(tq(ord('a'), action=defines.GLFW_RELEASE, mods=shift), csi(shift, num='a', action=3))
        tq = partial(enc, key_encoding_flags=0b11)
        ae(tq(defines.GLFW_FKEY_BACKSPACE), '\x7f')
        ae(tq(defines.GLFW_FKEY_BACKSPACE, action=release), '')
        tq = partial(enc, key_encoding_flags=0b11, mods=num_lock | caps_lock)
        ae(tq(defines.GLFW_FKEY_ENTER), '\r')
        ae(tq(defines.GLFW_FKEY_ENTER, action=release), '')

        # test alternate key reporting
        aq = partial(enc, key_encoding_flags=0b100)
        ae(aq(ord('a')), 'a')
        ae(aq(ord('a'), shifted_key=ord('A')), 'a')
        ae(aq(ord('a'), mods=shift, shifted_key=ord('A')), csi(shift, 'a', shifted_key='A'))
        ae(aq(ord('a'), alternate_key=ord('A')), csi(num='a', alternate_key='A'))
        ae(aq(ord('a'), mods=shift, shifted_key=ord('A'), alternate_key=ord('b')), csi(shift, 'a', shifted_key='A', alternate_key='b'))

        # test report all keys
        kq = partial(enc, key_encoding_flags=0b1000)
        ae(kq(ord('a')), csi(num='a'))
        ae(kq(ord('a'), action=defines.GLFW_REPEAT), csi(num='a'))
        ae(kq(ord('a'), mods=ctrl), csi(ctrl, num='a'))
        ae(kq(defines.GLFW_FKEY_UP), '\x1b[A')
        ae(kq(defines.GLFW_FKEY_LEFT_SHIFT), csi(num=defines.GLFW_FKEY_LEFT_SHIFT))
        ae(kq(defines.GLFW_FKEY_ENTER), '\x1b[13u')
        ae(kq(defines.GLFW_FKEY_ENTER, mods=ctrl), '\x1b[13;5u')
        ae(kq(defines.GLFW_FKEY_TAB), '\x1b[9u')
        ae(kq(defines.GLFW_FKEY_BACKSPACE), '\x1b[127u')

        # test embed text
        eq = partial(enc, key_encoding_flags=0b11000)
        ae(eq(ord('a'), text='a'), csi(num='a', text='a'))
        ae(eq(ord('a'), mods=shift, text='A'), csi(shift, num='a', text='A'))
        ae(eq(ord('a'), mods=shift, text='AB'), csi(shift, num='a', text='AB'))

        # test reporting serials, as the fourth field, only for keys encoded
        # as escape codes
        def sq(key, flags=0b100001, **kw):
            return enc(key, key_encoding_flags=flags, serial=4711, **kw)

        ae(sq(ord('a'), text='a'), 'a')
        ae(sq(ord('a'), mods=ctrl), '\x1b[97;5;;4711u')
        ae(sq(ord('a'), mods=ctrl, action=release), '')
        ae(sq(ord('a'), flags=0b100011, mods=ctrl, action=release), '\x1b[97;5:3;;4711u')
        ae(sq(defines.GLFW_FKEY_ESCAPE), '\x1b[27;1;;4711u')
        ae(sq(defines.GLFW_FKEY_UP), '\x1b[1;1;;4711A')
        ae(sq(defines.GLFW_FKEY_PAGE_UP, mods=shift), '\x1b[5;2;;4711~')
        ae(sq(defines.GLFW_FKEY_F1), '\x1b[1;1;;4711P')
        # Enter, Tab and Backspace are still legacy unless all keys are reported
        ae(sq(defines.GLFW_FKEY_ENTER), '\r')
        ae(sq(ord('a'), flags=0b101001, text='a'), '\x1b[97;1;;4711u')
        ae(sq(ord('a'), flags=0b111001, text='a'), '\x1b[97;1;97;4711u')
        ae(sq(ord('a'), flags=0b111101, mods=shift, shifted_key=ord('A'), text='A'), '\x1b[97:65;2;65;4711u')
        ae(sq(defines.GLFW_FKEY_ENTER, flags=0b101001), '\x1b[13;1;;4711u')
        # legacy encodings are unaffected
        ae(sq(defines.GLFW_FKEY_UP, flags=0b100000), '\x1b[1;1;;4711A')
        ae(sq(defines.GLFW_FKEY_UP, flags=0b100000, cursor_key_mode=True), '\x1bOA')
        ae(sq(ord('a'), flags=0b100000, mods=ctrl), '\x01')

        # Reporting serials is a pure enhancement: for any other flags, the
        # keys encoded as escape codes are the same key events, with a serial,
        # and the other keys are unaffected, whatever the lock modifiers
        def is_csi(x):
            return x.startswith('\x1b[') and x[-1] in 'u~ABCDEFHPQS' and all(c in '0123456789;:' for c in x[2:-1])

        for key in (
            ord('a'),
            ord('1'),
            defines.GLFW_FKEY_UP,
            defines.GLFW_FKEY_F1,
            defines.GLFW_FKEY_F5,
            defines.GLFW_FKEY_HOME,
            defines.GLFW_FKEY_ENTER,
            defines.GLFW_FKEY_TAB,
            defines.GLFW_FKEY_ESCAPE,
            defines.GLFW_FKEY_KP_5,
            defines.GLFW_FKEY_LEFT_SHIFT,
        ):
            for mods in (0, shift, ctrl, alt, ctrl | shift, caps_lock, num_lock, ctrl | num_lock, shift | caps_lock):
                for action in (press, repeat, release):
                    for ckm in (False, True):
                        text = chr(key) if key < 128 and not mods & ~(shift | caps_lock | num_lock) else ''
                        for flags in range(32):
                            kw = dict(mods=mods, action=action, cursor_key_mode=ckm, text=text)
                            before, after = enc(key, key_encoding_flags=flags, **kw), sq(key, flags=flags | 32, **kw)
                            if before == after:
                                continue
                            msg = f'{key=} {mods=} {action=} {ckm=} {flags=}: {before!r} {after!r}'
                            self.assertTrue(is_csi(before) and is_csi(after), msg)
                            b, a = decode_key_event(before[2:-1], before[-1]), decode_key_event(after[2:-1], after[-1])
                            self.ae(a.serial, 4711, msg)
                            self.ae(b, a._replace(serial=0), msg)
        # Long text is cut short at a code point to make room for the serial
        long_text = '世' * 100
        x = sq(ord('a'), flags=0b111001, text=long_text)
        self.assertTrue(x.startswith('\x1b[97;1;19990:19990:'), repr(x))
        self.assertTrue(x.endswith(':19990;4711u'), repr(x))
        self.assertNotIn('\0', x)
        self.assertLessEqual(len(x), 256)
        x = enc(ord('a'), key_encoding_flags=0b11001, text=long_text)
        self.assertNotIn('\0', x)
        self.assertTrue(x.endswith(':19990u'), repr(x))
        # decoding
        # fields after the serial are ignored, for forward compatibility
        for ec in ('\x1b[97;5;;4711u', '\x1b[97;;97;4711u', '\x1b[1;1;;4711A', '\x1b[97;1;;4711;3:250000u'):
            q = decode_key_event(ec[2:-1], ec[-1])
            ae(q.serial, 4711)
        q = decode_key_event('97;1;;4711', 'u')
        ae((q.key, q.text, q.mods), ('a', '', 0))
        for bad in ('97;1;;0', '97;1;;1²', '97;1;;12:3', '97;1;;', '97;1;;3000000000', '97;1;;' + '1' * 5000):
            q = decode_key_event(bad, 'u')
            ae(q.serial, 0)

        # test roundtripping via KeyEvent
        for mods in range(64):
            for action in EventType:
                for key in ('ENTER', 'a', 'TAB', 'F3'):
                    for shifted_key in ('', 'X'):
                        for alternate_key in ('', 'Y'):
                            for text in ('', 'moose'):
                                ev = KeyEvent(
                                    type=action,
                                    mods=mods,
                                    key=key,
                                    text=text,
                                    shifted_key=shifted_key,
                                    alternate_key=alternate_key,
                                    shift=bool(mods & 1),
                                    alt=bool(mods & 2),
                                    ctrl=bool(mods & 4),
                                    super=bool(mods & 8),
                                    hyper=bool(mods & 16),
                                    meta=bool(mods & 32),
                                )
                                ec = encode_key_event(ev)
                                q = decode_key_event(ec[2:-1], ec[-1])
                                self.ae(ev, q)

    def test_key_event_serials(self):
        # The serials of key events reported to the program, which are shared
        # with the detailed mouse events
        s = self.create_screen(cols=10, lines=5)
        w = defines.create_mock_window(s)
        last_serial = 0

        def send(key, mods=0, action=defines.GLFW_PRESS, text=None):
            s.callbacks.wtcbuf = b''
            defines.send_mock_key_to_window(w, key, mods, action, text)
            return s.callbacks.wtcbuf.decode()

        def check_serial(output, pat=r'\x1b\[\d+(?:;[^;]*){2};(\d+)[u~A-Z]$'):
            nonlocal last_serial
            m = re.match(pat, output)
            self.assertIsNotNone(m, repr(output))
            assert m is not None
            serial = int(m.group(1))
            # Serials are from 1 to 2147483647 and increase by random amounts
            # of at most 65536, wrapping around
            self.assertTrue(1 <= serial <= 2147483647, serial)
            if last_serial:
                self.assertIn((serial - last_serial) % 2147483647, range(1, 65537), (last_serial, serial))
            last_serial = serial

        # Without the flag, there are no serials
        self.ae(send(defines.GLFW_FKEY_ESCAPE), '\x1b')
        # Flags that are not supported are not set, so that programs can
        # detect support for flags by querying them
        parse_bytes(s, b'\x1b[=127u')
        s.callbacks.wtcbuf = b''
        parse_bytes(s, b'\x1b[?u')
        self.ae(s.callbacks.wtcbuf, b'\x1b[?63u')
        parse_bytes(s, b'\x1b[=33u')
        s.callbacks.wtcbuf = b''
        parse_bytes(s, b'\x1b[?u')
        self.ae(s.callbacks.wtcbuf, b'\x1b[?33u')
        check_serial(send(defines.GLFW_FKEY_ESCAPE))
        check_serial(send(ord('a'), mods=defines.GLFW_MOD_CONTROL))
        # Text is sent as is, without a serial and without using one up
        before = last_serial
        self.ae(send(ord('a'), text='a'), 'a')
        check_serial(send(defines.GLFW_FKEY_UP))
        self.assertIn((last_serial - before) % 2147483647, range(1, 65537))
        # Mouse events continue the same sequence of serials
        parse_bytes(s, b'\x1b[?1000h\x1b[?5523h')
        s.callbacks.wtcbuf = b''
        defines.send_mock_mouse_events(w, [('press', defines.GLFW_MOUSE_BUTTON_LEFT, 65.0, 50.0, 1800000, 0)])
        mouse_events = re.findall(r'\x1b\[>\d+:\d+;[^M]*M', s.callbacks.wtcbuf.decode())
        self.ae(len(mouse_events), 2)  # entering the window and the press
        for m in mouse_events:
            check_serial(m, r'\x1b\[>\d+:(\d+);')
        check_serial(send(defines.GLFW_FKEY_PAGE_UP))

    def test_activation_serials(self):
        # The serials of recent key and mouse button presses and releases can
        # be used once by the program to refer to them
        from time import sleep

        s = self.create_screen(cols=10, lines=5)
        w = defines.create_mock_window(s)
        # with all keys reported, including modifier keys
        parse_bytes(s, b'\x1b[=43u\x1b[?1000h\x1b[?5523h')
        consume = s.consume_activation_serial

        def key(k=defines.GLFW_FKEY_ESCAPE, action=defines.GLFW_PRESS):
            s.callbacks.wtcbuf = b''
            defines.send_mock_key_to_window(w, k, 0, action)
            m = re.match(r'\x1b\[\d+;[^;]*;;(\d+)[u~A-Z]$', s.callbacks.wtcbuf.decode())
            assert m is not None, s.callbacks.wtcbuf
            return int(m.group(1))

        def mouse(*events):
            s.callbacks.wtcbuf = b''
            defines.send_mock_mouse_events(w, [(kind, defines.GLFW_MOUSE_BUTTON_LEFT, 65.0, 50.0, -1, 0) for kind in events])
            return {int(t): int(serial) for t, serial in re.findall(r'\x1b\[>(\d+):(\d+);', s.callbacks.wtcbuf.decode())}

        # Presses and releases of keys, only once
        k = key()
        self.assertTrue(consume(k))
        self.assertFalse(consume(k))
        # Releases and modifier keys are not deliberate user actions
        k1, k2 = key(), key(action=defines.GLFW_RELEASE)
        self.assertFalse(consume(k2))
        self.assertFalse(consume(k1))
        k1, k2 = key(), key(defines.GLFW_FKEY_LEFT_SHIFT)
        self.assertFalse(consume(k2))
        self.assertFalse(consume(k1))
        # Using an event forgets the ones before it, but not the ones after it
        k1, k2, k3 = key(), key(), key()
        self.assertTrue(consume(k2))
        self.assertFalse(consume(k1))  # this forgets k3 as well
        self.assertFalse(consume(k3))
        # Keys sent by kitty, such as with send_key, have serials, but are not user actions
        x = defines.encode_key_for_tty(defines.GLFW_FKEY_UP, screen=s)
        m = re.match(r'\x1b\[1;1;;(\d+)A$', x)
        assert m is not None, repr(x)
        self.assertNotEqual(int(m.group(1)), 0)
        self.assertFalse(consume(int(m.group(1))))
        # Repeats are not user actions
        k1, k2 = key(), key(action=defines.GLFW_REPEAT)
        self.assertFalse(consume(k2))
        self.assertFalse(consume(k1))
        # A wrong serial forgets all events
        k = key()
        self.assertFalse(consume(k + 1 if k < 2147483647 else 1))
        self.assertFalse(consume(k))
        self.assertFalse(consume(0))
        self.assertFalse(consume(2**40))
        # Mouse button presses and releases, but not the mouse entering the window
        ev = mouse('press', 'release')
        self.ae(sorted(ev), [1, 2, 5])
        self.assertFalse(consume(ev[5]))
        ev = mouse('press', 'release')
        self.ae(sorted(ev), [1, 2])
        self.assertTrue(consume(ev[2]))
        self.assertFalse(consume(ev[1]))
        # Mouse events simulated by kittens are not user actions
        s.callbacks.wtcbuf = b''
        self.assertTrue(defines.send_mouse_event(s, 2, 3, 1, defines.PRESS, 0))
        m = re.match(r'\x1b\[>1:(\d+);', s.callbacks.wtcbuf.decode())
        assert m is not None, s.callbacks.wtcbuf
        self.assertFalse(consume(int(m.group(1))))
        # Only the most recent events are remembered
        keys = [key() for i in range(17)]
        self.assertFalse(consume(keys[0]))
        keys = [key() for i in range(17)]
        self.assertTrue(consume(keys[1]))
        # Only for a short time
        k = key()
        sleep(0.002)
        self.assertFalse(consume(k, 0.001))
        k = key()
        self.assertTrue(consume(k, 60))

    def test_encode_mouse_event(self):
        NORMAL_PROTOCOL, UTF8_PROTOCOL, SGR_PROTOCOL, URXVT_PROTOCOL = range(4)
        L, M, R = 1, 2, 3
        protocol = SGR_PROTOCOL

        def enc(button=L, action=defines.PRESS, mods=0, x=1, y=1):
            return defines.test_encode_mouse(x, y, protocol, button, action, mods)

        self.ae(enc(), '<0;1;1M')
        self.ae(enc(action=defines.RELEASE), '<0;1;1m')
        self.ae(enc(action=defines.MOVE, button=0), '<35;1;1M')
        self.ae(enc(action=defines.DRAG), '<32;1;1M')

        self.ae(enc(R), '<2;1;1M')
        self.ae(enc(R, action=defines.RELEASE), '<2;1;1m')
        self.ae(enc(R, action=defines.DRAG), '<34;1;1M')

        self.ae(enc(M), '<1;1;1M')
        self.ae(enc(M, action=defines.RELEASE), '<1;1;1m')
        self.ae(enc(M, action=defines.DRAG), '<33;1;1M')

        self.ae(enc(x=1234, y=5678), '<0;1234;5678M')
        self.ae(enc(mods=defines.GLFW_MOD_SHIFT), '<4;1;1M')
        self.ae(enc(mods=defines.GLFW_MOD_ALT), '<8;1;1M')
        self.ae(enc(mods=defines.GLFW_MOD_CONTROL), '<16;1;1M')

    def mapping_classes(self):
        from kitty.config import load_config
        from kitty.options.utils import parse_shortcut

        af = self.assertFalse

        class Window:
            os_window_id = 17
            is_modal_popup = False

            def __init__(self, id=1):
                self.key_seqs = []
                self.id = id
                self.flashes = 0

            def flash_border(self):
                self.flashes += 1

            def send_key_sequence(self, *s):
                self.key_seqs.extend(s)

        class TM(Mappings):
            def __init__(self, *lines, active_window=None):
                active_window = active_window or Window()
                self.active_window = active_window
                self.windows = [active_window]
                bad_lines = []
                self.options = load_config(overrides=lines, accumulate_bad_lines=bad_lines)
                af(bad_lines)
                self.bells = 0
                self.ignore_os_keyboard_processing = False
                super().__init__()

            def get_active_window(self):
                return self.active_window

            def match_windows(self, expr: str):
                for w in self.windows:
                    if str(w.id) == expr:
                        yield w

            def show_error(self, title: str, msg: str) -> None:
                pass

            def ring_bell(self) -> None:
                self.bells += 1

            def debug_print(self, *args, end: str = '\n') -> None:
                pass

            def combine(self, action_definition: str) -> bool:
                self.actions.append(action_definition)
                if action_definition.startswith('push_keyboard_mode '):
                    self.push_keyboard_mode(action_definition.partition(' ')[2])
                elif action_definition == 'pop_keyboard_mode':
                    self.pop_keyboard_mode()
                return bool(action_definition)

            def set_ignore_os_keyboard_processing(self, on: bool) -> None:
                self.ignore_os_keyboard_processing = on

            def set_cocoa_global_shortcuts(self, opts):
                return {}

            def get_options(self):
                return self.options

            def __call__(self, *keys: str):
                self.actions = []
                self.active_window.key_seqs = []
                consumed = []
                for key in keys:
                    sk = parse_shortcut(key)
                    ev = defines.KeyEvent(sk.key, 0, 0, sk.mods)
                    consumed.append(self.dispatch_possible_special_key(ev))
                return consumed

        return Window, TM

    def test_sequence_precedence(self):
        _, TM = self.mapping_classes()
        leaf, branch = 'map p>a new_tab', 'map p>a>b new_window'
        tm = TM(leaf, branch)
        self.ae(tm('p', 'a', 'b'), [True] * 3)
        self.ae(tm.actions, ['new_window'])
        tm = TM(branch, leaf)
        self.ae(tm('p', 'a'), [True, True])
        self.ae(tm.actions, ['new_tab'])
        tm = TM(branch, 'map p>a')
        self.ae(tm('p', 'a'), [True, False])
        self.ae([k.key for k in tm.active_window.key_seqs], [ord('p')])
        tm = TM(leaf, 'map --when-focus-on 1 p>b new_window')
        self.ae(tm('p', 'a'), [True, False])
        self.ae(tm.actions, [])
        tm = TM('map --new-mode outer --on-unknown ignore alt+m', 'map --mode outer p>f new_tab')
        self.ae(tm('alt+m', 'p', 'x'), [True, True, False])
        self.ae(tm.current_keyboard_mode_name, 'outer')
        self.ae(tm('p', 'f'), [True, True])
        self.ae(tm.actions, ['new_tab'])
        self.ae(tm.current_keyboard_mode_name, 'outer')

    def hint_mappings(self):
        from unittest.mock import patch

        from kitty import key_hints

        _, TM = self.mapping_classes()

        assert_not_repeating = self.assertFalse

        class Display:
            def __init__(self):
                self.timers = {}
                self.cancelled = set()
                self.frames = []
                self.focused = True
                self.targets = []
                self.now = 0.0
                self.screen = None
                self.region = SimpleNamespace(width=800, height=480, left=0, top=0)

            def add(self, callback, seconds, repeats):
                assert_not_repeating(repeats)
                timer_id = len(self.timers) + 1
                self.timers[timer_id] = callback, seconds
                return timer_id

            def fire(self, timer_id):
                # A cancelled callback may have already been queued.
                callback, seconds = self.timers[timer_id]
                if timer_id not in self.cancelled:
                    self.now += seconds
                callback(timer_id)

            def submit(self, os_window_id, screen, x=0, y=0):
                self.targets.append((os_window_id, x, y))
                self.screen = screen
                if screen is not None:
                    self.frames.append('\n'.join(str(screen.line(i)).rstrip() for i in range(screen.lines)))
                else:
                    self.frames.append(None)
                return True

        display = Display()
        for module in (defines, key_hints):
            self.enterContext(patch.object(module, 'add_timer', display.add))
            self.enterContext(patch.object(module, 'remove_timer', display.cancelled.add))
        self.enterContext(patch.object(key_hints, 'set_key_hint_render_data', display.submit))
        self.enterContext(patch.object(key_hints, 'monotonic', lambda: display.now))
        self.enterContext(patch.object(key_hints, 'is_os_window_focused', lambda osw: display.focused))
        self.enterContext(patch.object(key_hints, 'viewport_for_window', lambda osw: (display.region, None, 800, 480, 10, 20)))
        return TM, display

    def test_key_hint_timing(self):
        from kitty.key_hints import next_keys

        TM, d = self.hint_mappings()
        tm = TM()
        self.ae(tm('ctrl+shift+p', 'h'), [True, True])
        self.ae(tm.actions, ['kitten hints --type hash --program -'])
        self.assertIsNone(tm.key_hints)
        self.assertFalse(d.timers)
        self.assertFalse(d.frames)

        tm = TM('multi_key_hint_delay 600')
        self.ae(tm('ctrl+shift+p', 'h'), [True, True])
        self.ae(tm.actions, ['kitten hints --type hash --program -'])
        self.ae(d.cancelled, {1})
        d.fire(1)
        self.assertFalse(d.frames)
        tm('ctrl+shift+p')
        self.ae(d.timers[2][1], 0.6)
        d.fire(2)
        self.assertIn('Insert selected path', d.frames[-1])
        self.assertIn('Open selected path', d.frames[-1])
        self.assertIn('Open the selected file at the selected line', d.frames[-1])
        self.ae([h.name for h in next_keys(tm.keyboard_mode_stack[-1], tm.options)], ['f', 'shift+f', 'c', 'd', 'l', 'w', 'h', 'n', 'y'])
        self.ae(tm('h'), [True])
        self.ae(tm.actions, ['kitten hints --type hash --program -'])
        self.assertIsNone(d.frames[-1])
        self.assertFalse(tm.ignore_os_keyboard_processing)

        for timeout in (0.5, 0.6, 1):
            tm = TM('multi_key_hint_delay 600', f'map_timeout {timeout}', 'map p>f new_tab')
            tm('p')
            expiry = tm.mode_timeout_timer_id
            self.ae(d.timers[expiry][1], timeout)
            if timeout > 0.6:
                d.fire(tm.key_hints.timer)
                self.ae(tm.mode_timeout_timer_id, expiry)
                self.assertIn('New tab', d.frames[-1])
            else:
                self.assertIsNone(tm.key_hints.timer)
            d.fire(expiry)
            self.assertIsNone(tm.key_hints)
            self.assertFalse(tm.keyboard_mode_stack)
            self.assertIsNone(d.frames[-1])

        tm = TM('multi_key_hint_delay 600', 'map_timeout 2', 'map --timeout 0.3 p>f new_tab')
        tm('p')
        self.ae(d.timers[tm.mode_timeout_timer_id][1], 0.3)
        self.assertIsNone(tm.key_hints.timer)

    def test_key_hint_levels(self):
        TM, d = self.hint_mappings()
        tm = TM('multi_key_hint_delay 600', 'map p>a>b>c new_tab', 'map p>a>b>d new_window', 'map p>x close_tab')
        self.ae(tm('p', 'left_shift'), [True, False])
        d.now += 0.4
        self.ae(tm('a'), [True])
        self.assertAlmostEqual(d.timers[2][1], 0.6)
        self.ae(d.cancelled, {1})
        d.fire(1)
        self.assertFalse(d.frames)
        d.fire(2)
        self.assertIn('p > a', d.frames[-1])
        self.assertIn('More…', d.frames[-1])
        self.assertNotIn('New tab', d.frames[-1])
        screen = tm.key_hints.screen
        tm('b')
        self.assertIs(tm.key_hints.screen, screen)
        self.assertIn('p > a > b', d.frames[-1])
        self.assertIn('New tab', d.frames[-1])
        self.assertIn('New window', d.frames[-1])
        self.ae(len(d.timers), 2)
        self.ae(tm('d'), [True])
        self.ae(tm.actions, ['new_window'])
        self.assertIsNone(d.frames[-1])
        tm = TM('multi_key_hint_delay 0', 'map ctrl+a>ctrl+a new_tab')
        self.ae(tm('ctrl+a', 'ctrl+a'), [True, True])
        self.ae(tm.actions, ['new_tab'])
        self.assertIn('ctrl+a', d.frames[-2])
        tm('ctrl+shift+a')
        self.assertIn('opacity', d.frames[-1].lower())

    def test_key_hint_escape(self):
        from unittest.mock import patch

        from kitty.options.utils import parse_shortcut

        TM, d = self.hint_mappings()
        for delay in (-1, 0, 600):
            tm = TM(f'multi_key_hint_delay {delay}', 'map p>a>b new_tab')
            self.ae(tm('esc'), [False])
            self.ae(tm('p', 'a', 'esc'), [True, True, delay >= 0])
            self.ae([k.key for k in tm.active_window.key_seqs], [ord('p'), ord('a')] if delay < 0 else [])
            self.assertFalse(tm.keyboard_mode_stack)
            self.assertIsNone(d.screen)

        tm = TM('multi_key_hint_delay 600', 'map ctrl+a>f new_tab', 'map --timeout 0.2 p>f new_tab')
        self.ae(tm('ctrl+a', 'esc'), [True, True])
        self.assertFalse(tm.active_window.key_seqs)
        tm('ctrl+a')
        d.fire(tm.key_hints.timer)
        self.assertIsNotNone(d.screen)
        self.ae(tm('esc'), [True])
        self.assertFalse(tm.active_window.key_seqs)
        self.ae(tm('p', 'esc'), [True, True])
        self.assertIsNone(tm.mode_timeout_timer_id)
        self.assertFalse(tm.active_window.key_seqs)
        tm('p')
        locks = defines.GLFW_MOD_CAPS_LOCK | defines.GLFW_MOD_NUM_LOCK
        self.assertTrue(tm.dispatch_possible_special_key(defines.KeyEvent(defines.GLFW_FKEY_ESCAPE, mods=locks)))
        self.assertFalse(tm.keyboard_mode_stack)

        tm = TM('multi_key_hint_delay 0', 'map p>f new_tab')
        tm.update_keymap({'new_window': parse_shortcut('esc')})
        tm('p')
        self.assertNotIn('Esc to cancel', d.frames[-1])
        with patch('kitty.keys.grab_keyboard', return_value=True):
            self.ae(tm('esc'), [True])
        self.ae(tm.actions, ['new_window'])

    def test_key_hint_escape_and_replay(self):
        TM, d = self.hint_mappings()
        for binding, key, consumed, replay, actions in (
            ('', 'esc', True, False, []),
            ('', 'ctrl+esc', False, True, []),
            ('', 'shift+esc', False, True, []),
            ('', 'alt+esc', False, True, []),
            ('', 'x', False, True, []),
            ('map p>esc new_window', 'esc', True, False, ['new_window']),
            ('map p>esc', 'esc', False, True, ['']),
            ('map p>esc>f new_tab', 'esc', True, False, []),
        ):
            with self.subTest(binding=binding, key=key):
                tm = TM('multi_key_hint_delay 0', 'map p>f new_tab', binding)
                tm('p')
                self.ae('Esc to cancel' in d.frames[-1], not binding)
                self.ae(tm(key), [consumed])
                self.ae([k.key for k in tm.active_window.key_seqs], [ord('p')] if replay else [])
                self.ae(tm.actions, actions)
                if 'esc>f' in binding:
                    self.ae(tm('f'), [True])
                    self.ae(tm.actions, ['new_tab'])
                self.assertIsNone(d.frames[-1])
        tm = TM('multi_key_hint_delay 0', 'map p>a>b copy_or_noop')
        tm.combine = lambda action: False
        self.ae(tm('p', 'a', 'b'), [True, True, False])
        self.ae([k.key for k in tm.active_window.key_seqs], [ord('p'), ord('a')])

    def test_key_hint_parent_mode(self):
        TM, d = self.hint_mappings()
        for unknown in ('beep', 'ignore', 'end', 'passthrough', 'passthrough_and_end'):
            for action in ('keep', 'end'):
                config = (f'map --new-mode outer --on-unknown {unknown} --on-action {action} m', 'map --mode outer p>f new_tab')
                tm = TM(*config, 'multi_key_hint_delay 600')
                self.ae(tm('m', 'p', 'esc'), [True] * 3)
                self.ae(tm.current_keyboard_mode_name, 'outer')
                self.assertFalse(tm.active_window.key_seqs)
                for key in ('f', 'x'):
                    results = []
                    for delay in (-1, 600, 0):
                        tm = TM(*config, f'multi_key_hint_delay {delay}')
                        tm('m')
                        self.assertIsNone(tm.key_hints)
                        outcome = tm('p', key)
                        self.ae(tm.current_keyboard_mode_name, 'outer')
                        result = (
                            outcome,
                            tm.actions,
                            [k.key for k in tm.active_window.key_seqs],
                            tm('z'),
                            tm.current_keyboard_mode_name,
                            tm.ignore_os_keyboard_processing,
                            tm.bells,
                        )
                        results.append(result)
                    self.ae(results[0], results[1])
                    self.ae(results[0], results[2])
        self.assertIsNone(d.frames[-1])

    def test_key_hint_choices(self):
        from unittest.mock import patch

        from kitty.key_hints import action_title, next_keys

        TM, d = self.hint_mappings()
        config = (
            'multi_key_hint_delay 0',
            'action_alias custom launch private-command',
            'map p>x>y>z new_tab',
            'map p>x>y no_op',
            'map p>u no_op',
            'map p>v custom',
            'map --when-focus-on 2 p>w new_window',
        )
        leaf, branch = 'map p>a new_tab', 'map p>a>b new_window'
        for definitions, is_branch in (((leaf, branch), True), ((branch, leaf), False)):
            tm = TM(*config, *definitions)
            tm('p')
            choices = next_keys(tm.keyboard_mode_stack[-1], tm.options)
            self.ae([(h.name, h.is_branch) for h in choices], [('v', False), ('a', is_branch)])
            self.assertIn('custom', d.frames[-1])
            self.assertNotIn('private-command', d.frames[-1])
            self.assertIn('More…' if is_branch else 'New tab', d.frames[-1])
            self.ae(tm('v'), [True])
            self.ae(tm.actions, ['custom'])
        self.ae(action_title('send_text all \x1b[31mhello\x1b[m\nworld\x07', tm.options), 'send_text all hello world')
        tm = TM('multi_key_hint_delay 100', 'map --when-focus-on 1 p>f new_tab')
        tm('p')
        tm.windows.clear()
        d.fire(tm.key_hints.timer)
        self.assertIsNone(d.screen)
        self.ae(tm.current_keyboard_mode_name, '__sequence__')
        tm.windows.append(tm.active_window)
        self.ae(tm('f'), [True])

        tm('p')
        with patch.object(tm, 'match_windows', side_effect=ValueError), patch('kitty.utils.log_error') as log:
            d.fire(tm.key_hints.timer)
            log.assert_called_once()
        self.assertIsNone(d.screen)
        self.ae(tm('f'), [True])

    def test_key_hint_aliases(self):
        from kitty.key_hints import action_title

        TM, d = self.hint_mappings()
        config = ('multi_key_hint_delay 0', 'map p>t new_tab', 'map p>c clear_selection')
        tm = TM(
            *config,
            'action_alias new_tab close_tab',
            'action_alias clear_selection launch private-command',
            'action_alias custom send_text all private-command',
            'map p>x custom',
            'kitten_alias unrelated other-kitten',
            'kitten_alias hints example private-command',
        )
        aliases = tm.options.alias_map
        self.ae(aliases.resolve_aliases('new_tab')[0].func, 'close_tab')
        self.ae(aliases.resolve_aliases('clear_selection')[0].func, 'launch')
        tm('p')
        for alias in ('new_tab', 'clear_selection', 'custom'):
            self.assertIn(f'{alias} (alias)', d.frames[-1])
        for title in ('New tab', 'Clear the current selection', 'private-command'):
            self.assertNotIn(title, d.frames[-1])
        tm('x')
        self.ae(aliases.resolve_aliases('kitten hints --type path --program -')[0].args[0], 'example')
        tm('ctrl+shift+p')
        self.assertIn('kitten hints --type path', d.frames[-1])
        self.ae(action_title('kitten hints --type path', tm.options), 'kitten hints --type path (alias)')
        self.ae(action_title('custom one', tm.options), 'custom one (alias)')
        self.ae(action_title('custom two', tm.options), 'custom two (alias)')
        for title in ('Insert selected path', 'Open selected path', 'private-command'):
            self.assertNotIn(title, d.frames[-1])
        tm('f')

        # The cached titles are shared, but the alias matches belong to the current config.
        tm = TM(*config, 'kitten_alias unrelated example')
        tm('p')
        self.assertIn('New tab', d.frames[-1])
        self.assertIn('Clear the current selection', d.frames[-1])
        tm('t')
        tm('ctrl+shift+p')
        self.assertIn('Insert selected path', d.frames[-1])
        self.assertIn('Open selected path', d.frames[-1])

    def test_key_hint_arguments(self):
        TM, d = self.hint_mappings()
        actions = (
            'goto_tab 1',
            'goto_tab 2',
            'neighboring_window left',
            'neighboring_window down',
            'launch --location=vsplit',
            'launch --location=hsplit',
            'send_text all hello',
            'kitten example arg',
            'combine : new_tab : next_tab',
        )
        tm = TM('multi_key_hint_delay 0', *(f'map p>{i} {a}' for i, a in enumerate(actions)))
        tm('p')
        for a in actions:
            self.assertIn(a, d.frames[-1])

    def test_key_hint_action_titles(self):
        from kitty.key_hints import action_titles

        TM, d = self.hint_mappings()
        tm = TM('multi_key_hint_delay 0', 'map p>s save_as_session', 'map p>u input_unicode_character', 'map p>e shader_event')
        d.region.width = 2700
        tm('p')
        self.assertIn('Save the current kitty state as a session file.', d.frames[-1])
        self.assertIn('Input an arbitrary unicode character.', d.frames[-1])
        self.assertIn('Send an event to the custom shaders', d.frames[-1])
        self.assertNotIn('See ', d.frames[-1])
        titles = action_titles()
        self.assertTrue(titles['copy_or_interrupt'].endswith('(aka ctrl+c)'))
        self.ae(titles['paste'], 'Paste the specified text into the current window. ANSI C escapes are decoded.')
        for title in titles.values():
            self.assertNotIn('`', title)
            self.assertNotIn('https://', title)

    def test_key_hint_focus_condition(self):
        from itertools import product
        from unittest.mock import patch

        TM, d = self.hint_mappings()
        for timeout, parent, delay in product((0, 2), (False, True), (-1, 0, 100)):
            with self.subTest(timeout=timeout, parent=parent, delay=delay):
                mode = '--mode outer ' if parent else ''
                tm = TM(
                    f'multi_key_hint_delay {delay}',
                    f'map_timeout {timeout}',
                    'map --new-mode outer --on-unknown ignore m',
                    f'map {mode}--when-focus-on 1 p>f new_tab',
                )
                if parent:
                    tm('m')
                tm('p')
                stack = tm.keyboard_mode_stack.copy()
                expiry = tm.mode_timeout_timer_id
                self.ae(expiry is not None, bool(timeout))
                pending = tm.key_hints.timer if tm.key_hints else None
                self.ae(pending is not None, delay > 0)
                if delay == 0:
                    self.assertIsNotNone(d.screen)
                tm.windows.clear()
                self.ae(tm('f'), [False])
                self.ae(tm.actions, [])
                self.ae(tm.active_window.key_seqs, [])
                self.ae(tm.keyboard_mode_stack, stack)
                self.assertTrue(tm.ignore_os_keyboard_processing)
                self.ae([k.key for k in stack[-1].sequence_keys], [ord('p')])
                self.ae(tm.mode_timeout_timer_id, expiry)
                self.assertNotIn(expiry, d.cancelled)
                self.assertIsNone(d.screen)
                if pending is not None:
                    d.fire(pending)
                    self.assertIsNone(d.screen)
                tm.windows.append(tm.active_window)
                tm.sync_key_hints()
                self.ae(d.screen is not None, delay >= 0)
                self.ae(tm.mode_timeout_timer_id, expiry)
                self.ae(tm('f'), [True])
                self.ae(tm.actions, ['new_tab'])
                self.ae(tm.current_keyboard_mode_name, 'outer' if parent else '')

        tm = TM('multi_key_hint_delay 0', 'map --when-focus-on 1 p>f new_tab')
        tm('p')
        with patch.object(tm, 'match_windows', side_effect=ValueError), patch.object(tm, 'show_error') as error:
            self.ae(tm('f'), [False])
            error.assert_called_once()
        self.assertFalse(tm.keyboard_mode_stack)
        self.assertIsNone(tm.key_hints)
        self.assertIsNone(d.screen)

    def test_key_hint_matching(self):
        from kitty.constants import is_macos

        TM, d = self.hint_mappings()
        native_esc = 0x35 if is_macos else 0xFF1B
        tm = TM(
            'multi_key_hint_delay 0',
            'map --allow-fallback=shifted,ascii p>f foo',
            'map p>shift+f bar',
            'map p>ctrl+f baz',
            'map p>f2 fn',
            'map p>0x1234 native',
            f'map p>{native_esc:#x} bare',
        )
        for ev, action in (
            (defines.KeyEvent(ord('f'), action=defines.GLFW_REPEAT), 'foo'),
            (defines.KeyEvent(ord('ф'), alternate_key=ord('f')), 'foo'),
            (defines.KeyEvent(ord('x'), shifted_key=ord('f'), mods=defines.GLFW_MOD_SHIFT), 'foo'),
            (defines.KeyEvent(ord('f'), mods=defines.GLFW_MOD_SHIFT), 'bar'),
            (defines.KeyEvent(ord('f'), mods=defines.GLFW_MOD_CONTROL), 'baz'),
            (defines.KeyEvent(defines.GLFW_FKEY_F2), 'fn'),
            (defines.KeyEvent(0, native_key=0x1234), 'native'),
            (defines.KeyEvent(defines.GLFW_FKEY_ESCAPE, native_key=native_esc), 'bare'),
        ):
            tm('p')
            self.assertNotIn('Esc to cancel', d.frames[-1])
            self.assertIn('0x1234', d.frames[-1])
            self.assertTrue(tm.dispatch_possible_special_key(ev))
            self.ae(tm.actions, [action])
            self.assertIsNone(d.frames[-1])

    def test_key_hint_native_keys(self):
        from unittest.mock import patch

        from kitty import key_hints as kh

        TM, d = self.hint_mappings()
        config = ('multi_key_hint_delay 0', 'map p>0x61 new_tab')
        a = defines.KeyEvent(ord('a'), native_key=0x61)
        with patch.object(kh, 'is_macos', False):
            tm = TM(*config, 'map p>a close_tab', 'map p>ctrl+0x61 new_window', 'map p>0xe9 new_tab', 'map p>é close_window')
            tm('p')
            mode = tm.keyboard_mode_stack[-1]
            self.ae([h.name for h in kh.next_keys(mode, tm.options)], ['a', 'ctrl+0x61', 'é'])
            # On macOS the same native numbers are hardware keycodes.
            with patch.object(kh, 'is_macos', True):
                self.ae([h.name for h in kh.next_keys(mode, tm.options)], ['0x61', 'a', 'ctrl+0x61', '0xe9', 'é'])
            self.assertTrue(tm.dispatch_possible_special_key(a))
            self.ae(tm.actions, ['close_tab'])
            tm = TM(*config)
            tm('p')
            self.assertIn('0x61', d.frames[-1])
            self.assertTrue(tm.dispatch_possible_special_key(a))
            self.ae(tm.actions, ['new_tab'])

            # XKB keysym 0x6c1 maps to Cyrillic U+0430.
            tm = TM('multi_key_hint_delay 0', 'map p>0x6c1 new_tab', 'map p>\u06c1 close_tab')
            tm('p')
            self.assertIn('0x6c1', d.frames[-1])
            self.assertTrue(tm.dispatch_possible_special_key(defines.KeyEvent(0x430, native_key=0x6C1)))
            self.ae(tm.actions, ['new_tab'])

            tm = TM(*config, 'map p>a', 'map p>x>0x61 new_tab', 'map p>x>a')
            tm('p')
            self.assertIsNone(d.screen)
            self.assertFalse(tm.dispatch_possible_special_key(a))
            self.ae([k.key for k in tm.active_window.key_seqs], [ord('p')])

    def test_key_hint_display(self):
        from unittest.mock import patch

        from kitty import key_hints as kh

        TM, d = self.hint_mappings()
        tm = TM('multi_key_hint_delay 0', 'map p>f new_tab')
        d.region.width = 0
        self.ae(tm('p', 'esc'), [True, True])
        self.assertFalse(tm.active_window.key_seqs)
        self.ae(tm('p', 'f'), [True, True])
        self.assertFalse(d.frames)
        d.region.width = 800
        with patch.object(kh, 'Screen', side_effect=MemoryError), patch('kitty.utils.log_error') as log:
            self.ae(tm('p', 'f'), [True, True])
            self.ae(tm.actions, ['new_tab'])
            log.assert_called_once()
            self.ae(tm('p', 'esc'), [True, True])
            self.assertFalse(tm.active_window.key_seqs)
        with patch.object(kh, 'set_key_hint_render_data', side_effect=RuntimeError), patch('kitty.utils.log_error') as log:
            self.ae(tm('p', 'esc'), [True, True])
            self.assertFalse(tm.active_window.key_seqs)
            log.assert_called_once()
        self.assertFalse(d.frames)

    def test_key_hint_layout(self):
        from unittest.mock import patch

        from kitty import key_hints as kh

        hints = [kh.Hint(defines.SingleKey(), 'shift+f', '中文e\u0301' * 20, False)] * 12
        for width, height, n, prefix, cancel, status in (
            (80, 24, 12, 'p', True, 'Esc to cancel'),
            (80, 4, 12, 'p', True, '+6 more   Esc to cancel'),
            (25, 4, 12, '前缀' * 20, True, '+9 more   Esc'),
            (16, 4, 1, 'p', True, 'Esc'),
            (16, 4, 12, 'p', True, '+9  Esc'),
            (12, 4, 12, '日本語', True, 'Esc'),
            (25, 4, 12, 'p', False, '+9 more'),
            (12, 4, 1, '前缀', False, ''),
        ):
            with self.subTest(width=width, n=n, cancel=cancel):
                layout = kh.layout_hints(hints[:n], prefix, cancel, width, height)
                self.assertLessEqual(layout.lines, height)
                self.assertTrue(layout.spans[0][2].startswith(prefix[0]))
                self.ae([text for x, y, text, bold in layout.spans if not y and not bold], [status] if status else [])
                self.assertIn('shift+f', [text for x, y, text, bold in layout.spans])
                ends = [0] * layout.lines
                for x, y, text, bold in layout.spans:
                    self.assertTrue(0 <= y < layout.lines)
                    self.assertGreaterEqual(x, ends[y])
                    ends[y] = x + defines.wcswidth(text)
                    self.assertLessEqual(ends[y], width)
        with patch.object(kh, '_', lambda text: '宽' * 10 + text):
            layout = kh.layout_hints(hints, 'p', True, 25, 4)
            self.ae(layout.spans[1][2], '+9  Esc')
        self.ae(kh.clipped('e\u0301中文', 3), 'e\u0301…')
        self.assertIsNone(kh.layout_hints(hints, 'p', True, 10, 2))

    def test_key_hint_focus(self):
        TM, d = self.hint_mappings()
        tm = TM('multi_key_hint_delay 600', 'map_timeout 2', 'map p>f new_tab')
        for key in ('esc', 'f'):
            tm('p')
            pending, expiry = tm.key_hints.timer, tm.mode_timeout_timer_id
            d.focused = False
            tm.sync_key_hints()
            if key == 'esc':
                d.fire(pending)
                self.assertIsNone(d.screen)
            d.focused = True
            tm.sync_key_hints()
            if key == 'f':
                self.ae(tm.key_hints.timer, pending)
                d.fire(pending)
            self.assertIn('New tab', d.frames[-1])
            d.focused = False
            tm.sync_key_hints()
            self.assertIsNone(d.screen)
            d.focused = True
            tm.sync_key_hints()
            self.assertIn('New tab', d.frames[-1])
            self.ae(tm.mode_timeout_timer_id, expiry)
            self.ae(tm(key), [True])
            self.ae(tm.actions, [] if key == 'esc' else ['new_tab'])
            self.assertFalse(tm.active_window.key_seqs)
        tm('p')
        d.focused = False
        d.fire(tm.mode_timeout_timer_id)
        d.focused = True
        tm.sync_key_hints()
        self.assertIsNone(d.screen)

        tm = TM('multi_key_hint_delay 0', 'map p>f new_tab')
        tm('p')
        screen = d.screen
        tm.active_window.id += 1
        tm.sync_key_hints()
        self.assertIs(d.screen, screen)
        tm.active_window.os_window_id = 42
        d.region.width = 400
        tm.sync_key_hints()
        self.ae(d.targets[-2], (17, 0, 0))
        self.assertIsNone(d.frames[-2])
        self.ae(d.targets[-1][0], 42)
        self.assertIsNot(d.screen, screen)
        self.assertIn('New tab', d.frames[-1])
        tm.active_window.is_modal_popup = True
        tm.sync_key_hints()
        self.assertIsNone(d.screen)
        self.ae(tm('f'), [False])
        self.ae([k.key for k in tm.active_window.key_seqs], [ord('p')])

    def test_key_hint_resize(self):
        from unittest.mock import patch

        from kitty.tabs import TabManager

        TM, d = self.hint_mappings()
        tm = TM('multi_key_hint_delay 600', 'map_timeout 2', 'map p>f new_tab')
        manager = SimpleNamespace(tab_bar_hidden=True, tabs=[])
        self.enterContext(patch('kitty.tabs.get_options', tm.get_options))
        self.enterContext(patch('kitty.tabs.get_boss', return_value=SimpleNamespace(mappings=tm)))
        TabManager.resize(manager)
        self.assertFalse(d.timers)
        tm('p')
        pending, expiry = tm.key_hints.timer, tm.mode_timeout_timer_id
        TabManager.resize(manager)
        d.fire(tm.key_hints.resize_timer)
        self.ae(tm.key_hints.timer, pending)
        d.fire(pending)
        original = d.targets[-1]
        screen = d.screen
        for height in (460, 480):
            # Layout can change before a background launch restores focus.
            window = tm.active_window
            tm.active_window = None
            count = len(d.timers)
            TabManager.resize(manager)
            TabManager.resize(manager, only_tabs=True)
            self.ae(len(d.timers), count + 1)
            self.assertIs(d.screen, screen)
            timer = tm.key_hints.resize_timer
            self.ae(d.timers[timer][1], 0)
            tm.active_window = window
            d.region.height = height
            d.fire(timer)
            self.ae(d.targets[-1][2], original[2] + height - 480)
            self.assertIs(d.screen, screen)
            self.ae(tm.mode_timeout_timer_id, expiry)

        TabManager.resize(manager)
        deferred = tm.key_hints.resize_timer
        tm('esc')
        d.fire(deferred)
        self.assertIsNone(d.screen)

        tm('p')
        pending = tm.key_hints.timer
        TabManager.resize(manager)
        deferred = tm.key_hints.resize_timer
        tm.options.multi_key_hint_delay = -1
        tm.update_keymap()
        d.fire(deferred)
        d.fire(pending)
        self.assertIsNone(d.screen)
        tm.options.multi_key_hint_delay = 0
        tm.update_keymap()
        self.assertIsNotNone(d.screen)

        TabManager.resize(manager)
        tm.active_window = None
        d.fire(tm.key_hints.resize_timer)
        self.assertIsNone(d.screen)

    def test_key_hint_lifetime(self):
        TM, d = self.hint_mappings()
        tm = TM('multi_key_hint_delay 600', 'map p>a>b new_tab', 'map --new-mode outer m')
        tm('p')
        old = tm.key_hints.timer
        tm.clear_keyboard_modes()
        tm('p')
        pending = tm.key_hints.timer
        d.fire(old)
        tm.update_keymap()
        tm.sync_key_hints()
        self.ae(tm.key_hints.timer, pending)
        self.ae(len(d.timers), 2)
        self.assertIsNone(d.screen)
        mode = tm.keyboard_mode_stack[-1]
        tm.push_keyboard_mode('outer')
        self.assertIsNone(tm.key_hints)
        d.fire(pending)
        self.assertIsNone(d.screen)
        d.now += 0.4
        tm.pop_keyboard_mode()
        self.assertAlmostEqual(d.timers[tm.key_hints.timer][1], 0.2)
        d.fire(tm.key_hints.timer)
        tm.push_keyboard_mode('outer')
        self.assertIsNone(d.screen)
        tm.pop_keyboard_mode()
        self.assertIn('More…', d.frames[-1])
        self.assertIs(tm.keyboard_mode_stack[-1], mode)
        self.ae([k.key for k in mode.sequence_keys], [ord('p')])
        self.assertFalse(tm.actions)
        tm('a')
        self.assertIn('New tab', d.frames[-1])
        tm.clear_keyboard_modes()
        tm('p')
        late = tm.key_hints.timer
        d.now += 0.7
        tm('a')
        self.assertIsNone(tm.key_hints.timer)
        self.assertIn('New tab', d.frames[-1])
        frames = len(d.frames)
        d.fire(late)
        self.ae(len(d.frames), frames)
        tm.clear_keyboard_modes()
        self.assertIsNone(d.screen)

    def test_key_hint_render_target(self):
        self.assertFalse(defines.set_key_hint_render_data(0, None))
        self.assertFalse(defines.set_key_hint_render_data(0, defines.Screen(None, 2, 20)))
        with self.assertRaises(TypeError):
            defines.set_key_hint_render_data(0, object())

        geometry = defines.test_key_hint_geometry
        screen = defines.Screen(None, 2, 20, 0, 10, 20)
        self.ae(geometry(screen, 200, 100, True, False, 0, 60), (0, 60, 200, 100))
        for args in (
            (200, 100, False, False, 0, 0),  # unfocused
            (200, 100, True, True, 0, 0),  # modal popup
            (199, 100, True, False, 0, 0),  # too wide
            (200, 100, True, False, 1, 0),
            (200, 100, True, False, 0, 61),
            (0, 0, True, False, 0, 0),
        ):
            with self.subTest(args=args):
                self.assertIsNone(geometry(screen, *args))

    def test_key_hint_match_state_changes(self):
        from unittest.mock import patch

        from kitty.window import Window

        TM, d = self.hint_mappings()
        tm = TM('multi_key_hint_delay 0', 'map --when-focus-on 1 p>f new_tab')
        self.enterContext(patch('kitty.window.get_options', tm.get_options))
        self.enterContext(patch('kitty.window.get_boss', return_value=SimpleNamespace(mappings=tm)))
        window = SimpleNamespace(user_vars={}, watchers=SimpleNamespace(on_set_user_var=[]), child=SimpleNamespace(domain_address=''))
        window.call_watchers = lambda *a: None
        window.match_state_changed = lambda: Window.match_state_changed(window)
        window.match_state_changed()
        self.assertFalse(d.timers)
        tm('p')
        for matches in (False, True):
            tm.windows[:] = [tm.active_window] if matches else []
            Window.set_user_var(window, 'x', str(matches))
            d.fire(tm.key_hints.resize_timer)
            self.ae(d.screen is not None, matches)

    def test_key_hint_clipped_labels(self):
        from kitty import key_hints as kh

        def labels(width, *texts):
            hints = [kh.Hint(defines.SingleKey(), str(i), text, False) for i, text in enumerate(texts)]
            layout = kh.layout_hints(hints, 'p', True, width, 24)
            return [text for x, y, text, bold in layout.spans if y and not bold]

        log, status = (f'launch --location=vsplit --cwd=current git {x}' for x in ('log --oneline', 'status --short'))
        # The short column leaves its spare space to the long one
        self.ae(labels(100, log, status, 'x', 'y'), [log, status, 'x', 'y'])
        # Labels that would look the same when clipped keep their ends
        shown = labels(40, log, status)
        self.assertTrue(shown[0].endswith('--oneline'), shown)
        self.assertTrue(shown[1].endswith('--short'), shown)
        for text in shown:
            self.assertTrue(text.startswith('launch'), text)
            self.assertLessEqual(defines.wcswidth(text), 36)
        self.assertTrue(labels(40, log, 'x')[0].endswith('…'))
        self.ae(kh.elide_middle('abc中e\u0301', 4), 'ab…e\u0301')

    def test_mapping(self):
        Window, TM = self.mapping_classes()
        af = self.assertFalse
        tm = TM('map ctrl+a new_window_with_cwd')
        self.ae(tm('ctrl+a'), [True])
        self.ae(tm.actions, ['new_window_with_cwd'])

        tm = TM('map ctrl+f>2 set_font_size 20')
        self.ae(tm('ctrl+f', '2'), [True, True])
        self.ae(tm.actions, ['set_font_size 20'])
        af(tm.active_window.key_seqs)
        # unmatched multi key mapping should send all keys to child
        self.ae(tm('ctrl+f', '1'), [True, False])
        af(tm.actions)
        self.ae(len(tm.active_window.key_seqs), 1)  # ctrl+f should have been sent to the window
        # multi-key mapping that is unmapped should send all keys to child
        tm = TM('map kitty_mod+p>f')
        self.ae(tm('ctrl+shift+p', 'f'), [True, False])
        self.ae(len(tm.active_window.key_seqs), 1)

        # unmap
        tm = TM('map kitty_mod+enter')
        self.ae(tm('ctrl+shift+enter'), [False])

        # single key mapping overrides previous all multi-key mappings with same prefix
        tm = TM('map kitty_mod+p new_window')
        self.ae(tm('ctrl+shift+p', 'f'), [True, False])
        self.ae(tm.actions, ['new_window'])
        # multi-key mapping overrides previous single key mapping with same prefix
        tm = TM('map kitty_mod+s>p new_window')
        self.ae(tm('ctrl+shift+s', 'p'), [True, True])
        self.ae(tm.actions, ['new_window'])
        # mix of single and multi-key mappings with same prefix
        tm = TM('map alt+p>1 multi1', 'map alt+p single1', 'map alt+p>2 multi2')
        self.ae(tm('alt+p', '2'), [True, True])
        self.ae(tm.actions, ['multi2'])
        self.ae(tm('alt+p', '1'), [True, False])
        af(tm.actions)
        self.ae(len(tm.active_window.key_seqs), 1)

        # a single multi-key mapping should not prematurely match
        tm = TM('map alt+1>2>3 new_window')
        self.ae(tm('alt+1', '2'), [True, True])
        af(tm.actions)
        tm = TM('map alt+1>2>3 new_window')
        self.ae(tm('alt+1', '2', '3'), [True, True, True])
        self.ae(tm.actions, ['new_window'])

        # changing a multi key mapping
        tm = TM('map kitty_mod+p>f new_window')
        self.ae(tm('ctrl+shift+p', 'f'), [True, True])
        self.ae(tm.actions, ['new_window'])

        # different behavior with focus selection
        tm = TM('map --when-focus-on 2 kitty_mod+t')
        tm.windows.append(Window(2))
        self.ae(tm('ctrl+shift+t'), [True])
        tm.active_window = tm.windows[1]
        self.ae(tm('ctrl+shift+t'), [False])

        # modal mappings
        tm = TM('map --new-mode mw --on-unknown end kitty_mod+f7', 'map --mode mw left neighboring_window left', 'map --mode mw right neighboring_window right')
        self.ae(tm('ctrl+shift+f7'), [True])
        self.ae(tm.actions, ['push_keyboard_mode mw'])
        self.ae(tm('right'), [True])
        self.ae(tm.actions, ['neighboring_window right'])
        self.ae(tm('left'), [True])
        self.ae(tm.actions, ['neighboring_window left'])
        self.ae(tm('x'), [True])
        af(tm.keyboard_mode_stack)

        # passthrough_and_end: unknown key exits the mode and is passed through
        tm = TM('map --new-mode mw --on-unknown passthrough_and_end kitty_mod+f7', 'map --mode mw left neighboring_window left')
        self.ae(tm('ctrl+shift+f7'), [True])
        self.ae(tm.actions, ['push_keyboard_mode mw'])
        self.ae(tm('x'), [False])
        af(tm.keyboard_mode_stack)

        # modal mapping with --on-action=end must restore OS keyboard processing
        tm = TM('map --new-mode mw --on-action end m', 'map --mode mw a new_window')
        self.ae(tm('m', 'a'), [True, True])
        self.ae(tm.actions, ['push_keyboard_mode mw', 'new_window'])
        af(tm.ignore_os_keyboard_processing)

        # a modal popup blocks the shortcuts for anything other than copy,
        # paste, font size changes, scrolling and closing it, the popup flashes its border
        popup = Window(3)
        popup.is_modal_popup = True
        tm = TM(
            'map alt+1>2 new_window',
            'map --new-mode mw kitty_mod+f7',
            'map --mode mw a new_window',
            'map alt+w close_os_window',
            'map alt+q quit',
            active_window=popup,
        )
        self.ae(tm('ctrl+shift+t', 'ctrl+shift+enter', 'ctrl+shift+right'), [True, True, True])
        af(tm.actions)
        self.ae(popup.flashes, 3)
        self.ae(tm('ctrl+shift+c', 'ctrl+shift+v', 'ctrl+shift+equal', 'ctrl+shift+up', 'ctrl+shift+page_up', 'ctrl+shift+w'), [True] * 6)
        self.ae(
            [a.split()[0] for a in tm.actions],
            ['copy_to_clipboard', 'paste_from_clipboard', 'change_font_size', 'scroll_line_up', 'scroll_page_up', 'close_window'],
        )
        self.ae(popup.flashes, 3)
        # closing the OS window and quitting are not blocked, they are refused when they need a confirmation
        tm.actions.clear()
        self.ae(tm('alt+w', 'alt+q'), [True, True])
        self.ae(tm.actions, ['close_os_window', 'quit'])
        self.ae(popup.flashes, 3)
        tm.actions.clear()
        # multi-key sequences cannot be started
        self.ae(tm('alt+1', '2'), [True, False])
        af(tm.actions)
        af(tm.keyboard_mode_stack)
        # other keys go to the popup
        self.ae(tm('a', 'shift'), [False, False])
        # as do actions that act on the window with the focus, the popup, such as for line editing
        tm = TM(
            'map alt+left send_key ctrl+left',
            'map alt+u send_text all \\x15',
            'map alt+1>2 new_window',
            'map --new-mode mw kitty_mod+f7',
            'map --mode mw a new_window',
            active_window=popup,
        )
        self.ae(tm('alt+left', 'alt+u'), [True, True])
        self.ae(tm.actions, ['send_key ctrl+left', 'send_text all \\x15'])
        # the keys of a sequence started before the popup got the focus go to it
        popup.is_modal_popup = False
        self.ae(tm('alt+1'), [True])
        popup.is_modal_popup = True
        self.ae(tm('b'), [False])
        self.ae(len(popup.key_seqs), 1)
        af(tm.keyboard_mode_stack)
        # keyboard modes entered before the popup got the focus are ended
        popup.is_modal_popup = False
        self.ae(tm('ctrl+shift+f7'), [True])
        self.assertTrue(tm.keyboard_mode_stack)
        popup.is_modal_popup = True
        self.ae(tm('a'), [False])
        af(tm.actions)
        af(tm.keyboard_mode_stack)

    def test_copy_or_noop_passthrough(self):
        from kitty.boss import Boss
        from kitty.conf.utils import KeyAction

        class Window:
            def __init__(self, passthrough: bool):
                self.passthrough = passthrough
                self.calls = 0

            def copy_or_noop(self) -> bool:
                self.calls += 1
                return self.passthrough

        class TestBoss(Boss):
            window: Window

            @property
            def active_window(self):
                return self.window

            @property
            def active_tab(self):
                return None

        boss = TestBoss.__new__(TestBoss)
        boss.args = SimpleNamespace(debug_keyboard=False)
        boss.window_for_dispatch = None

        boss.window = Window(True)
        self.assertFalse(boss.dispatch_action(KeyAction('copy_or_noop')))
        self.ae(boss.window.calls, 1)

        boss.window = Window(False)
        self.assertTrue(boss.dispatch_action(KeyAction('copy_or_noop')))
        self.ae(boss.window.calls, 1)

    def test_match_physical_keys_removed(self):
        # match_physical_keys global option has been removed in favor of per-mapping --allow-fallback
        # Verify that get_shortcut does NOT match via alternate_key without per-mapping allow_fallback='ascii'
        from kitty.keys import get_shortcut
        from kitty.options.utils import KeyDefinition

        ctrl = defines.GLFW_MOD_CONTROL
        cyrillic_s = 0x441  # Cyrillic 'с'
        latin_c = ord('c')

        kd = KeyDefinition(definition='copy_to_clipboard')  # default allow_fallback='shifted'
        keymap = {defines.SingleKey(ctrl, False, latin_c): [kd]}

        # alternate_key should NOT match since default allow_fallback='shifted' (no 'ascii')
        ev = defines.KeyEvent(cyrillic_s, 0, latin_c, ctrl)
        self.assertIsNone(get_shortcut(keymap, ev))

        # direct key match still works
        ev = defines.KeyEvent(latin_c, 0, latin_c, ctrl)
        result = get_shortcut(keymap, ev)
        self.assertIsNotNone(result)
        self.assertIs(result[0], kd)

    def test_get_shortcut_per_mapping_fallback(self):
        from kitty.keys import get_shortcut
        from kitty.options.utils import KeyDefinition, KeyMapOptions, _convert_allow_fallback

        ctrl = defines.GLFW_MOD_CONTROL
        shift = defines.GLFW_MOD_SHIFT
        cyrillic_s = 0x441  # Cyrillic 'с' (on physical 'c' key in Russian layout)
        latin_c = ord('c')

        def make_kd(definition='test_action', allow_fallback='shifted'):
            opts = KeyMapOptions(allow_fallback=_convert_allow_fallback(allow_fallback))
            return KeyDefinition(definition=definition, options=opts)

        # non-ASCII key + alternate_key + allow_fallback includes ascii → match
        kd_ascii = make_kd('copy', allow_fallback='ascii,shifted')
        keymap = {defines.SingleKey(ctrl, False, latin_c): [kd_ascii]}
        ev = defines.KeyEvent(cyrillic_s, 0, latin_c, ctrl)
        result = get_shortcut(keymap, ev)
        self.assertIsNotNone(result)
        self.assertIs(result[0], kd_ascii)

        # sorting by fallback order
        kd1 = make_kd('ascii', allow_fallback='ascii,shifted')
        kd2 = make_kd('shifted', allow_fallback='shifted,ascii')
        keymap = {defines.SingleKey(ctrl, False, latin_c): [kd1, kd2]}
        ev = defines.KeyEvent(cyrillic_s, 0, latin_c, ctrl)
        result = get_shortcut(keymap, ev)
        self.assertEqual(result, [kd1, kd2])
        keymap = {defines.SingleKey(0, False, latin_c): [kd1, kd2]}
        ev = defines.KeyEvent(ord('C'), latin_c, 0, shift)
        result = get_shortcut(keymap, ev)
        self.assertEqual(result, [kd2, kd1])

        # non-ASCII key + alternate_key + allow_fallback='shifted' (no ascii) → no ascii match
        kd_shifted_only = make_kd('copy', allow_fallback='shifted')
        keymap = {defines.SingleKey(ctrl, False, latin_c): [kd_shifted_only]}
        ev = defines.KeyEvent(cyrillic_s, 0, latin_c, ctrl)
        self.assertIsNone(get_shortcut(keymap, ev))

        # shifted_key + allow_fallback='shifted' → match
        # When Shift+key pressed: key='C'(67), shifted_key='c'(99), lookup SingleKey(0, False, 'c')
        kd_shifted = make_kd('zoom', allow_fallback='shifted')
        keymap = {defines.SingleKey(0, False, latin_c): [kd_shifted]}
        ev = defines.KeyEvent(ord('C'), latin_c, 0, shift)
        result = get_shortcut(keymap, ev)
        self.assertIsNotNone(result)
        self.assertIs(result[0], kd_shifted)

        # shifted_key + allow_fallback='ascii' (no shifted) → no shifted match
        kd_ascii_only = make_kd('zoom', allow_fallback='ascii')
        keymap = {defines.SingleKey(0, False, latin_c): [kd_ascii_only]}
        ev = defines.KeyEvent(ord('C'), latin_c, 0, shift)
        self.assertIsNone(get_shortcut(keymap, ev))

        # allow_fallback='' (empty) → no fallback at all
        kd_none = make_kd('copy', allow_fallback='')
        keymap = {defines.SingleKey(ctrl, False, latin_c): [kd_none]}
        # ascii fallback blocked
        ev = defines.KeyEvent(cyrillic_s, 0, latin_c, ctrl)
        self.assertIsNone(get_shortcut(keymap, ev))
        # shifted fallback blocked
        ev = defines.KeyEvent(ord('C'), latin_c, 0, ctrl | shift)
        self.assertIsNone(get_shortcut(keymap, ev))

        # ASCII key (Dvorak) + alternate_key → no fallback (non-ASCII guard: key must be > 127)
        kd_dvorak = make_kd('test', allow_fallback='ascii,shifted')
        keymap = {defines.SingleKey(ctrl, False, latin_c): [kd_dvorak]}
        ev = defines.KeyEvent(ord('k'), 0, latin_c, ctrl)  # key='k' is ASCII
        self.assertIsNone(get_shortcut(keymap, ev))

        # functional key (PUA range 0xE000+) + alternate_key → no fallback (functional keys excluded)
        kd_functional = make_kd('escape_action', allow_fallback='ascii,shifted')
        keymap = {defines.SingleKey(ctrl, False, latin_c): [kd_functional]}
        ev = defines.KeyEvent(0xE000, 0, latin_c, ctrl)  # ESCAPE key (functional, PUA range)
        self.assertIsNone(get_shortcut(keymap, ev))

        # boundary: 0xDFFF (last codepoint before PUA) → should match via ascii fallback
        kd_boundary = make_kd('boundary_action', allow_fallback='ascii,shifted')
        keymap = {defines.SingleKey(ctrl, False, latin_c): [kd_boundary]}
        ev = defines.KeyEvent(0xDFFF, 0, latin_c, ctrl)
        self.assertIsNotNone(get_shortcut(keymap, ev))

        # boundary: 128 (first non-ASCII codepoint) → should match via ascii fallback
        ev = defines.KeyEvent(128, 0, latin_c, ctrl)
        self.assertIsNotNone(get_shortcut(keymap, ev))

        # direct key match takes priority over alternate_key fallback
        kd_direct = make_kd('direct_action', allow_fallback='ascii,shifted')
        kd_alt = make_kd('alt_action', allow_fallback='ascii,shifted')
        keymap = {
            defines.SingleKey(ctrl, False, cyrillic_s): [kd_direct],
            defines.SingleKey(ctrl, False, latin_c): [kd_alt],
        }
        ev = defines.KeyEvent(cyrillic_s, 0, latin_c, ctrl)
        result = get_shortcut(keymap, ev)
        self.assertIs(result[0], kd_direct)  # direct match, not ascii fallback

    def test_shortcut_matches_alternate_key(self):
        from kitty.keys import shortcut_matches

        ctrl = defines.GLFW_MOD_CONTROL
        cyrillic_s = 0x441  # Cyrillic 'с'
        latin_c = ord('c')

        s = defines.SingleKey(ctrl, False, latin_c)

        # non-ASCII key + alternate_key → match (unconditional with non-ASCII guard)
        ev = defines.KeyEvent(cyrillic_s, 0, latin_c, ctrl)
        self.assertTrue(shortcut_matches(s, ev))

        # ASCII key + alternate_key → no match (non-ASCII guard blocks it)
        ev = defines.KeyEvent(ord('k'), 0, latin_c, ctrl)
        self.assertFalse(shortcut_matches(s, ev))

        # direct key match still works
        ev = defines.KeyEvent(latin_c, 0, 0, ctrl)
        self.assertTrue(shortcut_matches(s, ev))

        # no alternate_key → no match
        ev = defines.KeyEvent(cyrillic_s, 0, 0, ctrl)
        self.assertFalse(shortcut_matches(s, ev))

        # mods mismatch → no match even with alternate_key
        ev = defines.KeyEvent(cyrillic_s, 0, latin_c, defines.GLFW_MOD_ALT)
        self.assertFalse(shortcut_matches(s, ev))

        # functional key (PUA range 0xE000+) + alternate_key → no match
        ev = defines.KeyEvent(0xE000, 0, latin_c, ctrl)  # ESCAPE key (functional)
        self.assertFalse(shortcut_matches(s, ev))

    def test_key_event_matches_alternate_key(self):
        from kitty.key_encoding import EventType, KeyEvent

        ctrl = 0x4  # CTRL modifier in kitty protocol encoding

        # non-ASCII key + alternate_key → match via alternate_key fallback
        ev = KeyEvent(type=EventType.PRESS, mods=ctrl, key='\u0441', alternate_key='c', ctrl=True)  # Cyrillic 'с'
        self.assertTrue(ev.matches('ctrl+c'))

        # direct key match still works
        ev = KeyEvent(type=EventType.PRESS, mods=ctrl, key='c', ctrl=True)
        self.assertTrue(ev.matches('ctrl+c'))

        # ASCII key + alternate_key → no match (non-ASCII guard: key must be non-ASCII)
        ev = KeyEvent(type=EventType.PRESS, mods=ctrl, key='k', alternate_key='c', ctrl=True)
        self.assertFalse(ev.matches('ctrl+c'))

        # no alternate_key → no match for non-ASCII key
        ev = KeyEvent(type=EventType.PRESS, mods=ctrl, key='\u0441', ctrl=True)  # Cyrillic 'с', no alternate_key
        self.assertFalse(ev.matches('ctrl+c'))

        # mods mismatch → no match even with alternate_key
        ev = KeyEvent(type=EventType.PRESS, mods=0x2, key='\u0441', alternate_key='c', alt=True)  # ALT, not CTRL
        self.assertFalse(ev.matches('ctrl+c'))

        # shifted_key still works alongside alternate_key
        ev = KeyEvent(type=EventType.PRESS, mods=0x1, key='C', shifted_key='c', shift=True)
        self.assertTrue(ev.matches('c'))

        # functional key name (multi-char key like "ENTER") → no alternate_key fallback (guard blocks it)
        ev = KeyEvent(type=EventType.PRESS, mods=ctrl, key='ENTER', alternate_key='c', ctrl=True)
        self.assertFalse(ev.matches('ctrl+c'))

        # functional key (single-char PUA 0xE000+) → no alternate_key fallback
        ev = KeyEvent(type=EventType.PRESS, mods=ctrl, key='\ue000', alternate_key='c', ctrl=True)
        self.assertFalse(ev.matches('ctrl+c'))

    def test_map_options_with_quote_keys(self):
        from kitty.options.utils import parse_map, parse_shortcut

        def t(spec, key, definition='', **options):
            kds = tuple(parse_map(spec))
            self.ae(len(kds), 1, spec)
            self.ae((kds[0].trigger, kds[0].definition), (parse_shortcut(key), definition), spec)
            self.ae({k: getattr(kds[0].options, k) for k in options}, options, spec)

        # Keys that are not valid shell words on their own
        for key in ("'", '"', '\\'):
            for prefix in ('', 'ctrl+'):
                k = prefix + key
                t(k, k)
                t(f'--mode m {k}', k, mode='m')
                t(f'--mode m {k} new_window', k, 'new_window', mode='m')
                t(f'--mode=m {k} launch "a b" c', k, 'launch "a b" c', mode='m')
                t(f'--when-focus-on "title:é b" --mode m {k} new_window', k, 'new_window', mode='m', when_focus_on='title:é b')
        # Malformed options are still an error
        for bad in ('--mode "m a new_window', '--mode="m a new_window', "--mode m --when-focus-on='x a new_window", '--mode \\'):
            with self.assertRaises(ValueError, msg=bad):
                tuple(parse_map(bad))

    def test_allow_fallback_parsing(self):
        from kitty.options.utils import parse_map

        def first_kd(val):
            return next(iter(parse_map(val)))

        # default: no --allow-fallback → allow_fallback='shifted'
        kd = first_kd('ctrl+c copy_to_clipboard')
        self.ae(kd.options.allow_fallback, (KeyFallbackType.shifted,))

        # --allow-fallback=shifted,ascii
        kd = first_kd('--allow-fallback=shifted,ascii ctrl+c copy_to_clipboard')
        self.assertIn(KeyFallbackType.shifted, kd.options.allow_fallback)
        self.assertIn(KeyFallbackType.alternate, kd.options.allow_fallback)

        # --allow-fallback=ascii (only ascii, no shifted)
        kd = first_kd('--allow-fallback=ascii ctrl+c copy_to_clipboard')
        self.ae(kd.options.allow_fallback, (KeyFallbackType.alternate,))
        self.assertNotIn(KeyFallbackType.shifted, kd.options.allow_fallback)

        # --allow-fallback=shifted (explicit, same as default)
        kd = first_kd('--allow-fallback=shifted ctrl+c copy_to_clipboard')
        self.ae(kd.options.allow_fallback, (KeyFallbackType.shifted,))

        # invalid value raises
        self.assertRaises(ValueError, first_kd, '--allow-fallback=bogus ctrl+c copy_to_clipboard')

        # order normalization: ascii,shifted → sorted as ascii,shifted
        kd = first_kd('--allow-fallback=ascii,shifted ctrl+c copy_to_clipboard')
        self.ae(kd.options.allow_fallback, (KeyFallbackType.alternate, KeyFallbackType.shifted))

        # --allow-fallback=none → empty string (no fallback)
        kd = first_kd('--allow-fallback=none ctrl+c copy_to_clipboard')
        self.ae(kd.options.allow_fallback, ())

        # combined with other options
        kd = first_kd('--when-focus-on 1 --allow-fallback=ascii ctrl+c copy_to_clipboard')
        self.ae(kd.options.allow_fallback, (KeyFallbackType.alternate,))
        self.ae(kd.options.when_focus_on, '1')
