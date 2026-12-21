// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package highlight

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"testing"
)

var _ = fmt.Print

func TestBuiltinStyles(t *testing.T) {
	names := StyleNames()
	if len(names) < 70 {
		t.Fatalf("too few builtin styles: %d", len(names))
	}
	for _, name := range names {
		if s, err := GetStyle(name); err != nil || s == nil {
			t.Fatalf("failed to load the builtin style %s: %v", name, err)
		}
	}
	if s, err := GetStyle("Monokai"); err != nil || s == nil || s.Name != "monokai" {
		t.Fatalf("style names are not case insensitive: %v %v", s, err)
	}
	if s, err := GetStyle("no-such-style"); err != nil || s != nil {
		t.Fatalf("unexpected result for an unknown style: %v %v", s, err)
	}
	if _, err := ParseStyleEntry("bold #12"); err == nil {
		t.Fatalf("invalid color was accepted")
	}
}

func TestStyleInheritance(t *testing.T) {
	s, err := GetStyle("default")
	if err != nil {
		t.Fatal(err)
	}
	// Keyword: "bold #008000", KeywordPseudo: "nobold"
	if e := s.Get(Keyword); !e.Bold() || !e.HasColor || e.Color != 0x008000 {
		t.Fatalf("unexpected style for Keyword: %#v", e)
	}
	if e := s.Get(KeywordPseudo); e.Bold() || !e.HasColor || e.Color != 0x008000 {
		t.Fatalf("unexpected style for KeywordPseudo: %#v", e)
	}
	// LiteralStringDoc: "italic" inherits the color of LiteralString
	if e := s.Get(LiteralStringDoc); !e.Italic() || e.Color != 0xba2121 {
		t.Fatalf("unexpected style for LiteralStringDoc: %#v", e)
	}
	// noinherit stops inheritance
	a, _ := ParseStyleEntry("noinherit italic")
	b, _ := ParseStyleEntry("bold #ff0000")
	if e := a.inherit(b); e.Bold() || e.HasColor || !e.Italic() {
		t.Fatalf("noinherit did not stop inheritance: %#v", e)
	}
}

func TestTokenTypeForCapture(t *testing.T) {
	for capture, expected := range map[string]TokenType{
		"keyword": Keyword, "keyword.function": Keyword, "function.method.call": NameFunction,
		"string.special.url": NameAttribute, "string.escape": LiteralStringEscape,
		"type.builtin": KeywordType, "markup.heading.3": GenericSubheading,
		"no.such.capture": Text, "comment.something.new": Comment, "punctuation.bracket": Punctuation,
	} {
		if actual := TokenTypeForCapture(capture); actual != expected {
			t.Fatalf("the token type of %s is %d not %d", capture, actual, expected)
		}
	}
}

func TestLanguageDetection(t *testing.T) {
	aliases := map[string]string{"pyj": "py", "xyz": "golang"}
	for path, expected := range map[string]string{
		"a.py": "python", "dir/b.GO": "go", "Makefile": "make", "x.pyj": "python", "x.xyz": "go",
		".gitignore": "gitignore", "notes.txt": "", "CMakeLists.txt": "cmake", "README": "",
		"foo.service": "desktop", "x/foo.Timer": "desktop", "a.network": "desktop",
		"/etc/systemd/system/foo.service.d/override.conf": "desktop", "foo.socket.d/x.conf": "desktop",
		"/etc/systemd/journald.conf": "desktop", "/etc/systemd/journald.conf.d/x.conf": "desktop",
	} {
		e := language_for_path(path, "", aliases)
		actual := ""
		if e != nil {
			actual = e.Name
		}
		if actual != expected {
			t.Fatalf("the language of %s is %#v not %#v", path, actual, expected)
		}
	}
	if e := language_for_path("script", "#!/usr/bin/env python3\nprint(1)", nil); e == nil || e.Name != "python" {
		t.Fatalf("shebang detection failed: %v", e)
	}
	for _, name := range []string{"py", "python", "go", "sh", "js"} {
		if !HasLexer(name) {
			t.Fatalf("no lexer for %s", name)
		}
	}
	if HasLexer("no-such-language") || HasLexer("") {
		t.Fatalf("lexer found for an unknown language")
	}
}

