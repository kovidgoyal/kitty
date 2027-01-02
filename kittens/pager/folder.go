// License: GPLv3 Copyright: 2027, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"slices"
	"strings"

	"github.com/kovidgoyal/kitty/tools/archive"
)

var _ = fmt.Print

// Folders are shown as a listing of what is directly in them, as archives are,
// see archive.go. What is opened from it is a file with a path, as if it was given.

func is_folder(f *os.File) bool {
	st, err := f.Stat()
	return err == nil && st.IsDir()
}

// The path of what has the name in the folder. It is not cleaned, as that
// changes its meaning when .. follows a symlink.
func path_in_folder(folder, name string) string {
	return strings.TrimSuffix(folder, "/") + "/" + name
}

// Whether files of the type are opened from a listing. Opening others, such as
// FIFOs, can wait forever, or have side effects.
func can_open_type(mode fs.FileMode) bool { return mode.IsRegular() || mode.IsDir() }

// An error if the path is not that of something that can be opened from a
// listing, as it can have changed since it was listed
func check_can_open(path string) error {
	st, err := os.Stat(path)
	if err == nil && !can_open_type(st.Mode()) {
		err = fmt.Errorf("%s is neither a file nor a folder", archive.DisplayName(path))
	}
	return err
}

// Write the lines of what is in the folder, sorted by name, ignoring case
func (self *file_listing) write_folder(w io.Writer, f *os.File) error {
	defer self.set_complete()
	// those that could be read are returned even if there is an error
	items, rerr := f.ReadDir(-1)
	slices.SortFunc(items, func(a, b fs.DirEntry) int {
		if c := strings.Compare(strings.ToLower(a.Name()), strings.ToLower(b.Name())); c != 0 {
			return c
		}
		return strings.Compare(a.Name(), b.Name())
	})
	for _, item := range items {
		e := archive.Entry{Name: item.Name(), Mode: item.Type()}
		can_open := can_open_type(e.Mode)
		if e.Mode&fs.ModeSymlink != 0 {
			path := path_in_folder(self.folder, e.Name)
			// a link that cannot be read or followed is listed, but not opened
			if target, err := os.Readlink(path); err == nil {
				e.LinkTarget = target
			}
			can_open = check_can_open(path) == nil
		}
		if err := write_entry(w, e, self.add(e), can_open); err != nil {
			return err
		}
	}
	return rerr
}

// Replace f, a folder, by its listing
func (self *input_options) list_folder(f *os.File) (*os.File, error) {
	listing := new_file_listing(nil, f.Name())
	ans, err := self.produce(func(_ context.Context, w io.Writer) error {
		defer f.Close()
		return listing.write_folder(w, f)
	})
	if err != nil {
		return nil, err
	}
	self.listing = listing
	self.kind, self.fallback_kind, self.highlight = kind_text, kind_text, nil
	return ans, nil
}
