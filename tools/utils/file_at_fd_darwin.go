package utils

import (
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

var _ = fmt.Print

func mknodAt(parent *os.File, name string, mode uint32, dev uint64) (err error) {
	path := filepath.Join(parent.Name(), name)
	for {
		if err = unix.Mknod(path, mode, int(dev)); err != unix.EINTR {
			break
		}
	}
	return
}

func readLinkAt(parent *os.File, name string, buf []byte) (n int, err error) {
	for {
		if n, err = unix.Readlinkat(int(parent.Fd()), name, buf[:]); err != unix.EINTR {
			break
		}
	}
	return
}

func renameNoReplaceAt(old_dirfd int, old_name string, new_dirfd int, new_name string) error {
	return unix.RenameatxNp(old_dirfd, old_name, new_dirfd, new_name, unix.RENAME_EXCL)
}
