// License: GPLv3 Copyright: 2027, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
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
// the archive as the file after the archive, see files.go, as do folders, which
// are shown as a listing of only what is in them. Other compressed files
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

// A listing of the files in an archive, or in a folder, see folder.go
type file_listing struct {
	// nil for a folder
	archive *archive.Archive
	// The path of the folder, empty for an archive
	folder string
	lock   sync.Mutex
	// Those found so far
	entries []archive.Entry
	// Whether there are no more to find
	complete bool
	// Why there are entries that were not found, if so, once it is complete
	err error
	// Signalled when the above change, uses lock
	changed *sync.Cond
}

func new_file_listing(a *archive.Archive, folder string) *file_listing {
	ans := &file_listing{archive: a, folder: folder}
	ans.changed = sync.NewCond(&ans.lock)
	return ans
}

func (self *file_listing) entry(number int) (ans archive.Entry, found bool) {
	self.lock.Lock()
	defer self.lock.Unlock()
	if number < 0 || number >= len(self.entries) {
		return
	}
	return self.entries[number], true
}

// Add the entry, returning its number
func (self *file_listing) add(e archive.Entry) int {
	self.lock.Lock()
	defer self.lock.Unlock()
	self.entries = append(self.entries, e)
	self.changed.Broadcast()
	return len(self.entries) - 1
}

func (self *file_listing) set_complete(err error) {
	self.lock.Lock()
	defer self.lock.Unlock()
	self.complete, self.err = true, err
	self.changed.Broadcast()
}

// The entry with the number, waiting until it is found, false if there is
// none, or the context is cancelled, with the error, if not all were found
func (self *file_listing) wait_for_entry(ctx context.Context, number int) (ans archive.Entry, found bool, err error) {
	self.lock.Lock()
	defer self.lock.Unlock()
	for number >= len(self.entries) && !self.complete && ctx.Err() == nil {
		self.changed.Wait()
	}
	if number >= len(self.entries) {
		if err = ctx.Err(); err == nil {
			err = self.err
		}
		return
	}
	return self.entries[number], true, nil
}

// Write the line of an entry, a link to open it with, if it can be opened
func write_entry(w io.Writer, e archive.Entry, number int, can_open bool) error {
	line := archive.DisplayName(e.Name)
	if !e.IsFile() && e.Mode.IsDir() && !strings.HasSuffix(line, "/") {
		line += "/"
	}
	if can_open {
		line = fmt.Sprintf("\x1b]8;;%s%d\x1b\\%s\x1b]8;;\x1b\\", archive_entry_scheme, number, line)
	}
	if e.LinkTarget != "" {
		line += " -> " + archive.DisplayName(e.LinkTarget)
	}
	_, err := io.WriteString(w, line+"\n")
	return err
}

func write_archive_entry(w io.Writer, e archive.Entry, number int) error {
	return write_entry(w, e, number, e.IsFile() || e.Mode.IsDir())
}

// Write the lines of the entries of the archive as they are found
func (self *file_listing) write_archive(ctx context.Context, w io.Writer) (err error) {
	// what it is if finding the entries panics, see produce()
	result := fmt.Errorf("the archive is corrupt")
	defer func() { self.set_complete(result) }()
	lerr := self.archive.List(ctx, 0, func(e archive.Entry) bool {
		err = write_archive_entry(w, e, self.add(e))
		return err == nil
	})
	if err == nil {
		err = lerr
	}
	if result = err; errors.Is(err, context.Canceled) {
		result = fmt.Errorf("listing the archive was stopped, open it again")
	}
	return err
}

// Whether the name of an entry of an archive is that of something in the folder, at any depth
func is_in_archive_folder(name, folder string) bool {
	name, folder = path.Clean(name), path.Clean(folder)
	switch {
	case name == folder:
		return false
	case folder == ".":
		return true
	}
	return strings.HasPrefix(name, strings.TrimSuffix(folder, "/")+"/")
}

// Write the lines of the entries that are in the folder of the archive, with
// their numbers in the listing of all of it, which can still be read
func (self *file_listing) write_archive_folder(ctx context.Context, w io.Writer, folder string) error {
	defer context.AfterFunc(ctx, func() {
		self.lock.Lock()
		defer self.lock.Unlock()
		self.changed.Broadcast()
	})()
	for number := 0; ; number++ {
		e, found, err := self.wait_for_entry(ctx, number)
		if !found {
			return err
		}
		if is_in_archive_folder(e.Name, folder) {
			if err := write_archive_entry(w, e, number); err != nil {
				return err
			}
		}
	}
}

// A file or folder in an archive that is shown
type archive_entry struct {
	// That of all of the archive
	listing *file_listing
	number  int
	// As it is in the archive, and as it is shown
	raw_name, name string
	is_folder      bool
}

