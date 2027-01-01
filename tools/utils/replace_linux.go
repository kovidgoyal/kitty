// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package utils

import (
	"errors"
	"os"
	"strings"

	"golang.org/x/sys/unix"
)

// preserved_by_replacing reports whether replacing existing with staged, a
// new file in the same directory, preserves its file attributes (as set by
// chattr), extended attributes, which include POSIX ACLs, and SELinux label.
// staged must not have extended attributes either, as an ACL inherited from the
// directory can grant access that existing does not.
func preserved_by_replacing(existing, staged *os.File) (bool, error) {
	ea, err := file_attributes(existing)
	if err != nil {
		return false, err
	}
	sa, err := file_attributes(staged)
	if err != nil || ea != sa {
		return false, err
	}
	for _, f := range []*os.File{existing, staged} {
		if x, err := has_xattrs(f); x || err != nil {
			return false, err
		}
	}
	el, err := selinux_label(existing)
	if err != nil {
		return false, err
	}
	sl, err := selinux_label(staged)
	return err == nil && same_selinux_access(el, sl), err
}

func selinux_label(f *os.File) (string, error) {
	buf := make([]byte, 4096)
	n, err := unix.Fgetxattr(int(f.Fd()), "security.selinux", buf)
	if err != nil {
		if errors.Is(err, unix.ENODATA) || errors.Is(err, unix.ENOTSUP) {
			err = nil
		}
		return "", err
	}
	return string(buf[:n]), nil
}

// same_selinux_access compares two labels of the form user:role:type:level,
// ignoring the user. It records who created the file, so often differs for a
// new file, without changing which programs can access it under usual policies.
func same_selinux_access(a, b string) bool {
	_, a, _ = strings.Cut(a, ":")
	_, b, _ = strings.Cut(b, ":")
	return a == b
}

func file_attributes(f *os.File) (uint32, error) {
	ans, err := unix.IoctlGetUint32(int(f.Fd()), unix.FS_IOC_GETFLAGS)
	if errors.Is(err, unix.ENOTTY) || errors.Is(err, unix.ENOTSUP) {
		// The filesystem does not support file attributes.
		return 0, nil
	}
	return ans, err
}

// has_xattrs reports whether the file has extended attributes, other than the
// SELinux label, which is compared separately.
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
