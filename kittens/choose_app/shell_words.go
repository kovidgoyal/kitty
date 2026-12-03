// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package choose_app

import (
	"fmt"
	"strings"

	"github.com/kovidgoyal/kitty/tools/utils"
	"github.com/kovidgoyal/kitty/tools/utils/shlex"
)

var _ = fmt.Print

// Command lines chosen by the user are stored as shell words, that is, with
// their quoting intact, so that environment variables in them can be
// expanded when they are run, as in the shell: not inside single quotes and
// without word splitting inside double quotes.

const shell_word_separators = " \t\n\r"

// split_shell_words splits s into words at unquoted whitespace, keeping the
// quotes and backslash escapes in the words. Uses the same quoting rules as
// shlex.Split.
func split_shell_words(s string) (ans []string, err error) {
	start := -1
	var quote byte
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if quote != 0 {
			switch {
			case ch == quote:
				quote = 0
			case ch == '\\' && quote == '"':
				i++
			}
			continue
		}
		if strings.IndexByte(shell_word_separators, ch) > -1 {
			if start > -1 {
				ans = append(ans, s[start:i])
				start = -1
			}
			continue
		}
		if start < 0 {
			start = i
		}
		switch ch {
		case '\'', '"':
			quote = ch
		case '\\':
			if i+1 >= len(s) {
				return nil, fmt.Errorf("extra backslash at end of: %s", s)
			}
			i++
		}
	}
	if quote != 0 {
		return nil, fmt.Errorf("unterminated quote in: %s", s)
	}
	if start > -1 {
		ans = append(ans, s[start:])
	}
	return
}

// quote_shell_word returns a shell word that is the literal text x
func quote_shell_word(x string) string {
	return utils.IfElse(x == "", "''", shlex.Quote(x))
}

func is_var_name_char(ch byte, first bool) bool {
	return ch == '_' || (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (!first && ch >= '0' && ch <= '9')
}

// parse_var_ref parses the variable reference starting at the $ at s[0].
// Returns the length of the reference, zero if it is not a reference, the
// name of the variable and the default value, if any, which is itself
// expanded.
func parse_var_ref(s string) (length int, name, default_val string, has_default bool, err error) {
	if len(s) < 2 {
		return
	}
	if s[1] != '{' {
		i := 1
		for i < len(s) && is_var_name_char(s[i], i == 1) {
			i++
		}
		// a $ not followed by a name is not a reference
		return utils.IfElse(i == 1, 0, i), s[1:i], "", false, nil
	}
	depth := 0
	end := -1
	for i := 1; i < len(s) && end < 0; i++ {
		switch {
		case s[i] == '$' && i+1 < len(s) && s[i+1] == '$':
			i++
		case s[i] == '{':
			depth++
		case s[i] == '}':
			if depth--; depth == 0 {
				end = i
			}
		}
	}
	if end < 0 {
		return 0, "", "", false, fmt.Errorf("unterminated ${ in: %s", s)
	}
	body := s[2:end]
	i := 0
	for i < len(body) && is_var_name_char(body[i], i == 0) {
		i++
	}
	name = body[:i]
	if name == "" {
		return 0, "", "", false, fmt.Errorf("invalid variable reference: %s", s[:end+1])
	}
	switch rest := body[i:]; {
	case rest == "":
	case strings.HasPrefix(rest, ":-"):
		default_val, has_default = rest[2:], true
	default:
		return 0, "", "", false, fmt.Errorf("invalid variable reference, only ${NAME} and ${NAME:-default} are supported: %s", s[:end+1])
	}
	return end + 1, name, default_val, has_default, nil
}

// expand_var expands the variable reference starting at the $ at s[0],
// returning its value and length. A $ that does not start a reference is
// returned as is, $$ is a literal $.
func expand_var(s string, getenv func(string) string) (val string, length int, err error) {
	if strings.HasPrefix(s, "$$") {
		return "$", 2, nil
	}
	length, name, default_val, has_default, err := parse_var_ref(s)
	if err != nil {
		return "", 0, err
	}
	if length == 0 {
		return "$", 1, nil
	}
	val = getenv(name)
	if val == "" && has_default {
		if val, err = expand_vars(default_val, getenv); err != nil {
			return "", 0, err
		}
	}
	return val, length, nil
}

// expand_vars expands all variable references in s, with no quote processing
func expand_vars(s string, getenv func(string) string) (string, error) {
	var b strings.Builder
	for i := 0; i < len(s); {
		if s[i] != '$' {
			b.WriteByte(s[i])
			i++
			continue
		}
		val, n, err := expand_var(s[i:], getenv)
		if err != nil {
			return "", err
		}
		b.WriteString(val)
		i += n
	}
	return b.String(), nil
}

// escape_field_codes escapes % so that the expanded values of variables are
// not treated as field codes
var escape_field_codes = strings.NewReplacer("%", "%%")

// expand_shell_word removes the quoting from a word returned by
// split_shell_words and expands the environment variables in it, except
// inside single quotes. Any % in the values of variables is escaped as %%, as
// the result is a command line with field codes. If the word is only an
// unquoted variable reference, such as $EDITOR, its value is split into
// multiple words, as in the shell.
func expand_shell_word(word string, getenv func(string) string) ([]string, error) {
	if strings.HasPrefix(word, "$") && !strings.HasPrefix(word, "$$") {
		n, _, _, _, err := parse_var_ref(word)
		if err != nil {
			return nil, err
		}
		if n == len(word) {
			val, _, err := expand_var(word, getenv)
			if err != nil {
				return nil, err
			}
			parts, err := shlex.Split(val)
			if err != nil {
				return nil, fmt.Errorf("the value of %s: %#v is not a valid command line: %w", word, val, err)
			}
			for i, p := range parts {
				parts[i] = escape_field_codes.Replace(p)
			}
			return parts, nil
		}
	}
	var b strings.Builder
	var quote byte
	for i := 0; i < len(word); {
		ch := word[i]
		switch {
		case quote == '\'':
			if ch == '\'' {
				quote = 0
			} else {
				b.WriteByte(ch)
			}
		case ch == '\\' && i+1 < len(word):
			i++
			b.WriteByte(word[i])
		case ch == '$':
			val, n, err := expand_var(word[i:], getenv)
			if err != nil {
				return nil, err
			}
			b.WriteString(escape_field_codes.Replace(val))
			i += n
			continue
		case quote == '"':
			if ch == '"' {
				quote = 0
			} else {
				b.WriteByte(ch)
			}
		case ch == '\'' || ch == '"':
			quote = ch
		default:
			b.WriteByte(ch)
		}
		i++
	}
	if quote != 0 {
		return nil, fmt.Errorf("unterminated quote in: %s", word)
	}
	return []string{b.String()}, nil
}

// expand_shell_words expands all the words, see expand_shell_word
func expand_shell_words(words []string, getenv func(string) string) (ans []string, err error) {
	for _, w := range words {
		parts, err := expand_shell_word(w, getenv)
		if err != nil {
			return nil, err
		}
		ans = append(ans, parts...)
	}
	return
}
