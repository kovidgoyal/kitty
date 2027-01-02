// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/kovidgoyal/kitty/tools/utils"
	"github.com/kovidgoyal/kitty/tools/utils/style"
	"github.com/kovidgoyal/kitty/tools/wcswidth"
)

// The separators of the segments of the status line, which kitty draws
// itself, so that no font is needed for them, see status_style
type status_symbols struct {
	// pointing right, into the next segment, or into the same background, and
	// pointing left, into the segment at the right
	right, thin_right, left string
}

var powerline_symbols = map[Status_powerline_style_Choice_Type]status_symbols{
	Status_powerline_style_angled:  {"\ue0b0", "\ue0b1", "\ue0b2"},
	Status_powerline_style_round:   {"\ue0b4", "\ue0b5", "\ue0b6"},
	Status_powerline_style_slanted: {"\ue0bc", "╱", "\ue0ba"},
}

// The edges of a segment in the slant style, triangles in its color that
// make it narrower at the bottom, as the tabs of kitty at the bottom
const status_slant_left, status_slant_right = "\ue0be", "\ue0bc"

// The style of the segments of the status line, see the status options in main.py
type status_style struct {
	kind      Status_style_Choice_Type
	symbols   status_symbols
	fade      []float64
	separator string
}

// The separator of the option, as tab_separator in kitty: without the quotes
// around it, and with spaces only, that are not stripped, as non-breaking spaces
func parse_status_separator(val string) string {
	for _, q := range []string{"'", `"`} {
		if len(val) >= 2 && strings.HasPrefix(val, q) && strings.HasSuffix(val, q) {
			val = val[1 : len(val)-1]
			if val == "" {
				return ""
			}
			break
		}
	}
	if strings.TrimSpace(val) == "" {
		if val == "" {
			return " ┇"
		}
		return strings.Repeat("\u00a0", len(val))
	}
	return val
}

// The style of the options, see load_config(), which checks them
func status_style_for(conf *Config) (ans status_style, err error) {
	ans.kind, ans.symbols, ans.separator = conf.Status_style, powerline_symbols[conf.Status_powerline_style], parse_status_separator(conf.Status_separator)
	for _, x := range strings.Fields(conf.Status_fade) {
		f, err := strconv.ParseFloat(x, 64)
		if err != nil || f < 0 || f > 1 {
			return ans, fmt.Errorf("the status_fade %q has %q, which is not a number from 0 to 1", conf.Status_fade, x)
		}
		ans.fade = append(ans.fade, f)
	}
	return
}

// A color of the status line, as the parameters of SGR after 38 or 48, empty
// for the default color of the terminal
type status_color string

func to_status_color(c style.ColorOrIndex) status_color {
	if c.IsIndex {
		return palette_status_color(c.Index)
	}
	return rgb_status_color(c.Color)
}

func rgb_status_color(c style.RGBA) status_color {
	return status_color(fmt.Sprintf("2;%d;%d;%d", c.Red, c.Green, c.Blue))
}

// The color of the terminal's palette with the index, so that it suits its colors
func palette_status_color(idx uint8) status_color {
	return status_color("5;" + strconv.Itoa(int(idx)))
}

// Text of the status line, drawn in the colors
type status_run struct {
	text   string
	fg, bg status_color
	bold   bool
}

func (self status_run) sgr() string {
	var b strings.Builder
	b.WriteString("\x1b[")
	if self.bold {
		b.WriteString("1;")
	} else {
		b.WriteString("22;")
	}
	if self.fg == "" {
		b.WriteString("39;")
	} else {
		b.WriteString("38;" + string(self.fg) + ";")
	}
	if self.bg == "" {
		b.WriteString("49m")
	} else {
		b.WriteString("48;" + string(self.bg) + "m")
	}
	return b.String()
}

// The runs drawn, truncated to the width
func render_status_runs(runs []status_run, width int) string {
	var b strings.Builder
	for _, r := range runs {
		if width <= 0 {
			break
		}
		// it can have file names, and other text that is not trusted
		text := utils.SanitizeName(r.text)
		w := wcswidth.Stringwidth(text)
		if w > width {
			text = wcswidth.TruncateToVisualLength(text, width)
			w = wcswidth.Stringwidth(text)
		}
		b.WriteString(r.sgr())
		b.WriteString(text)
		width -= w
	}
	if width > 0 {
		b.WriteString("\x1b[m")
		b.WriteString(strings.Repeat(" ", width))
	}
	b.WriteString("\x1b[m")
	return b.String()
}

func status_runs_width(runs []status_run) (ans int) {
	for _, r := range runs {
		ans += wcswidth.Stringwidth(r.text)
	}
	return
}

// A segment of the status line, in the colors
type status_segment struct {
	text   string
	colors status_colors
	bold   bool
}

// The segment as a run with the text
func (self status_segment) run(text string) status_run {
	return status_run{text: text, fg: to_status_color(self.colors.fg), bg: to_status_color(self.colors.bg), bold: self.bold}
}

