// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"fmt"
	"math"
)

var _ = fmt.Print

// The methods called by Parser, one for each thing the VT parser in
// kitty/vt-parser.c dispatches, see kitty_tests/parser_tests.json for the
// calls made for a given input.
//
// Arguments that are pointers or slices are owned by the parser and are
// reused for later escape codes, so a handler that needs one after it
// returns must copy it, for example *cmd for a command. A handler must not
// call Parse() on the parser that is calling it, as that overwrites the
// arguments it is still using.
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

	// CSI codes. Counts are the parameter or its default, a negative
	// parameter is reported with Error() instead. Which codes the same method
	// is for is noted for each.
	// CSI @
	InsertCharacters(n uint)
	// CSI b
	RepeatCharacter(n uint)
	// CSI A
	CursorUp(n uint)
	// CSI B and CSI e
	CursorDown(n uint)
	VerticalPositionRelative(n uint)
	// CSI C and CSI a
	CursorForward(n uint)
	// CSI D
	CursorBack(n uint)
	// CSI E
	CursorNextLine(n uint)
	// CSI F
	CursorPrevLine(n uint)
	// CSI G and CSI `
	CursorToColumn(n uint)
	// CSI d
	CursorToLine(n uint)
	// CSI Z
	BackTab(n uint)
	// CSI I
	TabN(n uint)
	// CSI H and CSI f
	CursorPosition(y uint, x uint)
	// CSI J, private is CSI ? J
	EraseInDisplay(how uint, private bool)
	// CSI K, private is CSI ? K
	EraseInLine(how uint, private bool)
	// CSI L
	InsertLines(n uint)
	// CSI M
	DeleteLines(n uint)
	// CSI P
	DeleteCharacters(n uint)
	// CSI X
	EraseCharacters(n uint)
	// CSI # P
	PushColors(n uint)
	// CSI # Q
	PopColors(n uint)
	// CSI # R
	ReportColorStack()
	// CSI c, start_modifier is the char after the CSI, if any
	ReportDeviceAttributes(which uint, start_modifier byte)
	// CSI g
	ClearTabStop(how uint)
	// CSI ? 5 W
	ResetTabStops()
	// CSI n, private is CSI ? n
	ReportDeviceStatus(which uint, private bool)
	// CSI h, once for each mode, private is CSI ? h
	SetMode(mode uint, private bool)
	// CSI l, once for each mode
	ResetMode(mode uint, private bool)
	// CSI ? s with modes
	SaveMode(mode uint, private bool)
	// CSI ? r with modes
	RestoreMode(mode uint, private bool)
	// CSI ? s
	SaveModes()
	// CSI ? r
	RestoreModes()
	// CSI 14, 16 and 18 t
	ReportSize(which uint, unused uint)
	// CSI 22 and 23 t
	ManipulateTitleStack(op uint, which uint)
	// CSI ? u
	ReportKeyEncodingFlags()
	// CSI = u
	SetKeyEncodingFlags(flags uint, how uint)
	// CSI > u
	PushKeyEncodingFlags(flags uint)
	// CSI < u
	PopKeyEncodingFlags(count uint)
	// CSI r
	SetMargins(top uint, bottom uint)
	// CSI * x
	DECSACE(n uint)
	MarkTabCells(count, tab uint)
	// CSI SP k
	SetBidiDirection(direction uint, flags uint)
	// CSI SP q
	SetCursorShape(shape uint, end_modifier byte)
	// CSI > q
	XTVersion(n uint)
	// CSI S
	Scroll(n uint)
	// CSI T
	ReverseScroll(n uint)
	// CSI + T
	ReverseScrollAndFillFromScrollback(n uint)
	// CSI $ p, private is CSI ? $ p
	ReportModeStatus(mode uint, private bool)
	// CSI ! p
	SoftReset()
	// CSI > m
	ModifyOtherKeys(level uint, flags uint)
	// CSI m. The params that are slices are only valid until the call returns.
	// is_group is true for the sub-parameters of a color given with :
	SelectGraphicRendition(params []int32, is_group bool)
	// CSI $ r
	DECCARA(region Region, params []int32, is_group bool)
	// CSI > SP q, first is the first parameter. params is nil if there are no parameters at all
	// and empty if there is only the first.
	MultiCursor(first int32, params []int32)

	// OSC codes. The data is the bytes after the code and its ;, valid only
	// until the call returns. It is not checked to be UTF-8.
	// OSC 0 and OSC 2
	SetTitle(title []byte)
	// OSC 0 and OSC 1
	SetIcon(icon []byte)
	// OSC 4 and OSC 104
	SetColorTableColor(code uint, data []byte)
	// OSC 7 and OSC 9;9, code is the first number of the OSC
	ProcessCwdNotification(code uint, data []byte)
	// OSC 8, id and url are nil if not specified
	SetActiveHyperlink(id []byte, url []byte)
	// OSC 9, 99, 777 and 1337
	DesktopNotify(code uint, data []byte)
	// OSC 10, 11, 12, 17, 19, 22, 110, 111, 112, 117 and 119
	SetDynamicColor(code uint, data []byte)
	// OSC 21
	ColorControl(code uint, data []byte)
	// OSC 52 and OSC 5522. The code is -52 for a part of an OSC 52 that is
	// too long. A part is all the data received so far, minus its last byte,
	// so it is at least the length limit and can be much larger. The rest is
	// sent as the data of a new OSC 52 with an empty first field.
	ClipboardControl(code int, data []byte)
	// OSC 133, the data is what follows the 133; and can be empty or contain
	// NUL bytes. The C Screen ignores empty data and uses only the part
	// before the first NUL, implementations must do the same.
	ShellPromptMarking(data []byte)
	// OSC 5113
	FileTransmission(data []byte)
	// OSC 30001 and OSC 30101
	PushDynamicColors()
	PopDynamicColors()
	// OSC 3008
	OscContext(data []byte)
	// OSC 7501
	ProgramStatusReport(data []byte)
	// OSC 5524
	ActivationTokenRequest(data []byte)
	// OSC 5525
	OpenUrlRequest(data []byte)
	// OSC 66, OSC 72 and OSC 2254, the commands and payloads are valid only
	// until the call returns
	// OSC 66, the payload is the text
	HandleMultiCellCommand(cmd *MultiCellCommand, payload []byte)
	// OSC 72
	HandleDnDCommand(cmd *DnDCommand, payload []byte)
	// OSC 2254
	HandleSmoothScrollCommand(cmd *SmoothScrollCommand)

	// APC G, the command and the payload, which is decoded from base64, are
	// valid only until the call returns
	HandleGraphicsCommand(cmd *GraphicsCommand, payload []byte)
	// APC 25a1, the glyph protocol. The command and payload are valid only
	// until the call returns.
	HandleGlyphCommand(cmd *GlyphCommand, payload []byte)

	// DCS codes. The data is valid only until the call returns.
	// DCS + q and DCS $ q, kind is the + or $ and query the rest of the code
	RequestCapabilities(kind byte, query []byte)
	// DCS = 1 s and DCS = 2 s
	StartPendingMode()
	StopPendingMode()
	// DCS @kitty-<kind>, the data is what follows the | or for the cmd kind,
	// what follows the cmd, so it starts with the {
	HandleKittyDCS(kind KittyDCSKind, data []byte)
}

