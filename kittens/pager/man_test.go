// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kovidgoyal/kitty/tools/tui/loop"
)

var _ = fmt.Print

func TestManLinks(t *testing.T) {
	link := func(page, text string) string {
		return "\x1b]8;;man:" + page + "\x1b\\" + text + "\x1b]8;;\x1b\\"
	}
	for input, expected := range map[string]string{
		"see ls(1) and printf(3p).\n":                         "see " + link("ls(1)", "ls(1)") + " and " + link("printf(3p)", "printf(3p)") + ".\n",
		"\x1b[1mgit-log\x1b[22m(1),\n":                        "\x1b[1m" + link("git-log(1)", "git-log\x1b[22m(1)") + ",\n",
		"systemd.unit(5) Tcl_Main(3)":                         link("systemd.unit(5)", "systemd.unit(5)") + " " + link("Tcl_Main(3)", "Tcl_Main(3)"),
		"f(x) a(0) 2(1) x9(1)\n":                              "f(x) a(0) 2(1) " + link("x9(1)", "x9(1)") + "\n",
		"\x1b]8;;man:ls(1)\x1b\\ls(1)\x1b]8;;\x1b\\ cat(1)\n": "\x1b]8;;man:ls(1)\x1b\\ls(1)\x1b]8;;\x1b\\ " + link("cat(1)", "cat(1)") + "\n",
		"plain\nno refs\n":                                    "plain\nno refs\n",
	} {
		decode := func(pieces ...string) string {
			m := new_man_linker()
			ans := ""
			for i, p := range pieces {
				ans += string(m.decode([]byte(p), i == len(pieces)-1))
			}
			return ans
		}
		if actual := decode(input); actual != expected {
			t.Fatalf("linking %q gave\n%q not\n%q", input, actual, expected)
		}
		for i := 1; i < len(input); i++ {
			if actual := decode(input[:i], input[i:], ""); actual != expected {
				t.Fatalf("linking %q split at %d gave\n%q not\n%q", input, i, actual, expected)
			}
		}
	}
	// a hyperlink that goes on to the next line
	m := new_man_linker()
	if actual := string(m.decode([]byte("\x1b]8;;https://x\x1b\\a\nls(1)\x1b]8;;\x1b\\ cat(1)\n"), true)); actual != "\x1b]8;;https://x\x1b\\a\nls(1)\x1b]8;;\x1b\\ "+link("cat(1)", "cat(1)")+"\n" {
		t.Fatalf("a reference in a hyperlink was linked: %q", actual)
	}
}

func TestParseManURL(t *testing.T) {
	for url, expected := range map[string][2]string{
		"man:ls(1)": {"ls", "1"}, "man:ls": {"ls", ""}, "man:systemd.unit(5)": {"systemd.unit", "5"},
	} {
		if name, section, ok := parse_man_url(url); !ok || name != expected[0] || section != expected[1] {
			t.Fatalf("%s was parsed as %q %q %v", url, name, section, ok)
		}
	}
	for _, url := range []string{"https://x", "man:", "man:a b", "man:../x(1)", "man:ls(1"} {
		if _, _, ok := parse_man_url(url); ok {
			t.Fatalf("%s was parsed as a man page", url)
		}
	}
}

// A program that formats pages as man does, for the tests
func fake_man(t *testing.T) string {
	t.Helper()
	program := filepath.Join(t.TempDir(), "man")
	script := `#!/bin/sh
if [ "$#" = 1 ]; then set -- "" "$1"; fi
if [ "$2" = nosuch ]; then echo "No manual entry for nosuch" >&2; exit 16; fi
printf 'N\bNA\bAM\bME\bE %s %s %s\nsee other(1)\n' "$1" "$2" "$MANWIDTH"
`
	if err := os.WriteFile(program, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return program
}

// Whether man formatted a page that is not shown yet
func man_page_formatted(a *app) bool {
	a.man.formatted_lock.Lock()
	defer a.man.formatted_lock.Unlock()
	return len(a.man.formatted) > 0
}

// Wait for man to format the page being opened, and show it
func wait_for_man_page(t *testing.T, a *app) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !man_page_formatted(a) {
		if time.Now().After(deadline) {
			t.Fatal("the page was not formatted")
		}
		time.Sleep(time.Millisecond)
	}
	if err := a.on_man_page(); err != nil {
		t.Fatal(err)
	}
}

