// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"bytes"
	"fmt"
	"io"
	"maps"
	"math"
	"slices"
	"sync"

	"github.com/kovidgoyal/kitty/tools/vt"
)

var _ = fmt.Print

// The input is kept in chunks of this size, the data in which is never
// changed, so that slices of them stay valid while more data is added
const chunk_size = 1 << 20

// The default number of bytes of input between checkpoints, see Source
const default_checkpoint_interval = 16 * 1024

// The default number of newlines between checkpoints, see Source, so that
// the input between checkpoints has few rows even when its lines are short
const default_checkpoint_lines = 256

// The state needed to parse the input starting at a checkpoint as if it had
// been parsed from the start. The checkpoints of a Source are at the start of
// a line, just after a newline that the parser saw in ground state, so the
// parser state is that of a new parser, and only the formatting and hyperlink,
// which carry on across lines, need to be kept. The checkpoints in long lines
// that a window records, see window, are also where the parser is in ground
// state, and keep where the cursor is, as that depends on the number of columns.
type checkpoint struct {
	// The offset in the input
	offset int64
	// The number of the line, counting from 0
	line int
	// The row of the line and the column the cursor is in, 0 at the start of a line
	row int
	x   uint
	// For a checkpoint at the start of a line, whether no scaled text in the
	// lines above it can reach the line, so that it is laid out from the
	// checkpoint as from the start of the input, see window.exact_for()
	safe bool
	// The number of lines above the line of a checkpoint at the start of a
	// line that images placed in them can reach, so that they are laid out
	// to know of the images, see image_reach
	image_lines int
	// The number of graphics commands before the checkpoint, see placed_image
	graphics int
	// Whether no image placed before the checkpoint can take up its row or
	// the rows below, so that a window laid out from it knows of all the
	// images in them, see View.checkpoint_for(). For a checkpoint at the
	// start of a line, whether image_lines is zero.
	clear_of_images bool
	// The last line that scaled text can reach and the number of virtual
	// placements before the checkpoint, so that the data after it can be
	// removed, see Source.Truncate()
	reach, virtual int
	style          vt.CellStyle
	// The active hyperlink, if url is not empty
	hyperlink_id, hyperlink_url string
}

// Whether the text is the start of a hard line break, a newline the parser saw
// in ground state. Newlines in escape codes, for example, a CSI code, can be
// drawn too, but do not start a new line, so that the input can only be split
// into lines where parsing it again from the start of a line gives the same
// result.
func is_hard_line_break(p *vt.Parser) bool { return p.InGroundState() }

// The handler for the parser that scans the input for checkpoints. It keeps
// only the state needed for them, the formatting and hyperlink, and counts lines.
type scan_handler struct {
	vt.NoopHandler
	parser *vt.Parser
	style  vt.CellStyle
	// The active hyperlink, if url is not empty
	hyperlink_id, hyperlink_url string
	// The number of hard line breaks
	line_breaks int
	// The last line that scaled text can take up rows of, assuming that
	// every line takes up at least a row, -1 if there is none
	reach int
	// Whether there is text after the last hard line break
	text_after_break bool
	// The images placed in the lines so far that can reach the current line
	images []image_reach
	// The images that graphics commands transmitted, see images.go
	store *vt.Images
	// The number of graphics commands
	graphics int
	// The images the graphics commands placed, sorted by the number of the command
	placed []placed_image
	// The virtual placements of images, see images.go
	virtual []vt.PlacedImage
	// The ids of the images placed that the terminal has, see TerminalImages()
	in_terminal map[uint32]bool
	// The ids of all the images placed, which the pager gives the terminal,
	// see ImageIdsUsed()
	used_ids map[uint32]bool
	// see Source.SetTerminalImages()
	terminal_images bool
}

// An image the graphics command placed, counting the commands from 1, in the line
type placed_image struct {
	n, line int
	vt.PlacedImage
}

// The line an image is placed in, and the last line it can take up rows of,
// assuming that every line takes up at least a row
type image_reach struct{ start, reach int }

