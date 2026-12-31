// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

//go:build !linux

package utils

import (
	"os"
)

// preserved_by_replacing reports whether replacing existing with staged
// preserves its ACLs, extended attributes and file flags. On macOS and the
// BSDs, ACLs cannot be detected without cgo (macOS hides them from
// listxattr), so this is always false.
func preserved_by_replacing(existing, staged *os.File) (bool, error) {
	return false, nil
}
