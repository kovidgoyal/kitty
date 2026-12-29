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
	// That of the private commands the client accepts
	token string
	// The start of an escape code that can be a command that uses a file, which
	// is not sent until more of it is parsed
	pending []byte
}

const (
	graphics_command_start = "\x1b_G"
	// Starts the private form of a graphics command whose data is from a file,
	// see grman_handle_private_command()
	private_command_start = "\x1bP@kitty-image|"
	string_terminator     = "\x1b\\"
	// Longer commands do not have the name of a file and so are not changed
	max_file_graphics_command_size = 8 * 1024
	// The most data that is allowed in an escape code by the graphics protocol
	graphics_chunk_size = 4096
	max_image_size      = 400 * 1000 * 1000
	// Data smaller than this is not worth compressing
	min_size_to_compress = 1024
)

// The index of the first start of a graphics command in data or -1, which can be
// inside another escape code, so this must not be used to decide what to change,
// see output_rewrite. All output is searched for them, several times, and escape
// is too common in it for bytes.Index to be fast.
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

// What ends a string or CSI that the daemon dropped as too long, see vt.AbandonedString
const (
	end_abandoned_string = string_terminator
	end_abandoned_csi    = "\x18" // CAN, which is not valid in a CSI
)

// The changes to a piece of output for one client, made as the screen parses it.
//
// Only the graphics commands that the parser of the screen, and so the client,
// takes to be commands are changed. The data of a file put into anything else,
// such as the query of a color, can be sent back to the program in the reply.
type output_rewrite struct {
	inliner *image_inliner
	// What was held back followed by the data
	buf []byte
	// The size of what was held back
	held int
	ans  []byte
	// How much of buf is in ans
	done int
}

func (self *image_inliner) rewrite(data []byte) *output_rewrite {
	r := &output_rewrite{inliner: self, buf: data, held: len(self.pending)}
	if r.held > 0 {
		r.buf = append(self.pending, data...)
		self.pending = nil
	}
	return r
}

// Put replacement in ans instead of buf[from:to]
func (r *output_rewrite) replace(from, to int, replacement []byte) {
	r.ans = append(append(r.ans, r.buf[r.done:from]...), replacement...)
	r.done = to
}

// For vt.Parser.Observer, of the parser that the data is given to
func (r *output_rewrite) observe(event vt.ParserEvent, start, end int, command []byte) {
	end += r.held
	switch event {
	case vt.ParsedGraphicsCommand:
		switch {
		case start >= 0:
			start += r.held
		case r.held > 0 && r.done == 0:
			start = 0
		default:
			return // its start was already sent
		}
		keys, payload, _ := bytes.Cut(command[1:], []byte{';'})
		if uses_file(string(keys)) && vt.ValidGraphicsKeys(keys) {
			inlined := r.inliner.inline(nil, string(keys), payload)
			if !r.inliner.keep_command {
				r.replace(start, end, inlined)
			}
		}
	case vt.AbandonedString:
		r.replace(end, end, []byte(end_abandoned_string))
	case vt.AbandonedCSI:
		r.replace(end, end, []byte(end_abandoned_csi))
	}
}

// Whether the start of an escape code has to be held back, as it can be that of
// a command that uses a file
func may_use_file(p *vt.Parser) bool {
	possible, command := p.UnfinishedGraphicsCommand()
	if len(command) > 0 {
		keys, _, complete := bytes.Cut(command[1:], []byte{';'})
		return !complete || uses_file(string(keys))
	}
	return possible
}

// What to send to the client. p is the parser that parsed the data, nil if
// none did.
func (r *output_rewrite) finish(p *vt.Parser) []byte {
	end := len(r.buf)
	// Unfinished() copies the code, which can be large, so it is checked first
	if p != nil && may_use_file(p) {
		// the whole of the code, unless its start was already sent
		if size := len(p.Unfinished()); size <= end-r.done && size < max_file_graphics_command_size {
			r.inliner.pending = bytes.Clone(r.buf[end-size:])
			end -= size
		}
	}
	if r.ans == nil && r.done == 0 {
		return r.buf[:end]
	}
	return append(r.ans, r.buf[r.done:end]...)
}

// What to send of the unfinished escape code or character that is the state of
// p, to a client that has nothing of it
func (self *image_inliner) hold(p *vt.Parser) []byte {
	unfinished := p.Unfinished()
	if may_use_file(p) && len(unfinished) < max_file_graphics_command_size {
		self.pending = bytes.Clone(unfinished)
		return nil
	}
	return unfinished
}

// Where the command that data is the rest of ends, without and with the ST or
// BEL that ends it, -1 if it does not
func find_end_of_command(data []byte) (content, end int) {
	content = bytes.Index(data, []byte(string_terminator))
	if content > -1 {
		data, end = data[:content], content+len(string_terminator)
	} else {
		end = -1
	}
	if bel := bytes.IndexByte(data, 0x07); bel > -1 {
		content, end = bel, bel+1
	}
	return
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
			if _, n := find_end_of_command(data[pos+size:]); n > -1 {
				return pos + size + n
			}
			return len(data)
		}
		pos += size
	}
}

func uses_file(keys string) bool {
	for key := range strings.SplitSeq(keys, ",") {
		if key == "t=f" || key == "t=F" || key == "t=t" || key == "t=s" {
			return true
		}
	}
	return false
}

// Append the command with the data of the image to ans.
//
// The terminal does not otherwise know that the data is from a file, so it is
// sent with a private command, which tells it to not report why it could not be
// loaded, as that tells the program about the contents of the file. A file that
// cannot be read has no data, which gets the program the same error.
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
			// only the chunks of frames have an action, others, such as that of
			// a query, would make them commands of their own
			if k == "q" || v == "f" {
				for_all_chunks = append(for_all_chunks, key)
			}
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
	if is_raw && uint64(len(data)) == expected && len(data) >= min_size_to_compress {
		if c, o, ok := pixelzstd.Compress(data, int(values["s"]), int(values["f"]/8), pixelzstd.Default); ok {
			data = c
			kept = append(kept, "o="+string(rune(o)))
		}
	}
	// the next chunks of the data are only taken for this command, see the F verb
	handle := vt.NewImageHandle()
	const raw_chunk_size = graphics_chunk_size / 4 * 3
	for is_first := true; is_first || len(data) > 0; is_first = false {
		chunk := data[:min(len(data), raw_chunk_size)]
		data = data[len(chunk):]
		more := "m=0"
		if len(data) > 0 {
			more = "m=1"
		}
		verb := 'f'
		if !is_first {
			kept, verb = for_all_chunks, 'F'
		}
		ans = fmt.Appendf(append(ans, private_command_start...), "%s|%c%016x|", self.token, verb, handle)
		for _, key := range kept {
			ans = append(append(ans, key...), ',')
		}
		ans = append(append(ans, more...), ';')
		ans = base64.StdEncoding.AppendEncode(ans, chunk)
		ans = append(ans, string_terminator...)
	}
	return ans
}
