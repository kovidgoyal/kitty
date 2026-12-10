package vt

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"syscall"

	"github.com/kovidgoyal/go-shm/v2"
)

// Loading the data of images from files and POSIX shared memory, matches the code of graphics.c that reads files, which
// relies on the policy of the application to refuse the files programs must not read.

// The policy of the application for transmitting images in files, which Screen.ImageFilePolicy holds. All the fields are
// optional.
type ImageFilePolicy struct {
	// Whether a program may have the terminal read the file at path. It is called before the file is opened, as opening
	// a file can have side effects and whether that works tells the program if the file exists, which it must not be
	// able to find out for files it cannot read itself. If it is nil the files of the kernel and devices other than
	// shared memory are refused, like is_ok_to_read_image_path() in kitty/utils.py does for kitty
	OkToReadPath func(path string) bool
	// Like OkToReadPath for the file that was opened, which is not necessarily the one that was checked, as the path can
	// change between the check and opening. The file must only be used for the duration of the call. If it is nil the
	// path is checked again and the file must be the regular file it refers to, like is_ok_to_read_image_file() in
	// kitty/utils.py. Matches is_ok_to_read_image_fd()
	OkToReadFile func(path string, f *os.File) bool
	// Remove a temporary file after its image was loaded, only files with tty-graphics-protocol in their name are
	// passed. If it is nil the file is removed if it is in a directory for temporary files. Matches safe_delete_temp_file()
	DeleteTempFile func(path string)
	// Called with the reasons for failing to read files, where the program is told only a generic error, to not reveal
	// anything about the file system, and with the errors in commands that are not reported to the program at all, so
	// this is where the user can find out why commands failed.
	LogError func(msg string)
}

// Pass a reason for a failure to LogError, if it is set
func (self *ImageFilePolicy) log_error(format string, args ...any) {
	if self.LogError != nil {
		self.LogError(fmt.Sprintf(format, args...))
	}
}

// The absolute path with symlinks resolved, like os.path.abspath(os.path.realpath(x)) in Python the part of the path
// that does not exist is kept as it is
func realpath(x string) string {
	if x == "" {
		return ""
	}
	x = filepath.Clean(x)
	if r, err := filepath.EvalSymlinks(x); err == nil {
		x = r
	} else if parent := filepath.Dir(x); parent != x {
		x = filepath.Join(realpath(parent), filepath.Base(x))
	}
	if a, err := filepath.Abs(x); err == nil {
		x = a
	}
	return x
}

// Whether path is in a directory for temporary files, matches is_path_in_temp_dir() in kitty/utils.py
func is_path_in_temp_dir(path string) bool {
	if path == "" {
		return false
	}
	path = realpath(path)
	sep := string(filepath.Separator)
	for _, q := range []string{"/tmp", "/dev/shm", os.Getenv("TMPDIR"), os.TempDir()} {
		// Whole components are compared so that /tmp does not match /tmpdata
		if q = realpath(q); q != "" && (path == q || strings.HasPrefix(path, strings.TrimSuffix(q, sep)+sep)) {
			return true
		}
	}
	return false
}

// The default for ImageFilePolicy.OkToReadPath, refuses the files of the kernel and devices, other than shared memory.
// Matches is_ok_to_read_image_path() in kitty/utils.py
func is_ok_to_read_image_path(path string) bool {
	if path == "" {
		return false
	}
	parts := strings.Split(realpath(path), string(filepath.Separator))[1:]
	if len(parts) < 1 {
		return false
	}
	switch parts[0] {
	case "sys", "proc":
		return false
	case "dev":
		return len(parts) > 2 && parts[1] == "shm"
	}
	return true
}

// The default for ImageFilePolicy.OkToReadFile, checks the path again and that the open file is the regular file it
// refers to. Matches is_ok_to_read_image_file() in kitty/utils.py
func is_ok_to_read_image_file(path string, f *os.File) bool {
	if !is_ok_to_read_image_path(path) {
		return false
	}
	path_st, err := os.Stat(realpath(path))
	if err != nil {
		return false
	}
	f_st, err := f.Stat()
	if err != nil {
		return false
	}
	return os.SameFile(path_st, f_st) && f_st.Mode().IsRegular()
}

