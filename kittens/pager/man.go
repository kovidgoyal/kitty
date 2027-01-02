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
	"sync"
	"time"
	"unicode/utf8"

	"github.com/kovidgoyal/kitty/tools/tui/loop"
)

var _ = fmt.Print

// With --role=man, the pager shows man pages, as the MANPAGER of man. The
// references to other man pages in them are links, see man_linker, which
// open the pages in the pager, as K does in vim, ctrl+t going back, as in
// vim. A page is formatted by running man, for the width of the window, in
// another goroutine, and shown once it is formatted, or the error of man
// shown, if there is no such page. The pages are formatted again when the
// width of the window changes, see reflow_man_page().

// How long the width of the window must stay the same for the page shown
// to be formatted again for it
var man_reflow_delay = 200 * time.Millisecond

// The man pages opened, while --role=man
type man_pages struct {
	enabled bool
	// The documents to go back to, the last one first
	back []*document
	// The documents of the pages opened, by their names, such as ls(1), so
	// that they are formatted once
	opened map[string]*document
	// The pages of the documents that can be formatted again, with the width
	// they were formatted for
	pages map[*document]*man_page
	// Whether the width of the pages is that of MANWIDTH, rather than of the window
	fixed_width bool
	// The pages formatted by man, or the errors formatting them, once man is
	// done, see on_man_page()
	formatted_lock sync.Mutex
	formatted      []*formatted_man_page
	// The timer to format the page shown again, and the document being
	// formatted again, and for what width, if any
	reflow_timer    loop.IdType
	reflowing       *document
	reflowing_width uint
	// The program to format pages with, in tests
	program string
}

// A man page, and the width it was formatted for, 0 if not known yet
type man_page struct {
	name, section string
	width         uint
}

func (p *man_page) String() string { return man_page_name(p.name, p.section) }

