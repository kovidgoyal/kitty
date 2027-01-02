package vt

import (
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/kovidgoyal/go-shm/v3"
	"github.com/kovidgoyal/kitty/tools/utils/machine_id"
	"golang.org/x/sys/unix"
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
	// Refuse the t=f, t=t and t=s transmission media, which do not need the program to prove that it can access the
	// data itself. Matches the harden_graphics_protocol option of kitty
	RequireVerified bool
	// Remove a temporary file after its image was loaded, only files with tty-graphics-protocol in their name are
	// passed. If it is nil DeleteTempImageFile() is used. Matches safe_delete_temp_file()
	DeleteTempFile func(path string)
	// Unlink a shared memory object after its image was loaded. If it is nil it is unlinked.
	UnlinkSharedMemory func(name string)
	// Read the data of an image from a file or shared memory object, instead of doing so directly, for applications that
	// must not block when that is slow. It is called with the arguments of ReadImageData(), usually returns what that did
	// and has to log errors itself. The data must not be used by the application afterwards. The fields that decide what
	// is ok to read are then not used.
	// partial is whether the file or object has more data after what was asked for, or less than size.
	ReadData func(transmission_type byte, name string, offset, size uint32, max_to_read uint64) (data []byte, may_remove, ok, partial bool)
	// Called with the reasons for failing to read files, where the program is told only a generic error, to not reveal
	// anything about the file system, and with the errors in commands that are not reported to the program at all, so
	// this is where the user can find out why commands failed.
	LogError func(msg string)
}

// Pass a reason for a failure to LogError, if it is set
func (self *ImageFilePolicy) log_error(format string, args ...any) {
	if self != nil && self.LogError != nil {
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
	for _, q := range temp_dirs() {
		// Whole components are compared so that /tmp does not match /tmpdata
		if path == q || strings.HasPrefix(path, strings.TrimSuffix(q, sep)+sep) {
			return true
		}
	}
	return false
}

// The directories for temporary files, matches temp_dirs() in kitty/utils.py
func temp_dirs() (ans []string) {
	// /var/shm and /var/run/shm are for shared memory on NetBSD and DragonFly
	for _, q := range []string{"/tmp", "/dev/shm", "/var/shm", "/var/run/shm", os.Getenv("TMPDIR"), os.TempDir()} {
		if q = realpath(q); q != "" {
			ans = append(ans, q)
		}
	}
	return
}

// Open for reading without blocking on FIFOs, retrying when interrupted
func openat(dirfd int, name string, flags int) (fd int, err error) {
	for {
		if fd, err = unix.Openat(dirfd, name, flags|unix.O_RDONLY|unix.O_CLOEXEC, 0); !errors.Is(err, unix.EINTR) {
			return
		}
	}
}

// Open the parent directory of relpath in the directory root without following any symlinks in relpath. Returns it and
// the name of relpath in it. Matches open_parent_beneath() in kitty/utils.py
func open_parent_beneath(root, relpath string) (fd int, name string, err error) {
	if fd, err = openat(unix.AT_FDCWD, root, unix.O_DIRECTORY); err != nil {
		return
	}
	parts := strings.Split(relpath, string(filepath.Separator))
	for _, x := range parts[:len(parts)-1] {
		child, err := openat(fd, x, unix.O_DIRECTORY|unix.O_NOFOLLOW)
		_ = unix.Close(fd)
		if err != nil {
			return -1, "", err
		}
		fd = child
	}
	return fd, parts[len(parts)-1], nil
}

// Open the file relpath in the directory root without following any symlinks in relpath, matches open_beneath() in
// kitty/utils.py
func open_beneath(root, relpath string) (*os.File, error) {
	parent, name, err := open_parent_beneath(root, relpath)
	if err != nil {
		return nil, err
	}
	defer func() { _ = unix.Close(parent) }()
	fd, err := openat(parent, name, unix.O_NOFOLLOW|unix.O_NONBLOCK)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), filepath.Join(root, relpath)), nil
}

// Split the resolved path of a temporary file of the graphics protocol into its temporary directory and the rest,
// matches split_temp_image_path() in kitty/utils.py
func split_temp_image_path(path string) (root, relpath string, found bool) {
	if !strings.Contains(path, "tty-graphics-protocol") {
		return
	}
	// The shortest one, as the fewer components are trusted the better
	roots := temp_dirs()
	slices.SortFunc(roots, func(a, b string) int { return len(a) - len(b) })
	sep := string(filepath.Separator)
	for _, root := range roots {
		if relpath, found = strings.CutPrefix(path, strings.TrimSuffix(root, sep)+sep); found {
			return root, relpath, true
		}
	}
	return "", "", false
}

