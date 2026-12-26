// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package domain

import (
	"fmt"
	"os"
	"reflect"
	"slices"
	"time"

	"github.com/shirou/gopsutil/v4/process"
	"golang.org/x/sys/unix"

	"github.com/kovidgoyal/kitty/tools/tty"
	"github.com/kovidgoyal/kitty/tools/utils"
)

var _ = fmt.Print

// Variables so that tests can change them
var (
	// How long after some output the processes in a window are looked up, which
	// gives a shell the time to run a command or change its directory
	process_info_delay = 100 * time.Millisecond
	// The least time between looking them up, as it is slow
	process_info_interval = time.Second
)

const (
	// Longer than most systems allow for a single argument
	max_cmdline_size      = 256 * 1024
	max_process_info_size = 1024 * 1024
)

// Called when the processes in the window might have changed, with the mutex held
func (w *window) processes_changed() {
	w.process_info_settled = false
	w.schedule_process_info()
}

func (w *window) has_clients() bool { return w.attached != nil || len(w.viewers) > 0 }

// Look up the processes in the window soon, telling the clients if they
// changed. Must be called with the mutex held.
func (w *window) schedule_process_info() {
	if !w.has_clients() || w.process_info_scheduled {
		return
	}
	w.process_info_scheduled = true
	time.AfterFunc(max(process_info_delay, time.Until(w.last_process_info_at.Add(process_info_interval))), w.update_process_info)
}

func (w *window) update_process_info() {
	info := w.process_info()
	w.mu.Lock()
	defer w.mu.Unlock()
	w.process_info_scheduled = false
	w.last_process_info_at = time.Now()
	if !w.has_clients() || w.ended {
		return
	}
	if w.has_slow_client() {
		// it is told of the processes there are once it has caught up
		w.process_info_settled = false
		w.schedule_process_info()
		return
	}
	if changed := w.sent_process_info == nil || !reflect.DeepEqual(*w.sent_process_info, info); changed {
		w.sent_process_info = &info
		if w.attached != nil {
			w.attached.client.send_event(event_process_info, info)
		}
		for _, v := range w.viewers {
			v.client.send_event(event_process_info, info)
		}
		w.process_info_settled = false
	}
	if !w.process_info_settled {
		// A program can change its directory or run another without any
		// output, so look again until nothing has changed
		w.process_info_settled = true
		w.schedule_process_info()
	}
}

func (w *window) has_slow_client() bool {
	is_slow := func(a *attachment) bool { return a.client.out.num_pending() > max_process_info_size }
	return (w.attached != nil && is_slow(w.attached)) || slices.ContainsFunc(w.viewers, is_slow)
}

// Command lines can be megabytes long and there can be any number of
// processes, which can be run by other users. So only some are read. They are to be
// used for the most relevant processes first.
type process_reader struct {
	// How much more can be sent and how much more can be read
	available, readable int
	describe            func(pid int) ProcessInfo
}

func new_process_reader() *process_reader {
	return &process_reader{available: max_process_info_size, readable: 16 * max_process_info_size, describe: describe_process}
}

func (r *process_reader) read(pid int) (ans ProcessInfo) {
	ans = r.describe(pid)
	r.available -= len(ans.Cwd) + 64
	size := 0
	for _, arg := range ans.Cmdline {
		size += len(arg) + 8
	}
	r.readable -= size
	if size > min(r.available, max_cmdline_size) {
		ans.Cmdline = nil // as for processes of other users. A part of it would be misleading.
	} else {
		r.available -= size
	}
	return
}

// The newest ones are kept, pids has them last
func (r *process_reader) read_newest(pids []int) (ans []ProcessInfo) {
	for _, pid := range slices.Backward(pids) {
		if r.available <= 0 || r.readable <= 0 {
			break
		}
		ans = append(ans, r.read(pid))
	}
	slices.Reverse(ans)
	return
}

func describe_process(pid int) (ans ProcessInfo) {
	ans.Pid = pid
	// errors mean that the process ended or is run by another user
	if p, err := process.NewProcess(int32(pid)); err == nil {
		ans.Cmdline, _ = p.CmdlineSlice()
		ans.Cwd, _ = p.Cwd()
	}
	return
}

