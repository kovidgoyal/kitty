// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"bytes"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"unicode"

	"github.com/kovidgoyal/kitty/tools/utils"
)

var _ = fmt.Print

// A match of a search, a range of bytes of the text of a line, see
// line_text. It does not depend on the layout of the lines.
type Match struct {
	Line       int
	Start, End int
}

func compare_matches(a, b Match) int {
	if a.Line != b.Line {
		return a.Line - b.Line
	}
	return a.Start - b.Start
}

// The regular expression for a query. A query that has no upper case
// letters is case insensitive, unless case_sensitive is set. The query is a
// regular expression if regex is set, otherwise it is the text to find.
func compile_query(query string, regex, case_sensitive bool) (*regexp.Regexp, error) {
	if query == "" {
		return nil, fmt.Errorf("Nothing to search for")
	}
	pattern := query
	if !regex {
		pattern = regexp.QuoteMeta(query)
	}
	if !case_sensitive && !has_upper_case_text(query, regex) {
		pattern = "(?i)" + pattern
	}
	return regexp.Compile(pattern)
}

// Whether the query has an upper case letter in the text it finds, so
// that, in a regular expression, the letters of escapes such as \S or
// \p{Lu}, of hex codes and the names of groups do not count
func has_upper_case_text(query string, regex bool) bool {
	if !regex {
		return strings.ContainsFunc(query, unicode.IsUpper)
	}
	r := []rune(query)
	// skip the runes from i up to the first of the closing ones, inclusive
	skip_to := func(i int, closing string) int {
		for i < len(r) && !strings.ContainsRune(closing, r[i]) {
			i++
		}
		return i
	}
	for i := 0; i < len(r); i++ {
		switch {
		case r[i] == '\\' && i+1 < len(r):
			i++
			switch r[i] {
			case 'Q':
				// the text up to \E is found as it is
				end := strings.Index(string(r[i+1:]), `\E`)
				literal := string(r[i+1:])
				if end > -1 {
					literal = literal[:end]
				}
				if strings.ContainsFunc(literal, unicode.IsUpper) {
					return true
				}
				i += len([]rune(literal)) + 2
			case 'p', 'P', 'x':
				// \pL, \p{Greek}, \x4A, \x{4A}
				if i+1 < len(r) && r[i+1] == '{' {
					i = skip_to(i+1, "}")
				} else if r[i] == 'x' {
					i += 2
				} else {
					i++
				}
			}
		case r[i] == '(' && i+1 < len(r) && r[i+1] == '?':
			// flags, and the names of groups, such as (?i) or (?P<Name>
			i = skip_to(i+2, ">):")
		case unicode.IsUpper(r[i]):
			return true
		}
	}
	return false
}

// Whether an empty match of the expression in a line without text is one to
// find, as for ^$. It is not if the expression also matches no text in a line
// that has some, as x* and ^ do, which would find every blank line. The line
// it is tried on is a char from a private use area, which queries do not have.
func finds_blank_lines(re *regexp.Regexp) bool {
	return !slices.ContainsFunc(re.FindAllStringIndex("\ue000", -1), func(m []int) bool { return m[0] == m[1] })
}

// The matches of the regular expression in the text of a line, at most the
// first most of them if most is not negative. Matches are not empty, except
// in a line without text, see finds_blank_lines(). Empty matches count towards
// most, so only use it with expressions that cannot match empty text.
func find_in_line(re *regexp.Regexp, line int, text []byte, ans []Match, most int) []Match {
	for _, m := range re.FindAllIndex(text, most) {
		if m[1] > m[0] || len(text) == 0 && finds_blank_lines(re) {
			ans = append(ans, Match{line, m[0], m[1]})
		}
	}
	return ans
}

