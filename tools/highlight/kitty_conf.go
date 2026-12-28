// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package highlight

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/kovidgoyal/kitty/tools/utils"
	"github.com/odvcencio/gotreesitter/grammars"
)

// The config files of kitty and its kittens are highlighted by hand, rather
// than with a tree-sitter grammar, as their syntax is simple and line based.
// The rules follow those of the lexer used for the docs, see ConfLexer in
// docs/conf.py, and the parsing of tools/config. This entry only names the
// language, it has no grammar.
var kitty_conf_language = &grammars.LangEntry{Name: "kitty"}

// domains.conf has the syntax of the other config files, except for its alias,
// domain and copy lines, see kittens/ssh/domain_config.go
var kitty_domains_language = &grammars.LangEntry{Name: "kitty-domains"}

// Whether the file, which must be a kitty config file, is domains.conf
func is_kitty_domains_conf(path string) bool { return filepath.Base(path) == "domains.conf" }

// Whether the file is a config file of kitty or of one of its kittens, from
// its name, or from it being a .conf file in a kitty config directory
func is_kitty_conf(path string) bool {
	switch filepath.Base(path) {
	case "kitty.conf", "current-theme.conf", "dark-theme.auto.conf", "light-theme.auto.conf",
		"no-preference-theme.auto.conf", "quick-access-terminal.conf":
		return true
	}
	if !strings.EqualFold(filepath.Ext(path), ".conf") {
		return false
	}
	abspath, err := filepath.Abs(path)
	if err != nil {
		return false
	}
	dirs := strings.Split(filepath.ToSlash(filepath.Dir(abspath)), "/")
	if slices.Contains(dirs, "kitty") {
		return true
	}
	if q := os.Getenv("KITTY_CONFIG_DIRECTORY"); q != "" {
		rel, err := filepath.Rel(utils.Abspath(utils.Expanduser(q)), abspath)
		return err == nil && filepath.IsLocal(rel)
	}
	return false
}

var kitty_conf_number_pat = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^[+-]?(?:[0-9]+(\.[0-9]*)?|(\.)[0-9]+)$`)
})

var kitty_conf_color_pat = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^#(?:[0-9a-fA-F]{3}){1,4}$`)
})

// A part of a logical line, which is spread over more than one line of the
// text by continuation lines, those starting with a backslash
type line_segment struct {
	// The offsets of the part in the logical line and in the text
	line_start, text_start int
}

// A logical line of a config file, without the indentation, being tokenized
type conf_line struct {
	line     string
	segments []line_segment
	// The offset of the part of the line not yet tokenized
	pos    int
	tokens *token_list
}

// Set the type of the text of the line from start to end
func (self *conf_line) emit(start, end int, tt TokenType) {
	for i, s := range self.segments {
		limit := len(self.line)
		if i+1 < len(self.segments) {
			limit = self.segments[i+1].line_start
		}
		if a, b := max(start, s.line_start), min(end, limit); a < b {
			offset := s.text_start - s.line_start
			self.tokens.add(uint32(a+offset), uint32(b+offset), tt)
		}
	}
}

// The next word of the line, without consuming it, empty at the end of the line
func (self *conf_line) peek() string {
	rest := strings.TrimLeft(self.line[self.pos:], " \t")
	if idx := strings.IndexAny(rest, " \t"); idx > -1 {
		return rest[:idx]
	}
	return rest
}

// Consume the next word of the line, giving it the type
func (self *conf_line) word(tt TokenType) string {
	ans := self.peek()
	start := len(self.line) - len(strings.TrimLeft(self.line[self.pos:], " \t"))
	self.pos = start + len(ans)
	self.emit(start, self.pos, tt)
	return ans
}

// Consume the rest of the line, giving it the type
func (self *conf_line) rest(tt TokenType) {
	start := len(self.line) - len(strings.TrimLeft(self.line[self.pos:], " \t"))
	self.pos = len(self.line)
	self.emit(start, len(strings.TrimRight(self.line, " \t")), tt)
}

// The values of an option or the arguments of an action. From the first word
// that is not of a recognized type, the rest of the line is a string.
func (self *conf_line) values() {
	for w := self.peek(); w != ""; w = self.peek() {
		if w == "yes" || w == "no" {
			self.word(LiteralNumberBin)
		} else if m := kitty_conf_number_pat().FindStringSubmatch(w); m != nil {
			self.word(utils.IfElse(m[1] == "" && m[2] == "", LiteralNumberInteger, LiteralNumberFloat))
		} else if kitty_conf_color_pat().MatchString(w) {
			self.word(LiteralString)
		} else {
			self.rest(LiteralString)
		}
	}
}

func (self *conf_line) action() {
	self.word(NameFunction)
	self.values()
}

