// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

//go:build !linux && !darwin

package tty

import (
	"errors"
	"os"
)

// OpenPty opens a pty, returning the file descriptor of the master and the slave
func OpenPty() (master int, slave *os.File, err error) {
	return -1, nil, errors.New("Opening a pty is not supported on this platform")
}