// The absolute path with symlinks and .. resolved, the file must exist
func resolve_existing_path(path string) (string, error) {
	if !filepath.IsAbs(path) {
		cwd, err := os.Getwd()
		if err != nil {
			return "", err
		}
		// not filepath.Join() as that would remove .. before symlinks are resolved
		path = cwd + string(filepath.Separator) + path
	}
	return filepath.EvalSymlinks(path)
}

// Open path if it may be read as a temporary file, matches open_temp_image_file() in kitty/utils.py
func open_temp_image_file(path string) (*os.File, error) {
	// Resolved so that neither symlinks nor .. can be used to refer to other files
	resolved, err := resolve_existing_path(path)
	if err != nil {
		return nil, err
	}
	if root, relpath, found := split_temp_image_path(resolved); found {
		// the path can be changed by now, so no symlinks in it are followed
		return open_beneath(root, relpath)
	}
	return nil, fmt.Errorf("Not a temporary file: %s", path)
}

// Remove the temporary file of the graphics protocol at path, if it is one. Matches delete_temp_image_file() in
// kitty/utils.py
func DeleteTempImageFile(path string) error {
	dir, name := filepath.Split(path)
	if dir == "" {
		dir = "."
	}
	parent, err := resolve_existing_path(dir)
	if err == nil {
		// The name itself is not resolved, as removing a symlink removes only it
		if root, relpath, found := split_temp_image_path(filepath.Join(parent, name)); found {
			// as for opening, the path can be changed by now
			var fd int
			if fd, name, err = open_parent_beneath(root, relpath); err == nil {
				err = unix.Unlinkat(fd, name, 0)
				_ = unix.Close(fd)
			}
		}
	}
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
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
	if self == nil {
		// no policy allows nothing
		return false
	}
	if self.OkToReadPath != nil {
		return self.OkToReadPath(path)
	}
	return is_ok_to_read_image_path(path)
}

// Whether the open file f may be read, using OkToReadFile or the default
func (self *ImageFilePolicy) ok_to_read_file(path string, f *os.File) bool {
	if self == nil {
		return false
	}
	if self.OkToReadFile != nil {
		return self.OkToReadFile(path, f)
	}
	return is_ok_to_read_image_file(path, f)
}

// Remove the temporary file at path using DeleteTempFile or by default DeleteTempImageFile()
func (self *ImageFilePolicy) delete_temp_file(path string) {
	if self == nil {
		return
	}
	if self.DeleteTempFile != nil {
		self.DeleteTempFile(path)
	} else if err := DeleteTempImageFile(path); err != nil {
		self.log_error("Failed to remove the temporary image file: %s with error: %s", path, err)
	}
}

