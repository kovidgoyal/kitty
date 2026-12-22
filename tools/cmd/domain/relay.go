// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"sync"
	"time"

	"github.com/kovidgoyal/kitty/tools/utils"
)

var _ = fmt.Print

// The socket programs in a session use for remote control, that is, the value
// of KITTY_LISTEN_ON. It forwards connections to whichever kitty controls the
// session at the time, as programs outlive the kitty that ran them.
type relay struct {
	path string
	// The address on which the kitty to forward to listens, empty if there is none
	target func() string
	log    func(string, ...any)

	mu     sync.Mutex
	socket *net.UnixListener
	info   fs.FileInfo
	closed chan struct{}
}

func new_relay(domain Address, session string, socket *net.UnixListener, exists bool, target func() string, log func(string, ...any)) (*relay, error) {
	dir, err := sockets_dir()
	if err != nil {
		return nil, err
	}
	h := sha256.Sum256([]byte(session))
	ans := &relay{path: dir + "/" + domain.hash() + "-" + hex.EncodeToString(h[:4]), target: target, log: log, closed: make(chan struct{})}
	if err = check_socket_path(ans.path); err != nil {
		return nil, err
	}
	if socket == nil {
		err = ans.listen()
	} else {
		ans.socket = socket
		if exists {
			if st, serr := os.Lstat(ans.path); serr == nil {
				ans.info = st
			}
		}
		go ans.accept(socket)
	}
	if err != nil {
		return nil, err
	}
	go ans.keep_socket()
	return ans, nil
}

func (r *relay) address() string { return "unix:" + r.path }

// Must be called with the mutex held, except when creating the relay
func (r *relay) listen() error {
	if err := remove_socket(r.path); err != nil {
		return err
	}
	s, err := net.ListenUnix("unix", &net.UnixAddr{Name: r.path, Net: "unix"})
	if err != nil {
		return err
	}
	s.SetUnlinkOnClose(false)
	if err = os.Chmod(r.path, 0o600); err == nil {
		r.info, err = os.Lstat(r.path)
	}
	if err != nil {
		_ = s.Close()
		return err
	}
	r.socket = s
	go r.accept(s)
	return nil
}

// As for the socket of the domain, see listener.keep_socket()
func (r *relay) keep_socket() {
	t := time.NewTicker(check_socket_every)
	defer t.Stop()
	for {
		select {
		case <-r.closed:
			return
		case <-t.C:
			r.restore_socket()
		}
	}
}

func (r *relay) restore_socket() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.is_closed() || same_file(r.path, r.info) {
		return
	}
	if _, err := sockets_dir(); err == nil {
		old := r.socket
		if err = r.listen(); err == nil {
			_ = old.Close()
		}
	}
}

func (r *relay) is_closed() bool {
	select {
	case <-r.closed:
		return true
	default:
		return false
	}
}

func (r *relay) close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.is_closed() {
		return
	}
	close(r.closed)
	_ = r.socket.Close()
	if same_file(r.path, r.info) {
		_ = os.Remove(r.path)
	}
}

func (r *relay) accept(s *net.UnixListener) {
	for {
		conn, err := s.AcceptUnix()
		if err == nil {
			go r.forward(conn)
		} else if errors.Is(err, net.ErrClosed) {
			return
		} else {
			// such as too many open files
			time.Sleep(50 * time.Millisecond)
		}
	}
}

func (r *relay) forward(conn *net.UnixConn) {
	defer func() { _ = conn.Close() }()
	if err := check_peer(conn); err != nil {
		r.log("Refused a remote control connection: %s", err)
		return
	}
	address := r.target()
	if address == "" {
		return
	}
	network, address, err := utils.ParseSocketAddress(address)
	if err != nil {
		r.log("Cannot forward remote control: %s", err)
		return
	}
	kitty, err := net.DialTimeout(network, address, 10*time.Second)
	if err != nil {
		r.log("Failed to connect to kitty for remote control with error: %s", err)
		return
	}
	defer func() { _ = kitty.Close() }()
	done := make(chan struct{}, 2)
	forward := func(to, from net.Conn) {
		_, err := io.Copy(to, from)
		c, ok := to.(interface{ CloseWrite() error })
		if err != nil || !ok || c.CloseWrite() != nil {
			_ = to.Close()
			_ = from.Close()
		}
		done <- struct{}{}
	}
	go forward(kitty, conn)
	go forward(conn, kitty)
	<-done
	<-done
}
