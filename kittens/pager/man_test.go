// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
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

// Wait for man to format the page being opened, and show it
func wait_for_man_page(t *testing.T, a *app) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for a.man.formatted.Load() == nil {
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
	if a.document != start || a.man.formatted.Load() != nil {
		t.Fatal("a page was opened in secure mode")
	}
}
