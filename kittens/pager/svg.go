// License: GPLv3 Copyright: 2027, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/kovidgoyal/kitty/tools/utils"
)

var _ = fmt.Print

// SVG images are shown as pictures, see picture.go, by rendering them with
// rsvg-convert, if it is installed. Otherwise they are shown as the text they
// are. The image is given to it on its STDIN, so that it does not know of a
// folder to load other files the image refers to from, and never does.
//
// SVGZ images, which are SVG images compressed with gzip, are shown in the same
// way, the text they are shown as when not rendered is the decompressed one.

// The name of the format in the show_as option
const svg_format = "svg"

// How long rendering can take
const svg_render_timeout = 30 * time.Second

const (
	// The size of the square that images that have no size of their own are
	// rendered to fit in. They are often icons, with tiny coordinates.
	default_svg_size = 1024
	// The same, for images that are larger than it, as rendering at huge sizes uses a lot of memory
	max_svg_size = 8192
)

// The most text an SVGZ image can have, as a small file can have a huge amount of it
const max_svgz_text_size = 64 << 20

// Whether the data, the start of a file, is compressed with gzip
func is_gzip(data []byte) bool { return bytes.HasPrefix(data, []byte("\x1f\x8b\x08")) }

// The start of the text of data, the start of a file, decompressed if it is
// compressed. What there is of it if the data is cut.
func svg_head(data []byte) []byte {
	if !is_gzip(data) {
		return data[:min(len(data), sniff_size)]
	}
	r, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		// the header is cut or invalid, so there is no text
		return nil
	}
	head := make([]byte, sniff_size)
	// it fails when the data is cut, after giving the text before that
	n, _ := io.ReadFull(r, head)
	return head[:n]
}

// The text of the SVG image in data, decompressed if it is compressed
func svg_text(data []byte) ([]byte, error) {
	if !is_gzip(data) {
		return data, nil
	}
	r, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("could not decompress it: %w", err)
	}
	ans, err := io.ReadAll(io.LimitReader(r, max_svgz_text_size+1))
	if err != nil {
		return nil, fmt.Errorf("could not decompress it: %w", err)
	}
	if len(ans) > max_svgz_text_size {
		return nil, fmt.Errorf("it is larger than %d MiB when decompressed", max_svgz_text_size>>20)
	}
	return ans, nil
}

// If the input, f, is an SVGZ image that is to be shown as text, have its
// decompressed text read instead of its data. If it cannot be decompressed,
// the input is shown as other binary files are.
func (self *input_options) decompress_svgz(f *os.File) {
	if self.kind != kind_text {
		return
	}
	var head []byte
	if self.ahead != nil {
		head = self.ahead.data
	} else if r := unread_part(f); r != nil {
		head = make([]byte, sniff_size)
		// an error is reported when it is read below, or by read_input()
		n, _ := r.ReadAt(head, 0)
		head = head[:n]
	}
	if !is_gzip(head) || !is_svg(head) {
		return
	}
	if self.ahead == nil {
		self.ahead = &read_ahead{}
	}
	err := self.ahead.read_all(f)
	if err == nil {
		var text []byte
		if text, err = svg_text(self.ahead.data); err == nil {
			self.ahead.data = text
		}
	}
	if err != nil {
		self.kind, self.fallback_kind = self.handling.binary, self.handling.binary
	}
}

// The path to rsvg-convert, empty if it is not installed
func find_rsvg_convert() string {
	const name = "rsvg-convert"
	if ans := utils.Which(name); ans != "" {
		return ans
	}
	return utils.Which(name, utils.DefaultExeSearchPaths()...)
}

var svg_root_start = regexp.MustCompile(`^<(?:[\w.-]+:)?svg[\s/>]`)
var partial_root_start = regexp.MustCompile(`^<[\w.:-]*$`)
var svg_root_tag = regexp.MustCompile(`^<(?:[^>"']|"[^"]*"|'[^']*')*>`)
var svg_doctype = regexp.MustCompile(`^<!DOCTYPE\s+(?:[\w.-]+:)?svg(?:[^\[>"']|"[^"]*"|'[^']*')*(?:\[(?s:.*?)\]\s*)?>`)
var partial_svg_doctype = regexp.MustCompile(`^<!DOCTYPE(?:\s*$|\s+(?:[\w.-]+:)?svg(?:\s|$))`)

