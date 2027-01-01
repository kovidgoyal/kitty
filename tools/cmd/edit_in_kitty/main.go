// License: GPLv3 Copyright: 2022, Kovid Goyal, <kovid at kovidgoyal.net>

package edit_in_kitty

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/kovidgoyal/kitty/3rdparty/go/base64"
	"github.com/kovidgoyal/kitty/tools/cli"
	"github.com/kovidgoyal/kitty/tools/tui"
	"github.com/kovidgoyal/kitty/tools/tui/loop"
	"github.com/kovidgoyal/kitty/tools/utils"
	"github.com/kovidgoyal/kitty/tools/utils/humanize"
)

var _ = fmt.Print

func encode(x string) string {
	return base64.StdEncoding.EncodeToString(utils.UnsafeStringToBytes(x))
}

type OnDataCallback = func(data_type string, data []byte) error

// In the edit2 protocol kitty sends a random token in reply to hello, which has
// to be sent back with the request, and nothing it sends contains newlines, see
// EditHandshake in kitty/launch.py
const edit2_prefix = "@kitty-edit2|"

func edit2_message(body string) string {
	return "\x1bP" + edit2_prefix + body + "\x1b\\"
}

// A reply from kitty, without the DCS prefix. The payload is base64 encoded.
func parse_reply(reply []byte) (data_type string, payload []byte) {
	t, payload, _ := bytes.Cut(reply, []byte{';'})
	return string(t), payload
}

// Acts on the replies from kitty that follow the token
type reply_handler struct {
	on_data OnDataCallback
	// set when the newest contents of the file could not be decoded
	corrupted error
}

func (self *reply_handler) handle(data_type string, payload []byte) (done bool, exit_code int, err error) {
	// other types, such as the token sent in reply to a hello printed by
	// something else, must not be treated as the contents of the file
	switch data_type {
	case "DONE":
		return true, parse_exit_code(payload), self.corrupted
	case "UPDATE":
		b, derr := base64.StdEncoding.DecodeString(utils.UnsafeBytesToString(payload))
		if derr != nil {
			self.corrupted = fmt.Errorf("The edited data sent by the terminal is corrupted, so the file was not updated with it: %w", derr)
		} else {
			self.corrupted = nil
			err = self.on_data(data_type, b)
		}
	}
	return
}

// The token in the payload of a TOKEN reply
func parse_token(payload []byte) (token string, ok bool) {
	if b, err := base64.StdEncoding.DecodeString(string(payload)); err == nil {
		if _, err = strconv.ParseUint(string(b), 10, 64); err == nil {
			return string(b), true
		}
	}
	return "", false
}

func parse_exit_code(data []byte) (ans int) {
	// Decoding errors are intentionally ignored: if the data is missing or
	// malformed (e.g. from an older kitty), the exit code is zero
	if b, err := base64.StdEncoding.DecodeString(utils.UnsafeBytesToString(data)); err == nil {
		if n, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil {
			ans = n
		}
	}
	return
}

func send_in_chunks(data string, send func(chunk_num int, chunk string)) {
	for pos, chunk_num := 0, 0; pos < len(data); chunk_num++ {
		limit := min(pos+2048, len(data))
		send(chunk_num, data[pos:limit])
		pos = limit
	}
}

