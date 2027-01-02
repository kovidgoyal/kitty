// License: GPLv3 Copyright: 2024, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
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
	if _, err := poll_for_data(f, poll_interval); err != nil && !errors.Is(err, unix.EINTR) {
		time.Sleep(poll_interval)
	}
}

// Wait until f can be read, or is at its end, returning whether it is, for at most the timeout
func poll_for_data(f *os.File, timeout time.Duration) (ready bool, err error) {
	// not f.Fd(), as that changes f to blocking mode
	rc, err := f.SyscallConn()
	if err != nil {
		return false, err
	}
	n := 0
	cerr := rc.Control(func(fd uintptr) {
		// rounded up so that it does not become zero, which does not wait
		n, err = unix.Poll([]unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}, int((timeout+time.Millisecond-1)/time.Millisecond))
	})
	if cerr != nil {
		err = cerr
	}
	return n > 0, err
}

// If f is a FIFO, wait until it was opened for writing, as it can be opened
// before that, see utils.OpenWithoutBlocking(), or the context is cancelled
func wait_for_writer(f *os.File, ctx context.Context) {
	if st, err := f.Stat(); err != nil || st.Mode()&fs.ModeNamedPipe == 0 {
		return
	}
	for ctx.Err() == nil {
		// until then there is nothing to poll for, not even that it is at its end
		if ready, err := poll_for_data(f, poll_interval); ready || (err != nil && !errors.Is(err, unix.EINTR)) {
			// an error is reported when it is read
			return
		}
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
	// Reading it ends when this is cancelled, nil to never, see context()
	ctx context.Context
	// Read a regular file forever, see read_input()
	follow bool
	// The text has the markers of launch --stdin-add-line-wrap-markers: every
	// row ends with a \r, followed by a \n only if the row is not continued by
	// the next one. Removing all \r leaves the rows that are continued joined.
	wrap_markers bool
	// Finds the lines of the rows of the input with wrap markers, as it is
	// read, nil for none, see row_locator
	rows *row_locator
	// How to highlight the syntax of the input, once all of it is read,
	// nil to not, see app.highlight_input(). Unused by read_input().
	highlight *highlight_spec
	// What to show the input as, see file_kind.go
	kind file_kind
	// What to show it as if it is an image that cannot be shown
	fallback_kind file_kind
	// What to show files as, for detecting kind
	handling file_handling
	// What was read of the input to detect its kind, if it is not a regular
	// file, nil for nothing, see stream_kind.go
	ahead *read_ahead
	// Whether the input is a stream of the data of a file, see read_ahead
	is_file bool
	// What writes the input, if it is unpacked from an archive or compressed
	// file, and the error that kept it from being unpacked, if any, see archive.go
	producers  []*producer
	unpack_err error
	// The listing the input is, if it is one of an archive or folder
	listing *file_listing
	// The offset in its file at which reading the input starts, for a hex dump
	offset int64
	// Called with the offset in f where reading it stopped, if f is a regular
	// file, so that it can be read again from there, nil for none, see follow.go
	stopped func(offset int64)
	// Whether to go on following f, at its end, nil to follow it forever, if follow is set
	keep_following func() bool
	// The input has the markers of --live-input, see live_input
	live bool
	// Make the references to man pages in the text links to them, see man_linker
	man_links bool
	// The decoders of the input as it is read, which keep what they need
	// of one piece of it for the next, nil until it is read, see input_decoders
	decoders *input_decoders
}

func (self *input_options) context() context.Context {
	if self.ctx == nil {
		return context.Background()
	}
	return self.ctx
}

// The decoders of the input of one document, see prepare_input()
type input_decoders struct {
	// nil for the rows of the screen of a window of kitty, which have none
	overstrike *overstrike_decoder
	// nil unless the input is shown as a hex dump, in which case the others are nil
	hex *hex_dumper
	// nil unless input_options.man_links
	man_links *man_linker
}

// The decoders for input read with the options
func new_input_decoders(opts input_options) *input_decoders {
	ans := &input_decoders{}
	if opts.kind == kind_hex {
		ans.hex = new_hex_dumper(opts.offset)
		return ans
	}
	if !opts.wrap_markers && !opts.live {
		ans.overstrike = new_overstrike_decoder()
	}
	if opts.man_links {
		ans.man_links = new_man_linker()
	}
	return ans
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
	buf := make([]byte, read_size)
	var live *live_input
	if opts.live {
		live = new_live_input()
	}
	for opts.context().Err() == nil {
		var data []byte
		var eof bool
		var rerr error
		if live == nil {
			data, eof, rerr = read_some(f, buf, opts)
			if len(data) > 0 {
				src.Feed(data)
			}
		} else {
			data, eof, rerr = read_raw(f, buf, opts.ahead)
			live.feed(data, src, func(data []byte) {
				if live.dropped {
					// the rows of the input as it was first given are found
					if opts.rows != nil {
						opts.rows.finish()
					}
					opts.rows = nil
				}
				if data = prepare_input(data, eof, opts); len(data) > 0 {
					src.Feed(data)
				}
			})
		}
		if len(data) > 0 {
			grew()
		}
		switch {
		case rerr != nil:
			return rerr
		case opts.decoders != nil && opts.decoders.hex != nil && opts.decoders.hex.full():
			return nil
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
				if opts.decoders != nil && opts.decoders.hex != nil {
					opts.decoders.hex.restart()
				}
				grew()
				continue
			}
			time.Sleep(poll_interval)
		}
	}
	return nil
}

