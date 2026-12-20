// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"encoding/base64"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/kovidgoyal/kitty/tools/utils/style"
)

// The handling of the escape codes that change colors and ask for their
// values, which is done by the host in C, in window.py. Only palette colors,
// the colors of the program and transparent background colors are changed, the
// configured colors are the concern of the host.

// The color of the specification in an escape code
func parse_color_spec(spec string) (uint32, bool) {
	c, err := style.ParseColor(spec)
	if err != nil {
		return 0, false
	}
	return c.AsRGB(), true
}

// The text of an OSC 4, 10, ... reply to a query, the color with 16 bits for each component
func color_report_payload(code string, rgb uint32) string {
	r, g, b := (rgb>>16)&0xff, (rgb>>8)&0xff, rgb&0xff
	return fmt.Sprintf("%s;rgb:%04x/%04x/%04x", code, r|r<<8, g|g<<8, b|b<<8)
}

func (self *Screen) write_osc(payload string) { self.write_escape_code("\x1b]" + payload + "\x1b\\") }

// The dynamic color with the OSC code, 100 more for the codes that reset it
func dynamic_color_for_code(code uint) (id dynamic_color_id, ok bool) {
	switch code {
	case 10, 110:
		return dc_default_fg, true
	case 11, 111:
		return dc_default_bg, true
	case 12, 112:
		return dc_cursor_color, true
	case 17, 117:
		return dc_highlight_bg, true
	case 19, 119:
		return dc_highlight_fg, true
	}
	return 0, false
}

// OSC 10-12, 17 and 19 and their reset codes 110-112, 117 and 119. Each value,
// separated by semicolons, is for the next code. A query value of ? is only
// answered for the codes that set colors, the reset codes ignore their values.
// OSC 22 sets the pointer shape, see set_pointer_shape().
func (self *Screen) SetDynamicColor(code uint, data []byte) {
	if code == 22 {
		self.set_pointer_shape(string(data))
		return
	}
	cp := &self.ColorProfile
	dirtied := false
	for val := range strings.SplitSeq(string(data), ";") {
		if id, ok := dynamic_color_for_code(code); ok {
			if val == "?" && code < 100 {
				rgb, _ := cp.resolve(id)
				self.write_osc(color_report_payload(strconv.FormatUint(uint64(code), 10), rgb))
			} else if code >= 100 || val == "" {
				// the reset codes and an empty value reset the color
				dirtied = true
				cp.reset_dynamic_color(id)
			} else if rgb, ok := parse_color_spec(val); ok {
				// a value that is not a color is ignored
				dirtied = true
				cp.set_dynamic_color(id, rgb)
			}
		}
		code++
	}
	if dirtied {
		self.IsDirty = true
	}
}

// A non-negative integer of ASCII decimal digits, false if it is not one or is
// larger than 999, which no index in escape codes is, as in kitty
func parse_small_int(s string) (int, bool) {
	if !is_ascii_digits(s) {
		return 0, false
	}
	if s = strings.TrimLeft(s, "0"); s == "" {
		return 0, true
	}
	if len(s) > 3 {
		return 0, false
	}
	n, err := strconv.Atoi(s)
	return n, err == nil
}

// A color palette index, ASCII decimal digits, false if it is not one or is
// larger than 255
func parse_palette_index(s string) (uint8, bool) {
	if !is_ascii_digits(s) {
		return 0, false
	}
	if s = strings.TrimLeft(s, "0"); s == "" {
		return 0, true
	}
	n, err := strconv.ParseUint(s, 10, 8)
	return uint8(n), err == nil
}

