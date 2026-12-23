// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package highlight

import (
	"path/filepath"
	"strings"

	"github.com/kovidgoyal/kitty"
	"github.com/odvcencio/gotreesitter/grammars"
)

// Session files are highlighted by hand, like the config files of kitty, see
// kitty_conf.go. The rules follow parse_session() in kitty/session.py. This
// entry only names the language, it has no grammar.
var kitty_session_language = &grammars.LangEntry{Name: "kitty-session"}

// Whether the file is a session file, from the lower cased name of it, see
// SESSION_FILE_EXTENSIONS in kitty/session.py
func is_kitty_session(name string) bool {
	switch filepath.Ext(name) {
	case ".session", ".kitty-session", ".kitty_session":
		return true
	}
	return false
}

// Split the first word off text, which must not start with whitespace, as the
// shell would, returning its length in text and its value without quotes
func shell_word(text string) (size int, value string) {
	var b strings.Builder
	var quote byte
	ansi_c := false
	i := 0
	for ; i < len(text); i++ {
		ch := text[i]
		switch {
		case ch == '\\' && i+1 < len(text) && (quote != '\'' || ansi_c):
			i++
			b.WriteByte(text[i])
		case quote != 0:
			if ch == quote {
				quote, ansi_c = 0, false
			} else {
				b.WriteByte(ch)
			}
		case ch == ' ' || ch == '\t':
			return i, b.String()
		case ch == '\'' || ch == '"':
			quote = ch
		case ch == '$' && i+1 < len(text) && text[i+1] == '\'':
			i++
			quote, ansi_c = '\'', true
		default:
			b.WriteByte(ch)
		}
	}
	return i, b.String()
}

// The next word of the line, split as the shell would, without consuming it
func (self *conf_line) peek_shell_word() (start, end int, value string) {
	rest := strings.TrimLeft(self.line[self.pos:], " \t")
	start = len(self.line) - len(rest)
	size, value := shell_word(rest)
	return start, start + size, value
}

// The command line of launch: its options, the program to run and its
// arguments, see parse_launch_args() in kitty/launch.py
func (self *conf_line) launch() {
	first := true
	for {
		start, end, value := self.peek_shell_word()
		if start == end {
			return
		}
		self.pos = end
		// added by kitty to the session files it saves
		if first && strings.HasPrefix(value, "kitty-unserialize-data=") {
			first = false
			self.emit(start, end, CommentSpecial)
			continue
		}
		first = false
		if value == "--" {
			self.emit(start, end, Punctuation)
			start, end, _ = self.peek_shell_word()
			self.pos = end
		} else if len(value) > 1 && value[0] == '-' {
			name, _, has_value := strings.Cut(value, "=")
			takes_value, known := kitty.LaunchOptionTakesValue[name]
			tt := Name
			if !known {
				tt = Error
			}
			// the name and value separately, unless quoting prevents that
			if raw := self.line[start:end]; has_value && strings.HasPrefix(raw, name+"=") {
				self.emit(start, start+len(name), tt)
				self.emit(start+len(name)+1, end, LiteralString)
			} else {
				self.emit(start, end, tt)
			}
			if takes_value && !has_value {
				start, end, _ = self.peek_shell_word()
				self.pos = end
				self.emit(start, end, LiteralString)
			}
			continue
		}
		self.emit(start, end, NameFunction) // the program
		self.rest(LiteralString)            // its arguments
		return
	}
}

func (self *conf_line) tokenize_session() {
	if strings.HasPrefix(self.line, "#") {
		self.rest(CommentSingle)
		return
	}
	// the commands of parse_session() in kitty/session.py
	switch self.peek() {
	case "launch":
		self.word(KeywordDeclaration)
		self.launch()
	case "new_tab", "title", "os_window_title", "os_window_class", "os_window_name", "set_layout_state", "focus_matching_window":
		self.word(KeywordDeclaration)
		self.rest(LiteralString)
	case "cd":
		self.word(KeywordDeclaration)
		self.rest(NameNamespace)
	case "domain":
		self.word(KeywordDeclaration)
		self.rest(NameLabel)
	case "new_os_window", "layout", "focus", "focus_tab", "focus_os_window", "enabled_layouts",
		"os_window_size", "os_window_position", "os_window_state", "resize_window":
		self.word(KeywordDeclaration)
		self.values()
	default:
		self.word(Error)
		self.rest(Text)
	}
}

// The tokens covering all of the text of a session file
func tokenize_kitty_session(text string) []token {
	tokens := token_list{tokens: make([]token, 0, len(text)/8)}
	offset := 0
	for raw := range strings.SplitSeq(text, "\n") {
		content := strings.TrimRight(strings.TrimLeft(raw, " \t"), " \t\r")
		if content != "" {
			start := offset + len(raw) - len(strings.TrimLeft(raw, " \t"))
			l := conf_line{line: content, segments: []line_segment{{0, start}}, tokens: &tokens}
			l.tokenize_session()
		}
		offset += len(raw) + 1
	}
	tokens.fill(uint32(len(text)))
	return tokens.tokens
}
