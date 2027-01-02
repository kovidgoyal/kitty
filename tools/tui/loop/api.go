// License: GPLv3 Copyright: 2022, Kovid Goyal, <kovid at kovidgoyal.net>

package loop

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/kovidgoyal/go-parallel"
	"github.com/kovidgoyal/kitty"
	"github.com/kovidgoyal/kitty/3rdparty/go/base64"
	"github.com/kovidgoyal/kitty/tools/tty"
	"github.com/kovidgoyal/kitty/tools/utils"
	"github.com/kovidgoyal/kitty/tools/utils/machine_id"
	"github.com/kovidgoyal/kitty/tools/utils/style"
	"github.com/kovidgoyal/kitty/tools/wcswidth"
)

type ScreenSize struct {
	WidthCells, HeightCells, WidthPx, HeightPx, CellWidth, CellHeight uint
	updated                                                           bool
}

type IdType uint64
type TimerCallback func(timer_id IdType) error
type EscapeCodeType int

const (
	CSI EscapeCodeType = iota
	DCS
	OSC
	APC
	SOS
	PM
)

type DndCommand struct {
	Type         byte
	Has_more     bool
	Operation    int
	X, Y, Xp, Yp int
	// The T key, the type of the target of a symlink: 0 for unknown, 1 for a
	// file and 2 for a directory
	SymlinkTargetType int
	Payload           []byte
}

type Loop struct {
	controlling_term                       *tty.Term
	terminal_options                       TerminalStateOptions
	screen_size                            ScreenSize
	seen_inband_resize                     bool
	escape_code_parser                     wcswidth.EscapeCodeParser
	keep_going                             bool
	death_signal                           unix.Signal
	exit_code                              int
	timers, timers_temp                    []*timer
	timer_id_counter, write_msg_id_counter IdType
	written_msg_id                         IdType
	wakeup_channel                         chan byte
	panic_channel                          chan error
	pending_writes                         []write_msg
	tty_write_channel                      chan write_msg
	pending_mouse_events                   *utils.RingBuffer[MouseEvent]
	on_SIGTSTP                             func() error
	style_cache                            map[string]func(...any) string
	style_ctx                              style.Context
	atomic_update_active                   bool
	pointer_shapes                         []PointerShape
	dnd_chunking                           struct {
		active   bool
		metadata DndCommand
	}

	// Queried capabilities from terminal
	TerminalCapabilities TerminalCapabilities

	// Suspend the loop restoring terminal state, and run the provided function. When it returns terminal state is
	// put back to what it was before suspending unless the function returns an error or an error occurs saving/restoring state.
	SuspendAndRun func(func() error) error

	// Callbacks

	// Called when the terminal has been fully setup. Any string returned is sent to
	// the terminal on shutdown
	OnInitialize func() (string, error)

	// Called just before the loop shuts down. Any returned string is written to the terminal before
	// shutdown
	OnFinalize func() string

	// Called when a key event happens
	OnKeyEvent func(event *KeyEvent) error

	// Called when a mouse event happens
	OnMouseEvent func(event *MouseEvent) error

	// Called when text is received either from a key event or directly from the terminal
	// Called with an empty string when bracketed paste ends
	OnText func(text string, from_key_event bool, in_bracketed_paste bool) error

	// Called when the terminal is resized
	OnResize func(old_size ScreenSize, new_size ScreenSize) error

	// Called when writing is done
	OnWriteComplete func(msg_id IdType, has_pending_writes bool) error

	// Called when a response to an rc command is received
	OnRCResponse func(data []byte) error

	// Called when a response to a query command is received
	OnQueryResponse func(key, val string, valid bool) error

	// Called when a drag and drop protocol escape code is received
	OnDnDData func(cmd DndCommand) error

	// Called when any input from tty is received
	OnReceivedData func(data []byte) error

	// Called when an escape code is received that is not handled by any other handler
	OnEscapeCode func(EscapeCodeType, []byte) error

	// Called when resuming from a SIGTSTP or Ctrl-z
	OnResumeFromStop func() error

	// Called when main loop is woken up
	OnWakeup func() error

	// Called on SIGINT return true if you wish to handle it yourself
	OnSIGINT func() (bool, error)

	// Called on SIGTERM return true if you wish to handle it yourself
	OnSIGTERM func() (bool, error)

	// Called on SIGTSTP or Ctrl-z return true if you wish to handle it
	// yourself, in which case the program is not suspended
	OnSIGTSTP func() (bool, error)

	// Called when capabilities response is received
	OnCapabilitiesReceived func(TerminalCapabilities) error

	// Called when the terminal's color scheme changes
	OnColorSchemeChange func(ColorPreference) error

	// Called on focus in/out events
	OnFocusChange func(bool) error
}

