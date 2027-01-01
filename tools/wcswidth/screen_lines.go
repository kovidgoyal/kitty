// License: GPLv3 Copyright: 2027, Kovid Goyal, <kovid at kovidgoyal.net>

package wcswidth

// NumberOfScreenLines returns the number of lines used by a line of text when
// the terminal wraps it at width cells.
func NumberOfScreenLines(text string, width int) (ans int) {
	for ans = 1; ; ans++ {
		head := TruncateToVisualLength(text, width)
		if head == "" || len(head) >= len(text) {
			return
		}
		text = text[len(head):]
		if Stringwidth(text) == 0 { // only escape codes are left
			return
		}
	}
}
