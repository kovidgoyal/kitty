// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package tui

import (
	"strings"

	"github.com/kovidgoyal/kitty/tools/tui/loop"
	"github.com/kovidgoyal/kitty/tools/wcswidth"
)

// The height in cells of a frame around an input drawn with DrawLargeInput()
const LargeInputFrameHeight = 4

// visible_input returns the part of the text around the cursor that fits in
// available_width, with ellipses where it is cut off, its width and the width
// of the part of it before the cursor
func visible_input(before_cursor, after_cursor string, available_width int) (text string, width, width_before_cursor int) {
	all_graphemes := wcswidth.SplitIntoGraphemes(before_cursor + after_cursor)
	n := len(all_graphemes)
	widths := make([]int, n)
	total_width := 0
	for i, g := range all_graphemes {
		widths[i] = wcswidth.Stringwidth(g)
		total_width += widths[i]
	}
	width_between := func(s, e int) (w int) {
		for _, x := range widths[s:e] {
			w += x
		}
		return
	}
	cursor_pos := min(n, len(wcswidth.SplitIntoGraphemes(before_cursor)))

	start, end := 0, n
	left_ellipsis, right_ellipsis := false, false
	if total_width > available_width && available_width > 0 {
		// Grow a window around the cursor, one grapheme at a time on
		// alternating sides, without exceeding the available display width.
		start, end = cursor_pos, cursor_pos
		budget := available_width
		for {
			grew := false
			if start > 0 && widths[start-1] <= budget {
				budget -= widths[start-1]
				start--
				grew = true
			}
			if end < n && widths[end] <= budget {
				budget -= widths[end]
				end++
				grew = true
			}
			if !grew {
				break
			}
		}
		left_ellipsis = start > 0
		right_ellipsis = end < n
		ellipsis_width := wcswidth.Stringwidth("…")
		reserved := 0
		if left_ellipsis {
			reserved += ellipsis_width
		}
		if right_ellipsis {
			reserved += ellipsis_width
		}
		// Make room for the ellipsis marks by shrinking the window on the
		// side farther from the cursor first, without ever removing the
		// grapheme the cursor is on.
		for start < end && width_between(start, end)+reserved > available_width {
			if end > cursor_pos && (end-cursor_pos >= cursor_pos-start || start >= cursor_pos) {
				end--
			} else if start < cursor_pos {
				start++
			} else {
				break
			}
		}
	}

	visible := make([]string, 0, end-start+2)
	if left_ellipsis {
		visible = append(visible, "…")
	}
	visible = append(visible, all_graphemes[start:end]...)
	if right_ellipsis {
		visible = append(visible, "…")
	}
	visible_width_before_cursor := width_between(start, min(cursor_pos, end))
	if left_ellipsis {
		visible_width_before_cursor += wcswidth.Stringwidth("…")
	}
	visible_width_total := width_between(start, end)
	if left_ellipsis {
		visible_width_total += wcswidth.Stringwidth("…")
	}
	if right_ellipsis {
		visible_width_total += wcswidth.Stringwidth("…")
	}
	return strings.Join(visible, ""), visible_width_total, visible_width_before_cursor
}

// DrawLargeInput draws the text of an input, such as a readline, at double
// size, at the current position of the cursor. Uses at most available_width
// cells and two lines. Only the part of the text around the cursor is drawn
// if it does not fit. The cursor is left at its position in the text.
func DrawLargeInput(lp *loop.Loop, before_cursor, after_cursor string, available_width int) {
	available_width /= 2
	if available_width > 0 {
		available_width-- // reserve a cell for the space appended after the text, which hosts the cursor at end of line
	}
	text, width, width_before_cursor := visible_input(before_cursor, after_cursor, available_width)
	lp.DrawSizedText(text+" ", loop.SizedText{Scale: 2})
	lp.MoveCursorHorizontally(-2 * (width - width_before_cursor + 1))
}

// DrawFrameLine draws line i of a frame of the specified size whose left edge
// is in the zero based column x, in the zero based row y
func DrawFrameLine(lp *loop.Loop, x, y, width, height, i int, style string) {
	pre, post, _ := strings.Cut(lp.SprintStyled(style, " "), " ")
	lp.QueueWriteString(pre)
	lp.MoveCursorTo(x+1, y+1)
	switch i {
	case 0:
		lp.QueueWriteString("╭" + strings.Repeat("─", max(0, width-2)) + "╮")
	case height - 1:
		lp.QueueWriteString("╰" + strings.Repeat("─", max(0, width-2)) + "╯")
	default:
		lp.QueueWriteString("│")
		lp.MoveCursorHorizontally(width - 2)
		lp.QueueWriteString("│")
	}
	lp.QueueWriteString(post)
}

// DrawFrame draws a frame whose top left corner is the zero based cell x, y
func DrawFrame(lp *loop.Loop, x, y, width, height int, style string) {
	for i := range height {
		DrawFrameLine(lp, x, y+i, width, height, i, style)
	}
}
