// License: GPLv3 Copyright: 2027, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"unicode/utf8"

	_ "github.com/kovidgoyal/imaging" // the decoders of images
	"github.com/kovidgoyal/kitty/tools/archive"
	"github.com/kovidgoyal/kitty/tools/utils"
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
	// A listing of the files in an archive, see archive.go
	kind_archive
	// Whatever its data is when decompressed, see archive.go
	kind_compressed
)

// The names of the kinds in the show_as option, for formats other than archive and compressed
var file_kind_names = map[string]file_kind{"image": kind_picture, "hex": kind_hex, "text": kind_text}

// The image formats that can be shown, by their names in the show_as option
var image_format_names = map[string]string{
	"png": "png", "jpeg": "jpeg", "jpg": "jpeg", "gif": "gif", "webp": "webp", "jxl": "jxl", "tiff": "tiff", "tif": "tiff",
	"bmp": "bmp", "pbm": "pbm", "pgm": "pgm", "ppm": "ppm", "pam": "pam", "svg": svg_format}

// What to show files as, see the show_as option
type file_handling struct {
	// The kinds for image formats, and for those that are not in it
	formats map[string]file_kind
	images  file_kind
	// The kind for other binary files
	binary file_kind
	// The kinds for archives, and for other compressed files
	archive, compressed file_kind
	// Whether files other than those given can be used: the other files of a
	// RAR archive that is split into many, and the targets of links in folders
	other_files bool
	// The path to the program that renders SVG images, empty to show them as text, see svg.go
	rsvg_convert string
}

// What to show an image of the format as. Images in text formats are text,
// unless the handling is for their format, or they are SVG images that can be rendered.
func (self file_handling) kind_of_image(format string, is_text bool) file_kind {
	kind, by_name := self.formats[format]
	if !by_name {
		kind = utils.IfElse(is_text && format != svg_format, kind_text, self.images)
	}
	if kind == kind_picture && format == svg_format && self.rsvg_convert == "" {
		return kind_text
	}
	return kind
}

// Parse the value of the show_as option, what it does not have is as by default
func parse_show_as(text string) (ans file_handling, err error) {
	ans = file_handling{formats: map[string]file_kind{}, images: kind_picture, binary: kind_hex, archive: kind_archive, compressed: kind_compressed}
	for _, item := range strings.Fields(strings.ToLower(text)) {
		name, how, _ := strings.Cut(item, ":")
		kind, ok := file_kind_names[how]
		switch name {
		case "archive":
			if how == "list" {
				kind, ok = kind_archive, true
			}
		case "compressed":
			if how == "text" {
				kind = kind_compressed
			}
		}
		if !ok {
			return ans, fmt.Errorf("The show_as option has %#v, which is not a format followed by :image, :hex or :text, or archive:list", item)
		}
		switch format := image_format_names[name]; {
		case name == "*":
			ans.images = kind
		case name == "binary":
			if kind == kind_picture {
				return ans, fmt.Errorf("The show_as option cannot show binary files as images")
			}
			ans.binary = kind
		case name == "archive" || name == "compressed":
			if kind == kind_picture {
				return ans, fmt.Errorf("The show_as option cannot show %s files as images", name)
			}
			if name == "archive" {
				ans.archive = kind
			} else {
				ans.compressed = kind
			}
		case format != "":
			ans.formats[format] = kind
		default:
			return ans, fmt.Errorf("The show_as option has an unknown format: %#v, known formats are: *, archive, binary, compressed, %s",
				name, strings.Join(slices.Sorted(maps.Keys(image_format_names)), ", "))
		}
	}
	return ans, nil
}

// What to show a file of the type as, kind_unknown if it is neither an archive nor compressed
func (self file_handling) kind_of_archive(t archive.Type) file_kind {
	switch {
	case t.Container != archive.NoContainer:
		return self.archive
	case t.Compression != archive.Uncompressed:
		return self.compressed
	}
	return kind_unknown
}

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
	return control_codes_fraction(data) > binary_control_codes_fraction
}

// The fraction of the bytes of data that are control codes not used in text
func control_codes_fraction(data []byte) float64 {
	controls := 0
	for _, ch := range data {
		if (ch < ' ' && (ch < '\a' || ch > '\r') && ch != 0x1b) || ch == 0x7f {
			controls++
		}
	}
	return float64(controls) / float64(max(1, len(data)))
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

// The most that is read of a file to find the size of the image it is, as what
// comes before that can be as large as the file
const max_image_header_size = 16 << 20

// Reads no more than left bytes
type header_reader struct {
	*io.SectionReader
	left int
}

func (self *header_reader) ReadAt(buf []byte, pos int64) (n int, err error) {
	if len(buf) > self.left {
		return 0, io.ErrUnexpectedEOF
	}
	n, err = self.SectionReader.ReadAt(buf, pos)
	self.left -= n
	return
}

// It has this so that image.DecodeConfig() does not hide ReadAt()
func (self *header_reader) Peek(n int) ([]byte, error) {
	pos, err := self.Seek(0, io.SeekCurrent)
	if err != nil {
		return nil, err
	}
	buf := make([]byte, n)
	n, err = self.ReadAt(buf, pos)
	return buf[:n], err
}

// The format of the image in r, whose start is head, an error if it is not one
func image_format_in(r *io.SectionReader, head []byte) (format string, err error) {
	var in io.Reader = io.NewSectionReader(r, 0, max_image_header_size)
	if bytes.HasPrefix(head, []byte("II*\x00")) || bytes.HasPrefix(head, []byte("MM\x00*")) {
		// the header of a TIFF image can be anywhere in it
		in = &header_reader{io.NewSectionReader(r, 0, r.Size()), max_image_header_size}
	}
	_, format, err = image.DecodeConfig(in)
	return
}

// What to show what is not read yet of f as, and what to show it as instead
// if that is an image that cannot be shown, see also file_handling.kind_of_image().
// What is not a regular file is text, as its data cannot be looked at without reading it, for that see stream_kind.go. The position in f does not change.
func kind_of_file(f *os.File, handling file_handling) (kind, fallback file_kind) {
	r := unread_part(f)
	if r == nil {
		return kind_text, kind_text
	}
	head := make([]byte, sniff_size)
	n, err := r.ReadAt(head, 0)
	if err != nil && !errors.Is(err, io.EOF) {
		// reading it reports the error
		return kind_text, kind_text
	}
	head = head[:n]
	binary := is_binary(head)
	if format, err := image_format_in(r, head); err == nil {
		return handling.kind_of_image(format, !binary), utils.IfElse(binary, handling.binary, kind_text)
	}
	if (is_gzip(head) || !is_binary_file_data(head)) && is_svg(head) {
		return handling.kind_of_image(svg_format, true), kind_text
	}
	if kind := handling.kind_of_archive(archive.Detect(r, r.Size())); kind != kind_unknown {
		return kind, handling.binary
	}
	if is_binary_file_data(head) {
		return handling.binary, handling.binary
	}
	return kind_text, kind_text
}
