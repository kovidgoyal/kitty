// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"fmt"
	"strings"
	"testing"

	"github.com/kovidgoyal/kitty/tools/utils/style"
	"github.com/kovidgoyal/kitty/tools/vt"
)

var _ = fmt.Print

func TestIsManHeading(t *testing.T) {
	for text, expected := range map[string]bool{
		"NAME": true, "SEE ALSO": true, "   Exit status:": true,
		"": false, "   ": false, "       ls - list": false, "     -a": false, "    four": false, " one": false,
	} {
		if is_man_heading(text) != expected {
			t.Fatalf("is_man_heading(%q) is not %v", text, expected)
		}
	}
}

var test_man_page = strings.Join([]string{
	"LS(1)    User Commands    LS(1)", // 0, the header is not a heading
	"",
	"NAME", // 2
	"       ls - list directory contents",
	"",
	"SYNOPSIS", // 5
	"       ls [OPTION]... [FILE]...",
	"   Subsection", // 7
	"       text",
	"       more text",
	"DESCRIPTION", // 10
	"       List information",
	"GNU coreutils    2024    LS(1)", // 12, the footer is not a heading
}, "\n")

func TestManSections(t *testing.T) {
	a := selection_app(t, test_man_page, 40, 3)
	a.man.enabled = true
	top := func(keys string, line int, msg string) {
		t.Helper()
		press(t, a, strings.Split(keys, " ")...)
		if top_line(a) != line || a.message != msg {
			t.Fatalf("after %s the top line is %d with message %q, not %d with %q", keys, top_line(a), a.message, line, msg)
		}
	}
	top("alt+down", 2, "")
	top("alt+down", 5, "")
	top("2 alt+down", 10, "")
	top("alt+down", 10, "No next section")
	top("alt+up", 7, "")
	top("5 alt+up", 2, "")
	top("alt+up", 2, "No previous section")
	// '' goes back to where the move was from
	top("alt+down", 5, "")
	top("' '", 2, "")

	// ]] and [[ in cursor mode
	cursor_line := func(keys string, line int) {
		t.Helper()
		press(t, a, strings.Split(keys, " ")...)
		p, ok := a.text_pos_at(a.visual.x, a.visual.y)
		if !ok || p.Line != line {
			t.Fatalf("after %s the cursor is in line %d not %d", keys, p.Line, line)
		}
	}
	cursor_line("c", 2)
	cursor_line("] ]", 5)
	cursor_line("2 ] ]", 10)
	// the end of the text, when there are no more sections, as in vim
	cursor_line("] ]", 12)
	cursor_line("[ [", 10)
	cursor_line("3 [ [", 2)
	cursor_line("[ [", 0)
	// an unknown second key is dropped, as in vim
	cursor_line("] x", 0)
	press(t, a, "esc")

	// only man pages have sections, and ] is the matching bracket otherwise
	a.man.enabled = false
	top("alt+down", 0, "Only man pages have sections, see --role=man")
	press(t, a, "c", "]")
	if a.cursor_shortcut.InSequence() {
		t.Fatalf("] is pending in cursor mode when not showing man pages")
	}
}

func TestManColors(t *testing.T) {
	red, green := style.AutoColorOrIndex{ColorOrIndex: style.ColorOrIndex{IsIndex: true, Index: 1}}, style.AutoColorOrIndex{ColorOrIndex: style.ColorOrIndex{IsIndex: true, Index: 2}}
	auto := style.AutoColorOrIndex{IsAuto: true}
	styled := func(c pager_colors, bold, underline bool, fg vt.CellColor) vt.CellColor {
		var st vt.CellStyle
		st.Fg = fg
		if bold {
			st.Attrs.Set_bold(1)
		}
		if underline {
			st.Attrs.Set_decoration(1)
		}
		c.man_text_style(&st)
		return st.Fg
	}
	c := resolve_colors(color_options{man_bold: red, man_underline: green}, false, &terminal_colors{})
	if !c.has_man_colors() {
		t.Fatal("the colors of man pages are not set")
	}
	var none vt.CellColor
	blue := vt.IndexColor(4)
	for _, x := range []struct {
		bold, underline bool
		fg, expected    vt.CellColor
	}{
		{false, false, none, none},
		{true, false, none, vt.IndexColor(1)},
		{false, true, none, vt.IndexColor(2)},
		{true, true, none, vt.IndexColor(2)},
		// text with a color of its own keeps it
		{true, false, blue, blue},
	} {
		if got := styled(c, x.bold, x.underline, x.fg); got != x.expected {
			t.Fatalf("bold: %v underline: %v fg: %v is in %v not %v", x.bold, x.underline, x.fg, got, x.expected)
		}
	}
	// with auto, the text is as man formats it, bold text with the color of
	// underlined text when both are, being in the color of bold text
	c = resolve_colors(color_options{man_bold: red, man_underline: auto}, false, &terminal_colors{})
	if got := styled(c, true, true, none); got != vt.IndexColor(1) {
		t.Fatalf("bold and underlined text is in %v", got)
	}
	if got := styled(c, false, true, none); got != none {
		t.Fatalf("underlined text is in %v", got)
	}
	c = resolve_colors(color_options{man_bold: auto, man_underline: auto}, false, &terminal_colors{})
	if c.has_man_colors() {
		t.Fatal("auto colors of man pages are set")
	}

	// the colors are those of the cells drawn
	a := selection_app(t, "\x1b[1mNAME\x1b[m x\n", 20, 2)
	plain := a.frame.Rows[0]
	a.colors.man_bold = vt.IndexColor(1)
	a.show_man_pages("")
	frame, err := a.view.Render()
	if err != nil {
		t.Fatal(err)
	}
	if frame.Rows[0] == plain || !strings.Contains(frame.Rows[0], "31") {
		t.Fatalf("the bold text is not red: %q", frame.Rows[0])
	}
}
