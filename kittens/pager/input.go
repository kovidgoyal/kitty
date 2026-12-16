// License: GPLv3 Copyright: 2024, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"bytes"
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
var poll_interval = 250 * time.Millisecond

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

// How the input is read
type input_options struct {
	// Read a regular file forever, see read_input()
	follow bool
	// The text has the markers of launch --stdin-add-line-wrap-markers: every
	// row ends with a \r, followed by a \n only if the row is not continued by
	// the next one. Removing all \r leaves the rows that are continued joined.
	wrap_markers bool
	// Finds the lines of the rows of the input with wrap markers, as it is
	// read, nil for none, see row_locator
	rows *row_locator
	// The text of the input with its syntax highlighted, read from f, which
	// is used instead of the input if there is no error, nil for none, see
	// highlighted_text(). Only regular files are highlighted.
	highlight func(f *os.File) (string, error)
	// Called with the offset in f where reading it stopped, if f is a regular
	// file, so that it can be read again from there, nil for none, see follow.go
	stopped func(offset int64)
	// Whether to go on following f, at its end, nil to follow it forever, if follow is set
	keep_following func() bool
}

// Read the data of f into the source, calling grew after the source changed.
// Stops at the end of f, unless follow is set and f is a regular file, which is
// then read forever, starting again from its beginning if it is truncated.
// Closes f.
func read_input(f *os.File, src *Source, opts input_options, grew func()) (err error) {
	defer func() {
		if opts.stopped != nil {
			if st, serr := f.Stat(); serr == nil && st.Mode().IsRegular() {
				if pos, serr := f.Seek(0, io.SeekCurrent); serr == nil {
					opts.stopped(pos)
				}
			}
		}
		if cerr := f.Close(); cerr != nil && err == nil {
			err = cerr
		}
		if opts.rows != nil {
			opts.rows.finish()
		}
	}()
	follow := opts.follow
	if follow {
		st, err := f.Stat()
		if err != nil {
			return err
		}
		// a pipe or other stream has no more data after its end
		follow = st.Mode().IsRegular()
	}
	if opts.highlight != nil {
		st, err := f.Stat()
		if err != nil {
			return err
		}
		// a pipe or other stream cannot be read again, if it is not highlighted
		if st.Mode().IsRegular() {
			// an error means the file is not highlighted, as it is not
			// source code, too large, or has escape codes, so it is shown as is
			if text, herr := opts.highlight(f); herr == nil {
				src.Feed([]byte(text))
				grew()
				return nil
			}
			if _, err = f.Seek(0, io.SeekStart); err != nil {
				return err
			}
		}
	}
	buf := make([]byte, read_size)
	for {
		data, eof, rerr := read_some(f, buf, opts)
		if len(data) > 0 {
			src.Feed(data)
			grew()
		}
		switch {
		case rerr != nil:
			return rerr
		case !eof:
		case !follow, opts.keep_following != nil && !opts.keep_following():
			return nil
		default:
			truncated, err := was_truncated(f)
			if err != nil {
				return err
			}
			if truncated {
				if _, err = f.Seek(0, io.SeekStart); err != nil {
					return err
				}
				src.Clear()
				grew()
				continue
			}
			time.Sleep(poll_interval)
		}
	}
}

// Read some of f into buf, returning the data read, with the \r of wrap
// markers removed, see input_options, and whether f is at its end. Waits for
// f to be ready to read, if it was not, see wait_for_data().
func read_some(f *os.File, buf []byte, opts input_options) (data []byte, eof bool, err error) {
	n, err := f.Read(buf)
	data = buf[:max(0, n)]
	if opts.rows != nil {
		opts.rows.scan(data)
	}
	if opts.wrap_markers {
		data = bytes.ReplaceAll(data, []byte{'\r'}, nil)
	}
	switch {
	case err == nil, errors.Is(err, unix.EINTR):
		return data, false, nil
	case errors.Is(err, unix.EAGAIN):
		wait_for_data(f)
		return data, false, nil
	case errors.Is(err, io.EOF):
		return data, true, nil
	}
	return data, false, err
}

// Read f into the source until it ends, or has more than rows lines, returning
// whether it ended, see --quit-if-one-screen. The rest of f is read by
// read_input(), if it did not end.
func read_start(f *os.File, src *Source, opts input_options, rows int) (ended bool, err error) {
	buf := make([]byte, read_size)
	for {
		data, eof, err := read_some(f, buf, opts)
		if len(data) > 0 {
			src.Feed(data)
		}
		if err != nil || eof {
			return eof, err
		}
		if _, _, num_lines := src.State(); num_lines > rows {
			return false, nil
		}
	}
}
