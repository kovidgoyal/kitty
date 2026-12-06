// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"fmt"
)

var _ = fmt.Print

// The methods called by Parser, one for each thing the VT parser in
// kitty/vt-parser.c dispatches, see kitty_tests/parser_tests.json for the
// calls made for a given input.
type Handler interface {
	// Text to draw, valid only until Draw() returns. As in kitty, the C0
	// controls BEL, BS, HT, LF, VT, FF, CR, SO and SI in the text are not
	// split out by the parser, as the Screen draw loop has to look at every
	// char anyway to handle them. Other C0 controls are in the text too and
	// have to be ignored.
	Draw(text []rune)
	// A malformed or unsupported escape code, the message is what is logged
	// by kitty.
	Error(msg string)

	// ESC D, ESC E and ESC M
	Index()
	NextLine()
	ReverseIndex()
	// ESC H
	SetTabStop()
	// ESC 7 and ESC 8
	SaveCursor()
	RestoreCursor()
	// ESC > and ESC =
	NormalKeypadMode()
	AlternateKeypadMode()
	// ESC # 8
	Align()
	// ESC c
	Reset()
	// ESC ( and ESC ), which is 0 for G0 and 1 for G1, and the final char of
	// the code, one of A, B, 0, U or V
	DesignateCharset(which uint8, charset byte)
}

// Embed this in a Handler that only needs some of the methods
type NoopHandler struct{}

func (NoopHandler) Draw(text []rune)                           {}
func (NoopHandler) Error(msg string)                           {}
func (NoopHandler) Index()                                     {}
func (NoopHandler) NextLine()                                  {}
func (NoopHandler) ReverseIndex()                              {}
func (NoopHandler) SetTabStop()                                {}
func (NoopHandler) SaveCursor()                                {}
func (NoopHandler) RestoreCursor()                             {}
func (NoopHandler) NormalKeypadMode()                          {}
func (NoopHandler) AlternateKeypadMode()                       {}
func (NoopHandler) Align()                                     {}
func (NoopHandler) Reset()                                     {}
func (NoopHandler) DesignateCharset(which uint8, charset byte) {}

var _ Handler = NoopHandler{}
