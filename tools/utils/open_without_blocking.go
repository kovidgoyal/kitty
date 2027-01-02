// License: GPLv3 Copyright: 2027, Kovid Goyal, <kovid at kovidgoyal.net>

package utils

import (
	"fmt"
	"io/fs"
	"os"

	"golang.org/x/sys/unix"
)

var _ = fmt.Print

// Open the file for reading, returning its type, which is that of what was
// opened even if the file at the path is replaced. If it is a FIFO that has no
// writer this does not wait for one, in which case reading it gives EOF.
func OpenWithoutBlocking(path string) (f *os.File, mode fs.FileMode, err error) {
	if f, err = os.OpenFile(path, os.O_RDONLY|unix.O_NONBLOCK|unix.O_NOCTTY, 0); err != nil {
		return nil, 0, err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, 0, err
	}
	return f, st.Mode(), nil
}
