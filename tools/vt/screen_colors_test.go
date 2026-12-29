// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"encoding/base64"
	"strings"
	"testing"
)

// A hard reset forgets the changed mark colors, as it does in C
func TestColorProfileResetForgetsMarkColors(t *testing.T) {
	s, err := NewScreen(5, 2, 2)
	if err != nil {
		t.Fatal(err)
	}
	s.ColorProfile.MarkColors.BG[1] = DynamicColor{Type: COLOR_IS_RGB, RGB: 0x123456}
	new_test_parser(s).Parse([]byte("\x1bc"))
	if s.ColorProfile.MarkColors != (MarkColors{}) {
		t.Fatalf("the mark colors survived a reset: %+v", s.ColorProfile.MarkColors)
	}
}

// Which changes set Dirty, for the host to upload the colors, as in C. The
// transparent background colors do not need it, they are not in the colors
// uploaded when Dirty is set.
func TestColorProfileDirty(t *testing.T) {
	cp := NewColorProfile()
	for name, change := range map[string]func(){
		"set a color":         func() { cp.set_dynamic_color(dc_cursor_color, 1) },
		"set to no color":     func() { cp.set_dynamic_color_to_none(dc_cursor_color) },
		"reset a color":       func() { cp.reset_dynamic_color(dc_cursor_color) },
		"set a palette color": func() { cp.SetColor(3, 1) },
		"reset a palette one": func() { cp.ResetColor(3) },
		"reset the palette":   func() { cp.ResetColorTable() },
		"reset all":           func() { cp.Reset() },
		"push":                func() { s := &Screen{ColorProfile: cp}; s.PushColors(0); cp = s.ColorProfile },
		"push and pop": func() {
			s := &Screen{ColorProfile: cp}
			s.PushColors(0)
			s.ColorProfile.Dirty = false
			s.PopColors(0)
			cp = s.ColorProfile
		},
		"set a palette to gen": func() { cp.SetColor(100, NULL_COLOR_VALUE) },
	} {
		cp.Dirty = false
		change()
		if !cp.Dirty {
			t.Errorf("%s did not set Dirty", name)
		}
	}
	cp.Dirty = false
	cp.SetTransparentBackgroundColor(0, nil, 0)
	if cp.Dirty {
		t.Errorf("removing a transparent background color set Dirty")
	}
}

// The colors that are not set by the program follow changes to the configured colors
func TestColorProfileConfiguredColorsChange(t *testing.T) {
	cp := NewColorProfile()
	cp.SetColor(5, 0x111111)
	cp.OrigColorTable[5], cp.OrigColorTable[6] = 0x222222, 0x333333
	cp.Configured.DefaultFG = DynamicColor{Type: COLOR_IS_RGB, RGB: 0x444444}
	cp.Resolve()
	if got := cp.PaletteColor(5); got != 0x111111 {
		t.Errorf("a color set by the program changed to %x", got)
	}
	if got := cp.PaletteColor(6); got != 0x333333 {
		t.Errorf("a configured color is %x", got)
	}
	if got := cp.DefaultFG(); got != 0x444444 {
		t.Errorf("the foreground is %x", got)
	}
	cp.set_dynamic_color(dc_default_fg, 0x555555)
	if got := cp.DefaultFG(); got != 0x555555 {
		t.Errorf("the foreground set by the program is %x", got)
	}
	// popping restores the colors of the program, but not the old configured colors
	cp.PushColors(0)
	cp.ResetColorTable()
	cp.reset_dynamic_color(dc_default_fg)
	cp.OrigColorTable[6] = 0x666666
	cp.Resolve()
	cp.PopColors(0)
	if cp.PaletteColor(5) != 0x111111 || cp.PaletteColor(6) != 0x666666 || cp.DefaultFG() != 0x555555 {
		t.Errorf("popped colors: %x %x %x", cp.PaletteColor(5), cp.PaletteColor(6), cp.DefaultFG())
	}
}