type formatted_man_page struct {
	page   man_page
	output []byte
	err    error
	// The document of the page, if it was formatted again, for another width
	reflowed *document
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

// Show man pages, the first document being that of the page named, as the
// MAN_PN that man-db gives its pager, such as ls(1), which can then be
// formatted again when the width of the window changes, if it was formatted
// for the width of the window, rather than that of MANWIDTH
func (self *app) show_man_pages(name string) {
	self.man.enabled = true
	self.man.fixed_width = os.Getenv("MANWIDTH") != ""
	// the colors of the options for the bold and underlined text
	self.view.SetTextStyle(self.colors.man_text_style)
	if m := man_reference_pat.FindStringSubmatch(name); m != nil && m[0] == name {
		self.add_man_page(self.document, man_page{name: m[1], section: m[2]})
	}
}

func (self *app) add_man_page(d *document, p man_page) {
	if self.man.pages == nil {
		self.man.pages = make(map[*document]*man_page)
	}
	self.man.pages[d] = &p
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
	page := man_page{name: name, section: section}
	if strings.EqualFold(page.String(), self.document.name) {
		// such as the name in the header of the page, in upper case
		return "", nil
	}
	if d := self.man.opened[page.String()]; d != nil {
		if d == self.document {
			return "", nil
		}
		self.man.back = append(self.man.back, self.document)
		return "", self.show_man_document(d)
	}
	self.message = "Formatting " + page.String() + "…"
	self.format_man_page(page, nil)
	return self.message, nil
}

// Format the page with man, for the width of the window, in another
// goroutine, see on_man_page()
func (self *app) format_man_page(page man_page, reflowed *document) {
	program := self.man.program
	if program == "" {
		program = "man"
	}
	args := []string{page.name}
	if page.section != "" {
		args = []string{page.section, page.name}
	}
	cmd := exec.Command(program, args...)
	// formatted with escape codes, or overstruck chars, not paged, as its
	// output is not a terminal
	cmd.Env = append(os.Environ(), "MAN_KEEP_FORMATTING=1", "MANPAGER=cat", "PAGER=cat")
	if !self.man.fixed_width {
		page.width = self.text_columns()
		cmd.Env = append(cmd.Env, fmt.Sprintf("MANWIDTH=%d", page.width))
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	go func() {
		output, err := cmd.Output()
		if err != nil {
			if msg := strings.TrimSpace(stderr.String()); msg != "" {
				err = errors.New(strings.SplitN(msg, "\n", 2)[0])
			}
		}
		self.man.formatted_lock.Lock()
		self.man.formatted = append(self.man.formatted, &formatted_man_page{page: page, output: output, err: err, reflowed: reflowed})
		self.man.formatted_lock.Unlock()
		self.lp.WakeupMainThread()
	}()
}

// Show the pages formatted by man, called on the main thread, once it is done
func (self *app) on_man_page() error {
	if self.help != nil {
		// shown once the help is closed
		return nil
	}
	self.man.formatted_lock.Lock()
	formatted := self.man.formatted
	self.man.formatted = nil
	self.man.formatted_lock.Unlock()
	for _, p := range formatted {
		var err error
		if p.reflowed != nil {
			err = self.on_man_page_reflowed(p)
		} else {
			err = self.on_man_page_opened(p)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (self *app) on_man_page_opened(p *formatted_man_page) error {
	if p.err != nil {
		self.message = fmt.Sprintf("Could not open %s: %s", p.page.String(), p.err)
		return nil
	}
	d := self.new_document(NewSource(), p.page.String())
	if self.man.opened == nil {
		self.man.opened = make(map[string]*document)
	}
	self.man.opened[d.name] = d
	self.add_man_page(d, p.page)
	self.man.back = append(self.man.back, self.document)
	self.message = ""
	return self.show_formatted_man_page(d, p.output)
}

// Show the document, reading the output of man into it
func (self *app) show_formatted_man_page(d *document, output []byte) error {
	d.src.SetTerminalImages(false)
	r, w, err := os.Pipe()
	if err != nil {
		return err
	}
	go func() {
		// the reader reports the errors of reading, a write fails only if
		// the pager stopped reading it
		_, _ = w.Write(output)
		_ = w.Close()
	}()
	if err = self.show_document(d); err != nil {
		r.Close()
		return err
	}
	opts := self.file_opts.input
	opts.highlight, opts.follow, opts.decoders = nil, false, nil
	self.start_reading(r, opts)
	return nil
}

// Show a document of a man page, that was shown before, formatting it again
// if the width of the window changed since
func (self *app) show_man_document(d *document) error {
	if err := self.show_document(d); err != nil {
		return err
	}
	return self.reflow_man_page()
}

// Go back to the page shown before the one opened last, or with a count, that
// many pages, as far as there are pages to go back to, or from a file opened
// from the listing of an archive or folder to the listing, see archive.go
func (self *app) man_back(count int) error {
	if done, err := self.back_to_listing(count); done || err != nil {
		return err
	}
	n := len(self.man.back)
	if n == 0 {
		self.message = "No page to go back to"
		return nil
	}
	i := max(0, n-max(1, count))
	d := self.man.back[i]
	self.man.back = self.man.back[:i]
	return self.show_man_document(d)
}

// Format the page shown again, once the width of the window stays the same
// for man_reflow_delay, if it was formatted for another width. Called when
// the window is resized, and a page is shown again.
func (self *app) reflow_man_page() error {
	if !self.man.enabled || self.man.fixed_width {
		return nil
	}
	if self.man.reflow_timer != 0 {
		self.timers.RemoveTimer(self.man.reflow_timer)
		self.man.reflow_timer = 0
	}
	p := self.man.pages[self.document]
	if p == nil {
		return nil
	}
	if p.width == 0 {
		// the page of STDIN, which man formatted for the width of the window
		p.width = self.text_columns()
	}
	if p.width == self.text_columns() {
		return nil
	}
	id, err := self.timers.AddTimer(man_reflow_delay, false, func(loop.IdType) error {
		self.man.reflow_timer = 0
		d, width := self.document, self.text_columns()
		if p := self.man.pages[d]; p != nil && p.width != width && (self.man.reflowing != d || self.man.reflowing_width != width) {
			self.man.reflowing, self.man.reflowing_width = d, width
			self.format_man_page(*p, d)
		}
		return nil
	})
	self.man.reflow_timer = id
	return err
}

// Show the page formatted again for the width of the window, keeping the
// text shown at the top of the window, replacing the document of it
func (self *app) on_man_page_reflowed(p *formatted_man_page) error {
	old := p.reflowed
	if self.man.reflowing == old && self.man.reflowing_width == p.page.width {
		self.man.reflowing = nil
	}
	if p.err != nil || self.man.pages[old] == nil {
		// the page could not be formatted for the window, it stays as it is
		return nil
	}
	if old != self.document || p.page.width != self.text_columns() {
		// formatted again when shown, or for the width it is now
		return self.reflow_man_page()
	}
	var data bytes.Buffer
	if _, err := old.src.WriteTo(&data); err != nil {
		return err
	}
	d := self.new_document(NewSource(), old.name)
	d.start_line = same_text_line(data.Bytes(), old.view.Position().line, p.output)
	d.was_at_end = false
	delete(self.man.pages, old)
	self.add_man_page(d, p.page)
	if self.man.opened[old.name] == old {
		self.man.opened[old.name] = d
	}
	for i, b := range self.man.back {
		if b == old {
			self.man.back[i] = d
		}
	}
	return self.show_formatted_man_page(d, p.output)
}

// The number of chars that are not blank in each line of the text, which
// can have escape codes and overstruck chars
func nonblank_chars_in_lines(data []byte) []int {
	data = new_overstrike_decoder().decode(data, true)
	counts := []int{0}
	for i := 0; i < len(data); {
		switch b := data[i]; {
		case b == 0x1b:
			end, _, _ := escape_code_at(data[i:])
			i += end
			continue
		case b == '\n':
			counts = append(counts, 0)
		case b > ' ' && b != 0x7f && utf8.RuneStart(b):
			counts[len(counts)-1]++
		}
		i++
	}
	return counts
}

// The line of the text formatted again, in new, that has the first char
// that is not blank of the line of the text, in old. Formatting a man page
// for another width changes only where its lines break, and the blanks
// between words.
func same_text_line(old []byte, line int, new []byte) int {
	before := 0
	for i, n := range nonblank_chars_in_lines(old) {
		if i >= line {
			break
		}
		before += n
	}
	counts := nonblank_chars_in_lines(new)
	for i, n := range counts {
		if before < n {
			return i
		}
		before -= n
	}
	return max(0, len(counts)-1)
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
			// returning it would quit the pager
			msg = err.Error()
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