// The runs of the segment with an edge of the style at each side, for the
// styles whose segments are each on their own, background is that of the
// terminal, which they fade into
func (self status_style) segment(s status_segment, background style.RGBA) (ans []status_run) {
	switch self.kind {
	case Status_style_fade:
		edge := make([]status_run, len(self.fade))
		for i, alpha := range self.fade {
			edge[i] = status_run{text: " ", bg: rgb_status_color(s.colors.bg_rgb.Mix(background, alpha))}
		}
		ans = append(ans, edge...)
		ans = append(ans, s.run(s.text))
		for i := range edge {
			ans = append(ans, edge[len(edge)-1-i])
		}
	case Status_style_slant:
		edge := status_run{fg: to_status_color(s.colors.bg)}
		edge.text = status_slant_left
		ans = append(ans, edge, s.run(" "+s.text+" "))
		edge.text = status_slant_right
		ans = append(ans, edge)
	default:
		ans = append(ans, s.run(" "+s.text+" "))
	}
	return
}

// The runs of the segments at the left of the status line
func (self status_style) left(segments []status_segment, background style.RGBA) (ans []status_run) {
	switch self.kind {
	case Status_style_powerline:
		// a continuous line, each with a separator pointing right into the
		// next one, the last into the default background
		for i, s := range segments {
			ans = append(ans, s.run(" "+s.text+" "))
			if i+1 < len(segments) && segments[i+1].colors.bg == s.colors.bg {
				ans = append(ans, s.run(self.symbols.thin_right))
				ans[len(ans)-1].bold = false
			} else {
				arrow := status_run{text: self.symbols.right, fg: to_status_color(s.colors.bg)}
				if i+1 < len(segments) {
					arrow.bg = to_status_color(segments[i+1].colors.bg)
				}
				ans = append(ans, arrow)
			}
		}
	default:
		for i, s := range segments {
			if i > 0 && self.kind == Status_style_separator {
				ans = append(ans, status_run{text: self.separator})
			}
			ans = append(ans, self.segment(s, background)...)
		}
	}
	return
}

// The runs of the segment at the right of the status line
func (self status_style) right(s status_segment, background style.RGBA) []status_run {
	if self.kind == Status_style_powerline {
		return []status_run{{text: self.symbols.left, fg: to_status_color(s.colors.bg)}, s.run(" " + s.text + " ")}
	}
	return self.segment(s, background)
}

// The name of the document, for the status line of the width, truncated to
// half of it, so that a long name, such as the title of a window, leaves room
// for the position and the rest of the status
func status_name(name string, columns int) string {
	name = utils.SanitizeName(name)
	limit := max(columns/2, 2)
	if wcswidth.Stringwidth(name) <= limit {
		return name
	}
	return wcswidth.TruncateToVisualLength(name, limit-1) + "…"
}

// The name of the mode of cursor mode, empty if it is not on
func (self *app) mode_name() string {
	if self.visual == nil {
		return ""
	}
	switch self.visual.selecting {
	case no_selection:
		return "CURSOR"
	case select_block:
		return "VISUAL BLOCK"
	}
	return "VISUAL"
}

// The status line, with the escape codes of its colors, filling the width of
// the window. At the left, in powerline style, are the mode, if any, the name
// of the document, prominent, and the position in it, dimmer, then the rest of
// the status and, at the right, the key of the help.
func (self *app) status_line(pos string) string {
	switch {
	case self.prompt != nil:
		return render_status_runs([]status_run{{text: self.prompt_text()}}, int(self.columns))
	case self.key_reader != nil:
		return render_status_runs([]status_run{{text: self.key_reader.prompt}}, int(self.columns))
	}
	c := self.colors
	var left []status_segment
	if m := self.mode_name(); m != "" {
		left = append(left, status_segment{text: m, colors: c.status_mode, bold: true})
	}
	name := status_segment{text: status_name(self.name, int(self.columns)), colors: c.status_name, bold: true}
	if self.streaming() {
		name.text = self.spinner.Tick() + " " + name.text
	}
	left = append(left, name)
	position := pos
	if fs := self.file_status(); fs != "" {
		position = strings.TrimSpace(position + "  " + fs)
	}
	if position != "" {
		left = append(left, status_segment{text: position, colors: c.status_dim})
	}
	runs := self.status_style.left(left, c.status_background)

	var middle []status_run
	add := func(text string, fg status_color, bold bool) {
		text = utils.SanitizeName(text)
		if text != "" {
			middle = append(middle, status_run{text: " " + text + " ", fg: fg, bold: bold})
		}
	}
	add(self.search_status(), "", false)
	if self.filter != nil {
		add("&"+self.filter.pattern, "", false)
	}
	add(self.auto_scroller.Status(), "", false)
	add(self.message, "", false)
	if e := self.input_error.Load(); e != nil {
		add((*e).Error(), palette_status_color(1), true)
	} else if self.reading_picture.Load() {
		add("Reading the image", "", false)
	} else if self.following {
		add("Waiting for data, ctrl+c to stop", "", false)
	}
	if self.count > 0 {
		add(strconv.Itoa(self.count), "", true)
	}
	runs = append(runs, middle...)

	// the hint, at the right, if there is room for it
	if self.hint != "" {
		right := self.status_style.right(status_segment{text: self.hint, colors: c.status_dim}, c.status_background)
		if room := int(self.columns) - status_runs_width(runs) - status_runs_width(right); room >= 1 {
			runs = append(runs, status_run{text: strings.Repeat(" ", room)})
			runs = append(runs, right...)
		}
	}
	return render_status_runs(runs, int(self.columns))
}