// Keep the images transmitted, note the images placed, how far they can
// reach, and the virtual placements, see images.go
func (h *scan_handler) HandleGraphicsCommand(cmd *vt.GraphicsCommand, payload []byte) {
	h.graphics++
	p, ok := h.store.Handle(cmd, payload)
	if !ok {
		if cmd.Action != 'p' || cmd.Id == 0 || !h.terminal_images {
			return
		}
		// an image the terminal has, as kitty gives the pager the images of the scrollback
		p = vt.PlacedImage{Cmd: *cmd}
		h.in_terminal[cmd.Id] = true
	}
	h.used_ids[p.Cmd.Id] = true
	if p.Cmd.Unicode_placement != 0 {
		if len(h.virtual) < max_virtual_placements {
			h.virtual = append(h.virtual, p)
		}
	} else {
		h.placed = append(h.placed, placed_image{n: h.graphics, line: h.line_breaks, PlacedImage: p})
		h.images = append(h.images, image_reach{start: h.line_breaks, reach: h.line_breaks + max_image_rows(&p.Cmd) - 1})
	}
}

// The number of lines before the current one that images placed in them can reach, see checkpoint.image_lines
func (h *scan_handler) image_lines() int {
	h.images = slices.DeleteFunc(h.images, func(r image_reach) bool { return r.reach < h.line_breaks })
	ans := 0
	for _, r := range h.images {
		ans = max(ans, h.line_breaks-r.start)
	}
	return ans
}

func (h *scan_handler) Draw(text []rune) {
	if len(text) == 0 || !is_hard_line_break(h.parser) {
		return
	}
	if n := count_newlines(text); n > 0 {
		h.line_breaks += n
		h.text_after_break = false
		// only the text after the last newline is in the last line
		i := len(text) - 1
		for text[i] != '\n' {
			i--
		}
		text = text[i+1:]
	}
	h.text_after_break = h.text_after_break || moves_cursor(text)
}

// Whether drawing the text, which has no newlines, moves the cursor away from
// the start of the line, so that the line has a row. Text with only controls
// such as CR does not.
func moves_cursor(text []rune) bool {
	for _, ch := range text {
		if ch >= ' ' && ch != 0x7f || ch == '\t' {
			return true
		}
	}
	return false
}

func (h *scan_handler) SelectGraphicRendition(params []int32, is_group bool) {
	h.style.ApplySGR(params, is_group)
}

func (h *scan_handler) HandleMultiCellCommand(cmd *vt.MultiCellCommand, payload []byte) {
	// the most rows scaled text takes up
	const max_scale = 7
	h.reach = max(h.reach, h.line_breaks+min(max_scale, max(1, int(cmd.Scale)))-1)
}

func (h *scan_handler) SetActiveHyperlink(id []byte, url []byte) {
	h.hyperlink_id, h.hyperlink_url = string(id), string(url)
}

func count_newlines(text []rune) (ans int) {
	for _, ch := range text {
		if ch == '\n' {
			ans++
		}
	}
	return
}

// The input, which can grow while it is shown, and checkpoints in it every
// checkpoint_interval bytes or checkpoint_lines newlines or so, from which it can be parsed to lay out the
// lines after them without parsing it all, see window. The data is parsed once
// as it is added, only to find the checkpoints, which is much faster than
// laying it out. All the methods are safe to call from different goroutines.
type Source struct {
	lock   sync.Mutex
	chunks [][]byte
	size   int64
	// Sorted by offset, the first one is at the start of the input
	checkpoints         []checkpoint
	checkpoint_interval int64
	checkpoint_lines    int
	// The offset from which a newline in ground state is a new checkpoint
	next_checkpoint int64
	// The number of newlines after the last checkpoint, before next_checkpoint
	newlines_since_checkpoint int
	scanner                   *scan_handler
	// Changes when the input starts again, see Clear() and Restyle(), or
	// some of it is removed, see Truncate()
	generation uint64
	// The first generation with the lines of the input as they are, which
	// Restyle() does not change, see SameLines()
	lines_since uint64
	// The generations that Truncate() made since the input last started
	// again, before which the input is that of truncated_since, see Unchanged()
	truncations     []truncation
	truncated_since uint64
	// Whether the terminal has the images that the input places without
	// transmitting them, see SetTerminalImages()
	terminal_images bool
	// The picture shown instead of text, if any, see picture.go
	picture *picture
	// See SetPrivateLinks()
	private_links bool
}

// Whether the images that the input places without transmitting them are
// those of the terminal, as when kitty gives them to the pager showing the
// scrollback, rather than images the input does not have, before the input is read
func (self *Source) SetTerminalImages(yes bool) {
	self.lock.Lock()
	defer self.lock.Unlock()
	self.terminal_images = yes
	self.scanner.terminal_images = yes
}

