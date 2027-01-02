// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"fmt"
	"io"

	"github.com/kovidgoyal/kitty/tools/utils"
)

var _ = fmt.Print

// Following the input, as F does in less: the view shows the end of the
// input as it grows, until a key is pressed. A regular file that was read
// to its end is read again from there, until then.

// Show the end of the input and keep showing it as it grows
func (self *app) start_following() error {
	if err := self.resume_reading(); err != nil {
		return err
	}
	self.following, self.view.follow = true, true
	// a match that the search has not found yet is not gone to
	self.jump = nil
	self.remember_position()
	return self.view.ScrollToEnd()
}

// Stop following the input, see start_following(), the file of the input
// is then read until its end
func (self *app) stop_following() {
	self.following, self.view.follow = false, self.follow_opt
	self.follow_reading.Store(false)
}

// Read the regular file of the input again, from where reading it stopped,
// if it was read to its end, until following stops. Then the search, which was done, is
// started again, without going to a match, to find the matches in what is read.
func (self *app) resume_reading() error {
	offset := self.input_offset.Load()
	if self.input_path == "" || offset < 0 || !self.input_done.Load() || self.input_error.Load() != nil {
		return nil
	}
	f, mode, err := utils.OpenWithoutBlocking(self.input_path)
	if err == nil && !mode.IsRegular() {
		f.Close()
		err = fmt.Errorf("%s is not a regular file any more", self.input_path)
	}
	if err != nil {
		self.message = err.Error()
		return nil
	}
	if _, err = f.Seek(offset, io.SeekStart); err != nil {
		f.Close()
		self.message = err.Error()
		return nil
	}
	self.input_offset.Store(-1)
	self.input_done.Store(false)
	self.follow_reading.Store(true)
	opts := self.input_opts
	// what is read after the text that was highlighted is not
	opts.follow, opts.highlight, opts.keep_following = true, nil, self.follow_reading.Load
	// reading starts again where the last read ended, with nothing pending
	opts.decoders, opts.offset = nil, offset
	opts.kind = utils.IfElse(self.hex_dumped.Load(), kind_hex, kind_text)
	self.start_reading(f, opts)
	if s := self.search.Load(); s != nil {
		return self.restart_search(s, self.view.search != nil)
	}
	return nil
}

// Start the search again, for input that is read again after the search was
// done, or another document, highlighting its matches if highlight is set,
// keeping the match that was gone to, if the document is the same
func (self *app) restart_search(old *Search, highlight bool) error {
	s := old.clone_for(self.src)
	old.Cancel()
	self.search.Store(s)
	switch {
	case !highlight:
		self.view.SetSearch(nil, nil, nil)
	case self.view.search != nil:
		self.view.search = s
	default:
		self.highlight_matches(s)
	}
	go s.run(self.input_done.Load, func() { self.lp.WakeupMainThread() })
	return nil
}
