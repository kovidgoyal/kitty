// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"

	"github.com/kovidgoyal/kitty/tools/utils/shlex"
)

var _ = fmt.Print

// Running shell commands, as ! and | do in less: the pager is suspended, the
// command is run in the terminal, and Enter is waited for, so that its output
// can be read, before the pager is shown again.

// The shell that runs commands
func user_shell() string {
	if sh := os.Getenv("SHELL"); sh != "" {
		return sh
	}
	return "/bin/sh"
}

// The command, with % replaced by the path of the file shown, as in less,
// %% for a %
func (self *app) expand_command(command string) string {
	var b strings.Builder
	for i := 0; i < len(command); i++ {
		switch {
		case command[i] != '%':
			b.WriteByte(command[i])
		case i+1 < len(command) && command[i+1] == '%':
			b.WriteByte('%')
			i++
		case self.input_path != "":
			b.WriteString(shlex.Quote(self.input_path))
		default:
			b.WriteByte('%')
		}
	}
	return b.String()
}

// Suspend the pager and run the function, see loop.Loop.SuspendAndRun,
// replaced in tests
func (self *app) suspend_and_run(run func() error) error {
	if self.run_suspended != nil {
		return self.run_suspended(run)
	}
	return self.lp.SuspendAndRun(run)
}

// The terminal, that commands are run in, replaced in tests. A file, so
// that it is the terminal of the commands, rather than a pipe to it, which
// would read the keys pressed after them.
func (self *app) open_terminal() (io.ReadWriteCloser, error) {
	if self.terminal_for_commands != nil {
		return self.terminal_for_commands()
	}
	return os.OpenFile("/dev/tty", os.O_RDWR, 0)
}

// Run the command with the shell, in the terminal, with the text as its
// input, if not nil, or a shell, if the command is empty, waiting for Enter
// to be pressed after it, before the pager is shown again
func (self *app) run_shell_command(command string, input io.Reader) error {
	args := []string{user_shell()}
	if command != "" {
		args = append(args, "-c", self.expand_command(command))
	}
	err := self.suspend_and_run(func() error {
		term, err := self.open_terminal()
		if err != nil {
			return err
		}
		defer term.Close()
		cmd := exec.Command(args[0], args[1:]...)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = term, term, term
		if input != nil {
			cmd.Stdin = input
		}
		if cerr := cmd.Run(); cerr != nil {
			fmt.Fprintln(term, cerr)
		}
		if command == "" {
			return nil
		}
		// the output stays shown until Enter is pressed
		fmt.Fprint(term, "\r\n\x1b[7mPress Enter to go back to the pager\x1b[m")
		_, err = bufio.NewReader(term).ReadString('\n')
		return err
	})
	if err != nil {
		return err
	}
	self.redraw_all()
	if self.run_suspended != nil {
		// in tests, which have no terminal to get the size of
		return self.draw()
	}
	// the size of the window can have changed
	return self.on_resume()
}

// The text of the lines, from first up to and including last, a line on
// each line, without their formatting, see line_text
func lines_text(src *Source, first, last int) (string, error) {
	generation, _, _ := src.State()
	sc, err := new_line_scanner(src, generation)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	found := func(line int, text []byte) bool {
		if line >= first && line <= last {
			b.Write(text)
			b.WriteByte('\n')
		}
		return line < last
	}
	for sc.line <= last && sc.w.parse_more() {
		sc.collect(false, false, found)
	}
	if sc.line <= last {
		sc.collect(true, true, found)
	}
	return b.String(), nil
}

// Pipe the lines from the mark to the rows shown, including all of them,
// to the command, as | does in less. The mark can be ^ or $ for the start or
// end of the text, or . for only the rows shown.
func (self *app) pipe_to_command(mark, command string) error {
	info := self.frame.Info
	if len(info) == 0 {
		return nil
	}
	first, last := info[0].Line, info[len(info)-1].Line
	switch mark {
	case ".", "":
	case "^":
		first = 0
	case "$":
		last = self.view.NumLines() - 1
	default:
		p, ok := self.marks[mark]
		if !ok {
			self.message = "Mark not set: " + mark
			return nil
		}
		first, last = min(first, p.line), max(last, p.line)
	}
	text, err := lines_text(self.src, first, last)
	if err != nil {
		return err
	}
	return self.run_shell_command(command, strings.NewReader(text))
}