// Unlink the shared memory object using UnlinkSharedMemory or by default always
func (self *ImageFilePolicy) unlink_shared_memory(name string) {
	if self != nil && self.UnlinkSharedMemory != nil {
		self.UnlinkSharedMemory(name)
	} else if err := shm.ShmUnlink(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
		self.log_error("Failed to unlink the shared memory object: %s with error: %s", name, err)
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
	// Asking for more than there is tells the program the size as well, when the data is an image whatever its size, as
	// with PNG
	asked_for_too_much := sz > available
	if sz == 0 {
		sz = available
	}
	sz = min(sz, max_to_read)
	self.partial_read = available > sz || asked_for_too_much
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

// The files of t=T and the shared memory objects of t=S start with a header of token_marker, padded with NUL bytes to
// token_marker_size, followed by the token. The data comes after it. Matches TOKEN_HEADER_SIZE in graphics.c
const (
	token_marker      = "tty-graphics-protocol"
	token_marker_size = 48
	token_size        = 16
	token_header_size = token_marker_size + token_size
)

// Split the payload of t=T and t=S into the header that the file or object must start with and its path or name,
// matches token_prefix_size() in graphics.c
func split_token(payload string) (header, name string, ok bool) {
	const n = 2 * token_size
	if len(payload) <= n || payload[n] != ':' || strings.ContainsFunc(payload[:n], func(r rune) bool {
		return !('0' <= r && r <= '9' || 'a' <= r && r <= 'f')
	}) {
		return "", "", false
	}
	token, err := hex.DecodeString(payload[:n])
	if err != nil {
		return "", "", false
	}
	var h [token_header_size]byte
	copy(h[:], token_marker)
	copy(h[token_marker_size:], token)
	return string(h[:]), payload[n+1:], true
}

// Whether the file or shared memory object starts with header. Nothing else in it is read. The time taken does not
// depend on how much of the header matches. Matches token_header_matches() in graphics.c
func token_header_matches(f io.ReaderAt, header string) bool {
	actual := make([]byte, len(header))
	n, _ := f.ReadAt(actual, 0)
	return n == len(actual) && subtle.ConstantTimeCompare(actual, []byte(header)) == 1
}

// Split the payload of a file or shared memory transmission into the proof of access to it, which only the verified
// mediums have, and its name
func split_file_payload(transmission_type byte, payload string) (proof, name string, ok bool) {
	switch {
	case transmission_type == 'F':
		metadata, system_id, name, ok := split_file_metadata(payload)
		// Checked before anything is done with the file, so that programs on other computers cannot find out anything
		// about it, even if they know its metadata, for example, because it is from a disk image
		return metadata, name, ok && system_id_matches(system_id)
	case has_token(transmission_type):
		return split_token(payload)
	}
	return "", payload, true
}

// Whether the system id sent by the program is that of this computer. Matches system_id_matches() in graphics.c
func system_id_matches(system_id string) bool {
	expected, err := machine_id.SystemId()
	return err == nil && expected != "" && subtle.ConstantTimeCompare([]byte(system_id), []byte(expected)) == 1
}

// Split the payload of t=F into size:mtime:ctime:file_id:, the system id and the path, matches file_metadata_size() in
// graphics.c
func split_file_metadata(payload string) (metadata, system_id, path string, ok bool) {
	pos := 0
	for range 4 {
		i := strings.IndexByte(payload[pos:], ':')
		if i < 0 {
			return "", "", "", false
		}
		pos += i + 1
	}
	system_id, path, ok = strings.Cut(payload[pos:], ":")
	return payload[:pos], system_id, path, ok
}

func timespec_to_ns(t unix.Timespec) (int64, bool) {
	sec, nsec := int64(t.Sec), int64(t.Nsec)
	if sec >= math.MaxInt64/1_000_000_000 || sec <= math.MinInt64/1_000_000_000 {
		return 0, false
	}
	return sec*1_000_000_000 + nsec, true
}

// Whether the metadata sent by the program is that of the file. Matches file_metadata_matches() in graphics.c
func file_metadata_matches(s *unix.Stat_t, metadata string) bool {
	if s.Mode&unix.S_IFMT != unix.S_IFREG {
		return false
	}
	mtime, mtime_ok := timespec_to_ns(s.Mtim)
	ctime, ctime_ok := timespec_to_ns(s.Ctim)
	// Zero means not available, such values are too easy to guess
	if !mtime_ok || !ctime_ok || ctime == 0 || s.Ino == 0 {
		return false
	}
	return metadata == fmt.Sprintf("%d:%d:%d:%d:", s.Size, mtime, ctime, uint64(s.Ino))
}

// Open the file fname and read the data of an image from it. Only regular files are read, reading from FIFOs and devices can block forever or have side effects. Returns whether a
// temporary file is to be removed and whether the data was read.
func (self *graphics_manager) read_image_file(g *GraphicsCommand, transmission_type byte, fname, proof string, max_to_read uint64) (may_remove, ok bool) {
	var f *os.File
	var err error
	if is_temp_file_transmission(transmission_type) {
		f, err = open_temp_image_file(fname)
	} else {
		// O_NONBLOCK so that opening a FIFO does not block
		f, err = os.OpenFile(fname, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	}
	if err != nil {
		self.fail_image_file("Failed to open file for graphics transmission: %s with error: %s", fname, err)
		return false, false
	}
	defer func() {
		if err := f.Close(); err != nil {
			self.policy.log_error("Failed to close the image file: %s with error: %s", fname, err)
		}
	}()
	// Without proof that the program has access to them, temporary files are removed even if nothing else succeeds
	may_remove = transmission_type == 't'
	// Check again now that the file is open, since the path could have been pointed at a different file in between
	if !self.policy.ok_to_read_file(fname, f) {
		self.fail_image_file("Refusing to read image file: %s as permission was denied", fname)
		return may_remove, false
	}
	st, err := f.Stat()
	if err != nil {
		self.fail_image_file("Failed to stat the image file: %s with error: %s", fname, err)
		return may_remove, false
	}
	if !st.Mode().IsRegular() {
		self.fail_image_file("The image file: %s is not a regular file", fname)
		return may_remove, false
	}
	var s unix.Stat_t
	if transmission_type == 'F' && (unix.Fstat(int(f.Fd()), &s) != nil || !file_metadata_matches(&s, proof)) {
		self.fail_image_file("Refusing to read image file: %s as its metadata does not match", fname)
		return may_remove, false
	}
	offset := uint64(g.Data_offset)
	if has_token(transmission_type) {
		if !token_header_matches(f, proof) {
			self.fail_image_file("Refusing to read: %s as its token does not match", fname)
			return may_remove, false
		}
		// the offset is from the end of the header
		offset += token_header_size
	}
	return true, self.read_img_file(f, st.Size(), uint64(g.Data_sz), offset, max_to_read)
}

// Read the data of an image from a file or a POSIX shared memory object named by the payload. Returns whether the
// temporary files and shared memory objects of programs are to be removed, which for the verified mediums is only when
// the program proved it has access to them, and whether the data was read. Matches load_image_data_from_file()
func (self *graphics_manager) load_image_data_from_file(g *GraphicsCommand, transmission_type byte, payload string, max_to_read uint64) (may_remove, ok bool) {
	if self.policy != nil && self.policy.ReadData != nil {
		var data []byte
		if data, may_remove, ok, self.partial_read = self.policy.ReadData(transmission_type, payload, g.Data_offset, g.Data_sz, max_to_read); ok {
			sz := uint64(g.Data_sz)
			if sz == 0 {
				sz = uint64(len(data))
			}
			ld := &self.currently_loading
			ld.buf, ld.buf_capacity = data, min(sz, max_to_read)
		} else {
			self.fail(image_file_error_code, "%s", image_file_error_msg)
		}
		return
	}
	proof, fname, found := split_file_payload(transmission_type, payload)
	// A name cannot contain NUL bytes
	if strings.IndexByte(payload, 0) > -1 {
		self.fail_image_file("Refusing to read image file as its name has a NUL byte: %q", fname)
		return false, false
	}
	if !found {
		self.fail_image_file("Refusing to read image file as the proof of access to it is missing")
		return false, false
	}
	if is_shm_transmission(transmission_type) {
		// go-shm validates the name, so that it cannot refer to files outside the shared memory directory, refuses
		// symlinks and objects that are not regular files, does not block on FIFOs and reads without mapping the object,
		// so that a program truncating it causes a short read rather than a fault
		r, err := shm.OpenReader(fname)
		if err != nil {
			self.fail_image_file("Failed to open shared memory for graphics transmission: %s with error: %s", fname, err)
			return false, false
		}
		if transmission_type == 'S' && !token_header_matches(r, proof) {
			self.fail_image_file("Refusing to read: %s as its token does not match", fname)
		} else {
			may_remove = true
			offset := uint64(g.Data_offset)
			if has_token(transmission_type) {
				offset += token_header_size
			}
			ok = self.read_img_file(r, r.Size(), uint64(g.Data_sz), offset, max_to_read)
		}
		if err = r.Close(); err != nil {
			self.policy.log_error("Failed to close the shared memory object: %s with error: %s", fname, err)
		}
		// objects of t=s are removed even if they cannot be read, those of t=S only if the token matched
		return may_remove, ok
	}
	// The policy has to be checked before the file is opened, see ImageFilePolicy.OkToReadPath
	if !self.policy.ok_to_read_path(fname) {
		self.fail_image_file("Refusing to read image file: %s as permission was denied", fname)
		return false, false
	}
	// The metadata is also checked before opening, so that without it files are not opened and the time taken does not
	// depend much on whether they exist
	var s unix.Stat_t
	if transmission_type == 'F' && (unix.Stat(fname, &s) != nil || !file_metadata_matches(&s, proof)) {
		self.fail_image_file("Refusing to read image file: %s as its metadata does not match", fname)
		return false, false
	}
	return self.read_image_file(g, transmission_type, fname, proof, max_to_read)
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
	may_remove, ok := self.load_image_data_from_file(g, transmission_type, fname, max_to_read)
	// Temporary files and shared memory objects of the program are removed even when loading fails, so that they are
	// not left behind. See load_image_data_from_file() for when.
	if may_remove {
		_, name, _ := split_file_payload(transmission_type, fname)
		if is_temp_file_transmission(transmission_type) && strings.Contains(name, "tty-graphics-protocol") {
			self.policy.delete_temp_file(name)
		} else if is_shm_transmission(transmission_type) {
			self.policy.unlink_shared_memory(name)
		}
	}
	ld.loading_completed_successfully = ok
	return ok
}

// Read the data of an image from the file or shared memory object the same way as when it is transmitted to a screen
// with this policy, for forwarding it to a terminal that cannot access the file. Nothing is removed. A size of zero
// means everything up to max_to_read. may_remove and partial are for use with ReadData.
func (self *ImageFilePolicy) ReadImageData(transmission_type byte, fname string, offset, size uint32, max_to_read uint64) (data []byte, may_remove, ok, partial bool) {
	if len(fname) > max_image_filename_size {
		return nil, false, false, false
	}
	gm := graphics_manager{policy: self}
	g := GraphicsCommand{Data_sz: size, Data_offset: offset}
	may_remove, ok = gm.load_image_data_from_file(&g, transmission_type, fname, max_to_read)
	if !ok {
		return nil, may_remove, false, false
	}
	return gm.currently_loading.buf, true, true, gm.partial_read
}