// OSC 4, setting and querying palette colors, and OSC 104, resetting them
func (self *Screen) SetColorTableColor(code uint, data []byte) {
	cp := &self.ColorProfile
	value := string(data)
	switch code {
	case 4:
		parts := strings.Split(value, ";")
		if len(parts)%2 != 0 {
			return
		}
		changed := false
		for i := 0; i < len(parts); i += 2 {
			c, ok := parse_palette_index(strings.Trim(parts[i], " "))
			if !ok {
				continue
			}
			if spec := parts[i+1]; spec == "?" {
				self.write_osc(color_report_payload("4;"+strconv.Itoa(int(c)), cp.PaletteColor(c)))
			} else if rgb, ok := parse_color_spec(spec); ok {
				changed = true
				cp.SetColor(c, rgb)
			}
		}
		if changed {
			self.IsDirty = true
		}
	case 104:
		if strings.TrimSpace(value) == "" {
			cp.ResetColorTable()
		} else {
			for x := range strings.SplitSeq(value, ";") {
				if y, ok := parse_palette_index(strings.Trim(x, " ")); ok {
					cp.ResetColor(y)
				}
			}
		}
		self.IsDirty = true
	}
}

var decimal_float = regexp.MustCompile(`^[+-]?(?:[0-9]+\.?[0-9]*|\.[0-9]+)(?:[eE][+-]?[0-9]+)?$`)

// A decimal floating point number in an escape code, that can have spaces around it
func parse_float(s string) (float64, bool) {
	if s = strings.Trim(s, " "); !decimal_float.MatchString(s) {
		return 0, false
	}
	f, err := strconv.ParseFloat(s, 64)
	if ne, ok := err.(*strconv.NumError); ok && ne.Err == strconv.ErrRange {
		// numbers too large are infinite and too small are zero
		return f, true
	}
	return f, err == nil
}

var osc21_dynamic_colors = map[string]dynamic_color_id{
	"foreground":           dc_default_fg,
	"background":           dc_default_bg,
	"selection_background": dc_highlight_bg,
	"selection_foreground": dc_highlight_fg,
	"cursor":               dc_cursor_color,
	"cursor_text":          dc_cursor_text_color,
	"visual_bell":          dc_visual_bell_color,
}

const transparent_background_color_prefix = "transparent_background_color"

// The keys of the kitty specific colors of OSC 21, which programs can only
// query, as they are colors of kitty as a whole, see docs/color-stack.rst and
// kitty_queryable_colors in kitty/window.py
var kitty_color_keys = map[string]bool{
	"url_color": true, "scrollbar_handle_color": true, "scrollbar_track_color": true,
	"active_tab_foreground": true, "active_tab_background": true, "inactive_tab_foreground": true, "inactive_tab_background": true,
}

type KittyColorKind uint8

const (
	KittyColorRGB KittyColorKind = iota
	// The current foreground of the window, as for the scrollbar_*_color options
	KittyColorForeground
	// The current selection background of the window, which is not defined
	// when selections are in reverse video
	KittyColorSelectionBackground
)

// A kitty specific color of OSC 21, reported as kitty draws it for the window
type KittyColor struct {
	Kind KittyColorKind
	RGB  uint32
}

func (self *Screen) kitty_color(key string) (rgb uint32, defined, ok bool) {
	c, ok := self.KittyColors[key]
	if !ok {
		return
	}
	switch c.Kind {
	case KittyColorForeground:
		rgb, defined = self.ColorProfile.resolve(dc_default_fg)
	case KittyColorSelectionBackground:
		rgb, defined = self.ColorProfile.resolve(dc_highlight_bg)
	default:
		rgb, defined = c.RGB, true
	}
	return rgb, defined, true
}

func is_ascii_digits(s string) bool {
	for _, c := range []byte(s) {
		if c < '0' || c > '9' {
			return false
		}
	}
	return s != ""
}

func serialize_color(rgb uint32, ok bool) string {
	if !ok {
		return ""
	}
	return fmt.Sprintf("rgb:%02x/%02x/%02x", (rgb>>16)&0xff, (rgb>>8)&0xff, rgb&0xff)
}