func (w *window) foreground_process_group() (ans int, err error) {
	err = w.with_pty(func(fd int) (err error) {
		ans, err = unix.IoctlGetInt(fd, unix.TIOCGPGRP)
		return
	})
	return
}

func (w *window) process_info() (ans process_info_event) {
	root := w.pid
	r := new_process_reader()
	ans = process_info_event{Uid: w.uid, Root: r.read(root)}
	foreground, err := w.foreground_process_group()
	if err != nil || foreground <= 0 {
		return
	}
	pids, err := process.Pids()
	if err != nil {
		return
	}
	slices.Sort(pids)
	var in_foreground, in_background []int
	for _, p := range pids {
		pid := int(p)
		// the program of a window is the leader of a session
		if sid, err := unix.Getsid(pid); err != nil || sid != root {
			continue
		}
		if pgid, err := unix.Getpgid(pid); err != nil {
			continue
		} else if pgid == foreground {
			in_foreground = append(in_foreground, pid)
		} else {
			in_background = append(in_background, pid)
		}
	}
	ans.Foreground = r.read_newest(in_foreground)
	ans.Background = r.read_newest(in_background)
	return
}

// The working directory of the root, oldest foreground or newest foreground process
func (w *window) cwd_of_process(which string) string {
	info := w.process_info()
	if n := len(info.Foreground); n > 0 && which != "root" {
		if cwd := info.Foreground[utils.IfElse(which == "oldest", 0, n-1)].Cwd; cwd != "" {
			return cwd
		}
	}
	return info.Root.Cwd
}

// Run f with the file descriptor of the pty. Not using Fd(), which can make it blocking.
func (w *window) with_pty(f func(fd int) error) error {
	rc, err := w.master.SyscallConn()
	if err != nil {
		return err
	}
	if cerr := rc.Control(func(fd uintptr) { err = f(int(fd)) }); cerr != nil {
		return cerr
	}
	return err
}

func (w *window) save_termios() error {
	return w.with_pty(func(fd int) error { return tty.Tcgetattr(fd, &w.initial_termios) })
}

func (w *window) reset_termios() error {
	return w.with_pty(func(fd int) error { return tty.Tcsetattr(fd, tty.TCSANOW, &w.initial_termios) })
}

// Send the signal the terminal is configured to for the key, or if there is
// none, the key itself
func (w *window) signal_key(key byte) error {
	var t unix.Termios
	if err := w.with_pty(func(fd int) error { return tty.Tcgetattr(fd, &t) }); err != nil {
		return err
	}
	var sig unix.Signal
	if t.Lflag&unix.ISIG != 0 {
		switch key {
		case t.Cc[unix.VINTR]:
			sig = unix.SIGINT
		case t.Cc[unix.VSUSP]:
			sig = unix.SIGTSTP
		case t.Cc[unix.VQUIT]:
			sig = unix.SIGQUIT
		}
	}
	if sig == 0 {
		select {
		case w.replies <- []byte{key}:
		default: // as for replies
		}
		return nil
	}
	pgrp, err := w.foreground_process_group()
	if err != nil {
		return err
	}
	if pgrp <= 0 {
		return fmt.Errorf("The window has no foreground process group")
	}
	return unix.Kill(-pgrp, sig)
}

// Signal the newest process in the foreground
func (w *window) signal_foreground_process(names []string) error {
	signals := make([]unix.Signal, len(names))
	for i, name := range names {
		// names as signal numbers depend on the OS
		if signals[i] = unix.SignalNum(name); signals[i] == 0 {
			return protocol_error(err_bad_request, "Unknown signal: %#v", name)
		}
	}
	pid := w.pid
	if f := w.process_info().Foreground; len(f) > 0 {
		pid = f[len(f)-1].Pid
	} else if w.has_exited() {
		return protocol_error(err_failed, "There is no program running in the window") // the pid can have been re-used
	}
	for _, s := range signals {
		if err := unix.Kill(pid, s); err != nil {
			return os.NewSyscallError("kill", err)
		}
	}
	return nil
}
