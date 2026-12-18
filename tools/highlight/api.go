package highlight

import (
	"errors"
	"fmt"

	"github.com/alecthomas/chroma/v2"
	"github.com/alecthomas/chroma/v2/lexers"
	"github.com/kovidgoyal/kitty/tools/utils"
)

var _ = fmt.Print

var ErrNoLexer = errors.New("No lexer available for this format")

type StyleResolveData interface {
	StyleName() string
	UseLightColors() bool
	SyntaxAliases() map[string]string
	TextForPath(string) (string, error)
}

// Implemented by a StyleResolveData that names the language of the text,
// rather than it being detected from the path and the text, see HasLexer()
type SyntaxNamer interface {
	// The name, alias or file extension of the language, empty to detect it
	SyntaxName() string
}

// Whether there is a lexer for the language of the name, alias or file
// extension, see SyntaxNamer
func HasLexer(name string) bool { return lexers.Get(name) != nil }

type Highlighter interface {
	HighlightFile(path string, srd StyleResolveData) (highlighted_string string, err error)
	Sanitize(string) string
}

func NewHighlighter(sanitize func(string) string) Highlighter {
	if sanitize == nil {
		sanitize = func(text string) string { return utils.ReplaceControlCodes(text, "    ", "\n") }
	}
	return &highlighter{sanitize: sanitize, tokens_map: make(map[string][]chroma.Token)}
}
