// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package remote_file

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"hash"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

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

func (m *ControlMaster) Start() (err error) {
	if !m.conn.IsSSHKitten {
		if err = m.check_call(append(m.conn.cmd_prefix(), "-o", "ControlMaster=auto", "-fN", m.conn.Hostname)); err != nil {
			return err
		}
		if err = m.check_call(append(m.conn.batch_cmd_prefix(), "-O", "check", m.conn.Hostname)); err != nil {
			return err
		}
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
	if !m.conn.IsSSHKitten {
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
	if m.conn.IsSSHKitten {
		return true
	}
	argv := append(m.conn.batch_cmd_prefix(), "-O", "check", m.conn.Hostname)
	return exec.Command(argv[0], argv[1:]...).Run() == nil
}

func (m *ControlMaster) Download() error {
	dest, err := utils.EvalSymlinksThatExist(m.Dest)
	if err != nil {
		return err
	}
	original, err := os.Stat(dest)
	if err == nil {
		if !original.Mode().IsRegular() {
			return fmt.Errorf("%s is not a regular file", dest)
		}
		if err := unix.Access(dest, unix.W_OK); err != nil {
			return &os.PathError{Op: "write", Path: dest, Err: err}
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	// Stage next to the destination for an atomic rename. A private directory
	// lets os.Create apply the user's umask to newly downloaded files.
	staging, err := os.MkdirTemp(filepath.Dir(dest), ".kitty-download-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(staging)
	f, err := os.Create(filepath.Join(staging, "download"))
	if err != nil {
		return err
	}
	defer f.Close()
	argv := append(m.conn.batch_cmd_prefix(), m.conn.Hostname, "cat", shlex.Quote(m.remote_path))
	cmd := exec.Command(argv[0], argv[1:]...)
	// Have exec.Command report any local write error from copying stdout.
	cmd.Stdout = io.MultiWriter(f)
	var downloaded hash.Hash
	if m.tdir != "" { // Only the editor uses a temporary copy owned by the master.
		downloaded = sha256.New()
		cmd.Stdout = io.MultiWriter(f, downloaded)
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		m.LastErrorLog = fmt.Sprintf("The command: %s failed\n%s", strings.Join(argv, " "), stderr.String())
		return err
	}
	if original != nil {
		if err := f.Chmod(original.Mode().Perm()); err != nil {
			return err
		}
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), dest); err != nil {
		return err
	}
	m.last_synced = downloaded
	return nil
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
	prefix := m.conn.cmd_prefix()
	if !suppress_output {
		prefix = m.conn.batch_cmd_prefix()
	}
	argv := append(prefix, m.conn.Hostname, "cat", ">", shlex.Quote(m.remote_path))
	if !suppress_output {
		fmt.Println(strings.Join(argv, " "))
	}
	// The editor can save again during an upload. Remember the bytes SSH actually reads.
	h.Reset()
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Stdin = io.TeeReader(f, h)
	// Even a failed upload may have overwritten part of the remote file.
	m.last_synced = nil
	if suppress_output {
		out, err := cmd.CombinedOutput()
		if err != nil {
			m.LastErrorLog = fmt.Sprintf("The command: %s failed\n%s", strings.Join(argv, " "), string(out))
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
	if m.conn.IsSSHKitten {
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
