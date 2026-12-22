#!/usr/bin/env python
# License: GPLv3 Copyright: 2026, Kovid Goyal <kovid at kovidgoyal.net>

# kitty --resume, both when kitty is starting and when it is already running, with --single-instance

import os
from collections.abc import Callable, Sequence
from enum import Enum, auto
from functools import partial
from gettext import gettext as _
from typing import NamedTuple

from .cli_stub import CLIOptions
from .domain_connect import (
    Connector,
    DomainInfo,
    Listing,
    SessionInfo,
    Target,
    choose_target,
    display_name_of_session,
    is_available,
    is_controlled_here,
    printable,
    session_for_document,
)
from .domain_layout import arrange_windows
from .domains import DomainError, address_of_domain, display_name_of_domain, is_remote_domain
from .fast_data_types import get_options
from .session import Session, create_sessions
from .tabs import SpecialWindow, TabManager
from .typing_compat import BossType
from .utils import log_error
from .window import Window

LIST_TIMEOUT = 5.0  # seconds, for all domains on this computer to answer when kitty is starting
UidsOpenHere = Callable[[str], frozenset[str]]


def invalid_resume_args(args: CLIOptions) -> str:
    """Why the command line cannot be used with --resume, empty if it can"""
    for name, used in (
        ('--session', args.session and args.session != 'none'),
        ('--hold', args.hold),
        ('--exit-code-from-first-window', args.exit_code_from_first_window),
    ):
        if used:
            return _('--resume cannot be used with {}').format(name)
    if args.take_control and args.read_only:
        return _('--take-control and --read-only cannot be used together')
    if len(args.args) > 2:
        return _('--resume can be followed by at most the name of a domain and of a session in it, not: {}').format(' '.join(args.args))
    return ''


class Request(NamedTuple):
    """What the user asked for, the domain and session are None if not specified"""

    domain: str | None
    session: str | None
    take_control: bool = False
    read_only: bool = False

    @property
    def needs_no_confirmation(self) -> bool:
        return self.take_control or self.read_only


def take_request(args: CLIOptions) -> Request | None:
    if not getattr(args, 'resume', False):  # it is not present for panels
        return None
    names = list(args.args)
    # so that they are not used as a program to run
    args.args = []
    return Request(names[0] if names else None, names[1] if len(names) > 1 else None, args.take_control, args.read_only)


class What(Enum):
    nothing = auto()  # there is nothing to resume
    open = auto()  # open the windows of the session, or focus them if they are open already
    choose = auto()  # let the user choose from the listed domains
    connect = auto()  # connect to a domain on another computer, as what is running there is not known
    confirm = auto()  # ask whether to take control of the session
    problem = auto()


class Decision(NamedTuple):
    what: What
    address: str = ''
    session: SessionInfo | None = None
    choices: tuple[DomainInfo, ...] = ()
    problem: str = ''


def decide(request: Request, domains: Sequence[DomainInfo], uids_open_here: UidsOpenHere = lambda address: frozenset()) -> Decision:
    address: str | None = None
    if request.domain is not None:
        try:
            address = address_of_domain(request.domain)
        except ValueError as err:
            return Decision(What.problem, problem=str(err))
        if is_remote_domain(address):
            return Decision(What.connect, address)

    def is_open_here(address: str, s: SessionInfo) -> bool:
        uids = uids_open_here(address)
        return all(w['uid'] in uids for w in s['windows'])

    def can_open(address: str, s: SessionInfo) -> bool:
        return request.needs_no_confirmation or is_available(address, s)

    found = [(d, s) for d in domains if address in (None, d['address']) for s in d['sessions'] if s['windows'] and request.session in (None, s['name'])]
    if address is not None and len(found) == 1:
        d, s = found[0]
        return Decision(What.open if can_open(address, s) or is_open_here(d['address'], s) else What.confirm, d['address'], s)
    if address is not None and found and all(is_open_here(d['address'], s) for d, s in found):
        d, s = found[0]
        return Decision(What.open, d['address'], s)
    found = [(d, s) for d, s in found if not is_open_here(d['address'], s)]
    detached = [(d, s) for d, s in found if can_open(d['address'], s)]
    remembered = [d for d in domains if address is None and d.get('is_remembered') and not uids_open_here(d['address'])]
    if len(detached) == 1 and not remembered:
        d, s = detached[0]
        return Decision(What.open, d['address'], s)
    if not detached and not remembered and address is None:
        return Decision(What.nothing)
    choices: dict[str, DomainInfo] = {}
    for d, s in found:
        choices.setdefault(d['address'], {'address': d['address'], 'sessions': []})['sessions'].append(s)
    choices.update((d['address'], d) for d in remembered)
    return Decision(What.choose, choices=tuple(choices.values())) if choices else Decision(What.nothing)


