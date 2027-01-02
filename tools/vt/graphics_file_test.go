package vt

import (
	"bytes"
	"compress/zlib"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/kovidgoyal/kitty/tools/utils/images"
	"golang.org/x/sys/unix"

	"github.com/kovidgoyal/go-shm/v3"
)

// The tests of transmitting images in files and shared memory, that need files and so are not in the shared data

type file_test_state struct {
	t      *testing.T
	s      *Screen
	output *bytes.Buffer
}

func new_file_test_state(t *testing.T) *file_test_state {
	s, err := NewScreen(10, 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	ans := &file_test_state{t: t, s: s, output: &bytes.Buffer{}}
	s.Output = ans.output
	return ans
}

const ok_response = "\x1b_Gi=1;OK\x1b\\"

const generic_file_error = "\x1b_Gi=1;EBADF:Failed to read image file\x1b\\"

// Transmit an image 1024x8 with 4 bytes per pixel, the size of the test data, in the named file or object and return
// the response
func (self *file_test_state) load(transmission_type byte, name string, modify func(*GraphicsCommand)) string {
	self.t.Helper()
	self.output.Reset()
	g := GraphicsCommand{Action: 't', Id: 1, Transmission_type: transmission_type, Data_width: 1024, Data_height: 8}
	if modify != nil {
		modify(&g)
	}
	self.s.HandleGraphicsCommand(&g, []byte(name))
	return self.output.String()
}

func (self *file_test_state) expect_image(data []byte) {
	self.t.Helper()
	img := self.s.grman.img_by_client_id(1)
	if img == nil {
		self.t.Fatal("the image was not loaded")
	}
	if got := self.s.grman.get_coalesced_frame_data(img, &img.root_frame).buf; !bytes.Equal(got, data) {
		self.t.Fatalf("the data of the image is %d bytes that are not the expected %d bytes", len(got), len(data))
	}
}

func test_image_data() []byte {
	ans := make([]byte, 1024*8*4)
	for i := range ans {
		ans[i] = byte(i*7 + i/256)
	}
	return ans
}

func write_file(t *testing.T, dir, name string, data []byte) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func compress(t *testing.T, data []byte) []byte {
	var b bytes.Buffer
	w := zlib.NewWriter(&b)
	if _, err := w.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func file_exists(path string) bool {
	_, err := os.Stat(path)
	return !errors.Is(err, fs.ErrNotExist)
}

func TestLoadImagesFromFiles(t *testing.T) {
	st := new_file_test_state(t)
	data := test_image_data()
	dir := t.TempDir()
	path := write_file(t, dir, "image", data)
	if r := st.load('f', path, nil); r != ok_response {
		t.Fatalf("unexpected response: %q", r)
	}
	st.expect_image(data)
	if !file_exists(path) {
		t.Fatal("a file that is not temporary was removed")
	}
	// temporary files are removed if they have the right name, and they can be compressed
	path = write_file(t, dir, "tty-graphics-protocol-x", compress(t, data))
	st.load('t', path, func(g *GraphicsCommand) { g.Compressed = 'z' })
	st.expect_image(data)
	if file_exists(path) {
		t.Fatal("the temporary file was not removed")
	}
	// other files are not read as temporary files, not even via a link in a temporary directory
	link := filepath.Join(dir, "tty-graphics-protocol-link")
	if err := os.Symlink("/etc/hosts", link); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{write_file(t, dir, "other", data), link} {
		if r := st.load('t', path, nil); r != generic_file_error || !file_exists(path) {
			t.Fatalf("The file %s was read as a temporary file: %q", path, r)
		}
	}
	// a window of the file at an offset that is not aligned
	path = write_file(t, dir, "window", append(append([]byte("xxx"), data...), "yyyyy"...))
	st.load('f', path, func(g *GraphicsCommand) { g.Data_sz, g.Data_offset = uint32(len(data)), 3 })
	st.expect_image(data)
}

func num_open_fds(t *testing.T) int {
	entries, err := os.ReadDir("/dev/fd")
	if err != nil {
		t.Skip("cannot count the open files")
	}
	return len(entries)
}

func TestFailingToLoadImagesFromFiles(t *testing.T) {
	// All the failures of reading a file give the same response, so that programs cannot find out about the files
	st := new_file_test_state(t)
	data := test_image_data()
	dir := t.TempDir()
	path := write_file(t, dir, "image", data[:128])
	fifo := filepath.Join(dir, "fifo")
	if err := mkfifo(fifo); err != nil {
		t.Skip("cannot make a FIFO")
	}
	small := write_file(t, dir, "small", data[:7])
	for name, tc := range map[string]struct {
		path   string
		modify func(*GraphicsCommand)
	}{
		"truncated after the size given": {path, func(g *GraphicsCommand) { g.Data_sz = uint32(len(data)) }},
		"size not given":                 {path, nil},
		"offset past the end":            {path, func(g *GraphicsCommand) { g.Data_offset = 4096 }},
		"fifo":                           {fifo, nil},
		"directory":                      {dir, nil},
		"missing":                        {filepath.Join(dir, "does-not-exist"), nil},
		"too small":                      {small, nil},
		"too long":                       {strings.Repeat("a", 3000), nil},
	} {
		want := generic_file_error
		if name == "too long" {
			want = "\x1b_Gi=1;EINVAL:Filename too long\x1b\\"
		}
		if r := st.load('f', tc.path, tc.modify); r != want {
			t.Errorf("%s: got the response %q", name, r)
		}
	}
	// errors from decoding would also tell the program about the contents of the file
	not_compressed := write_file(t, dir, "not-compressed", data)
	for name, modify := range map[string]func(*GraphicsCommand){
		"zlib": func(g *GraphicsCommand) { g.Compressed = 'z' },
		"zstd": func(g *GraphicsCommand) { g.Compressed = 's' },
		"png":  func(g *GraphicsCommand) { g.Format = 100 },
	} {
		if r := st.load('f', not_compressed, modify); r != generic_file_error {
			t.Errorf("decoding %s: got the response %q", name, r)
		}
	}
	// the descriptors of the files that are not read are closed
	paths := []string{small, dir, filepath.Join(dir, "does-not-exist"), fifo}
	for _, p := range paths {
		st.load('f', p, nil)
	}
	before := num_open_fds(t)
	for range 64 {
		for _, p := range paths {
			st.load('f', p, nil)
		}
	}
	if after := num_open_fds(t); after != before {
		t.Fatalf("The number of open files went from %d to %d", before, after)
	}
}

func create_shm(t *testing.T, data []byte) string {
	m, err := shm.CreateTemp("kitty-vt-test-", uint64(len(data)))
	if err != nil {
		t.Skipf("cannot create shared memory: %s", err)
	}
	copy(m.Slice(), data)
	name := m.Name()
	if err = m.Close(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := shm.ShmUnlink(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Error(err)
		}
	})
	return name
}

func shm_exists(t *testing.T, name string) bool {
	m, err := shm.Open(name, 0)
	if err != nil {
		return false
	}
	if err = m.Close(); err != nil {
		t.Fatal(err)
	}
	return true
}

func TestLoadImagesFromSharedMemory(t *testing.T) {
	st := new_file_test_state(t)
	data := test_image_data()
	name := create_shm(t, data)
	if r := st.load('s', name, nil); r != ok_response {
		t.Fatalf("unexpected response: %q", r)
	}
	st.expect_image(data)
	if shm_exists(t, name) {
		t.Fatal("the shared memory object was not removed")
	}
	// a window at an offset that is not aligned
	name = create_shm(t, append(append([]byte("xxx"), data...), "yyyyy"...))
	st.load('s', name, func(g *GraphicsCommand) { g.Data_sz, g.Data_offset = uint32(len(data)), 3 })
	st.expect_image(data)
	if shm_exists(t, name) {
		t.Fatal("the shared memory object was not removed")
	}
	// names without the leading slash
	name = create_shm(t, data)
	if runtime.GOOS == "darwin" {
		// the kernel uses names verbatim, so without the slash the name is that of a different object, as with libc
		// shm_open(). Reading objects created without the slash is tested in kitty_tests/graphics.py
		if r := st.load('s', strings.TrimPrefix(name, "/"), nil); r != generic_file_error {
			t.Fatalf("got the response %q", r)
		}
		if !shm_exists(t, name) {
			t.Fatal("a different shared memory object was removed")
		}
	} else {
		if r := st.load('s', strings.TrimPrefix(name, "/"), nil); r != ok_response {
			t.Fatalf("unexpected response: %q", r)
		}
		st.expect_image(data)
		if shm_exists(t, name) {
			t.Fatal("the shared memory object was not removed")
		}
	}
	// an object smaller than the size given is also removed, and a missing one is not an error to remove
	name = create_shm(t, data[:64])
	if r := st.load('s', name, func(g *GraphicsCommand) { g.Data_sz = uint32(len(data)) }); r != generic_file_error {
		t.Fatalf("got the response %q", r)
	}
	if shm_exists(t, name) {
		t.Fatal("the shared memory object was not removed")
	}
	for _, name := range []string{"/kitty-vt-test-missing", "kitty-vt-test-missing-without-slash"} {
		if r := st.load('s', name, nil); r != generic_file_error {
			t.Fatalf("%s: got the response %q", name, r)
		}
	}
}

func TestUnsafeSharedMemoryNames(t *testing.T) {
	st := new_file_test_state(t)
	for _, name := range []string{"", "/", ".", "/..", "\x00x"} {
		if r := st.load('s', name, nil); r != generic_file_error {
			t.Fatalf("the name %q got the response %q", name, r)
		}
	}
	// sandboxed applications on macOS can only use names of the form group-id/name
	if runtime.GOOS == "darwin" {
		if err := shm.ValidateName("group-id/name"); err != nil {
			t.Fatalf("names of the form group-id/name must be accepted on macOS: %s", err)
		}
	}
	if shm.SHM_DIR == "" {
		return // shared memory objects are not files, so names cannot refer to files
	}
	// a name that refers to a file outside the directory must neither be read nor removed
	victim := filepath.Join(t.TempDir(), "victim")
	if err := os.WriteFile(victim, test_image_data(), 0o600); err != nil {
		t.Fatal(err)
	}
	rel, err := filepath.Rel(shm.SHM_DIR, victim)
	if err != nil {
		t.Fatal(err)
	}
	if r := st.load('s', rel, nil); r != generic_file_error {
		t.Fatalf("got the response %q", r)
	}
	if _, err := os.Stat(victim); err != nil {
		t.Fatalf("the file outside the shared memory directory was removed: %s", err)
	}
	// FIFOs must not block and symlinks must not be followed
	if _, err := os.Stat(shm.SHM_DIR); err != nil {
		t.Skipf("no shared memory directory: %s", err)
	}
	base := fmt.Sprintf("kitty-vt-test-%d-", os.Getpid())
	fifo, link := base+"fifo", base+"link"
	if err := mkfifo(filepath.Join(shm.SHM_DIR, fifo)); err != nil {
		t.Skipf("cannot create a FIFO: %s", err)
	}
	if err := os.Symlink(victim, filepath.Join(shm.SHM_DIR, link)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, x := range []string{fifo, link} {
			if err := os.Remove(filepath.Join(shm.SHM_DIR, x)); err != nil && !errors.Is(err, fs.ErrNotExist) {
				t.Error(err)
			}
		}
	})
	for _, name := range []string{fifo, link} {
		if r := st.load('s', name, nil); r != generic_file_error {
			t.Fatalf("%s: got the response %q", name, r)
		}
	}
	if _, err := os.Stat(victim); err != nil {
		t.Fatalf("the target of the symlink was removed: %s", err)
	}
}

