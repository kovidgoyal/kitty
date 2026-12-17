// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"slices"
	"unicode/utf8"

	"github.com/kovidgoyal/kitty/tools/highlight"
	"github.com/kovidgoyal/kitty/tools/utils"
)

var _ = fmt.Print

// The largest file that is syntax highlighted, as all of it is highlighted before any of it is shown
const max_highlighted_file_size = 4 << 20

// The text of a file that was highlighted, before it was, with the colors it
// was highlighted for, to highlight it again when the colors of the terminal
// change, see rehighlight()
type highlighted_input struct {
	path, text string
	light      bool
}

// What the highlighter needs to know about the text and the colors to use
type style_resolver struct {
	style string
	light bool
	text  string
}

func (self style_resolver) StyleName() string                { return self.style }
func (self style_resolver) UseLightColors() bool             { return self.light }
func (self style_resolver) SyntaxAliases() map[string]string { return nil }

// The path is only used to find the language of the text
func (self style_resolver) TextForPath(path string) (string, error) { return self.text, nil }

// The text of the file f, named path, if it is a regular file that is small,
// valid UTF-8 and has no escape codes of its own, so that it is highlighted.
// The text is read from f, which is not opened again.
func highlightable_text(f *os.File, path string) (string, error) {
	st, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !st.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a regular file", path)
	}
	if st.Size() > max_highlighted_file_size {
		return "", fmt.Errorf("%s is too large to highlight", path)
	}
	data, err := io.ReadAll(io.LimitReader(f, max_highlighted_file_size+1))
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

// The text, of the file of the path, with its syntax highlighted, in the
// pygments style for light or dark colors, or an error if it is not source
// code that can be highlighted
func highlighted_text(conf *Config, path, text string, light bool) (string, error) {
	srd := style_resolver{style: utils.IfElse(light, conf.Pygments_style, conf.Dark_pygments_style), light: light, text: text}
	h := highlight.NewHighlighter(func(s string) string { return s })
	return h.HighlightFile(path, srd)
}

// What highlights the text of the document, read from the file of the path,
// in the colors of the terminal, keeping the text to highlight it again when
// they change, see input_options
func (self *app) highlighter(d *document, path string) func(f *os.File) (string, error) {
	conf, light := self.conf, self.light.Load()
	return func(f *os.File) (string, error) {
		text, err := highlightable_text(f, path)
		if err != nil {
			return "", err
		}
		ans, err := highlighted_text(conf, path, text, light)
		if err == nil {
			d.highlighted.Store(&highlighted_input{path: path, text: text, light: light})
		}
		return ans, err
	}
}

// Highlight the text of the document again, if it was highlighted, all of
// it was read, and the colors of the terminal changed since. Its lines stay
// the same, so the view keeps its position, and the selection, marks and
// matches of the search stay, see Source.Restyle(). Called by goroutines, so
// the document is told that its input changed once it is highlighted.
func (self *app) rehighlight(d *document) {
	d.highlight_lock.Lock()
	defer d.highlight_lock.Unlock()
	// the colors of the terminal as they are now, which can have changed
	// back while it waited for the lock
	h, light := d.highlighted.Load(), self.light.Load()
	if h == nil || h.light == light || !d.input_done.Load() {
		return
	}
	text, err := highlighted_text(self.conf, h.path, h.text, light)
	if err != nil {
		// it stays in the colors it was highlighted in, the error is shown
		err = fmt.Errorf("Could not highlight %s again: %w", h.path, err)
		d.highlight_error.Store(&err)
	} else {
		d.src.Restyle([]byte(text))
		d.highlighted.Store(&highlighted_input{path: h.path, text: h.text, light: light})
		self.refilter(d)
	}
	self.on_input_changed(d)
}

// Highlight the text of the documents shown, and that were shown, again,
// for the colors of the terminal, see rehighlight()
func (self *app) rehighlight_all() {
	docs := []*document{self.document}
	if self.filter != nil {
		docs = append(docs, self.filter.base)
	}
	for _, d := range self.files.docs {
		if d != nil && !slices.Contains(docs, d) {
			docs = append(docs, d)
		}
	}
	for _, d := range docs {
		if d.highlighted.Load() != nil {
			go self.rehighlight(d)
		}
	}
}
