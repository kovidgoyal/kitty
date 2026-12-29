// License: GPLv3 Copyright: 2023, Kovid Goyal, <kovid at kovidgoyal.net>

package hints

import (
	"errors"
	"fmt"
	"github.com/kovidgoyal/kitty"
	"github.com/kovidgoyal/kitty/tools/utils"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
)

var _ = fmt.Print

func TestHintMarking(t *testing.T) {

	var opts *Options
	cols := 20
	cli_args := []string{}

	reset := func() {
		opts = &Options{Type: "url", UrlPrefixes: "default", Regex: kitty.HintsDefaultRegex}
		cols = 20
		cli_args = []string{}
	}

	r := func(text string, url ...string) (marks []Mark) {
		ptext := convert_text(text, cols)
		ptext, marks, _, err := find_marks(ptext, opts, cli_args...)
		if err != nil {
			var e *ErrNoMatches
			if len(url) != 0 || !errors.As(err, &e) {
				t.Fatalf("%#v failed with error: %s", text, err)
			}
			return
		}
		actual := utils.Map(func(m Mark) string { return m.Text }, marks)
		if diff := cmp.Diff(url, actual); diff != "" {
			t.Fatalf("%#v failed:\n%s", text, diff)
		}
		for _, m := range marks {
			q := strings.NewReplacer("\n", "", "\r", "", "\x00", "").Replace(ptext[m.Start:m.End])
			if diff := cmp.Diff(m.Text, q); diff != "" {
				t.Fatalf("Mark start (%d) and end (%d) dont point to correct offset in text for %#v\n%s", m.Start, m.End, text, diff)
			}
		}
		return
	}

	reset()
	u := `http://test.me/`
	r(u, u)
	r(u+"#fragme", u+"#fragme")
	r(`"`+u+`"`, u)
	r("("+u+")", u)
	cols = len(u)
	r(u+"\nxxx", u+"xxx")
	cols = 20
	r("link:"+u+"[xxx]", u)
	r("`xyz <"+u+">`_.", u)
	r(`<a href="`+u+`">moo`, u)
	r("\x1b[mhttp://test.me/1234\n\x1b[mx", "http://test.me/1234")
	r("\x1b[mhttp://test.me/12345\r\x1b[m6\n\x1b[mx", "http://test.me/123456")
	r("http://example.com,", "http://example.com")
	r("http://example.com.", "http://example.com")
	r("http://example.com!", "http://example.com")
	r("http://example.com?", "http://example.com")
	r("“"+u+"”", u)
	r("‘"+u+"’", u)
	cols = 60
	wiki := `https://en.wikipedia.org/wiki/Foo_(bar)`
	r("("+wiki+")", wiki)
	r("see ("+wiki+") and", wiki)
	r("(https://a.com/f(x(1))(2)/y) z", "https://a.com/f(x(1))(2)/y")
	r("(https://a.com/a_(b)c) d", "https://a.com/a_(b)c")
	r("[https://a.com/x]", "https://a.com/x")
	for _, x := range []string{
		"http://[::1]", "http://[::1]:80/x", "http://u:p@[2001:db8::1]/x", "http://[fe80::1%25eth0]/", "http://[::ffff:1.2.3.4]",
	} {
		r(x, x)
		r("["+x+"]", x)
		r("("+x+").", x)
		r("link:"+x+"[txt]", x)
	}
	r("http://a.com[1]", "http://a.com")
	r("http://a.com/x@[::1]", "http://a.com/x@")
	r("http://[::1]/a[0]", "http://[::1]/a")
	r("http://[...] x")
	opts.UrlExcludedCharacters = "["
	r("http://[::1]/x")
	opts.UrlExcludedCharacters = ""
	r(`"`+u+`" (x)`, u)
	r("<li>"+u+"x</li>", u+"x")
	r("see `"+u+"x`, ok", u+"x")
	r(`url=`+u+`x"next`, u+"x")
	r("url="+u+"x>next", u+"x")
	r(u+"x\U0010fffe", u+"x")
	r(u+"x\U0010ffff", u+"x")
	r("(https://a.com/f(x) and later)", "https://a.com/f(x)")
	r("(https://a.com/x and more)", "https://a.com/x")
	r("(https://a.com/x.) y", "https://a.com/x")
	r("(https://a.com/f(x)?).", "https://a.com/f(x)")
	opts.UrlPrefixes = "git+ssh,ssh,web.demo"
	r("git+ssh://example.org", "git+ssh://example.org")
	r("web.demo://example.org", "web.demo://example.org")
	r("webxdemo://example.org")
	opts.UrlPrefixes = " http, ,web.demo,"
	r("://example.org http://a.com web.demo://b.com", "http://a.com", "web.demo://b.com")
	opts.UrlPrefixes = " ,"
	if _, _, _, err := find_marks("://example.org", opts); err == nil {
		t.Fatal("No error for an empty list of URL prefixes")
	}
	cols = 20

	opts.Type = "linenum"
	m := func(text, path string, line int) {
		ptext := convert_text(text, cols)
		_, marks, _, err := find_marks(ptext, opts, cli_args...)
		if err != nil {
			t.Fatalf("%#v failed with error: %s", text, err)
		}
		gd := map[string]any{"path": path, "line": strconv.Itoa(line)}
		if diff := cmp.Diff(marks[0].Groupdict, gd); diff != "" {
			t.Fatalf("%#v failed:\n%s", text, diff)
		}
	}
	m("file.c:23", "file.c", 23)
	m("file.c:23:32", "file.c", 23)
	m("file.cpp:23:1", "file.cpp", 23)
	m("a/file.c:23", "a/file.c", 23)
	m("a/file.c:23:32", "a/file.c", 23)
	m("~/file.c:23:32", utils.Expanduser("~/file.c"), 23)

	reset()
	opts.Type = "path"
	r("file.c", "file.c")
	r("file.c.", "file.c")
	r("file.epub.", "file.epub")
	r("(file.epub)", "file.epub")
	r("some/path", "some/path")
	r("“some/path”", "some/path")
	r("Saving to: ‘index.html’", "index.html")
	// a match consisting of only a quote must not result in start > end
	for _, text := range []string{`"`, `'`, `""`, "“”", "“"} {
		for _, name := range []string{"quotes", "brackets"} {
			if s, e := PostProcessorMap()[name](text, 0, len(text)); s > e {
				t.Fatalf("%s post processor returned start (%d) > end (%d) for %#v", name, s, e, text)
			}
		}
	}
	// long lines without spaces must not cause quadratic backtracking
	long_line := strings.Repeat("1,", 20000)
	r(long_line)
	r("漢字 "+long_line+" some/path", "some/path")
	r("漢字"+long_line+"a.txt", "漢字"+long_line+"a.txt")
	// \b must use Unicode word characters, like regexp2
	r("config.yaml文件")
	r("a.txt文 é/b.c", "a.txt文", "é/b.c")
	opts.Type = "linenum"
	r(long_line)
	m(long_line+" a/file.c:23", "a/file.c", 23)

	reset()
	cols = 60
	opts.Type = "ip"
	r(`100.64.0.0`, `100.64.0.0`)
	r(`2001:0db8:0000:0000:0000:ff00:0042:8329`, `2001:0db8:0000:0000:0000:ff00:0042:8329`)
	r(`2001:db8:0:0:0:ff00:42:8329`, `2001:db8:0:0:0:ff00:42:8329`)
	r(`2001:db8::ff00:42:8329`, `2001:db8::ff00:42:8329`)
	r(`2001:DB8::FF00:42:8329`, `2001:DB8::FF00:42:8329`)
	r(`0000:0000:0000:0000:0000:0000:0000:0001`, `0000:0000:0000:0000:0000:0000:0000:0001`)
	r(`2600:1901:0:b2bd::`, `2600:1901:0:b2bd::`) // ifconfig.me
	r(`::1`, `::1`)
	r(`255.255.255.256`)
	r(`::ffff:192.168.1.1 64:ff9b::192.0.2.1.`, `::ffff:192.168.1.1`, `64:ff9b::192.0.2.1`)
	r(`::ffff:999.1.1.1`)
	r(`:1`)
	r(`std::vector`)
	r(`Foo::bar and std::cout`)
	r(`addr ::1, fe80::1%lo0`, `::1`, `fe80::1`)
	r(`inet6:fe80::1 src:2001:db8::1`, `fe80::1`, `2001:db8::1`)
	r(`[IPv6:2001:db8::1] IPv6:::1`, `2001:db8::1`, `::1`)
	r(`host_fe80::1`, `fe80::1`)
	r(`my_d:: Vec::<u8>`)
	r(`Ünï::Add Straße::Bar e` + "\u0301" + `::Add ::é`)
	r(`地址fe80::1です サーバー::1`, `fe80::1`, `::1`)

	reset()
	opts.Type = "line"
	r("first line\n    indented line\n\tтаб line", "first line", "indented line", "таб line")

	reset()
	opts.Type = "regex"
	opts.Regex = `(?ms)^[*]?\s(\S+)`
	r(`* 2b687c2 - test1`, `2b687c2`)
	opts.Regex = `(?<=got:    )sha256.{4}`
	r(`got:    sha256-L8=`, `sha256-L8=`)
	// captures inside lookarounds can overlap subsequent matches
	opts.Regex = `([αβγ])(?=([αβγ]+))`
	r(`αβγ`, `α`, `β`)
	// groups that did not participate in the match
	opts.Regex = `(foo)?bar`
	r(`a bar foobar`, `foo`)
	opts.Regex = `(?P<x>foo)?bar`
	marks := r(`a bar foobar`, `bar`, `foobar`)
	if diff := cmp.Diff(marks[0].Groupdict, map[string]any{"x": ""}); diff != "" {
		t.Fatalf("Did not get expected groupdict for a non-participating named group:\n%s", diff)
	}
	if diff := cmp.Diff(marks[1].Groupdict, map[string]any{"x": "foo"}); diff != "" {
		t.Fatalf("Did not get expected groupdict for a participating named group:\n%s", diff)
	}
	opts.Type = "linenum"
	opts.Regex = `(?P<path>\S+\.c)(?::(?P<line>\d+))?`
	marks = r(`see a.c and b.c:3`, `a.c`, `b.c:3`)
	if diff := cmp.Diff(marks[0].Groupdict, map[string]any{"path": "a.c", "line": ""}); diff != "" {
		t.Fatalf("Did not get expected groupdict for linenum with no line number:\n%s", diff)
	}
	if diff := cmp.Diff(marks[1].Groupdict, map[string]any{"path": "b.c", "line": "3"}); diff != "" {
		t.Fatalf("Did not get expected groupdict for linenum with a line number:\n%s", diff)
	}

	reset()
	opts.Type = "word"
	r(`#one (two) 😍 a-1b `, `#one`, `two`, `a-1b`)
	// the bidi controls kitty writes around the text of a paragraph are not part of it
	r("\x1b[m\x1b[8h\x1b[?2501h\x1b[2 kone two\x1b[8l\x1b[?2501l\x1b[0 k\n\x1b[mx", `one`, `two`, `x`)
	r("fōtiz час a\u0310b ", `fōtiz`, `час`, "a\u0310b")
	r("one caf\ufffd two", `one`, `caf`, `two`)
	r("one caf\xff two", `one`, `caf`, `two`)

	reset()
	tdir := t.TempDir()
	simple := filepath.Join(tdir, "simple.py")
	cli_args = []string{"--customize-processing", simple, "extra1"}
	os.WriteFile(simple, []byte(`
def mark(text, args, Mark, extra_cli_args, *a):
    import re
    for idx, m in enumerate(re.finditer(r'\w+', text)):
        start, end = m.span()
        mark_text = text[start:end].replace('\n', '').replace('\0', '')
        yield Mark(idx, start, end, mark_text, {"idx": idx, "args": extra_cli_args})
`), 0o600)
	opts.Type = "regex"
	opts.CustomizeProcessing = simple
	marks = r("漢字 b", `漢字`, `b`)
	if diff := cmp.Diff(marks[0].Groupdict, map[string]any{"idx": float64(0), "args": []any{"extra1"}}); diff != "" {
		t.Fatalf("Did not get expected groupdict from custom processor:\n%s", diff)
	}
	opts.Regex = "b"
	os.WriteFile(simple, []byte(""), 0o600)
	r("a b", `b`)
}

