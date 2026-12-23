#!/usr/bin/env python
# License: GPLv3 Copyright: 2026, Kovid Goyal <kovid at kovidgoyal.net>

from types import SimpleNamespace
from unittest.mock import patch

from kitty import domain_startup
from kitty.cli_stub import CLIOptions
from kitty.domain_connect import DomainInfo, GroupInfo, session_for_document
from kitty.domain_layout import OSWindowLayout
from kitty.domain_startup import Decision, Request, StartupConnect, What, decide, invalid_connect_args, take_request
from kitty.domains import DomainError
from kitty.session import PreReadSession

from .base import BaseTest

OURS, OTHER = 11, 12  # pids


def group(name: str, controlled_by: int = 0, uids: str = 'u') -> GroupInfo:
    return {
        'name': name,
        'controlled_by': controlled_by,
        'windows': [{'uid': f'{name}-{x}', 'title': x, 'argv': [], 'cwd': '', 'pid': 1} for x in uids],
    }


def domain(name: str, *groups: GroupInfo) -> DomainInfo:
    return {'address': f'local:{name}', 'groups': list(groups)}


class TestDomainStartup(BaseTest):
    def test_domain_startup_args(self):
        def args(*names, **kw):
            ans = CLIOptions()
            ans.__dict__.update({'connect': True, 'connect_type': 'auto', 'session': '', 'args': list(names)} | kw)
            for name in ('hold', 'exit_code_from_first_window', 'take_control', 'read_only'):
                ans.__dict__.setdefault(name, False)
            return ans

        for good in (
            args(), args('a'), args('a', 'b'), args(session='none'), args('a', connect_type='start-only'), args(connect=False),
            args(session='x'), args('a', session='x'), args(session='x', connect_type='resume-only'),
        ):  # fmt: skip
            self.ae(invalid_connect_args(good), '')
        for bad, q in (
            (args('a', session='x', connect_type='resume-only'), '--session'),
            (args('a', session='x', read_only=True), '--session'),
            (args(hold=True), '--hold'),
            (args(exit_code_from_first_window=True), '--exit-code-from-first-window'),
            (args('a', 'b', 'c'), 'a b c'),
            (args('a', '--session', 'x'), 'must come before'),
            (args(take_control=True, read_only=True), '--read-only'),
            (args(connect_type='start-only'), 'name of a domain'),
            (args('a', connect_type='start-only', read_only=True), '--read-only'),
            (args(connect=False, connect_type='resume-only'), 'with --connect'),
        ):
            self.assertIn(q, invalid_connect_args(bad))
        self.assertIsNone(take_request(args('prog', connect=False)))
        a = args('a', 'b')
        self.ae(take_request(a), Request('a', 'b'))
        self.ae(a.args, [])
        self.ae(take_request(args('a')), Request('a', None))
        self.ae(take_request(args()), Request(None, None))
        self.ae(take_request(args(read_only=True, connect_type='resume-only')), Request(None, None, False, True, 'resume-only'))

    @patch('kitty.domain_startup.os.getpid', lambda: OURS)
    def test_domain_startup_decision(self):
        self.set_options({'domain': {'work': 'local:w'}})

        def d(*domains, name=None, group=None, here=(), connect_type='auto', incomplete=False, **kw):
            ans = decide(Request(name, group, connect_type=connect_type, **kw), domains, lambda address: frozenset(here), incomplete)
            if ans.group_name is not None:
                return ans.what.name, ans.address[len('local:') :], ans.group_name
            if ans.what is What.choose:
                return ans.what.name, [(x['address'][len('local:') :], [s['name'] for s in x['groups']]) for x in ans.choices]
            return (ans.what.name, ans.address[len('local:') :], ans.group['name']) if ans.group else ans.what.name

        a, b, used = group('a'), group('b'), group('used', OTHER)
        # any domain
        self.ae(d(), 'nothing')
        self.ae(d(domain('w')), 'nothing')
        self.ae(d(domain('w', group('a', uids=''))), 'nothing')
        self.ae(d(domain('w', a)), ('open', 'w', 'a'))
        self.ae(d(domain('w', group('a', OURS))), ('open', 'w', 'a'))
        self.ae(d(domain('w', used)), 'nothing')
        self.ae(d(domain('w', used), domain('x', a)), ('open', 'x', 'a'))
        self.ae(d(domain('w', a, b)), ('choose', [('w', ['a', 'b'])]))
        self.ae(d(domain('w', a), domain('x', b, used)), ('choose', [('w', ['a']), ('x', ['b', 'used'])]))
        # those that are open here are not considered
        self.ae(d(domain('w', a), here=('a-u',)), 'nothing')
        self.ae(d(domain('w', a, b), here=('a-u',)), ('open', 'w', 'b'))
        self.ae(d(domain('w', group('a', OURS, 'uv')), here=('a-u',)), ('open', 'w', 'a'))
        # a particular domain
        for name in ('work', 'local:w'):
            self.ae(d(domain('w', a), domain('x', b), name=name), ('open', 'w', 'a'))
        self.ae(d(domain('x', b), name='work'), ('start', 'w', 'default'))
        self.ae(d(domain('x', b), name='work', group='g'), ('start', 'w', 'g'))
        self.ae(d(name='work', incomplete=True), ('connect', 'w', 'default'))
        self.ae(d(name='work', connect_type='resume-only'), 'nothing')
        self.ae(d(name='work', read_only=True), 'nothing')
        # used by another kitty, so it is viewed, which needs the features of the daemon
        self.ae(d(domain('w', used), name='work'), ('connect', 'w', 'used'))
        self.ae(d(domain('w', used), name='work', take_control=True), ('open', 'w', 'used'))
        self.ae(d(domain('w', used, group('used2', OTHER)), name='work'), ('choose', [('w', ['used', 'used2'])]))
        self.ae(d(domain('w', a, b), name='work'), ('choose', [('w', ['a', 'b'])]))
        self.ae(d(domain('w', a, used), name='work'), ('open', 'w', 'a'))
        self.ae(d(domain('w', a), name='work', here=('a-u',)), ('open', 'w', 'a'))
        self.ae(d(domain('w', used), name='work', here=('used-u',)), ('open', 'w', 'used'))
        self.ae(d(domain('w', a, b), name='work', here=('a-u', 'b-u')), ('open', 'w', 'a'))
        # a particular group
        self.ae(d(domain('w', a, b), name='work', group='b'), ('open', 'w', 'b'))
        self.ae(d(domain('w', a, used), name='work', group='used'), ('connect', 'w', 'used'))
        self.ae(d(domain('w', a), name='work', group='b'), ('start', 'w', 'b'))
        self.ae(d(domain('w', a), name='work', group='b', connect_type='resume-only'), 'nothing')
        # always starting a new shell
        self.ae(d(domain('w', a), name='work', connect_type='start-only'), ('start', 'w', 'default'))
        self.ae(d(domain('w', a, used), name='work', group='a', connect_type='start-only'), ('start', 'w', 'a'))
        self.ae(d(domain('w', used), name='work', group='used', connect_type='start-only'), ('connect', 'w', 'used'))
        self.ae(d(domain('w', used), name='work', group='used', connect_type='start-only', take_control=True), ('start', 'w', 'used'))
        # when the user does not have to be asked
        for r in (Request(None, None, take_control=True), Request('work', None, read_only=True)):
            self.ae(decide(r, (domain('w', used),)).what, What.open)
            self.ae(decide(r, (domain('w', a, used),)).what, What.choose)
        # on other computers
        remembered: DomainInfo = {'address': 'ssh://h', 'groups': [], 'is_remembered': True}
        for others in ((), (domain('w', a),), (domain('w', used),)):
            ans = decide(Request(None, None), (*others, remembered))
            self.ae((ans.what, ans.choices[-1]), (What.choose, remembered))
        self.ae(decide(Request(None, None), (remembered,), lambda address: frozenset({'open'})).what, What.nothing)
        for connect_type in ('auto', 'resume-only', 'start-only'):
            self.ae(decide(Request('ssh://h/', 'x', connect_type=connect_type), (remembered,)), Decision(What.connect, 'ssh://h', group_name='x'))
        self.ae(decide(Request('local:w', None), (remembered,)).what, What.start)
        # a particular domain
        self.ae(d(domain('w', a), name='nope'), 'problem')
        self.ae(d(domain('w', a), name='nope:x'), 'problem')

    def test_domain_startup_questions(self):
        self.set_options()
        events: list[object] = []
        questions = []
        window_id_map = {}
        broken = False

        class TestStartupConnect(StartupConnect):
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

        def act(decision, answer=None, name='w', close=False, connect_type='resume-only'):
            del events[:], questions[:]
            window_id_map.clear()
            boss.os_window_death_actions[7] = lambda: None
            TestStartupConnect(boss, Request(name, None, connect_type=connect_type), add_os_window, start_normally).act(decision)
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
        choose = Decision(What.choose, choices=(domain('w', group('a'), group('b')),))
        self.ae(act(choose, None), ['placeholder', 'normal', 'closed'])
        broken = True
        self.ae(act(choose, None), ['placeholder', 'normal', 'plain', 'bad', 'closed'])
        self.ae(act(nothing, name=None), ['normal', 'plain', 'bad'])
        # the connector reports to the user in the same way and does not start a program when only resuming
        r = TestStartupConnect(boss, Request('w', None, connect_type='resume-only'), add_os_window, start_normally)
        r.ensure_placeholder()
        c = domain_startup.StartupConnector(r, domain_startup.Target('local:w', 'a'))
        del questions[:]
        c.failed(DomainError('failed', 'gone'))
        c.start_shell('a')
        self.assertIn('gone', questions[0][0])
        self.assertIn('Nothing is running in local:w a,', questions[1][0])
        # otherwise a shell is started, in the directory of the command line for domains on this computer
        started = []
        tab = SimpleNamespace(new_window=lambda **kw: started.append((kw['domain'], kw['domain_window'].group, kw['cwd'])))
        boss.os_window_map = {1: SimpleNamespace(os_window_id=1, wm_class='', wm_name='', new_tab=lambda **kw: tab)}
        opened = []
        for address in ('local:w', 'ssh://h'):
            r = TestStartupConnect(boss, Request(address, None), add_os_window, start_normally, opened.extend, directory='/d')
            r.act(Decision(What.start, address, group_name='g'))
        self.ae(started, [('local:w', 'g', '/d'), ('ssh://h', 'g', None)])
        self.ae(opened, [1, 1])

    def test_domain_startup_session(self):
        self.set_options()
        events: list[object] = []
        args = CLIOptions()
        tm = SimpleNamespace(os_window_id=1, wm_class='', wm_name='', new_tab=lambda **kw: SimpleNamespace(new_window=lambda **kw: events.append('shell')))
        boss = SimpleNamespace(window_id_map={}, os_window_map={1: tm}, add_os_window=None, choose=lambda msg, *a, **kw: events.append(msg))

        def add_os_window(session):
            events.append([w.launch_spec.opts.domain for t in session.tabs for w in t.windows] if session.tabs else 'plain')
            return 1

        class TestStartupConnect(StartupConnect):
            def ensure_placeholder(self):
                self.placeholder = boss.window_id_map[1] = SimpleNamespace(id=1)
                return self.placeholder

            def close_placeholder(self):
                pass

        def connector(name='local:w', session='launch\nnew_os_window\nlaunch', **kw):
            del events[:]
            args.session = PreReadSession(session, {}, 's', '')
            startup = TestStartupConnect(boss, Request(name, None, **kw), add_os_window, lambda: events.append(args.session), args=args)
            return domain_startup.StartupConnector(startup, domain_startup.Target('local:w', 'g'))

        connector().start_shell('g')
        self.ae(events, [['local:w'], ['local:w']])
        # without the name of a domain the session is for starting normally
        connector(None).start_shell('g')
        self.ae(events, ['plain', 'shell'])
        c = connector(None)
        c.startup.start_normally_instead()
        self.ae(events, [args.session])
        self.assertTrue(args.session)
        # and otherwise it is not run outside the domain
        c = connector()
        c.startup.start_normally_instead()
        self.ae(events, [''])
        # no shell is started when the session is broken, as it would then never be used
        connector(session='bad').start_shell('g')
        self.ae(len(events), 1)
        self.assertIn('bad', events[0])

    def test_domain_startup_os_window(self):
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
