// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package domain

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/kovidgoyal/kitty/tools/pixelzstd"
	"github.com/kovidgoyal/kitty/tools/simdstring"
	"github.com/kovidgoyal/kitty/tools/vt"
)

var _ = fmt.Print

// Programs can transmit images as the names of files and shared memory objects.
// A client on another computer cannot read these, so the graphics commands that
// use them are replaced by ones that have the data of the image.
type image_inliner struct {
	// Returns false if the file cannot or must not be read. A size of zero means all of it.
	read func(transmission_type byte, name string, offset, size uint32, max_to_read uint64) ([]byte, bool)
	// Set when a command is not to be changed, for a client that can read the file itself
	keep func(transmission_type byte, name string) bool
	// Whether the last command was kept
	keep_command bool
	// The start of a graphics command, whose rest is yet to come
	pending []byte
}

const (
	graphics_command_start = "\x1b_G"
	string_terminator      = "\x1b\\"
	// Longer commands do not have the name of a file and so are not changed
	max_file_graphics_command_size = 8 * 1024
	// The most data that is allowed in an escape code by the graphics protocol
	graphics_chunk_size = 4096
	max_image_size      = 400 * 1000 * 1000
	// Data smaller than this is not worth compressing
	min_size_to_compress = 1024
	// A file that never exists, see inline()
	unreadable_image_file = "/dev/null/the-domain-daemon-could-not-load-the-image"
)

// The index of the first graphics command in data or -1. All output is searched
// for them, several times, and escape is too common in it for bytes.Index to be
// fast.
func index_graphics_command(data []byte) int {
	for pos := 0; ; {
		i := simdstring.IndexBytePair(data[pos:], 0x1b, '_')
		if i < 0 {
			return -1
		}
		pos += i
		if pos+2 < len(data) && data[pos+2] == 'G' {
			return pos
		}
		pos += 2
	}
}

// Returns what to send to the client.
func (self *image_inliner) process(data []byte) []byte {
	if len(self.pending) == 0 && bytes.IndexByte(data, 0x1b) < 0 {
		return data
	}
	if len(self.pending) > 0 {
		data = append(self.pending, data...)
		self.pending = nil
	}
	var ans []byte
	hold := func(from int) []byte {
		self.pending = bytes.Clone(data[from:])
		return append(ans, data[:from]...)
	}
	for {
		start := index_graphics_command(data)
		if start < 0 {
			for n := len(graphics_command_start) - 1; n > 0; n-- {
				if bytes.HasSuffix(data, []byte(graphics_command_start[:n])) {
					return hold(len(data) - n)
				}
			}
			if ans == nil {
				return data
			}
			return append(ans, data...)
		}
		keys_at := start + len(graphics_command_start)
		size := bytes.IndexAny(data[keys_at:], ";\x1b")
		end := keys_at
		if size < 0 {
			if len(data)-start < max_file_graphics_command_size {
				return hold(start)
			}
		} else if keys := string(data[keys_at : keys_at+size]); uses_file(keys) {
			terminator := bytes.Index(data[keys_at+size:], []byte(string_terminator))
			if terminator >= 0 {
				payload := bytes.TrimPrefix(data[keys_at+size:keys_at+size+terminator], []byte{';'})
				ans = append(ans, data[:start]...)
				command_size := len(ans)
				ans = self.inline(ans, keys, payload)
				if self.keep_command {
					ans = append(ans[:command_size], data[start:keys_at+size+terminator+len(string_terminator)]...)
				}
				data = data[keys_at+size+terminator+len(string_terminator):]
				continue
			}
			if len(data)-start < max_file_graphics_command_size {
				return hold(start)
			}
		} else {
			end += size
		}
		ans = append(ans, data[:end]...)
		data = data[end:]
	}
}

// The size of the start of data that has at most one command that uses a file,
// without anything before it. As a short command can refer to a very large file, only
// one is to be processed at a time and what precedes it does not wait for the file.
func size_with_single_image(data []byte) int {
	for pos := 0; ; {
		start := index_graphics_command(data[pos:])
		if start < 0 {
			return len(data)
		}
		pos += start + len(graphics_command_start)
		size := bytes.IndexAny(data[pos:], ";\x1b")
		if size < 0 {
			return len(data)
		}
		if uses_file(string(data[pos : pos+size])) {
			if start = pos - len(graphics_command_start); start > 0 {
				return start
			}
			end := bytes.Index(data[pos+size:], []byte(string_terminator))
			if end < 0 {
				return len(data)
			}
			return pos + size + end + len(string_terminator)
		}
		pos += size
	}
}

