// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package remote_file

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"unicode/utf8"

	"github.com/kovidgoyal/kitty/tools/utils"
	"github.com/kovidgoyal/kitty/tools/utils/shlex"

	"golang.org/x/sys/unix"
)

func TestParseConnData(t *testing.T) {
	c, err := parse_conn_data(`["ssh", "myhost", 2222, "/id/file"]`)
	if err != nil {
		t.Fatal(err)
	}
	if c.Binary != "ssh" || c.Hostname != "myhost" || c.Port != 2222 || c.IdentityFile != "/id/file" || c.IsSSHKitten {
		t.Fatalf("bad conn data: %+v", c)
	}

	c, err = parse_conn_data(`["ssh", "shorthost"]`)
	if err != nil || c.Port != 0 || c.IdentityFile != "" {
		t.Fatalf("optional fields: %+v err=%v", c, err)
	}

	raw := fmt.Sprintf(`["%s", "kitten", "ssh", "-t", "somehost", "cmd"]`, is_ssh_kitten_sentinel)
	c, err = parse_conn_data(raw)
	if err != nil {
		t.Fatal(err)
	}
	if !c.IsSSHKitten || c.Hostname != "cmd" || !slices.Equal(c.SSHKittenCmdline, []string{"kitten", "ssh"}) {
		t.Fatalf("ssh kitten form: %+v", c)
	}
}

func TestParseConnDataSSHDomain(t *testing.T) {
	for address, expected := range map[string]struct {
		host    string
		options []string
	}{
		"ssh://h":                                    {"h", []string{"-T"}},
		"ssh://a%40b@h:22/x%20y -J 'a b'":            {"h", []string{"-J", "a b", "-T", "-l", "a@b", "-p", "22"}},
		"ssh://u@[::1]:2/x":                          {"::1", []string{"-T", "-l", "u", "-p", "2"}},
		"ssh://h -F cfg -oPort=2 -S ctl -ldb":        {"h", []string{"-F", "cfg", "-o", "Port=2", "-l", "db", "-T"}},
		"ssh://h --kitten login_shell=sh -A":         {"h", []string{"-A", "-T"}},
		"ssh://h --kitten 'remote_file_command=a b'": {"h", []string{"-T"}},
		"ssh://h -MMA -o ControlMaster=no":           {"h", []string{"-A", "-o", "ControlMaster=no", "-T"}},
	} {
		raw, err := json.Marshal([]string{is_domain_sentinel, address})
		if err != nil {
			t.Fatal(err)
		}
		c, err := parse_conn_data(string(raw))
		if err != nil {
			t.Fatal(err)
		}
		options := append([]string{"-o", "RemoteCommand=none", "-o", "ClearAllForwardings=yes"}, expected.options...)
		if c.Hostname != expected.host || !slices.Equal(c.SSHOptions, options) || !c.uses_control_master() {
			t.Errorf("Unexpected connection data for %s: %+v", address, c)
		}
		expected_tail := append([]string{"-o", "ControlMaster=auto"}, options...)
		if p := c.cmd_prefix(); !slices.Equal(p[len(p)-len(expected_tail):], expected_tail) {
			t.Errorf("Options missing from the command for %s: %q", address, p)
		}
	}
}

func TestCmdPrefixes(t *testing.T) {
	c := &SSHConnectionData{Binary: "ssh", Hostname: "h", Port: 2222, IdentityFile: "/id"}
	p := c.cmd_prefix()
	want := []string{
		"ssh", "-o", fmt.Sprintf("ControlPath=~/.ssh/kitty-rf-%d-%%C", os.Getpid()),
		"-o", "TCPKeepAlive=yes", "-o", "ControlPersist=yes", "-o", "RemoteCommand=none", "-p", "2222", "-i", "/id",
	}
	if !slices.Equal(p, want) {
		t.Fatalf("cmd_prefix:\n got %q\nwant %q", p, want)
	}
	b := c.batch_cmd_prefix()
	if !slices.Equal(b, append(slices.Clone(want), "-o", "BatchMode=yes")) {
		t.Fatalf("batch_cmd_prefix: %q", b)
	}
	sk := &SSHConnectionData{IsSSHKitten: true, SSHKittenCmdline: []string{"kitten", "ssh"}}
	if !slices.Equal(sk.batch_cmd_prefix(), []string{"kitten", "ssh"}) {
		t.Fatalf("ssh-kitten batch prefix must not add BatchMode: %q", sk.batch_cmd_prefix())
	}
}

