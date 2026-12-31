// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package remote_file

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path"
	"path/filepath"
	"slices"

	"github.com/kovidgoyal/kitty/kittens/ssh"
	"github.com/kovidgoyal/kitty/tools/tty"
	"github.com/kovidgoyal/kitty/tools/utils"

	"golang.org/x/sys/unix"
)

var _ = fmt.Print

// can_run_on_remote returns whether programs can be run interactively using the connection
func (c *SSHConnectionData) can_run_on_remote() bool { return c.Domain == "" }

// run_command returns the command line to run command, which is shell code, on
// the remote machine with remote_path as an additional argument
func (c *SSHConnectionData) run_command(command, remote_path string) []string {
	argv := append(c.cmd_prefix(), "-t", "-o", "LogLevel=ERROR", "--", c.Hostname)
	argv = append(argv, remote_command(`c=$(printf "%b." "$2"); exec sh -c "${c%.}" sh "${p%.}"`, remote_path)...)
	return append(argv, quote_for_login_shell(command+` "$@"`))
}

// run_on_remote runs the command from ssh.conf on the remote machine with the
// file, in this terminal
func run_on_remote(conn *SSHConnectionData, remote_path, hostname string, overrides []string) error {
	if !conn.can_run_on_remote() {
		return fmt.Errorf("Running programs on %s is not supported", conn.Domain)
	}
	if !path.IsAbs(remote_path) {
		// could be mistaken for an option
		return fmt.Errorf("The path to the remote file is not absolute: %s", remote_path)
	}
	options := slices.Clone(conn.ConfigOptions)
	for _, x := range overrides {
		options = append(options, "--kitten="+x)
	}
	command, bad_lines, err := ssh.RemoteFileCommand(conn.Hostname, conn.User, options)
	if err != nil {
		return err
	}
	if len(bad_lines) > 0 {
		// pause as the program would otherwise hide these
		for _, x := range bad_lines {
			fmt.Fprintln(os.Stderr, utils.SanitizeText(fmt.Sprintf("Ignoring bad config line: %s:%d with error: %s", filepath.Base(x.Src_file), x.Line_number, x.Err)))
		}
		fmt.Println("\r\nPress any key to continue")
		if err := wait_for_any_key(); err != nil {
			return err
		}
	}
	// Close the connection when the window is closed
	ctx, stop := signal.NotifyContext(context.Background(), unix.SIGHUP, unix.SIGTERM)
	defer stop()
	master := new_control_master(conn, remote_path, "")
	if err := master.connect(); err != nil {
		return err
	}
	defer master.Close()
	if ok, err := confirm_hostname(master, hostname); err != nil || !ok {
		return err
	}
	reset_terminal()
	argv := conn.run_command(command, remote_path)
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Cancel = func() error { return cmd.Process.Signal(unix.SIGTERM) }
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	err = cmd.Run()
	if err == nil || ctx.Err() != nil {
		return nil
	}
	if tty.IsTerminal(os.Stdout.Fd()) {
		// The program may not have cleaned up. A full reset would remove its error messages.
		fmt.Print("\x1b[?1049l\r\n")
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		switch code := ee.ExitCode(); code {
		case 255:
			err = fmt.Errorf("Could not connect to %s, or the connection was lost or the program was killed", conn.Hostname)
		case 126, 127:
			err = fmt.Errorf("Could not run the program to open the file on %s. It can be changed with remote_file_command in ssh.conf", conn.Hostname)
		default:
			err = fmt.Errorf("The program run on %s failed with exit code: %d", conn.Hostname, code)
		}
	}
	show_error(err.Error())
	return nil
}