func New(options ...func(self *Loop)) (*Loop, error) {
	l := new_loop()
	for _, f := range options {
		f(l)
	}
	return l, nil
}

// Create a loop that does not change terminal state such as keyboard mode,
// resize/focus notifications, mouse tracking, alternate screen etc. Useful
// for special purpose kittens such as icat/clipboard/@ etc.
func NewForSimpleInteraction() (*Loop, error) {
	lp, err := New(
		NoAlternateScreen, NoRestoreColors, NoMouseTracking, NoInBandResizeNotifications,
		NoFocusTracking, NoKeyboardStateChange, NoRoundtripToTerminalOnExit,
	)
	if err == nil {
		lp.terminal_options.color_scheme_change_notification = false
	}
	return lp, err
}

func (self *Loop) AddTimer(interval time.Duration, repeats bool, callback TimerCallback) (IdType, error) {
	return self.add_timer(interval, repeats, callback)
}

func (self *Loop) CallSoon(callback TimerCallback) (IdType, error) {
	return self.add_timer(0, false, callback)
}

func (self *Loop) RemoveTimer(id IdType) bool {
	return self.remove_timer(id)
}

func (self *Loop) NoAlternateScreen() *Loop {
	self.terminal_options.Alternate_screen = false
	return self
}

func NoAlternateScreen(self *Loop) {
	self.terminal_options.Alternate_screen = false
}

func (self *Loop) NoRoundtripToTerminalOnExit() *Loop {
	self.terminal_options.roundtrip_on_exit = false
	return self
}

func NoRoundtripToTerminalOnExit(self *Loop) {
	self.terminal_options.roundtrip_on_exit = false
}

func (self *Loop) OnlyDisambiguateKeys() *Loop {
	self.terminal_options.kitty_keyboard_mode = DISAMBIGUATE_KEYS
	return self
}

func OnlyDisambiguateKeys(self *Loop) {
	self.terminal_options.kitty_keyboard_mode = DISAMBIGUATE_KEYS
}

func (self *Loop) NoKeyboardStateChange() *Loop {
	self.terminal_options.kitty_keyboard_mode = NO_KEYBOARD_STATE_CHANGE
	return self
}

func NoKeyboardStateChange(self *Loop) {
	self.terminal_options.kitty_keyboard_mode = NO_KEYBOARD_STATE_CHANGE
}

func (self *Loop) FullKeyboardProtocol() *Loop {
	self.terminal_options.kitty_keyboard_mode = FULL_KEYBOARD_PROTOCOL
	return self
}

func FullKeyboardProtocol(self *Loop) {
	self.terminal_options.kitty_keyboard_mode = FULL_KEYBOARD_PROTOCOL
}

func (self *Loop) MouseTrackingMode(mt MouseTracking) *Loop {
	self.terminal_options.mouse_tracking = mt
	return self
}

func MouseTrackingMode(self *Loop, mt MouseTracking) {
	self.terminal_options.mouse_tracking = mt
}

// Change the mouse tracking of the running loop, which it also has when it
// resumes after being suspended. Like the other modes, it is restored to what
// it was before the loop ran when the loop finishes.
func (self *Loop) ChangeMouseTrackingMode(mt MouseTracking) {
	if self.terminal_options.mouse_tracking == mt {
		return
	}
	var sb strings.Builder
	reset_modes(&sb, MOUSE_BUTTON_TRACKING, MOUSE_MOTION_TRACKING, MOUSE_MOVE_TRACKING)
	self.terminal_options.mouse_tracking = mt
	self.terminal_options.write_mouse_tracking(&sb)
	self.QueueWriteString(sb.String())
}

// Have mouse events reported in full detail: the cell and pixel position, the
// buttons held, click counts, the time of the event and scroll events as
// MOUSE_WHEEL events with high resolution and pixel deltas, gesture phases and
// momentum, instead of as presses of the wheel buttons. Has an effect only if
// mouse tracking is enabled and the terminal supports it, otherwise, mouse
// events are reported as usual, with MouseEvent.Detailed false and scroll
// events as wheel button presses, so kittens must handle both.
func (self *Loop) DetailedMouseEvents() *Loop {
	self.terminal_options.detailed_mouse_events = true
	return self
}

