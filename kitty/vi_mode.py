from .clipboard import set_clipboard_string
from .fast_data_types import (
    GLFW_FKEY_ESCAPE,
    GLFW_MOD_ALT,
    GLFW_MOD_CONTROL,
    GLFW_MOD_SHIFT,
    GLFW_MOD_SUPER,
    KeyEvent,
    is_modifier_key,
)

MODS = GLFW_MOD_SHIFT | GLFW_MOD_CONTROL | GLFW_MOD_ALT | GLFW_MOD_SUPER


class ViMode:

    def __init__(self) -> None:
        self.window_id: int | None = None
        # line counts from the oldest line of scrollback
        self.line = self.x = 0
        self.anchor = (0, 0)
        self.visual = ''  # '', 'v', 'V' or 'block'
        self.pending_g = False

    def handle(self, window, ev: KeyEvent) -> bool:
        mods = ev.mods & MODS
        toggle = ev.key == ord(
            ' ') and mods == GLFW_MOD_CONTROL | GLFW_MOD_SHIFT
        screen = window.screen

        if self.window_id != window.id:
            if not toggle:
                return False
            self.window_id = window.id
            self.line = screen.historybuf.count + screen.cursor.y
            self.x = screen.cursor.x
            self.visual, self.pending_g = '', False
            screen.clear_selection()
            self.draw(screen)
            return True
        if is_modifier_key(ev.key):
            return False

        key = ev.text or (chr(ev.key) if 32 <= ev.key < 127 else '')
        if mods & GLFW_MOD_SHIFT and not ev.text:
            key = {'4': '$', '6': '^'}.get(key, key.upper())
        pending_g, self.pending_g = self.pending_g, False
        escape = ev.key == GLFW_FKEY_ESCAPE

        if toggle or (key == 'q' and not mods) or (escape and not self.visual) or (key == 'i' and not mods):
            self.exit(screen)
            return True

        if escape:
            self.visual = ''
        elif mods & GLFW_MOD_CONTROL:
            if ev.key == ord('v'):
                self.set_visual('block')
        elif key in ('v', 'V'):
            self.set_visual(key)
        elif key == 'y' and self.visual:
            text = window.text_for_selection()
            if self.visual == 'V':
                text += '\n'
            set_clipboard_string(text)
            self.exit(screen)
            return True
        elif key == 'h':
            self.x -= 1
        elif key == 'l':
            self.x += 1
        elif key == 'k':
            self.line -= 1
        elif key == 'j':
            self.line += 1
        elif key == '0':
            self.x = 0
        elif key == '$':
            self.x = len(self.text(screen).rstrip()) - 1
        elif key == '^':
            text = self.text(screen)
            self.x = len(text) - len(text.lstrip())
        elif key == 'G':
            self.line = self.last_line(screen)
        elif key == 'g':
            if pending_g:
                self.line = 0
            else:
                self.pending_g = True
        elif key in ('w', 'e'):
            self.forward(screen, to_end=key == 'e')
        elif key == 'b':
            self.backward(screen)

        self.draw(screen)
        return True  # keys do not reach the shell while in vi mode

    def set_visual(self, kind: str) -> None:
        if not self.visual:
            self.anchor = (self.line, self.x)
        self.visual = '' if self.visual == kind else kind

    def exit(self, screen) -> None:
        self.window_id = None
        screen.set_vi_cursor()
        screen.clear_selection()
        screen.scroll(screen.scrolled_by, False)

    def last_line(self, screen) -> int:
        return screen.historybuf.count + screen.lines - 1

    def scroll_to_cursor(self, screen) -> int:
        self.line = max(0, min(self.line, self.last_line(screen)))
        y = self.line - screen.historybuf.count + screen.scrolled_by
        if y < 0:
            screen.scroll(-y, True)
        elif y >= screen.lines:
            screen.scroll(y - screen.lines + 1, False)
        return self.line - screen.historybuf.count + screen.scrolled_by

    def text(self, screen) -> str:
        # one character per cell, so that indices are columns
        line = screen.visual_line(self.scroll_to_cursor(screen))
        return ''.join(line[i][:1] or ' ' for i in range(screen.columns))

    def kind(self, screen) -> int:
        c = self.text(screen)[self.x]
        if c.isspace():
            return 0
        return 1 if c.isalnum() or c == '_' else 2

    def step(self, screen, delta: int) -> bool:
        pos = self.line * screen.columns + self.x + delta
        if not 0 <= pos < (self.last_line(screen) + 1) * screen.columns:
            return False
        self.line, self.x = divmod(pos, screen.columns)
        return True

    def forward(self, screen, to_end: bool) -> None:
        self.x = max(0, min(self.x, screen.columns - 1))
        if to_end:
            if not self.step(screen, 1):
                return
            while not self.kind(screen) and self.step(screen, 1):
                pass
            kind = self.kind(screen)
            while self.step(screen, 1):
                if self.kind(screen) != kind or self.x == 0:
                    self.step(screen, -1)
                    break
        else:
            kind = self.kind(screen)
            while self.step(screen, 1) and self.x and kind and self.kind(screen) == kind:
                pass
            while not self.kind(screen) and self.step(screen, 1):
                pass

    def backward(self, screen) -> None:
        if not self.step(screen, -1):
            return
        while not self.kind(screen) and self.step(screen, -1):
            pass
        kind = self.kind(screen)
        while self.x and self.step(screen, -1):
            if self.kind(screen) != kind:
                self.step(screen, 1)
                break

    def draw(self, screen) -> None:
        self.x = max(0, min(self.x, screen.columns - 1))
        y = self.scroll_to_cursor(screen)
        screen.set_vi_cursor(self.x, y)
        if not self.visual:
            screen.clear_selection()
            return
        line, x = self.anchor
        cx = self.x
        if self.visual == 'V':
            forward = self.line >= line
            x, cx = (0, screen.columns -
                     1) if forward else (screen.columns - 1, 0)
        screen.vi_select(line, x, self.line, cx, self.visual == 'block')
