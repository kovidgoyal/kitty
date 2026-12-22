// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package domain

import (
	"os"

	"golang.org/x/sys/unix"
)

// A file with no name. It is in memory, as the environment of programs can contain secrets.
func create_state_file() (*os.File, error) {
	fd, err := unix.MemfdCreate("kitty-domain", unix.MFD_CLOEXEC)
	if err != nil {
		return create_unlinked_state_file()
	}
	return os.NewFile(uintptr(fd), "kitty-domain"), nil
}
