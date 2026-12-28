// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import "bytes"

// Removal of the wrap markers and escape codes written by kitty's ANSI output
// routines, not suitable for removing escape codes in general. Must match
// kitty/strip-ansi.c, both are tested with kitty_tests/strip_ansi_tests.json

// The sequence starting at an ESC, with the part of it that is text
type ansi_sequence struct {
	size, keep, keep_size int
}

// OSC 66 ; metadata ; text BEL. The text is kept only when the metadata has no
// x or y, as the text is written once, by the cells with no x or y.
func sized_text_sequence(s []byte, p int, keep_text bool) (ans ansi_sequence, ok bool) {
	i := p + 5
	for i < len(s) && s[i] != ';' && !(keep_text && (s[i] == 'x' || s[i] == 'y')) {
		i++
	}
	if i >= len(s) || s[i] != ';' {
		return
	}
	i++
	text := i
	for i < len(s) && s[i] != '\a' && s[i] != 0x1b && s[i] != '\n' {
		i++
	}
	if i >= len(s) || s[i] != '\a' {
		return
	}
	ans = ansi_sequence{size: i + 1 - p, keep: text}
	if keep_text {
		ans.keep_size = i - text
	}
	return ans, true
}

func ansi_sequence_at(s []byte, p int) (ans ansi_sequence, ok bool) {
	if len(s)-p < 3 {
		return
	}
	a := s[p+2:]
	switch s[p+1] {
	case '[':
		i := 0
		for i < len(a) && (('0' <= a[i] && a[i] <= '9') || a[i] == ';' || a[i] == ':') {
			i++
		}
		switch {
		case i < len(a) && a[i] == 'm':
			ans.size = i + 3
		case len(a) >= 2 && a[0] == '8' && (a[1] == 'h' || a[1] == 'l'):
			ans.size = 4
		case len(a) >= 6 && string(a[:5]) == "?2501" && (a[5] == 'h' || a[5] == 'l'):
			ans.size = 8
		case len(a) >= 3 && (a[0] == '0' || a[0] == '2') && a[1] == ' ' && a[2] == 'k':
			ans.size = 5
		}
		return ans, ans.size != 0
	case ']':
		if len(a) >= 3 && string(a[:3]) == "66;" {
			if ans, ok = sized_text_sequence(s, p, true); ok {
				return
			}
			if ans, ok = sized_text_sequence(s, p, false); ok {
				return
			}
		}
		// any other OSC, terminated by ST on the same line. Look for newlines
		// only up to each ESC, as a wrapped line can be very long
		scanned := p + 2
		for q := scanned; ; q++ {
			i := bytes.IndexByte(s[q:], 0x1b)
			if i < 0 {
				return
			}
			q += i
			if bytes.IndexByte(s[scanned:q], '\n') >= 0 {
				return
			}
			scanned = q
			if q+1 < len(s) && s[q+1] == '\\' {
				return ansi_sequence{size: q + 2 - p}, true
			}
		}
	}
	return
}

// Remove the wrap markers from s, in place
func remove_wrap_markers(s []byte) []byte {
	dest := bytes.IndexByte(s, '\r')
	if dest < 0 {
		return s
	}
	for src := dest + 1; src < len(s); {
		end := len(s)
		if i := bytes.IndexByte(s[src:], '\r'); i >= 0 {
			end = src + i
		}
		dest += copy(s[dest:], s[src:end])
		src = end + 1
	}
	return s[:dest]
}

// Remove the escape codes from s, in place
func strip_kitty_ansi(s []byte) []byte {
	// Everything before dest is output and everything from start is unread input
	dest, start, pos := 0, 0, 0
	emit := func(from, size int) { dest += copy(s[dest:], s[from:from+size]) }
	for pos < len(s) {
		i := bytes.IndexByte(s[pos:], 0x1b)
		if i < 0 {
			break
		}
		p := pos + i
		// A space followed by moving back over it is removed
		if p > start && s[p-1] == ' ' && len(s)-p >= 3 && s[p+1] == '[' && s[p+2] == 'D' {
			emit(start, p-1-start)
			start, pos = p+3, p+3
		} else if q, ok := ansi_sequence_at(s, p); ok {
			emit(start, p-start)
			emit(q.keep, q.keep_size)
			start, pos = p+q.size, p+q.size
		} else {
			pos = p + 1
		}
	}
	emit(start, len(s)-start)
	return s[:dest]
}
