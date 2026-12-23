// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"errors"
	"io/fs"
	"strings"

	"github.com/kovidgoyal/kitty/tools/config"
	"github.com/kovidgoyal/kitty/tools/tui/loop"
)

// The options of kitty.conf the pager uses, for the scrollbar, for
// hyperlinks and for copying the selection. They are read from the effective config of the kitty the pager
// runs in, see config.ReadKittyConfig(), which kitty writes again when its
// config is reloaded, so they are read when the pager starts and again when
// its window is focused, see reload_kitty_options(). The colors kitty reports
// are used instead of those of the options, see terminal_colors.kitty_color().
type kitty_options struct {
	// nil if the scrollbar is not shown, or hyperlinks are not shown when the
	// mouse is over them
	scrollbar *scrollbar_options
	hover     *hover_options
	// Whether text selected with the mouse is copied to the clipboard too,
	// see config.IsCopyOnSelectToClipboard()
	copy_on_select_to_clipboard bool
	// The options that are not valid, which have the defaults, as in kitty
	errors []string
}

// A reader of the lines of kitty.conf, as config.ReadKittyConfig()
type kitty_config_reader func(line_handler func(key, val string) error) error

// The lines of the effective config of kitty, or of kitty.conf
func read_kitty_config(line_handler func(key, val string) error) error {
	return config.ReadKittyConfig(line_handler)
}

// The options, for the options of pager.conf, read with the reader
func read_kitty_options(conf *Config, read kitty_config_reader) (ans kitty_options) {
	// it is read once, for all of them
	var lines [][2]string
	if err := read(func(key, val string) error {
		if key == "copy_on_select" {
			ans.copy_on_select_to_clipboard = config.IsCopyOnSelectToClipboard(val)
		}
		lines = append(lines, [2]string{key, val})
		return nil
	}); err != nil && !errors.Is(err, fs.ErrNotExist) {
		ans.errors = append(ans.errors, "Failed to read kitty.conf: "+err.Error())
	}
	from_lines := func(handler func(key, val string) error) error {
		for _, kv := range lines {
			if err := handler(kv[0], kv[1]); err != nil {
				return err
			}
		}
		return nil
	}
	var err error
	if ans.scrollbar, err = scrollbar_options_for(conf.Scrollbar, from_lines); err != nil {
		ans.errors = append(ans.errors, "The scrollbar options of kitty.conf: "+err.Error())
	}
	if links_clickable(conf.MouseShortcuts) {
		hover, err := hover_options_for(from_lines)
		ans.hover = &hover
		if err != nil {
			ans.errors = append(ans.errors, "The hyperlink options of kitty.conf: "+err.Error())
		}
	}
	return
}

// The mouse tracking the options need
func (self kitty_options) mouse_tracking() loop.MouseTracking {
	if (self.scrollbar != nil && self.scrollbar.hover_matters()) || self.hover != nil {
		// the scrollbar or the hyperlinks change when the mouse is over them
		return loop.FULL_MOUSE_TRACKING
	}
	return loop.BUTTONS_AND_DRAG_MOUSE_TRACKING
}

// The errors of the options, as a message for the status line, empty if none
func (self kitty_options) message() string {
	return strings.ReplaceAll(strings.Join(self.errors, "\n"), "\n", "; ")
}

// Use the options, for the pager and for the pager showing the help, which
// has the same
func (self *app) use_kitty_options(o kitty_options) {
	for _, a := range []*app{self, self.help} {
		if a != nil {
			a.scrollbar.opts, a.hover.opts = o.scrollbar, o.hover
			a.copy_on_select_to_clipboard = o.copy_on_select_to_clipboard
		}
	}
}

// Whether the options are the same, either nil or with the same values
func same_options[T comparable](a, b *T) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// Read the options again, as kitty can have written its effective config
// again, after its config was reloaded, as when changing its theme, and use
// them if they changed, drawing the screen again
func (self *app) reload_kitty_options() error {
	if self.read_kitty_options == nil {
		return nil
	}
	o := self.read_kitty_options()
	if same_options(o.scrollbar, self.scrollbar.opts) && same_options(o.hover, self.hover.opts) {
		// nothing is drawn differently
		for _, a := range []*app{self, self.help} {
			if a != nil {
				a.copy_on_select_to_clipboard = o.copy_on_select_to_clipboard
			}
		}
		return nil
	}
	for _, a := range []*app{self, self.help} {
		if a != nil {
			// it is drawn again, if it is still shown, in its new geometry
			a.scrollbar.hide(a.term, false)
			if o.scrollbar == nil && (a.scrollbar.hovering || a.scrollbar.dragging) {
				a.scrollbar.hovering, a.scrollbar.dragging = false, false
				a.scrollbar_pointer(0, false)
			}
		}
	}
	self.use_kitty_options(o)
	self.lp.ChangeMouseTrackingMode(o.mouse_tracking())
	if m := o.message(); m != "" {
		self.message = m
	}
	self.redraw_all()
	if self.help != nil {
		self.help.redraw_all()
	}
	return self.draw()
}
