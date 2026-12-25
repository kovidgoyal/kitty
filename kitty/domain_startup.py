#!/usr/bin/env python
# License: GPLv3 Copyright: 2026, Kovid Goyal <kovid at kovidgoyal.net>

# kitty +connect, both when kitty is starting and when it is already running, with --single-instance

import os
from collections.abc import Callable, Sequence
from copy import copy
from enum import Enum, auto
from functools import partial
from gettext import gettext as _
from typing import NamedTuple

from .cli import parse_args
from .cli_stub import CLIOptions
from .domain_connect import (
    Connector,
    DomainInfo,
    GroupInfo,
    Listing,
    Target,
    choose_target,
    display_name_of_group,
    is_available,
    is_controlled_here,
    printable,
    session_for_document,
)
from .domain_layout import arrange_windows
from .domains import DEFAULT_GROUP, DomainError, address_of_domain, display_name_of_domain, is_remote_domain
from .fast_data_types import focus_os_window, get_options
from .options.types import Options
from .os_window_size import window_state_from_cli
from .session import Session, create_sessions, launch_background_processes
from .simple_cli_definitions import connect_message, connect_options_spec, connect_usage
from .tabs import SpecialWindow, TabManager
from .typing_compat import BossType
from .utils import log_error
from .window import Window

LIST_TIMEOUT = 5.0  # seconds, for all domains on this computer to answer
UidsOpenHere = Callable[[str], frozenset[str]]
# The values of --type
AUTO, RESUME_ONLY, START_ONLY = 'auto', 'resume-only', 'start-only'


def has_session(args: CLIOptions) -> bool:
    return bool(args.session) and args.session != 'none'


def invalid_connect_args(args: CLIOptions) -> str:
    """Why the command line of kitty +connect cannot be used, empty if it can"""
    connect_type = args.connect_type
    if args.take_control and args.read_only:
        return _('--take-control and --read-only cannot be used together')
    if len(args.args) > 2:
        return _('+connect can be followed by at most the name of a domain and of a group in it, not: {}').format(' '.join(args.args))
    if args.args and has_session(args) and (connect_type == RESUME_ONLY or args.read_only):
        return _('--session is used only to start programs in the domain, so it cannot be used with --read-only or --type=resume-only')
    if connect_type == START_ONLY:
        if not args.args:
            return _('--type=start-only needs the name of a domain')
        if args.read_only:
            return _('--type=start-only cannot be used with --read-only')
    return ''


class Request(NamedTuple):
    """What the user asked for, the domain and group are None if not specified"""

    domain: str | None
    group: str | None
    take_control: bool = False
    read_only: bool = False
    connect_type: str = AUTO

    @property
    def considers_used_groups(self) -> bool:
        """Whether groups used by other kitty instances are wanted even when no domain is specified"""
        return self.take_control or self.read_only

    @property
    def may_start_programs(self) -> bool:
        return self.connect_type != RESUME_ONLY and not self.read_only

    def for_reopening(self) -> 'Request':
        """What to do when connecting again later, to get back the windows that were closed"""
        ans = self._replace(take_control=False)  # it was for what was running when the user asked
        if ans.connect_type == START_ONLY:
            # the programs that were started are to be got back, rather than starting more
            ans = ans._replace(group=ans.group or DEFAULT_GROUP, connect_type=AUTO)
        return ans


def take_request(args: CLIOptions) -> Request:
    names = list(args.args)
    # so that they are not used as a program to run
    args.args = []
    return Request(names[0] if names else None, names[1] if len(names) > 1 else None, args.take_control, args.read_only, args.connect_type)


def connect_args_in_cmdline(argv: Sequence[str]) -> list[str] | None:
    """The arguments of kitty +connect, if argv, which does not include the executable, is for it"""
    if argv[:1] == ['+connect']:
        return list(argv[1:])
    if argv[:2] == ['+', 'connect']:
        return list(argv[2:])
    return None


def parse_connect_cmdline(argv: list[str]) -> tuple[CLIOptions, Request]:
    """Parse the arguments of kitty +connect, raising SystemExit if they cannot be used"""
    args, names = parse_args(
        args=argv,
        ospec=connect_options_spec,
        usage=connect_usage,
        message=connect_message,
        appname='kitty +connect',
        result_class=CLIOptions,
        interspersed_args=True,
    )
    args.args = names
    if err := invalid_connect_args(args):
        raise SystemExit(err)
    return args, take_request(args)