// Start unpacking the data of the file, or listing the folder, which is then
// to be read from what is returned, with the options
func (self *archive_entry) read(opts *input_options) (*os.File, error) {
	if self.is_folder {
		opts.kind, opts.fallback_kind, opts.listing = kind_text, kind_text, self.listing
		return opts.produce(func(ctx context.Context, w io.Writer) error {
			return self.listing.write_archive_folder(ctx, w, self.raw_name)
		})
	}
	opts.is_file = true
	return opts.produce(func(ctx context.Context, w io.Writer) error {
		r, err := self.listing.archive.Open(ctx, self.number, self.raw_name)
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
	ctx  context.Context
	w    io.Writer
	left int64
}

func (self *limited_writer) Write(data []byte) (n int, err error) {
	if err = self.ctx.Err(); err != nil {
		return 0, err
	}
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

// Call write in another goroutine, returning what its output
// can be read from, which ends when the context of the input is cancelled
func (self *input_options) produce(write func(context.Context, io.Writer) error) (*os.File, error) {
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	p := &producer{done: make(chan struct{})}
	self.producers = append(slices.Clone(self.producers), p)
	ctx := self.context()
	out := &limited_writer{ctx, w, max_unpacked_size}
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
		p.err = write(ctx, out)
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

// Reads until the context is cancelled, as what is read can decompress to nothing
type cancellable_reader struct {
	ctx context.Context
	r   io.Reader
}

func (self cancellable_reader) Read(buf []byte) (int, error) {
	if err := self.ctx.Err(); err != nil {
		return 0, err
	}
	return self.r.Read(buf)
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
	if self.kind == kind_unknown && !self.live && !self.wrap_markers && is_folder(f) {
		ans, err := self.list_folder(f)
		if err != nil {
			return failed(err)
		}
		return ans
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
	archive_path := ""
	r := unread_part(f)
	if r != nil {
		// it stays open, to read the files in it, until it is not used any more
		data, size = r, r.Size()
		if self.handling.other_files {
			archive_path = f.Name()
		}
	} else {
		if err := self.ahead.read_all(f); err != nil {
			return nil, err
		}
		b := bytes.NewReader(self.ahead.data)
		data, size = b, b.Size()
	}
	listing := new_file_listing(archive.New(data, size, archive.Detect(data, size), archive_path), "")
	ans, err := self.produce(listing.write_archive)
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
	return self.produce(func(ctx context.Context, w io.Writer) error {
		defer f.Close()
		r, err := archive.Decompress(cancellable_reader{ctx, in}, t.Compression)
		if err != nil {
			return err
		}
		defer r.Close()
		_, err = io.Copy(w, r)
		return err
	})
}

// Open the file or folder of the URL, if it is one of the listing of an archive
// or folder, which must be the document shown, as any text can have such URLs, returning
// whether it is, and the message to show. It is added after the file shown.
func (self *app) open_listed_file(url string) (opened bool, msg string, err error) {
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
		return true, "", fmt.Errorf("No such file in the listing")
	}
	var file *shown_file
	same := -1
	fl := &self.files
	if listing.archive == nil {
		if self.is_disabled(feature_examine) {
			return true, self.message, nil
		}
		if listing.folder == "" {
			return true, "", fmt.Errorf("The path of the folder is not known")
		}
		p := path_in_folder(listing.folder, e.Name)
		if err = check_can_open(p); err != nil {
			return true, "", err
		}
		file, same = &shown_file{path: p}, fl.index_of_path(p)
	} else {
		name := archive.DisplayName(e.Name)
		entry := &archive_entry{listing: listing, number: number, raw_name: e.Name, name: name, is_folder: !e.IsFile()}
		if e.IsFile() && e.Encrypted {
			return true, "", fmt.Errorf("%s is encrypted", name)
		}
		file = &shown_file{entry: entry}
		same = slices.IndexFunc(fl.files, func(f *shown_file) bool {
			return f.entry != nil && f.entry.listing == listing && f.entry.number == number
		})
	}
	if len(fl.files) == 0 {
		// so that it can be gone back to
		fl.files, fl.current = []*shown_file{{path: d.name, doc: d, is_stdin: true}}, 0
	}
	parent := fl.files[fl.current]
	self.message = ""
	if same > -1 {
		// go back to where it was opened from last
		fl.files[same].parent = parent
		return true, self.message, self.show_file(same)
	}
	file.parent = parent
	if file.entry != nil {
		// that of the archive, not of a folder in it
		of := parent
		for of.entry != nil && of.entry.listing == listing {
			of = of.parent
		}
		file.path = of.path + "::" + file.entry.name
	}
	err = self.add_file(file)
	return true, self.message, err
}

// Go back from a file opened from the listing of an archive or folder to the
// listing, and, with a count, from that to the one it was opened from, and so
// on, returning whether the file shown was opened from a listing. If not all
// of the file was read yet, reading it is stopped, and it is read again if it
// is opened again, as reading some files never ends.
func (self *app) back_to_listing(count int) (bool, error) {
	fl := &self.files
	at := fl.current
	for range max(1, count) {
		if at < 0 || at >= len(fl.files) || fl.files[at].parent == nil {
			break
		}
		at = slices.Index(fl.files, fl.files[at].parent)
	}
	if at < 0 || at == fl.current {
		return false, nil
	}
	file, unfinished := fl.files[fl.current], !self.following
	if err := self.show_file(at); err != nil {
		return true, err
	}
	if d := file.doc; unfinished && d != nil && !d.input_done.Load() {
		d.cancel()
		file.doc = nil
	}
	return true, nil
}

// Whether the cursor of cursor mode is on a file in the listing of an archive or folder
func (self *app) listing_link_at_cursor() bool {
	return self.src.PrivateLinks() && self.link_at(self.visual.x, self.visual.y).url != ""
}