// before_kill is called when a signal is received, before the process kills
// itself with that signal
func edit_loop(data_to_send string, before_kill func(), on_data OnDataCallback) (exit_code int, err error) {
	lp, err := loop.New(loop.NoAlternateScreen, loop.NoRestoreColors, loop.NoMouseTracking)
	if err != nil {
		return
	}
	current_text := strings.Builder{}
	data := strings.Builder{}
	data.Grow(4096)
	started := false
	canceled := false
	update_type := ""
	// The token is empty until the challenge is received, use_old_protocol is
	// set when kitty turns out not to support the edit2 protocol
	token := ""
	use_old_protocol := false

	handle_line := func(line string) error {
		if canceled {
			return nil
		}
		if started {
			if update_type == "" {
				update_type = line
			} else {
				if line == "KITTY_DATA_END" {
					lp.QueueWriteString(update_type + "\r\n")
					if update_type == "DONE" {
						exit_code = parse_exit_code(utils.UnsafeStringToBytes(data.String()))
						lp.Quit(exit_code)
						return nil
					}
					b, err := base64.StdEncoding.DecodeString(data.String())
					data.Reset()
					data.Grow(4096)
					started = false
					if err == nil {
						err = on_data(update_type, b)
					}
					update_type = ""
					if err != nil {
						return err
					}
				} else {
					data.WriteString(line)
				}
			}
		} else {
			if line == "KITTY_DATA_START" {
				started = true
				update_type = ""
			}
		}
		return nil
	}

	check_for_line := func() error {
		if canceled {
			return nil
		}
		s := current_text.String()
		for {
			idx := strings.Index(s, "\n")
			if idx < 0 {
				break
			}
			err = handle_line(s[:idx])
			if err != nil {
				return err
			}
			s = s[idx+1:]
		}
		current_text.Reset()
		current_text.Grow(4096)
		if s != "" {
			current_text.WriteString(s)
		}
		return nil
	}

	lp.OnInitialize = func() (string, error) {
		// Every terminal answers the device attributes query, so if its answer
		// arrives before a token, the edit2 protocol is not supported
		lp.QueueWriteString(edit2_message("hello") + "\x1b[c")
		return "", nil
	}

	send_using_old_protocol := func() {
		use_old_protocol = true
		send_in_chunks(data_to_send, func(chunk_num int, chunk string) {
			lp.QueueWriteString("\x1bP@kitty-edit|" + strconv.Itoa(chunk_num) + ":" + chunk + "\x1b\\")
		})
		lp.QueueWriteString("\x1bP@kitty-edit|\x1b\\")
	}

	replies := reply_handler{on_data: on_data}
	handle_edit2_reply := func(data_type string, payload []byte) error {
		done, code, err := replies.handle(data_type, payload)
		if done || data_type == "UPDATE" {
			lp.QueueWriteString(data_type + "\r\n")
		}
		if done && err == nil {
			exit_code = code
			lp.Quit(exit_code)
		}
		return err
	}

	lp.OnEscapeCode = func(etype loop.EscapeCodeType, payload []byte) error {
		if canceled || use_old_protocol {
			return nil
		}
		switch etype {
		case loop.CSI:
			if token == "" && bytes.HasPrefix(payload, []byte{'?'}) && bytes.HasSuffix(payload, []byte{'c'}) {
				send_using_old_protocol()
			}
		case loop.DCS:
			reply, found := bytes.CutPrefix(payload, []byte(edit2_prefix))
			if !found {
				return nil
			}
			data_type, data := parse_reply(reply)
			if token != "" {
				return handle_edit2_reply(data_type, data)
			}
			if data_type == "UNAVAILABLE" {
				return fmt.Errorf("No terminal is attached to this window, so the file cannot be edited")
			}
			if data_type != "TOKEN" {
				return nil
			}
			if t, ok := parse_token(data); ok {
				token = t
				send_in_chunks(data_to_send, func(chunk_num int, chunk string) {
					lp.QueueWriteString(edit2_message("data:" + token + ":" + strconv.Itoa(chunk_num) + ":" + chunk))
				})
				lp.QueueWriteString(edit2_message("end:" + token))
			}
		}
		return nil
	}

	lp.OnText = func(text string, from_key_event bool, in_bracketed_paste bool) error {
		if !from_key_event && use_old_protocol {
			current_text.WriteString(text)
			err = check_for_line()
			if err != nil {
				return err
			}
		}
		return nil
	}

	// There is nothing to abort if the request has not been sent
	abort_msg := func() string {
		if use_old_protocol {
			return "\x1bP@kitty-edit|0:abort_signaled=interrupt\x1b\\\x1bP@kitty-edit|\x1b\\"
		}
		if token != "" {
			return edit2_message("abort:" + token)
		}
		return ""
	}

	lp.OnKeyEvent = func(event *loop.KeyEvent) error {
		if event.MatchesPressOrRepeat("ctrl+c") || event.MatchesPressOrRepeat("esc") {
			event.Handled = true
			canceled = true
			lp.QueueWriteString(abort_msg())
			if !started {
				return tui.Canceled
			}
		}
		return nil
	}

	err = lp.Run()
	if err != nil {
		return
	}
	if canceled {
		return 1, tui.Canceled
	}

	if lp.DeathSignalName() != "" {
		fmt.Print(abort_msg())
		before_kill()
		lp.KillIfSignalled()
	}
	return
}