type test_srd struct {
	style, syntax string
	files         map[string]string
}

func (s test_srd) StyleName() string                    { return s.style }
func (s test_srd) UseLightColors() bool                 { return true }
func (s test_srd) SyntaxAliases() map[string]string     { return nil }
func (s test_srd) SyntaxName() string                   { return s.syntax }
func (s test_srd) TextForPath(p string) (string, error) { return s.files[p], nil }

var sgr_pat = regexp.MustCompile("\x1b\\[[0-9:;]*m")

func TestHighlightFile(t *testing.T) {
	src := "package main\n\n// a comment\nfunc main() {\n\ts := `multi\nline`\n}\n"
	srd := test_srd{style: "default", files: map[string]string{"a.go": src, "a.unknown": "xxx"}}
	h := NewHighlighter(func(s string) string { return s })
	out, err := h.HighlightFile("a.go", srd)
	if err != nil {
		t.Fatal(err)
	}
	if stripped := sgr_pat.ReplaceAllString(out, ""); stripped != src {
		t.Fatalf("highlighting changed the text:\n%q\n%q", src, stripped)
	}
	if !strings.Contains(out, "\x1b[1;38:2:0:128:0mfunc\x1b[221;39m") {
		t.Fatalf("keyword not highlighted:\n%q", out)
	}
	if !strings.Contains(out, "\x1b[3;38:2:61:123:123m// a comment\x1b[23;39m") {
		t.Fatalf("comment not highlighted:\n%q", out)
	}
	// each line of a multiline token is formatted independently
	for line := range strings.SplitSeq(out, "\n") {
		if strings.Count(line, "\x1b[") > 0 && !strings.HasSuffix(line, "m") && strings.Contains(line, "multi") {
			t.Fatalf("SGR state leaks across lines: %q", line)
		}
	}
	// a cached result with a different style
	srd.style = "monokai"
	if out2, err := h.HighlightFile("a.go", srd); err != nil || out2 == out || sgr_pat.ReplaceAllString(out2, "") != src {
		t.Fatalf("restyling failed: %v\n%q", err, out2)
	}
	// the language named, rather than detected from the path
	srd.syntax = "python"
	srd.files["b.go"] = "def f(): pass\n"
	if out, err = h.HighlightFile("b.go", srd); err != nil || !strings.Contains(out, "def") || !strings.Contains(out, "\x1b[") {
		t.Fatalf("highlighting a named language failed: %v %q", err, out)
	}
	srd.syntax = ""
	if _, err = h.HighlightFile("a.unknown", srd); !errors.Is(err, ErrNoLexer) {
		t.Fatalf("unexpected error for an unknown language: %v", err)
	}
}

// TestHighlightConcurrently checks that a highlighter can be used by many
// goroutines at once, as the diff kitten does
//
//kitty:race
func TestHighlightConcurrently(t *testing.T) {
	files := map[string]string{}
	for i := range 8 {
		files[fmt.Sprintf("f%d.go", i)] = fmt.Sprintf("package p\n\nfunc f%d() int { return %d }\n", i, i)
	}
	srd := test_srd{style: "default", files: files}
	h := NewHighlighter(nil)
	var wg sync.WaitGroup
	errs := make(chan error, len(files))
	for path, src := range files {
		wg.Go(func() {
			out, err := h.HighlightFile(path, srd)
			if err == nil && sgr_pat.ReplaceAllString(out, "") != src {
				err = fmt.Errorf("highlighting changed the text of %s: %q", path, out)
			}
			if err != nil {
				errs <- err
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}