func TestHostnameMatches(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want bool
	}{
		{"foo", "foo", true},
		{"foo.example.com", "foo.local", true},
		{"foo", "bar", false},
	} {
		if hostname_matches(tc.a, tc.b) != tc.want {
			t.Fatalf("hostname_matches(%q, %q) != %v", tc.a, tc.b, tc.want)
		}
	}
}

func TestAutoRenameDest(t *testing.T) {
	taken := map[string]bool{"/x/a.txt": true, "/x/a-1.txt": true}
	got := auto_rename_dest("/x/a.txt", func(p string) bool { return taken[p] })
	if got != "/x/a-2.txt" {
		t.Fatalf("auto_rename_dest: %q", got)
	}
}

func TestAutoRenameDotfile(t *testing.T) {
	taken := map[string]bool{"/x/.bashrc": true}
	got := auto_rename_dest("/x/.bashrc", func(p string) bool { return taken[p] })
	if got != "/x/.bashrc-1" {
		t.Fatalf("auto_rename_dest dotfile: got %q, want /x/.bashrc-1", got)
	}
}

func TestParseConnDataSSHKittenEdge(t *testing.T) {
	// ssh-kitten with exactly 1 cmdline item after sentinel should result in empty SSHKittenCmdline
	raw := fmt.Sprintf(`["%s", "onlyitem"]`, is_ssh_kitten_sentinel)
	c, err := parse_conn_data(raw)
	if err != nil {
		t.Fatal(err)
	}
	if !c.IsSSHKitten || c.Hostname != "onlyitem" || len(c.SSHKittenCmdline) != 0 {
		t.Fatalf("ssh kitten edge case (single item): %+v, SSHKittenCmdline=%v", c, c.SSHKittenCmdline)
	}
}

func TestPythonSplitExt(t *testing.T) {
	// Table-driven test for pythonSplitExt matching os.path.splitext semantics.
	// Expected values from Python 3: python3 -c "import os; print(os.path.splitext(f))" for each.
	// Reference run: 2026-08-12
	for _, tc := range []struct {
		input    string
		wantBase string
		wantExt  string
	}{
		// Dotfiles with no extension in remainder (leading dots only)
		{".bashrc", ".bashrc", ""},
		{"..bashrc", "..bashrc", ""},
		{"...", "...", ""},
		{"..", "..", ""},
		{"....txt", "....txt", ""}, // 4 leading dots, then "txt" with no dot

		// Dotfiles with extension in remainder
		{".bashrc.bak", ".bashrc", ".bak"},

		// Normal files
		{"a.b.c", "a.b", ".c"},
		{"a.txt", "a", ".txt"},
		{"plain", "plain", ""},
	} {
		base, ext := pythonSplitExt(tc.input)
		if base != tc.wantBase || ext != tc.wantExt {
			t.Fatalf("pythonSplitExt(%q):\n  got (%q, %q)\n  want (%q, %q)",
				tc.input, base, ext, tc.wantBase, tc.wantExt)
		}
	}
}

func TestDownloadFailurePreservesDestination(t *testing.T) {
	for _, existing := range []bool{false, true} {
		name := "new"
		if existing {
			name = "existing"
		}
		t.Run(name, func(t *testing.T) {
			dest := filepath.Join(t.TempDir(), "file")
			const original = "existing local contents"
			if existing {
				if err := os.WriteFile(dest, []byte(original), 0600); err != nil {
					t.Fatal(err)
				}
			}
			conn := &SSHConnectionData{IsSSHKitten: true, SSHKittenCmdline: []string{"/bin/sh", "-c", "printf partial; exit 1"}}
			master := new_control_master(conn, "/remote/file", dest)
			if err := master.Download(); err == nil {
				t.Fatal("download succeeded despite the SSH command failing")
			}
			data, err := os.ReadFile(dest)
			if existing {
				if err != nil || string(data) != original {
					t.Fatalf("destination: %q, %v, want %q", data, err, original)
				}
			} else if !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("failed download created a destination: %q, %v", data, err)
			}
			if entries, err := os.ReadDir(filepath.Dir(dest)); err != nil || len(entries) != utils.IfElse(existing, 1, 0) {
				t.Fatalf("failed download left files behind: %v, %v", entries, err)
			}
		})
	}
}

