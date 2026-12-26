// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package utils

import (
	"fmt"
	"net"
	"os"
	"strings"
)

var _ = fmt.Print

// The uid of the user running the process at the other end
func UidOfPeer(conn *net.UnixConn) (uid int, err error) {
	rc, err := conn.SyscallConn()
	if err != nil {
		return -1, err
	}
	var uerr error
	// not File(), which would make the socket blocking
	if err = rc.Control(func(fd uintptr) { uid, uerr = peer_uid(int(fd)) }); err == nil {
		err = uerr
	}
	return
}

func is_server_trusted(server_uid, our_uid int) bool {
	// root can use the programs of any user and can do everything any user can
	return our_uid == 0 || server_uid == our_uid || server_uid == 0
}

// Check that what is listening on an abstract UNIX socket is not run by another
// user. Such sockets have no permissions, so any user can listen on one once the program
// that did so earlier is gone. Does nothing for all other connections.
func CheckAbstractSocketServer(conn net.Conn, address string) error {
	c, ok := conn.(*net.UnixConn)
	if !ok || !strings.HasPrefix(address, "@") {
		return nil
	}
	uid, err := UidOfPeer(c)
	if err != nil {
		return fmt.Errorf("Failed to get the user that is listening on the socket %s with error: %w", address, err)
	}
	if !is_server_trusted(uid, os.Geteuid()) {
		return fmt.Errorf("Refusing to use the socket %s as another user, with the uid: %d, is listening on it", address, uid)
	}
	return nil
}
