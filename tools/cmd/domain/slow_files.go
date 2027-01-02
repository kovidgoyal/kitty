// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package domain

import (
	"bytes"
	"fmt"
	"os"
	"slices"
	"sync/atomic"
	"time"

	"github.com/kovidgoyal/kitty/tools/vt"
)

var _ = fmt.Print

// Using a file can block for as long as the network drive it is on does not
// respond, and there is no way to interrupt that. So files named by programs
// and clients are used in another goroutine, that is abandoned if it takes too long.

// Variables so that tests can change them
var (
	image_file_timeout = 10 * time.Second
	// When the output cannot be waited for, because the window is being closed
	// or the daemon replaced, or something else is waiting for the window
	short_image_file_timeout = time.Second
	program_file_timeout     = 5 * time.Second

	read_image_data = func(policy *vt.ImageFilePolicy, f *image_file) (data []byte, may_remove, ok, partial bool) {
		return policy.ReadImageData(f.transmission_type, f.name, f.offset, f.size, f.max_to_read)
	}
	use_program_file = check_program_files
)

// Every abandoned call uses a thread, so their number has to be limited
const max_stuck_program_checks = 32

// Counts the calls that were abandoned and have not returned yet
type stuck_calls struct {
	num    atomic.Int32
	parent *stuck_calls
}

func (s *stuck_calls) add(n int32) {
	for ; s != nil; s = s.parent {
		s.num.Add(n)
	}
}

// Returns false if there already are limit stuck calls or if f does not return
// before give_up does. In the latter case f must not change anything the caller uses.
func call_unless_stuck[T any](s *stuck_calls, limit int32, give_up func(waited time.Duration) bool, f func() T) (ans T, ok bool) {
	if s.num.Load() >= limit {
		return
	}
	const (
		running int32 = iota
		returned
		abandoned
	)
	var state atomic.Int32
	result := make(chan T, 1)
	start := time.Now()
	go func() {
		result <- f()
		if !state.CompareAndSwap(running, returned) {
			s.add(-1)
		}
	}()
	timer := time.NewTimer(10 * time.Millisecond)
	defer timer.Stop()
	for {
		select {
		case ans = <-result:
			return ans, true
		case <-timer.C:
			if give_up(time.Since(start)) {
				s.add(1)
				if state.CompareAndSwap(running, abandoned) {
					return
				}
				s.add(-1)
				return <-result, true
			}
			timer.Reset(10 * time.Millisecond)
		}
	}
}

// Images {{{

// A file or shared memory object used to transmit an image
type image_file struct {
	transmission_type byte
	name              string
	offset, size      uint32
	max_to_read       uint64

	data           []byte
	may_remove, ok bool
	// The file has more data after what was read, or less than size
	partial bool
	errors  []string
	// The drive the file is on does not respond
	is_stuck bool
	// The data now belongs to the screen
	is_used bool
}

func (f *image_file) matches(transmission_type byte, name string, offset, size uint32, max_to_read uint64) bool {
	return f.transmission_type == transmission_type && f.name == name && f.offset == offset && f.size == size &&
		(max_to_read <= f.max_to_read || uint64(len(f.data)) < f.max_to_read)
}

// Finds the files used by the graphics commands in the output of a program
//
// This is only to read them early, so it just searches for the commands, which
// can find ones inside other escape codes. See output_rewrite for what decides
// what the data is used for.
type image_file_finder struct {
	// Works out what the command reads
	inliner image_inliner
	found   []*image_file
	// The start of a graphics command, whose rest is yet to come
	pending []byte
}

func (self *image_file_finder) find(data []byte) (ans []*image_file) {
	if self.inliner.read == nil {
		self.inliner.read = func(transmission_type byte, name string, offset, size uint32, max_to_read uint64) ([]byte, bool) {
			self.found = append(self.found, &image_file{transmission_type: transmission_type, name: name, offset: offset, size: size, max_to_read: max_to_read})
			return nil, false
		}
	}
	if len(self.pending) == 0 && bytes.IndexByte(data, 0x1b) < 0 {
		return nil
	}
	if len(self.pending) > 0 {
		data = append(self.pending, data...)
		self.pending = nil
	}
	hold := func(from int) {
		if len(data)-from < max_file_graphics_command_size {
			self.pending = bytes.Clone(data[from:])
		}
	}
	for {
		start := index_graphics_command(data)
		if start < 0 {
			for n := len(graphics_command_start) - 1; n > 0; n-- {
				if bytes.HasSuffix(data, []byte(graphics_command_start[:n])) {
					hold(len(data) - n)
					break
				}
			}
			break
		}
		keys_at := start + len(graphics_command_start)
		size := bytes.IndexAny(data[keys_at:], ";\x1b\x07")
		if size < 0 {
			hold(start)
			break
		}
		if keys := string(data[keys_at : keys_at+size]); uses_file(keys) {
			content, end := find_end_of_command(data[keys_at+size:])
			if end < 0 {
				hold(start)
				break
			}
			self.inliner.inline(nil, keys, bytes.TrimPrefix(data[keys_at+size:keys_at+size+content], []byte{';'}))
			data = data[keys_at+size+end:]
		} else {
			data = data[keys_at+size:]
		}
	}
	ans, self.found = self.found, nil
	return
}

