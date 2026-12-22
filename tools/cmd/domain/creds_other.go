// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

//go:build !linux && !darwin

package domain

import "errors"

func peer_uid(fd int) (int, error) {
	return -1, errors.New("Checking the user of a peer is not supported on this platform")
}
