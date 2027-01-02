// License: GPLv3 Copyright: 2027, Kovid Goyal, <kovid at kovidgoyal.net>

package archive

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"

	"github.com/nwaples/rardecode/v2"

	"github.com/kovidgoyal/kitty/tools/utils"
)

var _ = fmt.Print

// The largest dictionary of a file in a RAR archive that is read, as it is kept in memory
const max_rar_dictionary_size = 1 << 30

// The same for listing an archive that is corrupt, see list_corrupt_rar()
const max_corrupt_rar_dictionary_size = 64 << 20

// The files a RAR archive is read from. The first is its data, so that it is
// what was listed even if there is another file at its path now.
type rar_volumes struct {
	archive *Archive
	ctx     context.Context
	name    string
}

type rar_volume struct {
	*io.SectionReader
	ctx  context.Context
	name string
}

func (self rar_volume) Read(buf []byte) (int, error) {
	if err := self.ctx.Err(); err != nil {
		return 0, err
	}
	return self.SectionReader.Read(buf)
}

func (self rar_volume) Close() error { return nil }
func (self rar_volume) Stat() (fs.FileInfo, error) {
	return nil, &fs.PathError{Op: "stat", Path: self.name, Err: fs.ErrInvalid}
}

func (self rar_volumes) Open(name string) (fs.File, error) {
	if name == self.name {
		return rar_volume{io.NewSectionReader(self.archive.data, 0, self.archive.size), self.ctx, name}, nil
	}
	if self.archive.path == "" {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}
	// opening something such as a FIFO can wait forever
	f, mode, err := utils.OpenWithoutBlocking(name)
	if err != nil {
		return nil, err
	}
	if !mode.IsRegular() {
		f.Close()
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}
	return f, nil
}

// The name to open the archive with, and the options to do it with
func (self *Archive) rar_options(ctx context.Context, max_dictionary_size int64) (string, []rardecode.Option) {
	name := "archive.rar"
	if self.path != "" {
		// as it is joined again from its folder and name
		dir, file := filepath.Split(self.path)
		name = dir + file
	}
	return name, []rardecode.Option{
		rardecode.SkipCheck, rardecode.MaxDictionarySize(max_dictionary_size),
		rardecode.FileSystem(rar_volumes{archive: self, ctx: ctx, name: name})}
}

type rar_walker struct{ *rardecode.ReadCloser }

func (self rar_walker) next() (ans Entry, err error) {
	h, err := self.Next()
	if err != nil {
		return
	}
	return rar_entry(h), nil
}

func rar_entry(h *rardecode.FileHeader) (ans Entry) {
	ans = Entry{Name: h.Name, Mode: h.Mode(), LinkTarget: h.LinkTarget, Encrypted: h.Encrypted}
	if h.LinkType != 0 {
		// it has no data of its own
		ans.Mode |= fs.ModeIrregular
	}
	return
}

// Going to an entry allocates its dictionary, and clears it, even if its data
// is not read, so this is only for reading the data of an entry whose data
// depends on that of those before it, and for corrupt archives
func (self *Archive) walk_rar(ctx context.Context, max_dictionary_size int64) (walker, error) {
	name, opts := self.rar_options(ctx, max_dictionary_size)
	r, err := rardecode.OpenReader(name, opts...)
	if err != nil {
		return nil, err
	}
	return rar_walker{r}, nil
}

// The entries, reading only their headers. They are kept, for reading the data of more than one.
func (self *Archive) list_rar() ([]*rardecode.File, error) {
	name, opts := self.rar_options(context.Background(), max_rar_dictionary_size)
	return rardecode.List(name, opts...)
}

// Find the entries before the place where the archive is corrupt, as
// list_rar() finds none because of the error lerr
func (self *Archive) list_corrupt_rar(ctx context.Context, lerr error, found func(Entry) (bool, error)) error {
	w, err := self.walk_rar(ctx, max_corrupt_rar_dictionary_size)
	if err != nil {
		return lerr
	}
	defer w.Close()
	stopped := false
	err = list_walker(w, func(e Entry) (bool, error) {
		more, err := found(e)
		stopped = !more
		return more, err
	})
	if stopped {
		return err
	}
	return lerr
}
