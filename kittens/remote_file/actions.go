// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package remote_file

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/kovidgoyal/kitty/tools/cmd/domain"
	"github.com/kovidgoyal/kitty/tools/utils"
	"github.com/kovidgoyal/kitty/tools/utils/shlex"

	"golang.org/x/sys/unix"
)

type ControlMaster struct {
	conn            *SSHConnectionData
	remote_path     string
	tdir            string
	keep_local_copy bool
	last_synced     hash.Hash
	Dest            string
	LastErrorLog    string
}

func new_control_master(conn *SSHConnectionData, remote_path, dest string) *ControlMaster {
	return &ControlMaster{conn: conn, remote_path: remote_path, Dest: dest}
}

func (m *ControlMaster) check_call(argv []string) error {
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Stdin = nil
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("the ssh command: %s failed: %w with output: %s", strings.Join(argv, " "), err, string(out))
	}
	return nil
}

// connect creates the shared connection, if needed
func (m *ControlMaster) connect() (err error) {
	if m.conn.uses_control_master() {
		if err = m.check_call(append(m.conn.cmd_prefix(), "-o", "ControlMaster=auto", "-fN", m.conn.Hostname)); err != nil {
			return err
		}
		if err = m.check_call(append(m.conn.batch_cmd_prefix(), "-O", "check", m.conn.Hostname)); err != nil {
			return err
		}
	}
	return nil
}

func (m *ControlMaster) Start() (err error) {
	if err = m.connect(); err != nil {
		return err
	}
	if m.Dest == "" {
		if m.tdir, err = os.MkdirTemp("", "kitty-remote-file"); err != nil {
			return err
		}
		m.Dest = filepath.Join(m.tdir, filepath.Base(m.remote_path))
	}
	return nil
}

func (m *ControlMaster) Close() {
	if m.conn.uses_control_master() {
		argv := append(m.conn.batch_cmd_prefix(), "-O", "exit", m.conn.Hostname)
		cmd := exec.Command(argv[0], argv[1:]...)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = nil, nil, nil
		_ = cmd.Run()
	}
	if m.tdir != "" && !m.keep_local_copy {
		_ = os.RemoveAll(m.tdir)
	}
}

func (m *ControlMaster) IsAlive() bool {
	if !m.conn.uses_control_master() {
		return true
	}
	argv := append(m.conn.batch_cmd_prefix(), "-O", "check", m.conn.Hostname)
	return exec.Command(argv[0], argv[1:]...).Run() == nil
}

// create_staging_file creates a file next to dest to stage a download, named
// after dest so that any stray file can be identified. Unlike os.CreateTemp,
// it creates the file with mode 0666 so that the user's umask applies, giving
// it the same permissions as a newly created destination.
func create_staging_file(dest string) (*os.File, error) {
	for {
		f, err := os.OpenFile(utils.AtomicTempName(dest), os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o666)
		if !errors.Is(err, fs.ErrExist) {
			return f, err
		}
	}
}

// remove_on_signal arranges for path to be removed if the process is
// terminated by SIGINT, SIGTERM or SIGHUP, which would otherwise skip deferred
// cleanup, before re-raising the signal. The returned function cancels this.
func remove_on_signal(path string) (cancel func()) {
	var sigs []os.Signal
	for _, sig := range []os.Signal{unix.SIGINT, unix.SIGTERM, unix.SIGHUP} {
		if !signal.Ignored(sig) {
			sigs = append(sigs, sig)
		}
	}
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, sigs...)
	done, finished := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(finished)
		select {
		case sig := <-ch:
			if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
				fmt.Fprintln(os.Stderr, "Failed to remove partial download:", err)
			}
			signal.Reset(sig)
			if err := unix.Kill(os.Getpid(), sig.(syscall.Signal)); err != nil {
				fmt.Fprintln(os.Stderr, "Failed to re-raise signal:", err)
				os.Exit(1)
			}
		case <-done:
		}
	}()
	return func() {
		signal.Stop(ch)
		close(done)
		<-finished
	}
}

// can_replace reports whether existing can be replaced by renaming staged, a
// new file in the same directory, over it without losing anything: its inode
// identity (hard links), ownership, extended attributes, ACLs and file flags.
func can_replace(existing, staged *os.File) (bool, error) {
	est, err := existing.Stat()
	if err != nil {
		return false, err
	}
	sst, err := staged.Stat()
	if err != nil {
		return false, err
	}
	e, eok := est.Sys().(*syscall.Stat_t)
	s, sok := sst.Sys().(*syscall.Stat_t)
	if !est.Mode().IsRegular() || !eok || !sok || e.Nlink != 1 || e.Uid != s.Uid || e.Gid != s.Gid {
		return false, nil
	}
	return preserved_by_replacing(existing, staged)
}