// Read some of f into buf, returning the data read, with the \r of wrap
// markers removed and overstruck chars decoded, see input_options, and
// whether f is at its end. Waits for f to be ready to read, if it was not,
// see wait_for_data().
func read_some(f *os.File, buf []byte, opts input_options) (data []byte, eof bool, err error) {
	data, eof, err = read_raw(f, buf, opts.ahead)
	return prepare_input(data, eof || err != nil, opts), eof, err
}

// The data read with the rows looked for, the \r of wrap markers removed,
// overstruck chars decoded and references to man pages made links, see
// input_options. eof is set for the last data of
// the input, or the last before more is waited for, when following it.
func prepare_input(data []byte, eof bool, opts input_options) []byte {
	if opts.rows != nil {
		opts.rows.scan(data)
	}
	if opts.wrap_markers {
		data = bytes.ReplaceAll(data, []byte{'\r'}, nil)
	}
	if d := opts.decoders; d != nil {
		if d.hex != nil {
			return d.hex.decode(data, eof)
		}
		if d.overstrike != nil {
			data = d.overstrike.decode(data, eof)
		}
		if d.man_links != nil {
			data = d.man_links.decode(data, eof)
		}
	}
	return data
}

// Read some of f into buf, returning the data read and whether f is at its
// end. Waits for f to be ready to read, if it was not, see wait_for_data().
// The data that was read ahead, if any, is read first.
func read_raw(f *os.File, buf []byte, ahead *read_ahead) (data []byte, eof bool, err error) {
	if ahead != nil && len(ahead.data) > 0 {
		n := copy(buf, ahead.data)
		if ahead.data = ahead.data[n:]; len(ahead.data) == 0 {
			ahead.data = nil
		}
		return buf[:n], false, nil
	}
	n, err := f.Read(buf)
	data = buf[:max(0, n)]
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

// The longest to wait for the start of what is unpacked, which can take forever, see read_start()
var max_unpack_wait = time.Second

// Read f into the source until it ends, or has more than rows lines, returning
// whether it ended, see --quit-if-one-screen. It is not waited for, if it is
// unpacked and that takes long, so that the pager can show it as it comes. The rest of f is read by
// read_input(), if it did not end.
func read_start(f *os.File, src *Source, opts input_options, rows int) (ended bool, err error) {
	buf := make([]byte, read_size)
	deadline := time.Now().Add(max_unpack_wait)
	for {
		if len(opts.producers) > 0 && (opts.ahead == nil || len(opts.ahead.data) == 0) {
			wait := time.Until(deadline)
			if wait <= 0 {
				return false, nil
			}
			if ready, err := poll_for_data(f, wait); err != nil && !errors.Is(err, unix.EINTR) {
				return false, err
			} else if !ready {
				continue
			}
		}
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
