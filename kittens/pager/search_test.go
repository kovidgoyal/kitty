// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"fmt"
	"math/rand/v2"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/google/go-cmp/cmp"
	"github.com/kovidgoyal/kitty/tools/utils"
)

var _ = fmt.Print

// The matches of the query in the lines, which have no escape codes or control chars
func expected_matches(lines []string, query string) (ans []Match) {
	re := regexp.MustCompile("(?i)" + regexp.QuoteMeta(query))
	for i, l := range lines {
		ans = find_in_line(re, i, []byte(l), ans, -1)
	}
	return
}

// Run the search to its end, with all of the input there
func run_search(t *testing.T, s *Search) {
	t.Helper()
	s.run(func() bool { return true }, func() {})
	if !s.is_done() {
		t.Fatal("the search is not done")
	}
}

func TestSearchFindsAllMatches(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	var lines []string
	for i := range 3000 {
		var b strings.Builder
		n := r.IntN(300)
		if i == 1500 {
			// a line with far more rows than the history of the window the
			// search lays out lines in
			n = search_history * search_columns * 3 / 4
		}
		for range n {
			if r.IntN(50) == 0 {
				b.WriteString("xYz")
			} else {
				b.WriteByte("abcxyz "[r.IntN(7)])
			}
		}
		lines = append(lines, b.String())
	}
	data := strings.Join(lines, "\n")
	src := new_source(r, 4096, data)
	s, err := NewSearch(src, "xyz", false)
	if err != nil {
		t.Fatal(err)
	}
	run_search(t, s)
	expected := expected_matches(lines, "xyz")
	if diff := cmp.Diff(expected, s.matches); diff != "" {
		t.Fatalf("matches:\n%s", diff)
	}
	if s.searched != len(lines) {
		t.Fatalf("%d lines searched not %d", s.searched, len(lines))
	}

	// a query with an upper case letter is case sensitive, and the last
	// line is searched once the input ends, with no newline after it
	src = new_source(r, 4096, "Ab ab\nab AB\nAB")
	if s, err = NewSearch(src, "AB", false); err != nil {
		t.Fatal(err)
	}
	run_search(t, s)
	if diff := cmp.Diff([]Match{{1, 3, 5}, {2, 0, 2}}, s.matches); diff != "" {
		t.Fatalf("matches:\n%s", diff)
	}
	if s, err = NewSearch(src, "a.", true); err != nil {
		t.Fatal(err)
	}
	run_search(t, s)
	if len(s.matches) != 5 {
		t.Fatalf("%d matches of a regex, not 5: %v", len(s.matches), s.matches)
	}
}

func TestSearchForgetsLines(t *testing.T) {
	// a search of many lines finds the matches in all of them, while the
	// window it lays them out in keeps where only a few of them start
	var lines []string
	for i := range 3*forget_batch + 10 {
		if i%1000 == 7 || i == forget_batch {
			lines = append(lines, "a xyz b xyz")
		} else {
			lines = append(lines, "line")
		}
	}
	src := new_source(rand.New(rand.NewPCG(5, 6)), 4096, strings.Join(lines, "\n"))
	s, err := NewSearch(src, "xyz", false)
	if err != nil {
		t.Fatal(err)
	}
	run_search(t, s)
	if diff := cmp.Diff(expected_matches(lines, "xyz"), s.matches); diff != "" {
		t.Fatalf("matches:\n%s", diff)
	}
	generation, _, _ := src.State()
	sc, err := new_line_scanner(src, generation)
	if err != nil {
		t.Fatal(err)
	}
	for sc.w.parse_more() {
		sc.collect(false, false, func(int, []byte) bool { return true })
		if n := len(sc.w.h.line_starts); n > 2*forget_batch {
			t.Fatalf("the window has where %d lines start", n)
		}
	}
	if sc.w.h.dropped == 0 {
		t.Fatal("no lines were forgotten")
	}
}

