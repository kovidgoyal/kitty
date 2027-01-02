// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"bytes"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
)

var _ = fmt.Print

// Filtering, as & does in less: only the lines of the text that match a
// pattern, or that do not, are shown. They are written, with their formatting
// and hyperlinks, to the source of another document, which is shown instead,
// by a goroutine that reads the lines of the text as it grows, as a search
// does. The images of the text are not shown when it is filtered.
type filter struct {
	// The document filtered, the document of the filtered text, and the
	// pattern, as typed
	base    *document
	doc     *document
	pattern string
	re      *regexp.Regexp
	// Whether the lines that do not match are the ones shown
	invert bool

	lock sync.Mutex
	// The number of the line of base that each line of the filtered text is
	lines []int

	cancelled atomic.Bool
	// Signalled when the text filtered changed or ended
	wakeup chan struct{}
}

// A filter of the document for the pattern, a ! before which shows the lines
// that do not match, as in less, which is a regular expression if regex is set
func new_filter(base *document, pattern string, regex, case_sensitive bool) (*filter, error) {
	query, invert := strings.CutPrefix(pattern, "!")
	if query == "" {
		return nil, fmt.Errorf("No pattern to filter with")
	}
	re, err := compile_query(query, regex, case_sensitive)
	if err != nil {
		return nil, err
	}
	return &filter{base: base, pattern: pattern, re: re, invert: invert, wakeup: make(chan struct{}, 1)}, nil
}

// Tell the filter that the text filtered changed or ended
func (self *filter) InputChanged() {
	select {
	case self.wakeup <- struct{}{}:
	default:
	}
}

// Stop filtering
func (self *filter) Cancel() {
	self.cancelled.Store(true)
	self.InputChanged()
}

// The number of the line of the text filtered that the line is, the line
// itself if it is not known
func (self *filter) base_line(line int) int {
	self.lock.Lock()
	defer self.lock.Unlock()
	if line >= 0 && line < len(self.lines) {
		return self.lines[line]
	}
	return line
}

// The line of the filtered text that is the line of the text filtered, or
// the first one after it, the last line if none is
func (self *filter) line_of(base_line int) int {
	self.lock.Lock()
	defer self.lock.Unlock()
	for i, l := range self.lines {
		if l >= base_line {
			return i
		}
	}
	return max(0, len(self.lines)-1)
}

// Write the lines of the text filtered that are to be shown to out, as the
// text grows, until it ended and all of it was read, or the filter is
// cancelled, calling changed after out changed and finished at the end
func (self *filter) run(base_done func() bool, out *Source, changed func(), finished func(error)) {
	src := self.base.src
	var sc *line_scanner
	var buf bytes.Buffer
	var lines []int
	// whether the lines are the last ones, once the text ended
	last := false
	add := func(line int, text []byte) bool {
		if last && line == sc.w.last_line() && len(text) == 0 {
			// not a line, there is nothing after the last newline
			return true
		}
		if self.re.Match(text) != self.invert {
			for _, row := range sc.ansi {
				buf.WriteString(row)
			}
			buf.WriteByte('\n')
			lines = append(lines, line)
		}
		return true
	}
	for !self.cancelled.Load() {
		// read before parsing, so that all of the text is parsed once it ended
		ended := base_done()
		generation, _, _ := src.State()
		if sc == nil || generation != sc.w.generation {
			restarted := sc != nil
			var err error
			lines, unchanged := 0, false
			if sc != nil {
				lines, unchanged = src.Unchanged(sc.w.generation)
			}
			var cp checkpoint
			if unchanged {
				_, cp, unchanged = src.CheckpointForLine(generation, lines)
			}
			if unchanged {
				// only the lines from the checkpoint before the first that
				// changed are filtered again, as when the tail of live input
				// is replaced, see Source.Truncate()
				sc, err = new_line_scanner_at(src, generation, cp.line)
			} else {
				sc, err = new_line_scanner(src, generation)
			}
			if err != nil {
				finished(fmt.Errorf("Filtering failed: %w", err))
				return
			}
			sc.with_ansi = true
			if unchanged {
				self.lock.Lock()
				n := sort_index(self.lines, func(l int) bool { return l >= cp.line })
				dropped := n < len(self.lines)
				self.lines = self.lines[:n]
				self.lock.Unlock()
				if dropped {
					out.TruncateToLine(n)
					changed()
				}
			} else if restarted {
				// the text started again, such as a file that was truncated
				self.lock.Lock()
				self.lines = nil
				self.lock.Unlock()
				out.Clear()
				changed()
			}
		}
		parsed := false
		for range search_batch {
			if !sc.w.parse_more() {
				break
			}
			parsed = true
			sc.collect(false, false, add)
		}
		at_end := !parsed && ended
		if !parsed {
			last = at_end
			sc.collect(at_end, true, add)
		}
		if buf.Len() > 0 {
			// the numbers of the lines are known before the lines are
			self.lock.Lock()
			self.lines = append(self.lines, lines...)
			self.lock.Unlock()
			out.Feed(buf.Bytes())
			buf.Reset()
			lines = lines[:0]
			changed()
		}
		if at_end {
			finished(nil)
			return
		}
		if !parsed {
			<-self.wakeup
		}
	}
}

