// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"bytes"
	"fmt"
	"os"
	"unicode/utf8"

	"github.com/kovidgoyal/kitty/tools/highlight"
)

var _ = fmt.Print

// The largest file that is syntax highlighted, as all of it is highlighted before any of it is shown
const max_highlighted_file_size = 4 << 20

// What the highlighter needs to know about the file and the colors to use
type style_resolver struct {
	style string
	light bool
}

func (self style_resolver) StyleName() string                { return self.style }
func (self style_resolver) UseLightColors() bool             { return self.light }
func (self style_resolver) SyntaxAliases() map[string]string { return nil }

// The text of the file, if it is small, valid UTF-8 and has no escape codes of its own
func (self style_resolver) TextForPath(path string) (string, error) {
	st, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if st.Size() > max_highlighted_file_size {
		return "", fmt.Errorf("%s is too large to highlight", path)
	}
	data, err := os.ReadFile(path)
	switch {
	case err != nil:
		return "", err
	case len(data) > max_highlighted_file_size:
		return "", fmt.Errorf("%s is too large to highlight", path)
	case bytes.IndexByte(data, 0x1b) > -1:
		return "", fmt.Errorf("%s has escape codes", path)
	case !utf8.Valid(data):
		return "", fmt.Errorf("%s is not valid UTF-8", path)
	}
	return string(data), nil
}

// The text of the file with its syntax highlighted, or an error if it is not
// a file that is highlighted, see style_resolver.TextForPath()
func highlighted_text(path string, srd style_resolver) (string, error) {
	h := highlight.NewHighlighter(func(s string) string { return s })
	return h.HighlightFile(path, srd)
}
