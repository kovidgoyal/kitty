//go:build !linux && !darwin

package utils

import (
	"golang.org/x/sys/unix"
)

func renameNoReplaceAt(old_dirfd int, old_name string, new_dirfd int, new_name string) error {
	return unix.ENOTSUP
}