func TestDownloadWritesThroughSymlink(t *testing.T) {
	dir := t.TempDir()
	target, dest := filepath.Join(dir, "target"), filepath.Join(dir, "link")
	if err := os.WriteFile(target, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(target, 0640); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("target", dest); err != nil {
		t.Fatal(err)
	}
	conn := &SSHConnectionData{IsSSHKitten: true, SSHKittenCmdline: []string{"/bin/sh", "-c", "printf downloaded"}}
	if err := new_control_master(conn, "/remote/file", dest).Download(); err != nil {
		t.Fatal(err)
	}
	if link, err := os.Readlink(dest); err != nil || link != "target" {
		t.Fatalf("destination symlink: %q, %v", link, err)
	}
	if data, err := os.ReadFile(target); err != nil || string(data) != "downloaded" {
		t.Fatalf("destination contents: %q, %v", data, err)
	}
	info, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0640 {
		t.Fatalf("destination mode: %o, want 640", mode)
	}
}

func TestDownloadReplaceOrWriteInPlace(t *testing.T) {
	conn := &SSHConnectionData{IsSSHKitten: true, SSHKittenCmdline: []string{"/bin/sh", "-c", "printf new"}}
	inode := func(path string) uint64 {
		st, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		return uint64(st.Sys().(*syscall.Stat_t).Ino)
	}
	for _, tc := range []struct {
		name string
		// setup prepares dir/file and returns the other paths that must
		// see the new contents, or nil to skip the test.
		setup        func(t *testing.T, dir, dest string) []string
		want_replace bool
	}{
		{name: "plain", want_replace: runtime.GOOS == "linux", setup: func(t *testing.T, dir, dest string) []string { return []string{} }},
		{name: "hardlink", setup: func(t *testing.T, dir, dest string) []string {
			link := filepath.Join(dir, "hardlink")
			if err := os.Link(dest, link); err != nil {
				t.Fatal(err)
			}
			return []string{link}
		}},
		{name: "xattr", setup: func(t *testing.T, dir, dest string) []string {
			if err := unix.Setxattr(dest, "user.kitty-test", []byte("x"), 0); err != nil {
				return nil
			}
			return []string{}
		}},
		{name: "readonly_dir", setup: func(t *testing.T, dir, dest string) []string {
			if os.Geteuid() == 0 {
				return nil // directory permissions do not apply to root
			}
			if err := os.Chmod(dir, 0500); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := os.Chmod(dir, 0700); err != nil {
					t.Error(err)
				}
			})
			return []string{}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			dest := filepath.Join(dir, "file")
			if err := os.WriteFile(dest, []byte("original contents"), 0600); err != nil {
				t.Fatal(err)
			}
			before := inode(dest)
			others := tc.setup(t, dir, dest)
			if others == nil {
				t.Skip("not supported here")
			}
			if err := new_control_master(conn, "/remote/file", dest).Download(); err != nil {
				t.Fatal(err)
			}
			for _, path := range append(others, dest) {
				if data, err := os.ReadFile(path); err != nil || string(data) != "new" {
					t.Fatalf("%s contents: %q, %v", path, data, err)
				}
			}
			if replaced := inode(dest) != before; replaced != tc.want_replace {
				t.Fatalf("destination replaced: %v, want: %v", replaced, tc.want_replace)
			}
			if entries, err := os.ReadDir(dir); err != nil || len(entries) != len(others)+1 {
				t.Fatalf("unexpected directory contents: %v, %v", entries, err)
			}
		})
	}
}

func TestDownloadReportsLocalErrors(t *testing.T) {
	conn := &SSHConnectionData{IsSSHKitten: true, SSHKittenCmdline: []string{"/bin/sh", "-c", "printf new"}}
	fifo := filepath.Join(t.TempDir(), "fifo")
	if err := unix.Mkfifo(fifo, 0600); err != nil {
		t.Fatal(err)
	}
	cases := map[string]string{t.TempDir(): "is a directory", fifo: "no process reading"}
	// Writing to /dev/full fails only after the download succeeds.
	if _, err := os.Stat("/dev/full"); err == nil {
		cases["/dev/full"] = "no space left"
	}
	for dest, expected := range cases {
		master := new_control_master(conn, "/remote/file", dest)
		if err := master.Download(); err == nil {
			t.Fatalf("download to %s succeeded", dest)
		}
		if !strings.Contains(master.LastErrorLog, expected) {
			t.Fatalf("error log for %s does not contain %q: %q", dest, expected, master.LastErrorLog)
		}
	}
}