// An empty source
func NewSource() *Source {
	ans := &Source{checkpoint_interval: default_checkpoint_interval, checkpoint_lines: default_checkpoint_lines, terminal_images: true}
	ans.reset()
	return ans
}

func (self *Source) reset() {
	self.chunks, self.size = nil, 0
	self.checkpoints = []checkpoint{{safe: true, clear_of_images: true, reach: -1}}
	self.next_checkpoint, self.newlines_since_checkpoint = self.checkpoint_interval, 0
	self.scanner = &scan_handler{
		reach: -1, store: vt.NewImages(), in_terminal: map[uint32]bool{}, used_ids: map[uint32]bool{}, terminal_images: self.terminal_images}
	self.scanner.parser = vt.NewParser(self.scanner)
	self.generation++
	self.lines_since = self.generation
	self.truncations, self.truncated_since = self.truncations[:0], self.generation
}

// A generation that Truncate() made, the lines before line, counting from 0,
// are those of the generation before it
type truncation struct {
	generation uint64
	line       int
}

// The most truncations remembered, see Unchanged()
const max_truncations = 1024

// Remove the data from the offset on, which must be where the data added
// after it started, as Feed() can be called with the data before it, in a
// new generation. The lines before the line the offset is in stay the same,
// see Unchanged(). Used for the tail of live input, which is replaced by
// newer data, see live_input.
func (self *Source) Truncate(offset int64) {
	self.lock.Lock()
	defer self.lock.Unlock()
	self.truncate(offset)
}

// Truncate() at the start of the line, counting from 0
func (self *Source) TruncateToLine(line int) {
	self.lock.Lock()
	defer self.lock.Unlock()
	self.truncate(self.offset_of_line(line))
}

func (self *Source) truncate(offset int64) {
	offset = max(0, offset)
	if offset >= self.size {
		return
	}
	// the chunk the offset is in is copied rather than changed, as the slices
	// DataAt() gave do not change. Appending to the copy, which has room for
	// the data it keeps only, moves it rather than changing it, see feed().
	ci := int(offset / chunk_size)
	chunks := slices.Clone(self.chunks[:ci])
	if keep := int(offset % chunk_size); keep > 0 {
		chunks = append(chunks, slices.Clone(self.chunks[ci][:keep]))
	}
	// the state of the scanner at the last checkpoint before the offset, from
	// which the data up to the offset is scanned again
	idx, found := slices.BinarySearchFunc(self.checkpoints, offset, func(c checkpoint, o int64) int { return int(c.offset - o) })
	if !found {
		idx--
	}
	cp := self.checkpoints[idx]
	self.checkpoints = slices.Clone(self.checkpoints[:idx+1])
	h := self.scanner
	h.parser = vt.NewParser(h)
	h.style, h.hyperlink_id, h.hyperlink_url = cp.style, cp.hyperlink_id, cp.hyperlink_url
	h.line_breaks, h.reach, h.text_after_break, h.graphics = cp.line, cp.reach, false, cp.graphics
	h.placed = slices.Clone(h.placed[:sort_index(h.placed, func(p placed_image) bool { return p.n > cp.graphics })])
	h.virtual = slices.Clone(h.virtual[:min(len(h.virtual), cp.virtual)])
	h.images = h.images[:0]
	for _, p := range h.placed {
		if r := (image_reach{start: p.line, reach: p.line + max_image_rows(&p.Cmd) - 1}); r.reach >= cp.line {
			h.images = append(h.images, r)
		}
	}
	self.chunks, self.size = chunks, offset
	self.next_checkpoint, self.newlines_since_checkpoint = cp.offset+self.checkpoint_interval, 0
	for o := cp.offset; o < offset; {
		c := self.chunks[o/chunk_size]
		data := c[o%chunk_size:]
		self.scan(data, o)
		o += int64(len(data))
	}
	self.generation++
	self.lines_since = self.generation
	if len(self.truncations) >= max_truncations {
		// the generations before the oldest kept are no longer known to continue
		self.truncated_since = self.truncations[max_truncations/2-1].generation
		self.truncations = slices.Delete(self.truncations, 0, max_truncations/2)
	}
	self.truncations = append(self.truncations, truncation{generation: self.generation, line: h.line_breaks})
}