// OSC 21, a series of key=value fields, with keys that are the names of
// colors. If the value is ? the color is reported, if it is empty the color is
// reset or, for colors that can be null, set to null and if there is no =
// the color is reset to the configured one.
func (self *Screen) ColorControl(code uint, data []byte) {
	cp := &self.ColorProfile
	// Only printable ASCII is allowed as it is echoed back
	value := strings.Map(func(r rune) rune {
		if r < ' ' || r > '~' {
			return -1
		}
		return r
	}, string(data))
	var responses []string
	changed := false
	mark_unknown := func(key string) {
		// The field name is base64 encoded rather than echoed verbatim, otherwise
		// this escape code could be abused to make the terminal emit arbitrary text
		responses = append(responses, "unknown="+base64.RawStdEncoding.EncodeToString([]byte(key)))
	}
	for rec := range strings.SplitSeq(value, ";") {
		key, val, has_val := strings.Cut(rec, "=")
		if key == "" {
			// ignore empty fields, e.g. from a stray or trailing semicolon
			continue
		}
		if suffix, ok := strings.CutPrefix(key, transparent_background_color_prefix); ok {
			// Only respond to in-range indices, any other index is an unknown
			// field. There are 7 of these colors, the transparent background
			// colors of the profile have room for 8 as in C, but the renderer
			// uses only 7.
			if index, ok := parse_small_int(suffix); ok && 1 <= index && index <= 7 {
				r, has_reply, tbc_changed := self.transparent_background_color_control(index-1, key, val, has_val)
				if has_reply {
					responses = append(responses, r)
				}
				changed = changed || tbc_changed
			} else {
				mark_unknown(key)
			}
			continue
		}
		if kitty_color_keys[key] {
			// setting or resetting them is ignored
			if has_val && val == "?" {
				if rgb, defined, ok := self.kitty_color(key); ok {
					responses = append(responses, key+"="+serialize_color(rgb, defined))
				} else {
					mark_unknown(key)
				}
			}
			continue
		}
		id, is_dynamic := osc21_dynamic_colors[key]
		colnum, is_palette := parse_palette_index(key)
		if !is_dynamic && !is_palette {
			mark_unknown(key)
			continue
		}
		switch {
		case has_val && val == "?":
			if is_dynamic {
				responses = append(responses, key+"="+serialize_color(cp.resolve(id)))
			} else {
				responses = append(responses, key+"="+serialize_color(cp.PaletteColor(colnum), true))
			}
		case has_val && is_dynamic:
			if val != "" {
				val, _, _ = strings.Cut(val, "@")
				if rgb, ok := parse_color_spec(val); ok {
					cp.set_dynamic_color(id, rgb)
					changed = true
				}
			} else if id.is_nullable() {
				cp.set_dynamic_color_to_none(id)
				changed = true
			}
		case has_val:
			if val != "" {
				spec, _, _ := strings.Cut(val, "@")
				if rgb, ok := parse_color_spec(spec); ok {
					cp.SetColor(colnum, rgb)
					changed = true
				}
			} else if colnum > 15 {
				cp.SetColor(colnum, NULL_COLOR_VALUE)
				changed = true
			} else {
				cp.ResetColor(colnum)
				changed = true
			}
		case is_dynamic:
			cp.reset_dynamic_color(id)
			changed = true
		default:
			cp.ResetColor(colnum)
			changed = true
		}
	}
	if len(responses) > 0 {
		self.write_osc(fmt.Sprintf("%d;%s", code, strings.Join(responses, ";")))
	}
	if changed {
		self.IsDirty = true
	}
}

// The part of OSC 21 for transparent_background_colorN, the reply to a query if
// there is one and whether the color was changed
func (self *Screen) transparent_background_color_control(i int, key, val string, has_val bool) (reply string, has_reply, changed bool) {
	cp := &self.ColorProfile
	switch {
	case !has_val:
		cp.SetTransparentBackgroundColor(uint(i), nil, 0)
		return "", false, true
	case val == "?":
		rgb, opacity, is_set := cp.TransparentBackgroundColor(uint(i))
		if !is_set {
			return key + "=", true, false
		}
		return fmt.Sprintf("%s=%s@%.4f", key, serialize_color(rgb, true), max(0, min(float64(opacity), 1))), true, false
	default:
		col, opacity_spec, _ := strings.Cut(val, "@")
		// an opacity that is not a number means the opacity of the background
		opacity, ok := parse_float(opacity_spec)
		if !ok {
			opacity = -1
		}
		if rgb, ok := parse_color_spec(col); ok {
			cp.SetTransparentBackgroundColor(uint(i), &rgb, float32(opacity))
			return "", false, true
		}
	}
	return "", false, false
}
