// License: GPLv3 Copyright: 2027, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/kovidgoyal/kitty/tools/archive"
	"golang.org/x/sys/unix"
)

var _ = fmt.Print

// Archives are shown as a listing of the files in them, as in vim. The files are
// hyperlinks, that only the pager itself understands, which open the file in
// the archive as the file after the archive, see files.go. Other compressed files
// are shown as what they are when decompressed.
//
// What is unpacked is never written to disk, a goroutine, the producer, writes
// it to a pipe, which is read as any other input, so it is shown as it comes.

// The most data that is unpacked from one file, as the text shown is all kept
// in memory, and a small file can have a huge amount of it
var max_unpacked_size int64 = 1 << 30

// The number of times a file can be compressed, as there are files that decompress to themselves
const max_compression_layers = 4

// The start of the URLs of the files in a listing, followed by the number of the entry
const archive_entry_scheme = "archive-entry:"

var entry_link_pat = regexp.MustCompile(`\x1b\]8;[^;\x07\x1b]*;(?:` + archive_entry_scheme + `\d+)?(?:\x1b\\|\x07)`)

// The text of a listing without its hyperlinks, which mean nothing outside the pager
func without_entry_links(data []byte) []byte { return entry_link_pat.ReplaceAll(data, nil) }

// A listing of an archive
type archive_listing struct {
	archive *archive.Archive
	lock    sync.Mutex
	// Those found so far
	entries []archive.Entry
}

func (self *archive_listing) entry(number int) (ans archive.Entry, found bool) {
	self.lock.Lock()
	defer self.lock.Unlock()
	if number < 0 || number >= len(self.entries) {
		return
	}
	return self.entries[number], true
}

// Write the lines of the entries as they are found
func (self *archive_listing) write_to(w io.Writer) (err error) {
	lerr := self.archive.List(func(e archive.Entry) bool {
		self.lock.Lock()
		number := len(self.entries)
		self.entries = append(self.entries, e)
		self.lock.Unlock()
		line := archive.DisplayName(e.Name)
		if e.IsFile() {
			line = fmt.Sprintf("\x1b]8;;%s%d\x1b\\%s\x1b]8;;\x1b\\", archive_entry_scheme, number, line)
		} else if e.Mode&fs.ModeDir != 0 && !strings.HasSuffix(line, "/") {
			line += "/"
		}
		if e.LinkTarget != "" {
			line += " -> " + archive.DisplayName(e.LinkTarget)
		}
		_, err = io.WriteString(w, line+"\n")
		return err == nil
	})
	if err != nil {
		return err
	}
	return lerr
}

// A file in an archive that is shown
type archive_entry struct {
	// The file that is the archive
	parent  *shown_file
	listing *archive_listing
	number  int
	name    string
}

// Start unpacking the data of the file, which is then to be read from what is returned, with the options
func (self *archive_entry) read(opts *input_options) (*os.File, error) {
	opts.is_file = true
	return opts.produce(func(w io.Writer) error {
		r, err := self.listing.archive.Open(self.number)
		if err != nil {
			return err
		}
		defer r.Close()
		_, err = io.Copy(w, r)
		return err
	})
}

// What writes unpacked data to a pipe
type producer struct {
	// Closed when it is done, after which err is set if it failed
	done chan struct{}
	err  error
}

type limited_writer struct {
	w    io.Writer
	left int64
}

func (self *limited_writer) Write(data []byte) (n int, err error) {
	if int64(len(data)) <= self.left {
		n, err = self.w.Write(data)
		self.left -= int64(n)
		return
	}
	if n, err = self.w.Write(data[:self.left]); err == nil {
		err = fmt.Errorf("only the first %d MiB are shown", max_unpacked_size>>20)
	}
	self.left = 0
	return
}

// Call write in another goroutine, returning what its output can be read from
func (self *input_options) produce(write func(io.Writer) error) (*os.File, error) {
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	p := &producer{done: make(chan struct{})}
	self.producers = append(slices.Clone(self.producers), p)
	out := &limited_writer{w, max_unpacked_size}
	go func() {
		defer close(p.done)
		defer func() {
			if r := recover(); r != nil {
				// the decompressors are given data that can be anything
				p.err = fmt.Errorf("it is corrupt: %v", r)
			}
			if errors.Is(p.err, unix.EPIPE) {
				// the reader needs no more
				p.err = nil
			}
			if cerr := w.Close(); p.err == nil {
				p.err = cerr
			}
		}()
		p.err = write(out)
	}()
	return r, nil
}

// The error unpacking the input, if any, called after all of it was read, or it was closed
func (self *input_options) producer_error() error {
	for _, p := range self.producers {
		<-p.done
		if p.err != nil {
			return fmt.Errorf("Could not unpack all of it: %w", p.err)
		}
	}
	return nil
}

// Reads the input, with what was read ahead of it
type input_reader struct {
	f     *os.File
	ahead *read_ahead
}

func (self input_reader) Read(buf []byte) (int, error) {
	for len(buf) > 0 {
		data, eof, err := read_raw(self.f, buf, self.ahead)
		if len(data) > 0 || err != nil {
			return len(data), err
		}
		if eof {
			return 0, io.EOF
		}
	}
	return 0, nil
}