func TestHintChooseEntry(t *testing.T) {
	type entry struct {
		Text  string
		Index int
	}
	// the text is what Boss.choose_entry() creates
	for _, x := range []struct {
		text     string
		expected []entry
	}{
		{"title\r\n \r\n: one\r\n: two", []entry{{": one", 0}, {": two", 1}}},
		// entries that cannot be chosen are counted
		{"title\r\n \r\n: one\r\nCurrent tab: x\r\n: 漢字 😍", []entry{{": one", 0}, {": 漢字 😍", 2}}},
		{"title\r\nsubtitle\r\n \r\nCurrent tab: x\r\n: two", []entry{{": two", 1}}},
		// longer than the width of the window
		{"title\r\n \r\n: " + strings.Repeat("a", 50) + "\r\n: two", []entry{{": " + strings.Repeat("a", 50), 0}, {": two", 1}}},
	} {
		text, marks, index_map, err := find_marks(convert_text(x.text, 20), &Options{Ascending: true, CustomizeProcessing: kitty.HintsChooseEntryProcessor})
		if err != nil {
			t.Fatalf("%#v failed with error: %s", x.text, err)
		}
		actual := utils.Map(func(m Mark) entry { return entry{m.Text, m.Groupdict["index"].(int)} }, marks)
		if diff := cmp.Diff(x.expected, actual); diff != "" {
			t.Fatalf("%#v failed:\n%s", x.text, diff)
		}
		for _, m := range marks {
			if diff := cmp.Diff(m.Text, strings.ReplaceAll(text[m.Start:m.End], "\x00", "")); diff != "" {
				t.Fatalf("Mark start (%d) and end (%d) dont point to correct offset in text for %#v\n%s", m.Start, m.End, x.text, diff)
			}
			if index_map[m.Index].Text != m.Text {
				t.Fatalf("Incorrect index map for %#v", x.text)
			}
		}
	}
	// sent by a kitty that was started before it was upgraded
	if _, marks, _, err := find_marks(convert_text("title\r\n \r\n: one", 20), &Options{CustomizeProcessing: legacy_choose_entry_processor}); err != nil || len(marks) != 1 {
		t.Fatalf("The old processor value failed with marks: %#v and error: %v", marks, err)
	}
	var e *ErrNoMatches
	if _, _, _, err := find_marks(convert_text("title\r\n \r\nCurrent tab: x", 20), &Options{CustomizeProcessing: kitty.HintsChooseEntryProcessor}); !errors.As(err, &e) {
		t.Fatalf("Did not get a no matches error when there is nothing to choose: %v", err)
	}
}

func TestHintURLPrefixesFromConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kitty.conf")
	if err := os.WriteFile(path, []byte("url_prefixes HTTP,  git+ssh ,\tweb.demo,\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	actual := read_relevant_kitty_opts(path).Url_prefixes.AsSlice()
	slices.Sort(actual)
	if diff := cmp.Diff([]string{"git+ssh", "http", "web.demo"}, actual); diff != "" {
		t.Fatalf("Incorrect URL prefixes:\n%s", diff)
	}
}

func TestHintNoMatchesMessage(t *testing.T) {
	for _, x := range []struct{ typ, regex, expected string }{
		{"url", "", "No URLs found"},
		{"hyperlink", "", "No hyperlinks found"},
		{"regex", "xyz", "No matches found with pattern: xyz"},
	} {
		opts := &Options{Type: x.typ, UrlPrefixes: "default", Regex: x.regex}
		_, _, _, err := find_marks("some text", opts)
		var e *ErrNoMatches
		if !errors.As(err, &e) {
			t.Fatalf("Did not get a no matches error for --type %s: %v", x.typ, err)
		}
		if diff := cmp.Diff(x.expected, err.Error()); diff != "" {
			t.Fatalf("Incorrect error for --type %s:\n%s", x.typ, diff)
		}
	}
}