// The data from the root element of the SVG image that it is the start of,
// nil if it is not one, and whether more data is needed to know
func svg_root(data []byte) (root []byte, is_partial bool) {
	// of an image with no more than this before its root element
	full := len(data) >= sniff_size
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	// text that starts with blanks is not waited for
	for started := false; ; started = true {
		data = bytes.TrimLeft(data, " \t\r\n")
		end := -1
		switch {
		case len(data) == 0:
			return nil, started && !full
		case data[0] != '<':
			return nil, false
		case bytes.HasPrefix(data, []byte("<?")):
			end = index_after(data, "?>")
		case bytes.HasPrefix(data, []byte("<!--")):
			end = index_after(data, "-->")
		case bytes.HasPrefix(data, []byte("<!D")):
			if m := svg_doctype.FindIndex(data); m != nil {
				end = m[1]
			} else if !partial_svg_doctype.Match(data) && !strings.HasPrefix("<!DOCTYPE", string(data)) {
				return nil, false
			}
		case svg_root_start.Match(data):
			return data, false
		default:
			return nil, !full && (partial_root_start.Match(data) || string(data) == "<!" || string(data) == "<!-")
		}
		if end < 0 {
			return nil, !full
		}
		data = data[end:]
	}
}

// The index after the first delimiter in data, -1 if it has none
func index_after(data []byte, delimiter string) int {
	if i := bytes.Index(data, []byte(delimiter)); i > -1 {
		return i + len(delimiter)
	}
	return -1
}

// Whether the data, the start of a file, is that of an SVG or SVGZ image
func is_svg(data []byte) bool {
	root, _ := svg_root(svg_head(data))
	return root != nil
}

var svg_length = regexp.MustCompile(`\s(width|height)\s*=\s*["']\s*\+?([0-9.]+(?:[eE][+-]?[0-9]+)?)\s*([a-zA-Z%]*)\s*["']`)

// The units of lengths in pixels, those of fonts are approximate
var svg_units = map[string]float64{
	"": 1, "px": 1, "in": 96, "cm": 96 / 2.54, "mm": 96 / 25.4, "pt": 96. / 72, "pc": 16, "em": 16, "ex": 8}

// The size of the square to render the SVG image, which is not compressed, to fit in, zero to render it at its own size
func svg_fit_size(data []byte) int {
	root, _ := svg_root(data[:min(len(data), sniff_size)])
	largest := 0.
	for _, m := range svg_length.FindAllSubmatch(svg_root_tag.Find(root), -1) {
		// what is not a number, or is a percentage, is not a size
		if val, err := strconv.ParseFloat(string(m[2]), 64); err == nil || errors.Is(err, strconv.ErrRange) {
			largest = max(largest, val*svg_units[strings.ToLower(string(m[3]))])
		}
	}
	switch {
	case largest <= 0:
		return default_svg_size
	case largest > max_svg_size:
		return max_svg_size
	}
	return 0
}

// Render the SVG or SVGZ image in data with the rsvg-convert program
func render_svg(data []byte, rsvg_convert string) (*picture, error) {
	if rsvg_convert == "" {
		return nil, fmt.Errorf("rsvg-convert is needed to render SVG images")
	}
	text, err := svg_text(data)
	if err != nil {
		return nil, err
	}
	args := []string{"--format", "png"}
	if size := strconv.Itoa(svg_fit_size(text)); size != "0" {
		args = append(args, "--width", size, "--height", size, "--keep-aspect-ratio")
	}
	ctx, cancel := context.WithTimeout(context.Background(), svg_render_timeout)
	defer cancel()
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, rsvg_convert, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = bytes.NewReader(text), &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("rsvg-convert took too long to render it")
		}
		// the message is shown in a single line
		return nil, fmt.Errorf("rsvg-convert failed: %w: %s", err, strings.Join(strings.Fields(stderr.String()), " "))
	}
	ans, err := decode_picture(stdout.Bytes())
	if err != nil {
		return nil, fmt.Errorf("the output of rsvg-convert is invalid: %w", err)
	}
	ans.format, ans.file = strings.ToUpper(svg_format), data
	return ans, nil
}
