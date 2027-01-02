// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"context"
	"fmt"
	"io/fs"
	"math"
	"os"
	"slices"
	"strings"

	"github.com/kovidgoyal/kitty/tools/tty"
	"github.com/kovidgoyal/kitty/tools/utils"
)

var _ = fmt.Print

// More than one file can be shown, one at a time, as in less and vim, going
// from one to another with commands such as :next. Each is a document, which
// is read when it is first shown, and kept, with where it was shown, see
// document.go. The search is the same in all of them, it searches the one
// shown, and can go on to the next file, with alt+n, or the * of less.

// A file that can be shown
type shown_file struct {
	// Its path, or the name of what is not a file that can be read again:
	// an archive that is STDIN, or a file in an archive
	path string
	// nil if it was not shown yet
	doc *document
	// The file in an archive that it is, if it is one, see archive.go
	entry *archive_entry
	// The listing of an archive or folder that it was opened from last, if any
	parent *shown_file
	// Whether it is STDIN
	is_stdin bool
}

// The files given, and those opened later, and the one shown, see show_file()
type file_list struct {
	files   []*shown_file
	current int
}

// The index of the file with the path, -1 if there is none
func (self *file_list) index_of_path(path string) int {
	return slices.IndexFunc(self.files, func(f *shown_file) bool { return f.path == path && f.entry == nil && !f.is_stdin })
}

// Show the files, the first one is the document shown
func (self *app) set_files(paths []string) {
	self.files.files = make([]*shown_file, len(paths))
	for i, p := range paths {
		self.files.files[i] = &shown_file{path: p}
	}
	if len(paths) > 0 {
		self.files.files[0].doc = self.document
	}
}

// How the files are read, and highlighted, once the colors of the terminal
// are known, see read_file()
type file_options struct {
	input input_options
	// Whether to highlight the syntax of the files, see app.highlighter()
	highlight bool
	// The language of the files, empty to detect it, see --syntax
	syntax string
}

// Show the file, counting from zero, reading it, if it was not shown before
func (self *app) show_file(i int) error {
	return self.show_file_at(i, false)
}

// When reloading, keep the old document until the file can be opened again.
func (self *app) show_file_at(i int, reload bool) error {
	fl := &self.files
	if i < 0 || i >= len(fl.files) {
		return nil
	}
	if self.filter != nil {
		// a filter is of the file shown
		if err := self.stop_filter(); err != nil {
			return err
		}
	}
	file := fl.files[i]
	path := file.path
	name := path
	if d := file.doc; d != nil {
		if !reload {
			fl.current = i
			return self.show_document(d)
		}
		name = d.name // preserve --title
	}
	opts := self.file_opts.input
	ctx, cancel := context.WithCancel(context.Background())
	opts.ctx = ctx
	var f *os.File
	var err error
	if file.entry == nil {
		// in this thread, so it must not wait, see wait_for_writer()
		var mode fs.FileMode
		if f, mode, err = utils.OpenWithoutBlocking(path); err == nil && file.parent != nil && !can_open_type(mode) {
			// it was replaced since it was listed
			f.Close()
			err = not_openable(path)
		}
	} else {
		f, err = file.entry.read(&opts)
	}
	if err != nil {
		cancel()
		self.message = err.Error()
		return nil
	}
	if tty.IsTerminal(f.Fd()) {
		cancel()
		f.Close()
		self.message = path + " is a terminal, not paging it"
		return nil
	}
	src := NewSource()
	// only kitty gives the pager images, of the scrollback, which is STDIN
	src.SetTerminalImages(false)
	d := self.new_document(src, name)
	d.cancel = cancel
	if file.doc != nil {
		// nothing more of it is shown, as it is replaced
		file.doc.cancel()
	}
	if file.entry == nil {
		d.input_path = path
	} else {
		// the language is detected from the name of the file in the archive
		path = file.entry.name
	}
	file.doc, fl.current = d, i
	if err = self.show_document(d); err != nil {
		cancel()
		f.Close()
		return err
	}
	if self.file_opts.highlight && !opts.follow && opts.listing == nil {
		opts.highlight = &highlight_spec{path: path, syntax: self.file_opts.syntax, is_named: file.entry != nil}
	}
	self.start_reading(f, opts)
	return nil
}

