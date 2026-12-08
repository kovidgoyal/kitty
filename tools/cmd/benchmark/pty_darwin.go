// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package benchmark

import (
	"bytes"
	"os"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// Open a pty, returning the file descriptor of the master and the slave
func open_pty() (master int, slave *os.File, err error) {
	if master, err = unix.Open("/dev/ptmx", unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC, 0); err != nil {
		return -1, nil, err
	}
	var name [128]byte
	if err = unix.IoctlSetInt(master, unix.TIOCPTYGRANT, 0); err == nil {
		if err = unix.IoctlSetInt(master, unix.TIOCPTYUNLK, 0); err == nil {
			// unix has no function to get the name of the slave
			if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(master), unix.TIOCPTYGNAME, uintptr(unsafe.Pointer(&name[0]))); e != 0 {
				err = e
			} else {
				slave, err = os.OpenFile(string(name[:bytes.IndexByte(name[:], 0)]), os.O_RDWR|unix.O_NOCTTY, 0)
			}
		}
	}
	if err != nil {
		_ = unix.Close(master)
		return -1, nil, err
	}
	return master, slave, nil
}