def documents_of(s: SessionInfo) -> list[str]:
    return [x['layout'] for x in s.get('layouts') or ()]


class ResumeConnector(Connector):
    def __init__(self, resume: 'Resume', target: Target) -> None:
        super().__init__(resume.boss, target, resume.request.take_control, resume.request.read_only)
        self.resume = resume
        self.add_os_window = resume.add_os_window
        self.activation_token = resume.activation_token
        self.window = resume.placeholder

    def failed(self, err: DomainError) -> None:
        self.resume.ask_what_to_do(_('Failed to connect to the domain: {0}\n{1}').format(printable(display_name_of_domain(self.address)), printable(str(err))))

    def cancelled(self) -> None:
        self.resume.start_normally_instead()

    def start_shell(self, session_name: str) -> None:
        # programs are never started when resuming
        self.resume.ask_what_to_do(nothing_running(display_name_of_session(self.address, session_name)))

    def open(self, session: SessionInfo, documents: Sequence[str]) -> list[int]:
        ans = super().open(session, documents)
        self.resume.finished(ans)
        return ans


def nothing_running(name: str) -> str:
    return _('Nothing is running in {}, so there is nothing to resume.').format(printable(name))


class Resume:
    def __init__(
        self,
        boss: BossType,
        request: Request,
        add_os_window: Callable[[Session], int],
        start_normally: Callable[[], None],
        on_resumed: Callable[[list[int]], None] = lambda os_window_ids: None,
        activation_token: str = '',
    ) -> None:
        self.boss, self.request = boss, request
        self.add_os_window, self.start_normally, self.on_resumed = add_os_window, start_normally, on_resumed
        self.activation_token = activation_token
        # The window over which questions are asked, when there are no other windows to use
        self.placeholder: Window | None = None

    # Finding out what to do {{{
    def start(self) -> None:
        try:
            listing = Listing(with_layouts=True)
        except OSError as err:
            self.listed([], f'Failed to list the running domains with error: {err}')
            return
        listing.when_finished(self.boss, self.listed)

    def listed(self, domains: list[DomainInfo], error: str) -> None:
        if error:
            log_error(error)
        self.act(decide(self.request, domains, self.uids_open_here))

    def uids_open_here(self, address: str) -> frozenset[str]:
        return frozenset(c.uid for c in self.boss.domains.get(address).children if c.uid)

    # }}}

    def act(self, d: Decision) -> None:
        match d.what:
            case What.problem:
                self.ask_what_to_do(printable(d.problem))
            case What.nothing:
                if self.request.domain is None:
                    self.start_normally_instead()
                else:
                    name = ' '.join(filter(None, (self.request.domain, self.request.session)))
                    self.ask_what_to_do(nothing_running(name))
            case What.open if d.session is not None:
                self.open(d.address, d.session)
            case What.connect:
                self.ensure_placeholder()
                self.connect(Target(d.address, self.request.session))
            case What.confirm if d.session is not None:
                self.ensure_placeholder()
                ResumeConnector(self, Target(d.address, d.session['name'])).start()
            case What.choose:
                choose_target(
                    self.boss,
                    d.choices,
                    lambda target: self.if_still_wanted(partial(self.connect, target)),
                    window=self.ensure_placeholder(),
                    on_cancel=self.start_normally_instead,
                )

    def open(self, address: str, session: SessionInfo) -> None:
        c = ResumeConnector(self, Target(address, session['name']))
        # when it is our pid, the windows were detached very recently
        c.take_control = c.take_control or is_controlled_here(address, session)
        c.open(session, documents_of(session))

    def connect(self, target: Target) -> None:
        ResumeConnector(self, target).start()

    # Asking the user {{{
    def ensure_placeholder(self) -> Window:
        if self.placeholder is None or self.placeholder.id not in self.boss.window_id_map:
            (session,) = create_sessions(get_options(), special_window=SpecialWindow(['cat'], override_title=_('Resume')))
            tm: TabManager = self.boss.os_window_map[self.add_os_window(session)]
            self.placeholder = tm.active_window
            assert self.placeholder is not None
        return self.placeholder

    def if_still_wanted(self, action: Callable[[], None]) -> None:
        # the user can close the OS window instead of answering
        if self.placeholder is not None and self.placeholder.id in self.boss.window_id_map:
            action()

    def ask_what_to_do(self, problem: str) -> None:
        def on_choice(choice: str) -> None:
            self.if_still_wanted(self.start if choice == 'r' else self.start_normally_instead)

        self.boss.choose(problem, on_choice, 'r:Retry', 's:Start kitty normally', default='r', window=self.ensure_placeholder(), title=_('Cannot resume'))

    def start_normally_instead(self) -> None:
        if self.placeholder is not None and self.placeholder.id not in self.boss.window_id_map:
            return  # closed by the user
        try:
            self.start_normally()
        except Exception as err:
            # for example, an invalid startup_session
            for session in create_sessions(get_options()):
                self.add_os_window(session)
            self.boss.show_error(_('Failed to start normally'), str(err))
        self.close_placeholder()

    def close_placeholder(self) -> None:
        w, self.placeholder = self.placeholder, None
        if w is not None and w.id in self.boss.window_id_map:
            # its closing is not of interest to whoever ran kitty
            self.boss.os_window_death_actions.pop(w.os_window_id, None)
            self.boss.mark_window_for_close(w)

    # }}}

    def finished(self, os_window_ids: list[int]) -> None:
        self.on_resumed(os_window_ids)
        self.close_placeholder()


