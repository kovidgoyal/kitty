// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"bytes"
	"fmt"
	"slices"
	"unicode/utf8"

	"github.com/kovidgoyal/kitty/tools/highlight"
	"github.com/kovidgoyal/kitty/tools/utils"
)

var _ = fmt.Print

// The largest file that is syntax highlighted, as all of it is highlighted at once
const max_highlighted_file_size = 4 << 20

// How the text of a document is highlighted, once all of it is read, see
// app.highlight_input()
type highlight_spec struct {
	// The path of the file of the text, used to detect its language
	path string
	// The name, alias or file extension of the language of the text, empty
	// to detect it, when the text is highlighted only if it is source code
	syntax string
	// Whether path is that of the input even if it is a stream, as for a file in an archive
	is_named bool
}

// The text of a document that is highlighted, before it was, with the
// colors it was highlighted for, to highlight it again when the colors of the
// terminal change, see rehighlight()
type highlighted_input struct {
	highlight_spec
	text string
	// Whether it was highlighted yet, and for light or dark colors
	styled, light bool
	// The size of the data of the source of the document, when it has the
	// text as it was highlighted, or not yet, so that it is not replaced if
	// more was read since, see Source.RestyleIfSize()
	size int64
}

// What the highlighter needs to know about the text and the colors to use
type style_resolver struct {
	style  string
	light  bool
	text   string
	syntax string
}

func (self style_resolver) StyleName() string                { return self.style }
func (self style_resolver) UseLightColors() bool             { return self.light }
func (self style_resolver) SyntaxAliases() map[string]string { return nil }
func (self style_resolver) SyntaxName() string               { return self.syntax }

// The path is only used to find the language of the text
func (self style_resolver) TextForPath(path string) (string, error) { return self.text, nil }

// Whether the data, read from the file of the path, can be highlighted, as it
// is not too large, is valid UTF-8 and has no escape codes of its own
func highlightable(data []byte, path string) error {
	switch {
	case len(data) > max_highlighted_file_size:
		return fmt.Errorf("%s is too large to highlight", path)
	case bytes.IndexByte(data, 0x1b) > -1:
		return fmt.Errorf("%s has escape codes", path)
	case !utf8.Valid(data):
		return fmt.Errorf("%s is not valid UTF-8", path)
	}
	return nil
}

// The text of the source, if it can be highlighted, see highlightable(),
// with its size
func highlightable_text(src *Source, path string) (string, int64, error) {
	_, size, _ := src.State()
	if size > max_highlighted_file_size {
		return "", size, fmt.Errorf("%s is too large to highlight", path)
	}
	var b bytes.Buffer
	b.Grow(int(size))
	n, err := src.WriteTo(&b)
	if err != nil {
		return "", n, err
	}
	if err = highlightable(b.Bytes(), path); err != nil {
		return "", n, err
	}
	return b.String(), n, nil
}

// The text, of the file of the path, with its syntax highlighted, in the
// pygments style for light or dark colors, or an error if it is not source
// code that can be highlighted. The language is that of the syntax, the name,
// alias or file extension of one, or detected from the path and the text if
// it is empty.
func highlighted_text(conf *Config, path, syntax, text string, light bool) (string, error) {
	srd := style_resolver{style: utils.IfElse(light, conf.Pygments_style, conf.Dark_pygments_style), light: light, text: text, syntax: syntax}
	h := highlight.NewHighlighter(func(s string) string { return s })
	return h.HighlightFile(path, srd)
}

// The language to highlight text in, from the value of --syntax: empty to
// detect it, or an error if there is no language of the name
func syntax_from_option(val string) (string, error) {
	switch val {
	case "auto", "never":
		return "", nil
	}
	if !highlight.HasLexer(val) {
		return "", fmt.Errorf("Unknown language to highlight the syntax of: %s", val)
	}
	return val, nil
}

// Show the error highlighting the text of the document, in the status line,
// when its language was given, otherwise it is not source code, or not
// worth highlighting, and it is only not highlighted
func (self *app) highlight_failed(d *document, spec highlight_spec, err error) {
	if spec.syntax == "" {
		return
	}
	err = fmt.Errorf("Could not highlight the syntax as %s: %w", spec.syntax, err)
	d.background_error.Store(&err)
	self.on_input_changed(d)
}

// Highlight the text of the document, all of which was read and shown as it
// is, see input_options. Called by the goroutine that read it. It is
// highlighted once the colors of the terminal are known, see rehighlight().
func (self *app) highlight_input(d *document, spec highlight_spec) {
	text, size, err := highlightable_text(d.src, spec.path)
	if err != nil {
		self.highlight_failed(d, spec, err)
		return
	}
	d.highlighted.Store(&highlighted_input{highlight_spec: spec, text: text, size: size})
	// otherwise it is highlighted once they are, see on_colors_known()
	if self.colors_known.Load() {
		self.rehighlight(d)
	}
}

// Called once the colors of the terminal are known, to highlight the text
// that was read before
func (self *app) on_colors_known() {
	self.colors_known.Store(true)
	self.rehighlight_all()
}

// Highlight the text of the document, if it is to be highlighted, all of
// it was read, and it was not highlighted yet, or the colors of the terminal
// changed since. Its lines stay the same, so the view keeps its position, and
// the selection, marks and matches of the search stay, see Source.Restyle().
// Called by goroutines, so the document is told that its input changed once
// it is highlighted.
func (self *app) rehighlight(d *document) {
	d.highlight_lock.Lock()
	defer d.highlight_lock.Unlock()
	// the colors of the terminal as they are now, which can have changed
	// back while it waited for the lock
	h, light := d.highlighted.Load(), self.light.Load()
	if h == nil || (h.styled && h.light == light) || !d.input_done.Load() {
		return
	}
	text, err := highlighted_text(self.conf, h.path, h.syntax, h.text, light)
	switch {
	case err != nil && h.styled:
		// it stays in the colors it was highlighted in, the error is shown
		err = fmt.Errorf("Could not highlight %s again: %w", h.path, err)
		d.background_error.Store(&err)
	case err != nil:
		// it is not source code, or not of the language given
		d.highlighted.Store(nil)
		self.highlight_failed(d, h.highlight_spec, err)
		return
	case !d.src.RestyleIfSize(h.size, []byte(text)):
		// more was read since, by following it, which is not highlighted
		d.highlighted.Store(nil)
		return
	default:
		d.highlighted.Store(&highlighted_input{highlight_spec: h.highlight_spec, text: h.text, styled: true, light: light, size: int64(len(text))})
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
	for _, f := range self.files.files {
		if f.doc != nil && !slices.Contains(docs, f.doc) {
			docs = append(docs, f.doc)
		}
	}
	for _, d := range docs {
		if d.highlighted.Load() != nil {
			go self.rehighlight(d)
		}
	}
}
