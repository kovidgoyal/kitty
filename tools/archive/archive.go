// License: GPLv3 Copyright: 2027, Kovid Goyal, <kovid at kovidgoyal.net>

// Package archive lists and reads the files in archives, without extracting
// them, and decompresses compressed files. What a file is, is detected from
// its data, not its name.
package archive

import (
	"archive/tar"
	"bytes"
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

// The largest dictionary of a RAR archive, as it is kept in memory
const max_rar_dictionary_size = 1 << 30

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

// An archive. Its methods can be used by more than one goroutine at once.
type Archive struct {
	data io.ReaderAt
	size int64
	kind Type
	path string
	zip  func() (*zip.Reader, error)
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

type rar_walker struct {
	*rardecode.Reader
	io.Closer
}

func (self rar_walker) next() (ans Entry, err error) {
	h, err := self.Next()
	if err != nil {
		return
	}
	ans = Entry{Name: h.Name, Mode: h.Mode(), LinkTarget: h.LinkTarget, Encrypted: h.Encrypted}
	if h.LinkType != 0 {
		// it has no data of its own
		ans.Mode |= fs.ModeIrregular
	}
	return
}

func (self *Archive) walk() (walker, error) {
	data := io.NewSectionReader(self.data, 0, self.size)
	switch self.kind.Container {
	case Tar:
		if self.kind.Compression == Uncompressed {
			// which seeks over the data of the entries
			return tar_walker{tar.NewReader(data), io.NopCloser(nil)}, nil
		}
		r, err := Decompress(data, self.kind.Compression)
		if err != nil {
			return nil, err
		}
		return tar_walker{tar.NewReader(r), r}, nil
	case Rar:
		opts := []rardecode.Option{rardecode.SkipCheck, rardecode.MaxDictionarySize(max_rar_dictionary_size)}
		if self.path != "" {
			r, err := rardecode.OpenReader(self.path, opts...)
			if err != nil {
				return nil, err
			}
			return rar_walker{&r.Reader, r}, nil
		}
		r, err := rardecode.NewReader(data, opts...)
		if err != nil {
			return nil, err
		}
		return rar_walker{r, io.NopCloser(nil)}, nil
	}
	return nil, fmt.Errorf("not an archive")
}

// Call add with each entry, in order, as soon as it is found, until it returns
// false. The entries before the place where the archive is corrupt are found.
func (self *Archive) List(add func(Entry) bool) error {
	if self.kind.Container == Zip {
		r, err := self.zip()
		if err != nil {
			return err
		}
		for _, f := range r.File {
			if !add(zip_entry(f)) {
				break
			}
		}
		return nil
	}
	w, err := self.walk()
	if err != nil {
		return err
	}
	defer w.Close()
	for {
		e, err := w.next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if !add(e) {
			return nil
		}
	}
}

func zip_entry(f *zip.File) Entry {
	return Entry{Name: f.Name, Mode: f.Mode(), Encrypted: f.Flags&1 != 0}
}

var ErrEncrypted = errors.New("it is encrypted")

// Read the data of the entry with the number, counting from zero in the order
// of List(). Only zip archives can go directly to it, in others all that is
// before it is read, and decompressed, first.
func (self *Archive) Open(number int) (io.ReadCloser, error) {
	if number < 0 {
		return nil, fs.ErrNotExist
	}
	if self.kind.Container == Zip {
		r, err := self.zip()
		if err != nil {
			return nil, err
		}
		if number >= len(r.File) {
			return nil, fs.ErrNotExist
		}
		if zip_entry(r.File[number]).Encrypted {
			return nil, ErrEncrypted
		}
		return r.File[number].Open()
	}
	w, err := self.walk()
	if err != nil {
		return nil, err
	}
	files := make(map[string]int)
	for i := 0; ; i++ {
		e, err := w.next()
		switch {
		case err == nil && i < number:
			files[e.Name] = i
			continue
		case errors.Is(err, io.EOF):
			err = fs.ErrNotExist
		case err != nil:
		case e.Encrypted:
			err = ErrEncrypted
		case e.IsHardLink:
			w.Close()
			if target, found := files[e.LinkTarget]; found {
				return self.Open(target)
			}
			return nil, fmt.Errorf("the file it is a link to, %s, is not in the archive", DisplayName(e.LinkTarget))
		default:
			return w, nil
		}
		w.Close()
		return nil, err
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
