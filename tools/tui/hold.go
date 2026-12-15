// License: GPLv3 Copyright: 2022, Kovid Goyal, <kovid at kovidgoyal.net>

package tui

import (
	"errors"
	"fmt"
	"os"
	"os/exec"

	"github.com/kovidgoyal/kitty/tools/tui/loop"
)

var _ = fmt.Print

// Tells kitty that a program it cannot see exit has exited, so that it can drop
// the program status (OSC 7501) records that do not outlive the program
const PROGRAM_STATUS_PROCESS_EXITED = "\x1b]7501;process-exited\x1b\\"

// Set by kitty for launch --hold --wait-for-child-to-exit, kitty only accepts
// the exit status of the program if it comes with this token, so that it
// cannot come from the output of the program
const PROCESS_EXIT_TOKEN_ENV_VAR = "KITTY_PROCESS_EXIT_TOKEN"

// Like PROGRAM_STATUS_PROCESS_EXITED, with the wait status of the program, as
// waitpid() gives it, and the token from PROCESS_EXIT_TOKEN_ENV_VAR, if there is one,
// for launch --hold --wait-for-child-to-exit, which reports the exit of the
// program, not of the shell run after it
func ProgramStatusProcessExited(wait_status int, token string) string {
	if token == "" {
		// kitty only needs the status with the token, so keep the
		// form older versions understand
		return PROGRAM_STATUS_PROCESS_EXITED
	}
	return fmt.Sprintf("\x1b]7501;process-exited:status=%d:token=%s\x1b\\", wait_status, token)
}

// Removes the token from the environment, so that the programs run after
// this do not see it, and returns it, if it is safe to put in an escape code
func TakeProcessExitToken() string {
	token, found := os.LookupEnv(PROCESS_EXIT_TOKEN_ENV_VAR)
	if !found {
		return ""
	}
	if err := os.Unsetenv(PROCESS_EXIT_TOKEN_ENV_VAR); err != nil {
		// the program would see the token, so do not use it, kitty then
		// reports the exit status when the window is closed
		fmt.Fprintln(os.Stderr, "Failed to remove", PROCESS_EXIT_TOKEN_ENV_VAR, "from the environment with error:", err)
		return ""
	}
	for _, ch := range token {
		if !(('0' <= ch && ch <= '9') || ('a' <= ch && ch <= 'z') || ('A' <= ch && ch <= 'Z')) {
			return ""
		}
	}
	return token
}

func HoldTillEnter(start_with_newline bool) {
	lp, err := loop.New(loop.NoAlternateScreen, loop.NoRestoreColors, loop.NoMouseTracking)
	if err != nil {
		return
	}
	lp.OnInitialize = func() (string, error) {
		lp.SetCursorVisible(false)
		if start_with_newline {
			lp.QueueWriteString("\r\n")
		}
		lp.QueueWriteString("\x1b[1;32mPress Enter or Esc to exit\x1b[m")
		return "", nil
	}
	lp.OnFinalize = func() string {
		lp.SetCursorVisible(true)
		return ""
	}

	lp.OnKeyEvent = func(event *loop.KeyEvent) error {
		if event.MatchesPressOrRepeat("enter") || event.MatchesPressOrRepeat("kp_enter") || event.MatchesPressOrRepeat("esc") || event.MatchesPressOrRepeat("ctrl+c") || event.MatchesPressOrRepeat("ctrl+d") {
			event.Handled = true
			lp.Quit(0)
		}
		return nil
	}
	lp.Run()
}

func ExecAndHoldTillEnter(cmdline []string) (int, error) {
	if len(cmdline) == 0 {
		HoldTillEnter(false)
		return 0, nil
	}
	var cmd *exec.Cmd
	if len(cmdline) == 1 {
		cmd = exec.Command(cmdline[0])
	} else {
		cmd = exec.Command(cmdline[0], cmdline[1:]...)
	}
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	var ee *exec.ExitError
	err := cmd.Run()
	_, _ = os.Stdout.WriteString(PROGRAM_STATUS_PROCESS_EXITED)
	is_exit_error := err != nil && errors.As(err, &ee)
	if err != nil && !is_exit_error {
		return 1, err
	}
	HoldTillEnter(true)
	if err == nil {
		return 0, nil
	}
	if is_exit_error {
		return ee.ExitCode(), nil
	}
	return 1, err
}