func DetailedMouseEvents(self *Loop) {
	self.terminal_options.detailed_mouse_events = true
}

// Have key events reported with the serials of the events, in
// KeyEvent.Serial, in addition to the keyboard mode in
// use. Only events reported as escape codes have them, so this is useful only
// with keyboard modes that report all keys as escape codes, such as the
// default one. Has an effect only if the terminal supports it, otherwise
// KeyEvent.Serial is zero.
func (self *Loop) ReportKeySerials() *Loop {
	self.terminal_options.report_key_serials = true
	return self
}

func ReportKeySerials(self *Loop) {
	self.terminal_options.report_key_serials = true
}

func NoMouseTracking(self *Loop) {
	self.terminal_options.mouse_tracking = NO_MOUSE_TRACKING
}

func (self *Loop) NoMouseTracking() *Loop {
	self.terminal_options.mouse_tracking = NO_MOUSE_TRACKING
	return self
}

func (self *Loop) NoRestoreColors() *Loop {
	self.terminal_options.restore_colors = false
	return self
}

func NoRestoreColors(self *Loop) {
	self.terminal_options.restore_colors = false
}

func (self *Loop) NoFocusTracking() *Loop {
	self.terminal_options.focus_tracking = false
	return self
}

func NoFocusTracking(self *Loop) {
	self.terminal_options.focus_tracking = false
}

func (self *Loop) RequestCurrentColorScheme() {
	self.QueueWriteString("\x1b[?996n")
}

func (self *Loop) ColorSchemeChangeNotifications() *Loop {
	self.terminal_options.color_scheme_change_notification = true
	return self
}

func ColorSchemeChangeNotifications(self *Loop) {
	self.terminal_options.color_scheme_change_notification = true
}

func NoInBandResizeNotifications(self *Loop) {
	self.terminal_options.in_band_resize_notification = false
}

func (self *Loop) DeathSignalName() string {
	if self.death_signal != SIGNULL {
		return self.death_signal.String()
	}
	return ""
}

func (self *Loop) ScreenSize() (ScreenSize, error) {
	if self.screen_size.updated {
		return self.screen_size, nil
	}
	err := self.update_screen_size()
	return self.screen_size, err
}

func (self *Loop) KillIfSignalled() {
	if self.death_signal != SIGNULL {
		kill_self(self.death_signal)
	}
}

func (self *Loop) Println(args ...any) {
	self.QueueWriteString(fmt.Sprintln(args...))
	self.QueueWriteString("\r")
}

func (self *Loop) style_region(style string, start_x, start_y, end_x, end_y int) string {
	sgr := self.SprintStyled(style, "|")
	if len(sgr) > 2 {
		sgr = sgr[2:strings.IndexByte(sgr, 'm')]
		return fmt.Sprintf("\x1b[%d;%d;%d;%d;%s$r", start_y+1, start_x+1, end_y+1, end_x+1, sgr)
	}
	return ""
}

// Apply the specified style to the specified region of the screen (0-based
// indexing). The region is all cells from the start cell to the end cell. See
// StyleRectangle to apply style to a rectangular area.
func (self *Loop) StyleRegion(style string, start_x, start_y, end_x, end_y int) IdType {
	return self.QueueWriteString(self.style_region(style, start_x, start_y, end_x, end_y))
}

// Apply the specified style to the specified rectangle of the screen (0-based indexing).
func (self *Loop) StyleRectangle(style string, start_x, start_y, end_x, end_y int) IdType {
	return self.QueueWriteString("\x1b[2*x" + self.style_region(style, start_x, start_y, end_x, end_y) + "\x1b[*x")
}

func (self *Loop) SprintStyled(style string, args ...any) string {
	f := self.style_cache[style]
	if f == nil {
		f = self.style_ctx.SprintFunc(style)
		self.style_cache[style] = f
	}
	return f(args...)
}

func (self *Loop) PrintStyled(style string, args ...any) {
	self.QueueWriteString(self.SprintStyled(style, args...))
}

func (self *Loop) SaveCursorPosition() {
	self.QueueWriteString("\x1b7")
}

func (self *Loop) RestoreCursorPosition() {
	self.QueueWriteString("\x1b8")
}

func (self *Loop) Printf(format string, args ...any) {
	format = strings.ReplaceAll(format, "\n", "\r\n")
	self.QueueWriteString(fmt.Sprintf(format, args...))
}