// Whether the file at path may be read, using OkToReadPath or the default
func (self *ImageFilePolicy) ok_to_read_path(path string) bool {
	if self.OkToReadPath != nil {
		return self.OkToReadPath(path)
	}
	return is_ok_to_read_image_path(path)
}

// Whether the open file f may be read, using OkToReadFile or the default
func (self *ImageFilePolicy) ok_to_read_file(path string, f *os.File) bool {
	if self.OkToReadFile != nil {
		return self.OkToReadFile(path, f)
	}
	return is_ok_to_read_image_file(path, f)
}

// Remove the temporary file at path using DeleteTempFile or by default if it is in a temporary directory
func (self *ImageFilePolicy) delete_temp_file(path string) {
	if self.DeleteTempFile != nil {
		self.DeleteTempFile(path)
	} else if is_path_in_temp_dir(path) {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			self.log_error("Failed to remove the temporary image file: %s with error: %s", path, err)
		}
	}
}

// Report that the file could not be read. Matches FAIL_IMAGE_FILE in graphics.c
func (self *graphics_manager) fail_image_file(format string, args ...any) {
	self.policy.log_error(format, args...)
	self.fail(image_file_error_code, "%s", image_file_error_msg)
}

// Read the data of an image from a file or a shared memory object that is open. Matches read_img_file()
func (self *graphics_manager) read_img_file(f io.ReaderAt, size int64, sz uint64, offset uint64, max_to_read uint64) bool {
	ld := &self.currently_loading
	available := uint64(0)
	if size > 0 && offset < uint64(size) {
		available = uint64(size) - offset
	}
	if sz == 0 {
		sz = available
	}
	sz = min(sz, max_to_read)
	// Reading more than there is only results in insufficient data, which the caller reports
	buf := make([]byte, min(sz, available))
	// The data is copied rather than used from a mapping as the program is free to truncate the file at any time
	n, err := f.ReadAt(buf, int64(offset))
	if err != nil && !errors.Is(err, io.EOF) {
		self.fail_image_file("Failed to read from the image file with error: %s", err)
		ld.buf, ld.buf_capacity = nil, 0
		return false
	}
	ld.buf, ld.buf_capacity = buf[:n], sz
	return true
}

// Read the data of an image from the object in shared memory. A program that truncates the object while it is being
// read gets a fault, which is turned into an error here.
func (self *graphics_manager) read_shm(m shm.MMap, g *GraphicsCommand, max_to_read uint64) (ok bool) {
	defer debug.SetPanicOnFault(debug.SetPanicOnFault(true))
	defer func() {
		if r := recover(); r != nil {
			self.fail_image_file("Failed to read the shared memory object: %v", r)
			self.currently_loading.buf, self.currently_loading.buf_capacity = nil, 0
			ok = false
		}
	}()
	data := m.Slice()
	return self.read_img_file(slice_reader(data), int64(len(data)), uint64(g.Data_sz), uint64(g.Data_offset), max_to_read)
}

type slice_reader []byte

