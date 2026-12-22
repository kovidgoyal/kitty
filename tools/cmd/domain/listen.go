// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package domain

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/kovidgoyal/kitty/tools/utils"
)

var _ = fmt.Print

// How often to check that the socket has not been removed. A variable so that tests can change it.
var check_socket_every = 30 * time.Second

var err_already_running = errors.New("A daemon for this domain is already running")

// Written to the lock file, to find the domains that are running
type lock_info struct {
	Address string `json:"address"`
	Pid     int    `json:"pid"`
}

// Listens on the socket of a domain. A lock file next to the socket ensures
// that there is only one daemon and tells if the socket was left behind by one
// that crashed. Abstract sockets need none of that.
type listener struct {
	address Address
	path    string
	mu      sync.Mutex
	socket  *net.UnixListener
	// To check that the files at the paths are the ones that were created
	socket_info, lock_file_info fs.FileInfo
	lock                        *os.File
	closed                      bool
	// Set when there is a file to be removed on exit
	registration_path string
	stop_checking     chan struct{}
}

func (l *listener) lock_path() string { return l.path + lock_suffix }

func listen(address Address) (l *listener, err error) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" { // see peer_uid() and OpenPty()
		return nil, fmt.Errorf("Domains are only supported on Linux and macOS, not on %s", runtime.GOOS)
	}
	l = &listener{address: address, stop_checking: make(chan struct{})}
	if l.path, err = address.socket_path(); err != nil {
		return nil, err
	}
	if !address.is_abstract() {
		if err = l.acquire_lock(); err != nil {
			return nil, err
		}
	}
	if err = l.listen(); err != nil {
		if l.lock != nil {
			remove_empty_log(address)
		}
		l.release_lock()
		return nil, err
	}
	l.register()
	if !address.is_abstract() {
		go l.keep_socket()
	}
	return l, nil
}

func same_file(path string, st fs.FileInfo) bool {
	q, err := os.Lstat(path)
	return err == nil && os.SameFile(q, st)
}

// For unix: addresses the file can be something unrelated, such as Cargo.lock
func check_lock_file(f *os.File, st fs.FileInfo) error {
	var info lock_info
	is_ours := false
	if s, ok := st.Sys().(*syscall.Stat_t); ok && st.Mode().IsRegular() && owned_by_us(st) && s.Nlink == 1 {
		if is_ours = st.Size() == 0; !is_ours && st.Size() < 64*1024 {
			data := make([]byte, st.Size())
			if _, err := f.ReadAt(data, 0); err != nil {
				return err
			}
			is_ours = json.Unmarshal(data, &info) == nil && info.Address != "" && info.Pid > 0
		}
	}
	if !is_ours {
		return fmt.Errorf("%s exists and is not the lock file of a domain, refusing to replace it", f.Name())
	}
	return nil
}

func (l *listener) acquire_lock() error {
	for {
		f, err := os.OpenFile(l.lock_path(), os.O_RDWR|os.O_CREATE|unix.O_NOFOLLOW, 0o600)
		if err != nil {
			return err
		}
		for {
			if err = unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); !errors.Is(err, unix.EINTR) {
				break
			}
		}
		if err != nil {
			_ = f.Close()
			if errors.Is(err, unix.EWOULDBLOCK) {
				return err_already_running
			}
			return fmt.Errorf("Failed to lock %s with error: %w", l.lock_path(), err)
		}
		st, err := f.Stat()
		if err != nil {
			_ = f.Close()
			return err
		}
		if !same_file(l.lock_path(), st) {
			// it was removed by the previous daemon, which was exiting
			_ = f.Close()
			continue
		}
		if err = check_lock_file(f, st); err != nil {
			_ = f.Close()
			return err
		}
		l.lock, l.lock_file_info = f, st
		data, err := json.Marshal(lock_info{l.address.String(), os.Getpid()})
		if err == nil {
			if err = f.Truncate(0); err == nil {
				_, err = f.WriteAt(data, 0)
			}
		}
		if err != nil {
			l.release_lock()
			return err
		}
		return nil
	}
}

// Allow the domain to be found by registered_domains(). Not being able to do so
// does not prevent it from being used.
func (l *listener) register() {
	if l.address.Scheme != "unix" {
		return
	}
	if path, err := l.address.registration_path(); err == nil {
		if data, err := json.Marshal(lock_info{l.address.String(), os.Getpid()}); err == nil && utils.AtomicWriteFile(path, bytes.NewReader(data), 0o600) == nil {
			l.registration_path = path
		}
	}
}

func (l *listener) release_lock() {
	if l.lock != nil {
		if same_file(l.lock_path(), l.lock_file_info) {
			_ = os.Remove(l.lock_path())
		}
		_ = l.lock.Close()
		l.lock = nil
	}
}

func (l *listener) listen() (err error) {
	if !l.address.is_abstract() {
		if err = remove_socket(l.path); err != nil {
			return err
		}
	}
	s, err := net.ListenUnix("unix", &net.UnixAddr{Name: l.path, Net: "unix"})
	if err != nil {
		if errors.Is(err, unix.EADDRINUSE) {
			return err_already_running
		}
		return err
	}
	// the path can be that of the socket of another daemon by then
	s.SetUnlinkOnClose(false)
	if !l.address.is_abstract() {
		if err = os.Chmod(l.path, 0o600); err == nil {
			l.socket_info, err = os.Lstat(l.path)
		}
		if err != nil {
			_ = s.Close()
			return err
		}
	}
	l.socket = s
	return nil
}

// Listen again if the socket is removed, for example by something that cleans
// up files, as otherwise the windows could never be attached to again
func (l *listener) keep_socket() {
	t := time.NewTicker(check_socket_every)
	defer t.Stop()
	for {
		select {
		case <-l.stop_checking:
			return
		case <-t.C:
			l.restore_socket()
		}
	}
}

func (l *listener) restore_socket() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed || (same_file(l.path, l.socket_info) && same_file(l.lock_path(), l.lock_file_info)) {
		return
	}
	if l.address.Scheme == "local" {
		if _, err := sockets_dir(); err != nil {
			return
		}
	} else if _, err := os.Stat(filepath.Dir(l.path)); err != nil {
		return
	}
	if !same_file(l.lock_path(), l.lock_file_info) {
		// Fails if another daemon was started since, which then owns the path
		old := l.lock
		if err := l.acquire_lock(); err != nil {
			l.lock = old
			return
		}
		_ = old.Close()
	}
	old := l.socket
	if !same_file(l.path, l.socket_info) && l.listen() == nil {
		_ = old.Close()
	}
}

// Returns an error only after close()
func (l *listener) accept() (*net.UnixConn, error) {
	for {
		l.mu.Lock()
		s, closed := l.socket, l.closed
		l.mu.Unlock()
		if closed {
			return nil, net.ErrClosed
		}
		conn, err := s.AcceptUnix()
		if err == nil {
			return conn, nil
		}
		if !errors.Is(err, net.ErrClosed) {
			// such as too many open files
			time.Sleep(50 * time.Millisecond)
		}
	}
}

func (l *listener) close() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return
	}
	l.closed = true
	close(l.stop_checking)
	// before another daemon can start, as the log is then in use by that
	if l.address.is_abstract() || (l.lock != nil && same_file(l.lock_path(), l.lock_file_info)) {
		remove_empty_log(l.address)
	}
	_ = l.socket.Close()
	if l.registration_path != "" {
		_ = os.Remove(l.registration_path)
	}
	if !l.address.is_abstract() && same_file(l.path, l.socket_info) {
		_ = os.Remove(l.path)
	}
	l.release_lock()
}
