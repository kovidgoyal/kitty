// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package highlight

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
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
	if e := language_for_path("a.svg", "", map[string]string{"svg": "html"}); e == nil || e.Name != "html" {
		t.Fatalf("aliases do not override the builtin language of SVG: %v", e)
	}
	t.Setenv("KITTY_CONFIG_DIRECTORY", "/custom/dir")
	for path, expected := range map[string]string{
		"a.py": "python", "dir/b.GO": "go", "Makefile": "make", "x.pyj": "python", "x.xyz": "go",
		".gitignore": "gitignore", "notes.txt": "", "CMakeLists.txt": "cmake", "README": "",
		"a.svg": "xml", "b.SVG": "xml", "c.svgz": "xml",
		"foo.service": "desktop", "x/foo.Timer": "desktop", "a.network": "desktop",
		"/etc/systemd/system/foo.service.d/override.conf": "desktop", "foo.socket.d/x.conf": "desktop",
		"/etc/systemd/journald.conf": "desktop", "/etc/systemd/journald.conf.d/x.conf": "desktop",
		"kitty.conf": "kitty", "x/current-theme.conf": "kitty", "dark-theme.auto.conf": "kitty",
		"/home/u/.config/kitty/pager.conf": "kitty", "/home/u/.config/kitty/themes/a.conf": "kitty",
		"a.kitty-session": "kitty-session", "x/b.kitty_session": "kitty-session", "c.Session": "kitty-session",
		"/custom/dir/a.conf": "kitty", "/home/u/.config/kitty/domains.conf": "kitty-domains",
		"/custom/dir/domains.conf": "kitty-domains", "/other/domains.conf": "hyprlang", "/other/a.conf": "hyprlang", "/home/u/.config/kitty/a.py": "python",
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
	for _, name := range []string{"py", "python", "go", "sh", "js", "kitty", "session", "domains.conf", "svg"} {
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

// The tokens, other than plain text, as strings, after checking that they
// cover all of the text
func describe_tokens(t *testing.T, src string, tokens []token) (ans []string) {
	t.Helper()
	pos := uint32(0)
	for _, x := range tokens {
		if x.start != pos || x.end <= x.start {
			t.Fatalf("the tokens are not contiguous at %d: %#v", pos, x)
		}
		pos = x.end
		if x.tt != Text {
			ans = append(ans, fmt.Sprintf("%d %s", x.tt, src[x.start:x.end]))
		}
	}
	if pos != uint32(len(src)) {
		t.Fatalf("the tokens end at %d not %d", pos, len(src))
	}
	return
}

func TestKittyDomainsConfTokens(t *testing.T) {
	src := strings.Join([]string{
		"alias box ssh://host -p 22", "domain ssh://*@prod.* work", "color_scheme Red Alert",
		`copy --glob --dest="a b" --exclude *.jpg --bad 'x y' z`, "include other.conf",
	}, "\n")
	actual := describe_tokens(t, src, tokenize_kitty_domains_conf(src))
	var expected []string
	e := func(tt TokenType, text string) { expected = append(expected, fmt.Sprintf("%d %s", tt, text)) }
	e(KeywordDeclaration, "alias")
	e(NameLabel, "box")
	e(NameNamespace, "ssh://host")
	e(LiteralString, "-p 22")
	e(KeywordDeclaration, "domain")
	e(NameNamespace, "ssh://*@prod.*")
	e(NameNamespace, "work")
	e(NameVariable, "color_scheme")
	e(LiteralString, "Red Alert")
	e(NameVariable, "copy")
	e(Name, "--glob")
	e(Name, `--dest="a b"`)
	e(Name, "--exclude")
	e(LiteralString, "*.jpg")
	e(Error, "--bad")
	e(LiteralString, "'x y'")
	e(LiteralString, "z")
	e(CommentPreproc, "include")
	e(NameNamespace, "other.conf")
	if !slices.Equal(actual, expected) {
		t.Fatalf("unexpected tokens:\n%s\nexpected:\n%s", strings.Join(actual, "\n"), strings.Join(expected, "\n"))
	}
}

func TestKittyConfTokens(t *testing.T) {
	src := strings.Join([]string{
		"# a comment", "font_size 11.5", "  background #1d1f21", "remember_window_size no",
		"map --when-focus-on 'title:a b' --bad ctrl+a>b launch --type=tab",
		"mouse_map left click ungrabbed mouse_handle_click link", "include themes/a.conf",
		"symbol_map U+E0A0 Some Font", "font_family Fira",
		"    \\ Code", "scrollback_lines 2000\r", "", "map f1",
		// keys that are not valid shell words, after quoted option values
		`map --when-focus-on="title:a b" ' x`, `map --when-focus-on title:"a \" b" " y`, `map --mode m \ z`,
	}, "\n")
	actual := describe_tokens(t, src, tokenize_kitty_conf(src))
	var expected []string
	e := func(tt TokenType, text string) { expected = append(expected, fmt.Sprintf("%d %s", tt, text)) }
	e(CommentSingle, "# a comment")
	e(NameVariable, "font_size")
	e(LiteralNumberFloat, "11.5")
	e(NameVariable, "background")
	e(LiteralString, "#1d1f21")
	e(NameVariable, "remember_window_size")
	e(LiteralNumberBin, "no")
	e(KeywordDeclaration, "map")
	e(Name, "--when-focus-on")
	e(LiteralString, "'title:a b'")
	e(Error, "--bad")
	e(Literal, "ctrl+a>b")
	e(NameFunction, "launch")
	e(LiteralString, "--type=tab")
	e(KeywordDeclaration, "mouse_map")
	e(LiteralString, "left")
	e(NameVariable, "click")
	e(LiteralString, "ungrabbed")
	e(NameFunction, "mouse_handle_click")
	e(LiteralString, "link")
	e(CommentPreproc, "include")
	e(NameNamespace, "themes/a.conf")
	e(KeywordDeclaration, "symbol_map")
	e(LiteralString, "U+E0A0")
	e(Literal, "Some Font")
	e(NameVariable, "font_family")
	e(LiteralString, "Fira")
	e(LiteralString, " Code")
	e(NameVariable, "scrollback_lines")
	e(LiteralNumberInteger, "2000")
	e(KeywordDeclaration, "map")
	e(Literal, "f1")
	e(KeywordDeclaration, "map")
	e(Name, `--when-focus-on="title:a b"`)
	e(Literal, "'")
	e(NameFunction, "x")
	e(KeywordDeclaration, "map")
	e(Name, "--when-focus-on")
	e(LiteralString, `title:"a \" b"`)
	e(Literal, `"`)
	e(NameFunction, "y")
	e(KeywordDeclaration, "map")
	e(Name, "--mode")
	e(LiteralString, "m")
	e(Literal, `\`)
	e(NameFunction, "z")
	if a, b := strings.Join(actual, "\n"), strings.Join(expected, "\n"); a != b {
		t.Fatalf("unexpected tokens:\n%s\n\nexpected:\n%s", a, b)
	}
}

func TestKittySessionTokens(t *testing.T) {
	src := strings.Join([]string{
		"# a comment", "new_tab My tab", "  cd ~/a b", "os_window_size 80c 24c\r",
		`launch 'kitty-unserialize-data={"id": 1}' --hold --title "a \"b\" c" --env=A=1 --bad -- vim -R`,
		`launch --type tab $'a\'b' x`, "launch", "bogus 1",
	}, "\n")
	actual := describe_tokens(t, src, tokenize_kitty_session(src))
	var expected []string
	e := func(tt TokenType, text string) { expected = append(expected, fmt.Sprintf("%d %s", tt, text)) }
	e(CommentSingle, "# a comment")
	e(KeywordDeclaration, "new_tab")
	e(LiteralString, "My tab")
	e(KeywordDeclaration, "cd")
	e(NameNamespace, "~/a b")
	e(KeywordDeclaration, "os_window_size")
	e(LiteralString, "80c 24c")
	e(KeywordDeclaration, "launch")
	e(CommentSpecial, `'kitty-unserialize-data={"id": 1}'`)
	e(Name, "--hold")
	e(Name, "--title")
	e(LiteralString, `"a \"b\" c"`)
	e(Name, "--env")
	e(LiteralString, "A=1")
	e(Error, "--bad")
	e(Punctuation, "--")
	e(NameFunction, "vim")
	e(LiteralString, "-R")
	e(KeywordDeclaration, "launch")
	e(Name, "--type")
	e(LiteralString, "tab")
	e(NameFunction, `$'a\'b'`)
	e(LiteralString, "x")
	e(KeywordDeclaration, "launch")
	e(Error, "bogus")
	if a, b := strings.Join(actual, "\n"), strings.Join(expected, "\n"); a != b {
		t.Fatalf("unexpected tokens:\n%s\n\nexpected:\n%s", a, b)
	}
}

// The commands of session files are all highlighted
func TestKittySessionCommands(t *testing.T) {
	raw, err := os.ReadFile("../../kitty/session.py")
	if err != nil {
		t.Fatal(err)
	}
	matches := regexp.MustCompile(`cmd == '([a-z_]+)'`).FindAllStringSubmatch(string(raw), -1)
	if len(matches) < 10 {
		t.Fatalf("too few commands found: %d", len(matches))
	}
	for _, m := range matches {
		if tokens := tokenize_kitty_session(m[1]); tokens[0].tt == Error {
			t.Fatalf("the command %s is not highlighted", m[1])
		}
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