// Implements io.ReaderAt for a shared memory object, so that it is read like a file
func (self slice_reader) ReadAt(p []byte, off int64) (int, error) {
	if off >= int64(len(self)) {
		return 0, io.EOF
	}
	n := copy(p, self[off:])
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

// Whether name is acceptable as the name of a POSIX shared memory object. Where shared memory objects are files in
// shm.SHM_DIR the name is used to build a path, so it must not be able to refer to anything outside that directory.
// Elsewhere names of the form group-id/name are allowed, as sandboxed applications on macOS can only use those.
func is_valid_shm_name(name string) bool {
	if strings.IndexByte(name, 0) > -1 {
		return false
	}
	base := strings.TrimLeft(name, "/")
	if base == "" || base == "." || base == ".." {
		return false
	}
	return shm.SHM_DIR == "" || !strings.ContainsRune(base, '/')
}

// The path of the file of the shared memory object name on the platforms where shared memory objects are files in
// shm.SHM_DIR, or "" on the platforms where they are not. Matches file_path_from_name() in go-shm, name must be valid.
func shm_file_path(name string) string {
	if shm.SHM_DIR == "" {
		return ""
	}
	name = shm.PosixName(name)
	if runtime.GOOS == "openbsd" {
		h := sha256.Sum256([]byte(name))
		return filepath.Join(shm.SHM_DIR, hex.EncodeToString(h[:])+".shm")
	}
	return filepath.Join(shm.SHM_DIR, name[1:])
}

// Open the file at path and read the data of an image from it. fname is the name the program used, for messages. Only
// regular files are read, reading from FIFOs and devices can block forever or have side effects. Returns whether the
// file was opened and whether the data was read.
func (self *graphics_manager) read_image_file(g *GraphicsCommand, fname, path string, flags int, check_policy bool, max_to_read uint64) (was_opened, ok bool) {
	// O_NONBLOCK so that opening a FIFO does not block
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|flags, 0)
	if err != nil {
		self.fail_image_file("Failed to open file for graphics transmission: %s with error: %s", fname, err)
		return false, false
	}
	defer func() {
		if err := f.Close(); err != nil {
			self.policy.log_error("Failed to close the image file: %s with error: %s", fname, err)
		}
	}()
	// Check again now that the file is open, since the path could have been pointed at a different file in between
	if check_policy && !self.policy.ok_to_read_file(fname, f) {
		self.fail_image_file("Refusing to read image file: %s as permission was denied", fname)
		return true, false
	}
	st, err := f.Stat()
	if err != nil {
		self.fail_image_file("Failed to stat the image file: %s with error: %s", fname, err)
		return true, false
	}
	if !st.Mode().IsRegular() {
		self.fail_image_file("The image file: %s is not a regular file", fname)
		return true, false
	}
	return true, self.read_img_file(f, st.Size(), uint64(g.Data_sz), uint64(g.Data_offset), max_to_read)
}

// Read the data of an image from a file or a POSIX shared memory object. Returns whether it was opened, in which case
// the temporary files and shared memory objects of programs are to be removed, and whether the data was read. Matches
// load_image_data_from_file()
func (self *graphics_manager) load_image_data_from_file(g *GraphicsCommand, transmission_type byte, fname string, max_to_read uint64) (was_opened, ok bool) {
	if transmission_type == 's' {
		if !is_valid_shm_name(fname) {
			self.fail_image_file("Refusing to open the shared memory object: %q as its name is invalid", fname)
			return false, false
		}
		if path := shm_file_path(fname); path != "" {
			// The file is opened here rather than by go-shm, so that FIFOs and symlinks are refused
			return self.read_image_file(g, fname, path, syscall.O_NOFOLLOW, false, max_to_read)
		}
		m, err := shm.Open(fname, 0)
		if err != nil {
			self.fail_image_file("Failed to open shared memory for graphics transmission: %s with error: %s", fname, err)
			return false, false
		}
		ok = self.read_shm(m, g, max_to_read)
		if err = m.Close(); err != nil {
			self.policy.log_error("Failed to close the shared memory object: %s with error: %s", fname, err)
		}
		return true, ok
	}
	// The policy has to be checked before the file is opened, see ImageFilePolicy.OkToReadPath
	if !self.policy.ok_to_read_path(fname) {
		self.fail_image_file("Refusing to read image file: %s as permission was denied", fname)
		return false, false
	}
	return self.read_image_file(g, fname, fname, 0, true, max_to_read)
}

// Load the data of an image from the file or shared memory object that the payload is the name of. Matches the file
// transmission cases of load_image_data()
func (self *graphics_manager) load_image_data_from_file_payload(g *GraphicsCommand, transmission_type byte, data_fmt uint32, payload []byte) bool {
	ld := &self.currently_loading
	fname := string(payload)
	// When the data needs further processing the entire (possibly compressed) payload is needed, otherwise reading more
	// than the expected number of bytes is pointless.
	max_to_read := ld.data_sz
	if g.Compressed != 0 || data_fmt == graphics_format_png {
		max_to_read = max_graphics_data_size
	}
	was_opened, ok := self.load_image_data_from_file(g, transmission_type, fname, max_to_read)
	// Temporary files and shared memory objects of the program that were opened are removed even when loading fails, so
	// that they are not left behind
	if was_opened {
		if transmission_type == 't' && strings.Contains(fname, "tty-graphics-protocol") {
			self.policy.delete_temp_file(fname)
		} else if transmission_type == 's' {
			if err := shm.ShmUnlink(fname); err != nil && !errors.Is(err, fs.ErrNotExist) {
				self.policy.log_error("Failed to unlink the shared memory object: %s with error: %s", fname, err)
			}
		}
	}
	ld.loading_completed_successfully = ok
	return ok
}