func (self *Loop) DebugPrintln(args ...any) {
	if self.controlling_term != nil {
		const limit = 2048
		msg := fmt.Sprintln(args...)
		for i := 0; i < len(msg); i += limit {
			end := min(i+limit, len(msg))
			self.QueueWriteString("\x1bP@kitty-print|")
			self.QueueWriteString(base64.StdEncoding.EncodeToString([]byte(msg[i:end])))
			self.QueueWriteString("\x1b\\")
		}
	}
}

func (self *Loop) Run() (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = parallel.Format_stacktrace_on_panic(r, 1)
			is_terminal := tty.IsTerminal(os.Stderr.Fd())
			if is_terminal {
				os.Stderr.WriteString("\x1b]\x1b\\\x1bc\x1b[H\x1b[2J") // reset terminal
			}
			os.Stderr.WriteString(err.Error())
			os.Stderr.WriteString("\n")
			if is_terminal {
				if term, err := tty.OpenControllingTerm(tty.SetRaw); err != nil {
					defer term.RestoreAndClose()
					term.DebugPrintln(err.Error())
					fmt.Println("Press any key to exit.\r")
					buf := make([]byte, 16)
					_, _ = term.Read(buf)
				}
			}
		}
	}()
	return self.run()
}

func (self *Loop) WakeupMainThread() bool {
	select {
	case self.wakeup_channel <- 1:
		return true
	default:
		return false
	}
}

func (self *Loop) QueueWriteString(data string) IdType {
	self.write_msg_id_counter++
	msg := write_msg{str: data, bytes: nil, id: self.write_msg_id_counter}
	self.add_write_to_pending_queue(msg)
	return msg.id
}

// This is dangerous as it is upto the calling code
// to ensure the data in the underlying array does not change
func (self *Loop) UnsafeQueueWriteBytes(data []byte) IdType {
	self.write_msg_id_counter++
	msg := write_msg{bytes: data, id: self.write_msg_id_counter}
	self.add_write_to_pending_queue(msg)
	return msg.id
}

func (self *Loop) QueueWriteBytesCopy(data []byte) IdType {
	d := make([]byte, len(data))
	copy(d, data)
	return self.UnsafeQueueWriteBytes(d)
}

func (self *Loop) ExitCode() int {
	return self.exit_code
}

func (self *Loop) Beep() {
	self.QueueWriteString("\a")
}

func (self *Loop) StartAtomicUpdate() {
	if self.atomic_update_active {
		self.EndAtomicUpdate()
	}
	self.QueueWriteString(PENDING_UPDATE.EscapeCodeToSet())
	self.atomic_update_active = true
}

func (self *Loop) IsAtomicUpdateActive() bool { return self.atomic_update_active }

func (self *Loop) EndAtomicUpdate() {
	if self.atomic_update_active {
		self.QueueWriteString(PENDING_UPDATE.EscapeCodeToReset())
		self.atomic_update_active = false
	}
}

func (self *Loop) SetCursorShape(shape CursorShapes, blink bool) {
	self.QueueWriteString(CursorShape(shape, blink))
}

func (self *Loop) SetCursorVisible(visible bool) {
	if visible {
		self.QueueWriteString(DECTCEM.EscapeCodeToSet())
	} else {
		self.QueueWriteString(DECTCEM.EscapeCodeToReset())
	}
}

const MoveCursorToTemplate = "\x1b[%d;%dH"

func (self *Loop) MoveCursorTo(x, y int) { // 1, 1 is top left
	if x > 0 && y > 0 {
		self.QueueWriteString(fmt.Sprintf(MoveCursorToTemplate, y, x))
	}
}

func (self *Loop) MoveCursorHorizontally(amt int) {
	if amt != 0 {
		suffix := "C"
		if amt < 0 {
			suffix = "D"
			amt *= -1
		}
		self.QueueWriteString(fmt.Sprintf("\x1b[%d%s", amt, suffix))
	}
}

func (self *Loop) MoveCursorVertically(amt int) {
	if amt != 0 {
		suffix := "B"
		if amt < 0 {
			suffix = "A"
			amt *= -1
		}
		self.QueueWriteString(fmt.Sprintf("\x1b[%d%s", amt, suffix))
	}
}

func (self *Loop) ClearToEndOfScreen() {
	self.QueueWriteString("\x1b[J")
}

func (self *Loop) ClearToEndOfLine() {
	self.QueueWriteString("\x1b[K")
}

func (self *Loop) StartBracketedPaste() {
	self.QueueWriteString(BRACKETED_PASTE.EscapeCodeToSet())
}