// failure_recorder records the first error from writing to w, as exec.Cmd
// reports such errors poorly, for instance as a broken pipe from the child.
type failure_recorder struct {
	w   io.Writer
	err error
}

func (r *failure_recorder) Write(p []byte) (n int, err error) {
	if n, err = r.w.Write(p); err != nil && r.err == nil {
		r.err = err
	}
	return
}

// Precedes the contents of files downloaded from domains
const start_of_file = "KITTY_START_OF_FILE\n"

// Discards everything before the contents of the file, as the startup files of
// login shells, which are used for some domains, can output things.
type file_after_marker struct {
	w      io.Writer
	before []byte
	found  bool
}

func (f *file_after_marker) Write(p []byte) (int, error) {
	if f.found {
		return f.w.Write(p)
	}
	f.before = append(f.before, p...)
	_, data, found := bytes.Cut(f.before, []byte(start_of_file))
	if !found {
		// keep only what could be the start of the marker
		f.before = f.before[max(0, len(f.before)-len(start_of_file)+1):]
		return len(p), nil
	}
	f.found, f.before = true, nil
	if len(data) > 0 {
		if _, err := f.w.Write(data); err != nil {
			return 0, err
		}
	}
	return len(p), nil
}

// quote_for_login_shell quotes path for use as a word in a command line that is
// parsed by an unknown shell. Every byte that could be special is replaced by
// \0ooo, which the %b format of printf decodes.
func quote_for_login_shell(path string) string {
	ans := strings.Builder{}
	ans.WriteByte('\'')
	for _, b := range []byte(path) {
		switch {
		case 'a' <= b && b <= 'z', 'A' <= b && b <= 'Z', '0' <= b && b <= '9', strings.IndexByte("/._-", b) > -1:
			ans.WriteByte(b)
		default:
			fmt.Fprintf(&ans, `\0%03o`, b)
		}
	}
	ans.WriteByte('\'')
	return ans.String()
}

// remote_command returns the arguments for ssh to run script with sh, with path
// available to it as $p. ssh has the login shell of the remote user parse them,
// and shells disagree about quoting: fish treats \' as an escaped quote inside
// single quotes and csh ends quoted strings at newlines. So script must not
// contain quotes, other than double quotes, backslashes, newlines or
// exclamation marks and path is encoded. The period preserves trailing
// newlines, which $() strips.
func remote_command(script, path string) []string {
	return []string{"exec", "sh", "-c", `'p=$(printf "%b." "$1"); ` + script + `'`, "sh", quote_for_login_shell(path)}
}

// Runs a command that writes the remote file to output
func (m *ControlMaster) run_download(output, errs io.Writer) (cmdline []string, err error) {
	if m.conn.Domain != "" {
		cmd, err := domain.ShellCommandFor(m.conn.Domain)
		if err != nil {
			return nil, err
		}
		file := &file_after_marker{w: output}
		cmd.Stdin = strings.NewReader("echo " + strings.TrimSpace(start_of_file) + "; exec cat -- " + utils.QuoteStringForSH(m.remote_path) + "\n")
		cmd.Stdout, cmd.Stderr = file, errs
		if err = cmd.Run(); err == nil && !file.found {
			err = fmt.Errorf("no response from the shell in the domain %s", m.conn.Domain)
			fmt.Fprintln(errs, err)
		}
		return cmd.Args, err
	}
	argv := append(m.conn.batch_cmd_prefix(), m.conn.Hostname)
	argv = append(argv, remote_command(`exec cat -- "${p%.}"`, m.remote_path)...)
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Stdout, cmd.Stderr = output, errs
	return argv, cmd.Run()
}

// The returned function must be called after the command is run
func (m *ControlMaster) upload_command(data io.Reader, suppress_output bool) (*exec.Cmd, func(), error) {
	if m.conn.Domain != "" {
		cmd, err := domain.ShellCommandFor(m.conn.Domain)
		if err != nil {
			return nil, nil, err
		}
		var cleanup func()
		cmd.Stdin, cleanup = upload_script(m.remote_path, data)
		return cmd, cleanup, nil
	}
	prefix := m.conn.cmd_prefix()
	if !suppress_output {
		prefix = m.conn.batch_cmd_prefix()
	}
	argv := append(prefix, m.conn.Hostname)
	argv = append(argv, remote_command(`exec cat > "${p%.}"`, m.remote_path)...)
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Stdin = data
	return cmd, func() {}, nil
}