func TestSearchPlainText(t *testing.T) {
	// input that is only printable ASCII and newlines is searched without
	// being laid out, with the same results
	r := rand.New(rand.NewPCG(9, 10))
	search := func(src *Source, query string, regex bool, limit int, plain, invert bool) *Search {
		t.Helper()
		s, err := NewSearch(src, query, regex)
		if err != nil {
			t.Fatal(err)
		}
		s.limit, s.plain, s.Invert = limit, plain, invert
		run_search(t, s)
		return s
	}
	for i := range 60 {
		var b strings.Builder
		for range r.IntN(40) {
			// empty lines, trailing spaces and lines longer than the
			// columns lines are laid out at for searching
			n := []int{0, 3, 30, 300, 3000}[r.IntN(5)]
			for range r.IntN(n + 1) {
				b.WriteByte("ab xyAB  "[r.IntN(9)])
			}
			if r.IntN(5) == 0 {
				b.WriteString("x  ")
			}
			b.WriteByte('\n')
		}
		if i%2 == 0 {
			b.WriteString("the last line xy ")
		}
		data := b.String()
		src := new_source(r, 4096, data)
		for _, q := range []struct {
			query         string
			regex, invert bool
		}{
			{query: "xy"}, {query: "XY"}, {query: "a b"}, {"x  $", true, false}, {"^", true, false}, {"b*", true, false},
			{query: "k"}, {query: "世x"}, {".+", true, false}, {".", true, false}, {"$", true, false}, {"^$", true, false}, {"x", false, true},
		} {
			for _, limit := range []int{max_matches, 1 + r.IntN(20)} {
				a, b := search(src, q.query, q.regex, limit, true, q.invert), search(src, q.query, q.regex, limit, false, q.invert)
				if diff := cmp.Diff(b.matches, a.matches); diff != "" {
					t.Fatalf("%q in %q with a limit of %d:\n%s", q.query, data, limit, diff)
				}
				if a.truncated != b.truncated || !a.truncated && a.searched != b.searched {
					t.Fatalf("%q in %q with a limit of %d: truncated %v, %v, searched %d, %d", q.query, data, limit, a.truncated, b.truncated, a.searched, b.searched)
				}
			}
		}
	}
}