func (self *Loop) EndBracketedPaste() {
	self.QueueWriteString(BRACKETED_PASTE.EscapeCodeToReset())
}

func (self *Loop) AllowLineWrapping(allow bool) {
	if allow {
		self.QueueWriteString(DECAWM.EscapeCodeToSet())
	} else {
		self.QueueWriteString(DECAWM.EscapeCodeToReset())
	}
}

func EscapeCodeToSetWindowTitle(title string) string {
	title = utils.SanitizeName(wcswidth.StripEscapeCodes(title))
	return "\033]2;" + title + "\033\\"
}

func (self *Loop) SetWindowTitle(title string) {
	self.QueueWriteString(EscapeCodeToSetWindowTitle(title))
}

func (self *Loop) ClearScreen() {
	self.QueueWriteString("\x1b[H\x1b[2J")
}

func (self *Loop) ClearScreenButNotGraphics() {
	self.QueueWriteString("\x1b[H\x1b[J")
}

func (self *Loop) SendOverlayReady() {
	self.QueueWriteString("\x1bP@kitty-overlay-ready|\x1b\\")
}

func (self *Loop) Quit(exit_code int) {
	self.exit_code = exit_code
	self.keep_going = false
}

type DefaultColor int

const (
	BACKGROUND   DefaultColor = 11
	FOREGROUND   DefaultColor = 10
	CURSOR       DefaultColor = 12
	SELECTION_BG DefaultColor = 17
	SELECTION_FG DefaultColor = 19
)

func (self *Loop) SetDefaultColor(which DefaultColor, val style.RGBA) {
	self.QueueWriteString(fmt.Sprintf("\033]%d;%s\033\\", int(which), val.AsRGBSharp()))
}

func (self *Loop) copy_text_to(text, dest string) {
	self.QueueWriteString("\x1b]52;" + dest + ";")
	self.QueueWriteString(base64.StdEncoding.EncodeToString(utils.UnsafeStringToBytes(text)))
	self.QueueWriteString("\x1b\\")
}

func (self *Loop) CopyTextToPrimarySelection(text string) {
	self.copy_text_to(text, "p")
}

func (self *Loop) CopyTextToClipboard(text string) {
	self.copy_text_to(text, "c")
}

func (self *Loop) QueryTerminal(fields ...string) IdType {
	if len(fields) == 0 {
		return 0
	}
	q := make([]string, len(fields))
	for i, x := range fields {
		q[i] = hex.EncodeToString(utils.UnsafeStringToBytes("kitty-query-" + x))
	}
	return self.QueueWriteString(fmt.Sprintf("\x1bP+q%s\a", strings.Join(q, ";")))
}

func (self *Loop) PushPointerShape(s PointerShape) {
	self.pointer_shapes = append(self.pointer_shapes, s)
	self.QueueWriteString("\x1b]22;" + s.String() + "\x1b\\")
}

func (self *Loop) PopPointerShape() {
	if len(self.pointer_shapes) > 0 {
		self.pointer_shapes = self.pointer_shapes[:len(self.pointer_shapes)-1]
		self.QueueWriteString("\x1b]22;<\x1b\\")
	}
}

// Remove all pointer shapes from the shape stack resetting to default pointer
// shape. This is called automatically on loop termination.
func (self *Loop) ClearPointerShapes() (ans []PointerShape) {
	ans = self.pointer_shapes
	for i := len(self.pointer_shapes) - 1; i >= 0; i-- {
		self.QueueWriteString("\x1b]22;<\x1b\\")
	}
	self.pointer_shapes = nil
	return ans
}

func (self *Loop) CurrentPointerShape() (ans PointerShape, has_shape bool) {
	if len(self.pointer_shapes) > 0 {
		has_shape = true
		ans = self.pointer_shapes[len(self.pointer_shapes)-1]
	}
	return
}

// Query the terminal for various capabilities, the OnCapabilitiesReceived
// callback will be called once the query response is received. This
// function should be called as early as possible ideally in OnInitialize.
func (self *Loop) QueryCapabilities() {
	self.QueueWriteString("\x1b[?u\x1b[?996n\x1b[c")
}

type Alignment int

const (
	ALIGN_START Alignment = iota
	ALIGN_CENTER
	ALIGN_END
)

