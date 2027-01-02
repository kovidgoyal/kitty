// License: GPLv3 Copyright: 2027, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/kovidgoyal/kitty/tools/archive"
	"github.com/kovidgoyal/kitty/tools/utils"
	"golang.org/x/sys/unix"
)

var _ = fmt.Print

// Detecting what to show a pipe, or other stream, as. Unlike in a file,
// see file_kind.go, the data looked at is taken from the stream, so it is kept,
// to be read again. It is detected from the data that comes first, without
// waiting for more, so that text is shown as soon as it comes. More is
// waited for only when it can be the start of the signature of an image.

// The data that was taken from a stream to look at, which is read before the rest of it
type read_ahead struct {
	data []byte
	// Whether it is all the data of the stream
	complete bool
	// Whether the stream is the data of a file, such as one in an archive,
	// which is shown as that file would be, and all of which comes without delay
	is_file bool
}

// How long to wait for more of what is text, but can be the start of the signature of an image
const signature_timeout = 100 * time.Millisecond

// The size above which images are not read from streams, which can be endless
const max_stream_picture_size = 512 << 20

// The signatures of the formats of images, by their names, ? is any byte. The
// netpbm formats, whose signature is often found in text, are not in it.
var image_signatures = []struct{ format, signature string }{
	{"png", "\x89PNG\r\n\x1a\n"},
	{"jpeg", "\xff\xd8\xff"},
	{"gif", "GIF87a"},
	{"gif", "GIF89a"},
	{"webp", "RIFF????WEBPVP8"},
	{"jxl", "\xff\x0a"},
	{"jxl", "\x00\x00\x00\x0cJXL \r\n\x87\n"},
	{"tiff", "II*\x00"},
	{"tiff", "MM\x00*"},
	{"bmp", "BM????\x00\x00\x00\x00"},
}

// The signature of the netpbm formats with the start of the header after it, and what can be the start of that
var netpbm_header = regexp.MustCompile(`^(P[1-6])\s+(?:#[^\n]*\n\s*)*[0-9]+\s+(?:#[^\n]*\n\s*)*[0-9]|^(P7)\n(?:#[^\n]*\n)*(?:WIDTH|HEIGHT|DEPTH|MAXVAL|TUPLTYPE)\s`)
var partial_netpbm_header = regexp.MustCompile(`^P(?:[1-7]\s*)?$`)
var netpbm_formats = map[string]string{"P1": "pbm", "P2": "pgm", "P3": "ppm", "P4": "pbm", "P5": "pgm", "P6": "ppm", "P7": "pam"}

// The format of the image the data is the start of, empty if it is not one,
// whether that is a text format, and whether more data is needed to know
func image_format_of(data []byte) (format string, is_text, is_partial bool) {
	if len(data) == 0 {
		return
	}
	for _, s := range image_signatures {
		n := min(len(data), len(s.signature))
		matches := true
		for i := 0; i < n && matches; i++ {
			matches = s.signature[i] == '?' || s.signature[i] == data[i]
		}
		if matches {
			if n == len(s.signature) {
				return s.format, false, false
			}
			is_partial = true
		}
	}
	if m := netpbm_header.FindSubmatch(data); m != nil {
		magic := string(m[1]) + string(m[2])
		return netpbm_formats[magic], strings.Contains("P1 P2 P3", magic), false
	}
	root, is_partial_svg := svg_root(svg_head(data))
	if root != nil {
		return svg_format, true, false
	}
	// waiting for more binary data has no timeout, see kind_of_stream()
	if is_gzip(data) {
		// enough of it is needed to decompress the start of its text
		is_partial_svg = is_partial_svg || len(svg_head(data)) == 0
	} else {
		is_partial_svg = is_partial_svg && !is_binary(data)
	}
	return "", false, is_partial || is_partial_svg || partial_netpbm_header.Match(data)
}

// The fraction of the bytes of the data of a stream that are NUL, above
// which it is binary, the number of them together that text does not have, and the
// fraction that are other control codes, above which it is binary
const (
	binary_nul_fraction            = 1. / 3
	binary_nul_run                 = 4
	binary_stream_control_fraction = 0.05
)