// The index of the first item for which after is true, after all the items
// for which it is false, len(items) if there is none
func sort_index[T any](items []T, after func(T) bool) int {
	i, _ := slices.BinarySearchFunc(items, true, func(x T, _ bool) int {
		if after(x) {
			return 1
		}
		return -1
	})
	return i
}

// The number of lines from the first that the input of the generation has
// as they are now, with the same data, when only Truncate() changed the input
// since, and whether it did. math.MaxInt for the current generation.
func (self *Source) Unchanged(generation uint64) (lines int, ok bool) {
	self.lock.Lock()
	defer self.lock.Unlock()
	if generation < self.truncated_since || generation > self.generation {
		return 0, false
	}
	lines = math.MaxInt
	for _, t := range self.truncations {
		if t.generation > generation {
			lines = min(lines, t.line)
		}
	}
	return lines, true
}

// Remove all the data, for input that starts again, such as a file that was truncated
func (self *Source) Clear() {
	self.lock.Lock()
	defer self.lock.Unlock()
	self.reset()
}

// Replace the data with data that has the same lines, with the same text,
// formatted differently, such as text highlighted in other colors, so that
// the positions in the lines of the data replaced are those of the data, see
// SameLines()
func (self *Source) Restyle(data []byte) {
	self.lock.Lock()
	defer self.lock.Unlock()
	self.restyle(data)
}

func (self *Source) restyle(data []byte) {
	since := self.lines_since
	self.reset()
	self.lines_since = since
	self.feed(data)
}

// Restyle(), only if the size of the data is still size, so that data read
// after the data that was restyled, such as when following it, is not lost.
// Returns whether it was restyled.
func (self *Source) RestyleIfSize(size int64, data []byte) bool {
	self.lock.Lock()
	defer self.lock.Unlock()
	if self.size != size {
		return false
	}
	self.restyle(data)
	return true
}

// Whether the lines of the input are those of the generation, with the same
// text, as Restyle() keeps them
func (self *Source) SameLines(generation uint64) bool {
	self.lock.Lock()
	defer self.lock.Unlock()
	return self.lines_since <= generation && generation <= self.generation
}

// Add more data, which continues the data added before
func (self *Source) Feed(data []byte) {
	self.lock.Lock()
	defer self.lock.Unlock()
	self.feed(data)
}

func (self *Source) feed(data []byte) {
	start := self.size
	for rest := data; len(rest) > 0; {
		if len(self.chunks) == 0 || len(self.chunks[len(self.chunks)-1]) == chunk_size {
			self.chunks = append(self.chunks, make([]byte, 0, chunk_size))
		}
		c := &self.chunks[len(self.chunks)-1]
		n := min(len(rest), chunk_size-len(*c))
		*c = append(*c, rest[:n]...)
		rest = rest[n:]
	}
	self.size += int64(len(data))
	self.scan(data, start)
}

// Whether the input of the generation has scaled text, which changes where the lines after it are drawn
func (self *Source) HasScaledText(generation uint64) bool {
	self.lock.Lock()
	defer self.lock.Unlock()
	return generation == self.generation && self.scanner.reach > -1
}

// Parse data, which starts at offset in the input, adding checkpoints
func (self *Source) scan(data []byte, offset int64) {
	h := self.scanner
	for len(data) > 0 {
		if offset < self.next_checkpoint {
			n := int(min(int64(len(data)), self.next_checkpoint-offset))
			if idx := index_of_nth_newline(data[:n], self.checkpoint_lines-self.newlines_since_checkpoint); idx > -1 {
				// the checkpoint is due at this newline, as there were enough of them
				n, self.next_checkpoint = idx, offset+int64(idx)
			} else {
				self.newlines_since_checkpoint += bytes.Count(data[:n], []byte{'\n'})
			}
			h.parser.Parse(data[:n])
			data, offset = data[n:], offset+int64(n)
			continue
		}
		idx := bytes.IndexByte(data, '\n')
		if idx < 0 {
			h.parser.Parse(data)
			return
		}
		h.parser.Parse(data[:idx])
		is_break := is_hard_line_break(h.parser)
		h.parser.Parse(data[idx : idx+1])
		data, offset = data[idx+1:], offset+int64(idx+1)
		if is_break {
			image_lines := h.image_lines()
			self.checkpoints = append(self.checkpoints, checkpoint{
				offset: offset, line: h.line_breaks, style: h.style, safe: h.reach < h.line_breaks, image_lines: image_lines,
				reach: h.reach, virtual: len(h.virtual),
				clear_of_images: image_lines == 0, graphics: h.graphics, hyperlink_id: h.hyperlink_id, hyperlink_url: h.hyperlink_url})
			self.next_checkpoint, self.newlines_since_checkpoint = offset+self.checkpoint_interval, 0
		}
	}
}