// A script for sh that creates the file at path. The data is part of the script,
// as shells can read more than the script from their STDIN.
func upload_script(path string, data io.Reader) (io.Reader, func()) {
	r, w := io.Pipe()
	go func() {
		_, err := fmt.Fprintf(w, "base64 -d > %s << 'KITTY_END_OF_FILE'\n", utils.QuoteStringForSH(path))
		buf := make([]byte, 57*1024) // a multiple of three, so that there is padding only at the end
		for err == nil {
			var n int
			n, err = io.ReadFull(data, buf)
			for chunk := range slices.Chunk(buf[:n], 57) {
				if _, werr := io.WriteString(w, base64.StdEncoding.EncodeToString(chunk)+"\n"); werr != nil {
					return
				}
			}
		}
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			_, err = io.WriteString(w, "KITTY_END_OF_FILE\n")
		}
		_ = w.CloseWithError(err)
	}()
	return r, func() { _ = r.Close() }
}

// Download copies the remote file to m.Dest. The destination is not modified
// unless the download succeeds. Normally the download is staged next to the
// destination and atomically renamed into place. When that would lose
// something, because the destination is not a regular file, has other hard
// links, a different owner, extended attributes, ACLs or file flags (or
// always, on platforms where these cannot be checked), or because its
// directory is not writable, it is instead written in place once the
// download is complete. In that case, an error while writing locally, such as running out
// of disk space, can leave the destination partially written.
func (m *ControlMaster) Download() (err error) {
	defer func() {
		if err != nil && m.LastErrorLog == "" {
			m.LastErrorLog = fmt.Sprintf("Failed to save to %s: %s", m.Dest, err)
		}
	}()
	dest, err := utils.EvalSymlinksThatExist(m.Dest)
	if err != nil {
		return err
	}
	// Open an existing destination before downloading so that permission
	// problems are reported up front. O_NONBLOCK prevents hanging on a FIFO
	// that has no reader. The destination is not truncated until later.
	out, err := os.OpenFile(dest, os.O_WRONLY|syscall.O_NONBLOCK, 0)
	switch {
	case err == nil:
		defer out.Close()
		// Writes to a FIFO or device should block, as before.
		if err = unix.SetNonblock(int(out.Fd()), false); err != nil {
			return err
		}
	case errors.Is(err, syscall.ENXIO):
		// Also returned for sockets and missing devices.
		if st, serr := os.Stat(dest); serr == nil && st.Mode()&fs.ModeNamedPipe != 0 {
			return fmt.Errorf("%s is a FIFO with no process reading from it", dest)
		}
		return err
	case !errors.Is(err, fs.ErrNotExist):
		return err
	}
	// staged_path is the name of the staging file while it exists on disk.
	var staged_path string
	defer func() {
		if staged_path != "" {
			if rerr := os.Remove(staged_path); rerr != nil {
				err = errors.Join(err, rerr)
			}
		}
	}()
	in_place := false
	staged, err := create_staging_file(dest)
	switch {
	case err == nil:
		staged_path = staged.Name()
		defer staged.Close()
		if out != nil {
			replaceable, err := can_replace(out, staged)
			if err != nil {
				return err
			}
			in_place = !replaceable
		}
	case out != nil:
		// The directory is not writable, but the destination is.
		in_place = true
		if staged, err = os.CreateTemp("", "kitty-download-"); err != nil {
			return err
		}
		staged_path = staged.Name()
		defer staged.Close()
	default:
		return err
	}
	if in_place {
		// Unlink the staging file now so nothing is left behind even if this
		// process is killed.
		if err = os.Remove(staged_path); err != nil {
			return err
		}
		staged_path = ""
	} else {
		defer remove_on_signal(staged_path)()
	}
	sink := &failure_recorder{w: staged}
	var output io.Writer = sink
	var downloaded hash.Hash
	if m.tdir != "" { // Only the editor uses a temporary copy owned by the master.
		downloaded = sha256.New()
		output = io.MultiWriter(sink, downloaded)
	}
	var stderr strings.Builder
	if cmdline, err := m.run_download(output, &stderr); err != nil {
		if sink.err != nil {
			return fmt.Errorf("failed to write the download to %s: %w", staged.Name(), sink.err)
		}
		m.LastErrorLog = fmt.Sprintf("Failed to read %s\nThe command: %s failed\n%s", utils.SanitizeName(m.remote_path), strings.Join(cmdline, " "), stderr.String())
		return err
	}
	if in_place {
		if err = write_in_place(out, staged); err != nil {
			return err
		}
	} else {
		if out != nil {
			st, err := out.Stat()
			if err != nil {
				return err
			}
			// Do not carry setuid/setgid over to new contents, as writing
			// to the file in place would clear them too.
			if err = staged.Chmod(st.Mode() & (fs.ModePerm | fs.ModeSticky)); err != nil {
				return err
			}
		}
		if err = staged.Sync(); err != nil {
			return err
		}
		if err = staged.Close(); err != nil {
			return err
		}
		if err = os.Rename(staged_path, dest); err != nil {
			return err
		}
		staged_path = ""
	}
	m.last_synced = downloaded
	return nil
}