// Whether the data, the start of a stream, is not text. Unlike files, the
// output of programs is often text separated by NUL bytes, such as that of
// find -print0, so having some does not make it binary.
func is_binary_stream_data(data []byte) bool {
	nuls := bytes.Count(data, []byte{0})
	if nuls == 0 {
		if !is_binary(data) {
			return false
		}
	} else {
		if float64(nuls) > binary_nul_fraction*float64(len(data)) || bytes.Contains(data, make([]byte, binary_nul_run)) {
			return true
		}
		data = bytes.ReplaceAll(data, []byte{0}, nil)
	}
	return control_codes_fraction(data) > binary_stream_control_fraction
}

// Take what can be read of f now, waiting for some, returning whether there can be more
func (self *read_ahead) take(f *os.File, buf []byte) (more bool, err error) {
	data, eof, err := read_raw(f, buf, nil)
	self.data = append(self.data, data...)
	self.complete = eof
	return !eof && err == nil, err
}

// What to show the stream f as, and what to show it as instead if that is an
// image that cannot be shown, as for kind_of_file(). Waits for it to have data.
// Errors reading it are reported by what reads the rest.
func (self *read_ahead) kind_of_stream(f *os.File, handling file_handling) (kind, fallback file_kind) {
	buf := make([]byte, read_size)
	more := true
	for more && len(self.data) == 0 {
		more, _ = self.take(f, buf)
	}
	deadline := time.Now().Add(signature_timeout)
	for more && self.is_file && len(self.data) < sniff_size {
		more, _ = self.take(f, buf)
	}
	var format string
	var is_text, is_partial bool
	var unpacked_as file_kind
	look := func() {
		if format, is_text, is_partial = image_format_of(self.data); format == "" && !is_partial {
			var t archive.Type
			t, is_partial = archive.DetectStart(self.data, !more)
			unpacked_as = handling.kind_of_archive(t)
		}
	}
	look()
	for more && is_partial {
		if !is_binary(self.data) {
			wait := time.Until(deadline)
			if wait <= 0 {
				break
			}
			if ready, err := poll_for_data(f, wait); err != nil && !errors.Is(err, unix.EINTR) {
				break
			} else if !ready {
				continue
			}
		}
		more, _ = self.take(f, buf)
		look()
	}
	if format != "" {
		return handling.kind_of_image(format, is_text), utils.IfElse(is_text, kind_text, handling.binary)
	}
	if unpacked_as != kind_unknown {
		return unpacked_as, handling.binary
	}
	is_binary_data := utils.IfElse(self.is_file, is_binary_file_data, is_binary_stream_data)
	if is_binary_data(self.data[:min(len(self.data), sniff_size)]) {
		return handling.binary, handling.binary
	}
	return kind_text, kind_text
}

// Read all of the stream, which is a picture or an archive. What was read is kept if that fails.
func (self *read_ahead) read_all(f *os.File) error {
	buf := make([]byte, read_size)
	for more := !self.complete; more; {
		var err error
		if more, err = self.take(f, buf); err != nil {
			return err
		}
		if len(self.data) > max_stream_picture_size {
			return fmt.Errorf("it is larger than %d MiB", max_stream_picture_size>>20)
		}
	}
	return nil
}

// Read all of the stream, which is a picture. What was read is kept if it cannot be shown.
func (self *read_ahead) read_picture(f *os.File, handling file_handling) (*picture, error) {
	if err := self.read_all(f); err != nil {
		return nil, err
	}
	ans, err := load_picture(self.data, handling)
	if err == nil {
		self.data = nil
	}
	return ans, err
}

// Detect what to show f as, unless that is known already
func (self *input_options) detect_kind(f *os.File) {
	switch {
	case self.kind != kind_unknown:
	case self.live || self.wrap_markers:
		// the text of a screen
		self.kind, self.fallback_kind = kind_text, kind_text
	case unread_part(f) != nil:
		self.kind, self.fallback_kind = kind_of_file(f, self.handling)
		self.decompress_svgz(f)
	default:
		self.ahead = &read_ahead{is_file: self.is_file}
		self.kind, self.fallback_kind = self.ahead.kind_of_stream(f, self.handling)
		self.decompress_svgz(f)
	}
}

// What to show the input as, after it could not be shown as a picture
func (self *input_options) kind_without_picture() file_kind {
	// text can look like the header of an image, which is known once all of it was read
	if a := self.ahead; a != nil && a.complete && !is_binary(a.data[:min(len(a.data), sniff_size)]) {
		return kind_text
	}
	return self.fallback_kind
}
