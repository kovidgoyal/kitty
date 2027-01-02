// License: GPLv3 Copyright: 2027, Kovid Goyal, <kovid at kovidgoyal.net>

// Package archive lists and reads the files in archives, without extracting
// them, and decompresses compressed files. What a file is, is detected from
// its data, not its name.
package archive

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/klauspost/compress/zip"
	"github.com/nwaples/rardecode/v2"

	"github.com/kovidgoyal/kitty/tools/utils"
)

var _ = fmt.Print

// A file, or other thing, such as a folder, in an archive
type Entry struct {
	// As it is in the archive, so not trusted, see DisplayName()
	Name string
	Mode fs.FileMode
	// What the entry is a link to, if it is one and that is known
	LinkTarget string
	// Whether the entry has the same data as the file LinkTarget that is before it in the archive
	IsHardLink bool
	Encrypted  bool
}

// Whether the entry has data that can be read, see Archive.Open()
func (self Entry) IsFile() bool { return self.IsHardLink || self.Mode.IsRegular() }

// The name on a single line, without control codes, as hex if it is not valid UTF-8
func DisplayName(name string) string {
	if utf8.ValidString(name) && !strings.ContainsRune(name, utf8.RuneError) {
		return utils.SanitizeName(name)
	}
	return fmt.Sprintf("%X", name)
}

// The most entries that are listed, as all of them are kept in memory, and a
// small compressed archive can have a huge number of them
var max_entries = 1 << 20

var ErrEncrypted = errors.New("it is encrypted")
var ErrChanged = errors.New("the archive has changed since it was listed")

// An archive. Its methods can be used by more than one goroutine at once.
type Archive struct {
	data io.ReaderAt
	size int64
	kind Type
	path string
	zip  func() (*zip.Reader, error)
	// The entries of a RAR archive, see rar.go
	rar func() ([]*rardecode.File, error)
}

// The archive in the data of the size, whose type is from Detect() or
// DetectStart(). The path of the file with the data is needed only to read
// RAR archives that are split into more than one file, and can be empty.
func New(data io.ReaderAt, size int64, kind Type, path string) *Archive {
	ans := &Archive{data: data, size: size, kind: kind, path: path}
	ans.zip = sync.OnceValues(func() (*zip.Reader, error) {
		r, err := zip.NewReader(data, size)
		if errors.Is(err, zip.ErrInsecurePath) {
			// nothing is extracted, so names do not matter
			err = nil
		}
		return r, err
	})
	ans.rar = sync.OnceValues(ans.list_rar)
	return ans
}

// Goes through the entries of an archive, reading reads the data of the last one
type walker interface {
	io.ReadCloser
	// io.EOF after the last entry
	next() (Entry, error)
}

type tar_walker struct {
	*tar.Reader
	io.Closer
}

func (self tar_walker) next() (ans Entry, err error) {
	h, err := self.Next()
	if err != nil {
		return
	}
	ans = Entry{Name: h.Name, Mode: h.FileInfo().Mode(), LinkTarget: h.Linkname, IsHardLink: h.Typeflag == tar.TypeLink}
	return
}

// Reads r until the context is cancelled, or there is no more left to read, if left is not negative
type limited_reader struct {
	io.Reader
	ctx  context.Context
	left int64
	size int64
}

func (self *limited_reader) Read(buf []byte) (n int, err error) {
	if err = self.ctx.Err(); err != nil {
		return 0, err
	}
	if self.left < 0 {
		return self.Reader.Read(buf)
	}
	if self.left == 0 && len(buf) > 0 {
		return 0, fmt.Errorf("only the first %d MiB of it were read", self.size>>20)
	}
	n, err = self.Reader.Read(buf[:min(int64(len(buf)), self.left)])
	self.left -= int64(n)
	return
}

// Go through the entries, until the context is cancelled, decompressing no
// more than max_unpacked bytes, if it is not zero, to find them
func (self *Archive) walk(ctx context.Context, max_unpacked int64) (walker, error) {
	switch self.kind.Container {
	case Tar:
		data := io.NewSectionReader(self.data, 0, self.size)
		if self.kind.Compression == Uncompressed {
			// which seeks over the data of the entries
			return tar_walker{tar.NewReader(data), io.NopCloser(nil)}, nil
		}
		// what is read is also checked, as it can decompress to nothing
		r, err := Decompress(&limited_reader{Reader: data, ctx: ctx, left: -1}, self.kind.Compression)
		if err != nil {
			return nil, err
		}
		left := max_unpacked
		if left <= 0 {
			left = -1
		}
		return tar_walker{tar.NewReader(&limited_reader{Reader: r, ctx: ctx, left: left, size: max_unpacked}), r}, nil
	case Rar:
		return self.walk_rar(ctx, max_rar_dictionary_size)
	}
	return nil, fmt.Errorf("not an archive")
}

