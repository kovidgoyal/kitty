// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync/atomic"
)

var _ = fmt.Print

// With --role=man, the pager shows man pages, as the MANPAGER of man. The
// references to other man pages in them are links, see man_linker, which
// open the pages in the pager, as K does in vim, ctrl+t going back, as in
// vim. A page is formatted by running man, for the width of the window, in
// another goroutine, and shown once it is formatted, or the error of man
// shown, if there is no such page.

// The man pages opened, while --role=man
type man_pages struct {
	enabled bool
	// The documents to go back to, the last one first
	back []*document
	// The documents of the pages opened, by their names, such as ls(1), so
	// that they are formatted once
	opened map[string]*document
	// The page formatted by man, or the error formatting it, once man is
	// done, see on_man_page()
	formatted atomic.Pointer[formatted_man_page]
	// The program to format pages with, in tests
	program string
}

type formatted_man_page struct {
	name   string
	output []byte
	err    error
}

// A page of the URL of a link to one, such as man:ls(1) or man:ls
var man_url_pat = regexp.MustCompile(`^man:([^()/\s]+)(?:\(([^()/\s]+)\))?$`)

// The name and section of the page of the URL, ok is false if it is not
// the URL of a man page
func parse_man_url(url string) (name, section string, ok bool) {
	m := man_url_pat.FindStringSubmatch(url)
	if m == nil {
		return "", "", false
	}
	return m[1], m[2], true
}

// The name of the page shown, such as ls(1)
func man_page_name(name, section string) string {
	if section == "" {
		return name
	}
	return name + "(" + section + ")"
}

// Open the page of the URL in the pager, if it is the URL of a man page and
// the pager shows man pages, returning whether it does, and the message to
// show, see open_man_page()
func (self *app) open_man_url(url string) (opened bool, msg string, err error) {
	name, section, ok := parse_man_url(url)
	if !ok || !self.man.enabled {
		return false, "", nil
	}
	msg, err = self.open_man_page(name, section)
	return true, msg, err
}

// Show the page, formatting it with man, unless it was shown before,
// returning the message to show while it is formatted
func (self *app) open_man_page(name, section string) (string, error) {
	// man reads files other than the ones given, as :e does
	if self.is_disabled(feature_examine) {
		return self.message, nil
	}
	page := man_page_name(name, section)
	if strings.EqualFold(page, self.document.name) {
		// such as the name in the header of the page, in upper case
		return "", nil
	}
	if d := self.man.opened[page]; d != nil {
		if d == self.document {
			return "", nil
		}
		self.man.back = append(self.man.back, self.document)
		return "", self.show_document(d)
	}
	self.message = "Formatting " + page + "…"
	program := self.man.program
	if program == "" {
		program = "man"
	}
	args := []string{name}
	if section != "" {
		args = []string{section, name}
	}
	cmd := exec.Command(program, args...)
	// formatted with escape codes, or overstruck chars, for the width of the
	// window, not paged, as its output is not a terminal
	cmd.Env = append(os.Environ(), "MAN_KEEP_FORMATTING=1", fmt.Sprintf("MANWIDTH=%d", self.text_columns()), "MANPAGER=cat", "PAGER=cat")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	go func() {
		output, err := cmd.Output()
		if err != nil {
			if msg := strings.TrimSpace(stderr.String()); msg != "" {
				err = errors.New(strings.SplitN(msg, "\n", 2)[0])
			}
		}
		self.man.formatted.Store(&formatted_man_page{name: page, output: output, err: err})
		self.lp.WakeupMainThread()
	}()
	return self.message, nil
}

// Show the page formatted by man, called on the main thread, once it is done
func (self *app) on_man_page() error {
	if self.help != nil {
		// shown once the help is closed
		return nil
	}
	p := self.man.formatted.Swap(nil)
	if p == nil {
		return nil
	}
	if p.err != nil {
		self.message = fmt.Sprintf("Could not open %s: %s", p.name, p.err)
		return nil
	}
	r, w, err := os.Pipe()
	if err != nil {
		return err
	}
	go func() {
		// the reader reports the errors of reading, a write fails only if
		// the pager stopped reading it
		_, _ = w.Write(p.output)
		_ = w.Close()
	}()
	src := NewSource()
	src.SetTerminalImages(false)
	d := self.new_document(src, p.name)
	if self.man.opened == nil {
		self.man.opened = make(map[string]*document)
	}
	self.man.opened[p.name] = d
	self.man.back = append(self.man.back, self.document)
	self.message = ""
	if err = self.show_document(d); err != nil {
		r.Close()
		return err
	}
	opts := self.file_opts.input
	opts.highlight, opts.follow, opts.decoders = nil, false, nil
	self.start_reading(r, opts)
	return nil
}

// Go back to the page shown before the one opened last
func (self *app) man_back() error {
	n := len(self.man.back)
	if n == 0 {
		self.message = "No page to go back to"
		return nil
	}
	d := self.man.back[n-1]
	self.man.back = self.man.back[:n-1]
	return self.show_document(d)
}

// Open the hyperlink at the cursor of cursor mode, as ctrl+] and K do in vim,
// the man page of a reference opening in the pager, see open_url(), or,
// while showing man pages, the man page of the word at the cursor, if it is
// not in a hyperlink, in response to the key event with the serial
func (self *app) open_at_cursor(serial uint32) error {
	vs := self.visual
	if l := self.link_at(vs.x, vs.y); l.url != "" {
		msg, err := self.open_url(l.url, l.text, serial)
		if err != nil {
			return err
		}
		self.message = msg
		return self.draw()
	}
	if !self.man.enabled {
		self.message = "No link at the cursor"
		return self.draw()
	}
	word, _, _, found := self.cursor_word()
	if word = strings.TrimRight(word, ".,:;?&=%#~"); !found || word == "" {
		self.message = "No word under the cursor"
		return self.draw()
	}
	name, section := word, ""
	if m := man_reference_pat.FindStringSubmatch(word); m != nil && m[0] == word {
		name, section = m[1], m[2]
	}
	msg, err := self.open_man_page(name, section)
	if err != nil {
		return err
	}
	self.message = msg
	return self.draw()
}