// kitty parses the forwarded arguments as launch options, so leave out the
// options that only this kitten understands. Option names are sent in full, as
// kitty does not accept underscores in them and has more options than this
// kitten, so that an abbreviation can be ambiguous for it.
func launch_args(cmd *cli.Command, args []string) []string {
	ans := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" || !strings.HasPrefix(arg, "--") {
			return append(ans, args[i:]...)
		}
		name, val, has_val := strings.Cut(arg, "=")
		opt := cmd.FindOption(name)
		if opt != nil {
			name = "--" + cli.NormalizeOptionName(name)
		} else if q := cmd.FindOptions(name); len(q) == 1 {
			opt = q[0]
			name = opt.MatchingAlias(cli.NormalizeOptionName(name), false)
		}
		takes_val := !has_val && opt != nil && opt.OptionType != cli.BoolOption && opt.OptionType != cli.CountOption
		if opt != nil && opt.Name == "MaxFileSize" {
			if takes_val {
				i++
			}
			continue
		}
		if has_val {
			name += "=" + val
		}
		ans = append(ans, name)
		if takes_val && i+1 < len(args) {
			i++
			ans = append(ans, args[i])
		}
	}
	return ans
}

// file_saver writes edited data to path. If that fails, the data is kept in a
// temporary file so that the edit is not lost, and err is set until a later save
// succeeds.
type file_saver struct {
	path, recovery_path string
	perm                fs.FileMode
	err                 error
}

func (self *file_saver) save(_ string, data []byte) error {
	err := utils.UpdateFileContents(self.path, data, self.perm)
	if err == nil {
		if self.recovery_path != "" {
			os.Remove(self.recovery_path)
		}
		self.recovery_path, self.err = "", nil
		return nil
	}
	self.err = fmt.Errorf("Failed to write data to %s with error: %w", self.path, err)
	// Keep the copy from an earlier save until the new one is complete
	new_path, err := write_temporary_file(data)
	if err != nil {
		if self.recovery_path != "" {
			self.err = fmt.Errorf("%w\nThe data from an earlier save is in: %s", self.err, self.recovery_path)
		}
		return self.err
	}
	if self.recovery_path != "" {
		os.Remove(self.recovery_path)
	}
	self.recovery_path = new_path
	self.err = fmt.Errorf("%w\nThe edited data was saved to: %s", self.err, self.recovery_path)
	return nil
}

