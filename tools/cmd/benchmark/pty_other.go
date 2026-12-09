// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

//go:build !linux && !darwin

package benchmark

import (
	"errors"
	"os"
)

func open_pty() (master int, slave *os.File, err error) {
	return -1, nil, errors.New("Benchmarking through a pty is not supported on this platform")
}
