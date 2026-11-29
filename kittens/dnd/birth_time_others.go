//go:build !linux && !darwin && !freebsd && !netbsd

package dnd

import (
	"os"
	"time"
)

// Return the birth time of the file at path, which must be the file
// described by info, or the zero time if it is unknown.
func birth_time(path string, info os.FileInfo) time.Time {
	return time.Time{}
}

// Like birth_time but with name relative to the directory parent, or to the
// working directory if parent is nil.
func birth_time_at(parent *os.File, name string, info os.FileInfo) time.Time {
	return time.Time{}
}