type SizedText struct {
	Scale, Subscale_numerator, Subscale_denominator int
	Horizontal_alignment, Vertical_alignment        Alignment
	Width                                           int
	// Draw only part of the block of Scale * Width by Scale cells of the
	// text: Part_columns columns and Part_rows rows, starting at the column
	// Part_x and row Part_y of the block, counting from zero. Zero values of
	// Part_columns and Part_rows mean all columns and rows to the edges of the
	// block. Requires a non-zero Width. See the "Drawing part of a character"
	// section of the text sizing protocol docs, use QueryTerminal() with
	// the method described there to detect support.
	Part_x, Part_y, Part_columns, Part_rows int
}

// The escape code to draw text with the text sizing protocol
func SizedTextEscapeCode(text string, spec SizedText) string {
	b := strings.Builder{}
	b.Grow(len(text) + 40)
	b.WriteString("\x1b]66;")
	sep := ""
	add := func(key byte, val int) {
		fmt.Fprintf(&b, "%s%c=%d", sep, key, val)
		sep = ":"
	}
	if spec.Scale > 1 {
		add('s', min(spec.Scale, 7))
	}
	if spec.Width > 0 {
		add('w', min(spec.Width, 7))
	}
	if spec.Subscale_numerator > 0 {
		add('n', min(spec.Subscale_numerator, 15))
	}
	if spec.Subscale_denominator > spec.Subscale_numerator {
		add('d', min(spec.Subscale_denominator, 15))
	}
	if spec.Horizontal_alignment > ALIGN_START {
		add('h', int(spec.Horizontal_alignment))
	}
	if spec.Vertical_alignment > ALIGN_START {
		add('v', int(spec.Vertical_alignment))
	}
	if spec.Part_x > 0 {
		add('x', spec.Part_x)
	}
	if spec.Part_y > 0 {
		add('y', spec.Part_y)
	}
	if spec.Part_columns > 0 {
		add('c', spec.Part_columns)
	}
	if spec.Part_rows > 0 {
		add('r', spec.Part_rows)
	}
	b.WriteString(";")
	b.WriteString(text)
	b.WriteString("\a")
	return b.String()
}

func (self *Loop) RecoverFromPanicInGoRoutine() {
	if r := recover(); r != nil {
		err := parallel.Format_stacktrace_on_panic(r, 1)
		// print to kitty stdout as multiple go routines might panic but only
		// one panic is reported by the main loop panic_channel
		if f := tty.KittyStdout(); f != nil {
			fmt.Fprintln(f, err)
		}
		self.panic_channel <- err
	}
}

func (self *Loop) DrawSizedText(text string, spec SizedText) {
	self.QueueWriteString(SizedTextEscapeCode(text, spec))
}

func (self *Loop) QueueDnDData(cmd DndCommand) IdType {
	b := strings.Builder{}
	b.Grow(64)
	as_base64 := cmd.Type == 'r' || cmd.Type == 'p'
	fmt.Fprintf(&b, "\x1b]%d;t=%c", kitty.DndCode, cmd.Type)
	add := func(key byte, val int) {
		if val != 0 {
			fmt.Fprintf(&b, ":%c=%d", key, val)
		}
	}
	add('o', cmd.Operation)
	add('x', cmd.X)
	add('y', cmd.Y)
	add('X', cmd.Xp)
	add('Y', cmd.Yp)
	add('T', cmd.SymlinkTargetType)
	payload := utils.UnsafeBytesToString(cmd.Payload)
	payload_sz := len(payload)
	if payload_sz == 0 {
		b.WriteString("\x1b\\")
		return self.QueueWriteString(b.String())
	}
	if as_base64 {
		payload_sz = base64.RawStdEncoding.EncodedLen(payload_sz)
		dest := make([]byte, payload_sz)
		base64.RawStdEncoding.Encode(dest, utils.UnsafeStringToBytes(payload))
		payload = utils.UnsafeBytesToString(dest)
	} else {
		payload = string(cmd.Payload)
	}
	const chunk_size = 4096
	var ans IdType
	for i := 0; i < len(payload); i += chunk_size {
		end := i + chunk_size
		is_last := end >= len(payload)
		end = min(end, len(payload))
		if i == 0 {
			fmt.Fprintf(&b, ":m=%d;", utils.IfElse(is_last, 0, 1))
			self.QueueWriteString(b.String())
		} else {
			self.QueueWriteString(fmt.Sprintf("\x1b]%d;m=%d;", kitty.DndCode, utils.IfElse(is_last, 0, 1)))
		}
		self.QueueWriteString(payload[i:end])
		ans = self.QueueWriteString("\x1b\\")
	}
	return ans
}