class ResumeAtStartup:
    """Used before there are any windows, so that the first one can be created with the right size"""

    def __init__(self, request: Request) -> None:
        self.request = request
        self.listing: Listing | None = None
        self.error = ''
        try:
            self.listing = Listing(with_layouts=True)
        except OSError as err:
            self.error = f'Failed to list the running domains with error: {err}'
        self.decision = Decision(What.nothing)

    def list_domains(self) -> list[DomainInfo]:
        domains: list[DomainInfo] = []
        if self.listing is not None:
            domains, self.error = self.listing.wait(LIST_TIMEOUT)
        if self.error:
            log_error(self.error)
        return domains

    def wait_for_decision(self) -> tuple[Session, ...]:
        """Returns the session with the properties of the first OS window, or nothing if kitty should start normally"""
        self.decision = d = decide(self.request, self.list_domains())
        if d.what is What.nothing and self.request.domain is None:
            return ()
        if d.what is What.open and d.session is not None:
            if docs := arrange_windows(documents_of(d.session), [w['uid'] for w in d.session['windows']]).os_windows:
                return (session_for_document(docs[0]),)
        return (Session(),)

    def run(self, boss: BossType, first_os_window_id: int) -> None:
        first: int | None = first_os_window_id
        start_as = boss.args.start_as if boss.args.start_as and boss.args.start_as != 'normal' else None  # ty: ignore[redundant-condition]

        def add_os_window(session: Session) -> int:
            nonlocal first
            os_window_id, first = first, None
            return boss.add_os_window(session, window_state=start_as, os_window_id=os_window_id)

        token = os.environ.pop('XDG_ACTIVATION_TOKEN', '')
        r = Resume(boss, self.request, add_os_window, partial(boss.startup_first_child, None), activation_token=token)
        with Window.set_ignore_focus_changes_for_new_windows():
            r.act(self.decision)
        for w in boss.all_windows:
            w.ignore_focus_changes = False

    def run_after_restore(self, boss: BossType) -> None:
        """Resume what is still detached after the windows from before a logout were restored"""
        r = Resume(boss, self.request, boss.add_os_window, lambda: None)
        r.act(decide(self.request, self.list_domains(), r.uids_open_here))
