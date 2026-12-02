// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package remote_file

import (
	"errors"
	"os"
	"strings"

	"golang.org/x/sys/unix"
)

// preserved_by_replacing reports whether replacing existing with staged, a
// new file in the same directory, preserves its file attributes (as set by
// chattr) and extended attributes, which include POSIX ACLs.
func preserved_by_replacing(existing, staged *os.File) (bool, error) {
	ea, err := file_attributes(existing)
	if err != nil {
		return false, err
	}
	sa, err := file_attributes(staged)
	if err != nil || ea != sa {
		return false, err
	}
	x, err := has_xattrs(existing)
	return !x, err
}

func file_attributes(f *os.File) (uint32, error) {
	ans, err := unix.IoctlGetUint32(int(f.Fd()), unix.FS_IOC_GETFLAGS)
	if errors.Is(err, unix.ENOTTY) || errors.Is(err, unix.ENOTSUP) {
		// The filesystem does not support file attributes.
		return 0, nil
	}
	return ans, err
}

// has_xattrs reports whether the file has extended attributes. The SELinux
// label is ignored, as a new file in the same directory normally gets the
// same one.
func has_xattrs(f *os.File) (bool, error) {
	sz, err := unix.Flistxattr(int(f.Fd()), nil)
	if err != nil || sz == 0 {
		if errors.Is(err, unix.ENOTSUP) {
			err = nil
		}
		return false, err
	}
	buf := make([]byte, sz)
	if sz, err = unix.Flistxattr(int(f.Fd()), buf); err != nil {
		return false, err
	}
	for name := range strings.SplitSeq(string(buf[:sz]), "\x00") {
		if name != "" && name != "security.selinux" {
			return true, nil
		}
	}
	return false, nil
}
