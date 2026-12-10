// License: GPLv3 Copyright: 2024, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"golang.org/x/sys/unix"
)

var _ = fmt.Print

const read_size = 1 << 16

// How often to look for more data in a file that is followed, and the longest
// wait for a file that is not ready to be read
const poll_interval = 250 * time.Millisecond

// Wait until f can be read, or for poll_interval. The wait is only so that
// the CPU is not used while there is no data, so errors are not returned, but
// still wait so that they do not cause a busy loop.
func wait_for_data(f *os.File) {
	// not f.Fd(), as that changes f to blocking mode
	rc, err := f.SyscallConn()
	if err == nil {
		cerr := rc.Control(func(fd uintptr) {
			_, err = unix.Poll([]unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}, int(poll_interval/time.Millisecond))
		})
		if cerr != nil {
			err = cerr
		}
	}
	if err != nil && !errors.Is(err, unix.EINTR) {
		time.Sleep(poll_interval)
	}
}

// Whether the regular file f is now shorter than what was read of it. The size
// of a file that is not a regular file has no meaning.
func was_truncated(f *os.File) (bool, error) {
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return false, err
	}
	pos, err := f.Seek(0, io.SeekCurrent)
	if err != nil {
		return false, err
	}
	return st.Size() < pos, nil
}

// Read the data of f into the store, calling grew after the store changed.
// Stops at the end of f, unless follow is set and f is a regular file, which is
// then read forever, starting again from its beginning if it is truncated.
// Closes f.
func read_input(f *os.File, store *Store, follow bool, grew func()) (err error) {
	defer func() {
		if cerr := f.Close(); cerr != nil && err == nil {
			err = cerr
		}
	}()
	if follow {
		st, err := f.Stat()
		if err != nil {
			return err
		}
		// a pipe or other stream has no more data after its end
		follow = st.Mode().IsRegular()
	}
	buf := make([]byte, read_size)
	for {
		n, rerr := f.Read(buf)
		if n > 0 {
			store.Feed(buf[:n])
			grew()
		}
		switch {
		case rerr == nil, errors.Is(rerr, unix.EINTR):
		case errors.Is(rerr, unix.EAGAIN):
			wait_for_data(f)
		case errors.Is(rerr, io.EOF):
			if !follow {
				return nil
			}
			truncated, err := was_truncated(f)
			if err != nil {
				return err
			}
			if truncated {
				if _, err = f.Seek(0, io.SeekStart); err != nil {
					return err
				}
				if err = store.Clear(); err != nil {
					return err
				}
				grew()
				continue
			}
			time.Sleep(poll_interval)
		default:
			return rerr
		}
	}
}