// A color that is not set when it can be null is no color, until the program sets it
func TestColorProfileSpecialColors(t *testing.T) {
	cp := NewColorProfile()
	cp.Configured.HighlightBG = DynamicColor{Type: COLOR_IS_SPECIAL}
	if _, ok := cp.HighlightBG(); ok {
		t.Errorf("the special color is a color")
	}
	cp.set_dynamic_color(dc_highlight_bg, 0xabcdef)
	if c, ok := cp.HighlightBG(); !ok || c != 0xabcdef {
		t.Errorf("highlight: %x %v", c, ok)
	}
	cp.set_dynamic_color_to_none(dc_highlight_bg)
	cp.Configured.HighlightBG = DynamicColor{Type: COLOR_IS_RGB, RGB: 1}
	if _, ok := cp.HighlightBG(); ok {
		t.Errorf("no color is configured")
	}
	// special colors that can not be null are black
	cp.Configured.DefaultFG = DynamicColor{Type: COLOR_IS_SPECIAL, RGB: 0x123456}
	if cp.DefaultFG() != 0 {
		t.Errorf("a special foreground is %x", cp.DefaultFG())
	}
	// and are reported as black, as in kitty
	var out strings.Builder
	s := &Screen{ColorProfile: cp, Output: &out}
	s.ColorControl(21, []byte("foreground=?"))
	if got := out.String(); got != "\x1b]21;foreground=rgb:00/00/00\x1b\\" {
		t.Errorf("the special foreground is reported as %q", got)
	}
}

// A color that is an index is the color of the palette, generated or not
func TestColorProfileIndexColors(t *testing.T) {
	cp := NewColorProfile()
	cp.Configured.CursorColor = DynamicColor{Type: COLOR_IS_INDEX, RGB: 1}
	cp.Configured.DefaultBG = DynamicColor{Type: COLOR_IS_INDEX, RGB: 16 + 5}
	cp.SetColor(1, 0x123456)
	if c, ok := cp.CursorColor(); !ok || c != 0x123456 {
		t.Errorf("cursor: %x %v", c, ok)
	}
	if c := cp.DefaultBG(); c != 0x0000ff {
		t.Errorf("background: %x", c)
	}
}

func TestColorProfileTransparentBackgroundColors(t *testing.T) {
	cp := NewColorProfile()
	cp.BackgroundOpacity = 0.5
	cp.ConfiguredTransparentColors[1] = TransparentDynamicColor{Color: 0x123456, Opacity: 0.25, IsSet: true}
	if _, _, ok := cp.TransparentBackgroundColor(0); ok {
		t.Errorf("an unset color is set")
	}
	if _, _, ok := cp.TransparentBackgroundColor(8); ok {
		t.Errorf("a color past the end is set")
	}
	if c, o, ok := cp.TransparentBackgroundColor(1); !ok || c != 0x123456 || o != 0.25 {
		t.Errorf("configured: %x %v %v", c, o, ok)
	}
	rgb := uint32(0xabcdef)
	cp.SetTransparentBackgroundColor(1, &rgb, -1)
	if c, o, ok := cp.TransparentBackgroundColor(1); !ok || c != rgb || o != 0.5 {
		t.Errorf("without an opacity: %x %v %v", c, o, ok)
	}
	for in, want := range map[float32]float32{2: 1, -3: -1, 0.75: 0.75} {
		cp.SetTransparentBackgroundColor(2, &rgb, in)
		if _, o, _ := cp.TransparentBackgroundColor(2); o != want && !(want < 0 && o == 0.5) {
			t.Errorf("opacity %v is %v", in, o)
		}
	}
	cp.SetTransparentBackgroundColor(1, nil, 0)
	if c, o, ok := cp.TransparentBackgroundColor(1); !ok || c != 0x123456 || o != 0.25 {
		t.Errorf("after removing the color of the program: %x %v %v", c, o, ok)
	}
	// the colors of the program are saved on the stack, but not the configured colors
	cp.SetTransparentBackgroundColor(3, &rgb, 1)
	cp.PushColors(0)
	cp.SetTransparentBackgroundColor(3, nil, 0)
	cp.PopColors(0)
	if _, _, ok := cp.TransparentBackgroundColor(3); !ok {
		t.Errorf("the color of the program was not restored")
	}
}

