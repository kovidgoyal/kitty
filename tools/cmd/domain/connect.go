// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package domain

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/kovidgoyal/kitty/3rdparty/go/base64"
	"github.com/kovidgoyal/kitty/tools/cli"
	"github.com/kovidgoyal/kitty/tools/tui"
	"github.com/kovidgoyal/kitty/tools/tui/loop"
	"github.com/kovidgoyal/kitty/tools/utils"
)

var _ = fmt.Print

// Ask the kitty this is running in to connect to a domain, see
// ConnectHandshake in kitty/domain_connect.py for the other side.
//
// Connecting can run arbitrary commands, for example, with exec: addresses, and
// kitty does not ask for confirmation. So the request has to come from a program that
// could run commands outside of any sandbox it is in anyway. That is proven by
// creating a file, whose random name is chosen by kitty, in the config
// directory of kitty, as kitty runs code from there. Something like
// shared memory cannot be used as that is available in many sandboxes.
//
// The file must not be left behind. kitty removes it when it reads it, when
// it has not been told to read it in time and when the window is closed. This
// kitten removes it when it exits, for whatever reason it can, and also
// removes old ones, left behind when both were killed.

const (
	connect_protocol_prefix = "@kitty-domain-connect|"
	// These must match those in domain_connect.py
	connect_request_prefix = ".domain-connect-"
	// how long to wait for each reply from kitty, must be less than CONNECT_TOKEN_TIMEOUT there
	connect_reply_timeout = 10 * time.Second
	// Requests older than this have been abandoned, must be much more than CONNECT_TOKEN_TIMEOUT
	connect_request_max_age = 10 * time.Minute
)

var connect_token_pat = regexp.MustCompile(`^[0-9a-f]{32}$`)

type connect_options struct {
	TakeControl, ReadOnly bool
}

type connect_request struct {
	Args        []string `json:"args"`
	TakeControl bool     `json:"take_control"`
	ReadOnly    bool     `json:"read_only"`
}

func connect_message(body string) string {
	return "\x1bP" + connect_protocol_prefix + body + "\x1b\\"
}

func remove_abandoned_connect_requests(dir string, now time.Time) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return // reported when creating the request
	}
	for _, e := range entries {
		token, found := bytes.CutPrefix([]byte(e.Name()), []byte(connect_request_prefix))
		if !found || !connect_token_pat.Match(token) || !e.Type().IsRegular() {
			continue
		}
		if st, err := e.Info(); err == nil && now.Sub(st.ModTime()) > connect_request_max_age {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

// Create the file with the request. It exists afterwards only if there is no error.
func create_connect_request(dir, token string, data []byte) (path string, err error) {
	// the terminal can be anything, so what it sends must not be able to choose another file
	if !connect_token_pat.MatchString(token) {
		return "", fmt.Errorf("The terminal sent an invalid token")
	}
	path = filepath.Join(dir, connect_request_prefix+token)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|unix.O_NOFOLLOW, 0o600)
	if err != nil {
		return "", err
	}
	_, err = f.Write(data)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(path)
		return "", err
	}
	return path, nil
}