func (w *window) read_image_file(f *image_file, give_up func(time.Duration) bool) {
	request := *f
	result, ok := call_unless_stuck(&w.stuck, 1, give_up, func() (ans image_file) {
		// nothing guarded by a mutex can be used here
		policy := vt.ImageFilePolicy{LogError: func(msg string) { ans.errors = append(ans.errors, msg) }}
		ans.data, ans.may_remove, ans.ok, ans.partial = read_image_data(&policy, &request)
		return
	})
	if ok {
		f.data, f.may_remove, f.ok, f.partial, f.errors = result.data, result.may_remove, result.ok, result.partial, result.errors
	} else {
		f.is_stuck = true
		f.errors = []string{fmt.Sprintf("Gave up on reading the image file: %s as the drive it is on does not respond", f.name)}
	}
}

// Read the files needed to process data. Must be called without any mutex
// held, so that only this window has to wait for a drive that does not respond.
func (w *window) read_image_files(data []byte) (ans []*image_file) {
	ans = w.image_files_in_output.find(data)
	if len(ans) > 0 && w.refuses_unverified_images() {
		ans = slices.DeleteFunc(ans, func(f *image_file) bool { return vt.IsUnverifiedMedium(f.transmission_type) })
	}
	for _, f := range ans {
		w.read_image_file(f, func(waited time.Duration) bool {
			if waited >= image_file_timeout {
				return true
			}
			return waited >= short_image_file_timeout && w.is_ending_io()
		})
	}
	return
}

// Whether the files of t=f, t=t and t=s are not to be read, because the user
// blocks these media or because loading with them failed too often, see
// vt.Screen.UnverifiedImageMediaBlocked()
func (w *window) refuses_unverified_images() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.screen.ImageFilePolicy.RequireVerified || w.screen.UnverifiedImageMediaBlocked()
}

func (w *window) is_ending_io() bool {
	if w.is_paused.Load() {
		return true
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.killed
}

// For the client, which gets the data before the screen does. Must be called with the mutex held
func (w *window) image_data_for_client(transmission_type byte, name string, offset, size uint32, max_to_read uint64) ([]byte, bool) {
	if w.screen.ImageFilePolicy.RequireVerified && vt.IsUnverifiedMedium(transmission_type) {
		return nil, false // the client refuses it as well, and tells the user
	}
	if w.screen.UnverifiedImageMediaBlocked() && vt.IsUnverifiedMedium(transmission_type) {
		// The screen fails to load it without using the file. Without data the
		// client fails as well, with the same error, even if it is one that
		// does not count failures or was attached after they happened.
		return nil, false
	}
	f := w.find_image_file(transmission_type, name, offset, size, max_to_read)
	return f.data[:min(uint64(len(f.data)), max_to_read)], f.ok
}

// For the screen, which can keep and change the data. Must be called with the mutex held
func (w *window) image_data_for_screen(transmission_type byte, name string, offset, size uint32, max_to_read uint64) (data []byte, may_remove, ok, partial bool) {
	f := w.find_image_file(transmission_type, name, offset, size, max_to_read)
	// what was read for a command that wanted more can be more than this one wants
	partial = f.partial || uint64(len(f.data)) > max_to_read
	data, f.data, f.is_used = f.data[:min(uint64(len(f.data)), max_to_read)], nil, true
	return data, f.may_remove, f.ok, partial
}

func (w *window) find_image_file(transmission_type byte, name string, offset, size uint32, max_to_read uint64) *image_file {
	for _, f := range w.image_files {
		if !f.is_used && f.matches(transmission_type, name, offset, size, max_to_read) {
			return f
		}
	}
	// The command is an unusual one that was not recognized in the output
	f := &image_file{transmission_type: transmission_type, name: name, offset: offset, size: size, max_to_read: max_to_read}
	w.read_image_file(f, func(waited time.Duration) bool { return waited >= short_image_file_timeout })
	w.log_image_errors(f)
	w.image_files = append(w.image_files, f)
	return f
}

func (w *window) log_image_errors(f *image_file) {
	for _, msg := range f.errors {
		w.screen.ImageFilePolicy.LogError(msg)
	}
}

// }}}

// Programs {{{

func check_program_files(args *NewWindowArgs) {
	// errors are reported when running the program
	_, _ = os.Stat(args.Cwd)
	if exe, err := look_path(args.Argv[0], args.Env, args.Cwd); err == nil {
		if st, err := os.Stat(exe); err == nil && st.Mode().IsRegular() {
			if f, err := os.Open(exe); err == nil {
				_, _ = f.Read(make([]byte, 1))
				_ = f.Close()
			}
		}
	}
}

// Running a program blocks if the files needed for that are on a drive that
// does not respond, and all windows would have to wait for it. Must be called
// without any mutex held. prepare can change args.
func (d *daemon) check_program(args *NewWindowArgs, prepare func(*NewWindowArgs)) (*NewWindowArgs, error) {
	if len(args.Argv) == 0 {
		return args, nil // refused later
	}
	copied := *args
	copied.Env = slices.Clone(args.Env)
	ans, ok := call_unless_stuck(&d.stuck, max_stuck_program_checks, func(waited time.Duration) bool { return waited >= program_file_timeout }, func() *NewWindowArgs {
		prepare(&copied)
		use_program_file(&copied)
		return &copied
	})
	if !ok {
		return nil, protocol_error(err_failed, "Could not run %s in %s as the drive one of them is on does not respond", args.Argv[0], args.Cwd)
	}
	return ans, nil
}

// }}}
