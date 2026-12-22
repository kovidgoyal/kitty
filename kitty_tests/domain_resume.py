#!/usr/bin/env python
# License: GPLv3 Copyright: 2026, Kovid Goyal <kovid at kovidgoyal.net>

from types import SimpleNamespace
from unittest.mock import patch

from kitty import domain_resume
from kitty.cli_stub import CLIOptions
from kitty.domain_connect import DomainInfo, SessionInfo, session_for_document
from kitty.domain_layout import OSWindowLayout
from kitty.domain_resume import Decision, Request, Resume, What, decide, invalid_resume_args, take_request
from kitty.domains import DomainError

from .base import BaseTest

OURS, OTHER = 11, 12  # pids


def session(name: str, controlled_by: int = 0, uids: str = 'u') -> SessionInfo:
    return {
        'name': name,
        'controlled_by': controlled_by,
        'windows': [{'uid': f'{name}-{x}', 'title': x, 'argv': [], 'cwd': '', 'pid': 1} for x in uids],
    }


def domain(name: str, *sessions: SessionInfo) -> DomainInfo:
    return {'address': f'local:{name}', 'sessions': list(sessions)}


class TestDomainResume(BaseTest):
    def test_domain_resume_args(self):
        def args(*names, **kw):
            ans = CLIOptions()
            ans.__dict__.update({'resume': True, 'session': '', 'args': list(names)} | kw)
            for name in ('hold', 'exit_code_from_first_window', 'take_control', 'read_only'):
                ans.__dict__.setdefault(name, False)
            return ans

        for good in (args(), args('a'), args('a', 'b'), args(session='none')):
            self.ae(invalid_resume_args(good), '')
        for bad, q in (
            (args(session='x'), '--session'),
            (args(hold=True), '--hold'),
            (args(exit_code_from_first_window=True), '--exit-code-from-first-window'),
            (args('a', 'b', 'c'), 'a b c'),
            (args(take_control=True, read_only=True), '--read-only'),
        ):
            self.assertIn(q, invalid_resume_args(bad))
        self.assertIsNone(take_request(args('prog', resume=False)))
        a = args('a', 'b')
        self.ae(take_request(a), Request('a', 'b'))
        self.ae(a.args, [])
        self.ae(take_request(args('a')), Request('a', None))
        self.ae(take_request(args()), Request(None, None))
        self.ae(take_request(args(read_only=True)), Request(None, None, False, True))

    @patch('kitty.domain_resume.os.getpid', lambda: OURS)
    def test_domain_resume_decision(self):
        self.set_options({'domain': {'work': 'local:w'}})

        def d(*domains, name=None, session=None, here=()):
            ans = decide(Request(name, session), domains, lambda address: frozenset(here))
            if ans.what is What.choose:
                return ans.what.name, [(x['address'][len('local:') :], [s['name'] for s in x['sessions']]) for x in ans.choices]
            return (ans.what.name, ans.address[len('local:') :], ans.session['name']) if ans.session else ans.what.name

        a, b, used = session('a'), session('b'), session('used', OTHER)
        # any domain
        self.ae(d(), 'nothing')
        self.ae(d(domain('w')), 'nothing')
        self.ae(d(domain('w', session('a', uids=''))), 'nothing')
        self.ae(d(domain('w', a)), ('open', 'w', 'a'))
        self.ae(d(domain('w', session('a', OURS))), ('open', 'w', 'a'))
        self.ae(d(domain('w', used)), 'nothing')
        self.ae(d(domain('w', used), domain('x', a)), ('open', 'x', 'a'))
        self.ae(d(domain('w', a, b)), ('choose', [('w', ['a', 'b'])]))
        self.ae(d(domain('w', a), domain('x', b, used)), ('choose', [('w', ['a']), ('x', ['b', 'used'])]))
        # those that are open here are not considered
        self.ae(d(domain('w', a), here=('a-u',)), 'nothing')
        self.ae(d(domain('w', a, b), here=('a-u',)), ('open', 'w', 'b'))
        self.ae(d(domain('w', session('a', OURS, 'uv')), here=('a-u',)), ('open', 'w', 'a'))
        # a particular domain
        for name in ('work', 'local:w'):
            self.ae(d(domain('w', a), domain('x', b), name=name), ('open', 'w', 'a'))
        self.ae(d(domain('x', b), name='work'), 'nothing')
        self.ae(d(domain('w', used), name='work'), ('confirm', 'w', 'used'))
        self.ae(d(domain('w', used, session('used2', OTHER)), name='work'), ('choose', [('w', ['used', 'used2'])]))
        self.ae(d(domain('w', a, b), name='work'), ('choose', [('w', ['a', 'b'])]))
        self.ae(d(domain('w', a, used), name='work'), ('open', 'w', 'a'))
        self.ae(d(domain('w', a), name='work', here=('a-u',)), ('open', 'w', 'a'))
        self.ae(d(domain('w', used), name='work', here=('used-u',)), ('open', 'w', 'used'))
        self.ae(d(domain('w', a, b), name='work', here=('a-u', 'b-u')), ('open', 'w', 'a'))
        # a particular session
        self.ae(d(domain('w', a, b), name='work', session='b'), ('open', 'w', 'b'))
        self.ae(d(domain('w', a, used), name='work', session='used'), ('confirm', 'w', 'used'))
        self.ae(d(domain('w', a), name='work', session='b'), 'nothing')
        # when the user does not have to be asked
        for r in (Request(None, None, take_control=True), Request('work', None, read_only=True)):
            self.ae(decide(r, (domain('w', used),)).what, What.open)
            self.ae(decide(r, (domain('w', a, used),)).what, What.choose)
        # on other computers
        remembered: DomainInfo = {'address': 'ssh://h', 'sessions': [], 'is_remembered': True}
        for others in ((), (domain('w', a),), (domain('w', used),)):
            ans = decide(Request(None, None), (*others, remembered))
            self.ae((ans.what, ans.choices[-1]), (What.choose, remembered))
        self.ae(decide(Request(None, None), (remembered,), lambda address: frozenset({'open'})).what, What.nothing)
        self.ae(decide(Request('ssh://h/', 'x'), (remembered,)), Decision(What.connect, 'ssh://h'))
        self.ae(decide(Request('local:w', None), (remembered,)).what, What.nothing)
        # a particular domain
        self.ae(d(domain('w', a), name='nope'), 'problem')
        self.ae(d(domain('w', a), name='nope:x'), 'problem')

    def test_domain_resume_questions(self):
        self.set_options()
        events: list[object] = []
        questions = []
        window_id_map = {}
        broken = False

        class TestResume(Resume):
            def ensure_placeholder(self):
                if self.placeholder is None:
                    events.append('placeholder')
                    self.placeholder = window_id_map[1] = SimpleNamespace(id=1, os_window_id=7)
                return self.placeholder

            def start(self):
                events.append('retry')

        def start_normally():
            events.append('normal')
            if broken:
                raise ValueError('bad')

        def ask(text, callback, *a, window=None, **kw):
            self.assertIs(window, window_id_map[1])
            questions.append((text, callback))

        boss = SimpleNamespace(
            window_id_map=window_id_map,
            os_window_death_actions={},
            choose=ask,
            choose_entry=lambda title, entries, callback, window=None: ask(title, callback, window=window),
            mark_window_for_close=lambda w: (events.append('closed'), window_id_map.pop(w.id)),
            add_os_window=lambda session: 1,
            show_error=lambda title, msg: events.append(msg),
            domains=SimpleNamespace(get=lambda address: SimpleNamespace(children=())),
        )

        def add_os_window(session):
            events.append('plain')
            return 1

        def act(decision, answer=None, name='w', close=False):
            del events[:], questions[:]
            window_id_map.clear()
            boss.os_window_death_actions[7] = lambda: None
            TestResume(boss, Request(name, None), add_os_window, start_normally).act(decision)
            if close:
                window_id_map.clear()
            if questions:
                questions[0][1](answer)
            self.ae(7 in boss.os_window_death_actions, 'closed' not in events)
            return events

        nothing = Decision(What.nothing)
        self.ae(act(nothing, name=None), ['normal'])
        self.ae(act(nothing, 's'), ['placeholder', 'normal', 'closed'])
        self.assertIn('Nothing is running in w,', questions[0][0])
        self.ae(act(nothing, 'r'), ['placeholder', 'retry'])
        # the window is closed instead of answering
        self.ae(act(nothing, 's', close=True), ['placeholder'])
        self.ae(act(nothing, 'r', close=True), ['placeholder'])
        self.ae(act(Decision(What.problem, problem='some\x1b problem'), 's'), ['placeholder', 'normal', 'closed'])
        self.ae(questions[0][0], 'some problem')
        choose = Decision(What.choose, choices=(domain('w', session('a'), session('b')),))
        self.ae(act(choose, None), ['placeholder', 'normal', 'closed'])
        broken = True
        self.ae(act(choose, None), ['placeholder', 'normal', 'plain', 'bad', 'closed'])
        self.ae(act(nothing, name=None), ['normal', 'plain', 'bad'])
        # the connector reports to the user in the same way and never starts a program
        r = TestResume(boss, Request('w', None), add_os_window, start_normally)
        r.ensure_placeholder()
        c = domain_resume.ResumeConnector(r, domain_resume.Target('local:w', 'a'))
        del questions[:]
        c.failed(DomainError('failed', 'gone'))
        c.start_shell('a')
        self.assertIn('gone', questions[0][0])
        self.assertIn('Nothing is running in local:w a,', questions[1][0])

    def test_domain_resume_os_window(self):
        doc: OSWindowLayout = {
            'version': 1, 'wm_class': 'kitty', 'wm_name': 'x', 'active_tab': 0, 'tabs': [], 'groups': [],
            'geometry': {'width': 30, 'height': 20, 'state': 'maximized', 'x': 1, 'y': 2},
        }  # fmt: skip
        with patch('kitty.domain_connect.is_wayland', return_value=False):
            s = session_for_document(doc)
        # the default class is left out so that --class works
        self.ae((s.os_window_class, s.os_window_name, s.os_window_state, s.os_window_position), (None, 'x', 'maximized', (1, 2)))
        assert s.os_window_size is not None
        self.ae((s.os_window_size.width.size, s.os_window_size.height.size), (30, 20))
        with patch('kitty.domain_connect.is_wayland', return_value=True):
            self.assertIsNone(session_for_document(doc).os_window_position)
