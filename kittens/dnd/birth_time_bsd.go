//go:build darwin || freebsd || netbsd

package dnd

import (
	"os"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// Return the birth time of the file at path, which must be the file
// described by info, or the zero time if it is unknown.
func birth_time(path string, info os.FileInfo) time.Time {
	return birth_time_at(nil, path, info)
}

// Like birth_time but with name relative to the directory parent, or to the
// working directory if parent is nil.
func birth_time_at(parent *os.File, name string, info os.FileInfo) time.Time {
	switch st := info.Sys().(type) {
	case *syscall.Stat_t:
		return time.Unix(st.Birthtimespec.Unix())
	case *unix.Stat_t:
		return time.Unix(st.Btim.Unix())
	}
	return time.Time{}
}