class What(Enum):
    nothing = auto()  # there is nothing to connect to
    start = auto()  # start a shell in the group
    open = auto()  # open the windows of the group, or focus them if they are open already
    choose = auto()  # let the user choose from the listed domains
    connect = auto()  # connect to the domain to find out what to do
    problem = auto()


class Decision(NamedTuple):
    what: What
    address: str = ''
    group: GroupInfo | None = None
    choices: tuple[DomainInfo, ...] = ()
    problem: str = ''
    group_name: str | None = None  # for start and connect


def decide(
    request: Request,
    domains: Sequence[DomainInfo],
    uids_open_here: UidsOpenHere = lambda address: frozenset(),
    incomplete: bool = False,
) -> Decision:
    """incomplete means that domains could be missing from the list"""
    address: str | None = None
    if request.domain is not None:
        try:
            address = address_of_domain(request.domain)
        except ValueError as err:
            return Decision(What.problem, problem=str(err))
        if is_remote_domain(address):
            return Decision(What.connect, address, group_name=request.group)

    def is_open_here(address: str, s: GroupInfo) -> bool:
        uids = uids_open_here(address)
        return all(w['uid'] in uids for w in s['windows'])

    def can_open(address: str, s: GroupInfo) -> bool:
        return request.considers_used_groups or is_available(address, s)

    def start_in(address: str, group_name: str) -> Decision:
        # the domain has to be asked if it is not known what is running in it
        return Decision(What.connect if incomplete else What.start, address, group_name=group_name)

    if request.connect_type == START_ONLY:
        assert address is not None  # see invalid_connect_args()
        name = request.group or DEFAULT_GROUP
        used = any(s['name'] == name and s['windows'] and not is_available(address, s) for d in domains if d['address'] == address for s in d['groups'])
        if used and not request.take_control:
            return Decision(What.connect, address, group_name=name)  # ask before taking control
        return start_in(address, name)

    found = [(d, s) for d in domains if address in (None, d['address']) for s in d['groups'] if s['windows'] and request.group in (None, s['name'])]
    if address is not None and not found and request.may_start_programs:
        return start_in(address, request.group or DEFAULT_GROUP)
    if address is not None and len(found) == 1:
        d, s = found[0]
        if can_open(address, s) or is_open_here(d['address'], s):
            return Decision(What.open, d['address'], s)
        return Decision(What.connect, d['address'], group_name=s['name'])  # to view it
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
        choices.setdefault(d['address'], {'address': d['address'], 'groups': []})['groups'].append(s)
    choices.update((d['address'], d) for d in remembered)
    return Decision(What.choose, choices=tuple(choices.values())) if choices else Decision(What.nothing)


def documents_of(s: GroupInfo) -> list[str]:
    return [x['layout'] for x in s.get('layouts') or ()]


class StartupConnector(Connector):
    def __init__(self, startup: 'StartupConnect', target: Target) -> None:
        super().__init__(startup.boss, target, startup.request.take_control, startup.request.read_only)
        self.startup = startup
        self.start_only = startup.request.connect_type == START_ONLY
        self.cwd = startup.directory
        self.add_os_window = startup.add_os_window
        self.activation_token = startup.activation_token
        self.window = startup.placeholder

    def failed(self, err: DomainError) -> None:
        self.startup.ask_what_to_do(_('Failed to connect to the domain: {0}\n{1}').format(printable(display_name_of_domain(self.address)), printable(str(err))))

    def cancelled(self) -> None:
        self.startup.start_normally_instead()

    def start_shell(self, group_name: str) -> int:
        """Runs the session from the command line, if any, instead of just a shell"""
        if not self.startup.request.may_start_programs:
            self.startup.ask_what_to_do(nothing_running(display_name_of_group(self.address, group_name)))
            return 0
        if not self.startup.session_for_domain:
            ans = [super().start_shell(group_name)]
        else:
            try:
                sessions = self.startup.load_session(self.address, group_name)
            except Exception as err:
                # not starting a shell, as the session would then never be used
                self.startup.ask_what_to_do(_('Failed to load the session: {}').format(printable(str(err))))
                return 0
            # a session can be only background processes, which are not in the domain
            ans = self.startup.open_session(sessions) or [super().start_shell(group_name)]
        self.startup.finished(ans)
        return ans[0] if ans else 0

    def open(self, group: GroupInfo, documents: Sequence[str]) -> list[int]:
        ans = super().open(group, documents)
        self.startup.finished(ans)
        return ans