func TestDefaultImageFilePolicy(t *testing.T) {
	for path, expected := range map[string]bool{
		"": false, "/": true, "/proc/self/environ": false, "/sys/x": false, "/dev/null": false, "/dev/shm": false,
		"/dev/shm/x": true, "/home/x/y.png": true, "/process": true,
	} {
		if actual := is_ok_to_read_image_path(path); actual != expected {
			t.Fatalf("%q: expected %v got %v", path, expected, actual)
		}
	}
	st := new_file_test_state(t)
	if r := st.load('f', "/dev/null", nil); r != generic_file_error {
		t.Fatalf("got the response %q", r)
	}
}

func TestImageFilePolicy(t *testing.T) {
	st := new_file_test_state(t)
	data := test_image_data()
	dir := t.TempDir()
	path := write_file(t, dir, "image", data)
	var path_checks, file_checks, deleted, log []string
	allow_path, allow_file := false, true
	st.s.ImageFilePolicy = ImageFilePolicy{
		OkToReadPath: func(p string) bool { path_checks = append(path_checks, p); return allow_path },
		OkToReadFile: func(p string, f *os.File) bool {
			file_checks = append(file_checks, p)
			if info, err := f.Stat(); err != nil || info.Size() != int64(len(data)) {
				t.Errorf("The file passed to the policy is not the image: %v", err)
			}
			return allow_file
		},
		DeleteTempFile: func(p string) { deleted = append(deleted, p) },
		LogError:       func(msg string) { log = append(log, msg) },
	}
	// a path that is refused is never opened, so the file is not checked
	if r := st.load('f', path, nil); r != generic_file_error {
		t.Fatalf("got the response %q", r)
	}
	if len(path_checks) != 1 || path_checks[0] != path || len(file_checks) != 0 || len(log) != 1 || !strings.Contains(log[0], "permission was denied") {
		t.Fatalf("path checks: %v file checks: %v log: %v", path_checks, file_checks, log)
	}
	// the file that was opened can be refused after the path was allowed
	allow_path, allow_file = true, false
	if r := st.load('f', path, nil); r != generic_file_error {
		t.Fatalf("got the response %q", r)
	}
	if len(file_checks) != 1 || file_checks[0] != path {
		t.Fatalf("file checks: %v", file_checks)
	}
	// and when both allow it is read, and the policy removes the temporary files
	allow_file = true
	if r := st.load('f', path, nil); r != ok_response {
		t.Fatalf("got the response %q", r)
	}
	st.expect_image(data)
	temp := write_file(t, dir, "tty-graphics-protocol-1", data)
	st.load('t', temp, nil)
	if len(deleted) != 1 || deleted[0] != temp || !file_exists(temp) {
		t.Fatalf("The temporary files that were deleted by the policy: %v", deleted)
	}
	// files refused by the path are not removed, and shared memory is not subject to the policy
	allow_path = false
	st.load('t', temp, nil)
	if len(deleted) != 1 {
		t.Fatalf("A temporary file that was refused was deleted: %v", deleted)
	}
	name := create_shm(t, data)
	if r := st.load('s', name, nil); r != ok_response {
		t.Fatalf("got the response %q", r)
	}
	// it is unlinked by the policy if that wants to
	var unlinked []string
	st.s.ImageFilePolicy.UnlinkSharedMemory = func(name string) { unlinked = append(unlinked, name) }
	name = create_shm(t, data)
	for range 2 {
		if r := st.load('s', name, nil); r != ok_response {
			t.Fatalf("got the response %q", r)
		}
	}
	if len(unlinked) != 2 || unlinked[0] != name || unlinked[1] != name {
		t.Fatalf("The shared memory objects that were unlinked by the policy: %v", unlinked)
	}
}

