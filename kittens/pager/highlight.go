// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"bytes"
	"fmt"
	"io"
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
	// The file whose text is highlighted, which must be a regular file, as
	// it is read again from its start if it is not highlighted
	f *os.File
}

func (self style_resolver) StyleName() string                { return self.style }
func (self style_resolver) UseLightColors() bool             { return self.light }
func (self style_resolver) SyntaxAliases() map[string]string { return nil }

// The text of the file, if it is small, valid UTF-8 and has no escape codes
// of its own. The path is only used to find the language of the text.
func (self style_resolver) TextForPath(path string) (string, error) {
	st, err := self.f.Stat()
	if err != nil {
		return "", err
	}
	if !st.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a regular file", path)
	}
	if st.Size() > max_highlighted_file_size {
		return "", fmt.Errorf("%s is too large to highlight", path)
	}
	data, err := io.ReadAll(io.LimitReader(self.f, max_highlighted_file_size+1))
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

// The text of the file f, named path, with its syntax highlighted, or an
// error if it is not a file that is highlighted, see
// style_resolver.TextForPath(). The text is read from f, which is not opened
// again, as the path can be that of a pipe, whose data can be read only once.
func highlighted_text(f *os.File, path string, srd style_resolver) (string, error) {
	srd.f = f
	h := highlight.NewHighlighter(func(s string) string { return s })
	return h.HighlightFile(path, srd)
}