// The matches of query in the text of a line, which cannot overlap, at most
// the first most of them if most is not negative
func find_text_in_line(query []byte, line int, text []byte, ans []Match, most int) []Match {
	for start := 0; most != 0; most-- {
		idx := bytes.Index(text[start:], query)
		if idx < 0 {
			break
		}
		start += idx
		ans = append(ans, Match{line, start, start + len(query)})
		start += len(query)
	}
	return ans
}

func is_ascii(s string) bool {
	for i := range len(s) {
		if s[i] > 0x7f {
			return false
		}
	}
	return true
}

func ascii_to_lower(b []byte) {
	for i, c := range b {
		if 'A' <= c && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
}

// The most matches that are kept, a search with more stops there
const max_matches = 1 << 18

// The number of columns lines are laid out at to get their text for a
// search. The text does not depend on it, see line_text.
const search_columns = 256

// The number of rows of history of the window a search lays out lines in.
// The rows of a line are added to its text as they are laid out, a parse
// step at a time, which adds at most a few hundred rows, see parse_step, so
// that long lines need not fit in it.
const search_history = 2048

// The number of parse steps between checks for new matches and cancellation
const search_batch = 64

// A search of the input, which finds all the matches in a goroutine, as the
// input grows. Its methods are safe to call from different goroutines.
type Search struct {
	re    *regexp.Regexp
	Query string
	Regex bool
	// Whether the search is case sensitive, whatever the query is
	CaseSensitive bool
	// Whether the matches are the lines that do not match, each a match of
	// no text at the start of its line, as with ! in less, see invert()
	Invert bool
	src    *Source
	// The most matches that are kept, see max_matches
	limit int
	// Whether to use run_plain(), which tests turn off to compare the results
	plain bool

	lock sync.Mutex
	// The generation of the input that was searched, see Source.Clear()
	generation uint64
	matches    []Match
	// Whether there are more matches than are kept
	truncated bool
	// Whether all the input was searched, and the number of lines from the
	// first that were searched
	done     bool
	searched int
	// Why the search stopped before it was done, if it failed
	err error

	cancelled atomic.Bool
	// Signalled when the input changed or ended
	wakeup chan struct{}
}

// A search of the input for the query, which is started by run(), that
// ignores case if the query has no upper case letters
func NewSearch(src *Source, query string, regex bool) (*Search, error) {
	return new_search(src, query, regex, false)
}

// A search of the input for the query, as NewSearch(), which is case
// sensitive, whatever the query is, if case_sensitive is set
func new_search(src *Source, query string, regex, case_sensitive bool) (*Search, error) {
	re, err := compile_query(query, regex, case_sensitive)
	if err != nil {
		return nil, err
	}
	return &Search{re: re, Query: query, Regex: regex, CaseSensitive: case_sensitive, src: src, limit: max_matches, plain: true, wakeup: make(chan struct{}, 1)}, nil
}

// Find the lines that do not match, before the search is run
func (self *Search) invert() {
	self.Invert = true
}

// A search of the source for what the search searches for, to be run
func (self *Search) clone_for(src *Source) *Search {
	ans, _ := new_search(src, self.Query, self.Regex, self.CaseSensitive)
	if self.Invert {
		ans.invert()
	}
	return ans
}

// Tell the search that the input changed or ended, so that it searches what is new
func (self *Search) InputChanged() {
	select {
	case self.wakeup <- struct{}{}:
	default:
	}
}

// Stop the search
func (self *Search) Cancel() {
	self.cancelled.Store(true)
	self.InputChanged()
}

// Lays out the input from its start, to get the text of its lines, see line_text
type line_scanner struct {
	w *window
	// The line whose text is being collected, and the next of its rows to add to it
	line, next_row int
	text           line_text
	// The rows of the line, with the escape codes of their formatting and
	// hyperlinks, if with_ansi is set, see filter.go
	with_ansi bool
	ansi      []string
	// Whether it is known that there is no scaled text
	no_scaled_text bool
}

func new_line_scanner(src *Source, generation uint64) (*line_scanner, error) {
	w, err := new_window(src, generation, checkpoint{safe: true, clear_of_images: true}, layout{wrap: true, columns: search_columns}, search_history, nil)
	if err != nil {
		return nil, err
	}
	return &line_scanner{w: w, text: line_text{text_only: true}}, nil
}

// A scanner that starts at the checkpoint of the source for the line, so
// that the lines before it are not laid out
func new_line_scanner_at(src *Source, generation uint64, line int) (*line_scanner, error) {
	_, cp, ok := src.CheckpointForLine(generation, line)
	if !ok {
		return nil, fmt.Errorf("The text was replaced")
	}
	w, err := new_window(src, generation, cp, layout{wrap: true, columns: search_columns}, search_history, nil)
	if err != nil {
		return nil, err
	}
	return &line_scanner{w: w, line: cp.line, text: line_text{text_only: true}}, nil
}

// The text of the lines, from first up to and including last, without their
// formatting, see line_text, fewer at the end of the input
func line_texts(src *Source, first, last int) ([]string, error) {
	generation, _, _ := src.State()
	first = max(0, first)
	sc, err := new_line_scanner_at(src, generation, first)
	if err != nil {
		return nil, err
	}
	ans := make([]string, 0, max(0, last-first+1))
	found := func(line int, text []byte) bool {
		if line >= first && line <= last {
			ans = append(ans, string(text))
		}
		return line < last
	}
	for sc.line <= last && sc.w.parse_more() {
		sc.collect(false, false, found)
	}
	if sc.line <= last {
		sc.collect(true, true, found)
	}
	return ans, nil
}

// The number of lines read at a time by scan_lines()
const scan_batch = 256

// The first line from the line, or the last one before it, if not forward,
// for whose text, see line_texts(), found is true, -1 if there is none, of
// the first num_lines lines
func scan_lines(src *Source, num_lines, line int, forward bool, found func(text string, line int) bool) (int, error) {
	for start := line; ; {
		first, last := start, start+scan_batch-1
		if !forward {
			first, last = start-scan_batch+1, start
		}
		first, last = max(0, first), min(last, num_lines-1)
		if first > last {
			return -1, nil
		}
		texts, err := line_texts(src, first, last)
		if err != nil || len(texts) == 0 {
			return -1, err
		}
		for k := range texts {
			i := utils.IfElse(forward, k, len(texts)-1-k)
			if found(texts[i], first+i) {
				return first + i, nil
			}
		}
		start = utils.IfElse(forward, last+1, first-1)
	}
}

// The row from which rows can still change, as text drawn later can only
// change the rows of the cursor and below it, and the rows above it that the
// multiline chars that take up those rows are in, see window.parse_to_row().
// Checking for such chars is skipped unless check_multiline is set.
func (self *line_scanner) incomplete_from(check_multiline bool) int {
	w := self.w
	cursor := w.h.cursor_row()
	if !check_multiline {
		return cursor - unsafe_lines
	}
	if self.no_scaled_text {
		return cursor
	}
	limit := min(w.num_rows(), cursor+unsafe_lines)
	for row := max(w.first_row(), cursor-unsafe_lines); row < limit; row++ {
		if has_multiline_cells(w.row_line(row).Cells) {
			return cursor - unsafe_lines
		}
	}
	return cursor
}

// Add the rows that are complete to the text of the lines, calling found
// with the text of each line that is complete, until it returns false. All
// rows are complete once the input ended, see incomplete_from() otherwise.
func (self *line_scanner) collect(ended, check_multiline bool, found func(line int, text []byte) bool) {
	w := self.w
	complete := math.MaxInt
	if !ended {
		complete = self.incomplete_from(check_multiline)
	}
	for self.line <= w.last_line() {
		first, limit, line_ended := w.line_start(self.line), 0, ended
		if self.line < w.last_line() {
			limit, line_ended = w.line_start(self.line+1), true
		} else {
			limit = w.num_rows()
		}
		// rows that are not in the history any more are lost, which cannot
		// happen as the rows are added after every parse step
		self.next_row = max(self.next_row, first, w.first_row())
		for upto := min(limit, complete); self.next_row < upto; self.next_row++ {
			self.text.append_row(w.row_line(self.next_row), self.next_row)
			if self.with_ansi {
				self.ansi = append(self.ansi, w.text_rect(self.next_row, self.next_row+1, 0, w.layout.columns)...)
			}
		}
		if !line_ended || self.next_row < limit {
			break
		}
		keep_going := found(self.line, self.text.text)
		self.text.reset()
		self.ansi = self.ansi[:0]
		self.line++
		w.forget_lines_before(self.line)
		if !keep_going {
			return
		}
	}
}

// Start the search of the generation of the input over, without matches.
// Returns whether it searched another generation before.
func (self *Search) restart(generation uint64) (restarted bool) {
	self.lock.Lock()
	defer self.lock.Unlock()
	restarted = self.generation != 0
	self.generation, self.matches, self.truncated, self.done, self.searched = generation, nil, false, false, 0
	return
}

// Go on with the search in the generation of the input, keeping the matches
// in the lines before line, which are those of the generation searched, see
// Source.Unchanged(). Returns whether matches were dropped, and the number kept.
func (self *Search) resume(generation uint64, line int) (dropped bool, kept int) {
	self.lock.Lock()
	defer self.lock.Unlock()
	n := sort_index(self.matches, func(m Match) bool { return m.Line >= line })
	dropped = n < len(self.matches)
	self.generation, self.matches = generation, self.matches[:n]
	self.searched, self.truncated, self.done = min(self.searched, line), false, false
	return dropped, n
}

// Keep the matches found, and the number of lines from the first that were
// searched. The search is done if at_end, or if there are more matches than
// are kept, which are dropped. changed is called if there are new matches or
// the search is done. Returns the number of matches kept and whether the
// search is done.
func (self *Search) keep(found []Match, searched int, at_end bool, changed func()) (kept int, done bool) {
	self.lock.Lock()
	if room := self.limit - len(self.matches); len(found) > room {
		found, self.truncated, at_end = found[:room], true, true
	}
	self.matches = append(self.matches, found...)
	kept = len(self.matches)
	self.searched, self.done = searched, at_end
	self.lock.Unlock()
	if len(found) > 0 || at_end {
		changed()
	}
	return kept, at_end
}

// Find the matches in the input, as it grows, until the input has ended and
// all of it was searched, or the search is cancelled. changed is called when
// there are new matches or the search is done.
func (self *Search) run(input_done func() bool, changed func()) {
	if self.plain && input_done() && self.run_plain(changed) {
		return
	}
	var sc *line_scanner
	// the matches found since they were last added to self.matches, and
	// the number of those, which only this goroutine changes
	var found []Match
	kept := 0
	// one match more than are kept is looked for, to know if there are more
	too_many := func() bool { return kept+len(found) > self.limit }
	// whether the lines are the last ones, once the input ended
	last := false
	add_matches := func(line int, text []byte) bool {
		if last && line == sc.w.last_line() && len(text) == 0 {
			// not a line, there is nothing after the last newline
			return !too_many()
		}
		if self.Invert {
			if !self.re.Match(text) {
				found = append(found, Match{line, 0, 0})
			}
			return !too_many()
		}
		most := -1
		if !self.Regex {
			// the query is not empty and is literal text, so it cannot
			// match empty text, and only the matches needed are looked for
			most = self.limit + 1 - kept - len(found)
		}
		found = find_in_line(self.re, line, text, found, most)
		return !too_many()
	}
	for !self.cancelled.Load() {
		// read before parsing, so that all of the input is parsed once it ended
		ended := input_done()
		generation, _, num_lines := self.src.State()
		if sc == nil || generation != sc.w.generation {
			var err error
			lines, unchanged := 0, false
			if sc != nil {
				lines, unchanged = self.src.Unchanged(sc.w.generation)
			}
			if unchanged {
				// only the lines from the checkpoint before the first that
				// changed are searched again, as when the tail of live input
				// is replaced, see Source.Truncate()
				var cp checkpoint
				if _, cp, unchanged = self.src.CheckpointForLine(generation, lines); unchanged {
					if sc, err = new_line_scanner_at(self.src, generation, cp.line); err == nil {
						found = found[:0]
						var dropped bool
						if dropped, kept = self.resume(generation, cp.line); dropped {
							changed()
						}
					}
				}
			}
			if !unchanged {
				sc, err = new_line_scanner(self.src, generation)
				if err == nil {
					found, kept = found[:0], 0
					if self.restart(generation) {
						changed()
					}
				}
			}
			if err != nil {
				self.lock.Lock()
				self.err, self.done = fmt.Errorf("Searching failed: %w", err), true
				self.lock.Unlock()
				changed()
				return
			}
		}
		parsed := false
		for range search_batch {
			if !sc.w.parse_more() {
				break
			}
			parsed = true
			// the input ended only once all of it was parsed
			sc.collect(false, false, add_matches)
			if too_many() {
				break
			}
		}
		at_end := !parsed && ended
		if !parsed {
			// all of the input there is was parsed, so search the lines
			// that ended, unless what is drawn next can change them
			last = at_end
			sc.collect(at_end, true, add_matches)
		}
		// the lines without text after the last newline do not count
		kept, at_end = self.keep(found, min(sc.line, num_lines), at_end, changed)
		found = found[:0]
		if at_end {
			return
		}
		if !parsed {
			<-self.wakeup
		}
	}
}

// Whether a line of the input has backspaces that can change the rows above
// it, see can_move_to_row_above(). True also if the input changed.
func (self *Search) has_backspace_to_row_above(generation uint64, size int64) bool {
	var partial []byte // the start of a line, which continues in the next chunk
	for offset := int64(0); offset < size && !self.cancelled.Load(); {
		data := self.src.DataAt(generation, offset, chunk_size)
		if data == nil {
			return true
		}
		data = data[:min(int64(len(data)), size-offset)]
		offset += int64(len(data))
		for len(data) > 0 {
			if len(partial) == 0 {
				// skip to the line of the next backspace, or else to the last line
				end := bytes.IndexByte(data, '\b')
				if end < 0 {
					end = len(data)
				}
				data = data[bytes.LastIndexByte(data[:end], '\n')+1:]
			}
			idx := bytes.IndexByte(data, '\n')
			if idx < 0 {
				partial = append(partial, data...)
				break
			}
			line := data[:idx]
			if len(partial) > 0 {
				partial = append(partial, line...)
				line, partial = partial, partial[:0]
			}
			if can_move_to_row_above(line) {
				return true
			}
			data = data[idx+1:]
		}
	}
	return can_move_to_row_above(partial)
}

// Search all of the input, if it has ended, laying out only the lines for which
// unstyled_text() fails, which is a lot faster. Returns false if the input changed, or if
// the text of a line can depend on other lines, because of scaled text or backspaces.
func (self *Search) run_plain(changed func()) bool {
	generation, size, num_lines := self.src.State()
	// checked before any matches are kept, as run() would start over
	if self.src.HasScaledText(generation) || self.has_backspace_to_row_above(generation, size) {
		return false
	}
	sc, err := new_line_scanner(self.src, generation)
	if err != nil {
		return false
	}
	sc.no_scaled_text = true
	self.restart(generation)
	var found []Match
	var partial []byte // the start of a line, which continues in the next chunk
	var buf []byte
	line, kept, done := 0, 0, false
	// A literal ASCII query is found as text, which is faster than with the
	// regexp. A query with no upper case letters, which is not case
	// sensitive, is found in lower case, in the lower case text of the
	// lines. That gives the same matches as the regexp if the query and the
	// line are ASCII.
	literal := !self.Regex && !self.Invert && is_ascii(self.Query)
	fold := literal && !self.CaseSensitive && !has_upper_case_text(self.Query, false)
	query, lower := []byte(self.Query), []byte(nil)
	if fold {
		ascii_to_lower(query)
	}
	search := func(text []byte, ascii bool) {
		switch {
		case self.Invert:
			if !self.re.Match(text) {
				found = append(found, Match{line, 0, 0})
			}
		case !literal || fold && !ascii:
			most := -1
			if !self.Regex {
				// see run()
				most = self.limit + 1 - kept - len(found)
			}
			found = find_in_line(self.re, line, text, found, most)
		case fold:
			lower = append(lower[:0], text...)
			ascii_to_lower(lower)
			text = lower
			fallthrough
		default:
			found = find_text_in_line(query, line, text, found, self.limit+1-kept-len(found))
		}
		line++
	}
	at_end := false
	search_laid_out := func(l int, text []byte) bool {
		// there is no line after the last newline
		if !at_end || l < sc.w.last_line() || len(text) > 0 {
			search(text, false)
		}
		return true
	}
	// whether the last line laid out has not ended, as its newline was in an escape code
	unfinished := false
	// the number of bytes laid out whose lines were not searched yet
	uncollected := 0
	collect := func() {
		if uncollected > 0 {
			sc.collect(false, !unfinished, search_laid_out)
			uncollected = 0
		}
	}
	search_data := func(data []byte) bool {
		line_data, has_newline := bytes.CutSuffix(data, []byte{'\n'})
		if !unfinished {
			var text []byte
			var ascii, ok bool
			if text, buf, ascii, ok = unstyled_text(line_data, buf); ok {
				collect()
				if has_newline || len(text) > 0 {
					search(text, ascii)
				}
				return true
			}
		}
		// the line can be part of an earlier one, whose backspaces were not
		// checked together with its
		if unfinished && bytes.IndexByte(data, '\b') > -1 {
			return false
		}
		last_line := sc.w.last_line()
		// a line can be very long
		for len(data) > 0 {
			if self.cancelled.Load() {
				return false
			}
			n := min(len(data), parse_step)
			sc.w.h.parser.Parse(data[:n])
			if uncollected += n; uncollected >= parse_step {
				sc.collect(false, false, search_laid_out)
			}
			data = data[n:]
		}
		if unfinished = sc.w.last_line() == last_line; uncollected >= parse_step {
			collect()
		}
		return true
	}
	for offset := int64(0); offset < size; {
		if self.cancelled.Load() {
			return true
		}
		data := self.src.DataAt(generation, offset, chunk_size)
		if data == nil {
			return false
		}
		data = data[:min(int64(len(data)), size-offset)]
		offset += int64(len(data))
		for len(data) > 0 && kept+len(found) <= self.limit {
			// most lines are plain text, whose end is found while checking that they are
			if len(partial) == 0 && !unfinished {
				if n := printable_ascii_prefix(data); n < len(data) && data[n] == '\n' {
					collect()
					search(data[:n], true)
					data = data[n+1:]
					continue
				}
			}
			idx := bytes.IndexByte(data, '\n')
			if idx < 0 {
				partial = append(partial, data...)
				break
			}
			line_data := data[:idx+1]
			if len(partial) > 0 {
				partial = append(partial, line_data...)
				line_data, partial = partial, partial[:0]
			}
			if !search_data(line_data) {
				// there is nothing left to do for a cancelled search
				return self.cancelled.Load()
			}
			data = data[idx+1:]
		}
		collect()
		if kept, done = self.keep(found, min(line, num_lines), false, changed); done {
			return true
		}
		found = found[:0]
	}
	// the last line, which has no newline after it
	if len(partial) > 0 && !search_data(partial) {
		return self.cancelled.Load()
	}
	collect()
	if unfinished {
		at_end = true
		sc.collect(true, false, search_laid_out)
	}
	self.keep(found, min(line, num_lines), true, changed)
	return true
}

// The first match after the match, or before it if not forward, wrapping
// around at the end, once all of the input was searched. Returns false if
// there is none or it is not known yet, as the lines it can be in were not
// searched yet. A match with Start -1 is before the matches in its line.
func (self *Search) next(after Match, forward bool) (Match, bool) {
	self.lock.Lock()
	defer self.lock.Unlock()
	// the index of the first match that is not before after
	i, found := slices.BinarySearchFunc(self.matches, after, compare_matches)
	if forward {
		if found {
			i++
		}
		if i < len(self.matches) {
			return self.matches[i], true
		}
		if self.done && len(self.matches) > 0 {
			return self.matches[0], true
		}
		return Match{}, false
	}
	// the matches are found from the first line on, so the one before is
	// known once the lines up to after are searched, including its line if
	// after is in it
	needed := after.Line
	if after.Start >= 0 {
		needed++
	}
	if !self.done && self.searched < needed {
		return Match{}, false
	}
	if i > 0 {
		return self.matches[i-1], true
	}
	if self.done && len(self.matches) > 0 {
		return self.matches[len(self.matches)-1], true
	}
	return Match{}, false
}

// Whether all the input was searched
func (self *Search) is_done() bool {
	self.lock.Lock()
	defer self.lock.Unlock()
	return self.done
}

// Why the search stopped before it was done, nil if it did not fail
func (self *Search) failure() error {
	self.lock.Lock()
	defer self.lock.Unlock()
	return self.err
}

// The matches in the line, if it was searched, ok is false if it was not
func (self *Search) in_line(line int) (ans []Match, ok bool) {
	self.lock.Lock()
	defer self.lock.Unlock()
	if line >= self.searched {
		return nil, false
	}
	i, _ := slices.BinarySearchFunc(self.matches, Match{Line: line, Start: -1}, compare_matches)
	j, _ := slices.BinarySearchFunc(self.matches, Match{Line: line + 1, Start: -1}, compare_matches)
	return slices.Clone(self.matches[i:j]), true
}

// A description of the matches, and which of them is m, if not nil, for the status line
func (self *Search) status(m *Match) string {
	self.lock.Lock()
	defer self.lock.Unlock()
	if self.err != nil {
		return self.err.Error()
	}
	more := ""
	if !self.done || self.truncated {
		more = "+"
	}
	if len(self.matches) == 0 {
		if self.done {
			return "no matches"
		}
		return "searching"
	}
	if m != nil {
		if i, found := slices.BinarySearchFunc(self.matches, *m, compare_matches); found {
			if self.Invert {
				return fmt.Sprintf("line %d of %d%s", i+1, len(self.matches), more)
			}
			return fmt.Sprintf("match %d of %d%s", i+1, len(self.matches), more)
		}
	}
	if self.Invert {
		return fmt.Sprintf("%d%s lines", len(self.matches), more)
	}
	return fmt.Sprintf("%d%s matches", len(self.matches), more)
}

// How far the search got: the generation of the input it searched, the
// number of matches it kept and the number of lines it searched, which
// change whenever its matches do
func (self *Search) progress() (generation uint64, matches, searched int) {
	self.lock.Lock()
	defer self.lock.Unlock()
	return self.generation, len(self.matches), self.searched
}

// Call found with each line that has matches, in order, until it returns false
func (self *Search) matched_lines(found func(line int) bool) {
	self.lock.Lock()
	defer self.lock.Unlock()
	prev := -1
	for _, m := range self.matches {
		if m.Line != prev {
			prev = m.Line
			if !found(m.Line) {
				return
			}
		}
	}
}