func TestOpenFileTempDir(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	// A failure must not leave the temporary directory behind.
	conn := &SSHConnectionData{Binary: filepath.Join(tmp, "missing-ssh"), Hostname: "test-host"}
	if result, err := open_file(conn, "/remote/file.txt", "test-host"); err == nil || result != "" {
		t.Fatalf("open with a failing ssh: %q, %v", result, err)
	}
	if entries, err := os.ReadDir(tmp); err != nil || len(entries) != 0 {
		t.Fatalf("failed open left files behind: %v, %v", entries, err)
	}
	// On success the directory is kept, for kitty to delete when it exits.
	conn = &SSHConnectionData{IsSSHKitten: true, SSHKittenCmdline: []string{"/bin/sh", "-c", "printf data"}}
	result, err := open_file(conn, "/remote/file.txt", "test-host")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(filepath.Base(filepath.Dir(result)), open_tdir_prefix) || filepath.Base(result) != "file.txt" {
		t.Fatalf("unexpected path for opened file: %s", result)
	}
	if data, err := os.ReadFile(result); err != nil || string(data) != "data" {
		t.Fatalf("opened file contents: %q, %v", data, err)
	}
}

//kitty:race
func TestRemoteEditFinalUpload(t *testing.T) {
	const ssh_script = `for arg in "$@"; do
    case "$arg" in
        -fN) exit 0 ;;
        check)
            if [ "$KITTY_TEST_SSH_MODE" = master-died ] && [ -f "$KITTY_TEST_EDITED_PATH" ]; then exit 255; fi
            exit 0 ;;
        exit) touch "$KITTY_TEST_SSH_CLOSED"; exit 0 ;;
        hostname) printf 'test-host\n'; exit 0 ;;
        *'cat >'*)
            if [ "$KITTY_TEST_SSH_MODE" != success ]; then cat >/dev/null; exit 255; fi
            cat > "$KITTY_TEST_REMOTE_FILE"; exit $? ;;
    esac
done
cat "$KITTY_TEST_REMOTE_FILE"
`
	const editor_script = `printf 'edited content\n' > "$1"
printf '%s' "$1" > "$KITTY_TEST_EDITED_PATH"
`
	for _, tc := range []struct {
		name, mode                 string
		ssh_kitten, editor_missing bool
		want_error, want_copy      bool
	}{
		{name: "uploaded", mode: "success"},
		{name: "upload_failed", mode: "upload-failed", want_error: true, want_copy: true},
		{name: "master_died", mode: "master-died", want_error: true, want_copy: true},
		{name: "editor_start_failed", mode: "success", editor_missing: true, want_error: true},
		{name: "ssh_kitten_uploaded", mode: "success", ssh_kitten: true},
		{name: "ssh_kitten_upload_failed", mode: "upload-failed", ssh_kitten: true, want_error: true, want_copy: true},
	} {
		// Create the scripts before any subtest runs. Writing an executable
		// while a parallel subtest forks a child would leak the writable fd into
		// that child until it execs, causing exec of the script to fail with
		// ETXTBSY (text file busy).
		directory := t.TempDir()
		remote := filepath.Join(directory, "remote.txt")
		ssh := filepath.Join(directory, "ssh")
		editor := filepath.Join(directory, "editor")
		closed := filepath.Join(directory, "closed")
		// Settings are embedded in the scripts rather than the environment so cases can run in parallel.
		header := fmt.Sprintf("#!/bin/sh\nKITTY_TEST_REMOTE_FILE=%s\nKITTY_TEST_EDITED_PATH=%s\nKITTY_TEST_SSH_CLOSED=%s\nKITTY_TEST_SSH_MODE=%s\n",
			shlex.Quote(remote), shlex.Quote(filepath.Join(directory, "edited-path")), shlex.Quote(closed), shlex.Quote(tc.mode))
		for path, data := range map[string]string{remote: "original content\n", ssh: header + ssh_script, editor: header + editor_script} {
			if err := os.WriteFile(path, []byte(data), 0700); err != nil {
				t.Fatal(err)
			}
		}
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			editor := editor
			conn := &SSHConnectionData{Binary: ssh, Hostname: "test-host", IsSSHKitten: tc.ssh_kitten, SSHKittenCmdline: []string{ssh}}
			master := new_control_master(conn, "/remote/note with spaces.txt", "")
			if err := master.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				master.Close()
				_ = os.RemoveAll(master.tdir)
			})
			if err := master.Download(); err != nil {
				t.Fatal(err)
			}
			if tc.editor_missing {
				editor = filepath.Join(directory, "missing-editor")
			}
			err := func() error {
				defer master.Close()
				return edit_and_upload(master, []string{editor})
			}()
			if (err != nil) != tc.want_error {
				t.Fatalf("edit_loop error: %v, want error: %v", err, tc.want_error)
			}
			data, read_err := os.ReadFile(master.Dest)
			if tc.want_copy {
				if read_err != nil || string(data) != "edited content\n" {
					t.Errorf("edited copy was not retained after cleanup: %q, %v", data, read_err)
				}
				if !strings.Contains(err.Error(), master.Dest) {
					t.Errorf("upload error does not identify the recovery path: %v", err)
				}
			} else if !os.IsNotExist(read_err) {
				t.Errorf("temporary copy was not cleaned up: %v", read_err)
			}
			data, read_err = os.ReadFile(remote)
			want := "original content\n"
			if !tc.want_error {
				want = "edited content\n"
			}
			if read_err != nil || string(data) != want {
				t.Errorf("remote contents: %q, %v, want %q", data, read_err, want)
			}
			_, close_err := os.Stat(closed)
			if !tc.ssh_kitten && close_err != nil {
				t.Error("SSH control connection was not closed:", close_err)
			} else if tc.ssh_kitten && !os.IsNotExist(close_err) {
				t.Error("borrowed ssh kitten connection was closed")
			}
		})
	}
}

