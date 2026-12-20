// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"fmt"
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

// The files given, and their documents, nil for those not shown yet, and the
// one shown, see show_file()
type file_list struct {
	paths   []string
	docs    []*document
	current int
}

// Show the files, the first one is the document shown
func (self *app) set_files(paths []string) {
	self.files.paths = paths
	self.files.docs = make([]*document, len(paths))
	if len(paths) > 0 {
		self.files.docs[0] = self.document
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
	return self.show_file_named(i, "")
}

// Show the file, as show_file() does, with the name, if it is read, the path
// of the file for an empty name
func (self *app) show_file_named(i int, name string) error {
	fl := &self.files
	if i < 0 || i >= len(fl.paths) {
		return nil
	}
	if self.filter != nil {
		// a filter is of the file shown
		if err := self.stop_filter(); err != nil {
			return err
		}
	}
	if d := fl.docs[i]; d != nil {
		fl.current = i
		return self.show_document(d)
	}
	path := fl.paths[i]
	f, err := os.Open(path)
	if err != nil {
		self.message = err.Error()
		return nil
	}
	if tty.IsTerminal(f.Fd()) {
		f.Close()
		self.message = path + " is a terminal, not paging it"
		return nil
	}
	src := NewSource()
	// only kitty gives the pager images, of the scrollback, which is STDIN
	src.SetTerminalImages(false)
	d := self.new_document(src, utils.IfElse(name == "", path, name))
	d.input_path = path
	fl.docs[i], fl.current = d, i
	if err = self.show_document(d); err != nil {
		f.Close()
		return err
	}
	opts := self.file_opts.input
	if self.file_opts.highlight && !opts.follow {
		opts.highlight = &highlight_spec{path: path, syntax: self.file_opts.syntax}
	}
	self.start_reading(f, opts)
	return nil
}

// Show the file that is n after the one shown, before it if negative
func (self *app) next_file(n int) error {
	fl := &self.files
	if len(fl.paths) < 2 {
		self.message = "There is only one file"
		return nil
	}
	i := fl.current + n
	if i < 0 || i >= len(fl.paths) {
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
		if self.input_path == "" {
			self.message = "No file to read again"
			return nil
		}
		if len(fl.paths) == 0 {
			self.set_files([]string{self.input_path})
		}
		// the file is read again, from its start, with the name it has,
		// which is that of --title for the first one
		name := fl.docs[fl.current].name
		fl.docs[fl.current] = nil
		return self.show_file_named(fl.current, name)
	}
	if i := slices.Index(fl.paths, path); i > -1 {
		return self.show_file(i)
	}
	at := fl.current + 1
	if len(fl.paths) == 0 {
		// the input was STDIN, which is not a file that can be shown again
		at = 0
	}
	fl.paths = slices.Insert(fl.paths, at, path)
	fl.docs = slices.Insert(fl.docs, at, nil)
	if err := self.show_file(at); err != nil {
		return err
	}
	if fl.docs[at] == nil {
		// it could not be read, which the message tells of
		fl.paths = slices.Delete(fl.paths, at, at+1)
		fl.docs = slices.Delete(fl.docs, at, at+1)
	}
	return nil
}

// A description of the files, for the status line, with the one shown in brackets
func (self *app) files_text() string {
	parts := make([]string, len(self.files.paths))
	for i, p := range self.files.paths {
		parts[i] = utils.IfElse(i == self.files.current, "["+p+"]", p)
	}
	return strings.Join(parts, " ")
}

// Which file of the files is shown, for the status line, empty if there is only one
func (self *app) file_status() string {
	if n := len(self.files.paths); n > 1 {
		return fmt.Sprintf("(file %d of %d)", self.files.current+1, n)
	}
	return ""
}

// Go to the next match of the search, in its direction, or the other one if
// reverse is set, going on to the next file, or the previous one, if there
// are no more in the file shown, as alt+n does in less
func (self *app) next_match_in_files(reverse bool) error {
	spans := self.search_spans
	self.search_spans = len(self.files.paths) > 1
	defer func() { self.search_spans = spans }()
	return self.next_match(reverse)
}

// Go on with the jump in the next file, or the previous one if not forward,
// from its start, or its end, if there is one
func (self *app) jump_to_next_file(j *pending_jump) error {
	self.jump = nil
	s := self.search.Load()
	i := self.files.current + utils.IfElse(j.forward, 1, -1)
	if i < 0 || i >= len(self.files.paths) {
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
	self.jump = &pending_jump{from: Match{Line: utils.IfElse(j.forward, 0, math.MaxInt32), Start: -1}, forward: j.forward, in_files: true}
	return self.do_jump()
}
