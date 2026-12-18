// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/kovidgoyal/kitty/tools/utils/style"
	"github.com/kovidgoyal/kitty/tools/wcswidth"
)

// The powerline separators between the segments of the status line, which
// kitty draws itself, so that no font is needed for them
const (
	status_arrow_right = ""
	status_thin_right  = ""
	status_arrow_left  = ""
)

// A color of the status line, as the parameters of SGR after 38 or 48, empty
// for the default color of the terminal
type status_color string

func to_status_color(c style.ColorOrIndex) status_color {
	if c.IsIndex {
		return palette_status_color(c.Index)
	}
	return status_color(fmt.Sprintf("2;%d;%d;%d", c.Color.Red, c.Color.Green, c.Color.Blue))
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
		text := r.text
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

// The runs of segments, in powerline style, each with an arrow pointing to
// the right into the next one, the last into the default background
func powerline_left(segments []status_run) (ans []status_run) {
	for i, s := range segments {
		s.text = " " + s.text + " "
		ans = append(ans, s)
		var next status_color
		if i+1 < len(segments) {
			next = segments[i+1].bg
		}
		if next == s.bg {
			ans = append(ans, status_run{text: status_thin_right, fg: s.fg, bg: s.bg})
		} else {
			ans = append(ans, status_run{text: status_arrow_right, fg: s.bg, bg: next})
		}
	}
	return
}

// The name of the document, for the status line of the width, truncated to
// half of it, so that a long name, such as the title of a window, leaves room
// for the position and the rest of the status
func status_name(name string, columns int) string {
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
	prominent := status_run{fg: to_status_color(c.status_fg), bg: to_status_color(c.status_bg), bold: true}
	dim := status_run{fg: to_status_color(c.status_dim_fg), bg: to_status_color(c.status_dim_bg)}
	var left []status_run
	if m := self.mode_name(); m != "" {
		left = append(left, status_run{text: m, fg: to_status_color(c.mode_fg), bg: to_status_color(c.mode_bg), bold: true})
	}
	prominent.text = status_name(self.name, int(self.columns))
	if self.streaming() {
		prominent.text = self.spinner.Tick() + " " + prominent.text
	}
	left = append(left, prominent)
	position := pos
	if fs := self.file_status(); fs != "" {
		position = strings.TrimSpace(position + "  " + fs)
	}
	if position != "" {
		dim.text = position
		left = append(left, dim)
	}
	runs := powerline_left(left)

	var middle []status_run
	add := func(text string, fg status_color, bold bool) {
		if text != "" {
			middle = append(middle, status_run{text: " " + text + " ", fg: fg, bold: bold})
		}
	}
	add(self.search_status(), "", false)
	if self.filter != nil {
		add("&"+self.filter.pattern, "", false)
	}
	add(self.message, "", false)
	if e := self.input_error.Load(); e != nil {
		add((*e).Error(), palette_status_color(1), true)
	} else if self.following {
		add("Waiting for data, ctrl+c to stop", "", false)
	}
	if self.count > 0 {
		add(strconv.Itoa(self.count), "", true)
	}
	runs = append(runs, middle...)

	// the hint, at the right, if there is room for it
	if self.hint != "" {
		dim.text = " " + self.hint + " "
		right := []status_run{{text: status_arrow_left, fg: dim.bg}, dim}
		if room := int(self.columns) - status_runs_width(runs) - status_runs_width(right); room >= 1 {
			runs = append(runs, status_run{text: strings.Repeat(" ", room)})
			runs = append(runs, right...)
		}
	}
	return render_status_runs(runs, int(self.columns))
}
