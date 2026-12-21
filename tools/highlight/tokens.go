// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package highlight

import (
	"strings"
)

// The pygments token types, that styles assign colors to. The numbering
// encodes the hierarchy, the category is a multiple of 1000 and the
// sub-category a multiple of 100, see TokenType.Category() and
// TokenType.SubCategory().
type TokenType int

const (
	Background TokenType = -1 - iota
	Error
	Other
)

const (
	Keyword TokenType = 1000 + iota
	KeywordConstant
	KeywordDeclaration
	KeywordNamespace
	KeywordPseudo
	KeywordReserved
	KeywordType
)

const (
	Name TokenType = 2000 + iota
	NameAttribute
	NameClass
	NameConstant
	NameDecorator
	NameEntity
	NameException
	NameKeyword
	NameLabel
	NameNamespace
	NameOperator
	NameOther
	NamePseudo
	NameProperty
	NameTag
)

const (
	NameBuiltin TokenType = 2100 + iota
	NameBuiltinPseudo
)

const (
	NameVariable TokenType = 2200 + iota
	NameVariableAnonymous
	NameVariableClass
	NameVariableGlobal
	NameVariableInstance
	NameVariableMagic
)

const (
	NameFunction TokenType = 2300 + iota
	NameFunctionMagic
)

const (
	Literal TokenType = 3000 + iota
	LiteralDate
	LiteralOther
)

const (
	LiteralString TokenType = 3100 + iota
	LiteralStringAffix
	LiteralStringAtom
	LiteralStringBacktick
	LiteralStringBoolean
	LiteralStringChar
	LiteralStringDelimiter
	LiteralStringDoc
	LiteralStringDouble
	LiteralStringEscape
	LiteralStringHeredoc
	LiteralStringInterpol
	LiteralStringName
	LiteralStringOther
	LiteralStringRegex
	LiteralStringSingle
	LiteralStringSymbol
)

const (
	LiteralNumber TokenType = 3200 + iota
	LiteralNumberBin
	LiteralNumberFloat
	LiteralNumberHex
	LiteralNumberInteger
	LiteralNumberIntegerLong
	LiteralNumberOct
	LiteralNumberByte
)

const (
	Operator TokenType = 4000 + iota
	OperatorWord
	OperatorReserved
)

const (
	Punctuation TokenType = 5000 + iota
)

const (
	Comment TokenType = 6000 + iota
	CommentHashbang
	CommentMultiline
	CommentSingle
	CommentSpecial
)

const (
	CommentPreproc TokenType = 6100 + iota
	CommentPreprocFile
)

const (
	Generic TokenType = 7000 + iota
	GenericDeleted
	GenericEmph
	GenericError
	GenericHeading
	GenericInserted
	GenericOutput
	GenericPrompt
	GenericStrong
	GenericSubheading
	GenericTraceback
	GenericUnderline
)

const (
	Text TokenType = 8000 + iota
	TextWhitespace
	TextSymbol
	TextPunctuation
)

func (t TokenType) Category() TokenType    { return t / 1000 * 1000 }
func (t TokenType) SubCategory() TokenType { return t / 100 * 100 }

// The token type of a tree-sitter highlight capture name, such as
// keyword.function or string.special.url. The names follow the conventions of
// nvim-treesitter, with a few older or editor specific variants used by some
// grammars. Unknown names are looked up without their last component, so
// that function.method.call falls back to function.method and then to
// function, and names that are not known at all are plain Text.
func TokenTypeForCapture(capture string) TokenType {
	for {
		if t, ok := token_type_for_capture(capture); ok {
			return t
		}
		idx := strings.LastIndexByte(capture, '.')
		if idx < 0 {
			return Text
		}
		capture = capture[:idx]
	}
}