// Filter the text again, after the document filtered was restyled, so that
// the filtered text, which has the same lines, has its formatting, see
// Source.Restyle(). Called by the goroutine that restyled the document.
func (self *app) refilter(base *document) {
	f := self.filtering.Load()
	if f == nil || f.base != base || !f.doc.input_done.Load() {
		// a filter that is not done starts again, as the generation of the
		// text it filters changed, see filter.run()
		return
	}
	g := &filter{base: base, re: f.re, invert: f.invert, wakeup: make(chan struct{}, 1)}
	out := NewSource()
	var err error
	g.run(func() bool { return true }, out, func() {}, func(e error) { err = e })
	var buf bytes.Buffer
	if err == nil {
		_, err = out.WriteTo(&buf)
	}
	f.lock.Lock()
	same := slices.Equal(f.lines, g.lines)
	f.lock.Unlock()
	if err == nil && !same {
		err = fmt.Errorf("the lines filtered changed")
	}
	if err != nil {
		err = fmt.Errorf("Could not filter the text highlighted again: %w", err)
		f.doc.background_error.Store(&err)
	} else {
		f.doc.src.Restyle(buf.Bytes())
	}
	self.on_input_changed(f.doc)
}

// Show only the lines of the text that match the pattern, or that do not, if
// it starts with !, or all of them again, if it is empty
func (self *app) start_filter(pattern string) error {
	base := self.document
	if self.filter != nil {
		// a filter replaces the one of the text shown
		base = self.filter.base
	}
	if pattern == "" {
		return self.stop_filter()
	}
	f, err := new_filter(base, pattern, self.regex, self.case_sensitive)
	if err != nil {
		self.message = err.Error()
		return nil
	}
	if old := self.filtering.Swap(f); old != nil {
		old.Cancel()
	}
	d := self.new_document(NewSource(), base.name)
	if base.src.PrivateLinks() {
		d.src.SetPrivateLinks()
	}
	d.filter, f.doc = f, d
	go f.run(base.input_done.Load, d.src, func() { self.on_input_changed(d) }, func(err error) { self.input_finished(d, err) })
	return self.show_document(d)
}

// Show all of the lines of the text shown filtered again, with the line of
// the filtered text that was shown first at the top
func (self *app) stop_filter() error {
	f := self.filter
	if f == nil {
		return nil
	}
	self.filtering.Store(nil)
	f.Cancel()
	top := -1
	if len(self.frame.Info) > 0 {
		top = f.base_line(self.frame.Info[0].Line)
	}
	if err := self.show_document(f.base); err != nil {
		return err
	}
	if top > -1 {
		if err := self.view.ScrollToLine(top); err != nil {
			return err
		}
	}
	return self.draw()
}

// The number of the line, as shown in the gutter, counting from one, the
// number of the line of the text filtered, if the text is filtered
func (self *document) line_number(line int) int {
	if self.filter != nil {
		line = self.filter.base_line(line)
	}
	return line + 1
}