func TestUploadSkipsSyncedContents(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "file")
	write := func(data string) {
		if err := os.WriteFile(dest, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	// A missing binary makes any upload attempt fail without spawning a process.
	conn := &SSHConnectionData{IsSSHKitten: true, SSHKittenCmdline: []string{filepath.Join(filepath.Dir(dest), "missing-ssh")}}
	master := new_control_master(conn, "/remote/file", dest)
	write("synced")
	master.last_synced = sha256.New()
	master.last_synced.Write([]byte("synced"))
	if err := master.Upload(true); err != nil {
		t.Fatalf("upload of already synced contents was attempted: %v", err)
	}
	write("edited")
	if err := master.Upload(true); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("upload of edited contents was not attempted: %v", err)
	}
	// A failed upload may have partially overwritten the remote, so even the
	// previously synced contents must be uploaded again.
	write("synced")
	if err := master.Upload(true); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("upload after a failed upload was skipped: %v", err)
	}
}

// TestRemoteFileLoginShells checks that the remote path is not interpreted by
// the login shell of the remote user
func TestRemoteFileLoginShells(t *testing.T) {
	dir := t.TempDir()
	// Like sshd, have a login shell parse the arguments after the hostname joined with spaces
	ssh := filepath.Join(dir, "ssh")
	script := "#!/bin/sh\nwhile [ \"$1\" != test-host ]; do shift; done\nshift\ncd " + shlex.Quote(dir) + " && exec \"$KITTY_TEST_SHELL\" -c \"$*\"\n"
	if err := os.WriteFile(ssh, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	// Each of these runs "touch PWNED" in some shell if quoted incorrectly
	names := []string{
		`a\'"; touch PWNED; #`, "a\ntouch PWNED\nb", "$(touch PWNED) `touch PWNED` !! * ? ~ {a,b} %s \\0101 \\",
		"-n é 123", "\xff\xfe 123", "trailing newlines\n\n",
	}
	// Checked separately as not all the shells that need this may be installed
	safe := regexp.MustCompile(`^'(?:[A-Za-z0-9/._-]|\\0[0-7]{3})*'$`)
	for _, name := range names {
		if q := quote_for_login_shell(name); !safe.MatchString(q) {
			t.Errorf("Unsafe quoting of %q: %s", name, q)
		}
	}
	for _, shell := range []string{"sh", "bash", "zsh", "dash", "ksh", "fish", "tcsh", "csh"} {
		exe, err := exec.LookPath(shell)
		if err != nil {
			continue
		}
		t.Run(shell, func(t *testing.T) {
			conn := &SSHConnectionData{IsSSHKitten: true, SSHKittenCmdline: []string{"/usr/bin/env", "KITTY_TEST_SHELL=" + exe, ssh, "test-host"}}
			remote_dir := t.TempDir()
			dest := filepath.Join(remote_dir, "local")
			for _, name := range names {
				remote := filepath.Join(remote_dir, name)
				if err := os.WriteFile(remote, []byte("original"), 0600); err != nil {
					// some filesystems, such as those of macOS, only allow UTF-8 names
					if errors.Is(err, syscall.EILSEQ) && !utf8.ValidString(name) {
						continue
					}
					t.Fatal(err)
				}
				master := new_control_master(conn, remote, dest)
				if err := master.Download(); err != nil {
					t.Fatalf("%q: %v %s", name, err, master.LastErrorLog)
				}
				if q, err := os.ReadFile(dest); err != nil || string(q) != "original" {
					t.Fatalf("%q: downloaded %q with error: %v", name, q, err)
				}
				if err := os.WriteFile(dest, []byte("edited"), 0600); err != nil {
					t.Fatal(err)
				}
				if err := master.Upload(true); err != nil {
					t.Fatalf("%q: %v %s", name, err, master.LastErrorLog)
				}
				if q, err := os.ReadFile(remote); err != nil || string(q) != "edited" {
					t.Fatalf("%q: uploaded %q with error: %v", name, q, err)
				}
			}
			if _, err := os.Stat(filepath.Join(dir, "PWNED")); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("A command in the path was run: %v", err)
			}
		})
	}
}

