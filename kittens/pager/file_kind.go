// License: GPLv3 Copyright: 2027, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"io"
	"os"
	"unicode/utf8"

	_ "github.com/kovidgoyal/imaging" // the decoders of images
)

var _ = fmt.Print

// What a file is shown as, which is detected from its data, not its name
type file_kind int

const (
	// Not detected yet
	kind_unknown file_kind = iota
	kind_text
	// An image, see picture.go
	kind_picture
	// A hex dump, see hex_dump.go
	kind_hex
)

// How much of a file is looked at to tell if it is text
const sniff_size = 8192

// Whether the data, the start of a file, is not text
func is_binary(data []byte) bool {
	if bytes.IndexByte(data, 0) > -1 {
		return true
	}
	for len(data) > 0 {
		r, n := utf8.DecodeRune(data)
		if r == utf8.RuneError && n == 1 {
			// a char can be cut by the end of the data
			return utf8.FullRune(data)
		}
		data = data[n:]
	}
	return false
}

// The fraction of the bytes of data that are control codes not used in text
// above which it is binary, if it is not UTF-8
const binary_control_codes_fraction = 0.1

// Whether the data, the start of a file, is that of a binary file, rather
// than text, which can be in an encoding other than UTF-8, or have escape codes
func is_binary_file_data(data []byte) bool {
	if bytes.IndexByte(data, 0) > -1 {
		return true
	}
	if !is_binary(data) {
		return false
	}
	controls := 0
	for _, ch := range data {
		if (ch < ' ' && (ch < '\a' || ch > '\r') && ch != 0x1b) || ch == 0x7f {
			controls++
		}
	}
	return float64(controls) > binary_control_codes_fraction*float64(len(data))
}

// The part of the file that is not read yet, nil if it is not a regular file
func unread_part(f *os.File) *io.SectionReader {
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return nil
	}
	pos, err := f.Seek(0, io.SeekCurrent)
	if err != nil {
		return nil
	}
	return io.NewSectionReader(f, pos, max(0, st.Size()-pos))
}

// What to show what is not read yet of f as. Images in text formats are text,
// and so is what is not a regular file, as its data cannot be looked at
// without reading it. The position in f does not change.
func kind_of_file(f *os.File) file_kind {
	r := unread_part(f)
	if r == nil {
		return kind_text
	}
	head := make([]byte, sniff_size)
	n, err := r.ReadAt(head, 0)
	if err != nil && !errors.Is(err, io.EOF) {
		// reading it reports the error
		return kind_text
	}
	head = head[:n]
	if is_binary(head) {
		if _, _, err = image.DecodeConfig(r); err == nil {
			return kind_picture
		}
	}
	if is_binary_file_data(head) {
		return kind_hex
	}
	return kind_text
}
