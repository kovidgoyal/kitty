// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"fmt"
	"strconv"
	"testing"
)

var _ = fmt.Print

// Helpers for the runner of the screen tests, which reads the test data as untyped values

func as_uint(t testing.TB, x any) uint {
	t.Helper()
	f, ok := x.(float64)
	if !ok || f < 0 || f != float64(uint(f)) {
		t.Fatalf("Expected a non-negative integer, got: %v", x)
	}
	return uint(f)
}

func as_string(t testing.TB, x any) string {
	t.Helper()
	s, ok := x.(string)
	if !ok {
		t.Fatalf("Expected a string, got: %v", x)
	}
	return s
}

// The colors of the test data: None for the default, an index or #rrggbb
func color_from_test_value(t testing.TB, x any) CellColor {
	t.Helper()
	switch x := x.(type) {
	case nil:
		return 0
	case string:
		if len(x) == 0 || x[0] != '#' {
			t.Fatalf("Invalid color: %s", x)
		}
		v, err := strconv.ParseUint(x[1:], 16, 24)
		if err != nil {
			t.Fatalf("Invalid color: %s", x)
		}
		return RGBColor(uint8(v>>16), uint8(v>>8), uint8(v))
	case float64:
		return IndexColor(uint8(x))
	}
	t.Fatalf("Invalid color: %v", x)
	return 0
}

func color_as_test_value(c CellColor) any {
	switch c.Kind() {
	case COLOR_INDEX:
		return float64(c.Value())
	case COLOR_RGB:
		return fmt.Sprintf("#%06x", c.Value())
	}
	return nil
}

// The attributes of a cell as in the test data, which are also those of a Cursor
func style_attr_as_test_value(t testing.TB, s *CellStyle, attr string) any {
	t.Helper()
	switch attr {
	case "bold":
		return s.Attrs.Bold() != 0
	case "italic":
		return s.Attrs.Italic() != 0
	case "reverse":
		return s.Attrs.Reverse() != 0
	case "strikethrough":
		return s.Attrs.Strike() != 0
	case "dim":
		return s.Attrs.Dim() != 0
	case "text_blink", "blink":
		return s.Attrs.Blink() != 0
	case "decoration":
		return float64(s.Attrs.Decoration())
	case "fg":
		return color_as_test_value(s.Fg)
	case "bg":
		return color_as_test_value(s.Bg)
	case "decoration_fg":
		return color_as_test_value(s.Decoration_fg)
	}
	t.Fatalf("Unknown cell attribute: %s", attr)
	return nil
}

// A cursor given by its attributes, see cursor_from_test_value() in kitty_tests/base.py
func cursor_from_test_value(t testing.TB, x any) *Cursor {
	t.Helper()
	attrs := as_map(t, "cursor", x)
	ans := &Cursor{}
	flag := func(val any) uint8 {
		b, ok := val.(bool)
		if !ok {
			t.Fatalf("Expected a boolean, got: %v", val)
		}
		return b2u8(b)
	}
	for attr, val := range attrs {
		a := &ans.Style.Attrs
		switch attr {
		case "bold":
			a.Set_bold(flag(val))
		case "italic":
			a.Set_italic(flag(val))
		case "reverse":
			a.Set_reverse(flag(val))
		case "strikethrough":
			a.Set_strike(flag(val))
		case "dim":
			a.Set_dim(flag(val))
		case "text_blink":
			a.Set_blink(flag(val))
		case "decoration":
			a.Set_decoration(uint8(as_uint(t, val)))
		case "fg":
			ans.Style.Fg = color_from_test_value(t, val)
		case "bg":
			ans.Style.Bg = color_from_test_value(t, val)
		case "decoration_fg":
			ans.Style.Decoration_fg = color_from_test_value(t, val)
		case "x":
			ans.X = as_uint(t, val)
		case "y":
			ans.Y = as_uint(t, val)
		default:
			t.Fatalf("Unknown cursor attribute: %s", attr)
		}
	}
	return ans
}

// The cells of a cells check: [x, y] or [x1, y1, x2, y2] and then the attributes
func cells_in(t testing.TB, pos []any) (x1, y1, x2, y2 uint) {
	t.Helper()
	if len(pos) != 2 && len(pos) != 4 {
		t.Fatalf("Invalid cell position: %v", pos)
	}
	p := make([]uint, 0, 4)
	for _, x := range pos {
		p = append(p, as_uint(t, x))
	}
	if len(p) == 2 {
		p = append(p, p...)
	}
	return p[0], p[1], p[2], p[3]
}

func or_empty(x any) any {
	if x == nil {
		return map[string]any{}
	}
	return x
}

func or_empty_list(x any) any {
	if x == nil {
		return []any{}
	}
	return x
}

func parse_uint(t testing.TB, s string) uint {
	t.Helper()
	ans, err := strconv.ParseUint(s, 10, 32)
	if err != nil {
		t.Fatalf("Invalid number: %s", s)
	}
	return uint(ans)
}
