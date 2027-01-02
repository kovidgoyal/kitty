// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"fmt"

	"github.com/kovidgoyal/kitty/tools/tui/loop"
)

var _ = fmt.Print

// A document of the pager, with the colors of the selection, and of man
// pages, if it shows them, see new_document()
func (self *app) new_document(src *Source, name string) *document {
	d := new_document(src, name, self.follow_opt)
	d.view.rows_counted = self.view.rows_counted
	d.view.jump_target = self.view.jump_target
	d.view.SetSelection(self.selection_bounds, self.colors.selection_style)
	if self.man.enabled {
		d.view.SetTextStyle(self.colors.man_text_style)
	}
	return d
}

// Show the document, instead of the one shown, keeping the size of the
// window, whether lines are wrapped, and the search, which then searches it
func (self *app) show_document(d *document) error {
	old := self.document
	if d == old {
		return nil
	}
	self.stop_following()
	self.clear_selection()
	self.visual, self.hints, self.jump = nil, nil, nil
	// They are of the old document. The releases are kept, as otherwise their
	// clicks would open what is at their position now, see clicked_link()
	for i := range self.released_links {
		self.released_links[i].link = row_link{}
	}
	// the images shown are those of the old source
	self.images.reset(self.term)
	self.virtual_sent = 0
	self.document = d
	// the rows of the input not shown are counted when it is shown again
	old.view.PauseCountingRows()
	if d.name != old.name {
		self.term.write(loop.EscapeCodeToSetWindowTitle(d.name))
	}
	d.view.SetCellSize(self.cell_width, self.cell_height)
	if err := d.view.SetWrap(old.view.Wrap()); err != nil {
		return err
	}
	self.gutter = self.gutter_needed()
	if err := d.view.SetSize(self.text_columns(), old.view.height); err != nil {
		return err
	}
	self.redraw_all()
	if s := self.search.Load(); s != nil {
		if err := self.restart_search(s, old.view.search != nil); err != nil {
			return err
		}
	}
	return self.draw()
}
