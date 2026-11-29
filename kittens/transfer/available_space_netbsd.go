// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package transfer

import (
	"golang.org/x/sys/unix"
)

// The number of bytes available to unprivileged users on the filesystem containing path
func available_space(path string) (uint64, error) {
	var s unix.Statvfs_t
	if err := unix.Statvfs(path, &s); err != nil {
		return 0, err
	}
	return s.Bavail * s.Frsize, nil
}