// TestRemoteFileInDomain checks that files in domains that do not use ssh are transferred exactly
//
//kitty:race
func TestRemoteFileInDomain(t *testing.T) {
	dir := t.TempDir()
	remote, dest := filepath.Join(dir, "it's a $file"), filepath.Join(dir, "local")
	// what login shells output must not end up in the file
	shell := filepath.Join(dir, "shell")
	if err := os.WriteFile(shell, []byte("#!/bin/sh\necho Welcome\nprintf KITTY_\nexec \"$@\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal([]string{is_domain_sentinel, "exec:x " + shell})
	if err != nil {
		t.Fatal(err)
	}
	conn, err := parse_conn_data(string(raw))
	if err != nil {
		t.Fatal(err)
	}
	big := make([]byte, 200*1024+1)
	for i := range big {
		big[i] = byte(i * 31 >> 3)
	}
	for _, data := range [][]byte{{}, []byte("no newline\x00"), []byte(start_of_file), big} {
		if err := os.WriteFile(remote, data, 0600); err != nil {
			t.Fatal(err)
		}
		master := new_control_master(conn, remote, dest)
		if err := master.Download(); err != nil {
			t.Fatal(err, master.LastErrorLog)
		}
		if q, err := os.ReadFile(dest); err != nil || !bytes.Equal(q, data) {
			t.Fatalf("Downloaded %d bytes instead of %d with error: %v", len(q), len(data), err)
		}
		if err := os.WriteFile(remote, []byte("old"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := master.Upload(true); err != nil {
			t.Fatal(err, master.LastErrorLog)
		}
		if q, err := os.ReadFile(remote); err != nil || !bytes.Equal(q, data) {
			t.Fatalf("Uploaded %d bytes instead of %d with error: %v", len(q), len(data), err)
		}
	}
	master := new_control_master(conn, filepath.Join(dir, "missing", "file"), dest)
	if err := master.Download(); err == nil || !strings.Contains(master.LastErrorLog, "missing") {
		t.Errorf("Unexpected result of downloading a missing file: %v %s", err, master.LastErrorLog)
	}
	if err := master.Upload(true); err == nil {
		t.Error("Uploading to a missing directory did not fail")
	}
}