// Show the file that is n after the one shown, before it if negative
func (self *app) next_file(n int) error {
	fl := &self.files
	if len(fl.files) < 2 {
		self.message = "There is only one file"
		return nil
	}
	i := fl.current + n
	if i < 0 || i >= len(fl.files) {
		self.message = utils.IfElse(n > 0, "No next file", "No previous file")
		return nil
	}
	return self.show_file(i)
}

// Show the file of the path, adding it after the file shown, if it is not
// one of the files, or read the file shown again, if the path is empty
func (self *app) edit_file(path string) error {
	if self.is_disabled(feature_examine) {
		return nil
	}
	fl := &self.files
	if path == "" {
		d := self.document
		if d.filter != nil {
			d = d.filter.base
		}
		if d.input_path == "" {
			self.message = "No file to read again"
			return nil
		}
		if len(fl.files) == 0 {
			self.set_files([]string{d.input_path})
		}
		return self.show_file_at(fl.current, true)
	}
	// there is no shell to expand it, as for :write
	path = utils.Expanduser(path)
	if i := fl.index_of_path(path); i > -1 {
		return self.show_file(i)
	}
	return self.add_file(&shown_file{path: path})
}

// Add the file after the one shown, and show it. It is not added if it could not be read.
func (self *app) add_file(f *shown_file) error {
	fl := &self.files
	at := fl.current + 1
	if len(fl.files) == 0 {
		// the input was STDIN, which is not a file that can be shown again
		at = 0
	}
	fl.files = slices.Insert(fl.files, at, f)
	if err := self.show_file(at); err != nil {
		return err
	}
	if f.doc == nil {
		// it could not be read, which the message tells of
		fl.files = slices.Delete(fl.files, at, at+1)
	}
	return nil
}

// A description of the files, for the status line, with the one shown in brackets
func (self *app) files_text() string {
	parts := make([]string, len(self.files.files))
	for i, f := range self.files.files {
		parts[i] = utils.IfElse(i == self.files.current, "["+f.path+"]", f.path)
	}
	return strings.Join(parts, " ")
}

// Which file of the files is shown, for the status line, empty if there is only one
func (self *app) file_status() string {
	if n := len(self.files.files); n > 1 {
		return fmt.Sprintf("(file %d of %d)", self.files.current+1, n)
	}
	return ""
}

// Go to the next match of the search, in its direction, or the other one if
// reverse is set, going on to the next file, or the previous one, if there
// are no more in the file shown, as alt+n does in less
func (self *app) next_match_in_files(reverse bool, count int) error {
	spans := self.search_spans
	self.search_spans = len(self.files.files) > 1
	defer func() { self.search_spans = spans }()
	return self.next_match(reverse, count)
}

// Go on with the jump in the next file, or the previous one if not forward,
// from its start, or its end, if there is one
func (self *app) jump_to_next_file(j *pending_jump) error {
	self.jump = nil
	s := self.search.Load()
	i := self.files.current + utils.IfElse(j.forward, 1, -1)
	if i < 0 || i >= len(self.files.files) {
		self.message = "Pattern not found: " + s.Query
		return nil
	}
	if err := self.show_file(i); err != nil {
		return err
	}
	if self.files.current != i {
		// it could not be read, which the message tells of
		return nil
	}
	self.jump = &pending_jump{from: Match{Line: utils.IfElse(j.forward, 0, math.MaxInt32), Start: -1}, forward: j.forward, in_files: true, skip: j.skip}
	return self.do_jump()
}