// TestOpenAtCursor checks K and ctrl+] in cursor mode
//
//kitty:race
func TestOpenAtCursor(t *testing.T) {
	text := string(new_man_linker().decode([]byte("see foo(3) now\n"), true))
	a := selection_app(t, text, 30, 3)
	a.man.enabled, a.man.program = true, fake_man(t)
	a.document.name = "start(1)"
	start := a.document
	// the reference the cursor is in
	press(t, a, "c", "w", "ctrl+]")
	wait_for_man_page(t, a)
	if a.document.name != "foo(3)" {
		t.Fatalf("ctrl+] opened %q", a.document.name)
	}
	press(t, a, "ctrl+t")
	if a.document != start {
		t.Fatal("ctrl+t did not go back")
	}
	// the page of the word the cursor is in, which is not a link
	press(t, a, "c", "shift+k")
	wait_for_man_page(t, a)
	if a.document.name != "see" {
		t.Fatalf("K opened %q", a.document.name)
	}
	press(t, a, "ctrl+t")
	// only links are opened when not showing man pages
	a.man.enabled = false
	press(t, a, "c", "shift+k")
	if a.document != start || a.message != "No link at the cursor" {
		t.Fatalf("K without a link: %q", a.message)
	}
}

// TestOpenManPage checks opening the pages of links in another goroutine
//
//kitty:race
func TestOpenManPage(t *testing.T) {
	a := new_test_app(t, NewSource(), false)
	a.man.enabled, a.man.program = true, fake_man(t)
	a.document.name = "start(1)"
	start := a.document
	a.columns = 40
	if err := a.view.SetSize(40, 10); err != nil {
		t.Fatal(err)
	}
	a.file_opts.input.man_links = true
	open := func(url string) {
		t.Helper()
		msg, err := a.open_url(url, "", 0)
		if err != nil {
			t.Fatal(err)
		}
		if strings.HasPrefix(msg, "Formatting ") {
			wait_for_man_page(t, a)
		}
	}
	open("man:foo(3)")
	if a.document.name != "foo(3)" {
		t.Fatalf("the page shown is %s", a.document.name)
	}
	foo := a.document
	wait_until(t, a, "the page is read", func() bool { return a.input_done.Load() })
	expected := "\x1b[1mNAME\x1b[22m 3 foo 40\nsee \x1b]8;;man:other(1)\x1b\\other(1)\x1b]8;;\x1b\\\n"
	if actual := source_data(a.document.src); actual != expected {
		t.Fatalf("the page is\n%q not\n%q", actual, expected)
	}
	// the page shown, in another case, is not opened again
	open("man:FOO(3)")
	if a.document != foo || len(a.man.back) != 1 {
		t.Fatal("the page shown was opened again")
	}
	if err := a.dispatch_action("man_back", ""); err != nil || a.document != start {
		t.Fatalf("did not go back: %v", err)
	}
	// a page that was opened is shown again, not formatted again
	open("man:foo(3)")
	if a.document != foo {
		t.Fatal("the page opened before was not shown")
	}
	open("man:nosuch(1)")
	if a.document != foo || !strings.Contains(a.message, "No manual entry for nosuch") {
		t.Fatalf("the error of man was not shown: %q", a.message)
	}
	for range 2 {
		if err := a.dispatch_action("man_back", ""); err != nil {
			t.Fatal(err)
		}
	}
	if a.document != start || !strings.Contains(a.message, "No page to go back to") {
		t.Fatalf("going back too far: %q", a.message)
	}
	// secure mode disables running man
	a.disabled = feature_examine
	open("man:bar(1)")
	if a.document != start || man_page_formatted(a) {
		t.Fatal("a page was opened in secure mode")
	}
}

