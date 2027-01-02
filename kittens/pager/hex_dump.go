// License: GPLv3 Copyright: 2027, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"fmt"
	"math/bits"
	"unicode/utf8"
)

var _ = fmt.Print

// Binary files are shown as a hex dump, made as the file is read, in the format
// of hexdump -C: the offset of the first byte of the row, the bytes, and
// the ASCII characters they are. It is text, so it is searched, copied and
// saved as any other.

// The number of bytes in a row
const hex_row_size = 16

// The most bytes of a file that are dumped, as the text of the dump, which
// is all kept in memory, is more than five times as large
const default_max_hex_dump_size = 128 << 20

// Dumps the data of a file as it is read
type hex_dumper struct {
	// The offset in the file of the next byte to dump, after those in row
	offset int64
	// The bytes of a row that is not complete yet
	row []byte
	// The most bytes to dump, and the number dumped
	limit, dumped int64
	// Whether there was more data than the limit, which is not dumped
	truncated bool
}

// A dumper of data that starts at the offset in its file
func new_hex_dumper(offset int64) *hex_dumper {
	return &hex_dumper{offset: offset, limit: default_max_hex_dump_size}
}

// Whether no more is to be dumped
func (self *hex_dumper) full() bool { return self.truncated }

// Dump data that starts again from the start of its file
func (self *hex_dumper) restart() {
	self.offset, self.row, self.dumped, self.truncated = 0, self.row[:0], 0, false
}

// The dump of the rows that data completes, and, if eof is set, of the
// last one. Data that comes after that, when following a file, is in a row
// of its own, with its bytes in the columns they would have had.
func (self *hex_dumper) decode(data []byte, eof bool) []byte {
	if self.full() {
		return nil
	}
	if self.truncated = int64(len(data)) > self.limit-self.dumped; self.truncated {
		data = data[:self.limit-self.dumped]
	}
	self.dumped += int64(len(data))
	// the length of a row, with the escape codes for the color of its offset
	ans := make([]byte, 0, (len(data)/hex_row_size+2)*100)
	for len(data) > 0 {
		// rows end at multiples of their size
		n := min(len(data), hex_row_size-int((self.offset+int64(len(self.row)))%hex_row_size))
		self.row = append(self.row, data[:n]...)
		data = data[n:]
		if (self.offset+int64(len(self.row)))%hex_row_size == 0 {
			ans = self.finish_row(ans)
		}
	}
	if len(self.row) > 0 && (eof || self.truncated) {
		ans = self.finish_row(ans)
	}
	if self.truncated {
		ans = fmt.Appendf(ans, "Only %d MiB are shown\n", self.limit>>20)
	}
	return ans
}

func (self *hex_dumper) finish_row(out []byte) []byte {
	const digits = "0123456789abcdef"
	out = append(out, "\x1b[2m"...)
	// more digits only for offsets that need them
	for shift := max(28, (bits.Len64(uint64(self.offset))-1)/4*4); shift >= 0; shift -= 4 {
		out = append(out, digits[(self.offset>>shift)&0xf])
	}
	out = append(out, "\x1b[22m "...)
	first := int(self.offset % hex_row_size)
	last := first + len(self.row)
	for i := range hex_row_size {
		if i%(hex_row_size/2) == 0 {
			out = append(out, ' ')
		}
		if i >= first && i < last {
			ch := self.row[i-first]
			out = append(out, digits[ch>>4], digits[ch&0xf], ' ')
		} else {
			out = append(out, "   "...)
		}
	}
	out = append(out, " |"...)
	for range first {
		out = append(out, ' ')
	}
	for _, ch := range self.row {
		if ch < ' ' || ch >= utf8.RuneSelf-1 {
			ch = '.'
		}
		out = append(out, ch)
	}
	out = append(out, "|\n"...)
	self.offset += int64(len(self.row))
	self.row = self.row[:0]
	return out
}