func TestPathInTempDir(t *testing.T) {
	dir := t.TempDir()
	if !is_path_in_temp_dir(filepath.Join(dir, "x")) || !is_path_in_temp_dir("/tmp/x") || is_path_in_temp_dir("") {
		t.Fatal("paths in the temporary directories were not recognized")
	}
	if is_path_in_temp_dir("/tmpdata/tty-graphics-protocol-x") || is_path_in_temp_dir("/dev/shmx") {
		t.Fatal("a directory whose name starts with that of a temporary directory is a temporary directory")
	}
	if home, err := os.UserHomeDir(); err == nil && !strings.HasPrefix(home, os.TempDir()) && is_path_in_temp_dir(filepath.Join(home, "x")) {
		t.Fatal("a path in the home directory is in a temporary directory")
	}
}

func TestOpenTempImageFile(t *testing.T) {
	// the temporary files of the kittens must be readable on every platform
	tf, err := images.CreateTempInRAM()
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(tf.Name())
	_ = tf.Close()
	f, err := open_temp_image_file(tf.Name())
	if err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	// no symlinks are followed below the temporary directory, as the path can change after it is resolved
	dir := t.TempDir()
	if err = os.Symlink("/etc", filepath.Join(dir, "dir")); err != nil {
		t.Fatal(err)
	}
	for _, relpath := range []string{"dir", "dir/hosts"} {
		if f, err := open_beneath(dir, relpath); err == nil {
			_ = f.Close()
			t.Fatalf("A symlink was followed: %s", relpath)
		}
	}
	// nor when removing files, which is done in their parent directory
	if fd, _, err := open_parent_beneath(dir, "dir/hosts"); err == nil {
		_ = unix.Close(fd)
		t.Fatal("A symlink to a directory was followed")
	}
	// removing a link removes only the link
	target := write_file(t, dir, "target", []byte("x"))
	link := filepath.Join(dir, "tty-graphics-protocol-link")
	if err = os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if err = DeleteTempImageFile(link); err != nil || file_exists(link) || !file_exists(target) {
		t.Fatalf("Failed to remove only the link: %v", err)
	}
}