func run_connect(args []string, opts *connect_options) (rc int, err error) {
	if len(args) > 2 {
		return 1, fmt.Errorf("Expected at most a domain and a group")
	}
	if opts.TakeControl && opts.ReadOnly {
		return 1, fmt.Errorf("--take-control and --read-only cannot be used together")
	}
	if args == nil {
		args = []string{}
	}
	data, err := json.Marshal(connect_request{Args: args, TakeControl: opts.TakeControl, ReadOnly: opts.ReadOnly})
	if err != nil {
		return 1, err
	}
	// Like NewForSimpleInteraction(), but with a roundtrip on exit so that late replies are not left for the shell to read
	lp, err := loop.New(
		loop.NoAlternateScreen, loop.NoRestoreColors, loop.NoMouseTracking, loop.NoInBandResizeNotifications,
		loop.NoFocusTracking, loop.NoKeyboardStateChange,
	)
	if err != nil {
		return 1, err
	}
	// The loop does not handle it, so the request would be left behind
	signal.Ignore(unix.SIGQUIT)
	defer signal.Reset(unix.SIGQUIT)
	dir := utils.ConfigDir()
	remove_abandoned_connect_requests(dir, time.Now())

	path, done := "", false
	remove_request := func() {
		if path != "" {
			// normally kitty has removed it already
			if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
				fmt.Fprintf(os.Stderr, "Failed to remove %s with error: %s\r\n", path, err)
			}
			path = ""
		}
	}
	// also when there is a panic
	defer remove_request()
	// while signals are still being handled
	lp.OnFinalize = func() string {
		remove_request()
		return ""
	}

	var timer loop.IdType
	wait_for_reply := func() (err error) {
		lp.RemoveTimer(timer)
		timer, err = lp.AddTimer(connect_reply_timeout, false, func(loop.IdType) error {
			return fmt.Errorf("Timed out waiting for a reply from kitty")
		})
		return
	}
	lp.OnInitialize = func() (string, error) {
		// Every terminal answers the device attributes query, so if its answer
		// arrives before a token, the terminal does not support this
		lp.QueueWriteString(connect_message("hello") + "\x1b[c")
		return "", wait_for_reply()
	}
	// this takes very little time, so do not leave the request lying around while suspended
	lp.OnSIGTSTP = func() (bool, error) { return true, nil }

	// the keyboard mode is not changed, so this is how Ctrl+C is received
	lp.OnText = func(text string, _, _ bool) error {
		if strings.Contains(text, "\x03") {
			return tui.Canceled
		}
		return nil
	}

	got_token := false
	lp.OnEscapeCode = func(etype loop.EscapeCodeType, payload []byte) error {
		if etype == loop.CSI {
			if !got_token && bytes.HasPrefix(payload, []byte{'?'}) && bytes.HasSuffix(payload, []byte{'c'}) {
				return fmt.Errorf("This command must be run in a kitty window, in a version of kitty that supports it")
			}
			return nil
		}
		reply, found := bytes.CutPrefix(payload, []byte(connect_protocol_prefix))
		if etype != loop.DCS || !found || done {
			return nil
		}
		kind, val, _ := bytes.Cut(reply, []byte{';'})
		switch string(kind) {
		case "UNAVAILABLE":
			return fmt.Errorf("No kitty is currently connected to the window this program is running in")
		case "TOKEN":
			if got_token {
				return nil
			}
			got_token = true
			token := string(val)
			var err error
			if path, err = create_connect_request(dir, token, data); err != nil {
				return fmt.Errorf("Could not create the request in the kitty config directory, which is needed to prove that this program can be trusted: %w\nUse the connect_domain action in kitty.conf instead", err)
			}
			lp.QueueWriteString(connect_message("connect:" + token))
			return wait_for_reply()
		case "DONE":
			msg, err := base64.StdEncoding.DecodeString(string(val))
			if err != nil {
				return fmt.Errorf("Received an invalid reply from kitty: %w", err)
			}
			// kitty can refuse without sending a token
			if len(msg) > 0 {
				return errors.New(utils.SanitizeText(string(msg)))
			}
			if got_token {
				done = true
				lp.Quit(0)
			}
		}
		return nil
	}

	if err = lp.Run(); err != nil {
		return 1, err
	}
	if ds := lp.DeathSignalName(); ds != "" {
		remove_request()
		if ds == unix.SIGINT.String() {
			return 1, tui.Canceled
		}
		lp.KillIfSignalled()
		return 1, &tui.KilledBySignal{Msg: "Killed by signal: " + ds, SignalName: ds}
	}
	return lp.ExitCode(), nil
}

func add_connect_command(parent *cli.Command) {
	c := parent.AddSubCommand(&cli.Command{
		Name:             "connect",
		Usage:            "[options] [domain [group]]",
		ShortDescription: "Connect the kitty this is run in to a domain",
		HelpText:         "Open the windows of the programs running in a domain, or a shell in it if there are none, in the kitty in which this command is run. The same as the :ac:`connect_domain` action, without needing a shortcut. The domain is either an alias from :file:`domains.conf` or an address. Without it, you choose from a list.\n\nThis works only on the computer kitty is running on and needs permission to create files in the kitty config directory, so that it cannot be used to escape from sandboxes.",
		Run: func(cmd *cli.Command, args []string) (int, error) {
			opts := &connect_options{}
			if err := cmd.GetOptionValues(opts); err != nil {
				return 1, err
			}
			return run_connect(args, opts)
		},
	})
	c.Add(cli.OptionSpec{
		Name: "--take-control",
		Type: "bool-set",
		Help: "Take control of the windows, even if another kitty is using them.",
	})
	c.Add(cli.OptionSpec{
		Name: "--read-only",
		Type: "bool-set",
		Help: "Only look at the windows, without disturbing another kitty using them.",
	})
}
