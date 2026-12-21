// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"bytes"
	"fmt"
	"regexp"
)

var _ = fmt.Print

// A reference to a man page, such as ls(1), systemd.unit(5) or
// printf(3p), the name and the section, see man_linker
var man_reference_pat = regexp.MustCompile(`([A-Za-z_][\w.:+@-]*)\(([1-9][a-z0-9]*|n|l)\)`)

func is_man_name_char(b byte) bool {
	return b == '_' || b == '.' || b == ':' || b == '+' || b == '@' || b == '-' ||
		('a' <= b && b <= 'z') || ('A' <= b && b <= 'Z') || ('0' <= b && b <= '9')
}

// Makes the references to other man pages in the text of a man page, such
// as ls(1), hyperlinks to them, with URLs such as man:ls(1), so that they can
// be clicked, or opened with the keyboard, see man.go. The text is linked a
// line at a time, the references are found in the text shown, so that the
// formatting of its name and section, which is often different, does not
// matter. References that are in hyperlinks are left as they are.
type man_linker struct {
	// The start of the line that was not ended by the last piece of input
	line []byte
	// Whether the input is in a hyperlink, at the start of the line
	in_link bool
	out     []byte
	// The text shown of the line, the offset in the line of each of its
	// bytes, and whether each is in a hyperlink
	text    []byte
	offsets []int
	linked  []bool
}

func new_man_linker() *man_linker { return &man_linker{} }

// Decode the next piece of the input, eof is set for the last one. The data
// returned is valid until the next call.
func (m *man_linker) decode(data []byte, eof bool) []byte {
	m.out = m.out[:0]
	for len(data) > 0 {
		idx := bytes.IndexByte(data, '\n')
		if idx < 0 {
			m.line = append(m.line, data...)
			break
		}
		if len(m.line) > 0 {
			m.line = append(m.line, data[:idx+1]...)
			m.link_line(m.line)
			m.line = m.line[:0]
		} else {
			m.link_line(data[:idx+1])
		}
		data = data[idx+1:]
	}
	if eof && len(m.line) > 0 {
		m.link_line(m.line)
		m.line = m.line[:0]
	}
	return m.out
}

// The end of the escape code at the start of line, and, for the OSC 8 code
// of a hyperlink, whether it starts one, rather than ending it
func escape_code_at(line []byte) (end int, is_hyperlink, starts_link bool) {
	if len(line) < 2 {
		return len(line), false, false
	}
	switch line[1] {
	case '[':
		for i := 2; i < len(line); i++ {
			if 0x40 <= line[i] && line[i] <= 0x7e {
				return i + 1, false, false
			}
		}
		return len(line), false, false
	case ']', 'P', '_', '^':
		end = len(line)
		payload := line[2:]
		for i := 2; i < len(line); i++ {
			if line[i] == 7 {
				end, payload = i+1, line[2:i]
				break
			}
			if line[i] == 0x1b && i+1 < len(line) && line[i+1] == '\\' {
				end, payload = i+2, line[2:i]
				break
			}
		}
		if line[1] == ']' && bytes.HasPrefix(payload, []byte("8;")) {
			// 8;params;url, an empty URL ends the hyperlink
			if idx := bytes.IndexByte(payload[2:], ';'); idx > -1 {
				return end, true, len(payload[2+idx+1:]) > 0
			}
		}
		return end, false, false
	}
	return 2, false, false
}

func (m *man_linker) link_line(line []byte) {
	m.text, m.offsets, m.linked = m.text[:0], m.offsets[:0], m.linked[:0]
	for i := 0; i < len(line); {
		if line[i] == 0x1b {
			end, is_hyperlink, starts_link := escape_code_at(line[i:])
			if is_hyperlink {
				m.in_link = starts_link
			}
			i += end
			continue
		}
		m.text = append(m.text, line[i])
		m.offsets = append(m.offsets, i)
		m.linked = append(m.linked, m.in_link)
		i++
	}
	written := 0
	for _, match := range man_reference_pat.FindAllSubmatchIndex(m.text, -1) {
		start, end := match[0], match[1]
		if (start > 0 && is_man_name_char(m.text[start-1])) || m.linked[start] || m.linked[end-1] {
			continue
		}
		raw_start, raw_end := m.offsets[start], m.offsets[end-1]+1
		m.out = append(m.out, line[written:raw_start]...)
		m.out = append(m.out, "\x1b]8;;man:"...)
		m.out = append(m.out, m.text[match[2]:match[3]]...)
		m.out = append(m.out, '(')
		m.out = append(m.out, m.text[match[4]:match[5]]...)
		m.out = append(m.out, ")\x1b\\"...)
		m.out = append(m.out, line[raw_start:raw_end]...)
		m.out = append(m.out, "\x1b]8;;\x1b\\"...)
		written = raw_end
	}
	m.out = append(m.out, line[written:]...)
}
