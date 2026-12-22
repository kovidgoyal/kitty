// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package tty

import (
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

// OpenPty opens a pty, returning the file descriptor of the master and the slave. As kitty does, input is set to be UTF-8.
func OpenPty() (master int, slave *os.File, err error) {
	if master, err = unix.Open("/dev/ptmx", unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC, 0); err != nil {
		return -1, nil, err
	}
	var n int
	if err = unix.IoctlSetPointerInt(master, unix.TIOCSPTLCK, 0); err == nil {
		n, err = unix.IoctlGetInt(master, unix.TIOCGPTN)
	}
	if err == nil {
		slave, err = os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR|unix.O_NOCTTY, 0)
	}
	if err == nil {
		var t unix.Termios
		if err = Tcgetattr(int(slave.Fd()), &t); err == nil {
			t.Iflag |= unix.IUTF8
			err = Tcsetattr(int(slave.Fd()), TCSANOW, &t)
		}
		if err != nil {
			_ = slave.Close()
		}
	}
	if err != nil {
		_ = unix.Close(master)
		return -1, nil, err
	}
	return master, slave, nil
}