// OSC 21 marks the screen dirty when it changes colors, not for queries or
// values that are not colors
func TestColorControlDirtiesScreen(t *testing.T) {
	for payload, dirtied := range map[string]bool{
		"foreground=red": true, "cursor=": true, "foreground": true, "1=red": true, "20=": true, "1": true,
		"transparent_background_color1=red": true, "transparent_background_color1": true,
		"foreground=?": false, "1=?": false, "foreground=nonsense": false, "1=nonsense": false, "foreground=": false,
		"transparent_background_color1=?": false, "transparent_background_color1=nonsense": false, "nonsense=red": false,
	} {
		s := &Screen{ColorProfile: NewColorProfile()}
		s.ColorControl(21, []byte(payload))
		if s.IsDirty != dirtied {
			t.Errorf("%q: dirty: %v", payload, s.IsDirty)
		}
	}
}

// The kitty specific colors, as kitty draws them for the window, which
// programs cannot set, see kitty_queryable_colors in kitty/window.py
func TestColorControlKittyColors(t *testing.T) {
	var out strings.Builder
	cp := NewColorProfile()
	cp.Configured.DefaultFG = DynamicColor{Type: COLOR_IS_RGB, RGB: 0xaabbcc}
	cp.Configured.HighlightBG = DynamicColor{Type: COLOR_IS_SPECIAL}
	s := &Screen{ColorProfile: cp, Output: &out}
	q := func(payload, expected string) {
		t.Helper()
		out.Reset()
		s.IsDirty = false
		s.ColorControl(21, []byte(payload))
		if expected != "" {
			expected = "\x1b]21;" + expected + "\x1b\\"
		}
		if got := out.String(); got != expected {
			t.Errorf("%q: %q != %q", payload, got, expected)
		}
		if s.IsDirty {
			t.Errorf("%q: changed the colors", payload)
		}
	}
	// the host has none of them, as other terminals
	unknown := "unknown=" + base64.RawStdEncoding.EncodeToString([]byte("url_color"))
	q("url_color=?", unknown)
	s.KittyColors = map[string]KittyColor{
		"url_color": {RGB: 0x123456}, "scrollbar_handle_color": {Kind: KittyColorForeground},
		"scrollbar_track_color": {Kind: KittyColorSelectionBackground}, "active_tab_foreground": {RGB: 0xff},
	}
	q("url_color=?;scrollbar_handle_color=?;scrollbar_track_color=?;active_tab_foreground=?",
		"url_color=rgb:12/34/56;scrollbar_handle_color=rgb:aa/bb/cc;scrollbar_track_color=;active_tab_foreground=rgb:00/00/ff")
	// those of the window, also when the program changed them
	s.ColorControl(21, []byte("foreground=red;selection_background=#010203"))
	q("scrollbar_handle_color=?;scrollbar_track_color=?", "scrollbar_handle_color=rgb:ff/00/00;scrollbar_track_color=rgb:01/02/03")
	// setting or resetting them is ignored
	q("url_color=red", "")
	q("url_color", "")
	q("scrollbar_track_color=", "")
	q("url_color=?", "url_color=rgb:12/34/56")
	q("inactive_tab_background=?", "unknown="+base64.RawStdEncoding.EncodeToString([]byte("inactive_tab_background")))
}

// Numbers of any length are handled, the ones too large ignored, as in kitty
func TestColorEscapeCodesWithLongNumbers(t *testing.T) {
	huge, padded := strings.Repeat("1", 5000), strings.Repeat("0", 5000)+"5"
	var out strings.Builder
	s := &Screen{ColorProfile: NewColorProfile(), Output: &out}
	s.SetColorTableColor(4, []byte(huge+";red;"+padded+";?"))
	if got := out.String(); got != "\x1b]4;5;rgb:cbcb/1e1e/d1d1\x1b\\" {
		t.Errorf("OSC 4: %q", got)
	}
	out.Reset()
	tbc := "transparent_background_color" + padded[:len(padded)-1] + "1"
	s.ColorControl(21, []byte(huge+"=?;"+padded+"=?;"+tbc+"=?"))
	if got, want := out.String(), "\x1b]21;unknown="+base64.RawStdEncoding.EncodeToString([]byte(huge))+";"+padded+"=rgb:cb/1e/d1;"+tbc+"=\x1b\\"; got != want {
		t.Errorf("OSC 21: %q", got)
	}
}