func TestSearchUnstyledText(t *testing.T) {
	// lines that are only text and formatting are searched without being
	// laid out, with the same results
	r := rand.New(rand.NewPCG(11, 12))
	common := []string{
		"a", "xy", "XY ", " ", "  ", "ab x", "\x1b[m", "\x1b[1;31m", "\x1b[38:2:1:2:3m", "\x1b]8;;http://xy.z\x1b\\", "\x1b]8;id=a;xy\a",
		"\x1b]8;;\x1b\\", "\x1b]133;A\x1b\\", "é", "жы", "─│", "世", "ｋ", "\u212a", "ſ", strings.Repeat("xy", 100), strings.Repeat("世x", 130)}
	rare := []string{
		"\t", "\r", "\b", "x\b", "\x0b", "\x0e", "\x7f", "\x00", "\u0301", "\u200d", "\ufe0f", "\u200f", "👍", "👍🏽", "🇮", "क्", "각", "\u0600", "\u00ad",
		"\ufffd", "\xff", "\xe4\xb8", "\u0085", "\x1b", "\x1b[", "\x1b[3", "\x1b[5C", "\x1b[2J", "\x1b[1;m", "\x1b[1 m", "\x1b[?1m", "\x1b(0", "\x1bc",
		"\x1b]8;;", "\x1b]8;x\x1b\\", "\x1b]2;xy\a", "\x1b_Ga=d\x1b\\", "\x1bP1$rxy\x1b\\", "\x1b\\", "\x1b]133;é\a", strings.Repeat("\t", 40),
		"\x1b[" + strings.Repeat("1;", 1200) + "m",
		// the parser accepts 256 parameters and no colon at the start
		"\x1b[" + strings.Repeat("1;", 255) + "1mxy", "\x1b[" + strings.Repeat("1;", 256) + "1mxy", "\x1b[:1mxy", "\x1b]8;;" + strings.Repeat("x", 3000) + "\a"}
	texts := func(src *Source, unstyled, invert bool, query string, regex bool, limit int) *Search {
		t.Helper()
		s, err := NewSearch(src, query, regex)
		if err != nil {
			t.Fatal(err)
		}
		if invert {
			s.invert()
		}
		s.limit, s.plain = limit, unstyled
		run_search(t, s)
		return s
	}
	special := []string{
		// backspaces to the line above and to the row above in the line
		"xy\n\bxy\n", strings.Repeat("x", 255) + "ab\b\b\n\nxy\n",
		// an empty line that is laid out before a newline in an escape code at the end
		"\x0e\n\x1b]8;;\nxy",
	}
	for i := range 200 {
		var b strings.Builder
		if i < len(special) {
			b.WriteString(special[i])
		}
		for range utils.IfElse(i < len(special), 0, r.IntN(30)) {
			for range r.IntN(12) {
				if r.IntN(20) < i%4 {
					b.WriteString(rare[r.IntN(len(rare))])
				} else {
					b.WriteString(common[r.IntN(len(common))])
				}
			}
			if r.IntN(8) == 0 {
				b.WriteByte('\r')
			}
			b.WriteByte('\n')
		}
		if i >= len(special) {
			b.WriteString([]string{"", "\x1b[m", "xy", "\x1b[3"}[r.IntN(4)])
		}
		src := new_source(r, 4096, b.String())
		for _, q := range []struct {
			query         string
			regex, invert bool
		}{{"xy", false, false}, {"XY", false, false}, {"1;1", false, false}, {"1m", false, false}, {"k", false, false}, {"世x", false, false}, {".+", true, false}, {".", true, false}, {"x", false, true}, {"$", true, false},
			{"a b", false, false}, {"x  $", true, false}, {"^", true, false}, {"b*", true, false}, {"^$", true, false}, {"^$", true, true}} {
			for _, limit := range []int{max_matches, 1 + r.IntN(20)} {
				a, e := texts(src, true, q.invert, q.query, q.regex, limit), texts(src, false, q.invert, q.query, q.regex, limit)
				if diff := cmp.Diff(e.matches, a.matches); diff != "" {
					t.Fatalf("%v in %q with a limit of %d:\n%s", q, b.String(), limit, diff)
				}
				if a.truncated != e.truncated || !a.truncated && a.searched != e.searched {
					t.Fatalf("%v in %q with a limit of %d: truncated %v, %v, searched %d, %d", q, b.String(), limit, a.truncated, e.truncated, a.searched, e.searched)
				}
			}
		}
	}
}

func TestUnstyledChars(t *testing.T) {
	// the text of lines that are not laid out is what they have when they are
	var data strings.Builder
	var lines []string
	for ch := rune(0x80); ch < 0x20000; ch++ {
		if !utf8.ValidRune(ch) {
			continue
		}
		c := string(ch)
		for _, line := range []string{"a" + c + "b", c + c, " " + c + " ", c + "世"} {
			if text, _, _, ok := unstyled_text([]byte(line), nil); ok {
				if string(text) != line {
					t.Fatalf("the text of %q is %q", line, text)
				}
				lines = append(lines, line)
				data.WriteString(line + "\n")
			}
		}
	}
	if len(lines) < 0x20000 {
		t.Fatalf("only %d lines need no layout", len(lines))
	}
	src := NewSource()
	src.Feed([]byte(data.String()))
	texts, err := line_texts(src, 0, len(lines)-1)
	if err != nil || len(texts) != len(lines) {
		t.Fatalf("%d lines not %d: %v", len(texts), len(lines), err)
	}
	for i, line := range lines {
		if texts[i] != line {
			t.Fatalf("the text of %q is %q when laid out", line, texts[i])
		}
	}
}