// The index of the nth newline in data, counting from 1, -1 if there are fewer
func index_of_nth_newline(data []byte, n int) int {
	pos := 0
	for ; n > 0; n-- {
		idx := bytes.IndexByte(data[pos:], '\n')
		if idx < 0 {
			return -1
		}
		pos += idx + 1
	}
	return pos - 1
}

// The state of the source: its generation, see Clear(), its size and number of lines
func (self *Source) State() (generation uint64, size int64, num_lines int) {
	self.lock.Lock()
	defer self.lock.Unlock()
	num_lines = self.scanner.line_breaks
	if self.scanner.text_after_break {
		num_lines++
	}
	return self.generation, self.size, num_lines
}

// The index of the last checkpoint at or before the line, and the checkpoint.
// ok is false if the source is no longer of the generation.
func (self *Source) CheckpointForLine(generation uint64, line int) (idx int, cp checkpoint, ok bool) {
	self.lock.Lock()
	defer self.lock.Unlock()
	if generation != self.generation {
		return 0, checkpoint{}, false
	}
	idx, found := slices.BinarySearchFunc(self.checkpoints, line, func(c checkpoint, line int) int { return c.line - line })
	if !found {
		// the first checkpoint is at line 0, so idx > 0 for line > 0
		idx = max(0, idx-1)
	}
	return idx, self.checkpoints[idx], true
}

// The checkpoint with the index, ok is false if there is none, or the source
// is no longer of the generation
func (self *Source) CheckpointAt(generation uint64, idx int) (cp checkpoint, ok bool) {
	self.lock.Lock()
	defer self.lock.Unlock()
	if generation != self.generation || idx < 0 || idx >= len(self.checkpoints) {
		return checkpoint{}, false
	}
	return self.checkpoints[idx], true
}

// The line of a checkpoint and whether it is safe, see checkpoint
type checkpoint_line struct {
	line int
	safe bool
}

// Append the lines of the checkpoints from the index on to dest, none if the
// source is no longer of the generation
func (self *Source) CheckpointLines(generation uint64, from int, dest []checkpoint_line) []checkpoint_line {
	self.lock.Lock()
	defer self.lock.Unlock()
	if generation != self.generation {
		return dest
	}
	for _, cp := range self.checkpoints[min(from, len(self.checkpoints)):] {
		dest = append(dest, checkpoint_line{cp.line, cp.safe})
	}
	return dest
}

// The image the nth graphics command placed, counting from 1, ok is false if
// it placed none or the source is no longer of the generation
func (self *Source) PlacedImage(generation uint64, n int) (ans vt.PlacedImage, ok bool) {
	self.lock.Lock()
	defer self.lock.Unlock()
	if generation != self.generation {
		return
	}
	p := self.scanner.placed
	if idx, found := slices.BinarySearchFunc(p, n, func(p placed_image, n int) int { return p.n - n }); found {
		return p[idx].PlacedImage, true
	}
	return
}

// The pixels of an image to transmit to the terminal, see vt.Images.Pixels()
func (self *Source) ImagePixels(image uint64) (data []byte, format, width, height uint32, ok bool) {
	self.lock.Lock()
	defer self.lock.Unlock()
	if self.picture != nil {
		level := picture_key(0) - image
		if level >= max_picture_levels {
			return
		}
		p := self.picture.at_level(int(level))
		// these never change
		return p.data, p.format, uint32(p.width), uint32(p.height), true
	}
	data, format, width, height, ok = self.scanner.store.Pixels(image)
	// a command can change the frame after the lock is released
	return slices.Clone(data), format, width, height, ok
}

// The ids of the images placed in the input that it did not transmit, which
// the terminal has, as kitty gives the pager the images of the scrollback, sorted
func (self *Source) TerminalImages() []uint32 {
	self.lock.Lock()
	defer self.lock.Unlock()
	return slices.Sorted(maps.Keys(self.scanner.in_terminal))
}

