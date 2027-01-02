package highlight

import (
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"sync"

	"github.com/kovidgoyal/go-parallel"
	"github.com/kovidgoyal/kitty/tools/utils"
	"github.com/odvcencio/gotreesitter"
	"github.com/odvcencio/gotreesitter/grammars"
)

var _ = fmt.Print

// A run of text, as byte offsets into it, all of whose characters have the
// same token type
type token struct {
	start, end uint32
	tt         TokenType
}

func ansi_formatter(w io.Writer, style *Style, sanitize func(string) string, text string, tokens []token) (err error) {
	const SGR_PREFIX = "\033["
	const SGR_SUFFIX = "m"
	type sgr struct{ before, after []byte }
	sgr_cache := make(map[TokenType]sgr, 32)
	sgr_for := func(tt TokenType) sgr {
		if ans, found := sgr_cache[tt]; found {
			return ans
		}
		entry := style.Get(tt)
		var before, after []byte
		if entry.Bold() {
			before = append(before, '1', ';')
			after = append(after, '2', '2', '1', ';')
		}
		if entry.Underline() {
			before = append(before, '4', ';')
			after = append(after, '2', '4', ';')
		}
		if entry.Italic() {
			before = append(before, '3', ';')
			after = append(after, '2', '3', ';')
		}
		if entry.HasColor {
			before = append(before, fmt.Sprintf("38:2:%d:%d:%d;", (entry.Color>>16)&0xff, (entry.Color>>8)&0xff, entry.Color&0xff)...)
			after = append(after, '3', '9', ';')
		}
		ans := sgr{before, after}
		sgr_cache[tt] = ans
		return ans
	}
	nl := []byte{'\n'}
	write_sgr := func(which []byte) (err error) {
		if len(which) > 1 {
			if _, err = w.Write(utils.UnsafeStringToBytes(SGR_PREFIX)); err != nil {
				return err
			}
			if _, err = w.Write(which[:len(which)-1]); err != nil {
				return err
			}
			if _, err = w.Write(utils.UnsafeStringToBytes(SGR_SUFFIX)); err != nil {
				return err
			}
		}
		return
	}
	write := func(text string, s sgr) (err error) {
		if err = write_sgr(s.before); err != nil {
			return err
		}
		if _, err = w.Write(utils.UnsafeStringToBytes(text)); err != nil {
			return err
		}
		return write_sgr(s.after)
	}

	for _, t := range tokens {
		s := sgr_for(t.tt)
		// independently format each line in a multiline token, needed for the diff kitten highlighting to work, also
		// pagers like less reset SGR formatting at line boundaries
		text := sanitize(text[t.start:t.end])
		for text != "" {
			idx := strings.IndexByte(text, '\n')
			if idx < 0 {
				if err = write(text, s); err != nil {
					return err
				}
				break
			}
			if err = write(text[:idx], s); err != nil {
				return err
			}
			if _, err = w.Write(nl); err != nil {
				return err
			}
			text = text[idx+1:]
		}
	}
	return nil
}

func resolved_style(srd StyleResolveData) (style *Style, err error) {
	if style, err = GetStyle(srd.StyleName()); err != nil || style != nil {
		return
	}
	for _, name := range utils.IfElse(srd.UseLightColors(), []string{"default"}, []string{"monokai", "github-dark"}) {
		if style, err = GetStyle(name); err != nil || style != nil {
			return
		}
	}
	return nil, fmt.Errorf("no builtin syntax highlighting style found")
}

// The languages of the extensions of files that the grammars do not have.
// The text of SVGZ files is highlighted after it is decompressed.
var extension_languages = map[string]string{".svg": "xml", ".svgz": "xml"}

// The language of the file name, nil if there is none
func detect_language(name string) *grammars.LangEntry {
	e := grammars.DetectLanguage(name)
	if e == nil {
		if lang := extension_languages[strings.ToLower(filepath.Ext(name))]; lang != "" {
			e = grammars.DetectLanguageByName(lang)
		}
	}
	return e
}