func TestSearchKeepsMatchesWithBackspaces(t *testing.T) {
	// backspaces that can change the rows above, found only late in the
	// input, do not make the search drop matches it already reported
	lines := strings.Repeat("xy ........\n", chunk_size/8)
	long := strings.Repeat("a", search_columns+10) + "\b"
	for _, data := range []string{
		lines + long + "\nxy\n",
		lines + long,
		// the line with the backspace continues in the next chunk
		lines[:chunk_size-10] + "\n" + long + "\nxy\n",
	} {
		src := NewSource()
		src.Feed([]byte(data))
		s, err := NewSearch(src, "xy", false)
		if err != nil {
			t.Fatal(err)
		}
		reported := 0
		s.run(func() bool { return true }, func() {
			if len(s.matches) < reported {
				t.Fatalf("the number of matches went from %d to %d", reported, len(s.matches))
			}
			reported = len(s.matches)
		})
		if expected := strings.Count(data, "xy"); reported != expected {
			t.Fatalf("%d matches not %d", reported, expected)
		}
	}
}

func TestSearchLimit(t *testing.T) {
	// a search stops at the most matches that are kept, and tells there are
	// more only if there are
	for _, tc := range []struct {
		data      string
		limit     int
		matches   int
		truncated bool
	}{
		{"x\nx\nx\n", 3, 3, false},
		{"x\nx\nx\nx\n", 3, 3, true},
		{"xx\nxx\n", 3, 3, true},
		{"x\nx\n", 3, 2, false},
		// in one line, in which only the matches needed are looked for
		{"xxxx\n", 3, 3, true},
		{"xxx\n", 3, 3, false},
		{"x\nxxx\n", 3, 3, true},
	} {
		src := new_source(rand.New(rand.NewPCG(1, 2)), 4096, tc.data)
		s, err := NewSearch(src, "x", false)
		if err != nil {
			t.Fatal(err)
		}
		s.limit = tc.limit
		run_search(t, s)
		if len(s.matches) != tc.matches || s.truncated != tc.truncated {
			t.Fatalf("%#v with a limit of %d: %d matches, truncated: %v", tc.data, tc.limit, len(s.matches), s.truncated)
		}
		if st := s.status(nil); strings.Contains(st, "+") != tc.truncated {
			t.Fatalf("%#v with a limit of %d: the status is %#v", tc.data, tc.limit, st)
		}
	}
}

func TestSearchFailure(t *testing.T) {
	// a search that failed tells why, rather than that nothing was found
	s, err := NewSearch(NewSource(), "x", false)
	if err != nil {
		t.Fatal(err)
	}
	s.err, s.done = fmt.Errorf("Searching failed: oops"), true
	if st := s.status(nil); st != "Searching failed: oops" {
		t.Fatalf("the status of a failed search is %#v", st)
	}
	a := new_test_app(t, NewSource(), false)
	a.search.Store(s)
	a.jump = &pending_jump{forward: true}
	if err := a.do_jump(); err != nil {
		t.Fatal(err)
	}
	if a.jump != nil || a.message != "Searching failed: oops" {
		t.Fatalf("the message of a failed search is %#v", a.message)
	}
}