// Whether any of the ids are those of images placed in the input, which the
// pager gives the terminal with these ids, see images.go
func (self *Source) ImageIdsUsed(ids ...uint32) bool {
	self.lock.Lock()
	defer self.lock.Unlock()
	for _, id := range ids {
		if self.scanner.used_ids[id] || self.picture != nil && id >= first_picture_id && id < first_picture_id+max_picture_levels {
			return true
		}
	}
	return false
}

// The number of virtual placements of images read
func (self *Source) NumVirtualPlacements() int {
	self.lock.Lock()
	defer self.lock.Unlock()
	return len(self.scanner.virtual)
}

// The virtual placements of images read, after the first skip of them
func (self *Source) VirtualPlacements(skip int) []vt.PlacedImage {
	self.lock.Lock()
	defer self.lock.Unlock()
	if skip >= len(self.scanner.virtual) {
		return nil
	}
	return slices.Clone(self.scanner.virtual[skip:])
}

// The data at offset, at most limit bytes of it, which can be fewer if they
// are in more than one chunk. The data stays valid and does not change. Returns
// nil at the end of the data or if the source is no longer of the generation.
func (self *Source) DataAt(generation uint64, offset int64, limit int) []byte {
	self.lock.Lock()
	defer self.lock.Unlock()
	if generation != self.generation || offset < 0 || offset >= self.size {
		return nil
	}
	c := self.chunks[offset/chunk_size]
	start := int(offset % chunk_size)
	end := len(c)
	if limit < end-start {
		end = start + max(0, limit)
	}
	return c[start:end]
}

// The hyperlinks in the data are only for the pager itself, see archive.go,
// so they are left out of what is written
func (self *Source) SetPrivateLinks() {
	self.lock.Lock()
	defer self.lock.Unlock()
	self.private_links = true
}

// Whether the hyperlinks in the data are only for the pager
func (self *Source) PrivateLinks() bool {
	self.lock.Lock()
	defer self.lock.Unlock()
	return self.private_links
}

// Write all of the data to w
func (self *Source) WriteTo(w io.Writer) (n int64, err error) {
	self.lock.Lock()
	defer self.lock.Unlock()
	return self.write_to(w, self.size)
}

// Write the data up to the end, an offset, to w
func (self *Source) write_to(w io.Writer, end int64) (n int64, err error) {
	if self.private_links {
		// a link can be cut by the end of a chunk
		var b bytes.Buffer
		for _, c := range self.chunks {
			b.Write(c[:min(int64(len(c)), max(0, end-int64(b.Len())))])
		}
		m, err := w.Write(without_entry_links(b.Bytes()))
		return int64(m), err
	}
	for _, c := range self.chunks {
		if n >= end {
			break
		}
		m, err := w.Write(c[:min(int64(len(c)), end-n)])
		if n += int64(m); err != nil {
			return n, err
		}
	}
	return n, nil
}

// Write the data of the lines before the line, counting from 0, to w, all of
// it if it has fewer lines
func (self *Source) WriteLinesTo(w io.Writer, line int) (n int64, err error) {
	self.lock.Lock()
	defer self.lock.Unlock()
	return self.write_to(w, self.offset_of_line(line))
}

// The offset of the start of the line, counting from 0, the size of the data
// if it has fewer lines. The checkpoints are at the start of lines, where the
// parser is in ground state, so the hard line breaks after the last one
// before the line are counted by parsing from it with a new parser.
func (self *Source) offset_of_line(line int) int64 {
	if line <= 0 {
		return 0
	}
	idx, found := slices.BinarySearchFunc(self.checkpoints, line, func(c checkpoint, line int) int { return c.line - line })
	if found {
		return self.checkpoints[idx].offset
	}
	cp := self.checkpoints[max(0, idx-1)]
	breaks := line - cp.line
	p := vt.NewParser(vt.NoopHandler{})
	for offset := cp.offset; offset < self.size; {
		c := self.chunks[offset/chunk_size]
		data := c[offset%chunk_size:]
		idx := bytes.IndexByte(data, '\n')
		if idx < 0 {
			p.Parse(data)
			offset += int64(len(data))
			continue
		}
		p.Parse(data[:idx])
		is_break := is_hard_line_break(p)
		p.Parse(data[idx : idx+1])
		offset += int64(idx + 1)
		if is_break {
			if breaks--; breaks == 0 {
				return offset
			}
		}
	}
	return self.size
}