// The language of the name, alias or file extension, nil if there is no
// grammar for it that can be highlighted
func language_for_name(name string) *grammars.LangEntry {
	switch strings.ToLower(name) {
	case "":
		return nil
	case "kitty", "kitty.conf":
		return kitty_conf_language
	case "domains.conf", "kitty-domains", "kitty_domains":
		return kitty_domains_language
	case "session", "kitty-session", "kitty_session":
		return kitty_session_language
	}
	e := grammars.DetectLanguageByName(name)
	if e == nil {
		e = detect_language("file." + strings.ToLower(name))
	}
	return highlightable_language(e)
}

var systemd_unit_extensions = [...]string{
	".service", ".socket", ".timer", ".mount", ".automount", ".target", ".path", ".slice", ".swap", ".scope",
	".device", ".network", ".netdev", ".link", ".nspawn",
}

// Whether the file is a systemd unit, a drop-in for one, such as
// foo.service.d/override.conf, or the configuration of a systemd daemon,
// such as systemd/journald.conf. These use the syntax of desktop entry files.
func is_systemd_file(path, lbase string) bool {
	ext := filepath.Ext(lbase)
	for _, x := range systemd_unit_extensions {
		if ext == x {
			return true
		}
	}
	if ext != ".conf" {
		return false
	}
	parent := filepath.Dir(path)
	if unit, is_drop_in_dir := strings.CutSuffix(strings.ToLower(filepath.Base(parent)), ".d"); is_drop_in_dir {
		pext := filepath.Ext(unit)
		for _, x := range systemd_unit_extensions {
			if pext == x {
				return true
			}
		}
	}
	for d := parent; d != "." && d != filepath.Dir(d); d = filepath.Dir(d) {
		if filepath.Base(d) == "systemd" {
			return true
		}
	}
	return false
}

func highlightable_language(e *grammars.LangEntry) *grammars.LangEntry {
	if e == nil || e.HighlightQuery == "" {
		return nil
	}
	return e
}

// The language of the file of the path, from its name, or the aliases of the
// extension of its name, or the shebang line of its text
func language_for_path(path, text string, aliases map[string]string) *grammars.LangEntry {
	base := filepath.Base(path)
	if ext := filepath.Ext(base); ext != "" {
		if r := aliases[strings.ToLower(ext[1:])]; r != "" {
			if e := language_for_name(r); e != nil {
				return e
			}
		}
	}
	lbase := strings.ToLower(base)
	if strings.HasSuffix(lbase, ".txt") && lbase != "cmakelists.txt" && lbase != "requirements.txt" {
		// .txt is mapped to vim help files, but is nearly always plain text
		return nil
	}
	if is_systemd_file(path, lbase) {
		return highlightable_language(grammars.DetectLanguageByName("desktop"))
	}
	if is_kitty_conf(path) {
		if is_kitty_domains_conf(path) {
			return kitty_domains_language
		}
		return kitty_conf_language
	}
	if is_kitty_session(lbase) {
		return kitty_session_language
	}
	e := detect_language(base)
	if e == nil && lbase != base {
		e = grammars.DetectLanguage(lbase)
	}
	if e == nil && len(base) > 1 && base[0] == '.' && strings.IndexByte(base[1:], '.') < 0 {
		// dotfiles such as .gitignore and .editorconfig named for their language
		e = grammars.DetectLanguageByName(base[1:])
	}
	if e == nil {
		if first_line, _, _ := strings.Cut(text, "\n"); strings.HasPrefix(first_line, "#!") {
			e = grammars.DetectLanguageByShebang(first_line)
		}
	}
	return highlightable_language(e)
}

// The tree-sitter highlighters, which are expensive to create and not safe
// for concurrent use, are re-used, per language
var ts_highlighters = struct {
	sync.Mutex
	free map[string][]*gotreesitter.Highlighter
}{free: make(map[string][]*gotreesitter.Highlighter)}