def nothing_running(name: str) -> str:
    return _('Nothing is running in {}, so there is nothing to connect to.').format(printable(name))


class StartupConnect:
    def __init__(
        self,
        boss: BossType,
        request: Request,
        add_os_window: Callable[[Session], int],
        start_normally: Callable[[], None],
        on_connected: Callable[[list[int]], None] = lambda os_window_ids: None,
        activation_token: str = '',
        directory: str = '',
        args: CLIOptions | None = None,
        opts: Options | None = None,
    ) -> None:
        self.boss, self.request = boss, request
        self.directory, self.args, self.opts = directory, args, opts
        self.add_os_window, self.start_normally, self.on_connected = add_os_window, start_normally, on_connected
        self.activation_token = activation_token
        # The window over which questions are asked, when there are no other windows to use
        self.placeholder: Window | None = None

    # Starting programs {{{
    @property
    def session_for_domain(self) -> bool:
        """Whether --session is for the domain. Without one, it is for starting normally."""
        return self.request.domain is not None and self.args is not None and has_session(self.args)

    def load_session(self, address: str, group_name: str) -> tuple[Session, ...]:
        return tuple(create_sessions(self.opts or get_options(), self.args, default_domain=(address, group_name)))

    def open_session(self, sessions: Sequence[Session]) -> list[int]:
        ans: list[int] = []
        focused = 0
        for session in sessions:
            if not session.has_non_background_processes:
                launch_background_processes(self.boss, session)
                continue
            ans.append(os_window_id := self.add_os_window(session))
            tm: TabManager = self.boss.os_window_map[os_window_id]
            # not set from the session for the first OS window when kitty starts
            tm.wm_class, tm.wm_name = session.os_window_class or tm.wm_class, session.os_window_name or tm.wm_name
            if session.focus_os_window:
                focused = os_window_id
        if focused:
            focus_os_window(focused, True, self.activation_token)
        return ans

    # }}}

    # Finding out what to do {{{
    def start(self, on_listed: Callable[[], None] = lambda: None) -> None:
        try:
            listing = Listing(with_layouts=True)
        except OSError as err:
            on_listed()
            self.listed([], f'Failed to list the running domains with error: {err}')
            return

        def finished(domains: list[DomainInfo], error: str) -> None:
            on_listed()
            self.listed(domains, error, lambda: listing.incomplete)

        listing.when_finished(self.boss, finished, LIST_TIMEOUT)

    def listed(self, domains: list[DomainInfo], error: str, incomplete: Callable[[], bool] = lambda: True) -> None:
        if error:
            log_error(error)
        self.act(decide(self.request, domains, self.uids_open_here, incomplete()))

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
                    name = ' '.join(filter(None, (self.request.domain, self.request.group)))
                    self.ask_what_to_do(nothing_running(name))
            case What.open if d.group is not None:
                self.open(d.address, d.group)
            case What.start if d.group_name is not None:
                # no questions are needed, so the window is created immediately
                StartupConnector(self, Target(d.address, d.group_name)).start_shell(d.group_name)
            case What.connect:
                self.ensure_placeholder()
                self.connect(Target(d.address, d.group_name))
            case What.choose:
                choose_target(
                    self.boss,
                    d.choices,
                    lambda target: self.if_still_wanted(partial(self.connect, target)),
                    window=self.ensure_placeholder(),
                    on_cancel=self.start_normally_instead,
                )

    def open(self, address: str, group: GroupInfo) -> None:
        c = StartupConnector(self, Target(address, group['name']))
        # when it is our pid, the windows were detached very recently
        c.take_control = c.take_control or is_controlled_here(address, group)
        c.open(group, documents_of(group))

    def connect(self, target: Target) -> None:
        StartupConnector(self, target).start()

    # Asking the user {{{
    def ensure_placeholder(self) -> Window:
        if self.placeholder is None or self.placeholder.id not in self.boss.window_id_map:
            (session,) = create_sessions(get_options(), special_window=SpecialWindow(['cat'], override_title=_('Connect')))
            tm: TabManager = self.boss.os_window_map[self.add_os_window(session)]
            self.placeholder = tm.active_window
            assert self.placeholder is not None
            self.placeholder.is_connect_placeholder = True
        return self.placeholder

    def if_still_wanted(self, action: Callable[[], None]) -> None:
        # the user can close the OS window instead of answering
        if self.placeholder is not None and self.placeholder.id in self.boss.window_id_map:
            action()

    def ask_what_to_do(self, problem: str) -> None:
        def on_choice(choice: str) -> None:
            self.if_still_wanted(self.start if choice == 'r' else self.start_normally_instead)

        self.boss.choose(problem, on_choice, 'r:Retry', 's:Start kitty normally', default='r', window=self.ensure_placeholder(), title=_('Cannot connect'))

    def start_normally_instead(self) -> None:
        if self.placeholder is not None and self.placeholder.id not in self.boss.window_id_map:
            return  # closed by the user
        if self.session_for_domain:
            # it was not written to be run outside the domain
            assert self.args is not None
            self.args.session = ''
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
        self.on_connected(os_window_ids)
        self.close_placeholder()


