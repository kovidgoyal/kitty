// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"strings"
	"testing"

	"github.com/kovidgoyal/kitty/tools/config"
	"github.com/kovidgoyal/kitty/tools/tui/loop"
	"github.com/kovidgoyal/kitty/tools/utils/style"
	"github.com/kovidgoyal/kitty/tools/vt"
)

// A reader of kitty.conf with the lines
func kitty_conf_of(lines ...string) kitty_config_reader {
	return func(handler func(key, val string) error) error {
		for _, line := range lines {
			key, val, _ := strings.Cut(line, " ")
			if err := handler(key, val); err != nil {
				return err
			}
		}
		return nil
	}
}

func TestReadKittyOptions(t *testing.T) {
	conf := NewConfig()
	conf.MouseShortcuts = nil
	o := read_kitty_options(conf, kitty_conf_of("scrollbar_width 2", "url_color #ff0000", "scrollbar_gap nonsense"))
	if o.scrollbar == nil || o.scrollbar.width != 2 || !strings.Contains(o.message(), "scrollbar options") {
		t.Fatalf("the scrollbar options: %+v %q", o.scrollbar, o.message())
	}
	// hyperlinks are shown when the mouse is over them only if a click opens them
	if o.hover != nil {
		t.Fatal("hyperlink options without a click that opens them")
	}
	conf.MouseShortcuts = []*config.MouseAction{{Name: "mouse_handle_click", Args: "link"}}
	o = read_kitty_options(conf, kitty_conf_of("url_color #ff0000"))
	if o.hover == nil || o.hover.color != vt.RGBColor(0xff, 0, 0) || o.message() != "" || o.mouse_tracking() != loop.FULL_MOUSE_TRACKING {
		t.Fatalf("the hyperlink options: %+v %q", o.hover, o.message())
	}
	conf.MouseShortcuts = nil
	if o = read_kitty_options(conf, kitty_conf_of("scrollbar never")); o.scrollbar != nil || o.mouse_tracking() != loop.BUTTONS_AND_DRAG_MOUSE_TRACKING {
		t.Fatal("the scrollbar options when it is never shown")
	}
	// copy_on_select, the last of which is used, as in kitty
	if o.copy_on_select_to_clipboard {
		t.Fatal("copied to the clipboard without copy_on_select")
	}
	if o = read_kitty_options(conf, kitty_conf_of("copy_on_select clipboard")); !o.copy_on_select_to_clipboard {
		t.Fatal("not copied to the clipboard with copy_on_select clipboard")
	}
	if o = read_kitty_options(conf, kitty_conf_of("copy_on_select clipboard", "copy_on_select a1")); o.copy_on_select_to_clipboard {
		t.Fatal("copied to the clipboard with copy_on_select set to a buffer of kitty")
	}
}

func TestReloadKittyOptions(t *testing.T) {
	opts := default_scrollbar_options()
	opts.visibility = scrollbar_always
	a, term := scrollbar_app(t, 100, opts)
	// without the options of hyperlinks, which the test app does not have
	a.conf.MouseShortcuts = nil
	sb := &a.scrollbar
	lines := []string{"scrollbar always"}
	reads := 0
	a.read_kitty_options = func() kitty_options {
		reads++
		return read_kitty_options(a.conf, kitty_conf_of(lines...))
	}
	focus := func() {
		t.Helper()
		if err := a.on_focus_change(true); err != nil {
			t.Fatal(err)
		}
	}
	// the same options change nothing
	before, transmissions := sb.opts, term.transmissions
	focus()
	if reads != 1 || sb.opts != before || term.transmissions != transmissions {
		t.Fatalf("the same options: reads: %d, transmissions: %d", reads, term.transmissions-transmissions)
	}
	if err := a.on_focus_change(false); err != nil || reads != 1 {
		t.Fatal("the options read when the window lost focus", err)
	}
	// copy_on_select changes without drawing anything again
	lines = append(lines, "copy_on_select clipboard")
	focus()
	if !a.copy_on_select_to_clipboard || sb.opts != before || term.transmissions != transmissions {
		t.Fatal("copy_on_select did not change, or the scrollbar was drawn again")
	}
	// changed options are used, for the help too, and the scrollbar is drawn again
	press(t, a, "f1")
	lines = append(lines, "scrollbar_width 2", "scrollbar_handle_color #00ff00")
	focus()
	if sb.opts.width != 2 || a.help == nil || a.help.scrollbar.opts != sb.opts {
		t.Fatalf("the changed options: %+v", sb.opts)
	}
	press(t, a, "q")
	check_scrollbar(t, a, term, "changed options")
	if im := sb.images[sb.ids[sb_handle]]; im.color != (style.RGBA{Green: 0xff}) {
		t.Fatalf("the color of the handle of the changed options: %v", im.color)
	}
	// errors are shown, and a scrollbar that is no longer shown is deleted
	lines = []string{"scrollbar never", "scrollbar_gap nonsense"}
	focus()
	if sb.opts != nil || !strings.Contains(a.message, "scrollbar options") {
		t.Fatalf("the scrollbar after it was turned off: %+v %q", sb.opts, a.message)
	}
	check_scrollbar(t, a, term, "turned off")
}
