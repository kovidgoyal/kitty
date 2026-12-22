// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

//go:build !linux

package domain

import "os"

func create_state_file() (*os.File, error) { return create_unlinked_state_file() }