func effective_machine_id(m string) string {
	if m == "" {
		if ans, err := machine_id.MachineId(); err == nil {
			m = ans
		}
	}
	if m != "" {
		mac := hmac.New(sha256.New, []byte("tty-dnd-protocol-machine-id"))
		mac.Write(utils.UnsafeStringToBytes(m))
		m = "1:" + hex.EncodeToString(mac.Sum(nil))
	}
	return m
}

func (self *Loop) StartAcceptingDrops(machine_id string, mime_types ...string) {
	self.QueueDnDData(DndCommand{Type: 'a', Payload: []byte(strings.Join(mime_types, " "))})
	if m := effective_machine_id(machine_id); m != "" {
		self.QueueDnDData(DndCommand{Type: 'a', X: 1, Payload: []byte(m)})
	}
}

func (self *Loop) StopAcceptingDrops() {
	self.QueueDnDData(DndCommand{Type: 'A'})
}

func (self *Loop) StartOfferingDrags(machine_id string) {
	payload := ""
	if m := effective_machine_id(machine_id); m != "" {
		payload = m
	}
	self.QueueDnDData(DndCommand{Type: 'o', X: 1, Payload: []byte(payload)})
}

func (self *Loop) StopOfferingDrags() {
	self.QueueDnDData(DndCommand{Type: 'o', X: 2})
}

// Smooth scrolling protocol, see docs/smooth-scrolling-protocol.rst

const SMOOTH_SCROLL_CODE = 2254

type SmoothScrollRegion struct {
	// The id of the region, must be non-zero
	Id uint32
	// The top left cell of the region, one based, zero means one
	X, Y uint32
	// The size of the region in cells, zero means up to the edge of the screen
	Width, Height uint32
	// Scroll horizontally instead of vertically
	Horizontal bool
	// The number of rows (columns) the terminal keeps on each side of the
	// region after they move out of it, zero means one
	Capacity uint32
	// Do not push rows moving out of a region at the top of the main screen into the scrollback
	PrivateOverflow bool
	// The scroll position of the region, in pixels, for scrolling to absolute
	// positions with SmoothScrollTo(). Should be a multiple of the cell height
	// (width).
	Position int32
}

func (self *Loop) write_smooth_scroll_command(payload string) {
	self.QueueWriteString(fmt.Sprintf("\x1b]%d;%s\x1b\\", SMOOTH_SCROLL_CODE, payload))
}

func (self *Loop) DefineSmoothScrollRegion(r SmoothScrollRegion) {
	payload := fmt.Sprintf("a=d:i=%d", r.Id)
	add := func(key byte, val uint32) {
		if val != 0 {
			payload += fmt.Sprintf(":%c=%d", key, val)
		}
	}
	add('x', r.X)
	add('y', r.Y)
	add('w', r.Width)
	add('h', r.Height)
	add('k', r.Capacity)
	if r.Horizontal {
		payload += ":o=h"
	}
	if r.PrivateOverflow {
		payload += ":p=1"
	}
	if r.Position != 0 {
		payload += fmt.Sprintf(":P=%d", r.Position)
	}
	self.write_smooth_scroll_command(payload)
}

// Scroll the region by delta_pixels, positive values scroll towards the end of
// the content. Should be sent together with the drawing of the cells that move
// into the region in a single atomic update.
func (self *Loop) SmoothScroll(id uint32, delta_pixels int) {
	self.write_smooth_scroll_command(fmt.Sprintf("a=s:i=%d:d=%d", id, delta_pixels))
}

// The largest magnitude of a position of a smooth scroll region
const MAX_SMOOTH_SCROLL_POSITION = math.MaxInt32

// Limit pos to the range of positions of smooth scroll regions
func ClampSmoothScrollPosition(pos int) int32 {
	return int32(max(-MAX_SMOOTH_SCROLL_POSITION, min(MAX_SMOOTH_SCROLL_POSITION, pos)))
}

// Scroll the region to the absolute position, in pixels. Correct even if the
// terminal reset the offset of the region since the last scroll. Should be
// sent together with the drawing of the cells that move into the region in a
// single atomic update.
func (self *Loop) SmoothScrollTo(id uint32, position int32) {
	self.write_smooth_scroll_command(fmt.Sprintf("a=s:i=%d:P=%d", id, position))
}

// Query the terminal for the state of the region with the specified id, the
// reply is an OSC escape code delivered to OnEscapeCode, see
// ParseSmoothScrollRegionReply()
func (self *Loop) QuerySmoothScrollRegion(id uint32) {
	self.write_smooth_scroll_command(fmt.Sprintf("a=q:i=%d", id))
}