func token_type_for_capture(capture string) (TokenType, bool) {
	switch capture {
	case "comment", "comment.line", "comment.block", "comment.unused", "comment.discard":
		return Comment, true
	case "comment.documentation", "comment.doc":
		return LiteralStringDoc, true
	case "comment.error", "comment.warning", "comment.todo", "comment.note", "comment.hint":
		return CommentSpecial, true
	case "preproc", "define", "keyword.directive", "function.macro", "constant.macro":
		return CommentPreproc, true
	case "include", "import", "keyword.import", "keyword.control.import":
		return KeywordNamespace, true
	case "module", "namespace":
		return NameNamespace, true
	case "module.builtin":
		return NameBuiltin, true

	case "keyword", "keyword.control", "keyword.function", "keyword.return", "keyword.control.return",
		"keyword.conditional", "keyword.control.conditional", "conditional", "keyword.repeat",
		"keyword.control.repeat", "repeat", "keyword.exception", "keyword.control.exception", "exception",
		"keyword.coroutine", "keyword.debug", "debug":
		return Keyword, true
	case "keyword.operator":
		return OperatorWord, true
	case "keyword.type", "keyword.modifier", "keyword.storage", "storageclass", "type.qualifier", "keyword.variable":
		return KeywordDeclaration, true
	case "boolean", "constant.builtin", "constant.builtin.boolean", "constant.language", "constant.null":
		return KeywordConstant, true

	case "string", "string.special.grammar", "string.code":
		return LiteralString, true
	case "string.documentation":
		return LiteralStringDoc, true
	case "string.escape", "escape", "constant.character.escape":
		return LiteralStringEscape, true
	case "string.regex", "string.regexp", "string.special.regex", "regexp":
		return LiteralStringRegex, true
	case "string.special", "string.special.path", "character.special":
		return LiteralStringOther, true
	case "string.special.symbol", "symbol":
		return LiteralStringSymbol, true
	case "string.special.url", "string.special.uri", "text.uri", "markup.link.url":
		return NameAttribute, true
	case "string.special.key":
		return NameTag, true
	case "character", "constant.character":
		return LiteralStringChar, true
	case "embedded":
		return LiteralStringInterpol, true
	case "number", "constant.numeric", "constant.numeric.integer":
		return LiteralNumber, true
	case "number.float", "float", "constant.numeric.float":
		return LiteralNumberFloat, true

	case "variable", "identifier", "variable.parameter", "parameter", "variable.local":
		return Name, true
	case "variable.builtin", "variable.parameter.builtin", "parameter.builtin", "variable.special":
		return NameBuiltinPseudo, true
	case "variable.member", "variable.other.member", "field", "property":
		return NameProperty, true
	case "variable.global":
		return NameVariableGlobal, true
	case "constant", "identifier.constant", "enumMember":
		return NameConstant, true
	case "function", "function.call", "function.method", "function.method.call", "method", "method.call":
		return NameFunction, true
	case "function.builtin", "function.method.builtin", "function.defaultLibrary", "method.defaultLibrary":
		return NameBuiltin, true
	case "function.special":
		return NameFunctionMagic, true
	case "constructor", "type", "type.definition", "type.declaration", "class", "interface", "type.enum":
		return NameClass, true
	case "type.builtin", "type.defaultLibrary":
		return KeywordType, true
	case "attribute", "decorator", "annotation":
		return NameDecorator, true
	case "attribute.builtin":
		return NameBuiltin, true
	case "label":
		return NameLabel, true
	case "tag", "tag.builtin":
		return NameTag, true
	case "tag.attribute":
		return NameAttribute, true
	case "tag.delimiter", "punctuation", "punctuation.bracket", "punctuation.delimiter", "punctuation.special", "delimiter":
		return Punctuation, true
	case "tag.error", "error":
		return Error, true
	case "operator":
		return Operator, true

	case "markup.heading", "markup.heading.1", "text.title", "title":
		return GenericHeading, true
	case "markup.heading.2", "markup.heading.3", "markup.heading.4", "markup.heading.5", "markup.heading.6":
		return GenericSubheading, true
	case "markup.strong", "text.strong", "emphasis.strong":
		return GenericStrong, true
	case "markup.italic", "text.emphasis", "emphasis", "markup.quote":
		return GenericEmph, true
	case "markup.underline", "text.underline":
		return GenericUnderline, true
	case "markup.strikethrough":
		return GenericDeleted, true
	case "markup.link", "markup.link.label", "text.reference":
		return NameTag, true
	case "markup.raw", "markup.raw.block", "text.literal":
		return LiteralStringBacktick, true
	case "markup.list", "markup.list.checked", "markup.list.unchecked":
		return Keyword, true
	case "markup.math":
		return LiteralString, true
	case "diff.plus":
		return GenericInserted, true
	case "diff.minus":
		return GenericDeleted, true
	case "text.warning", "text.danger", "warning":
		return GenericError, true
	}
	return Text, false
}