// Detect what to show f as, and if it is an archive or compressed, replace it
// by the listing or the decompressed data, which is then returned.
func (self *input_options) unpack(f *os.File) *os.File {
	failed := func(err error) *os.File {
		self.unpack_err = fmt.Errorf("Could not unpack it: %w", err)
		self.kind, self.fallback_kind = self.handling.binary, self.handling.binary
		return f
	}
	self.detect_kind(f)
	for range max_compression_layers {
		var unpacked *os.File
		var err error
		switch self.kind {
		case kind_archive:
			if unpacked, err = self.list_archive(f); err != nil {
				return failed(err)
			}
			self.kind, self.fallback_kind, self.ahead, self.highlight = kind_text, kind_text, nil, nil
			return unpacked
		case kind_compressed:
			if unpacked, err = self.decompress(f); err != nil {
				return failed(err)
			}
			f = unpacked
			self.kind, self.ahead = kind_unknown, nil
			self.detect_kind(f)
		default:
			return f
		}
	}
	if self.kind == kind_archive || self.kind == kind_compressed {
		return failed(fmt.Errorf("it is compressed too many times"))
	}
	return f
}

func (self *input_options) list_archive(f *os.File) (*os.File, error) {
	var data io.ReaderAt
	var size int64
	path := ""
	r := unread_part(f)
	if r != nil {
		// it stays open, to read the files in it, until it is not used any more
		data, size = r, r.Size()
		if self.handling.other_volumes {
			path = f.Name()
		}
	} else {
		if err := self.ahead.read_all(f); err != nil {
			return nil, err
		}
		b := bytes.NewReader(self.ahead.data)
		data, size = b, b.Size()
	}
	listing := &archive_listing{archive: archive.New(data, size, archive.Detect(data, size), path)}
	ans, err := self.produce(listing.write_to)
	if err != nil {
		return nil, err
	}
	self.listing = listing
	if r == nil {
		// all of it was read into memory
		_ = f.Close()
	}
	return ans, nil
}

func (self *input_options) decompress(f *os.File) (*os.File, error) {
	var in io.Reader
	var t archive.Type
	if r := unread_part(f); r != nil {
		in, t = r, archive.Detect(r, r.Size())
		self.is_file = true
	} else {
		in = input_reader{f, self.ahead}
		t, _ = archive.DetectStart(self.ahead.data, self.ahead.complete)
	}
	if h := self.highlight; h != nil {
		named := *h
		named.is_named = h.is_named || self.is_file
		switch ext := filepath.Ext(h.path); strings.ToLower(ext) {
		case ".gz", ".bz2", ".xz", ".zst":
			named.path = strings.TrimSuffix(h.path, ext)
		}
		self.highlight = &named
	}
	return self.produce(func(w io.Writer) error {
		defer f.Close()
		r, err := archive.Decompress(in, t.Compression)
		if err != nil {
			return err
		}
		defer r.Close()
		_, err = io.Copy(w, r)
		return err
	})
}

// Open the file of the URL, if it is one of the listing of an archive, which
// must be the document shown, as any text can have such URLs, returning
// whether it is, and the message to show. The file is added after that of the archive.
func (self *app) open_archive_entry(url string) (opened bool, msg string, err error) {
	d := self.document
	if d.filter != nil {
		d = d.filter.base
	}
	listing := d.listing.Load()
	num, is_entry := strings.CutPrefix(url, archive_entry_scheme)
	if listing == nil || !is_entry {
		return false, "", nil
	}
	number, err := strconv.Atoi(num)
	if err != nil {
		return true, "", err
	}
	e, found := listing.entry(number)
	if !found {
		return true, "", fmt.Errorf("No such file in the archive")
	}
	name := archive.DisplayName(e.Name)
	if e.Encrypted {
		return true, "", fmt.Errorf("%s is encrypted", name)
	}
	fl := &self.files
	if len(fl.files) == 0 {
		// so that it can be gone back to
		fl.files, fl.current = []*shown_file{{path: d.name, doc: d, is_stdin: true}}, 0
	}
	parent := fl.files[fl.current]
	entry := &archive_entry{parent: parent, listing: listing, number: number, name: name}
	self.message = ""
	if i := slices.IndexFunc(fl.files, func(f *shown_file) bool {
		return f.entry != nil && f.entry.listing == listing && f.entry.number == number
	}); i > -1 {
		err = self.show_file(i)
	} else {
		err = self.add_file(&shown_file{path: parent.path + "::" + name, entry: entry})
	}
	return true, self.message, err
}

// Go back from a file in an archive to the listing of the archive, and, with a
// count, from that to the one it is in, returning whether a file in an archive is shown
func (self *app) back_to_archive(count int) (bool, error) {
	fl := &self.files
	at := fl.current
	for range max(1, count) {
		if at < 0 || at >= len(fl.files) || fl.files[at].entry == nil {
			break
		}
		at = slices.Index(fl.files, fl.files[at].entry.parent)
	}
	if at < 0 || at == fl.current {
		return false, nil
	}
	return true, self.show_file(at)
}

// Whether the cursor of cursor mode is on a file in the listing of an archive
func (self *app) listing_link_at_cursor() bool {
	return self.src.PrivateLinks() && self.link_at(self.visual.x, self.visual.y).url != ""
}