func TestSameTextLine(t *testing.T) {
	old := "aaa bbb\n\x1b[1mccc\x1b[22m d\bdd\bdd\neee\n"
	new := "aaa\nbbb \x1b]8;;man:x(1)\x1b\\ccc\x1b]8;;\x1b\\\nddd eee\n"
	for line, expected := range []int{0, 1, 2, 3} {
		if actual := same_text_line([]byte(old), line, []byte(new)); actual != expected {
			t.Fatalf("line %d of the old text is line %d of the new, not %d", line, actual, expected)
		}
	}
}

// Timers that are fired by the test
type manual_timers struct {
	callbacks map[loop.IdType]loop.TimerCallback
	next      loop.IdType
}

func (self *manual_timers) AddTimer(_ time.Duration, _ bool, cb loop.TimerCallback) (loop.IdType, error) {
	self.next++
	self.callbacks[self.next] = cb
	return self.next, nil
}

func (self *manual_timers) RemoveTimer(id loop.IdType) bool {
	delete(self.callbacks, id)
	return true
}

func (self *manual_timers) fire(t *testing.T) {
	t.Helper()
	callbacks := self.callbacks
	self.callbacks = make(map[loop.IdType]loop.TimerCallback)
	for id, cb := range callbacks {
		if err := cb(id); err != nil {
			t.Fatal(err)
		}
	}
}

// TestManReflow checks formatting the page shown again when the width of the window changes
//
//kitty:race
func TestManReflow(t *testing.T) {
	t.Setenv("MANWIDTH", "")
	program := filepath.Join(t.TempDir(), "man")
	script := "#!/bin/sh\necho w01 w02 w03 w04 w05 w06 w07 w08 w09 w10 w11 w12 w13 w14 w15 w16 w17 w18 w19 w20 | fmt -w \"$MANWIDTH\"\n"
	if err := os.WriteFile(program, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(program, "1", "page")
	cmd.Env = append(os.Environ(), "MANWIDTH=30")
	initial, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	a := selection_app(t, string(initial), 30, 2)
	timers := &manual_timers{callbacks: make(map[loop.IdType]loop.TimerCallback)}
	a.timers = timers
	a.document.name = "page(1)"
	a.show_man_pages("page(1)")
	a.man.program = program
	old := a.document
	// the width it was formatted for is that of the window when it is first sized
	clear(timers.callbacks)
	if err := a.reflow_man_page(); err != nil || len(timers.callbacks) != 0 {
		t.Fatalf("formatted again for the same width: %v", err)
	}
	if err := a.view.ScrollBy(1); err != nil {
		t.Fatal(err)
	}
	top := strings.Fields(strings.Split(string(initial), "\n")[1])[0]
	a.columns = 12
	if err := a.view.SetSize(12, 2); err != nil {
		t.Fatal(err)
	}
	clear(timers.callbacks)
	if err := a.reflow_man_page(); err != nil || len(timers.callbacks) != 1 {
		t.Fatalf("not formatted again for another width: %v", err)
	}
	timers.fire(t)
	wait_for_man_page(t, a)
	if a.document == old || a.document.name != "page(1)" || a.man.pages[old] != nil || a.man.pages[a.document].width != 12 {
		t.Fatal("the document of the page was not replaced")
	}
	wait_until(t, a, "the page is read", func() bool { return a.input_done.Load() && a.start_line < 0 })
	lines := strings.Split(source_data(a.document.src), "\n")
	if line := a.view.Position().line; !strings.Contains(lines[line], top) {
		t.Fatalf("the top line is %q, which does not have %q, of the old top line", lines[line], top)
	}
	// MANWIDTH fixes the width
	t.Setenv("MANWIDTH", "80")
	a.show_man_pages("page(1)")
	a.columns = 20
	clear(timers.callbacks)
	if err := a.reflow_man_page(); err != nil || len(timers.callbacks) != 0 {
		t.Fatalf("formatted again with MANWIDTH: %v", err)
	}
}