func write_temporary_file(data []byte) (path string, err error) {
	f, err := os.CreateTemp("", "edit-in-kitty-")
	if err != nil {
		return "", err
	}
	_, err = f.Write(data)
	if err = errors.Join(err, f.Close()); err != nil {
		os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

func edit_in_kitty(path string, cmd *cli.Command, opts *Options) (exit_code int, err error) {
	read_file, err := os.Open(path)
	if err != nil {
		return 1, fmt.Errorf("Failed to open %s for reading with error: %w", path, err)
	}
	defer read_file.Close()
	var s unix.Stat_t
	err = unix.Fstat(int(read_file.Fd()), &s)
	if err != nil {
		return 1, fmt.Errorf("Failed to stat %s with error: %w", path, err)
	}
	if s.Size > int64(opts.MaxFileSize)*1024*1024 {
		return 1, fmt.Errorf("File size %s is too large for performant editing", humanize.Bytes(uint64(s.Size)))
	}

	file_data, err := io.ReadAll(read_file)
	if err != nil {
		return 1, fmt.Errorf("Failed to read from %s with error: %w", path, err)
	}
	read_file.Close()
	data := strings.Builder{}
	data.Grow(len(file_data) * 4)

	add := func(key, val string) {
		if data.Len() > 0 {
			data.WriteString(",")
		}
		data.WriteString(key)
		data.WriteString("=")
		data.WriteString(val)
	}
	add_encoded := func(key, val string) { add(key, encode(val)) }

	if unix.Access(path, unix.R_OK|unix.W_OK) != nil {
		return 1, fmt.Errorf("%s is not readable and writeable", path)
	}
	cwd, err := os.Getwd()
	if err != nil {
		return 1, fmt.Errorf("Failed to get the current working directory with error: %w", err)
	}
	add_encoded("cwd", cwd)
	for _, arg := range launch_args(cmd, os.Args[2:]) {
		add_encoded("a", arg)
	}
	add("file_inode", fmt.Sprintf("%d:%d:%d", s.Dev, s.Ino, s.Mtim.Nano()))
	add_encoded("file_data", utils.UnsafeBytesToString(file_data))
	fmt.Println("Waiting for editing to be completed, press Esc to abort...")
	saver := file_saver{path: path, perm: fs.FileMode(s.Mode).Perm()}
	// The code below does not run if a signal is received
	report_failed_save := func() {
		if saver.err != nil {
			fmt.Fprintln(os.Stderr, saver.err)
		}
	}
	exit_code, err = edit_loop(data.String(), report_failed_save, saver.save)
	if saver.err != nil {
		return 1, saver.err
	}
	if err != nil {
		if err == tui.Canceled {
			return 1, err
		}
		return 1, fmt.Errorf("Failed to receive edited file back from terminal with error: %w", err)
	}
	return
}

type Options struct {
	MaxFileSize int
}

func EntryPoint(parent *cli.Command) *cli.Command {
	sc := parent.AddSubCommand(&cli.Command{
		Name:             "edit-in-kitty",
		Usage:            "[options] [+lnum] file-to-edit",
		ShortDescription: "Edit a file in a kitty overlay window",
		HelpText: "Edit the specified file in a kitty overlay window. Works over SSH as well.\n\n" +
			"For usage instructions see: https://sw.kovidgoyal.net/kitty/shell-integration/#edit-file",
		Run: func(cmd *cli.Command, args []string) (ret int, err error) {
			if len(args) == 0 {
				fmt.Fprintln(os.Stderr, "Usage:", cmd.Usage)
				return 1, fmt.Errorf("No file to edit specified.")
			}

			var file_path string
			if len(args) == 1 {
				file_path = args[0]
			} else if len(args) == 2 && strings.HasPrefix(args[0], "+") {
				var lnum string
				lnum, file_path = args[0][1:], args[1]
				if _, err := strconv.Atoi(lnum); err != nil {
					return 1, fmt.Errorf("Invalid line number %s", lnum)
				}
			} else {
				fmt.Fprintln(os.Stderr, "Usage:", cmd.Usage)
				return 1, fmt.Errorf("Only one file to edit and optionally a line number must be specified")
			}

			var opts Options
			err = cmd.GetOptionValues(&opts)
			if err != nil {
				return 1, err
			}
			return edit_in_kitty(file_path, cmd, &opts)
		},
	})
	AddCloneSafeOpts(sc)
	sc.Add(cli.OptionSpec{
		Name:    "--max-file-size",
		Default: "8",
		Type:    "int",
		Help:    "The maximum allowed size (in MB) of files to edit. Since the file data has to be base64 encoded and transmitted over the tty device, overly large files will not perform well.",
	})
	return sc
}