func write_in_place(out, staged *os.File) error {
	if _, err := staged.Seek(0, io.SeekStart); err != nil {
		return err
	}
	st, err := out.Stat()
	if err != nil {
		return err
	}
	if st.Mode().IsRegular() {
		if err := out.Truncate(0); err != nil {
			return err
		}
	}
	if _, err := io.Copy(out, staged); err != nil {
		return err
	}
	if st.Mode().IsRegular() {
		if err := out.Sync(); err != nil {
			return err
		}
	}
	return out.Close()
}

// Upload sends local edits made since the download or last successful upload.
func (m *ControlMaster) Upload(suppress_output bool) error {
	f, err := os.Open(m.Dest)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	if m.last_synced != nil && bytes.Equal(h.Sum(nil), m.last_synced.Sum(nil)) {
		return nil
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	if !m.IsAlive() {
		return fmt.Errorf("SSH master process died")
	}
	// The editor can save again during an upload. Remember the bytes that are actually read.
	h.Reset()
	cmd, cleanup, err := m.upload_command(io.TeeReader(f, h), suppress_output)
	if err != nil {
		return err
	}
	defer cleanup()
	if !suppress_output {
		fmt.Println("Uploading changes to:", utils.SanitizeName(m.remote_path))
	}
	// Even a failed upload may have overwritten part of the remote file.
	m.last_synced = nil
	if suppress_output {
		out, err := cmd.CombinedOutput()
		if err != nil {
			m.LastErrorLog = fmt.Sprintf("Failed to write %s\nThe command: %s failed\n%s", utils.SanitizeName(m.remote_path), strings.Join(cmd.Args, " "), string(out))
			return err
		}
	} else {
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			return err
		}
	}
	m.last_synced = h
	return nil
}

// remote_hostname returns the remote machine's `hostname -f` output, or "" on failure.
// Mirrors Python's check_hostname_matches: strip the combined output, split on
// lines, drop empty lines, and take the last non-empty line.
func (m *ControlMaster) remote_hostname() string {
	if m.conn.Domain != "" {
		return ""
	}
	argv := append(m.conn.batch_cmd_prefix(), m.conn.Hostname, "hostname", "-f")
	out, err := exec.Command(argv[0], argv[1:]...).Output()
	if err != nil {
		return ""
	}
	last := ""
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			last = line
		}
	}
	return last
}

// get_editor mirrors kitty/utils.py:get_editor_from_env_vars: check $VISUAL then
// $EDITOR (shlex-split), then fall back to the first available editor from the
// exact candidate list used there, defaulting to "vim" if none are found on PATH.
func get_editor() []string {
	for _, env := range []string{"VISUAL", "EDITOR"} {
		if v := os.Getenv(env); v != "" {
			if parts, err := shlex.Split(v); err == nil && len(parts) > 0 {
				return parts
			}
		}
	}
	// Exact candidate list from kitty/utils.py get_editor_from_env_vars.
	for _, e := range []string{"vim", "nvim", "vi", "emacs", "hx", "kak", "micro", "nano", "vis"} {
		if p, err := exec.LookPath(e); err == nil {
			return []string{p}
		}
	}
	return []string{"vim"}
}

// edit_and_upload runs the edit loop and, if the final upload fails after the
// editor was started, keeps the local copy so the user's edits are not lost.
func edit_and_upload(master *ControlMaster, editor []string) error {
	editor_started, err := edit_loop(master, editor)
	if err != nil && editor_started {
		master.keep_local_copy = true
		return fmt.Errorf("%w\nYour edited file is saved at: %s", err, master.Dest)
	}
	return err
}

// edit_loop returns whether the editor was started, so callers can tell
// failures before editing from failures to upload the edits.
func edit_loop(master *ControlMaster, editor []string) (editor_started bool, err error) {
	st, err := os.Stat(master.Dest)
	if err != nil {
		return false, err
	}
	mtime := st.ModTime()
	// Mirrors main.py handle_action's edit branch: reset the terminal (clear
	// whatever the ask-menu/hostname-prompt phases drew) right before handing
	// the screen to the user's $EDITOR, and again once it exits.
	reset_terminal()
	argv := append(append([]string{}, editor...), master.Dest)
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Start(); err != nil {
		return false, err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	for {
		select {
		case <-done:
			reset_terminal()
			if err := master.Upload(false); err != nil {
				return true, fmt.Errorf("failed to upload %s: %w", master.remote_path, err)
			}
			return true, nil
		case <-time.After(100 * time.Millisecond):
			if st, err := os.Stat(master.Dest); err == nil && st.ModTime().After(mtime) {
				mtime = st.ModTime()
				_ = master.Upload(true)
			}
		}
	}
}
