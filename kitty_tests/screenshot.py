#!/usr/bin/env python
# License: GPLv3 Copyright: 2026, Kovid Goyal <kovid at kovidgoyal.net>

from types import SimpleNamespace
from unittest.mock import Mock, patch

from .base import BaseTest


class TestScreenshot(BaseTest):
    def test_screenshot_of_hidden(self) -> None:
        from kitty.rc.screenshot import screenshot

        active, inactive = SimpleNamespace(os_window_id=7, capture=Mock()), SimpleNamespace(os_window_id=7, capture=Mock())
        tm = SimpleNamespace(active_tab=active, os_window_id=7)
        active.tab_manager_ref = inactive.tab_manager_ref = lambda: tm

        def window(tab: SimpleNamespace, visible: bool) -> SimpleNamespace:
            return SimpleNamespace(id=3, os_window_id=7, is_visible_in_layout=visible, tabref=lambda: tab)

        def run(captured: tuple[bytes, int, int] | None = (b'\xff' * 8, 2, 1), **payload: str) -> tuple[Mock, Mock]:
            boss, responder = Mock(), Mock()
            boss.match_windows.return_value = [windows[payload['match']]] if 'match' in payload else []
            boss.match_tabs.return_value = [tabs[payload['match_tab']]] if 'match_tab' in payload else []
            for tab in (active, inactive):
                tab.capture = Mock(return_value=captured)
            with patch.object(screenshot, 'create_async_responder', return_value=responder):
                screenshot.response_from_kitty(boss, None, payload.get)
            return boss.request_thumbnail, responder

        windows = {'visible': window(active, True), 'stacked': window(active, False), 'inactive': window(inactive, True)}
        tabs = {'active': active, 'inactive': inactive}

        # what is visible is captured from what is on screen
        for payload in ({'match': 'visible'}, {'match_tab': 'active'}):
            request, _ = run(**payload)
            request.assert_called_once()
            active.capture.assert_not_called()
            inactive.capture.assert_not_called()
        # everything else is rendered offscreen
        for payload, tab, window_id in (
            ({'match': 'stacked'}, active, 3),
            ({'match': 'inactive'}, inactive, 3),
            ({'match_tab': 'inactive'}, inactive, 0),
        ):
            request, responder = run(**payload)
            request.assert_not_called()
            tab.capture.assert_called_once_with(window_id)
            responder.send_data.assert_called_once()
            responder.send_error.assert_not_called()
        _, responder = run(None, match_tab='inactive')
        responder.send_error.assert_called_once()
        responder.send_data.assert_not_called()