// The kind of a DCS @kitty-<kind> code
type KittyDCSKind string

const (
	KittyDCSCmd                     KittyDCSKind = "cmd"
	KittyDCSOverlayReady            KittyDCSKind = "overlay-ready"
	KittyDCSKittenResult            KittyDCSKind = "kitten-result"
	KittyDCSPrint                   KittyDCSKind = "print"
	KittyDCSEcho                    KittyDCSKind = "echo"
	KittyDCSSSH                     KittyDCSKind = "ssh"
	KittyDCSAsk                     KittyDCSKind = "ask"
	KittyDCSClone                   KittyDCSKind = "clone"
	KittyDCSEdit                    KittyDCSKind = "edit"
	KittyDCSEdit2                   KittyDCSKind = "edit2"
	KittyDCSColorScheme             KittyDCSKind = "color-scheme"
	KittyDCSRestoreCursorAppearance KittyDCSKind = "restore-cursor-appearance"
	KittyDCSDomain                  KittyDCSKind = "domain"
	KittyDCSDomainConnect           KittyDCSKind = "domain-connect"
)

// The position of a SmoothScrollCommand when it is not specified
const SmoothScrollNoPosition = math.MinInt32

// The rectangle of the parameters of CSI $ r
type Region struct {
	Left, Top, Right, Bottom uint32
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

func (NoopHandler) InsertCharacters(n uint)                                      {}
func (NoopHandler) RepeatCharacter(n uint)                                       {}
func (NoopHandler) CursorUp(n uint)                                              {}
func (NoopHandler) CursorDown(n uint)                                            {}
func (NoopHandler) VerticalPositionRelative(n uint)                              {}
func (NoopHandler) CursorForward(n uint)                                         {}
func (NoopHandler) CursorBack(n uint)                                            {}
func (NoopHandler) CursorNextLine(n uint)                                        {}
func (NoopHandler) CursorPrevLine(n uint)                                        {}
func (NoopHandler) CursorToColumn(n uint)                                        {}
func (NoopHandler) CursorToLine(n uint)                                          {}
func (NoopHandler) BackTab(n uint)                                               {}
func (NoopHandler) TabN(n uint)                                                  {}
func (NoopHandler) CursorPosition(y uint, x uint)                                {}
func (NoopHandler) EraseInDisplay(how uint, private bool)                        {}
func (NoopHandler) EraseInLine(how uint, private bool)                           {}
func (NoopHandler) InsertLines(n uint)                                           {}
func (NoopHandler) DeleteLines(n uint)                                           {}
func (NoopHandler) DeleteCharacters(n uint)                                      {}
func (NoopHandler) EraseCharacters(n uint)                                       {}
func (NoopHandler) PushColors(n uint)                                            {}
func (NoopHandler) PopColors(n uint)                                             {}
func (NoopHandler) ReportColorStack()                                            {}
func (NoopHandler) ReportDeviceAttributes(which uint, start_modifier byte)       {}
func (NoopHandler) ClearTabStop(how uint)                                        {}
func (NoopHandler) ResetTabStops()                                               {}
func (NoopHandler) ReportDeviceStatus(which uint, private bool)                  {}
func (NoopHandler) SetMode(mode uint, private bool)                              {}
func (NoopHandler) ResetMode(mode uint, private bool)                            {}
func (NoopHandler) SaveMode(mode uint, private bool)                             {}
func (NoopHandler) RestoreMode(mode uint, private bool)                          {}
func (NoopHandler) SaveModes()                                                   {}
func (NoopHandler) RestoreModes()                                                {}
func (NoopHandler) ReportSize(which uint, unused uint)                           {}
func (NoopHandler) ManipulateTitleStack(op uint, which uint)                     {}
func (NoopHandler) ReportKeyEncodingFlags()                                      {}
func (NoopHandler) SetKeyEncodingFlags(flags uint, how uint)                     {}
func (NoopHandler) PushKeyEncodingFlags(flags uint)                              {}
func (NoopHandler) PopKeyEncodingFlags(count uint)                               {}
func (NoopHandler) SetMargins(top uint, bottom uint)                             {}
func (NoopHandler) MarkTabCells(count, tab uint)                                 {}
func (NoopHandler) DECSACE(n uint)                                               {}
func (NoopHandler) SetBidiDirection(direction uint, flags uint)                  {}
func (NoopHandler) SetCursorShape(shape uint, end_modifier byte)                 {}
func (NoopHandler) XTVersion(n uint)                                             {}
func (NoopHandler) Scroll(n uint)                                                {}
func (NoopHandler) ReverseScroll(n uint)                                         {}
func (NoopHandler) ReverseScrollAndFillFromScrollback(n uint)                    {}
func (NoopHandler) ReportModeStatus(mode uint, private bool)                     {}
func (NoopHandler) SoftReset()                                                   {}
func (NoopHandler) ModifyOtherKeys(level uint, flags uint)                       {}
func (NoopHandler) SelectGraphicRendition(params []int32, is_group bool)         {}
func (NoopHandler) DECCARA(region Region, params []int32, is_group bool)         {}
func (NoopHandler) MultiCursor(first int32, params []int32)                      {}
func (NoopHandler) SetTitle(title []byte)                                        {}
func (NoopHandler) SetIcon(icon []byte)                                          {}
func (NoopHandler) SetColorTableColor(code uint, data []byte)                    {}
func (NoopHandler) ProcessCwdNotification(code uint, data []byte)                {}
func (NoopHandler) SetActiveHyperlink(id []byte, url []byte)                     {}
func (NoopHandler) DesktopNotify(code uint, data []byte)                         {}
func (NoopHandler) SetDynamicColor(code uint, data []byte)                       {}
func (NoopHandler) ColorControl(code uint, data []byte)                          {}
func (NoopHandler) ClipboardControl(code int, data []byte)                       {}
func (NoopHandler) ShellPromptMarking(data []byte)                               {}
func (NoopHandler) FileTransmission(data []byte)                                 {}
func (NoopHandler) PushDynamicColors()                                           {}
func (NoopHandler) PopDynamicColors()                                            {}
func (NoopHandler) OscContext(data []byte)                                       {}
func (NoopHandler) ProgramStatusReport(data []byte)                              {}
func (NoopHandler) ActivationTokenRequest(data []byte)                           {}
func (NoopHandler) OpenUrlRequest(data []byte)                                   {}
func (NoopHandler) HandleMultiCellCommand(cmd *MultiCellCommand, payload []byte) {}
func (NoopHandler) HandleDnDCommand(cmd *DnDCommand, payload []byte)             {}
func (NoopHandler) HandleGraphicsCommand(cmd *GraphicsCommand, payload []byte)   {}
func (NoopHandler) HandleGlyphCommand(cmd *GlyphCommand, payload []byte)         {}
func (NoopHandler) RequestCapabilities(kind byte, query []byte)                  {}
func (NoopHandler) StartPendingMode()                                            {}
func (NoopHandler) StopPendingMode()                                             {}
func (NoopHandler) HandleKittyDCS(kind KittyDCSKind, data []byte)                {}
func (NoopHandler) HandleSmoothScrollCommand(cmd *SmoothScrollCommand)           {}

var _ Handler = NoopHandler{}
