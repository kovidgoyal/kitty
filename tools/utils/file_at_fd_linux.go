package utils

import (
	"golang.org/x/sys/unix"
)

func renameNoReplaceAt(old_dirfd int, old_name string, new_dirfd int, new_name string) error {
	return unix.Renameat2(old_dirfd, old_name, new_dirfd, new_name, unix.RENAME_NOREPLACE)
}
