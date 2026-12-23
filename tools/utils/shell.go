// License: GPLv3 Copyright: 2022, Kovid Goyal, <kovid at kovidgoyal.net>

package utils

import (
	"fmt"
	"strings"
)

var _ = fmt.Print

// Quotes arbitrary strings for bash, dash and zsh
func QuoteStringForSH(x string) string {
	parts := strings.Split(x, "'")
	for i, p := range parts {
		parts[i] = "'" + p + "'"
	}
	return strings.Join(parts, "\"'\"")
}

// Quotes arbitrary strings for fish
func QuoteStringForFish(x string) string {
	x = strings.ReplaceAll(x, "\\", "\\\\")
	x = strings.ReplaceAll(x, "'", "\\'")
	return "'" + x + "'"
}

// Escapes shell meta characters, including glob characters, the way zsh
// file completion does, except that a leading ~ is left alone so that it is
// still expanded by the shell
func EscapeSHMetaCharacters(x string) string {
	ans := strings.Builder{}
	ans.Grow(len(x) + 32)
	for i, ch := range x {
		switch ch {
		case '\\', '|', '&', ';', '<', '>', '(', ')', '$', '\'', '"', ' ', '\t', '`', '*', '?', '[', ']', '{', '}', '#', '^', '!':
			ans.WriteRune('\\')
		case '=':
			if i == 0 {
				ans.WriteRune('\\')
			}
		case '~':
			if i > 0 {
				ans.WriteRune('\\')
			}
		case '\n':
			// a backslash followed by a newline is a line continuation
			ans.WriteString(`$'\n'`)
			continue
		}
		ans.WriteRune(ch)
	}
	return ans.String()
}