func uses_file(keys string) bool {
	for key := range strings.SplitSeq(keys, ",") {
		if key == "t=f" || key == "t=t" || key == "t=s" {
			return true
		}
	}
	return false
}

// Append the command with the data of the image to ans.
//
// The terminal does not know that the data is from a file, so it would tell the
// program why it could not be loaded, and with that about the contents of the
// file. So when the file cannot be read, or its data cannot be loaded, the
// command is instead one for a file that the client cannot read, which gets the
// program the same error as if the terminal had failed to load the file itself.
func (self *image_inliner) inline(ans []byte, keys string, payload []byte) []byte {
	var transmission_type byte
	var kept, for_all_chunks []string
	values := map[string]uint64{"f": 32}
	var compression byte
	for key := range strings.SplitSeq(keys, ",") {
		k, v, _ := strings.Cut(key, "=")
		switch k {
		case "t":
			if v != "" {
				transmission_type = v[0]
			}
			continue
		case "S", "O", "s", "v", "f":
			if n, err := strconv.ParseUint(v, 10, 32); err == nil {
				values[k] = n
			}
			if k == "S" || k == "O" {
				continue
			}
		case "o":
			if v != "" {
				compression = v[0]
			}
		case "m":
			continue
		case "a", "q":
			for_all_chunks = append(for_all_chunks, key)
		}
		kept = append(kept, key)
	}
	// Uncompressed pixels, whose size is known
	max_to_read, is_raw := uint64(max_image_size), compression == 0 && slices.Contains([]uint64{8, 16, 24, 32}, values["f"])
	expected := values["s"] * values["v"] * values["f"] / 8
	if is_raw && expected > 0 {
		max_to_read = min(max_to_read, expected)
	}
	name := make([]byte, base64.RawStdEncoding.DecodedLen(len(payload)))
	n, err := base64.RawStdEncoding.Decode(name, bytes.TrimRight(payload, "="))
	var data []byte
	self.keep_command = err == nil && self.keep != nil && self.keep(transmission_type, string(name[:n]))
	if self.keep_command {
		return ans
	}
	if err == nil && self.read != nil {
		data, _ = self.read(transmission_type, string(name[:n]), uint32(values["O"]), uint32(values["S"]), max_to_read)
	}
	g := vt.GraphicsCommand{Format: uint32(values["f"]), Compressed: compression, Data_width: uint32(values["s"]), Data_height: uint32(values["v"])}
	switch {
	case data == nil, is_raw && uint64(len(data)) < expected, !is_raw && vt.FileImageDataIsBad(g, data):
		ans = append(ans, graphics_command_start...)
		for _, key := range kept {
			ans = append(append(ans, key...), ',')
		}
		ans = append(ans, "t=f,m=0;"...)
		ans = base64.StdEncoding.AppendEncode(ans, []byte(unreadable_image_file))
		return append(ans, string_terminator...)
	case is_raw && len(data) >= min_size_to_compress:
		if c, o, ok := pixelzstd.Compress(data, int(values["s"]), int(values["f"]/8), pixelzstd.Default); ok {
			data = c
			kept = append(kept, "o="+string(rune(o)))
		}
	}
	const raw_chunk_size = graphics_chunk_size / 4 * 3
	for is_first := true; is_first || len(data) > 0; is_first = false {
		chunk := data[:min(len(data), raw_chunk_size)]
		data = data[len(chunk):]
		more := "m=0"
		if len(data) > 0 {
			more = "m=1"
		}
		if !is_first {
			kept = for_all_chunks
		}
		ans = append(ans, graphics_command_start...)
		for _, key := range kept {
			ans = append(append(ans, key...), ',')
		}
		ans = append(append(ans, more...), ';')
		ans = base64.StdEncoding.AppendEncode(ans, chunk)
		ans = append(ans, string_terminator...)
	}
	return ans
}