// The length of the word at the start of text, which is quoted as in a shell.
// A word with an unterminated quote ends at the first space.
func shell_word_length(text string) int {
	var quote byte
	for i := 0; i < len(text); i++ {
		switch ch := text[i]; {
		case ch == '\\' && quote != '\'':
			i++
		case quote != 0:
			if ch == quote {
				quote = 0
			}
		case ch == '"' || ch == '\'':
			quote = ch
		case ch == ' ' || ch == '\t':
			return i
		}
	}
	if quote != 0 {
		if idx := strings.IndexAny(text, " \t"); idx > -1 {
			return idx
		}
	}
	return len(text)
}

// Consume the next word of the line, which can be quoted and have spaces in it,
// giving it the type
func (self *conf_line) shell_word(tt TokenType) {
	rest := strings.TrimLeft(self.line[self.pos:], " \t")
	start := len(self.line) - len(rest)
	self.pos = start + shell_word_length(rest)
	self.emit(start, self.pos, tt)
}

// The options of map, which come before the key
func (self *conf_line) map_options() {
	for strings.HasPrefix(self.peek(), "--") {
		name, _, has_value := strings.Cut(self.peek()[2:], "=")
		// the fields of KeyMapOptions in kitty/options/utils.py
		switch strings.ReplaceAll(name, "-", "_") {
		case "when_focus_on", "new_mode", "mode", "on_unknown", "on_action", "timeout", "allow_fallback":
			self.shell_word(Name)
		default:
			self.word(Error)
			continue
		}
		if !has_value {
			self.shell_word(LiteralString)
		}
	}
}

// The arguments of copy in domains.conf, which are those of the ssh kitten
func (self *conf_line) copy_args() {
	for w := self.peek(); w != ""; w = self.peek() {
		if !strings.HasPrefix(w, "--") {
			self.shell_word(LiteralString)
			continue
		}
		name, _, has_value := strings.Cut(w[2:], "=")
		switch strings.ReplaceAll(name, "_", "-") {
		case "glob":
			self.shell_word(Name)
		case "dest", "exclude", "symlink-strategy":
			self.shell_word(Name)
			if !has_value {
				self.shell_word(LiteralString)
			}
		default:
			self.word(Error)
		}
	}
}

// Tokenize a line that differs in domains.conf, returning false for the others
func (self *conf_line) tokenize_domains_line() bool {
	switch self.peek() {
	case "alias":
		self.word(KeywordDeclaration)
		self.word(NameLabel)     // the name
		self.word(NameNamespace) // the address
		self.rest(LiteralString) // the options for ssh
	case "domain":
		self.word(KeywordDeclaration)
		for self.peek() != "" {
			self.word(NameNamespace) // the patterns
		}
	case "copy":
		self.word(NameVariable)
		self.copy_args()
	default:
		return false
	}
	return true
}

func (self *conf_line) tokenize() {
	if strings.HasPrefix(self.line, "#") {
		// only a whole line is a comment, a # elsewhere is part of a value
		self.rest(CommentSingle)
		return
	}
	switch self.peek() {
	case "include", "globinclude", "envinclude", "geninclude":
		self.word(CommentPreproc)
		self.rest(NameNamespace)
	case "map":
		self.word(KeywordDeclaration)
		self.map_options()
		self.word(Literal) // the key
		self.action()
	case "mouse_map":
		self.word(KeywordDeclaration)
		self.word(LiteralString) // the button
		self.word(NameVariable)  // the event
		self.word(LiteralString) // the modes, only in kitty.conf
		self.action()
	case "symbol_map":
		self.word(KeywordDeclaration)
		self.word(LiteralString) // the code points
		self.rest(Literal)       // the font
	default:
		self.word(NameVariable)
		self.values()
	}
}

// The tokens covering all of the text of a config file
func tokenize_kitty_conf(text string) []token {
	return tokenize_conf_lines(text, false)
}

// The tokens covering all of the text of domains.conf
func tokenize_kitty_domains_conf(text string) []token {
	return tokenize_conf_lines(text, true)
}

func tokenize_conf_lines(text string, is_domains_conf bool) []token {
	tokens := token_list{tokens: make([]token, 0, len(text)/8)}
	var line strings.Builder
	var segments []line_segment
	flush := func() {
		if len(segments) > 0 {
			l := conf_line{line: line.String(), segments: segments, tokens: &tokens}
			if !is_domains_conf || !l.tokenize_domains_line() {
				l.tokenize()
			}
			line.Reset()
			segments = segments[:0]
		}
	}
	offset := 0
	for raw := range strings.SplitSeq(text, "\n") {
		content := strings.TrimLeft(strings.TrimSuffix(raw, "\r"), " \t")
		start := offset + len(strings.TrimSuffix(raw, "\r")) - len(content)
		offset += len(raw) + 1
		if rest, is_continuation := strings.CutPrefix(content, `\`); is_continuation && len(segments) > 0 {
			// the backslash is not part of the line
			segments = append(segments, line_segment{line.Len(), start + 1})
			line.WriteString(rest)
			continue
		}
		flush()
		if content != "" {
			segments = append(segments, line_segment{0, start})
			line.WriteString(content)
		}
	}
	flush()
	tokens.fill(uint32(len(text)))
	return tokens.tokens
}