func TestSmartCase(t *testing.T) {
	// only the upper case letters of the text found make a search case
	// sensitive, not those of the escapes of a regular expression
	for _, tc := range []struct {
		query string
		regex bool
		upper bool
	}{
		{"abc", false, false},
		{"aBc", false, true},
		{`a\S`, false, true},
		{`a\S+\W\D\B`, true, false},
		{`a\pL\p{Lu}\P{Greek}\x4A\x{4A}`, true, false},
		{`(?P<Name>x)(?i)y`, true, false},
		{`(?i:Foo)`, true, true},
		{`\Qa.B\E`, true, true},
		{`\Qa.b\EC`, true, true},
		{`\Qa.b\E\S`, true, false},
		{`[A-Z]`, true, true},
		{`x\`, true, false},
	} {
		if got := has_upper_case_text(tc.query, tc.regex); got != tc.upper {
			t.Fatalf("%#v (regex: %v) has upper case text: %v", tc.query, tc.regex, got)
		}
	}
	re, err := compile_query(`\S+x`, true, false)
	if err != nil {
		t.Fatal(err)
	}
	if !re.MatchString("aaX") {
		t.Fatalf("%s is not case insensitive", re)
	}
}

func TestSearchText(t *testing.T) {
	// the text of a line is the text drawn in its cells: formatting is
	// ignored, text drawn over after a carriage return or backspace is
	// replaced, as in the output of man, wide chars and scaled text are a
	// single char, and blank cells in the line are spaces
	for _, tc := range []struct {
		data, query string
		expected    []Match
	}{
		{"\x1b[1mab\x1b[mcd", "bc", []Match{{0, 1, 3}}},
		{"xbc\rab", "abc", []Match{{0, 0, 3}}},
		{"N\bNA\bAM\bME\bE", "name", []Match{{0, 0, 4}}},
		{"a世界b", "界b", []Match{{0, 4, 8}}},
		{"x\x1b]66;s=2;ab\x07y\n\nz", "aby", []Match{{0, 1, 4}}},
		{"a\x1b[5Cb", "a b", nil},
	} {
		src := new_source(rand.New(rand.NewPCG(1, 2)), 4096, tc.data)
		s, err := NewSearch(src, tc.query, false)
		if err != nil {
			t.Fatal(err)
		}
		run_search(t, s)
		if diff := cmp.Diff(tc.expected, s.matches); diff != "" {
			t.Fatalf("matches of %#v in %#v:\n%s", tc.query, tc.data, diff)
		}
	}
}

//kitty:race
func TestSearchGrowingInput(t *testing.T) {
	src := NewSource()
	s, err := NewSearch(src, "x", false)
	if err != nil {
		t.Fatal(err)
	}
	var ended atomic.Bool
	changed := make(chan struct{}, 100)
	finished := make(chan struct{})
	go func() {
		s.run(ended.Load, func() { changed <- struct{}{} })
		close(finished)
	}()
	wait_for := func(cond func() bool, msg string) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for !cond() {
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for %s", msg)
			}
			select {
			case <-changed:
			case <-time.After(10 * time.Millisecond):
			}
		}
	}
	src.Feed([]byte("ax\nbx"))
	s.InputChanged()
	// the last line can still grow, so it is not searched until it ends
	wait_for(func() bool { m, ok := s.in_line(0); return ok && len(m) == 1 }, "the first line")
	if _, ok := s.in_line(1); ok {
		t.Fatal("the last line was searched before it ended")
	}
	if _, ok := s.next(Match{Line: 0, Start: 1}, true); ok {
		t.Fatal("a next match was found before the input ended")
	}
	src.Feed([]byte("y\n"))
	s.InputChanged()
	wait_for(func() bool { m, _ := s.in_line(1); return len(m) == 1 }, "the second line")
	if m, _ := s.in_line(1); m[0] != (Match{1, 1, 2}) {
		t.Fatalf("the match in the second line is %v", m[0])
	}
	// the tail of live input replaced keeps the matches before it
	src.Feed([]byte("cx\n"))
	s.InputChanged()
	wait_for(func() bool { m, _ := s.in_line(2); return len(m) == 1 }, "the third line")
	src.TruncateToLine(2)
	src.Feed([]byte("dxx\n"))
	s.InputChanged()
	wait_for(func() bool { m, _ := s.in_line(2); return len(m) == 2 }, "the replaced tail")
	var found []Match
	for line := range 3 {
		m, _ := s.in_line(line)
		found = append(found, m...)
	}
	if diff := cmp.Diff([]Match{{0, 1, 2}, {1, 1, 2}, {2, 1, 2}, {2, 2, 3}}, found); diff != "" {
		t.Fatalf("matches after the tail was replaced:\n%s", diff)
	}
	// the input starting again, as a followed file that was truncated does, starts the search again
	src.Clear()
	src.Feed([]byte("yyx\n"))
	s.InputChanged()
	wait_for(func() bool { m, ok := s.in_line(0); return ok && len(m) == 1 && m[0].Start == 2 }, "the input started again")
	ended.Store(true)
	s.InputChanged()
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("the search did not finish when the input ended")
	}
	if diff := cmp.Diff([]Match{{0, 2, 3}}, s.matches); diff != "" {
		t.Fatalf("matches:\n%s", diff)
	}

	// a search is stopped by cancelling it
	src = NewSource()
	if s, err = NewSearch(src, "x", false); err != nil {
		t.Fatal(err)
	}
	finished = make(chan struct{})
	go func() {
		s.run(func() bool { return false }, func() {})
		close(finished)
	}()
	s.Cancel()
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("the search did not stop when cancelled")
	}
}

func TestSearchNext(t *testing.T) {
	src := new_source(rand.New(rand.NewPCG(1, 2)), 4096, "x\nyy\nxax\ny\nx")
	s, err := NewSearch(src, "x", false)
	if err != nil {
		t.Fatal(err)
	}
	run_search(t, s)
	for _, tc := range []struct {
		after    Match
		forward  bool
		expected Match
	}{
		{Match{Line: 0, Start: -1}, true, Match{0, 0, 1}},
		{Match{0, 0, 1}, true, Match{2, 0, 1}},
		{Match{2, 0, 1}, true, Match{2, 2, 3}},
		{Match{Line: 3, Start: -1}, true, Match{4, 0, 1}},
		// wrapping around at the ends
		{Match{4, 0, 1}, true, Match{0, 0, 1}},
		{Match{0, 0, 1}, false, Match{4, 0, 1}},
		{Match{2, 2, 3}, false, Match{2, 0, 1}},
		{Match{Line: 2, Start: -1}, false, Match{0, 0, 1}},
	} {
		m, ok := s.next(tc.after, tc.forward)
		if !ok || m != tc.expected {
			t.Fatalf("next(%v, %v) = %v, %v not %v", tc.after, tc.forward, m, ok, tc.expected)
		}
	}
	if st := s.status(&Match{2, 2, 3}); st != "match 3 of 4" {
		t.Fatalf("status: %#v", st)
	}
}

// The filtered text of live input, the tail of which is replaced, keeps the
// lines before the tail
//
//kitty:race
func TestFilterTruncatedInput(t *testing.T) {
	r := rand.New(rand.NewPCG(5, 6))
	lines_of := func(from, to int, tag string) string {
		var b strings.Builder
		for i := from; i < to; i++ {
			if i%3 == 0 {
				fmt.Fprintf(&b, "%d x%s\n", i, tag)
			} else {
				fmt.Fprintf(&b, "%d %s\n", i, tag)
			}
		}
		return b.String()
	}
	expected := func(text string) (ans string, lines []int) {
		for i, line := range strings.SplitAfter(text, "\n") {
			if strings.Contains(line, "x") {
				ans += line
				lines = append(lines, i)
			}
		}
		return
	}
	src := new_source(r, 64, lines_of(0, 100, "a"))
	f, err := new_filter(new_document(src, "", false), "x", false, false)
	if err != nil {
		t.Fatal(err)
	}
	out := NewSource()
	var ended atomic.Bool
	finished := make(chan error, 1)
	go f.run(ended.Load, out, func() {}, func(err error) { finished <- err })
	num_lines := func() int {
		f.lock.Lock()
		defer f.lock.Unlock()
		return len(f.lines)
	}
	deadline := time.Now().Add(5 * time.Second)
	for num_lines() < 34 {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for the input to be filtered")
		}
		time.Sleep(time.Millisecond)
	}
	before, _, _ := out.State()
	src.TruncateToLine(50)
	src.Feed([]byte(lines_of(50, 80, "b")))
	ended.Store(true)
	f.InputChanged()
	select {
	case err := <-finished:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the filter did not finish")
	}
	if kept, ok := out.Unchanged(before); !ok || kept < 10 {
		t.Fatalf("the filtered text was not kept: %d lines (%v)", kept, ok)
	}
	text, lines := expected(lines_of(0, 50, "a") + lines_of(50, 80, "b"))
	if diff := cmp.Diff(text, source_data(out)); diff != "" {
		t.Fatalf("the filtered text:\n%s", diff)
	}
	if diff := cmp.Diff(lines, f.lines); diff != "" {
		t.Fatalf("the lines filtered:\n%s", diff)
	}
}