func get_ts_highlighter(e *grammars.LangEntry) (*gotreesitter.Highlighter, error) {
	ts_highlighters.Lock()
	if q := ts_highlighters.free[e.Name]; len(q) > 0 {
		ans := q[len(q)-1]
		ts_highlighters.free[e.Name] = q[:len(q)-1]
		ts_highlighters.Unlock()
		return ans, nil
	}
	ts_highlighters.Unlock()
	ans, err := e.NewHighlighter()
	if err != nil {
		return nil, fmt.Errorf("failed to create a highlighter for the language %s: %w", e.Name, err)
	}
	return ans, nil
}

func put_ts_highlighter(e *grammars.LangEntry, h *gotreesitter.Highlighter) {
	ts_highlighters.Lock()
	defer ts_highlighters.Unlock()
	ts_highlighters.free[e.Name] = append(ts_highlighters.free[e.Name], h)
}

// Tokens in the order of the text, without gaps between them
type token_list struct{ tokens []token }

// The end of the text covered by the tokens
func (self *token_list) end() uint32 {
	if l := len(self.tokens); l > 0 {
		return self.tokens[l-1].end
	}
	return 0
}

// Add a token, which must not start before end(), the text before it that is
// not covered being plain text
func (self *token_list) add(start, end uint32, tt TokenType) {
	if start >= end {
		return
	}
	self.fill(start)
	if l := len(self.tokens); l > 0 && self.tokens[l-1].tt == tt {
		self.tokens[l-1].end = end
	} else {
		self.tokens = append(self.tokens, token{start, end, tt})
	}
}

// Cover the text up to pos, as plain text
func (self *token_list) fill(pos uint32) {
	if start := self.end(); start < pos {
		self.add(start, pos, Text)
	}
}

// The tokens covering all of text, in the language
func tokenize(e *grammars.LangEntry, text string) ([]token, error) {
	switch e {
	case kitty_conf_language:
		return tokenize_kitty_conf(text), nil
	case kitty_domains_language:
		return tokenize_kitty_domains_conf(text), nil
	case kitty_session_language:
		return tokenize_kitty_session(text), nil
	}
	h, err := get_ts_highlighter(e)
	if err != nil {
		return nil, err
	}
	ranges := h.Highlight(utils.UnsafeStringToBytes(text))
	put_ts_highlighter(e, h)
	n := uint32(len(text))
	tokens := token_list{tokens: make([]token, 0, 2*len(ranges)+1)}
	types := make(map[string]TokenType, 64)
	for _, r := range ranges {
		start, end := max(r.StartByte, tokens.end()), min(r.EndByte, n)
		if start >= end {
			continue
		}
		tt, found := types[r.Capture]
		if !found {
			tt = TokenTypeForCapture(r.Capture)
			types[r.Capture] = tt
		}
		tokens.add(start, end, tt)
	}
	tokens.fill(n)
	return tokens.tokens, nil
}

type highlighter struct {
	tokens_map map[string][]token
	lock       sync.Mutex
	sanitize   func(string) string
}

func (h *highlighter) Sanitize(x string) string { return h.sanitize(x) }

func (h *highlighter) HighlightFile(path string, srd StyleResolveData) (highlighted_string string, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = parallel.Format_stacktrace_on_panic(r, 1)
		}
	}()
	text, err := srd.TextForPath(path)
	if err != nil {
		return "", err
	}
	h.lock.Lock()
	tokens := h.tokens_map[path]
	h.lock.Unlock()
	if tokens == nil {
		var lang *grammars.LangEntry
		if sn, ok := srd.(SyntaxNamer); ok && sn.SyntaxName() != "" {
			lang = language_for_name(sn.SyntaxName())
		} else {
			lang = language_for_path(path, text, srd.SyntaxAliases())
		}
		if lang == nil {
			return "", fmt.Errorf("Cannot highlight %#v: %w", path, ErrNoLexer)
		}
		if tokens, err = tokenize(lang, text); err != nil {
			return "", err
		}
		h.lock.Lock()
		h.tokens_map[path] = tokens
		h.lock.Unlock()
	}
	style, err := resolved_style(srd)
	if err != nil {
		return "", err
	}
	w := strings.Builder{}
	w.Grow(len(text) * 2)
	err = ansi_formatter(&w, style, h.sanitize, text, tokens)
	return w.String(), err
}