class ConnectOnReopen:
    """Connect again, when kitty is activated after all its OS windows were closed (macOS)"""

    def __init__(self, request: Request, args: CLIOptions) -> None:
        self.request = request.for_reopening()
        # a copy, as args.session is cleared when starting normally instead
        self.args = copy(args)
        self.pending = False

    def __call__(self, boss: BossType) -> None:
        if self.pending:  # there are no windows until the domains have been listed
            return
        args = copy(self.args)
        start_as = window_state_from_cli(args.start_as)

        def add_os_window(session: Session) -> int:
            return boss.add_os_window(session, window_state=start_as)

        def start_normally() -> None:
            opts = get_options()
            boss.startup_first_child(None, create_sessions(opts, args, default_session=opts.startup_session))

        def on_listed() -> None:
            self.pending = False

        self.pending = True
        StartupConnect(boss, self.request, add_os_window, start_normally, args=args).start(on_listed)


class ConnectAtStartup:
    """Used before there are any windows, so that the first one can be created with the right size"""

    def __init__(self, request: Request, args: CLIOptions | None = None) -> None:
        self.request, self.args = request, args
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

    @property
    def incomplete(self) -> bool:
        return self.listing is None or self.listing.incomplete

    def wait_for_decision(self) -> tuple[Session, ...]:
        """Returns the session with the properties of the first OS window, or nothing if kitty should start normally"""
        domains = self.list_domains()
        self.decision = d = decide(self.request, domains, incomplete=self.incomplete)
        if d.what is What.nothing and self.request.domain is None:
            return ()
        if d.what is What.open and d.group is not None:
            if docs := arrange_windows(documents_of(d.group), [w['uid'] for w in d.group['windows']]).os_windows:
                return (session_for_document(docs[0]),)
        if d.what is What.start and d.group_name is not None and self.args is not None and self.request.domain is not None and has_session(self.args):
            # the first OS window has the size, etc. that the session asks for
            try:
                sessions = tuple(create_sessions(get_options(), self.args, default_domain=(d.address, d.group_name)))
            except Exception:
                pass  # reported in run()
            else:
                if sessions and sessions[0].has_non_background_processes:
                    return sessions[:1]
        return (Session(),)

    def run(self, boss: BossType, first_os_window_id: int) -> None:
        first: int | None = first_os_window_id
        start_as = window_state_from_cli(boss.args.start_as)

        def add_os_window(session: Session) -> int:
            nonlocal first
            os_window_id, first = first, None
            return boss.add_os_window(session, window_state=start_as, os_window_id=os_window_id)

        token = os.environ.pop('XDG_ACTIVATION_TOKEN', '')
        r = StartupConnect(boss, self.request, add_os_window, partial(boss.startup_first_child, None), activation_token=token, args=self.args)
        with Window.set_ignore_focus_changes_for_new_windows():
            r.act(self.decision)
        for w in boss.all_windows:
            w.ignore_focus_changes = False

    def run_after_restore(self, boss: BossType) -> None:
        """Connect to what is still detached after the windows from before a logout were restored"""
        r = StartupConnect(boss, self.request, boss.add_os_window, lambda: None, args=self.args)
        domains = self.list_domains()
        d = decide(self.request, domains, r.uids_open_here, self.incomplete)
        # the restored windows can be about to run their programs in the domain
        if d.what is What.start and self.request.connect_type != START_ONLY and boss.domains.get(d.address).children:
            return
        r.act(d)