func TestReadImageData(t *testing.T) {
	path := filepath.Join(t.TempDir(), "image")
	if err := os.WriteFile(path, []byte("0123456789"), 0o600); err != nil {
		t.Fatal(err)
	}
	var policy ImageFilePolicy
	for _, x := range []struct {
		path         string
		offset, size uint32
		max          uint64
		want         string
		ok           bool
	}{
		{path, 0, 0, 100, "0123456789", true},
		{path, 0, 0, 4, "0123", true},
		{path, 3, 2, 100, "34", true},
		{path + "x", 0, 0, 100, "", false},
		{filepath.Dir(path), 0, 0, 100, "", false},
		{strings.Repeat("x", max_image_filename_size+1), 0, 0, 100, "", false},
	} {
		data, _, ok, _ := policy.ReadImageData('f', x.path, x.offset, x.size, x.max)
		if string(data) != x.want || ok != x.ok {
			t.Fatalf("Unexpected result for %+v: %#v %v", x, string(data), ok)
		}
	}
	// verified files, as read by domains for clients that cannot access them
	for wrong, want := range map[string]string{"ok": "0123456789", "ctime": "", "system_id": ""} {
		if data, _, _, _ := policy.ReadImageData('F', with_file_metadata(t, path, wrong), 0, 0, 100); string(data) != want {
			t.Fatalf("Unexpected data with the metadata %s: %#v", wrong, string(data))
		}
	}
	policy.OkToReadPath = func(string) bool { return false }
	if _, _, ok, _ := policy.ReadImageData('f', path, 0, 0, 100); ok {
		t.Fatal("Read a file that is not allowed")
	}
}

func TestImageFilePolicyReadData(t *testing.T) {
	st := new_file_test_state(t)
	data := test_image_data()
	var deleted []string
	var opened, ok bool
	st.s.ImageFilePolicy = ImageFilePolicy{
		ReadData: func(transmission_type byte, name string, offset, size uint32, max_to_read uint64) ([]byte, bool, bool, bool) {
			if transmission_type != 't' || name != "/tty-graphics-protocol" || offset != 0 || size != 0 || max_to_read != uint64(len(data)) {
				t.Errorf("Unexpected arguments: %c %s %d %d %d", transmission_type, name, offset, size, max_to_read)
			}
			return bytes.Clone(data), opened, ok, false
		},
		DeleteTempFile: func(p string) { deleted = append(deleted, p) },
	}
	load := func(want string, num_deleted int) {
		t.Helper()
		if r := st.load('t', "/tty-graphics-protocol", nil); r != want || len(deleted) != num_deleted {
			t.Fatalf("got the response %q, deleted: %v", r, deleted)
		}
	}
	load(generic_file_error, 0)
	opened = true
	load(generic_file_error, 1)
	ok = true
	load(ok_response, 2)
	st.expect_image(data)
}