// Call add with each entry, in order, as soon as it is found, until it returns
// false, or the context is cancelled. The entries before the place where the
// archive is corrupt are found. No more than max_unpacked bytes are
// decompressed to find them, if it is not zero, after which there is an error,
// as there is if there are too many entries.
func (self *Archive) List(ctx context.Context, max_unpacked int64, add func(Entry) bool) error {
	num := 0
	// returns whether to go on, and the error, if not
	found := func(e Entry) (bool, error) {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		if num >= max_entries {
			return false, fmt.Errorf("only the first %d files in it are listed", max_entries)
		}
		num++
		return add(e), nil
	}
	switch self.kind.Container {
	case Zip:
		r, err := self.zip()
		if err != nil {
			return err
		}
		for _, f := range r.File {
			if more, err := found(zip_entry(f)); !more {
				return err
			}
		}
		return nil
	case Rar:
		files, lerr := self.rar()
		if lerr != nil {
			return self.list_corrupt_rar(ctx, lerr, found)
		}
		for _, f := range files {
			if more, err := found(rar_entry(&f.FileHeader)); !more {
				return err
			}
		}
		return nil
	}
	w, err := self.walk(ctx, max_unpacked)
	if err != nil {
		return err
	}
	defer w.Close()
	return list_walker(w, found)
}

func list_walker(w walker, found func(Entry) (bool, error)) error {
	for {
		e, err := w.next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if more, err := found(e); !more {
			return err
		}
	}
}

func zip_entry(f *zip.File) Entry {
	return Entry{Name: f.Name, Mode: f.Mode(), Encrypted: f.Flags&1 != 0}
}

// Read the data of the entry with the number, counting from zero in the order
// of List(), and the name, until the context is cancelled. Archives other than
// zip ones, and RAR ones that are not solid, cannot go directly to it, all that is
// before it is read, and decompressed, first.
func (self *Archive) Open(ctx context.Context, number int, name string) (io.ReadCloser, error) {
	if number < 0 {
		return nil, fs.ErrNotExist
	}
	switch self.kind.Container {
	case Zip:
		r, err := self.zip()
		if err != nil {
			return nil, err
		}
		if number >= len(r.File) {
			return nil, fs.ErrNotExist
		}
		f := r.File[number]
		if f.Name != name {
			return nil, ErrChanged
		}
		if zip_entry(f).Encrypted {
			return nil, ErrEncrypted
		}
		return f.Open()
	case Rar:
		if files, err := self.rar(); err == nil {
			if number >= len(files) {
				return nil, fs.ErrNotExist
			}
			f := files[number]
			if f.Name != name {
				return nil, ErrChanged
			}
			if f.Encrypted {
				return nil, ErrEncrypted
			}
			if !f.Solid {
				return f.Open()
			}
		}
	}
	w, err := self.walk(ctx, 0)
	if err != nil {
		return nil, err
	}
	// The numbers of the entries with the data of the names, which are not
	// links themselves, so that a chain of links is not followed one by one
	targets := make(map[string]int)
	for i := 0; ; i++ {
		if err = ctx.Err(); err != nil {
			break
		}
		var e Entry
		if e, err = w.next(); err != nil {
			if errors.Is(err, io.EOF) {
				err = fs.ErrNotExist
			}
			break
		}
		target, has_target := i, true
		if e.IsHardLink {
			target, has_target = targets[e.LinkTarget]
		}
		if i < number {
			if has_target {
				targets[e.Name] = target
			} else {
				delete(targets, e.Name)
			}
			continue
		}
		switch {
		case e.Name != name:
			err = ErrChanged
		case e.Encrypted:
			err = ErrEncrypted
		case !has_target:
			err = fmt.Errorf("the file it is a link to, %s, is not in the archive", DisplayName(e.LinkTarget))
		case e.IsHardLink:
			w.Close()
			return self.open_target(ctx, target)
		default:
			return w, nil
		}
		break
	}
	w.Close()
	return nil, err
}

// Read the data of the entry of a tar archive with the number, which is not a hard link
func (self *Archive) open_target(ctx context.Context, number int) (io.ReadCloser, error) {
	w, err := self.walk(ctx, 0)
	if err != nil {
		return nil, err
	}
	for i := 0; ; i++ {
		e, err := w.next()
		if err == nil && i < number {
			continue
		}
		if err == nil && e.IsHardLink || errors.Is(err, io.EOF) {
			err = ErrChanged
		}
		if err != nil {
			w.Close()
			return nil, err
		}
		return w, nil
	}
}

const tar_block_size = 512

// Whether the block is the header of an entry of a tar archive, which has a checksum
func is_tar_header(block []byte) bool {
	const start, end = 148, 156
	if len(block) < tar_block_size || block[0] == 0 {
		return false
	}
	expected, digits := int64(0), bytes.Trim(block[start:end], " \x00")
	if len(digits) == 0 {
		return false
	}
	for _, ch := range digits {
		if ch < '0' || ch > '7' {
			return false
		}
		expected = expected*8 + int64(ch-'0')
	}
	// some old programs summed signed bytes
	var unsigned, signed int64
	for i, ch := range block[:tar_block_size] {
		if i >= start && i < end {
			ch = ' '
		}
		unsigned += int64(ch)
		signed += int64(int8(ch))
	}
	return expected == unsigned || expected == signed
}
