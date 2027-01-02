// License: GPLv3 Copyright: 2027, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"context"
	"errors"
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
		err = not_openable(path)
	}
	return err
}

func not_openable(path string) error {
	return fmt.Errorf("%s is neither a file nor a folder", archive.DisplayName(path))
}

// The path of the folder, empty if it is not known
func path_of_folder(f *os.File) string {
	if f.Name() != os.Stdin.Name() {
		return f.Name()
	}
	// it has no path that can be used once it is closed, or in other processes
	path, err := os.Readlink(fmt.Sprintf("/proc/self/fd/%d", f.Fd()))
	if err != nil {
		// not on Linux
		return ""
	}
	st, err := f.Stat()
	if err != nil {
		return ""
	}
	if pst, err := os.Stat(path); err != nil || !os.SameFile(st, pst) {
		// it was removed or is not accessible
		return ""
	}
	return path
}

// How many of the things in a folder are read at a time, and the most that are, as they are kept in memory
const folder_batch_size = 4096

var max_folder_entries = 1 << 20

// Read what is in the folder, returning what could be read even if there is an error
func read_folder(ctx context.Context, f *os.File) (ans []fs.DirEntry, err error) {
	for {
		if err = ctx.Err(); err != nil {
			return
		}
		if len(ans) >= max_folder_entries {
			// there can be none after them, which does not matter
			return ans, fmt.Errorf("only %d of the files in the folder are listed", len(ans))
		}
		items, err := f.ReadDir(min(folder_batch_size, max_folder_entries-len(ans)))
		ans = append(ans, items...)
		if errors.Is(err, io.EOF) {
			return ans, nil
		}
		if err != nil {
			return ans, err
		}
	}
}

// Write the lines of what is in the folder, sorted by name, ignoring case.
// Symbolic links are followed, to find out if they can be opened, only if follow is set.
func (self *file_listing) write_folder(ctx context.Context, w io.Writer, f *os.File, follow bool) error {
	items, rerr := read_folder(ctx, f)
	defer func() { self.set_complete(rerr) }()
	slices.SortFunc(items, func(a, b fs.DirEntry) int {
		if c := strings.Compare(strings.ToLower(a.Name()), strings.ToLower(b.Name())); c != 0 {
			return c
		}
		return strings.Compare(a.Name(), b.Name())
	})
	for _, item := range items {
		if err := ctx.Err(); err != nil {
			return err
		}
		e := archive.Entry{Name: item.Name(), Mode: item.Type()}
		can_open := can_open_type(e.Mode)
		if e.Mode&fs.ModeSymlink != 0 {
			// a link that cannot be read or followed is listed, but not opened
			if self.folder != "" {
				path := path_in_folder(self.folder, e.Name)
				if target, err := os.Readlink(path); err == nil {
					e.LinkTarget = target
				}
				can_open = follow && check_can_open(path) == nil
			}
		}
		can_open = can_open && self.folder != ""
		if err := write_entry(w, e, self.add(e), can_open); err != nil {
			return err
		}
	}
	return rerr
}

// Replace f, a folder, by its listing
func (self *input_options) list_folder(f *os.File) (*os.File, error) {
	listing := new_file_listing(nil, path_of_folder(f))
	ans, err := self.produce(func(ctx context.Context, w io.Writer) error {
		defer f.Close()
		return listing.write_folder(ctx, w, f, self.handling.other_files)
	})
	if err != nil {
		return nil, err
	}
	self.listing = listing
	self.kind, self.fallback_kind, self.highlight = kind_text, kind_text, nil
	return ans, nil
}