// The state of a smooth scroll region, as reported by the terminal in reply to
// QuerySmoothScrollRegion()
type SmoothScrollRegionState struct {
	Id uint32
	// False if there is no region with the id
	Exists bool
	// The position and offset of the region in pixels
	Position, Offset int64
	// The number of rows (columns) the terminal keeps before and after the region
	KeptBefore, KeptAfter uint64
}

// Parse the reply to QuerySmoothScrollRegion(), ok is false if the OSC escape
// code is not such a reply
func ParseSmoothScrollRegionReply(raw []byte) (ans SmoothScrollRegionState, ok bool) {
	prefix := fmt.Appendf(nil, "%d;a=q:", SMOOTH_SCROLL_CODE)
	if !bytes.HasPrefix(raw, prefix) {
		return
	}
	has_id, num_state_keys := false, 0
	for _, kv := range bytes.Split(raw[len(prefix):], []byte{':'}) {
		k, v, found := bytes.Cut(kv, []byte{'='})
		if !found || len(k) != 1 {
			return ans, false
		}
		var err error
		switch k[0] {
		case 'i':
			var id uint64
			id, err = strconv.ParseUint(string(v), 10, 32)
			ans.Id, has_id = uint32(id), true
		case 'P':
			ans.Position, err = strconv.ParseInt(string(v), 10, 64)
			num_state_keys++
		case 'r':
			ans.Offset, err = strconv.ParseInt(string(v), 10, 64)
			num_state_keys++
		case 'b':
			ans.KeptBefore, err = strconv.ParseUint(string(v), 10, 64)
			num_state_keys++
		case 'f':
			ans.KeptAfter, err = strconv.ParseUint(string(v), 10, 64)
			num_state_keys++
		default:
			// Not a reply to a region query
			return ans, false
		}
		if err != nil {
			return ans, false
		}
	}
	if !has_id || (num_state_keys != 0 && num_state_keys != 4) {
		return ans, false
	}
	ans.Exists = num_state_keys == 4
	return ans, true
}

// Remove the region with the specified id, or all regions if the id is zero
func (self *Loop) RemoveSmoothScrollRegion(id uint32) {
	if id == 0 {
		self.write_smooth_scroll_command("a=r")
	} else {
		self.write_smooth_scroll_command(fmt.Sprintf("a=r:i=%d", id))
	}
}

// Query the terminal for support for smooth scrolling, including scrolling to
// absolute positions with SmoothScrollTo(). A terminal that supports the
// protocol replies with an OSC escape code, delivered to OnEscapeCode, see
// IsSmoothScrollQueryResponse()
func (self *Loop) QuerySmoothScrolling() {
	self.write_smooth_scroll_command("a=q:e=s:P=0")
}

// Whether the OSC escape code is a reply to QuerySmoothScrolling() from a
// terminal that supports smooth scrolling, including scrolling to absolute
// positions. Replies to other queries, such as QuerySmoothScrollRegion(), and
// from terminals that support only scrolling by amounts, return false.
func IsSmoothScrollQueryResponse(raw []byte) bool {
	return is_smooth_scroll_feature_reply(raw, "e=s", "P=0")
}

// Query the terminal for support for horizontally scrolling smooth scroll
// regions, see QuerySmoothScrolling() and
// IsHorizontalSmoothScrollQueryResponse()
func (self *Loop) QueryHorizontalSmoothScrolling() {
	self.write_smooth_scroll_command("a=q:e=d:o=h")
}

// Whether the OSC escape code is a reply to QueryHorizontalSmoothScrolling()
// from a terminal that supports horizontally scrolling regions
func IsHorizontalSmoothScrollQueryResponse(raw []byte) bool {
	return is_smooth_scroll_feature_reply(raw, "e=d", "o=h")
}

// Whether the OSC escape code is a reply to a feature query with all the keys
func is_smooth_scroll_feature_reply(raw []byte, keys ...string) bool {
	prefix := fmt.Appendf(nil, "%d;a=q:", SMOOTH_SCROLL_CODE)
	if !bytes.HasPrefix(raw, prefix) {
		return false
	}
	// Keys in the reply can be in any order
	found := 0
	for _, kv := range bytes.Split(raw[len(prefix):], []byte{':'}) {
		if slices.Contains(keys, string(kv)) {
			found++
		}
	}
	return found == len(keys)
}
