#!/usr/bin/env python
# License: GPLv3 Copyright: 2022, Kovid Goyal <kovid at kovidgoyal.net>


from .base import BaseTest


class TestSQP(BaseTest):
    def test_search_query_parser(self):
        from kitty.search_query_parser import ParseException, search

        locations = 'id'
        universal_set = {1, 2, 3, 4, 5}

        def get_matches(location, query, candidates):
            return {x for x in candidates if query == str(x)}

        def t(q, expected=set()):
            actual = search(q, locations, universal_set, get_matches)
            self.ae(actual, expected)

        t('id:1', {1})
        t('id:"1"', {1})
        t('id:1 and id:1', {1})
        t('id:1 or id:2', {1, 2})
        t('id:1 and id:2')
        t('not id:1', universal_set - {1})
        t('(id:1 or id:2) and id:1', {1})
        self.assertRaises(ParseException, t, '1')
        self.assertRaises(ParseException, t, '"id:1"')

    def test_search_query_lexing(self):
        import re

        from kitty.search_query_parser import ParseException, Parser, Token, TokenType, build_tree, lex_scanner

        # Capturing groups in a re.Scanner lexicon break the mapping from
        # matched group to lexicon entry and are rejected outright by
        # Python 3.15, see https://github.com/python/cpython/issues/140797
        for pattern, _action in lex_scanner().__self__.lexicon:
            self.ae(re.compile(pattern).groups, 0, f'The lexicon pattern {pattern!r} uses a capturing group')

        # A backslash escaped quote must not terminate a quoted word. The
        # parser escapes these before lexing, so test the lexer directly too.
        self.ae(lex_scanner()(r'"a\"b" c'), ([Token(TokenType.QUOTED_WORD, r'a\"b'), Token(TokenType.WORD, 'c')], ''))

        p = Parser(allow_no_location=True)

        def t(q, *expected):
            self.ae(tuple(p.tokenize(q)), expected)

        opcode, word, quoted = TokenType.OPCODE, TokenType.WORD, TokenType.QUOTED_WORD
        t('id:1', (word, 'id:1'))
        t('id:"1"', (word, 'id:'), (quoted, '1'))
        t('""', (quoted, ''))
        t('"a b"', (quoted, 'a b'))
        t('"a\nb"', (quoted, 'a\nb'))
        t('"a(b)"', (quoted, 'a(b)'))
        t(r'"a\"b"', (quoted, 'a"b'))
        t(r'"a\\b"', (quoted, 'a\\b'))
        t(r'\"a\"', (word, '"a"'))
        t('(a or "b c")', (opcode, '('), (word, 'a'), (word, 'or'), (quoted, 'b c'), (opcode, ')'))
        self.assertRaises(ParseException, p.tokenize, '"unterminated')

        tree = build_tree(r'id:"a\"b" and id:"c d"', 'id')
        self.ae([(n.location, n.query) for n in tree.iter_token_nodes()], [('id', 'a"b'), ('id', 'c d')])

    def test_search_query_quoted_tokens(self):
        from kitty.search_query_parser import AndNode, NotNode, OrNode, ParseException, TokenNode, build_tree

        # A quoted word after a field that already has a value must not replace it
        for q in ('id:1 "2"', 'title:foo "bar"', 'title:foo""', 'id:1"foo"', 'env:FOO="bar"', 'env:FOO=""', 'title:a: "b"', 'title:"a" "b"'):
            self.assertRaises(ParseException, build_tree, q, ('id', 'title', 'env'), False)

        # Space after a bare field prefix is still accepted for field:"value", and quoted env values still work
        for q, expected in (('title: "foo"', ('title', 'foo')), ('env:"FOO=bar"', ('env', 'FOO=bar'))):
            tree = build_tree(q, ('title', 'env'), False)
            self.ae(isinstance(tree, TokenNode), True)
            self.ae((tree.location, tree.query), expected)

        # With allow_no_location=True, a following quoted word is an implicit AND term
        for q, expected in (
            ('id:1 "2"', [('id', '1'), ('all', '2')]),
            ('title:foo "bar"', [('title', 'foo'), ('all', 'bar')]),
            ('title:foo ""', [('title', 'foo'), ('all', '')]),
            ('title:a: "b"', [('title', 'a:'), ('all', 'b')]),
        ):
            tree = build_tree(q, ('id', 'title'), True)
            self.ae(isinstance(tree, AndNode), True)
            self.ae([(n.location, n.query) for n in tree.iter_token_nodes()], expected)

        # Quoted operator names must be parsed as literal words, not boolean operators
        for q, expected in (
            ('"not" foo', [('all', 'not'), ('all', 'foo')]),
            ('foo "and" bar', [('all', 'foo'), ('all', 'and'), ('all', 'bar')]),
            ('foo "or" bar', [('all', 'foo'), ('all', 'or'), ('all', 'bar')]),
            ('id:1 and "not"', [('id', '1'), ('all', 'not')]),
            ('title:"or" "and"', [('title', 'or'), ('all', 'and')]),
            ('title:foo "or" bar', [('title', 'foo'), ('all', 'or'), ('all', 'bar')]),
        ):
            tree = build_tree(q, ('id', 'title'), True)
            self.ae(isinstance(tree, NotNode), False)
            self.ae([(n.location, n.query) for n in tree.iter_token_nodes()], expected)

        # Verify actual boolean structure for quoted "or" (not an OrNode)
        or_tree = build_tree('foo "or" bar', ('id', 'title'), True)
        self.ae(isinstance(or_tree, AndNode), True)
        self.ae(isinstance(or_tree, OrNode), False)
        self.ae(isinstance(or_tree.rhs, AndNode), True)
        self.ae([(n.location, n.query) for n in or_tree.iter_token_nodes()], [('all', 'foo'), ('all', 'or'), ('all', 'bar')])

        # Quoted "or" / "and" / "not" with allow_no_location=False must fail as missing location
        for q in ('id:1 "or" id:2', 'id:1 "and" id:2', 'id:1 "not" id:2', '"not" id:1'):
            self.assertRaises(ParseException, build_tree, q, ('id',), False)
